package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/config"
)

func TestKeepBetaBeamMode(t *testing.T) {
	cases := []struct {
		name     string
		cfg      config.Config
		beams    bool // a beta's beams.json is present
		want     string
		noticed  bool
		noConfig bool // no config directory at all
	}{
		{name: "beta on tsh keeps recording", cfg: config.Config{Identity: "tsh"}, beams: true, want: "required", noticed: true},
		{name: "beta with no identity set (tsh) keeps recording", beams: true, want: "required", noticed: true},
		{name: "beta on tbot was never recording", cfg: config.Config{Identity: "tbot"}, beams: true, want: ""},
		{name: "0.6.x upgrade gets the new default", cfg: config.Config{Identity: "tsh"}, want: ""},
		{name: "a chosen mode is left alone", cfg: config.Config{BeamMode: "off"}, beams: true, want: "off"},
		{name: "a fresh install creates nothing", noConfig: true, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", base)
			t.Setenv("HOME", base)
			dir, err := config.Dir()
			if err != nil {
				t.Fatal(err)
			}
			if !tc.noConfig {
				cfg := tc.cfg
				if err := config.Save(&cfg); err != nil {
					t.Fatal(err)
				}
			}
			if tc.beams {
				if err := os.WriteFile(filepath.Join(dir, "beams.json"), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			var notice bytes.Buffer
			keepBetaBeamMode(cfg, &notice)
			if cfg.BeamMode != tc.want {
				t.Errorf("in memory: beam_mode %q, want %q", cfg.BeamMode, tc.want)
			}
			saved, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if saved.BeamMode != tc.want {
				t.Errorf("saved: beam_mode %q, want %q", saved.BeamMode, tc.want)
			}
			if got := strings.Contains(notice.String(), "beam_mode required"); got != tc.noticed {
				t.Errorf("notice %q, want one: %v", notice.String(), tc.noticed)
			}
			if tc.noConfig {
				if _, err := os.Stat(dir); err == nil {
					t.Errorf("created %s on a machine with no config", dir)
				}
			}
		})
	}
}

// After the check has run, unsetting beam_mode means the default: the
// beta's mode doesn't come back on the next command.
func TestKeepBetaBeamModeRunsOnce(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("HOME", base)
	dir, _ := config.Dir()
	if err := config.Save(&config.Config{Identity: "tsh"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "beams.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load()
	keepBetaBeamMode(cfg, &bytes.Buffer{})
	if cfg.BeamMode != "required" {
		t.Fatalf("first run: %q", cfg.BeamMode)
	}
	cfg.BeamMode = ""
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	keepBetaBeamMode(cfg, &bytes.Buffer{})
	if saved, _ := config.Load(); saved.BeamMode != "" {
		t.Errorf("unset beam_mode came back as %q", saved.BeamMode)
	}
}

// An older daemon checks an upgrade by running `<new binary> version`, with
// its output discarded, so that must change nothing. The daemon itself does
// apply it, where nobody reads the notice either: the next command with a
// reader shows it, once.
func TestKeepBetaBeamModeNoticeReachesSomeone(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("HOME", base)
	dir, _ := config.Dir()
	if err := config.Save(&config.Config{Identity: "tsh"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "beams.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(args []string) { os.Args = args }(os.Args)
	os.Args = []string{"prism", "version"}
	applyConfigEnv()
	if saved, _ := config.Load(); saved.BeamMode != "" {
		t.Fatalf("`prism version` saved beam_mode %q", saved.BeamMode)
	}

	cfg, _ := config.Load()
	keepBetaBeamMode(cfg, nil) // the daemon
	if saved, _ := config.Load(); saved.BeamMode != "required" {
		t.Fatalf("the daemon didn't keep the beta's mode: %q", saved.BeamMode)
	}
	for i, want := range []bool{true, false} {
		var notice bytes.Buffer
		cfg, _ := config.Load()
		keepBetaBeamMode(cfg, &notice)
		if got := strings.Contains(notice.String(), "beam_mode required"); got != want {
			t.Errorf("command %d after the daemon: notice %q, want one: %v", i+1, notice.String(), want)
		}
	}
}
