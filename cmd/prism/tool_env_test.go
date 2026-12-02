package main

import (
	"slices"
	"strings"
	"testing"
)

// envValue returns the value of key in env, and whether it was present.
// Later entries win, matching how exec applies a duplicated variable.
func envValue(env []string, key string) (string, bool) {
	value, found := "", false
	for _, kv := range env {
		if after, ok := strings.CutPrefix(kv, key+"="); ok {
			value, found = after, true
		}
	}
	return value, found
}

func TestToolEnvEndpoints(t *testing.T) {
	const port = 7331

	for _, tt := range []struct {
		name         string
		tool         string
		forwardProxy bool
		auth         claudeAuthPlan
		want         map[string]string // key -> value, "" means must be absent
	}{
		{
			name: "claude gets the base URL and no anthropic credential",
			tool: "claude",
			want: map[string]string{
				"ANTHROPIC_BASE_URL":   "http://127.0.0.1:7331",
				"OPENAI_BASE_URL":      "http://127.0.0.1:7331/v1",
				"OPENAI_API_KEY":       "teleport",
				"ANTHROPIC_API_KEY":    "",
				"ANTHROPIC_AUTH_TOKEN": "",
				"HTTPS_PROXY":          "",
			},
		},
		{
			// The gate Claude Code applies before sending anything is
			// satisfied by a token, never by an API key: an env
			// ANTHROPIC_API_KEY raises an onboarding prompt that
			// defaults to refusing it.
			name: "claude gets a dummy gateway token, not an api key",
			tool: "claude",
			auth: claudeAuthPlan{GatewayToken: true},
			want: map[string]string{
				"ANTHROPIC_BASE_URL":   "http://127.0.0.1:7331",
				"ANTHROPIC_AUTH_TOKEN": "teleport",
				"ANTHROPIC_API_KEY":    "",
			},
		},
		{
			name:         "claude in forward-proxy mode can have both proxy and token",
			tool:         "claude",
			forwardProxy: true,
			auth:         claudeAuthPlan{GatewayToken: true},
			want: map[string]string{
				"HTTPS_PROXY":          "http://127.0.0.1:7331",
				"NODE_EXTRA_CA_CERTS":  "/tmp/ca.pem",
				"ANTHROPIC_AUTH_TOKEN": "teleport",
				"ANTHROPIC_BASE_URL":   "",
				"ANTHROPIC_API_KEY":    "",
			},
		},
		{
			name: "codex matches claude",
			tool: "codex",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://127.0.0.1:7331",
				"OPENAI_API_KEY":     "teleport",
				"ANTHROPIC_API_KEY":  "",
			},
		},
		{
			// OpenCode only registers a provider whose catalog env var is
			// set, so without a dummy key its Anthropic models vanish.
			name: "opencode also gets a dummy anthropic key",
			tool: "opencode",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://127.0.0.1:7331",
				"ANTHROPIC_API_KEY":  "teleport",
				"OPENAI_BASE_URL":    "http://127.0.0.1:7331/v1",
				"OPENAI_API_KEY":     "teleport",
			},
		},
		{
			// A key makes Pi list that provider's whole built-in catalog.
			// prism's providers in models.json carry their own, and the
			// catalog refresh gets dummy keys separately (piCatalogEnv).
			name: "pi gets no dummy keys",
			tool: "pi",
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://127.0.0.1:7331",
				"ANTHROPIC_API_KEY":  "",
				"OPENAI_BASE_URL":    "http://127.0.0.1:7331/v1",
				"OPENAI_API_KEY":     "",
			},
		},
		{
			name:         "claude in forward-proxy mode swaps base URL for a proxy",
			tool:         "claude",
			forwardProxy: true,
			want: map[string]string{
				"HTTPS_PROXY":         "http://127.0.0.1:7331",
				"NODE_EXTRA_CA_CERTS": "/tmp/ca.pem",
				"OPENAI_BASE_URL":     "http://127.0.0.1:7331/v1",
				"ANTHROPIC_BASE_URL":  "",
				"ANTHROPIC_API_KEY":   "",
			},
		},
		{
			// The forward-proxy gate is claude-only, so opencode keeps the
			// base URL even with the mode enabled.
			name:         "opencode ignores forward-proxy mode",
			tool:         "opencode",
			forwardProxy: false, // runToolWithPrism resolves this per tool
			want: map[string]string{
				"ANTHROPIC_BASE_URL": "http://127.0.0.1:7331",
				"ANTHROPIC_API_KEY":  "teleport",
				"HTTPS_PROXY":        "",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := toolEnv(tt.tool, port, tt.forwardProxy, "/tmp/ca.pem", tt.auth, nil)
			for key, want := range tt.want {
				got, found := envValue(env, key)
				if want == "" {
					if found {
						t.Errorf("%s = %q, want it unset", key, got)
					}
					continue
				}
				if !found {
					t.Errorf("%s is unset, want %q", key, want)
				} else if got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

// Inherited endpoint and credential variables must not leak through: a
// real key in the caller's shell would otherwise be forwarded to the
// gateway, which rejects it.
func TestToolEnvStripsInheritedVars(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin",
		"ANTHROPIC_API_KEY=sk-ant-real",
		"ANTHROPIC_BASE_URL=https://api.anthropic.com",
		"ANTHROPIC_AUTH_TOKEN=oauth-token",
		"OPENAI_BASE_URL=https://api.openai.com/v1",
		"OPENAI_API_KEY=sk-openai-real",
		"HOME=/home/gus",
	}

	env := toolEnv("claude", 7331, false, "", claudeAuthPlan{}, environ)

	for _, unwanted := range []string{
		"ANTHROPIC_API_KEY=sk-ant-real",
		"ANTHROPIC_BASE_URL=https://api.anthropic.com",
		"ANTHROPIC_AUTH_TOKEN=oauth-token",
		"OPENAI_BASE_URL=https://api.openai.com/v1",
		"OPENAI_API_KEY=sk-openai-real",
	} {
		if slices.Contains(env, unwanted) {
			t.Errorf("inherited %q survived", unwanted)
		}
	}
	if _, found := envValue(env, "ANTHROPIC_AUTH_TOKEN"); found {
		t.Error("ANTHROPIC_AUTH_TOKEN should be dropped entirely, not replaced")
	}

	// With the gateway token wanted, the user's real token is still
	// gone — prism's dummy replaces it rather than riding alongside.
	withToken := toolEnv("claude", 7331, false, "", claudeAuthPlan{GatewayToken: true}, environ)
	if got, _ := envValue(withToken, "ANTHROPIC_AUTH_TOKEN"); got != claudeGatewayToken {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want prism's %q", got, claudeGatewayToken)
	}
	if slices.Contains(withToken, "ANTHROPIC_AUTH_TOKEN=oauth-token") {
		t.Error("inherited ANTHROPIC_AUTH_TOKEN survived alongside prism's")
	}

	// Unrelated variables are preserved.
	for _, want := range []string{"PATH=/usr/bin", "HOME=/home/gus"} {
		if !slices.Contains(env, want) {
			t.Errorf("%q was dropped", want)
		}
	}
}

// Claude Code must use its local auto mode classifier: the gateway never
// returns server-side verdicts, and in forward-proxy mode Claude Code has
// no fallback without this. Other tools don't get the variable, and a
// user's explicit setting wins.
func TestToolEnvDisablesServerClassifierForClaude(t *testing.T) {
	for _, forwardProxy := range []bool{false, true} {
		env := toolEnv("claude", 7331, forwardProxy, "/tmp/ca.pem", claudeAuthPlan{}, nil)
		if got, _ := envValue(env, autoModeServerEnv); got != "0" {
			t.Errorf("forwardProxy=%v: %s = %q, want 0", forwardProxy, autoModeServerEnv, got)
		}
	}
	if _, found := envValue(toolEnv("codex", 7331, false, "", claudeAuthPlan{}, nil), autoModeServerEnv); found {
		t.Errorf("codex got %s, want it unset", autoModeServerEnv)
	}
	env := toolEnv("claude", 7331, false, "", claudeAuthPlan{}, []string{autoModeServerEnv + "=1"})
	if got, _ := envValue(env, autoModeServerEnv); got != "1" {
		t.Errorf("%s = %q, want the user's 1 preserved", autoModeServerEnv, got)
	}
}

// Only forward-proxy mode may clear an inherited proxy: otherwise a
// user's corporate HTTPS_PROXY has to keep working.
func TestToolEnvPreservesInheritedProxyOutsideForwardMode(t *testing.T) {
	environ := []string{"HTTPS_PROXY=http://corp:3128", "NODE_EXTRA_CA_CERTS=/corp/ca.pem"}

	kept := toolEnv("opencode", 7331, false, "", claudeAuthPlan{}, environ)
	if got, _ := envValue(kept, "HTTPS_PROXY"); got != "http://corp:3128" {
		t.Errorf("HTTPS_PROXY = %q, want the inherited corporate proxy", got)
	}
	if got, _ := envValue(kept, "NODE_EXTRA_CA_CERTS"); got != "/corp/ca.pem" {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q, want the inherited value", got)
	}

	replaced := toolEnv("claude", 7331, true, "/tmp/ca.pem", claudeAuthPlan{}, environ)
	if got, _ := envValue(replaced, "HTTPS_PROXY"); got != "http://127.0.0.1:7331" {
		t.Errorf("HTTPS_PROXY = %q, want prism's proxy", got)
	}
	if got, _ := envValue(replaced, "NODE_EXTRA_CA_CERTS"); got != "/tmp/ca.pem" {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q, want prism's CA", got)
	}
}

// Platform mode is the shape a Teleport beam runs: a third-party
// provider pointed at the router and *no* Anthropic credential. Both
// halves matter — a sign-in pin refuses any credential, whatever
// provider sits alongside it.
func TestToolEnvPlatformMode(t *testing.T) {
	environ := []string{
		"ANTHROPIC_API_KEY=sk-ant-real",
		"ANTHROPIC_AUTH_TOKEN=oauth-token",
		claudePlatformBaseURLEnv + "=http://127.0.0.1:1/stale",
		claudePlatformEnv + "=0",
	}
	env := toolEnv("claude", 7331, false, "", claudeAuthPlan{Platform: true}, environ)

	for key, want := range map[string]string{
		claudePlatformEnv:         "1",
		claudePlatformSkipAuthEnv: "1",
		claudePlatformBaseURLEnv:  "http://127.0.0.1:7331",
	} {
		if got, _ := envValue(env, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, unwanted := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		if got, found := envValue(env, unwanted); found {
			t.Errorf("%s = %q, want it unset in platform mode", unwanted, got)
		}
	}
	// An inherited value must not survive to aim Claude Code at a stale
	// port, nor to turn the provider off after prism picked it.
	if slices.Contains(env, claudePlatformBaseURLEnv+"=http://127.0.0.1:1/stale") {
		t.Error("inherited platform base URL survived")
	}
	if slices.Contains(env, claudePlatformEnv+"=0") {
		t.Error("inherited platform switch survived")
	}

	// And without platform mode the variables are gone entirely, so a
	// shell that once ran `eval $(prism env)` on a pinned machine can't
	// leave them behind on an unpinned one.
	off := toolEnv("claude", 7331, false, "", claudeAuthPlan{GatewayToken: true}, environ)
	for _, key := range []string{claudePlatformEnv, claudePlatformSkipAuthEnv, claudePlatformBaseURLEnv} {
		if got, found := envValue(off, key); found {
			t.Errorf("%s = %q, want it unset outside platform mode", key, got)
		}
	}
}
