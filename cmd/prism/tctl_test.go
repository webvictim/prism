package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Resources landing on the wrong cluster is the expensive mistake here,
// so every tctl call prism makes names the cluster.
func TestTctlArgs(t *testing.T) {
	want := []string{"--auth-server=cluster.example.com:443", "bots", "rm", "prism-bot-gaia"}
	if got, err := tctlArgs("cluster.example.com:443", "bots", "rm", "prism-bot-gaia"); err != nil || !slices.Equal(got, want) {
		t.Errorf("tctlArgs = %v, %v, want %v", got, err, want)
	}
	// A proxy written without a port is a normal thing to find in
	// prism's config, and not something tctl accepts.
	if got, _ := tctlArgs("cluster.example.com", "status"); len(got) == 0 || got[0] != "--auth-server=cluster.example.com:443" {
		t.Errorf("tctlArgs = %v, want the default port added", got)
	}
	// With nothing configured, tctl would act on the shell's last login.
	if got, err := tctlArgs("", "status"); err == nil {
		t.Errorf("tctlArgs with no proxy = %v, want a refusal", got)
	}
}

func TestWithDefaultPort(t *testing.T) {
	for in, want := range map[string]string{
		"cluster.example.com":      "cluster.example.com:443",
		"cluster.example.com:443":  "cluster.example.com:443",
		"cluster.example.com:3080": "cluster.example.com:3080",
		"":                         "",
	} {
		if got := withDefaultPort(in); got != want {
			t.Errorf("withDefaultPort(%q) = %q, want %q", in, got, want)
		}
	}
}

// tctl must use the tsh login, never a local agent's /etc/teleport.yaml,
// which is root-only and stops tctl outright.
func TestTctlEnv(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("TELEPORT_CONFIG_FILE", "")
	want := "TELEPORT_CONFIG_FILE=" + filepath.Join(cfg, "prism", "tctl-client.yaml")
	env := tctlEnv() // the prism config dir doesn't exist yet
	if env[len(env)-1] != want {
		t.Fatalf("last env entry = %q, want %q", env[len(env)-1], want)
	}
	data, err := os.ReadFile(strings.TrimPrefix(want, "TELEPORT_CONFIG_FILE="))
	if err != nil || !strings.Contains(string(data), "enabled: false") {
		t.Errorf("client config = %q, %v; want auth_service disabled", data, err)
	}

	t.Setenv("TELEPORT_CONFIG_FILE", "/theirs.yaml")
	if slices.Contains(tctlEnv(), want) {
		t.Error("a TELEPORT_CONFIG_FILE the user set must be left alone")
	}
}
