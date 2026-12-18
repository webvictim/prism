package scrub

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

var testLogger = log.New(io.Discard, "", 0)

// anthropicPOST runs a JSON POST body through AnthropicMiddleware and
// returns the body the downstream handler observed.
func anthropicPOST(t *testing.T, body string) (map[string]any, *httptest.ResponseRecorder) {
	t.Helper()
	var gotBody map[string]any
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(b) > 0 {
			if err := json.Unmarshal(b, &gotBody); err != nil {
				t.Fatalf("downstream body is not JSON: %v", err)
			}
		}
		if r.ContentLength != int64(len(b)) {
			t.Errorf("ContentLength = %d, want %d", r.ContentLength, len(b))
		}
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return gotBody, rec
}

func TestAnthropicStripsAuthHeaders(t *testing.T) {
	var gotHeaders http.Header
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("GET", "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer sk-secret")
	req.Header.Set("X-Api-Key", "sk-secret")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if gotHeaders.Get("Authorization") != "" {
		t.Error("Authorization header was not stripped")
	}
	if gotHeaders.Get("X-Api-Key") != "" {
		t.Error("X-Api-Key header was not stripped")
	}
}

func TestAnthropicPreservesAPIHeaders(t *testing.T) {
	// The gateway accepts Anthropic-Version/Anthropic-Beta and the SDK's
	// X-Stainless-* headers — the scrub must not touch them. (Regression:
	// forward-proxy mode used to strip these while chasing Bedrock 400s.)
	var gotHeaders http.Header
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(`{"model":"claude-3"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	req.Header.Set("X-Stainless-Lang", "js")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	for _, h := range []string{"Anthropic-Version", "Anthropic-Beta", "X-Stainless-Lang"} {
		if gotHeaders.Get(h) == "" {
			t.Errorf("header %s was stripped, want preserved", h)
		}
	}
}

func TestAnthropicStripsUnsupportedFields(t *testing.T) {
	body := `{"model":"claude-3","messages":[],"metadata":{"user":"x"},"context_management":{},"diagnostics":{},"fallbacks":[{"model":"claude-fallback"}],"data_flow":{"edges":[]},"thread":{"type":"create"},"max_tokens":100}`
	gotBody, _ := anthropicPOST(t, body)

	// Listed, not ranged over anthropicStripFields, so dropping one from
	// that list fails here.
	for _, field := range []string{"metadata", "context_management", "diagnostics", "fallbacks", "data_flow"} {
		if _, ok := gotBody[field]; ok {
			t.Errorf("field %q was not stripped", field)
		}
	}
	// The gateway's 400 for thread is what switches Claude Code's
	// server-side threads off; stripping it would lose the conversation.
	if _, ok := gotBody["thread"]; !ok {
		t.Error("thread was stripped; it must reach the gateway")
	}
	if gotBody["model"] != "claude-3" {
		t.Error("model field was unexpectedly modified")
	}
}

// Claude Code 2.1.352's request shape, captured 2026-12-18: the gateway
// refuses the system message's output_config, and Claude Code's retry
// sends the same body without it. The top-level effort and the message
// stay.
func TestAnthropicStripsMessageOutputConfig(t *testing.T) {
	body := `{"model":"claude-opus-5-5","max_tokens":16000,"stream":true,` +
		`"output_config":{"effort":"medium"},` +
		`"messages":[{"role":"user","content":"hi"},` +
		`{"role":"system","content":"effort","output_config":{"effort":"medium"}}]}`
	gotBody, _ := anthropicPOST(t, body)

	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v, want both kept", gotBody["messages"])
	}
	sys, _ := msgs[1].(map[string]any)
	if _, ok := sys["output_config"]; ok {
		t.Errorf("messages.1.output_config = %v, want stripped", sys["output_config"])
	}
	if sys["role"] != "system" || sys["content"] != "effort" {
		t.Errorf("messages.1 = %v, want the message kept", sys)
	}
	if oc, _ := gotBody["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Errorf("output_config = %v, want the top-level effort kept", gotBody["output_config"])
	}
}

// The thinking level reaches the gateway; the parts of thinking and
// output_config it rejects don't.
func TestAnthropicPassesThinkingLevel(t *testing.T) {
	for _, tt := range []struct {
		name               string
		thinking, oc, want string // JSON; "" means absent
		wantOC             string
	}{
		{name: "pi's adaptive thinking and effort",
			thinking: `{"type":"adaptive","display":"summarized"}`, oc: `{"effort":"max"}`,
			want: `{"type":"adaptive","display":"summarized"}`, wantOC: `{"effort":"max"}`},
		{name: "Claude Code's omitted display",
			thinking: `{"type":"adaptive","display":"omitted"}`, oc: `{"effort":"xhigh"}`,
			want: `{"type":"adaptive","display":"omitted"}`, wantOC: `{"effort":"xhigh"}`},
		{name: "disabled is dropped: claude-opus-5-5 refuses it, and its default works",
			thinking: `{"type":"disabled"}`},
		{name: "disabled with a display is dropped",
			thinking: `{"type":"disabled","display":"summarized"}`},
		{name: "a thinking that isn't an object is dropped",
			thinking: `"adaptive"`},
		{name: "a null thinking is dropped",
			thinking: `null`},
		{name: "an output_config that isn't an object is dropped",
			oc: `"high"`},
		{name: "a display the gateway rejects is dropped",
			thinking: `{"type":"adaptive","display":"updates"}`, want: `{"type":"adaptive"}`},
		{name: "an unknown thinking key is dropped",
			thinking: `{"type":"adaptive","block_binding":"x"}`, want: `{"type":"adaptive"}`},
		{name: "type enabled drops the whole object",
			thinking: `{"type":"enabled","budget_tokens":2000}`},
		{name: "task_budget is dropped, effort kept",
			oc: `{"effort":"high","task_budget":{"type":"tokens","total":20000}}`, wantOC: `{"effort":"high"}`},
		{name: "an output_config with nothing accepted is dropped",
			oc: `{"task_budget":{"type":"tokens","total":20000}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"model":"claude-opus-5-5","messages":[],"max_tokens":100`
			if tt.thinking != "" {
				body += `,"thinking":` + tt.thinking
			}
			if tt.oc != "" {
				body += `,"output_config":` + tt.oc
			}
			gotBody, _ := anthropicPOST(t, body+"}")
			for _, f := range []struct{ key, want string }{{"thinking", tt.want}, {"output_config", tt.wantOC}} {
				got, present := gotBody[f.key]
				if f.want == "" {
					if present {
						t.Errorf("%s = %v, want it dropped", f.key, got)
					}
					continue
				}
				var want any
				if err := json.Unmarshal([]byte(f.want), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %v, want %s", f.key, got, f.want)
				}
			}
		})
	}
}

// A body whose thinking and output_config are already what the gateway
// takes passes through byte for byte, like any clean body.
func TestAnthropicLeavesAcceptedThinkingUntouched(t *testing.T) {
	body := `{"model":"claude-opus-5-5","messages":[],"max_tokens":100,"stream":true,"thinking":{"type":"adaptive","display":"omitted"},"output_config":{"effort":"xhigh"}}`
	var gotRaw []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRaw, _ = io.ReadAll(r.Body)
	})
	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	AnthropicMiddleware(next, testLogger, false).ServeHTTP(httptest.NewRecorder(), req)
	if string(gotRaw) != body {
		t.Errorf("body was rewritten:\n got: %s\nwant: %s", gotRaw, body)
	}
}

// When prism caps a non-streaming max_tokens, thinking shares the cap
// with the answer, so the client's effort is dropped.
func TestAnthropicCapDropsEffort(t *testing.T) {
	gotBody, _ := anthropicPOST(t, `{"model":"claude-opus-5-5","messages":[],"max_tokens":32000,"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`)
	if gotBody["max_tokens"] != float64(NonStreamMaxTokensCap) {
		t.Errorf("max_tokens = %v, want the cap", gotBody["max_tokens"])
	}
	if oc, present := gotBody["output_config"]; present {
		t.Errorf("output_config = %v, want the effort dropped with the cap", oc)
	}
	if gotBody["thinking"] == nil {
		t.Error("thinking was dropped too")
	}
	low, _ := anthropicPOST(t, `{"model":"claude-opus-5-5","messages":[],"max_tokens":32000,"output_config":{"effort":"low"}}`)
	if oc, _ := low["output_config"].(map[string]any); oc["effort"] != "low" {
		t.Errorf("capped low effort = %v, want it kept: dropping it would raise it to the default", low["output_config"])
	}
	streamed, _ := anthropicPOST(t, `{"model":"claude-opus-5-5","messages":[],"max_tokens":32000,"stream":true,"output_config":{"effort":"xhigh"}}`)
	if oc, _ := streamed["output_config"].(map[string]any); oc["effort"] != "xhigh" {
		t.Errorf("streaming output_config = %v, want the effort kept", streamed["output_config"])
	}
}

// anthropic_max_effort lowers a higher effort to the cap, before the
// non-streaming cap looks at it, and leaves the rest alone.
func TestAnthropicMaxEffort(t *testing.T) {
	SetExtra(Extra{AnthropicMaxEffort: "medium"})
	t.Cleanup(func() { SetExtra(Extra{}) })
	for in, want := range map[string]string{
		"xhigh":  "medium", // Claude Code's
		"max":    "medium",
		"high":   "medium",
		"medium": "medium",
		"low":    "low",
		"turbo":  "turbo", // not the API's vocabulary: the gateway decides
	} {
		got, _ := anthropicPOST(t, `{"model":"m","messages":[],"max_tokens":100,"stream":true,"output_config":{"effort":"`+in+`"}}`)
		if oc, _ := got["output_config"].(map[string]any); oc["effort"] != want {
			t.Errorf("effort %s → %v, want %s", in, got["output_config"], want)
		}
	}
	if got, _ := anthropicPOST(t, `{"model":"m","messages":[],"max_tokens":100}`); got["output_config"] != nil {
		t.Errorf("output_config = %v, want none added", got["output_config"])
	}

	// Capped to low first, so the non-streaming cap keeps it rather than
	// dropping xhigh and leaving the model's higher default.
	SetExtra(Extra{AnthropicMaxEffort: "low"})
	got, _ := anthropicPOST(t, `{"model":"m","messages":[],"max_tokens":32000,"output_config":{"effort":"xhigh"}}`)
	if oc, _ := got["output_config"].(map[string]any); oc["effort"] != "low" {
		t.Errorf("non-streaming xhigh under a low cap = %v, want low", got["output_config"])
	}
}

// Both of prism's effort changes are visible in `prism logs` with debug
// on, as the max_tokens cap is.
func TestAnthropicLogsEffortChanges(t *testing.T) {
	SetExtra(Extra{AnthropicMaxEffort: "high"})
	t.Cleanup(func() { SetExtra(Extra{}) })
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	for _, body := range []string{
		`{"model":"m","messages":[],"max_tokens":100,"stream":true,"output_config":{"effort":"xhigh"}}`,
		`{"model":"m","messages":[],"max_tokens":32000,"output_config":{"effort":"xhigh"}}`,
	} {
		req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		AnthropicMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), logger, true).ServeHTTP(httptest.NewRecorder(), req)
	}
	for _, want := range []string{
		"scrub: capping effort xhigh → high (anthropic_max_effort)",
		"scrub: dropping effort high (non-streaming, max_tokens capped)",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, buf.String())
		}
	}
}

