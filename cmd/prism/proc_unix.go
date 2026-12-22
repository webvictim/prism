//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// setDetachedAttrs configures cmd so the spawned process survives the parent
// closing — used for the prism daemon. On Unix we put it in its own session.
func setDetachedAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// processAlive returns true if a process with the given PID still exists.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// daemonAlive reports whether pid is a running prism daemon. The pid in
// state.json survives a reboot, when it can belong to any process.
func daemonAlive(pid int) bool {
	if !processAlive(pid) {
		return false
	}
	cmdline, err := processCommand(pid)
	// Without ps there is no telling, so trust the pid as prism always did.
	return err != nil || isPrismDaemon(cmdline)
}

// lockFile waits for an exclusive lock on f. Closing f releases it.
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

// signalShutdown asks the process to terminate cleanly (SIGTERM on Unix).
func signalShutdown(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}

// signalKill force-kills the process (SIGKILL on Unix).
func signalKill(p *os.Process) error {
	return p.Signal(syscall.SIGKILL)
}

// isTerminal reports whether f is a terminal rather than a pipe or file.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	// The null device is a character device too, and it is what a child
	// started with no stdin gets (exec, launchd, `</dev/null`): without
	// this, prism prompted it and ran an interactive `tsh login` on it.
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(fi, null)
}

// forwardedSignals lists the signals cmdClaude forwards to the wrapped
// `claude` child so the TUI sees Ctrl-C / termination requests.
func forwardedSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}
}

// terminalSignalsUs reports whether a Ctrl-C at the terminal reaches prism's
// process group, which the tool it launched shares. It asks the controlling
// terminal rather than stdin, which can be a pipe (`echo … | prism claude
// -p`). A `kill -INT` of prism alone looks the same and isn't passed on
// then; SIGTERM always is.
func terminalSignalsUs() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && foreground == syscall.Getpgrp()
}
