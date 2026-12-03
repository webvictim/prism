package main

import (
	"os"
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
// which is root-only and stops tctl outright. An empty TELEPORT_CONFIG_FILE
// means no config file to tctl.
func TestTctlEnv(t *testing.T) {
	os.Unsetenv("TELEPORT_CONFIG_FILE")
	t.Cleanup(func() { os.Unsetenv("TELEPORT_CONFIG_FILE") })
	if env := tctlEnv(); env[len(env)-1] != "TELEPORT_CONFIG_FILE=" {
		t.Fatalf("last env entry = %q, want an empty TELEPORT_CONFIG_FILE", env[len(env)-1])
	}
	for _, theirs := range []string{"/theirs.yaml", ""} {
		t.Setenv("TELEPORT_CONFIG_FILE", theirs)
		if n := len(slices.DeleteFunc(tctlEnv(), func(e string) bool { return !strings.HasPrefix(e, "TELEPORT_CONFIG_FILE=") })); n != 1 {
			t.Errorf("TELEPORT_CONFIG_FILE=%q of the user's: %d entries, want theirs alone", theirs, n)
		}
	}
}
