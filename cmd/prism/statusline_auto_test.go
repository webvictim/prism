package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/webvictim/prism/internal/config"
)

func TestClaudeUsesStatusline(t *testing.T) {
	found := func(string) (string, error) { return "/opt/homebrew/bin/statusline", nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }
	onlyAt := func(want string) func(string) (string, error) {
		return func(p string) (string, error) {
			if p != want {
				return "", errors.New("not found")
			}
			return p, nil
		}
	}
	for _, tc := range []struct {
		settings string
		look     func(string) (string, error)
		want     bool
	}{
		{`{"statusLine":{"type":"command","command":"statusline"}}`, found, true},
		{`{"statusLine":{"command":"/opt/homebrew/bin/statusline --flag"}}`, found, true},
		{`{"statusLine":{"command":"statusline"}}`, missing, false},
		{`{"statusLine":{"command":"~/bin/my-status.sh"}}`, found, false},
		{`{"enabledPlugins":{"statusline@ryanclark":true}}`, found, true},
		// Enabled, by settings copied from another machine, say, but
		// with nothing to draw it.
		{`{"enabledPlugins":{"statusline@ryanclark":true}}`, missing, false},
		{`{"enabledPlugins":{"statusline@ryanclark":true},"pluginConfigs":{"statusline@ryanclark":{"options":{"binary":"/opt/homebrew/bin/statusline"}}}}`, onlyAt("/opt/homebrew/bin/statusline"), true},
		{`{"enabledPlugins":{"statusline@ryanclark":true},"pluginConfigs":{"statusline@ryanclark":{"options":{"binary":"/gone/statusline"}}}}`, onlyAt("statusline"), false},
		{`{"enabledPlugins":{"statusline@ryanclark":false}}`, found, false},
		{`{}`, found, false},
		{`not json`, found, false},
	} {
		if got := claudeUsesStatusline([]byte(tc.settings), tc.look); got != tc.want {
			t.Errorf("%s: got %v", tc.settings, got)
		}
	}
}

// Claude Code runs the command in a shell, which expands a leading ~.
func TestClaudeUsesStatuslineExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, ".cargo", "bin", "statusline")
	look := func(p string) (string, error) {
		if p == bin {
			return p, nil
		}
		return "", errors.New("not found")
	}
	if !claudeUsesStatusline([]byte(`{"statusLine":{"command":"~/.cargo/bin/statusline"}}`), look) {
		t.Error("~/.cargo/bin/statusline not recognised")
	}
}

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStatuslineAutoAddsSegmentsButNoSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	value, added, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", false)
	if err != nil || added != statuslineAdded {
		t.Fatalf("first launch: %v %v", added, err)
	}
	var src map[string]any
	if err := json.Unmarshal([]byte(value), &src); err != nil || !isPrismUsageSource(src) {
		t.Fatalf("env value %q isn't prism's source: %v", value, err)
	}
	s := readSettings(t, path)
	if _, ok := s["usage_source"]; ok {
		// The whole point: other sessions keep their claude.ai usage.
		t.Fatal("the settings file must not gain a usage_source")
	}
	segs, _ := s["segments"].([]any)
	if !slices.ContainsFunc(segs, isPrismSegment) || !slices.Contains(segs, any("five_hour")) {
		t.Fatalf("segments: %v", segs)
	}
	if _, ok := s["five_hour_reset_threshold"]; !ok {
		t.Fatal("a new file needs statusline's required thresholds")
	}

	before, _ := os.ReadFile(path)
	if _, added, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", false); err != nil || added != statuslineUnchanged {
		t.Fatalf("second launch rewrote it: %v %v", added, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("second launch changed the file")
	}
}

// Two `prism claude` launches adding the segments at once.
func TestStatuslineAutoConcurrentLaunches(t *testing.T) {
	for round := 0; round < 50; round++ {
		path := filepath.Join(t.TempDir(), "settings.json")
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := applyStatuslineAuto(path, "/usr/bin/prism", "", false); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}
}