func TestAnthropicStripsConfiguredFields(t *testing.T) {
	// anthropic_strip_fields adds top-level fields on top of the built-ins.
	SetExtra(Extra{AnthropicFields: []string{" speed ", ""}})
	t.Cleanup(func() { SetExtra(Extra{}) })

	gotBody, _ := anthropicPOST(t, `{"model":"claude-3","messages":[],"speed":"fast","metadata":{},"max_tokens":100}`)
	for _, field := range []string{"speed", "metadata"} {
		if _, ok := gotBody[field]; ok {
			t.Errorf("field %q was not stripped", field)
		}
	}
	if gotBody["max_tokens"] != float64(100) {
		t.Errorf("max_tokens = %v, want untouched", gotBody["max_tokens"])
	}
}

func TestAnthropicPreservesToolFields(t *testing.T) {
	// Claude Code adds eager_input_streaming/defer_loading to tool
	// definitions when talking to (what it believes is) the real API.
	// The gateway ignores unknown tool keys, so prism leaves them
	// alone — tamper with requests as little as possible. (The strip
	// field in this body forces a rewrite, exercising the tools
	// round-trip rather than the untouched-body fast path.)
	body := `{"model":"claude-3","messages":[],"metadata":{},"tools":[
		{"name":"Bash","description":"run","input_schema":{"type":"object"},"eager_input_streaming":true},
		{"name":"DeferredToolPlaceholder","description":"d","input_schema":{"type":"object"},"defer_loading":true}
	]}`
	gotBody, _ := anthropicPOST(t, body)

	tools, ok := gotBody["tools"].([]any)
	if !ok || len(tools) != 2 {
		t.Fatalf("tools = %v, want 2 entries", gotBody["tools"])
	}
	if eis, _ := tools[0].(map[string]any)["eager_input_streaming"].(bool); !eis {
		t.Error("eager_input_streaming was stripped, want preserved")
	}
	if dl, _ := tools[1].(map[string]any)["defer_loading"].(bool); !dl {
		t.Error("defer_loading was stripped, want preserved")
	}
}

