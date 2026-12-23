//go:build !windows

package integration

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// knownBetas are the `anthropic-beta` values Claude Code is known to send
// through prism. The gateway drops the header, so a beta that adds a body
// field is refused there unless prism strips the field, and each refusal
// is charged its whole max_tokens. A new name here is the first sign of
// such a field: see "Claude Code compatibility" in docs/dev/testing.md
// for what to do before adding one.
var knownBetas = map[string]bool{
	"advanced-tool-use-2025-11-20":                true,
	"cache-diagnosis-2026-04-07":                  true,
	"claude-code-20250219":                        true,
	"context-management-2025-06-27":               true,
	"effort-2025-11-24":                           true,
	"interleaved-thinking-2025-05-14":             true,
	"mid-conversation-system-clear-at-2026-08-21": true,
	"mid-conversation-tool-changes-2026-07-01":    true,
	"per-turn-control-2026-07-01":                 true,
	"prompt-caching-scope-2026-01-05":             true,
	"thinking-binding-controls-2026-08-01":        true,
	"thinking-token-count-2026-05-13":             true,
	"tool-provenance-2026-10-26":                  true,
	"tool-search-tool-2025-10-19":                 true,
}

// knownFields are the fields known to reach the gateway from Claude Code,
// after prism's scrubbing, as requestFields spells them.
var knownFields = map[string]bool{
	"max_tokens":                                         true,
	"messages":                                           true,
	"messages[].content":                                 true,
	"messages[].content[text]":                           true,
	"messages[].content[text].cache_control":             true,
	"messages[].content[text].cache_control.type":        true,
	"messages[].content[text].text":                      true,
	"messages[].content[text].type":                      true,
	"messages[].content[tool_result]":                    true,
	"messages[].content[tool_result].cache_control":      true,
	"messages[].content[tool_result].cache_control.type": true,
	"messages[].content[tool_result].content":            true,
	"messages[].content[tool_result].tool_use_id":        true,
	"messages[].content[tool_result].type":               true,
	"messages[].content[tool_use]":                       true,
	"messages[].content[tool_use].id":                    true,
	"messages[].content[tool_use].input":                 true,
	"messages[].content[tool_use].name":                  true,
	"messages[].content[tool_use].type":                  true,
	"messages[].role":                                    true,
	"model":                                              true,
	"output_config":                                      true,
	"output_config.effort":                               true,
	"stream":                                             true,
	"system":                                             true,
	"system[text]":                                       true,
	"system[text].cache_control":                         true,
	"system[text].cache_control.type":                    true,
	"system[text].text":                                  true,
	"system[text].type":                                  true,
	"thinking":                                           true,
	"thinking.display":                                   true,
	"thinking.type":                                      true,
	"tools":                                              true,
	"tools[].defer_loading":                              true,
	"tools[].description":                                true,
	"tools[].input_schema":                               true,
	"tools[].name":                                       true,
}

// TestClaudeCode runs real Claude Code releases through prism, in each way
// prism sets it up. It needs PRISM_TEST_CLAUDE_CODE: the paths of one or
// more claude binaries, separated by colons.
func TestClaudeCode(t *testing.T) {
	bins := os.Getenv("PRISM_TEST_CLAUDE_CODE")
	if bins == "" {
		t.Skip("set PRISM_TEST_CLAUDE_CODE to the claude binaries to test")
	}
	for _, bin := range filepath.SplitList(bins) {
		out, err := exec.Command(bin, "--version").Output()
		if err != nil {
			t.Fatalf("%s --version: %v", bin, err)
		}
		version, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		for _, mode := range []struct{ name, key, value string }{
			{"router", "claude_forward_proxy_mode", "false"},
			{"forward-proxy", "claude_forward_proxy_mode", "true"},
			{"platform", "claude_auth", "platform"},
		} {
			t.Run(version+"/"+mode.name, func(t *testing.T) {
				e := newEnv(t)
				e.mustPrism("config", "set", mode.key, mode.value)
				e.up()
				note := filepath.Join(e.home, "note.txt")
				if err := os.WriteFile(note, []byte("a note\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				e.gw.configure(func(c *gatewayConfig) {
					c.anyAnthropicModel = true
					c.readFile = note
				})
				e.runClaudeCode(bin)
				e.checkClaudeRequests()
			})
		}
	}
}

// runClaudeCode has Claude Code answer one prompt.
func (e *env) runClaudeCode(bin string) {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(binDir, "prism"), "claude", "-p", "What does note.txt say?", "--allowedTools", "Read")
	cmd.Env = append(slices.Clone(e.vars), "PRISM_CLAUDE_BIN="+bin)
	cmd.Dir = e.home
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	// A group of its own, so that a hung run takes Claude Code with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	timedOut := time.AfterFunc(time.Minute, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	err := cmd.Wait()
	if !timedOut.Stop() {
		e.t.Error("Claude Code took over a minute")
	}
	if err != nil || !strings.Contains(out.String(), "hi there friend") {
		e.t.Errorf("Claude Code didn't finish its turn: %v\nstdout:\n%s\nstderr:\n%s\ndaemon log:\n%s", err, &out, &errb, e.daemonLog())
	}
}

// checkClaudeRequests compares what reached the gateway with what is
// known to be fine there.
func (e *env) checkClaudeRequests() {
	e.t.Helper()
	betas, fields := map[string]bool{}, map[string]bool{}
	toolResult := false
	for _, r := range e.gw.Requests() {
		if r.Path != "/v1/messages" {
			continue
		}
		for _, h := range r.Header.Values("Anthropic-Beta") {
			for b := range strings.SplitSeq(h, ",") {
				betas[strings.TrimSpace(b)] = true
			}
		}
		requestFields(r.Body, fields)
		toolResult = toolResult || fields["messages[].content[tool_result]"]
	}
	if !toolResult {
		e.t.Error("Claude Code sent no tool result, so its second turn wasn't checked")
	}
	for _, b := range slices.Sorted(maps.Keys(betas)) {
		if !knownBetas[b] {
			e.t.Errorf("new beta: %s", b)
		}
	}
	for _, f := range slices.Sorted(maps.Keys(fields)) {
		if !knownFields[f] {
			e.t.Errorf("new field: %s", f)
		}
	}
	for line := range strings.Lines(e.daemonLog()) {
		if strings.Contains(line, "POST /v1/messages") && !strings.Contains(line, "POST /v1/messages 200 ") {
			e.t.Errorf("request refused: %s", line)
		}
	}
}

// requestFields adds the name of every field in a Messages request to
// seen: `max_tokens`, `messages[].role`, and for a typed object its type
// too, `messages[].content[text].cache_control.ttl`. It stops at what a
// tool or the model defines (a tool's schema, a call's input).
func requestFields(body map[string]any, seen map[string]bool) {
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				p := strings.TrimPrefix(path+"."+k, ".")
				seen[p] = true
				if k != "input_schema" && k != "input" {
					walk(p, x)
				}
			}
		case []any:
			for _, x := range v {
				p := path + "[]"
				if m, ok := x.(map[string]any); ok {
					if typ, ok := m["type"].(string); ok {
						p = path + "[" + typ + "]"
						seen[p] = true
					}
				}
				walk(p, x)
			}
		}
	}
	walk("", body)
}