func TestStatuslineAutoLeavesSourcesAndBadFilesAlone(t *testing.T) {
	// Another prism that still runs is the user's choice.
	other := filepath.Join(t.TempDir(), "prism")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"foreign source": `{"usage_source":{"command":["beast","usage"]},"segments":["model"]}`,
		"prism's source": `{"usage_source":{"command":["` + other + `","usage","--statusline"]},"segments":["model"]}`,
		"invalid json":   `{"segments":[`,
	} {
		path := filepath.Join(t.TempDir(), "settings.json")
		os.WriteFile(path, []byte(body), 0o644)
		value, added, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", true)
		if value != "" || added != statuslineUnchanged || err != nil {
			t.Errorf("%s: %q %v %v", name, value, added, err)
		}
		if b, _ := os.ReadFile(path); string(b) != body {
			t.Errorf("%s: file changed to %s", name, b)
		}
	}
}

// A global source from an earlier `prism setup statusline` is moved out of
// the file, so other sessions get their claude.ai limits back.
func TestStatuslineAutoMovesPrismsGlobalSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	body := `{"usage_source":{"command":["/x/prism","usage","--statusline"]},"five_hour_reset_threshold":50,"segments":["model"]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	value, change, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", false)
	if err != nil || change != statuslineMoved || !isPrismSourceValue(value) {
		t.Fatalf("got %q %v %v", value, change, err)
	}
	s := readSettings(t, path)
	if _, ok := s["usage_source"]; ok {
		t.Error("the global usage_source is still there")
	}
	if s["five_hour_reset_threshold"] != 50.0 {
		t.Errorf("another setting changed: %v", s)
	}
	if b, _ := os.ReadFile(path + ".bak"); string(b) != body {
		t.Errorf("backup: %s", b)
	}
	if v, change, _ := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", false); change != statuslineUnchanged || v != value {
		t.Errorf("second launch: %v %q", change, v)
	}
}

// statuslineHome is a scratch home whose Claude Code runs statusline as
// its plugin, with the binary on PATH. It returns Claude Code's settings
// file and statusline's.
func statuslineHome(t *testing.T) (claude, statusline string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	bin := filepath.Join(home, "bin")
	claude = filepath.Join(home, ".claude", "settings.json")
	statusline = filepath.Join(home, ".statusline", "settings.json")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(claude))
	t.Setenv("PATH", bin)
	for _, d := range []string{bin, filepath.Dir(claude), filepath.Dir(statusline)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	name := "statusline"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte(`{"enabledPlugins":{"statusline@ryanclark":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return claude, statusline
}

const prismSourceFromBefore = `{"command":["/old/prism","usage","--statusline"]}`

func TestWithStatuslineSource(t *testing.T) {
	claude, _ := statuslineHome(t)

	env := withStatuslineSource(nil, []string{"A=1"}, io.Discard)
	if len(env) != 2 || !strings.HasPrefix(env[1], statuslineSourceEnv+"=") {
		t.Fatalf("on by default: %q", env)
	}
	// From a shell that ran an older prism's `prism env`.
	inherited := []string{statuslineSourceEnv + "=" + prismSourceFromBefore, "A=1"}
	if got := withStatuslineSource(nil, inherited, io.Discard); !slices.Equal(got, []string{"A=1", env[1]}) {
		t.Errorf("prism's own inherited value wasn't replaced: %q", got)
	}

	off := false
	if env := withStatuslineSource(&config.Config{StatuslineAuto: &off}, []string{"A=1"}, io.Discard); len(env) != 1 {
		t.Errorf("statusline_auto false: %q", env)
	}
	mine := []string{statuslineSourceEnv + `={"command":["mine"]}`}
	if env := withStatuslineSource(nil, mine, io.Discard); !slices.Equal(env, mine) {
		t.Errorf("the user's own value must win: %q", env)
	}

	os.WriteFile(claude, []byte(`{"statusLine":{"command":"ccstatusline"}}`), 0o644)
	if env := withStatuslineSource(nil, []string{"A=1"}, io.Discard); len(env) != 1 {
		t.Errorf("another status line: %q", env)
	}
}

// Taking the global source away changes sessions prism didn't start, so
// it happens only when someone is there to be told, and never after
// --all-sessions.
func TestStatuslineGlobalSourceMovesOnlyWhenSaid(t *testing.T) {
	_, path := statuslineHome(t)
	self := filepath.Join(filepath.Dir(path), "prism")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"usage_source": prismUsageSource(self), "segments": []any{"model"}})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	global := func() bool { _, ok := readSettings(t, path)["usage_source"]; return ok }

	if v := statuslineSource(nil, nil); v != "" || !global() {
		t.Errorf("with nobody to tell: value %q, global %v", v, global())
	}
	var notes strings.Builder
	if v := statuslineSource(&config.Config{StatuslineAllSessions: true}, &notes); v != "" || !global() || notes.Len() > 0 {
		t.Errorf("--all-sessions: value %q, global %v, notes %q", v, global(), notes.String())
	}
	if v := statuslineSource(nil, &notes); v == "" || global() {
		t.Errorf("not moved: value %q, global %v", v, global())
	}
	if n := notes.String(); strings.Count(n, "\n") != 1 || !strings.Contains(n, "--all-sessions") {
		t.Errorf("the note should be one line naming the way back: %q", n)
	}
}

