package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/webvictim/prism/internal/config"
)

// A Claude Code session that goes through prism shows the tenant's quota
// in statusline (github.com/ryanclark/statusline) with no setup, when
// Claude Code's status line is statusline: as its native `statusLine`
// command, or as its plugin. `prism claude` sets it for the session it
// starts, and `prism env` exports it beside the variables that point
// Claude Code at prism. statusline only runs under Claude Code, so
// nothing else needs this.
//
// It must not change what statusline shows anywhere else. A usage_source
// in ~/.statusline/settings.json would: statusline reads that file for
// every Claude Code session on the machine, and with an external source
// it stops reading claude.ai usage, so a session not started by prism
// would lose its five-hour and seven-day figures. So the source goes in
// STATUSLINE_USAGE_SOURCE, which statusline reads ahead of the file "for
// that process", in this one Claude Code's environment, which its status
// line inherits. A source of prism's own already in the file is moved
// out of it, unless the user asked for every session (`prism setup
// statusline --all-sessions`). The file only gains prism's two usage_limit
// segments, which render nothing without prism's source, and a divider
// statusline drops when nothing follows it.
//
// Left alone: a session whose environment sets the variable to anything
// but prism's own source (which an outer `prism env` exports), a
// settings file with someone else's usage_source (statusline takes one),
// or one that isn't valid JSON. `statusline_auto false` switches it off,
// and `prism setup statusline --remove` sets that so a removal sticks.

const statuslineSourceEnv = "STATUSLINE_USAGE_SOURCE"

// statuslinePlugin is statusline's Claude Code plugin, as enabledPlugins
// names it.
const statuslinePlugin = "statusline@ryanclark"

// claudeSettingsPath is Claude Code's user settings file.
func claudeSettingsPath() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "settings.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

// claudeUsesStatusline reports whether Claude Code's user settings run
// statusline, as the plugin or as a statusLine command, with a statusline
// binary which exists. The plugin draws nothing without its binary, and
// settings copied between machines can enable it where there is none.
func claudeUsesStatusline(settingsJSON []byte, lookPath func(string) (string, error)) bool {
	var s struct {
		StatusLine struct {
			Command string `json:"command"`
		} `json:"statusLine"`
		EnabledPlugins map[string]any `json:"enabledPlugins"`
		PluginConfigs  map[string]struct {
			Options map[string]any `json:"options"`
		} `json:"pluginConfigs"`
	}
	if json.Unmarshal(settingsJSON, &s) != nil {
		return false
	}
	exists := func(bin string) bool {
		// Claude Code expands ~/ in a command; LookPath doesn't.
		bin, err := expandHome(bin)
		if err != nil {
			return false
		}
		_, err = lookPath(bin)
		return err == nil
	}
	if on, _ := s.EnabledPlugins[statuslinePlugin].(bool); on {
		bin, _ := s.PluginConfigs[statuslinePlugin].Options["binary"].(string)
		if bin == "" {
			bin = "statusline" // the plugin's default
		}
		if exists(bin) {
			return true
		}
	}
	fields := strings.Fields(s.StatusLine.Command)
	if len(fields) == 0 {
		return false
	}
	bin := strings.Trim(fields[0], `"'`)
	if name := strings.TrimSuffix(filepath.Base(bin), ".exe"); name != "statusline" {
		return false
	}
	return exists(bin)
}

// withStatuslineSource returns env with prism's usage source set for a
// Claude Code launch, when it applies (statuslineSource).
func withStatuslineSource(cfg *config.Config, env []string, notes io.Writer) []string {
	inherited, set := lookupEnv(env, statuslineSourceEnv)
	if set && !isPrismSourceValue(inherited) {
		return env
	}
	value := statuslineSource(cfg, notes)
	if !set && value == "" {
		return env
	}
	// One an outer `prism env` exported is replaced, or dropped if it no
	// longer applies.
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, statuslineSourceEnv+"=")
	})
	if value == "" {
		return env
	}
	return append(env, statuslineSourceEnv+"="+value)
}

// statuslineExport is the same for `prism env`: the line for a shell to
// eval, or "" to leave the shell's own value alone.
func statuslineExport(cfg *config.Config, environ []string, notes io.Writer) string {
	inherited, set := lookupEnv(environ, statuslineSourceEnv)
	if set && !isPrismSourceValue(inherited) {
		return ""
	}
	if value := statuslineSource(cfg, notes); value != "" {
		return "export " + statuslineSourceEnv + "=" + shellQuote(value) + "\n"
	}
	if set {
		return "unset " + statuslineSourceEnv + "\n"
	}
	return ""
}

