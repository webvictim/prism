package main

import (
	"flag"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/state"
)

func TestNormalizeCluster(t *testing.T) {
	for in, want := range map[string]string{
		"tenant.example.com":                     "tenant.example.com:443",
		"tenant.example.com:443":                 "tenant.example.com:443",
		"Tenant.Example.Com.":                    "tenant.example.com:443",
		"https://tenant.example.com/web/cluster": "tenant.example.com:443",
		"https://tenant.example.com:3080":        "tenant.example.com:3080",
		" tenant.example.com/ ":                  "tenant.example.com:443",
		"":                                       "",
		"alice@tenant.example.com":               "",
	} {
		if got := normalizeCluster(in); got != want {
			t.Errorf("normalizeCluster(%q) = %q, want %q", in, got, want)
		}
	}
}

// The cluster may come before or after the flags; anything but exactly
// one cluster is refused.
func TestParseMoveArgs(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		want    string
		dry, ok bool
	}{
		{[]string{"tenant.example.com", "--dry-run"}, "tenant.example.com:443", true, true},
		{[]string{"--dry-run", "tenant.example.com"}, "tenant.example.com:443", true, true},
		{[]string{"tenant.example.com"}, "tenant.example.com:443", false, true},
		{nil, "", false, false},
		{[]string{"a.example.com", "b.example.com"}, "", false, false},
	} {
		fs := flag.NewFlagSet("move", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		dry := fs.Bool("dry-run", false, "")
		got, err := parseMoveArgs(fs, tc.args)
		if (err == nil) != tc.ok || got != tc.want || *dry != tc.dry {
			t.Errorf("parseMoveArgs(%q) = %q, dry %v, err %v", tc.args, got, *dry, err)
		}
	}
}

func TestMovePlan(t *testing.T) {
	t.Run("from tbot, unrecorded, with beam_roles", func(t *testing.T) {
		cfg := &config.Config{Proxy: "fresh-beans.beams.sh", Identity: "tbot", BeamRoles: []string{"beam-user"}}
		p := newMovePlan(cfg, &state.State{LocalPort: 7331}, centralCluster)
		if p.noop() || !p.ClusterChanges() {
			t.Fatalf("plan = %+v", p)
		}
		out := p.render()
		for _, want := range []string{
			"fresh-beans.beams.sh:443 → " + centralCluster,
			"tbot → your own Teleport login",
			"off → required",
			"beam-user → unset",
			"127.0.0.1:7331",
			"Left alone: prism's bot on fresh-beans.beams.sh:443",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("plan doesn't say %q:\n%s", want, out)
			}
		}
	})
	t.Run("same cluster, switching on recording", func(t *testing.T) {
		cfg := &config.Config{Proxy: centralCluster, BeamRoles: []string{"beam-user"}}
		p := newMovePlan(cfg, nil, centralCluster)
		if p.noop() || p.ClusterChanges() {
			t.Fatalf("plan = %+v", p)
		}
		// Roles chosen for this cluster are kept.
		if out := p.render(); strings.Contains(out, "beam_roles") || !strings.Contains(out, "(unchanged)") {
			t.Errorf("plan:\n%s", out)
		}
	})
	t.Run("already there", func(t *testing.T) {
		cfg := &config.Config{Proxy: centralCluster, Identity: "tsh", BeamMode: config.BeamRequired}
		if p := newMovePlan(cfg, nil, centralCluster); !p.noop() {
			t.Errorf("plan = %+v, want nothing to do", p)
		}
	})
	// Only the central tenant switches recording on. Another cluster, such
	// as a tenant of one's own, keeps the machine's beam_mode and roles.
	t.Run("elsewhere, unrecorded, keeps it off", func(t *testing.T) {
		cfg := &config.Config{Proxy: "fresh-beans.beams.sh", Identity: "tbot", BeamRoles: []string{"beam-user"}}
		p := newMovePlan(cfg, nil, "my-tenant.beams.sh:443")
		if p.noop() || p.Central() || p.ToMode != config.BeamOff || len(p.ToRoles) != 1 {
			t.Fatalf("plan = %+v", p)
		}
		out := p.render()
		for _, want := range []string{"off (unchanged)", "beam-user (unchanged)", "tbot → your own Teleport login", "your login there and its LLM apps."} {
			if !strings.Contains(out, want) {
				t.Errorf("plan doesn't say %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "→ required") {
			t.Errorf("plan switches recording on:\n%s", out)
		}
		after := p.afterword(cfg, nil, "")
		if !strings.Contains(after, "aren't recorded") || !strings.Contains(after, "prism tbot bootstrap --proxy\n    my-tenant.beams.sh:443") {
			t.Errorf("afterword:\n%s", after)
		}
	})
	t.Run("elsewhere, preferred, stays preferred", func(t *testing.T) {
		cfg := &config.Config{Proxy: "fresh-beans.beams.sh", BeamMode: config.BeamPreferred}
		p := newMovePlan(cfg, nil, "my-tenant.beams.sh")
		if p.ToMode != config.BeamPreferred || !strings.Contains(p.render(), "preferred (unchanged)") {
			t.Errorf("plan = %+v", p)
		}
	})
	t.Run("same cluster elsewhere is a no-op", func(t *testing.T) {
		cfg := &config.Config{Proxy: "my-tenant.beams.sh", Identity: "tbot"}
		if p := newMovePlan(cfg, nil, "my-tenant.beams.sh:443"); !p.noop() {
			t.Errorf("plan = %+v, want nothing to do", p)
		}
	})
	t.Run("central is recognised by host", func(t *testing.T) {
		host, _, _ := strings.Cut(centralCluster, ":")
		for _, to := range []string{centralCluster, strings.ToUpper(centralCluster), host + ":3080"} {
			if p := (movePlan{To: to}); !p.Central() {
				t.Errorf("%s isn't central", to)
			}
		}
		if p := (movePlan{To: host + ".example.com:443"}); p.Central() {
			t.Error("a lookalike is central")
		}
	})
}

// A probe model set for the old cluster is named when the new one doesn't
// serve it; one it serves isn't.
func TestMoveAfterwordNamesStaleProbeModels(t *testing.T) {
	p := movePlan{From: "old.example.com:443", To: "new.example.com:443"}
	cfg := &config.Config{AnthropicTestModel: "claude-gone", OpenAITestModel: "GPT-6-LUNA"}
	out := p.afterword(cfg, map[string][]string{"anthropic": {"claude-sonnet-5"}, "openai": {"gpt-6-luna"}}, "")
	if !strings.Contains(out, "`prism config unset anthropic_test_model`") {
		t.Errorf("afterword doesn't name the stale anthropic_test_model:\n%s", out)
	}
	if strings.Contains(out, "openai_test_model") {
		t.Errorf("afterword names a model the cluster serves:\n%s", out)
	}
	if strings.Contains(out, "To go back") {
		t.Errorf("afterword offers a backup that doesn't exist:\n%s", out)
	}
}

func TestConfirmMove(t *testing.T) {
	for in, ok := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "n\n": false, "": false} {
		if err := confirmMove(strings.NewReader(in), io.Discard, true); (err == nil) != ok {
			t.Errorf("confirmMove(%q) = %v", in, err)
		}
	}
	if err := confirmMove(strings.NewReader("y\n"), io.Discard, false); err == nil {
		t.Error("confirmed without a terminal")
	}
}

// What a child started with no stdin gets is not a terminal.
func TestIsTerminalRefusesTheNullDevice(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip(err)
	}
	defer null.Close()
	if isTerminal(null) {
		t.Error("the null device counts as a terminal")
	}
}