func TestAnthropicStripsAdvisorTool(t *testing.T) {
	// Claude Code adds the advisor server tool; the gateway rejects it
	// with "tool type 'advisor_20260301' is not supported for this model".
	body := `{"model":"claude-3","messages":[],"tools":[
		{"name":"Bash","description":"run","input_schema":{"type":"object"}},
		{"type":"advisor_20260301","name":"advisor"}
	],"tool_choice":{"type":"auto"}}`
	gotBody, _ := anthropicPOST(t, body)

	tools, ok := gotBody["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v, want only Bash", gotBody["tools"])
	}
	if name := tools[0].(map[string]any)["name"]; name != "Bash" {
		t.Errorf("kept tool = %v, want Bash", name)
	}
	if _, ok := gotBody["tool_choice"]; !ok {
		t.Error("unrelated tool_choice was stripped")
	}
}

func TestAnthropicStripsConfiguredToolTypes(t *testing.T) {
	// anthropic_strip_tool_types adds prefixes on top of the built-ins.
	SetExtra(Extra{AnthropicToolTypes: []string{" web_fetch_ ", ""}})
	t.Cleanup(func() { SetExtra(Extra{}) })

	body := `{"model":"claude-3","messages":[],"tools":[
		{"name":"Bash","description":"run","input_schema":{"type":"object"}},
		{"type":"web_fetch_20250910","name":"web_fetch"},
		{"type":"advisor_20260301","name":"advisor"}
	]}`
	gotBody, _ := anthropicPOST(t, body)

	tools, ok := gotBody["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v, want only Bash", gotBody["tools"])
	}
}