// isPrismSourceValue reports whether a STATUSLINE_USAGE_SOURCE value is
// the one prism sets.
func isPrismSourceValue(value string) bool {
	var src map[string]any
	return json.Unmarshal([]byte(value), &src) == nil && isPrismUsageSource(src)
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// claudeRunsStatusline reports whether Claude Code on this machine draws
// its status line with statusline.
func claudeRunsStatusline() bool {
	path, err := claudeSettingsPath()
	if err != nil {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && claudeUsesStatusline(b, exec.LookPath)
}

// statuslineSource returns the STATUSLINE_USAGE_SOURCE value for a Claude
// Code session that goes through prism, or "" for none, after adding
// prism's segments to statusline's settings when they're missing. notes
// is where to tell a person what changed, nil when nobody is there: then
// a global source stays, since taking it away changes other sessions and
// has to be said. A failure means none: this is a display nicety and
// never stops a launch.
func statuslineSource(cfg *config.Config, notes io.Writer) string {
	if !cfg.StatuslineAutoEnabled() || !claudeRunsStatusline() {
		return ""
	}
	path, err := statuslineSettingsPath()
	if err != nil {
		return ""
	}
	self, err := serviceProgramPath()
	if err != nil {
		return ""
	}
	keepGlobal := notes == nil || (cfg != nil && cfg.StatuslineAllSessions)
	if notes == nil {
		notes = io.Discard
	}
	value, change, err := applyStatuslineAuto(path, self, statuslineMarkerPath(), keepGlobal)
	if err != nil {
		fmt.Fprintf(notes, "prism: statusline: %v\n", err)
		return ""
	}
	switch change {
	case statuslineRepaired:
		fmt.Fprintf(notes, "prism: statusline ran a prism that no longer works; it now runs %s (%s)\n", self, path)
	case statuslineAdded:
		fmt.Fprintf(notes, "prism: added the tenant's token quota to statusline (%s); "+
			"`prism config set statusline_auto false` turns this off\n", path)
	case statuslineUpdated:
		fmt.Fprintf(notes, "prism: brought its own segments in statusline up to date (%s)\n", path)
	case statuslineMoved:
		fmt.Fprintln(notes, "prism: statusline now shows the tenant's quota only in sessions that go through prism; "+
			"the others show claude.ai's limits again. `prism setup statusline --all-sessions` puts it back in every session")
	}
	return value
}

// statuslineChange is what applyStatuslineAuto did to the settings file.
type statuslineChange int

const (
	statuslineUnchanged statuslineChange = iota
	// statuslineAdded: prism's segments were added for the first time.
	statuslineAdded
	// statuslineUpdated: prism's segments were there, from a prism that
	// laid them out differently, and are now as this one lays them out.
	statuslineUpdated
	// statuslineRepaired: prism's own usage_source named a prism that no
	// longer works (deleted, or a version an upgrade removed) and now
	// names this one. statusline otherwise fails every call quietly and
	// shows its last answer, marked stale, for good.
	statuslineRepaired
	// statuslineMoved: prism's own usage_source was taken out of the
	// file, where it covered every session, to be set per session.
	statuslineMoved
)

// applyStatuslineAuto adds prism's segments to the statusline settings at
// path if needed and returns the STATUSLINE_USAGE_SOURCE value to set, or
// "" when the environment should be left alone, and what it changed in
// the file. A usage_source of prism's own there is moved out of it, or
// with keepGlobal left to cover every session and kept working.
//
// marker records that prism has put its segments in this file, laid out as
// this version does ("" keeps no record). From then on they are the user's:
// one taken out by hand stays out.
func applyStatuslineAuto(path, self, marker string, keepGlobal bool) (value string, change statuslineChange, err error) {
	settings := map[string]any{}
	orig, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		orig = nil
	case err != nil:
		return "", statuslineUnchanged, nil
	default:
		if json.Unmarshal(orig, &settings) != nil {
			return "", statuslineUnchanged, nil // statusline will complain about it itself
		}
		if settings == nil { // the file says null
			settings = map[string]any{}
		}
	}
	segs, _ := settings["segments"].([]any)
	had := slices.ContainsFunc(segs, isPrismSegment)
	addSegments := func() bool {
		return (orig == nil || !statuslineLayoutMarked(marker, path)) && addStatuslineSegments(settings)
	}
	defer func() {
		segs, _ := settings["segments"].([]any)
		if err == nil && slices.ContainsFunc(segs, isPrismSegment) {
			markStatuslineLayout(marker, path)
		}
	}()
	if src, ok := settings["usage_source"]; ok {
		// Someone else's source: theirs to keep.
		if !isPrismUsageSource(src) {
			return "", statuslineUnchanged, nil
		}
		if !keepGlobal {
			delete(settings, "usage_source")
			addSegments()
			err := writeStatuslineSettings(path, orig, settings, false, "")
			if errors.Is(err, errChangedMeanwhile) {
				return statuslineSourceValue(self, statuslineUnchanged) // the next launch moves it
			}
			if err != nil {
				return "", statuslineUnchanged, fmt.Errorf("couldn't take prism's usage source out of %s: %w", path, err)
			}
			return statuslineSourceValue(self, statuslineMoved)
		}
		// It already applies to every session, but its segments are kept
		// current: an install from before a segment was added gains it.
		// Only where prism's segments still are: ones the user took out
		// stay out.
		segsChanged := had && addSegments()
		repaired := repairPrismUsageSource(src.(map[string]any), self)
		if segsChanged || repaired {
			err := writeStatuslineSettings(path, orig, settings, false, "")
			if errors.Is(err, errChangedMeanwhile) {
				return "", statuslineUnchanged, nil
			}
			if err != nil {
				return "", statuslineUnchanged, fmt.Errorf("couldn't update prism's settings in %s: %w", path, err)
			}
		}
		if repaired {
			return "", statuslineRepaired, nil
		}
		return "", statuslineUnchanged, nil
	}
	if addSegments() {
		err := writeStatuslineSettings(path, orig, settings, false, "")
		if errors.Is(err, errChangedMeanwhile) {
			// Another launch, most likely, adding the same ones.
			return statuslineSourceValue(self, statuslineUnchanged)
		}
		if err != nil {
			return "", statuslineUnchanged, fmt.Errorf("couldn't add prism's segments to %s: %w", path, err)
		}
		change = statuslineAdded
		if had {
			change = statuslineUpdated
		}
	}
	return statuslineSourceValue(self, change)
}

// statuslineLayout is the version of the segments addStatuslineSegments
// writes. Raise it when they change, so that files prism has already set up
// get the change once.
const statuslineLayout = "1"

// statuslineMarkerPath is where the layout applied is recorded, in prism's
// config directory, or "".
func statuslineMarkerPath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "statusline-segments")
}

