package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/webvictim/prism/internal/tshwrap"
)

// Everything prism asks tctl to do names the cluster explicitly.
//
// tctl otherwise acts on whichever tsh profile is active in the user's
// shell, which is not necessarily the cluster prism is configured for.
// Getting that wrong is expensive in a way most mistakes here are not:
// `prism tbot reset` would delete and create bots on a cluster nobody
// asked about, and the failure only shows up at the end, when tbot
// tries to join a cluster that never issued its token. Telling people
// to switch logins first is not a fix — prism's configured proxy is
// the authority, so prism points tctl at it.

// tctlArgs puts --auth-server in front of a tctl command. It is tctl's
// global flag, so it has to precede the subcommand, and it wants a
// host:port. With no proxy it refuses: tctl would pick whichever cluster
// the user's shell last logged into.
func tctlArgs(proxy string, args ...string) ([]string, error) {
	if proxy == "" {
		return nil, errors.New("refusing to run tctl without a cluster to name: no Teleport proxy is recorded")
	}
	return append([]string{"--auth-server=" + withDefaultPort(proxy)}, args...), nil
}

// withDefaultPort adds Teleport's web port when an address carries
// none, since a bare hostname is a common way to write a proxy in
// prism's config but not something tctl accepts.
func withDefaultPort(addr string) string {
	if addr == "" || strings.Contains(addr, ":") {
		return addr
	}
	return addr + ":443"
}

// tctlEnv is the environment prism runs tctl in. prism always means the
// user's tsh login for the cluster it names, never a local Teleport
// agent's config, so it sets TELEPORT_CONFIG_FILE empty: tctl then reads
// no config file at all (teleport#5483 added the variable for exactly
// this). Without it tctl reads /etc/teleport.yaml whenever that exists,
// and beside an agent it is root-only, so every call failed with "failed
// to open file for Teleport configuration" (orion and hefestus,
// 2026-12-03). A TELEPORT_CONFIG_FILE the user set, even empty, is theirs.
func tctlEnv() []string {
	env := os.Environ()
	if _, set := os.LookupEnv("TELEPORT_CONFIG_FILE"); set {
		return env
	}
	return append(env, "TELEPORT_CONFIG_FILE=")
}

// tctlBin resolves tctl with a message aimed at someone who has never
// heard of it.
func tctlBin() (string, error) {
	bin, err := tshwrap.LookPathStrict("tctl")
	if err != nil {
		return "", errors.New("tctl is not on PATH — it ships with Teleport: `brew install teleport`")
	}
	return bin, nil
}

// runTctl runs tctl against proxy with the user's terminal attached, so
// a per-session MFA prompt can be answered rather than hanging, while
// still returning the output for a message of prism's own.
func runTctl(proxy string, args ...string) (string, error) {
	targs, err := tctlArgs(proxy, args...)
	if err != nil {
		return "", err
	}
	bin, err := tctlBin()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(bin, targs...)
	cmd.Env = tctlEnv()
	var buf lockedBuffer
	cmd.Stdin = os.Stdin
	cmd.Stdout = &buf
	// Tee'd rather than captured: an MFA prompt is written here, and a
	// prompt nobody can see is a hang.
	cmd.Stderr = io.MultiWriter(&buf, os.Stderr)
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(buf.String()), err
	}
	return strings.TrimSpace(buf.String()), nil
}

// lockedBuffer collects a command's stdout and stderr together: exec
// copies each from a goroutine of its own when they are different writers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureTctl runs tctl against proxy and returns stdout alone, for the
// commands prism parses. Stdin is still attached so an MFA prompt is
// answerable; stderr is kept separate so it can be quoted in an error
// without corrupting the JSON.
func captureTctl(proxy string, args ...string) ([]byte, error) {
	targs, err := tctlArgs(proxy, args...)
	if err != nil {
		return nil, err
	}
	bin, err := tctlBin()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, targs...)
	cmd.Env = tctlEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdin = os.Stdin
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return stdout.Bytes(), nil
}
