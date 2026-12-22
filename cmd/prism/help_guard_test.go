package main

import (
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestWantsHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"--dir", "x", "--help"}} {
		if !wantsHelp(args) {
			t.Errorf("wantsHelp(%v) = false, want true", args)
		}
	}
	for _, args := range [][]string{nil, {}, {"--dir", "x"}, {"--helpful"}, {"nohelp"}} {
		if wantsHelp(args) {
			t.Errorf("wantsHelp(%v) = true, want false", args)
		}
	}
}

// Every command that guards on wantsHelp needs text to print, or the
// guard silently dumps the whole usage instead.
func TestCommandHelpCoversGuardedCommands(t *testing.T) {
	for _, name := range []string{"down", "install", "uninstall"} {
		text, ok := commandHelp[name]
		if !ok {
			t.Errorf("no help text for %q", name)
			continue
		}
		if len(text) < 40 {
			t.Errorf("help for %q is too thin to be useful: %q", name, text)
		}
	}
}

// The bug this guards: `prism install --help` used to install, and
// `prism uninstall --help` used to uninstall. Asking for help must
// leave the machine alone.
//
// install is the safe one to exercise — on macOS it only writes a
// file, where uninstall would talk to the real launchd and could stop
// the daemon running this test.
func TestInstallHelpWritesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	if err := cmdInstall([]string{"--help"}); err != nil {
		t.Fatalf("cmdInstall --help = %v, want it to print help and return", err)
	}

	for _, definition := range []string{
		filepath.Join(home, "Library", "LaunchAgents", "com.prism.daemon.plist"),
		filepath.Join(home, ".config", "systemd", "user", "prism.service"),
	} {
		if _, err := os.Stat(definition); err == nil {
			t.Errorf("asking for help installed %s", definition)
		}
	}
}

// A bare `help` after a command is a request for help too. `prism beam
// end help` ended this repository's beams, `prism setup beams help`
// switched recording on and `prism login help` ran `tsh login help`.
func TestHelpWordAfterACommandDoesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir) // no tsh to run
	for _, c := range []struct {
		run  func([]string) error
		args []string
	}{
		{cmdBeam, []string{"end", "help"}},
		{cmdBeam, []string{"start", "help"}},
		{cmdBeam, []string{"test", "help"}},
		{cmdSetup, []string{"beams", "help"}},
		{cmdLogin, []string{"help"}},
		{cmdLogin, []string{"--help"}},
		{cmdMove, []string{"help"}},
	} {
		if err := c.run(c.args); err != nil && !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%v: %v, want help", c.args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "prism", "config.json")); err == nil {
		t.Error("asking for help wrote the config")
	}
}

// everyCommand lists each command line prism dispatches, subcommands
// included, read from the source so that a new one is covered without
// anyone adding it here. Left out: the launchers, whose arguments are the
// tool's; status, which ignores its arguments on purpose
// (statusWantsJSON); and prism's own version and help words.
func everyCommand(t *testing.T) [][]string {
	t.Helper()
	skip := []string{"claude", "codex", "opencode", "pi", "exec", "status",
		"version", "--version", "-v", "help", "--help", "-h"}
	subs := map[string][]string{
		"beam":    switchCases(t, "beam.go", "cmdBeam", "args[0]"),
		"breaker": switchCases(t, "breaker_cmd.go", "cmdBreaker", "args[0]"),
		"config":  switchCases(t, "config.go", "cmdConfig", "args[0]"),
		"tbot":    switchCases(t, "tbot.go", "cmdTbot", "args[0]"),
	}
	for _, tool := range setupTools {
		subs["setup"] = append(subs["setup"], tool.name)
	}
	var all [][]string
	for _, name := range dispatchedSubcommands(t) {
		if slices.Contains(skip, name) {
			continue
		}
		all = append(all, []string{name})
		for _, sub := range subs[name] {
			if !slices.Contains(skip, sub) {
				all = append(all, []string{name, sub})
			}
		}
	}
	if len(all) < 25 {
		t.Fatalf("found only %d commands: %v", len(all), all)
	}
	return all
}

