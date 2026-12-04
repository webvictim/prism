package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/tshwrap"
)

// `prism up --proxy B` on a machine set for A logs in to B's apps, the
// cluster the daemon then starts on.
func TestUpProxyFlagReachesAppLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell fixtures")
	}
	root := t.TempDir()
	log := filepath.Join(root, "tsh.log")
	// Failing the login stops cmdUp before it starts a daemon.
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(root, "tsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "cfg"))
	t.Setenv("TELEPORT_PROXY", "")
	if err := config.Save(&config.Config{Proxy: "cluster-a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	applyConfigEnv()
	t.Cleanup(func() { tshwrap.SetProxy("") })

	if err := cmdUp([]string{"--proxy", "cluster-b.example.com:443", "--tsh", "--port", "17999"}); err == nil {
		t.Fatal("cmdUp succeeded with a tsh that refuses every login")
	}
	// With no login there, the first thing it does is log in there.
	b, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if last := lines[len(lines)-1]; last != "--proxy=cluster-b.example.com:443 login --ttl=1800" {
		t.Errorf("tsh ran as `tsh %s`, want a login to cluster-b for prism's 30 hours", last)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "--proxy=cluster-b.example.com:443 ") {
			t.Errorf("tsh %s isn't aimed at cluster-b", l)
		}
	}
}

// Two `prism up` at once both started a daemon, and state.json could end
// up naming the one that lost the router port. The second has to wait
// for the first, and then finds its daemon.
func TestUpWaitsForAnotherUp(t *testing.T) {
	sb := newSandbox(t)
	sb.fake(t, "tsh", "exit 1\n") // stops `prism up` at its first step
	unlock, err := lockUp()
	if err != nil {
		t.Fatal(err)
	}
	const held = 500 * time.Millisecond
	time.AfterFunc(held, unlock)

	start := time.Now()
	run := sb.prism(t, false, "up")
	if d := time.Since(start); d < held {
		t.Errorf("prism up finished in %s while another held the lock for %s", d, held)
	}
	if !strings.Contains(run.stderr, "prism: logging in to Teleport") {
		t.Errorf("prism up did not carry on once the lock was free; stderr:\n%s", run.stderr)
	}
}