func TestAnthropicStripsAdvisorToolChoice(t *testing.T) {
	body := `{"model":"claude-3","messages":[],"tools":[
		{"name":"Bash","description":"run","input_schema":{"type":"object"}},
		{"type":"advisor_20260301","name":"advisor"}
	],"tool_choice":{"type":"tool","name":"advisor"}}`
	gotBody, _ := anthropicPOST(t, body)
	if _, ok := gotBody["tool_choice"]; ok {
		t.Error("tool_choice naming the removed tool was kept")
	}
}

func TestAnthropicStripsEmptiedTools(t *testing.T) {
	body := `{"model":"claude-3","messages":[],"tools":[{"type":"advisor_20260301","name":"advisor"}],"tool_choice":{"type":"auto"}}`
	gotBody, _ := anthropicPOST(t, body)
	if _, ok := gotBody["tools"]; ok {
		t.Error("empty tools array was kept")
	}
	if _, ok := gotBody["tool_choice"]; ok {
		t.Error("tool_choice was kept without tools")
	}
}

func TestAnthropicScrubsCacheControlScope(t *testing.T) {
	// Claude Code in forward-proxy (OAuth) mode adds "scope" to
	// cache_control (prompt-caching-scope beta); Bedrock rejects the
	// unknown key with a generic invalid-request 400. It must be
	// removed everywhere: system blocks, message content blocks,
	// nested tool_result content, and tool definitions.
	body := `{"model":"claude-3","max_tokens":100,
		"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral","scope":"session"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"out","cache_control":{"type":"ephemeral","scope":"global"}}]}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"cache_control":{"scope":"keep-me"}}}]}
		],
		"tools":[{"name":"Bash","description":"d","input_schema":{"type":"object","properties":{"cache_control":{"type":"string","description":"keep-me"}}},"cache_control":{"type":"ephemeral","scope":"global"}}]}`
	gotBody, _ := anthropicPOST(t, body)

	raw, _ := json.Marshal(gotBody)
	if n := strings.Count(string(raw), "keep-me"); n != 2 {
		t.Errorf("tool_use input / input_schema were modified (found %d of 2 keep-me markers): %s", n, raw)
	}
	if strings.Contains(string(raw), `"scope":"global"`) || strings.Contains(string(raw), `"scope":"session"`) {
		t.Errorf("cache_control scope not fully scrubbed: %s", raw)
	}
	// The allowed keys survive.
	sys := gotBody["system"].([]any)[0].(map[string]any)
	cc := sys["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" || cc["ttl"] != "1h" {
		t.Errorf("system cache_control lost allowed keys: %v", cc)
	}
}

func TestAnthropicCapsMaxTokensNonStreaming(t *testing.T) {
	gotBody, _ := anthropicPOST(t, `{"model":"claude-3","messages":[],"max_tokens":16384}`)
	if mt, _ := gotBody["max_tokens"].(float64); mt != NonStreamMaxTokensCap {
		t.Errorf("max_tokens = %v, want %d", mt, NonStreamMaxTokensCap)
	}
}

func TestAnthropicDoesNotCapMaxTokensStreaming(t *testing.T) {
	gotBody, _ := anthropicPOST(t, `{"model":"claude-3","messages":[],"max_tokens":64000,"stream":true}`)
	if mt, _ := gotBody["max_tokens"].(float64); mt != 64000 {
		t.Errorf("max_tokens = %v, want 64000 (streaming should not be capped)", mt)
	}
}

// metadata makes prism re-encode the body, which must not round an ID
// above 2^53 in a tool call's input.
func TestAnthropicKeepsLargeIntegers(t *testing.T) {
	var gotRaw []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRaw, _ = io.ReadAll(r.Body)
	})
	body := `{"model":"m","max_tokens":100,"stream":true,"metadata":{"user_id":"x"},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"get","input":{"tweet_id":1790000000000000123}}]}]}`
	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	AnthropicMiddleware(next, testLogger, false).ServeHTTP(httptest.NewRecorder(), req)

	if bytes.Contains(gotRaw, []byte("metadata")) {
		t.Fatalf("metadata was not stripped: %s", gotRaw)
	}
	if !bytes.Contains(gotRaw, []byte(`"tweet_id":1790000000000000123`)) {
		t.Errorf("tool input changed: %s", gotRaw)
	}
}

