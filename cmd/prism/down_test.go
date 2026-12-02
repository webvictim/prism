//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/state"
)

// `prism down` stops the daemon state.json names and nothing else. After
// a reboot without `prism down` that pid can belong to any process, and
// down used to SIGTERM it.
func TestDownStopsOnlyAPrismDaemon(t *testing.T) {
	fake := buildFakeTbot(t)
	daemon := filepath.Join(filepath.Dir(fake), "prism")
	if err := os.Link(fake, daemon); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		argv        []string
		wantStopped bool
	}{
		{[]string{daemon, daemonArg}, true},
		{[]string{"sleep", "30"}, false},
	} {
		t.Run(filepath.Base(tt.argv[0]), func(t *testing.T) {
			sb := newSandbox(t)
			sb.fake(t, "tsh", "exit 0\n")
			p := exec.Command(tt.argv[0], tt.argv[1:]...)
			if err := p.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { _ = p.Wait(); close(exited) }()
			t.Cleanup(func() { _ = p.Process.Kill() })
			if err := state.Save(&state.State{LocalPort: closedPort(t), DaemonPID: p.Process.Pid, CreatedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}

			if run := sb.prism(t, false, "down"); run.code != 0 {
				t.Fatalf("prism down: exit %d\n%s", run.code, run.stderr)
			}
			stopped := false
			select {
			case <-exited:
				stopped = true
			case <-time.After(time.Second):
			}
			if stopped != tt.wantStopped {
				t.Errorf("%v: stopped = %v, want %v", tt.argv, stopped, tt.wantStopped)
			}
		})
	}
}
