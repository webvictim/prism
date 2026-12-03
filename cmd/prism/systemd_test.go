//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The unit renderer and the reader serviceStale uses have to agree: if
// they drift, prism either rewrites a current unit on every `prism up`
// or never notices a stale one.
func TestUnitFileProgramRoundTrip(t *testing.T) {
	const program = "/home/linuxbrew/.linuxbrew/opt/prism/bin/prism"
	unit := unitFile(program)
	if got := execStartProgram(unit); got != program {
		t.Errorf("execStartProgram(unitFile(...)) = %q, want %q", got, program)
	}
	if s := programPathStale(execStartProgram(unit), program); s.stale() {
		t.Errorf("freshly rendered unit reads as stale: %s", s.Reason)
	}
}

// An installed service can be active with no session recorded: after
// `prism down`, a login starts a daemon that finds no state. Launching a
// tool then read the missing state and crashed, and `prism up` said
// prism was already running. Both now bring prism up.
func TestLaunchWithAnActiveServiceAndNoState(t *testing.T) {
	sb := newSandbox(t)
	sb.fake(t, "systemctl", "exit 0\n") // the user bus answers, and prism.service is active
	sb.fake(t, "loginctl", "exit 0\n")
	sb.fake(t, "tsh", "exit 1\n") // stops `prism up` at its first step
	sb.fake(t, "tool", "exit 0\n")
	program, err := serviceProgramPath()
	if err != nil {
		t.Fatal(err)
	}
	unit, err := unitPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte(unitFile(program)), 0o600); err != nil {
		t.Fatal(err)
	}

	run := sb.prism(t, false, "exec", "tool")
	if strings.Contains(run.stderr, "panic") || strings.Contains(run.stderr, "already running") {
		t.Fatalf("exit %d; stderr:\n%s", run.code, run.stderr)
	}
	if !strings.Contains(run.stderr, "prism: logging into anthropic app") {
		t.Errorf("prism did not go on to bring itself up; stderr:\n%s", run.stderr)
	}
}
