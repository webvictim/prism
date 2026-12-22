package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/quota"
)

// `prism setup statusline` adds a `usage_limit` segment per LLM app to
// statusline (github.com/ryanclark/statusline), so the tenant's quota is
// on screen in the Claude Code sessions that go through prism. The source
// behind them, `prism usage --statusline`, is set per session by `prism
// claude` and `prism env` (statusline_auto.go), so the setup takes one an
// earlier prism put in the settings file back out.
//
// --all-sessions puts it there on purpose, for someone whose plain
// `claude` goes through prism some other way (a base URL in Claude Code's
// settings, say). One trade-off has to be said out loud: with an external
// source configured, statusline stops fetching claude.ai account usage,
// so its five_hour / seven_day segments go quiet.

// statuslineApps are the apps a segment is added for, in display order.
var statuslineApps = []string{"anthropic", "openai"}

// statuslineDefaultSegments is statusline's layout when settings.json has
// no `segments` (its README). Adding to an absent list would replace that
// layout with prism's two segments alone, so it is written out first.
var statuslineDefaultSegments = []any{
	"context_percentage", "total_input_tokens", "output_tokens", "divider",
	"five_hour", "seven_day", "divider", "extra_usage",
}

func statuslineSettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".statusline", "settings.json"), nil
}

func setupStatusline(args []string) error {
	fs := flag.NewFlagSet("setup statusline", flag.ContinueOnError)
	remove := fs.Bool("remove", false, "take prism's usage source and segments back out")
	allSessions := fs.Bool("all-sessions", false, "show the tenant's quota in every Claude Code session, not only those through prism (statusline then shows no claude.ai limits)")
	dryRun := fs.Bool("dry-run", false, "print the settings that would be written, and change nothing")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *remove && *allSessions {
		return errors.New("--remove and --all-sessions don't go together")
	}
	path, err := statuslineSettingsPath()
	if err != nil {
		return err
	}
	settings := map[string]any{}
	orig, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(orig, &settings); err != nil {
			return fmt.Errorf("%s isn't valid JSON (%v); fix or move it first", path, err)
		}
		if settings == nil { // the file says null
			settings = map[string]any{}
		}
	}

	self, err := serviceProgramPath()
	if err != nil {
		return err
	}
	if *remove {
		changed := removeStatuslineSettings(settings)
		if !changed {
			fmt.Fprintf(os.Stderr, "prism: %s has nothing of prism's in it\n", path)
		} else if err := writeStatuslineSettings(path, orig, settings, *dryRun, "removed prism's usage source and segments"); err != nil {
			return err
		}
		if *dryRun {
			return nil
		}
		clearStatuslineMarker(statuslineMarkerPath())
		// So `prism claude` doesn't put the segments straight back.
		return setStatuslineAuto(false, false)
	}
	if err := addStatuslineSettings(settings, self, *allSessions); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := writeStatuslineSettings(path, orig, settings, *dryRun, "statusline now shows the tenant's quota"); err != nil {
		return err
	}
	if !*dryRun {
		markStatuslineLayout(statuslineMarkerPath(), path)
		if err := setStatuslineAuto(true, *allSessions); err != nil {
			return err
		}
		if !claudeRunsStatusline() {
			fmt.Fprintln(os.Stderr, "prism: Claude Code isn't using statusline yet (or its binary isn't on PATH); see github.com/ryanclark/statusline to install it")
		}
		fmt.Fprintln(os.Stderr, `
  Segments: "Claude" and "OpenAI" (usage_limit, limit_id beams_anthropic /
  beams_openai). They stay empty until the daemon has read the quota, which
  needs a live tsh login to the tenant: `+"`prism usage`"+` says why if it can't.`)
		if *allSessions {
			fmt.Fprintln(os.Stderr, `
  They show in every Claude Code session, so statusline stops fetching
  claude.ai account usage: five_hour / seven_day go quiet. To limit them to
  sessions through prism, run `+"`prism setup statusline`"+`.`)
		} else {
			fmt.Fprintln(os.Stderr, `
  They show in sessions started with `+"`prism claude`, or from a shell that ran\n  `eval \"$(prism env)\"`"+`. Other sessions keep their claude.ai limits. If your
  plain `+"`claude`"+` always goes through prism, use `+"`--all-sessions`"+`.`)
		}
		fmt.Fprintln(os.Stderr, "\n  Undo with `prism setup statusline --remove`.")
	}
	return nil
}