func TestStatuslineExport(t *testing.T) {
	claude, _ := statuslineHome(t)
	line := statuslineExport(nil, nil, io.Discard)
	// The test binary isn't called prism, so isPrismSourceValue won't do.
	if !strings.HasPrefix(line, "export "+statuslineSourceEnv+"='{") || !strings.Contains(line, `"--statusline"`) || !strings.HasSuffix(line, "}'\n") {
		t.Fatalf("export line: %q", line)
	}
	if got := statuslineExport(nil, []string{statuslineSourceEnv + `={"command":["mine"]}`}, io.Discard); got != "" {
		t.Errorf("the user's own value must win: %q", got)
	}

	// Without statusline there is nothing to say, except to a shell still
	// holding what an earlier `prism env` exported.
	os.WriteFile(claude, []byte(`{}`), 0o644)
	if got := statuslineExport(nil, nil, io.Discard); got != "" {
		t.Errorf("no statusline: %q", got)
	}
	if got := statuslineExport(nil, []string{statuslineSourceEnv + "=" + prismSourceFromBefore}, io.Discard); got != "unset "+statuslineSourceEnv+"\n" {
		t.Errorf("a leftover value: %q", got)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`/Users/o'neil/prism $x`); got != `'/Users/o'\''neil/prism $x'` {
		t.Error(got)
	}
}

func TestSetupStatuslineRemoveSticks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	stderr := os.Stderr
	os.Stderr = devnull
	defer func() { os.Stderr = stderr }()

	if err := setupStatusline([]string{"--remove"}); err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load()
	if c.StatuslineAutoEnabled() {
		t.Fatal("--remove must turn statusline_auto off, or the next prism claude puts the segments back")
	}
	if err := setupStatusline(nil); err != nil {
		t.Fatal(err)
	}
	if c, _ := config.Load(); c.StatuslineAuto != nil {
		t.Fatalf("setup must restore the default: %v", *c.StatuslineAuto)
	}
	for _, tc := range []struct {
		args []string
		want bool
	}{{[]string{"--all-sessions"}, true}, {nil, false}, {[]string{"--all-sessions"}, true}, {[]string{"--remove"}, false}} {
		if err := setupStatusline(tc.args); err != nil {
			t.Fatal(err)
		}
		if c, _ := config.Load(); c.StatuslineAllSessions != tc.want {
			t.Errorf("setup statusline %v: all sessions %v", tc.args, c.StatuslineAllSessions)
		}
		// This test binary isn't called prism, so the next round would
		// take the source it wrote for someone else's.
		if err := os.RemoveAll(filepath.Join(home, ".statusline")); err != nil {
			t.Fatal(err)
		}
	}
}

