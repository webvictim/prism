package main

import (
	"slices"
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
