package main

import (
	"path/filepath"
	"testing"

	"github.com/webvictim/prism/internal/config"
)

// The documented first bootstrap: nothing configured, the cluster from
// --proxy. `prism up` and every tsh call after it need that cluster.
func TestBootstrapRecordsTheCluster(t *testing.T) {
	root, _ := fakeTeleport(t, "")
	if err := cmdTbotBootstrap([]string{"--dir", filepath.Join(root, "tbot"), "--proxy", "a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy != "a.example.com:443" {
		t.Errorf("config proxy = %q after bootstrapping on a.example.com:443", cfg.Proxy)
	}
}
