//go:build !windows

package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/logfile"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
)

// tbotSession is a session runTbotDaemon can start: a tbot directory with
// a sidecar, free ports, and a fake tbot first on PATH.
func tbotSession(t *testing.T) *state.State {
	t.Helper()
	bin := buildFakeTbot(t)
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := tbot.SaveSidecar(dir, &tbot.SidecarConfig{ProxyServer: "example.invalid:443", TokenName: "t", RegistrationSecret: "x"}); err != nil {
		t.Fatal(err)
	}
	return &state.State{
		LocalPort:      closedPort(t),
		AnthropicPort:  closedPort(t),
		OpenAIPort:     closedPort(t),
		IdentitySource: state.IdentitySourceTbot,
		TbotDir:        dir,
	}
}

// sessionTbots returns the pids of the tbots running s's tbot.yaml.
func sessionTbots(s *state.State) []int {
	procs, _ := tbotProcesses()
	return tbotsOnConfig(procs, tbot.TbotYAMLPath(s.TbotDir))
}

// Two daemons started together used to both start tbot, and two tbots on
// one identity get its join token locked. The router port is what tells
// the second one the first is there, so it has to be taken before tbot
// starts.
func TestTbotDaemonWithItsPortTakenStartsNoTbot(t *testing.T) {
	s := tbotSession(t)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.LocalPort))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := runTbotDaemon(ctx, s, log.New(io.Discard, "", 0), nil, "", nil, false, daemonDeps{}); err == nil {
		t.Fatal("runTbotDaemon started with its router port taken")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if pids := sessionTbots(s); len(pids) > 0 {
			t.Fatalf("a daemon that could not bind its router port started tbot (pid %v)", pids)
		}
	}
}

// The daemon used to return on shutdown without waiting for its tbot to
// be stopped, so tbot could outlive it. `prism tbot reset` deletes tbot's
// storage as soon as `prism down` returns.
func TestTbotDaemonStopsTbotBeforeReturning(t *testing.T) {
	s := tbotSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runTbotDaemon(ctx, s, log.New(io.Discard, "", 0), nil, "", nil, false, daemonDeps{}) }()

	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the daemon never started tbot")
		}
		if pids := sessionTbots(s); len(pids) > 0 {
			pid = pids[0]
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runTbotDaemon: %v", err)
	}
	if processAlive(pid) {
		t.Errorf("runTbotDaemon returned while its tbot (pid %d) was still running", pid)
	}
}

// `prism down` deletes the state and leaves an installed service, so the
// next login starts a daemon with nothing to run. It has to exit 0:
// systemd and launchd restart a failure forever.
func TestDaemonWithoutStateExitsCleanly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := cmdDaemon(nil); err != nil {
		t.Errorf("cmdDaemon with no state file = %v, want nil", err)
	}
}

// A daemon started by hand from a shell under a user unit (tmux, a
// terminal) inherits JOURNAL_STREAM. It used to log to stderr, which
// `prism up` points at crash.log, so `prism logs` and doctor found
// nothing.
func TestDaemonOutsideItsServiceLogsToItsLogFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("JOURNAL_STREAM", "8:12345")
	// A session the daemon gives up on straight after its first log line.
	if err := state.Save(&state.State{LocalPort: 1, AnthropicPort: 2, OpenAIPort: 3, IdentitySource: state.IdentitySourceTbot}); err != nil {
		t.Fatal(err)
	}
	if err := cmdDaemon(nil); err == nil {
		t.Fatal("cmdDaemon ran a tbot session with no tbot directory")
	}
	logDir, err := state.DaemonLogDir()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(logfile.CurrentPath(logDir)); err != nil || !strings.Contains(string(b), "daemon starting") {
		t.Errorf("daemon log %s has no startup line (err %v): %q", logfile.CurrentPath(logDir), err, b)
	}
}

// A config.json that doesn't parse, such as a hand edit's trailing comma,
// stops the daemon: running on without it would mean beam_mode off, and a
// machine set to record would send its inference unrecorded.
func TestDaemonRefusesAConfigThatDoesNotParse(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if err := os.MkdirAll(filepath.Join(cfg, "prism"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "prism", "config.json"), []byte(`{"beam_mode":"required",}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A session the daemon would otherwise give up on later, for want of
	// a tbot directory.
	s := &state.State{LocalPort: 1, AnthropicPort: 2, OpenAIPort: 3, IdentitySource: state.IdentitySourceTbot}
	if err := runDaemon(s, log.New(io.Discard, "", 0)); err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("runDaemon with a config that doesn't parse = %v, want the parse error", err)
	}
}
