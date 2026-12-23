package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tshwrap"
)

func cmdDown(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("down")
	}
	if err := noArgs("down", args); err != nil {
		return err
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
				// It may take up to beam.stopWait (15s) to remove beams just ended.
				waitForExit(s.DaemonPID, 20*time.Second)
			}
		}
	}

	// A beam ended just before the daemon stopped may still be running,
	// unsummarised, if the daemon couldn't remove it in time.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	if err := beam.FinishRemovals(ctx, func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "prism: "+format+"\n", a...)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "prism: warning: beam records: %v\n", err)
	}
	cancel()

	tshwrap.AppLogout(router.AnthropicAppName)
	tshwrap.AppLogout(router.OpenAIAppName)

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
