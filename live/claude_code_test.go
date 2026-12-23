//go:build live && !windows

package live

import (
	"bytes"
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLiveClaudeCode has real Claude Code releases read a file and answer
// through the cluster, in each way prism sets it up. The fake cluster's
// TestClaudeCode finds what a release newly sends; this finds what the
// real gateway refuses. It needs PRISM_LIVE_CLAUDE_CODE: the paths of one
// or more claude binaries, separated by colons.
func TestLiveClaudeCode(t *testing.T) {
	bins := os.Getenv("PRISM_LIVE_CLAUDE_CODE")
	if bins == "" {
		t.Skip("set PRISM_LIVE_CLAUDE_CODE to the claude binaries to test")
	}
	model := cmp.Or(os.Getenv("PRISM_LIVE_ANTHROPIC_MODEL"), "claude-sonnet-5")
	for _, bin := range filepath.SplitList(bins) {
		out, err := exec.Command(bin, "--version").Output()
		if err != nil {
			t.Fatalf("%s --version: %v", bin, err)
		}
		version, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		for _, mode := range []struct{ name, key, value, model string }{
			{"router", "claude_forward_proxy_mode", "false", model},
			{"forward-proxy", "claude_forward_proxy_mode", "true", model},
			{"platform", "claude_auth", "platform", "anthropic." + model},
			// What someone who has chosen nothing gets. A release can
			// default to a model the cluster doesn't have yet.
			{"default-model", "claude_forward_proxy_mode", "false", ""},
		} {
			t.Run(version+"/"+mode.name, func(t *testing.T) {
				e := newEnv(t)
				e.must("config", "set", mode.key, mode.value)
				// A refused request is charged its max_tokens, up to 128k
				// here, so stop after the second.
				e.must("config", "set", "circuit_breaker_tokens", "200k")
				e.up()
				e.runClaudeCode(bin, mode.model)
			})
		}
	}
}

func (e *env) runClaudeCode(bin, model string) {
	e.t.Helper()
	dir := filepath.Join(filepath.Dir(e.cfg), "work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
	const word = "marmalade"
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("The word is "+word+".\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	args := []string{"claude", "-p", "Read note.txt in this directory and reply with only the word it gives.", "--allowedTools", "Read"}
	if model != "" {
		args = append(args, "--model", model)
	}
	cmd := exec.Command(prismBin, args...)
	cmd.Env = append(slices.Clone(e.vars), "PRISM_CLAUDE_BIN="+bin)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	// A group of its own, so that a hung run takes Claude Code with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	timedOut := time.AfterFunc(2*time.Minute, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	err := cmd.Wait()
	if !timedOut.Stop() {
		e.t.Error("Claude Code took over two minutes")
	}
	log := e.daemonLog()
	if err != nil || !strings.Contains(strings.ToLower(out.String()), word) {
		e.t.Errorf("Claude Code didn't read the file and answer: %v\nstdout:\n%s\nstderr:\n%s", err, &out, &errb)
	}
	for line := range strings.Lines(log) {
		if !strings.Contains(line, "POST /v1/messages") {
			continue
		}
		e.t.Log(strings.TrimSpace(line))
		// With no model chosen, the gateway refusing the default one is
		// expected, and free.
		if model != "" && !strings.Contains(line, "POST /v1/messages 200 ") {
			e.t.Error("the gateway refused a request Claude Code made (above)")
		}
	}
	if e.t.Failed() {
		e.t.Logf("breaker: %s\ndaemon log:\n%s", e.must("breaker"), log)
	}
}