// setStatuslineAuto records a removal (off) or clears it (on, the
// default), and whether prism's source stays in the settings file, so the
// next `prism claude` follows what the user asked for.
func setStatuslineAuto(on, allSessions bool) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	if on && c.StatuslineAuto == nil && c.StatuslineAllSessions == allSessions {
		return nil
	}
	c.StatuslineAllSessions = allSessions
	if on {
		c.StatuslineAuto = nil
	} else {
		off := false
		c.StatuslineAuto = &off
	}
	return config.Save(c)
}

// isPrismUsageSource reports whether a usage_source is the one prism
// writes, by its arguments (the binary's path may have moved).
func isPrismUsageSource(v any) bool {
	src, ok := v.(map[string]any)
	if !ok {
		return false
	}
	cmd, ok := src["command"].([]any)
	if !ok || len(cmd) != 3 {
		return false
	}
	return cmd[1] == "usage" && cmd[2] == "--statusline" && filepath.Base(fmt.Sprint(cmd[0])) == "prism"
}

func isPrismSegment(v any) bool {
	seg, ok := v.(map[string]any)
	if !ok || seg["type"] != "usage_limit" {
		return false
	}
	for _, app := range statuslineApps {
		if seg["limit_id"] == quota.StatuslineLimitID(app) {
			return true
		}
	}
	return false
}

// isAccountSegment reports whether a segment is statusline's account
// segment, in either spelling.
func isAccountSegment(v any) bool {
	if v == "account" {
		return true
	}
	seg, ok := v.(map[string]any)
	return ok && seg["type"] == "account"
}

// addStatuslineSettings makes settings what `prism setup statusline`
// wants: prism's segments, and its source only with allSessions.
func addStatuslineSettings(settings map[string]any, self string, allSessions bool) error {
	if src, ok := settings["usage_source"]; ok && !isPrismUsageSource(src) {
		return errors.New("it already has a different usage_source; statusline takes one, so prism won't replace it")
	}
	if allSessions {
		settings["usage_source"] = prismUsageSource(self)
	} else {
		delete(settings, "usage_source")
	}
	addStatuslineSegments(settings)
	return nil
}

// prismUsageSource is statusline's usage_source object for prism: the
// settings file's with --all-sessions, and otherwise the
// STATUSLINE_USAGE_SOURCE value `prism claude` and `prism env` set
// (statusline_auto.go).
func prismUsageSource(self string) map[string]any {
	return map[string]any{
		"command":          []any{self, "usage", "--statusline"},
		"refresh_interval": "60s",
		// The daemon reads every 2 minutes, so a reading older than this
		// means reads have stopped (a lapsed login, say), and statusline
		// dims it as stale.
		"max_age": "35m",
		// Answered from the cache, but read first when that is stale
		// (always so in a beam, where no daemon runs): tsh, then tctl.
		"timeout": "20s",
	}
}

// addStatuslineSegments adds prism's divider, its account segment and
// two usage_limit segments, with a divider between those, unless they're
// there, and reports whether it changed anything. Without prism's usage
// source they render nothing, and statusline drops the divider left
// dangling, so they are harmless in other sessions. The account segment
// is there whatever statusline_beam says: prism leaves its label empty
// when there's nothing to show, which statusline renders as nothing. One
// anywhere in the list, the user's own included, shows the same label,
// so prism adds its own only when there is none.
func addStatuslineSegments(settings map[string]any) bool {
	// statusline refuses a settings file without these two, so a file
	// prism creates carries statusline's own defaults (settings.rs).
	for key, def := range map[string]float64{"five_hour_reset_threshold": 70, "seven_day_reset_threshold": 100} {
		if _, ok := settings[key]; !ok {
			settings[key] = def
		}
	}
	segs, ok := settings["segments"].([]any)
	if !ok {
		segs = slices.Clone(statuslineDefaultSegments)
	}
	hasAccount := slices.ContainsFunc(segs, isAccountSegment)
	if i := slices.IndexFunc(segs, isPrismSegment); i >= 0 {
		changed := false
		if !hasAccount {
			// Installed before the account segment carried the beam, or
			// with statusline_beam false when that took it out.
			segs = slices.Insert(segs, i, any(prismAccountSegment()))
			changed = true
		}
		// Installed before the limits had a divider between them.
		var split bool
		segs, split = splitPrismLimits(segs)
		settings["segments"] = segs
		return !ok || changed || split
	}
	// The account segment shows the beam recording the session
	// (beam_statusline.go), and a lapsed login.
	segs = append(segs, "divider")
	if !hasAccount {
		segs = append(segs, prismAccountSegment())
	}
	for i, app := range statuslineApps {
		if i > 0 {
			// Each app's limit reads as its own section: without colour
			// (a stale reading), they would otherwise run together.
			segs = append(segs, "divider")
		}
		segs = append(segs, map[string]any{
			"type":           "usage_limit",
			"limit_id":       quota.StatuslineLimitID(app),
			"show_countdown": true,
		})
	}
	settings["segments"] = segs
	return true
}