// A file `prism setup statusline` wrote is kept current: one written
// with statusline_beam false, which took the account segment out, or
// before the limits had a divider between them, gains both, once.
func TestStatuslineAutoKeepsPrismsOwnInstallCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	body := `{"usage_source":{"command":["/x/prism","usage","--statusline"]},"segments":["model","divider",
	  {"type":"usage_limit","limit_id":"beams_anthropic"},{"type":"usage_limit","limit_id":"beams_openai"}]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if value, _, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", true); value != "" || err != nil {
		t.Fatalf("%q %v", value, err)
	}
	s := readSettings(t, path)
	segs := s["segments"].([]any)
	if len(segs) != 6 || !isAccountSegment(segs[2]) || segs[4] != "divider" {
		t.Fatalf("segments: %v", segs)
	}
	if !isPrismUsageSource(s["usage_source"]) {
		t.Fatal("prism's source was lost")
	}
	before, _ := os.ReadFile(path)
	applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", true)
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("a second launch changed the file")
	}
}

// A prism setup statusline from a binary that has since gone (a beta
// copied into /usr/local/bin, then removed for Homebrew's) left statusline
// failing every call and showing its last answer as stale. The next
// `prism claude` points it at this prism, and changes nothing else.
func TestStatuslineAutoRepairsAMissingPrism(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	body := `{"usage_source":{"command":["/nonexistent/bin/prism","usage","--statusline"],"max_age":"35m"},"segments":["model"]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	value, change, err := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", true)
	if value != "" || change != statuslineRepaired || err != nil {
		t.Fatalf("got %q %v %v", value, change, err)
	}
	s := readSettings(t, path)
	src, _ := s["usage_source"].(map[string]any)
	cmd, _ := src["command"].([]any)
	if len(cmd) != 3 || cmd[0] != "/opt/homebrew/bin/prism" || src["max_age"] != "35m" {
		t.Errorf("usage_source after repair: %v", src)
	}
	if segs, _ := s["segments"].([]any); len(segs) != 1 {
		t.Errorf("segments changed: %v", segs)
	}
	if _, change, _ := applyStatuslineAuto(path, "/opt/homebrew/bin/prism", "", true); change != statuslineUnchanged {
		t.Errorf("second launch: %v", change)
	}
}

// Once prism's segments are in, they are the user's: one taken out by hand
// stays out, until `prism setup statusline` is run again.
func TestStatuslineAutoLeavesRemovedSegmentsOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	marker := filepath.Join(t.TempDir(), "marker")
	launch := func(marker string) statuslineChange {
		t.Helper()
		_, change, err := applyStatuslineAuto(path, "/usr/bin/prism", marker, false)
		if err != nil {
			t.Fatal(err)
		}
		return change
	}
	if got := launch(marker); got != statuslineAdded {
		t.Fatalf("first launch: %v", got)
	}
	for _, body := range []string{
		`{"segments":["model","divider",{"type":"usage_limit","limit_id":"beams_anthropic"}]}`, // no account segment
		`{"segments":["model"]}`, // none of prism's
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := launch(marker); got != statuslineUnchanged {
			t.Errorf("%s: a launch changed it: %v", body, got)
		}
		if b, _ := os.ReadFile(path); string(b) != body {
			t.Errorf("segments came back: %s", b)
		}
	}
	// An install from before the marker is brought up to date, and said to
	// be: nothing was "added".
	if err := os.WriteFile(path, []byte(`{"segments":["model","divider",{"type":"usage_limit","limit_id":"beams_anthropic"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := launch(filepath.Join(t.TempDir(), "none")); got != statuslineUpdated {
		t.Errorf("an older layout: %v, want updated", got)
	}
	// A file that's gone is set up again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := launch(marker); got != statuslineAdded {
		t.Errorf("no file: %v, want added", got)
	}
}

func TestStatuslineAutoReadsNull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, change, err := applyStatuslineAuto(path, "/usr/bin/prism", "", false); err != nil || change != statuslineAdded {
		t.Errorf("%v %v", change, err)
	}
}

// The backup stays the user's own file, however often prism writes.
func TestStatuslineBackupIsTheUsersFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	path, err := statuslineSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	const mine = `{"segments":["model","mine"]}`
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, nil, {"--remove"}} {
		if err := setupStatusline(args); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path + ".bak"); string(b) != mine {
			t.Errorf("after %v the backup is %s", args, b)
		}
	}
	// The user's file again, edited since: a new copy, beside the first.
	const edited = `{"segments":["model","edited"]}`
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setupStatusline(nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".bak"); string(b) != mine {
		t.Errorf("the first backup was replaced: %s", b)
	}
	if copies, _ := filepath.Glob(path + ".bak-*"); len(copies) != 1 {
		t.Errorf("backups beside the first: %v", copies)
	}
}

func TestStatuslineWriteLeavesANewerFileAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"segments":["newer"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeStatuslineSettings(path, []byte(`{"segments":["older"]}`), map[string]any{"segments": []any{}}, false, "")
	if !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("err = %v, want errChangedMeanwhile", err)
	}
}
