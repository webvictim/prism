//go:build !windows

package integration

import (
	"net/http"
	"strings"
	"testing"
)

// claudeCodeRequest is the shape of a request Claude Code sends, carrying
// each field docs/dev/gateway.md records the gateway refusing.
func claudeCodeRequest() map[string]any {
	return map[string]any{
		"model":              "claude-opus-5-5",
		"max_tokens":         32000,
		"metadata":           map[string]any{"user_id": "u"},
		"context_management": map[string]any{"edits": []any{}},
		"data_flow":          map[string]any{"mode": "default"},
		"thinking":           map[string]any{"type": "adaptive", "display": "summarized"},
		"output_config":      map[string]any{"effort": "high"},
		"system": []any{map[string]any{
			"type": "text", "text": "you are helpful",
			"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h", "scope": "global"},
		}},
		"tools": []any{
			map[string]any{"type": "advisor_20260301", "name": "advisor"},
			map[string]any{"name": "read", "description": "read a file", "defer_loading": true,
				"input_schema": map[string]any{"type": "object"}},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			// The effort again, as Claude Code 2.1.352 sends it.
			map[string]any{"role": "system", "content": "effort", "output_config": map[string]any{"effort": "high"}},
		},
	}
}

func TestAnthropic(t *testing.T) {
	e := newEnv(t)
	e.up()

	t.Run("a Claude Code request is scrubbed to what the gateway takes", func(t *testing.T) {
		resp, body := e.post("/v1/messages", claudeCodeRequest())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		got := e.gw.last(t, "/v1/messages").Body
		for _, f := range []string{"metadata", "context_management", "data_flow"} {
			if _, ok := got[f]; ok {
				t.Errorf("%s reached the gateway", f)
			}
		}
		if got["max_tokens"] != float64(8192) {
			t.Errorf("max_tokens = %v, want the non-streaming cap 8192", got["max_tokens"])
		}
		// Thinking shares the cap with the answer, so the effort goes too.
		if oc, _ := got["output_config"].(map[string]any); oc["effort"] != nil {
			t.Errorf("output_config = %v, want effort dropped under the cap", oc)
		}
		msgs, _ := got["messages"].([]any)
		if len(msgs) != 2 {
			t.Errorf("messages = %v, want both kept", got["messages"])
		} else if _, ok := msgs[1].(map[string]any)["output_config"]; ok {
			t.Error("a message's output_config reached the gateway")
		}
		if th, _ := got["thinking"].(map[string]any); th["display"] != "summarized" {
			t.Errorf("thinking = %v, want the client's adaptive thinking kept", th)
		}
		cc := got["system"].([]any)[0].(map[string]any)["cache_control"].(map[string]any)
		if _, ok := cc["scope"]; ok || cc["ttl"] != "1h" {
			t.Errorf("cache_control = %v, want scope gone and ttl kept", cc)
		}
		tools := got["tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["name"] != "read" {
			t.Fatalf("tools = %v, want only read", tools)
		}
		if tools[0].(map[string]any)["defer_loading"] != true {
			t.Error("defer_loading was stripped; the gateway ignores unknown per-tool keys")
		}
		e.logLine("POST /v1/messages 200", "model=claude-opus-5-5", "in=12", "out=5", "cache_read=3", "cache_write=2")
	})

	t.Run("a streamed reply is relayed and its usage captured", func(t *testing.T) {
		req := claudeCodeRequest()
		req["stream"] = true
		req["model"] = "claude-sonnet-5"
		resp, body := e.post("/v1/messages", req)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"text":" friend"`) {
			t.Fatalf("status %d, body:\n%s", resp.StatusCode, body)
		}
		got := e.gw.last(t, "/v1/messages").Body
		if got["max_tokens"] != float64(32000) {
			t.Errorf("max_tokens = %v: a streaming request isn't capped", got["max_tokens"])
		}
		if oc, _ := got["output_config"].(map[string]any); oc["effort"] != "high" {
			t.Errorf("output_config = %v, want the client's effort kept", oc)
		}
		e.logLine("POST /v1/messages 200", "model=claude-sonnet-5", "in=12", "out=5")
	})

	t.Run("a version-less path is the same endpoint", func(t *testing.T) {
		// The Vercel AI SDK (OpenCode) appends /messages to the root.
		req := claudeCodeRequest()
		resp, body := e.post("/messages", req)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		if _, ok := e.gw.last(t, "/v1/messages").Body["metadata"]; ok {
			t.Error("a version-less request skipped scrubbing")
		}
	})

	t.Run("thread is left for the gateway to refuse", func(t *testing.T) {
		req := claudeCodeRequest()
		req["thread"] = map[string]any{"id": "thr_1"}
		resp, body := e.post("/v1/messages", req)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "thread") {
			t.Fatalf("status %d, body %s: want the gateway's 400 for thread, which turns Claude Code stateless", resp.StatusCode, body)
		}
	})

	t.Run("structured output is refused without a round trip", func(t *testing.T) {
		before := len(e.gw.Requests())
		req := claudeCodeRequest()
		req["output_config"] = map[string]any{"format": map[string]any{"type": "json_schema"}}
		resp, body := e.post("/v1/messages", req)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "output_config.format") {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		if n := len(e.gw.Requests()); n != before {
			t.Errorf("the gateway saw %d more requests, want none", n-before)
		}
	})

	t.Run("a substituted model is reported", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.fallback = "claude-sonnet-5" })
		defer e.gw.configure(func(c *gatewayConfig) { c.fallback = "" })
		req := claudeCodeRequest()
		req["model"] = "claude-haiku-5"
		if resp, body := e.post("/v1/messages", req); resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		e.logLine("requested=claude-haiku-5", "model=claude-sonnet-5", "[!]")
		if out := e.mustPrism("usage"); !strings.Contains(out, "Substituted by gateway") || !strings.Contains(out, "claude-haiku-5") {
			t.Errorf("prism usage doesn't report the substitution:\n%s", out)
		}
	})

	t.Run("a quota refusal reaches the client and the log", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.quotaExhausted = true })
		defer e.gw.configure(func(c *gatewayConfig) { c.quotaExhausted = false })
		resp, body := e.post("/v1/messages", claudeCodeRequest())
		if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "tokens quota exceeded") {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		e.logLine("POST /v1/messages 429", "quota=exhausted")
	})
}