func TestAnthropicShortCircuitsOutputConfigFormat(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler should not be called")
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	body := `{"model":"claude-3","messages":[],"output_config":{"format":"json"}}`
	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_request_error")) {
		t.Errorf("body = %s, want anthropic-style error JSON", rec.Body.String())
	}
}

func TestAnthropicLeavesCleanBodyUntouched(t *testing.T) {
	// A body with nothing to scrub must pass through byte-identical
	// (no JSON re-marshalling, which would reorder keys).
	body := `{"model":"claude-3","messages":[{"role":"user","content":"hi"}],"max_tokens":100,"stream":true}`
	var gotRaw []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRaw, _ = io.ReadAll(r.Body)
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if string(gotRaw) != body {
		t.Errorf("clean body was rewritten:\n got: %s\nwant: %s", gotRaw, body)
	}
}

func TestAnthropicPassesNonPOSTThrough(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("GET", "/v1/messages", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if !called {
		t.Error("next handler was not called for GET request")
	}
}

func TestAnthropicPassesNonMessagesPathThrough(t *testing.T) {
	body := `{"metadata":{"user":"x"}}`
	var gotRaw []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRaw, _ = io.ReadAll(r.Body)
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/complete", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if string(gotRaw) != body {
		t.Errorf("non-/v1/messages body was modified: %s", gotRaw)
	}
}

func TestAnthropicPassesInvalidJSONThrough(t *testing.T) {
	body := `not json at all`
	var gotRaw []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRaw, _ = io.ReadAll(r.Body)
	})
	handler := AnthropicMiddleware(next, testLogger, false)

	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if string(gotRaw) != body {
		t.Errorf("invalid JSON body was modified: %s", gotRaw)
	}
}
