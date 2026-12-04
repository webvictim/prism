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
		"central.beams.run":                     "central.beams.run:443",
		"central.beams.run:443":                 "central.beams.run:443",
		"Central.Beams.Run.":                    "central.beams.run:443",
		"https://central.beams.run/web/cluster": "central.beams.run:443",
		"https://central.beams.run:3080":        "central.beams.run:3080",
		" central.beams.run/ ":                  "central.beams.run:443",
		"":                                      "",
		"alice@central.beams.run":               "",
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
		{[]string{"central.beams.run", "--dry-run"}, "central.beams.run:443", true, true},
		{[]string{"--dry-run", "central.beams.run"}, "central.beams.run:443", true, true},
		{[]string{"central.beams.run"}, "central.beams.run:443", false, true},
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
		p := newMovePlan(cfg, &state.State{LocalPort: 7331}, "central.beams.run:443")
		if p.noop() || !p.ClusterChanges() {
			t.Fatalf("plan = %+v", p)
		}
		out := p.render()
		for _, want := range []string{
			"fresh-beans.beams.sh:443 → central.beams.run:443",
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
		cfg := &config.Config{Proxy: "central.beams.run:443", BeamRoles: []string{"beam-user"}}
		p := newMovePlan(cfg, nil, "central.beams.run:443")
		if p.noop() || p.ClusterChanges() {
			t.Fatalf("plan = %+v", p)
		}
		// Roles chosen for this cluster are kept.
		if out := p.render(); strings.Contains(out, "beam_roles") || !strings.Contains(out, "(unchanged)") {
			t.Errorf("plan:\n%s", out)
		}
	})
	t.Run("already there", func(t *testing.T) {
		cfg := &config.Config{Proxy: "central.beams.run", Identity: "tsh", BeamMode: config.BeamRequired}
		if p := newMovePlan(cfg, nil, "central.beams.run:443"); !p.noop() {
			t.Errorf("plan = %+v, want nothing to do", p)
		}
	})
}

// A probe model set for the old cluster is named when the new one doesn't
// serve it; one it serves isn't.
func TestMoveAfterwordNamesStaleProbeModels(t *testing.T) {
	p := movePlan{From: "old.example.com:443", To: "central.beams.run:443"}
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