func statuslineLayoutMarked(marker, path string) bool {
	b, err := os.ReadFile(marker)
	return err == nil && string(b) == statuslineLayout+" "+path+"\n"
}

// markStatuslineLayout records that path has this layout. Failing to only
// means the segments are checked again at the next launch.
func markStatuslineLayout(marker, path string) {
	if marker == "" || statuslineLayoutMarked(marker, path) {
		return
	}
	if os.MkdirAll(filepath.Dir(marker), 0o700) == nil {
		_ = os.WriteFile(marker, []byte(statuslineLayout+" "+path+"\n"), 0o600)
	}
}

func clearStatuslineMarker(marker string) {
	if marker != "" {
		_ = os.Remove(marker)
	}
}

// statuslineSourceValue is applyStatuslineAuto's result once the file is
// right: prism's source as an environment value.
func statuslineSourceValue(self string, change statuslineChange) (string, statuslineChange, error) {
	b, err := json.Marshal(prismUsageSource(self))
	if err != nil {
		return "", statuslineUnchanged, err
	}
	return string(b), change, nil
}

// repairPrismUsageSource points prism's own usage_source at self when the
// prism it names will no longer run: gone, or a version-pinned path an
// upgrade removes (programPathStale's Breaks, the rule service definitions
// follow). Another working prism is left alone. It reports whether it
// changed src.
func repairPrismUsageSource(src map[string]any, self string) bool {
	cmd, _ := src["command"].([]any)
	if len(cmd) == 0 {
		return false
	}
	recorded, _ := cmd[0].(string)
	if !programPathStale(recorded, self).Breaks {
		return false
	}
	cmd[0] = self
	return true
}