// Asking for help, or mistyping an argument, changes nothing and runs
// nothing, for every command prism has. `prism config clear --help`
// deleted the config, `prism up help` started prism, and `prism setup
// statusline remove` installed the segments.
func TestNoCommandActsOnHelpOrAStrayArgument(t *testing.T) {
	sb := newSandbox(t)
	sb.running(t)
	calls := filepath.Join(sb.bin, "calls")
	for _, tool := range []string{"tsh", "tctl", "tbot", "launchctl", "systemctl", "loginctl", "journalctl", "claude", "opencode", "pi"} {
		sb.fake(t, tool, `echo "`+tool+` $*" >> "`+calls+`"`+"\nexit 1\n")
	}
	home := filepath.Dir(sb.bin)
	sb.prism(t, false, "config", "show") // writes the once-per-machine marker any command does (keepBetaBeamMode)
	before := snapshotTree(t, home)

	// Together, since there are over a hundred: what one of them changed is
	// looked for at the end, and the fake tools log who was called.
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	check := func(args []string, wantOK bool) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			run := sb.prism(t, false, args...)
			line := strings.Join(args, " ")
			if ok := run.code == 0; ok != wantOK {
				t.Errorf("prism %s: exit %d\n%s", line, run.code, run.stderr)
			}
			if len(run.stderr)+len(run.stdout) < 40 {
				t.Errorf("prism %s said only %q", line, run.stderr+run.stdout)
			}
		})
	}
	for _, cmd := range everyCommand(t) {
		check(append(slices.Clone(cmd), "--help"), true)
		check(append(slices.Clone(cmd), "help"), true)
		// login hands its arguments to tsh, and move's is a cluster.
		if cmd[0] != "login" && cmd[0] != "move" {
			check(append(slices.Clone(cmd), "stray"), false)
		}
	}
	check([]string{"config", "set", "proxy", "--help"}, true)
	check([]string{"config", "clear", "stray", "words"}, false)
	check([]string{"setup", "pi", "stray", "--overwrite"}, false)
	check([]string{"test", "openai", "--stream", "anthropic"}, false)
	wg.Wait()
	if after := snapshotTree(t, home); after != before {
		t.Errorf("one of them changed something:\n%s\nbefore:\n%s", after, before)
	}
}

// snapshotTree is every file under dir with its contents, so a fake tool
// that logged a call shows up too.
func snapshotTree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if filepath.Dir(path) == filepath.Join(dir, "bin") && d.Name() != "calls" {
			body = nil
		}
		b.WriteString(path + "\n" + string(body) + "\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Every flag set goes through parseFlags (or parseFlagsBefore, where
// arguments may follow), so that no command can ignore part of its
// command line, and none exits the process on its own.
func TestFlagsAreParsedStrictly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`\bfs(et)?\.Parse\(|flag\.ExitOnError`)
	for _, f := range files {
		// move takes its cluster before or after its flags: parseMoveArgs.
		if strings.HasSuffix(f, "_test.go") || f == "help.go" || f == "move.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := direct.Find(b); m != nil {
			t.Errorf("%s uses %s; use parseFlags(fs, args)", f, m)
		}
	}
}

func TestExitCode(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code int
		says string
	}{
		{nil, 0, ""},
		{flag.ErrHelp, 0, ""},
		{usageError(""), 2, ""},
		{usageError("up: unexpected argument"), 2, "prism: up: unexpected argument\n"},
		{errors.New("it broke"), 1, "prism: it broke\n"},
	} {
		var out strings.Builder
		if code := exitCode(tt.err, &out); code != tt.code || out.String() != tt.says {
			t.Errorf("exitCode(%v) = %d, %q; want %d, %q", tt.err, code, out.String(), tt.code, tt.says)
		}
	}
}
