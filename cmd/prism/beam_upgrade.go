package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/config"
)

// betaBeamModeMarker, in the config directory, records that
// keepBetaBeamMode has run on this machine.
const betaBeamModeMarker = ".beam-mode-upgrade-checked"

// keepBetaBeamMode writes `beam_mode required` for a machine upgrading
// from a 1.0 beta that was recording by default, so the change to an
// opt-in default doesn't quietly stop recording its sessions.
//
// The betas treated an unset beam_mode as required unless identity was
// tbot, and only a beta writes beams.json: 0.6.x and earlier have no beam
// code. So an unset mode, a non-tbot identity and a beams.json together
// mean this machine was recording, and is kept that way. Anyone else,
// including everyone upgrading from 0.6.x, keeps the new default, off.
//
// It saves the mode rather than inferring it each time, so that once the
// config says required it stays true whatever happens to beams.json, and
// `prism config set beam_mode off` is an ordinary choice afterwards.
// It runs once per machine: a marker in the config directory records that
// it has, so a later `prism config unset beam_mode` means the default, off,
// rather than bringing the beta's mode back. Every failure leaves things
// as they were: this never stops a command.
//
// A nil notice means nobody would read it, as for the daemon: the marker
// then records it as pending, for the next command with someone to see it.
func keepBetaBeamMode(cfg *config.Config, notice io.Writer) {
	if cfg == nil {
		return
	}
	dir, err := config.Dir()
	if err != nil {
		return
	}
	marker := filepath.Join(dir, betaBeamModeMarker)
	if b, err := os.ReadFile(marker); err == nil {
		// Once: printed only after the marker stops saying it's pending.
		if m := string(b); notice != nil && strings.HasSuffix(m, betaNoticePending) &&
			os.WriteFile(marker, []byte(strings.TrimSuffix(m, betaNoticePending)), 0o600) == nil {
			fmt.Fprint(notice, betaNotice)
		}
		return
	}
	if cfg.BeamMode != "" {
		return
	}
	p, err := beam.Path()
	if err != nil {
		return
	}
	_, statErr := os.Stat(p)
	beta := statErr == nil && cfg.Identity != "tbot"
	if beta {
		cfg.BeamMode = config.BeamRequired
		if err := config.Save(cfg); err != nil {
			cfg.BeamMode = ""
			return
		}
	}
	// Only a directory that exists gets the marker: a machine with no
	// config yet has nothing to upgrade, and shouldn't have the directory
	// created by a command that only reads.
	if _, err := os.Stat(dir); err == nil {
		body := "checked by prism " + version + "\n"
		if beta && notice == nil {
			body += betaNoticePending
		}
		_ = os.WriteFile(marker, []byte(body), 0o600)
	}
	if beta && notice != nil {
		fmt.Fprint(notice, betaNotice)
	}
}

const (
	betaNotice = "prism: recording in Beams is now opt-in, and this machine was recording under a 1.0 beta,\n" +
		"prism: so its choice is now saved in the config: beam_mode required. Nothing else changes.\n"
	// betaNoticePending, in the marker, is a notice nobody has seen yet.
	betaNoticePending = "notice pending\n"
)
