//go:build !windows

package tshwrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `prism down` logs out of the configured cluster's apps, not those of
// whichever cluster the shell last logged into.
func TestAppLogoutNamesTheCluster(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(dir, "tsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	SetProxy("cluster-a.example.com:443")
	defer SetProxy("")

	AppLogout("anthropic")
	b, _ := os.ReadFile(log)
	if got := strings.TrimSpace(string(b)); got != "--proxy=cluster-a.example.com:443 app logout anthropic" {
		t.Errorf("AppLogout ran `tsh %s`", got)
	}
}