func removeStatuslineSettings(settings map[string]any) bool {
	changed := false
	if isPrismUsageSource(settings["usage_source"]) {
		delete(settings, "usage_source")
		changed = true
	}
	if segs, ok := settings["segments"].([]any); ok {
		kept := slices.Clone(segs)
		// The account segment prism put in front of its limits.
		if i := slices.IndexFunc(kept, isPrismSegment); i > 0 && isAccountSegment(kept[i-1]) {
			kept = slices.Delete(kept, i-1, i)
		}
		kept = joinPrismLimits(kept)
		kept = slices.DeleteFunc(kept, isPrismSegment)
		if len(kept) != len(segs) {
			// The divider prism put in front of its segments.
			if n := len(kept); n > 0 && kept[n-1] == "divider" {
				kept = kept[:n-1]
			}
			settings["segments"] = kept
			changed = true
		}
	}
	return changed
}

func writeStatuslineSettings(path string, orig []byte, settings map[string]any, dryRun bool, done string) error {
	encode := func(v any) ([]byte, error) {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		err := enc.Encode(v)
		return buf.Bytes(), err
	}
	data, err := encode(settings)
	if err != nil {
		return err
	}
	if dryRun {
		os.Stdout.Write(data)
		return nil
	}
	var had map[string]any
	if json.Unmarshal(orig, &had) == nil {
		if before, err := encode(had); err == nil && bytes.Equal(before, data) {
			if done != "" {
				fmt.Fprintf(os.Stderr, "prism: %s — %s already had it\n", done, path)
			}
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := unchangedSince(path, orig); err != nil {
		return err
	}
	backup := ""
	if orig != nil {
		saved, err := backupStatuslineSettings(path, orig, had)
		if err != nil {
			return err
		}
		backup = fmt.Sprintf(" (earlier copy: %s)", saved)
	}
	if err := writeFileAtomic(path, data); err != nil {
		return err
	}
	if done != "" {
		fmt.Fprintf(os.Stderr, "prism: %s — wrote %s%s\n", done, path, backup)
	}
	return nil
}

// backupStatuslineSettings keeps a copy of the settings prism is about to
// change, unless one is there already that is worth more: once orig has
// prism's own parts in it, an earlier copy is the user's file from before
// them. It returns the copy's path. had is orig, parsed.
func backupStatuslineSettings(path string, orig []byte, had map[string]any) (string, error) {
	backup := path + ".bak"
	if earlier, err := os.ReadFile(backup); err == nil {
		segs, _ := had["segments"].([]any)
		ours := isPrismUsageSource(had["usage_source"]) || slices.ContainsFunc(segs, isPrismSegment)
		if ours || bytes.Equal(earlier, orig) {
			return backup, nil
		}
	}
	return backupFile(path, orig)
}

// prismAccountSegment is the account segment prism adds, which shows
// the beam recording the session (beam_statusline.go). statusline
// capitalises an account label by default, and prism's are lowercase.
func prismAccountSegment() map[string]any {
	return map[string]any{"type": "account", "capitalize": false}
}

// splitPrismLimits puts a divider between prism's limits where two sit
// side by side, and reports whether it added one. statusline drops a
// divider with nothing before it, so a limit that renders nothing
// leaves no stray one behind.
func splitPrismLimits(segs []any) ([]any, bool) {
	changed := false
	for i := 1; i < len(segs); i++ {
		if isPrismSegment(segs[i-1]) && isPrismSegment(segs[i]) {
			segs = slices.Insert(segs, i, any("divider"))
			changed = true
		}
	}
	return segs, changed
}

// joinPrismLimits takes out the dividers splitPrismLimits put between
// prism's limits.
func joinPrismLimits(segs []any) []any {
	for i := len(segs) - 2; i > 0; i-- {
		if segs[i] == "divider" && isPrismSegment(segs[i-1]) && isPrismSegment(segs[i+1]) {
			segs = slices.Delete(segs, i, i+1)
		}
	}
	return segs
}
