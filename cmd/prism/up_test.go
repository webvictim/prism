package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	b, _ := os.ReadFile(log)
	if got := strings.TrimSpace(string(b)); !strings.HasPrefix(got, "--proxy=cluster-b.example.com:443 app login") {
		t.Errorf("tsh ran as `tsh %s`, want the app login aimed at cluster-b", got)
	}
}
