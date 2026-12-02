package main

import (
	"fmt"
	"os"
	"time"

	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tshwrap"
)

func cmdDown(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("down")
	}
	s, err := state.Load()
	if err != nil {
		return err
	}
	if s == nil {
		fmt.Fprintln(os.Stderr, "prism: no active session")
		return nil
	}

	if isServiceManaged() && serviceIsActive() {
		fmt.Fprintln(os.Stderr, "prism: stopping service…")
		if err := serviceStop(); err != nil {
			return fmt.Errorf("service stop: %w", err)
		}
	} else if s.DaemonPID != 0 && daemonAlive(s.DaemonPID) {
		if p, err := os.FindProcess(s.DaemonPID); err == nil {
			if perr := signalShutdown(p); perr == nil {
				fmt.Fprintf(os.Stderr, "prism: stopping daemon pid %d…\n", s.DaemonPID)
				waitForExit(s.DaemonPID, 3*time.Second)
			}
		}
	}

	_ = tshwrap.AppLogout(router.AnthropicAppName)
	_ = tshwrap.AppLogout(router.OpenAIAppName)

	if err := state.Delete(); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "prism: down.")
	return nil
}

func waitForExit(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !daemonAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = signalKill(p)
	}
}
