package main

import (
	"slices"
	"strings"
	"testing"
)

func TestCodexConfigArgsPlacement(t *testing.T) {
	provider := codexProviderOverride(7331)
	overrides := []string{"-c", provider, "-c", "model_provider=prism"}

	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{
			// Nothing to land after: the root list is the only one.
			name: "no arguments",
			want: overrides,
		},
		{
			// codex 0.155 and older throw the root-level list away once
			// the subcommand has one of its own, so prism's overrides
			// have to join that list rather than sit above it.
			name: "after the subcommand",
			args: []string{"exec", "--skip-git-repo-check", "say hi"},
			want: append(append([]string{"exec"}, overrides...), "--skip-git-repo-check", "say hi"),
		},
		{
			// A bare prompt is a root-level positional; `-c` after it
			// still parses (checked on 0.145, 0.155 and 0.165).
			name: "after a bare prompt",
			args: []string{"explain this repo"},
			want: append([]string{"explain this repo"}, overrides...),
		},
		{
			name: "flags only, no subcommand",
			args: []string{"--model", "gpt-nonsense"},
			want: append([]string{"--model", "gpt-nonsense"}, overrides...),
		},
		{
			// The user's own -c value must not be mistaken for the
			// subcommand, or the overrides land above `exec` and 0.155
			// drops them.
			name: "a user override before the subcommand",
			args: []string{"-c", "model_reasoning_effort=high", "exec", "say hi"},
			want: append(append([]string{"-c", "model_reasoning_effort=high", "exec"}, overrides...), "say hi"),
		},
		{
			// Everything after `--` is the prompt, so the overrides go in front of it.
			name: "before --",
			args: []string{"--", "-1 is wrong, fix it"},
			want: append(slices.Clone(overrides), "--", "-1 is wrong, fix it"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := codexConfigArgsIn(7331, "", "", tt.args)
			if !slices.Equal(got, tt.want) {
				t.Errorf("codexConfigArgsIn() =\n  %q\nwant\n  %q", got, tt.want)
			}
		})
	}
}

func TestCodexProviderOverride(t *testing.T) {
	override := codexProviderOverride(9999)
	if !strings.Contains(override, "http://127.0.0.1:9999/v1") {
		t.Errorf("base_url does not point at the router port: %q", override)
	}
	// prism's router has no WebSocket support, and codex's built-in
	// openai provider opens one to api.openai.com that no base URL
	// redirects. This is what keeps it on HTTPS.
	if !strings.Contains(override, "supports_websockets=false") {
		t.Errorf("websockets not disabled: %q", override)
	}
	if !strings.HasPrefix(override, "model_providers.prism={") {
		t.Errorf("not a model_providers override: %q", override)
	}
}

// The user's own `-c` has to be able to win, which is the escape hatch
// for anyone who wants codex pointed somewhere else. codex applies them
// in order and the last value for a key is the one used.
func TestCodexConfigArgsLetsUserOverridesFollow(t *testing.T) {
	args := codexConfigArgsIn(7331, "", "", []string{"exec", "-c", "model_provider=openai", "say hi"})
	theirs := slices.Index(args, "model_provider=openai")
	ours := slices.Index(args, "model_provider=prism")
	if theirs < 0 || ours < 0 || theirs < ours {
		t.Errorf("user override does not come last: %q", args)
	}
}

func TestCodexCatalogOverride(t *testing.T) {
	path := `C:\Users\test user\prism\models.json`
	args := codexConfigArgsIn(7331, path, "", []string{"exec", "-c", `model_catalog_json="custom.json"`})
	ours := slices.Index(args, `model_catalog_json="C:\\Users\\test user\\prism\\models.json"`)
	theirs := slices.Index(args, `model_catalog_json="custom.json"`)
	if ours < 0 || theirs < ours {
		t.Fatalf("catalog override missing, incorrectly escaped, or after user's override: %q", args)
	}
}

func TestCodexProviderCarriesWorkspace(t *testing.T) {
	got := codexProviderOverrideWith(7331, `/Users/me/my "repo"`, "")
	if !strings.Contains(got, `http_headers={"X-Prism-Workspace"="/Users/me/my \"repo\""}`) {
		t.Errorf("override = %s", got)
	}
	if strings.Contains(codexProviderOverrideWith(7331, "", ""), "http_headers") {
		t.Error("headers added with no workspace")
	}
}

func TestClaudeWorkspaceHeaderKeepsUsersHeaders(t *testing.T) {
	env := withClaudeWorkspaceHeader([]string{"A=1", "ANTHROPIC_CUSTOM_HEADERS=X-Mine: yes\nX-Prism-Workspace: /old"}, "/repo")
	if !slices.Contains(env, "ANTHROPIC_CUSTOM_HEADERS=X-Mine: yes\nX-Prism-Workspace: /repo") {
		t.Errorf("env = %q", env)
	}
	if env := withClaudeWorkspaceHeader([]string{"A=1"}, "/repo"); !slices.Contains(env, "ANTHROPIC_CUSTOM_HEADERS=X-Prism-Workspace: /repo") {
		t.Errorf("env = %q", env)
	}
}
