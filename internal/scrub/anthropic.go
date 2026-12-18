// Package scrub normalises API requests for the cluster's gateways.
// Both the local router and the MITM forward proxy apply the same
// scrubbing, so requests reach the gateway in an identical shape
// regardless of how the client connects to prism.
package scrub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
)

// NonStreamMaxTokensCap is the largest max_tokens the Bedrock-backed
// gateway accepts for non-streaming requests. Above it, Bedrock rejects
// the call with "request needs to use streaming" (verified: 8192 → 200,
// 8193 → 400).
const NonStreamMaxTokensCap = 8192

// anthropicStripFields are top-level /v1/messages request fields the
// Bedrock-backed gateway rejects. Add new ones here when a new Claude
// Code feature breaks.
var anthropicStripFields = []string{
	"metadata",
	"context_management",
	"diagnostics",
	"fallbacks",
	// Claude Code sends this only when it thinks it's talking to
	// api.anthropic.com (forward-proxy mode). The gateway refuses it and
	// Claude Code only stops sending it for the session, so stripping it
	// saves that round trip. Never add `thread` here: the gateway's 400 is
	// what tells Claude Code to stop using server-side threads (see
	// docs/dev/gateway.md), and stripping it would silently lose the conversation.
	"data_flow",
}

// thinking and output_config carry the thinking level, so they pass
// through with only what the Bedrock-backed gateway accepts in them
// (checked 2026-11-29 against claude-opus-5-5 and claude-sonnet-5):
//
//   - thinking of type "adaptive", with display "summarized" or
//     "omitted" ("updates" is rejected). A thinking object of any other
//     type is dropped whole and the model's default applies. Both models
//     refuse "enabled", taking only adaptive thinking. claude-sonnet-5
//     takes "disabled", but claude-opus-5-5 refuses it with a 400, as
//     Anthropic's own API does, so passing it would turn a request that
//     works today, on the model's default, into one that fails;
//   - output_config.effort. task_budget is rejected ("Extra inputs are
//     not permitted"). format is answered with a 400 by anthropicBody
//     before this runs; if that goes, format has to be added here, or it
//     would be stripped without a word.
var (
	thinkingDisplayValues = map[string]bool{"summarized": true, "omitted": true}
	outputConfigKeys      = map[string]bool{"effort": true}
)

// EffortLevels are the values of output_config.effort, lowest first:
// the API's vocabulary, which anthropic_max_effort is checked against.
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// anthropicStripToolTypePrefixes match the "type" of server tools the
// Bedrock-backed gateway rejects ("tool type '...' is not supported for
// this model"). Matching by prefix covers future dated versions of the
// same tool. Claude Code adds advisor_YYYYMMDD when it believes it is
// talking to the real API.
var anthropicStripToolTypePrefixes = []string{
	"advisor_",
}

// cacheControlAllowedKeys are the cache_control keys the Bedrock-backed
// gateway accepts. Claude Code in forward-proxy (OAuth) mode adds
// "scope" (prompt-caching-scope beta), which Bedrock rejects with a
// generic "inference provider rejected the request" 400. The gateway
// validates cache_control strictly, so unknown keys are removed; by
// contrast it ignores unknown keys elsewhere (e.g. per-tool
// advanced-tool-use fields), which are left untouched to keep
// tampering minimal.
var cacheControlAllowedKeys = map[string]bool{
	"type": true,
	"ttl":  true,
}

// StripAuthHeaders removes client-supplied auth headers. The tunnel
// authenticates via mTLS — dummy tokens from env vars (e.g. "teleport")
// would otherwise be rejected by the gateway.
func StripAuthHeaders(h http.Header) {
	h.Del("Authorization")
	h.Del("X-Api-Key")
}

// AnthropicMiddleware wraps next with AnthropicRequest scrubbing.
func AnthropicMiddleware(next http.Handler, logger *log.Logger, debug bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if AnthropicRequest(w, r, logger, debug) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// AnthropicRequest scrubs an Anthropic-bound request in place. It
// strips auth headers, and for JSON POSTs to /v1/messages rewrites the
// body for Bedrock compatibility. It returns true when it has already
// written a response (short-circuit or read error) and the caller must
// not forward the request.
func AnthropicRequest(w http.ResponseWriter, r *http.Request, logger *log.Logger, debug bool) bool {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	StripAuthHeaders(r.Header)

	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/messages") {
		return false
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return false
	}

	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		http.Error(w, "prism: read body: "+err.Error(), http.StatusBadRequest)
		return true
	}

	body, format := anthropicBody(body, logger, debug)
	if format {
		if debug {
			logger.Printf("scrub: short-circuit 400 (output_config.format) %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prism: output_config.format is not supported by the cluster gateway"}}`+"\n")
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", fmt.Sprint(len(body)))
	return false
}

// anthropicBody rewrites a /v1/messages JSON body for Bedrock
// compatibility. Unparseable bodies are returned unchanged.
//
// It reports format when the request asks for structured output
// (output_config.format), which the gateway cannot honour. Silently
// stripping it would corrupt the caller's expectations, so these requests
// are rejected outright; Claude Code retries without it.
func anthropicBody(body []byte, logger *log.Logger, debug bool) (out []byte, format bool) {
	obj, err := DecodeObject(body)
	if err != nil {
		return body, false
	}
	if oc, _ := obj["output_config"].(map[string]any); oc != nil {
		if _, ok := oc["format"]; ok {
			return body, true
		}
	}
	changed := false
	if stripFields(obj, anthropicStripFields, extra.AnthropicFields) {
		changed = true
	}
	if scrubThinking(obj) {
		changed = true
	}
	if scrubOutputConfig(obj) {
		changed = true
	}
	if stripMessageOutputConfig(obj, logger, debug) {
		changed = true
	}
	if capEffort(obj, logger, debug) {
		changed = true
	}
	// Sanitize cache_control everywhere it can appear: system blocks,
	// message content (including nested tool_result content), and
	// tool definitions. The tools walk stays at the top level of each
	// tool so JSON-schema property names inside input_schema (which
	// could legitimately be called "cache_control") are left alone.
	if scrubCacheControls(obj["system"]) {
		changed = true
	}
	if scrubCacheControls(obj["messages"]) {
		changed = true
	}
	toolPrefixes := append(anthropicStripToolTypePrefixes[:len(anthropicStripToolTypePrefixes):len(anthropicStripToolTypePrefixes)], extra.AnthropicToolTypes...)
	if stripToolTypes(obj, toolPrefixes, logger, debug) {
		changed = true
	}
	if tools, ok := obj["tools"].([]any); ok {
		for _, t := range tools {
			if tool, ok := t.(map[string]any); ok {
				if scrubCacheControl(tool) {
					changed = true
				}
			}
		}
	}
	streaming, _ := obj["stream"].(bool)
	if !streaming {
		if mt, ok := numberAsFloat(obj["max_tokens"]); ok && mt > NonStreamMaxTokensCap {
			if debug {
				logger.Printf("scrub: capping max_tokens %.0f → %d (non-streaming)", mt, NonStreamMaxTokensCap)
			}
			obj["max_tokens"] = NonStreamMaxTokensCap
			// Thinking shares that cap with the answer, so an effort above
			// low or medium (no current model's default is lower) is
			// dropped and the model's default applies, as it did when prism
			// stripped output_config from every request.
			if oc, ok := obj["output_config"].(map[string]any); ok {
				if v, present := oc["effort"]; present {
					if e, _ := v.(string); e != "low" && e != "medium" {
						if debug {
							logger.Printf("scrub: dropping effort %v (non-streaming, max_tokens capped)", v)
						}
						delete(oc, "effort")
					}
				}
				if len(oc) == 0 {
					delete(obj, "output_config")
				}
			}
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	if debug {
		logger.Printf("scrub: /v1/messages model=%v stream=%v keys=%v", obj["model"], obj["stream"], mapKeys(obj))
	}
	rewritten, err := json.Marshal(obj)
	if err != nil {
		return body, false
	}
	return rewritten, false
}

// scrubThinking keeps an adaptive thinking object, with only the display
// values the gateway accepts, and drops any other, reporting whether it
// changed anything.
func scrubThinking(obj map[string]any) bool {
	v, present := obj["thinking"]
	if !present {
		return false
	}
	t, ok := v.(map[string]any)
	if !ok || t["type"] != "adaptive" {
		delete(obj, "thinking")
		return true
	}
	changed := false
	for k, val := range t {
		display, _ := val.(string)
		keep := k == "type" || (k == "display" && thinkingDisplayValues[display])
		if !keep {
			delete(t, k)
			changed = true
		}
	}
	return changed
}

// scrubOutputConfig keeps only the output_config keys the gateway
// accepts, dropping the object when none is left.
func scrubOutputConfig(obj map[string]any) bool {
	v, present := obj["output_config"]
	if !present {
		return false
	}
	oc, ok := v.(map[string]any)
	if !ok {
		delete(obj, "output_config")
		return true
	}
	changed := false
	for k := range oc {
		if !outputConfigKeys[k] {
			delete(oc, k)
			changed = true
		}
	}
	if len(oc) == 0 {
		delete(obj, "output_config")
		changed = true
	}
	return changed
}

// stripMessageOutputConfig drops output_config from inside messages,
// reporting whether it removed any. Claude Code puts the effort in a
// role "system" message's output_config (a mid-conversation effort
// change; from 2.1.352 on every request, beside the top-level one), and
// the gateway rejects it: "messages.1.output_config: Extra inputs are
// not permitted". Claude Code's retry sends the same request without it,
// so the 400 changed nothing but cost the tenant: the gateway charges a
// failed request its whole max_tokens. The message itself stays.
func stripMessageOutputConfig(obj map[string]any, logger *log.Logger, debug bool) bool {
	msgs, _ := obj["messages"].([]any)
	changed := false
	for i, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if _, present := msg["output_config"]; present {
			if debug {
				logger.Printf("scrub: dropping messages.%d.output_config", i)
			}
			delete(msg, "output_config")
			changed = true
		}
	}
	return changed
}

// capEffort lowers an output_config.effort above anthropic_max_effort to
// the cap. An effort not in EffortLevels is left for the gateway to judge.
func capEffort(obj map[string]any, logger *log.Logger, debug bool) bool {
	limit := slices.Index(EffortLevels, extra.AnthropicMaxEffort)
	oc, _ := obj["output_config"].(map[string]any)
	effort, _ := oc["effort"].(string)
	if limit < 0 || slices.Index(EffortLevels, effort) <= limit {
		return false
	}
	if debug {
		logger.Printf("scrub: capping effort %s → %s (anthropic_max_effort)", effort, extra.AnthropicMaxEffort)
	}
	oc["effort"] = extra.AnthropicMaxEffort
	return true
}

// scrubCacheControls recursively drops unsupported keys from every
// cache_control object under v, reporting whether anything was removed.
func scrubCacheControls(v any) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		if scrubCacheControl(x) {
			changed = true
		}
		for k, child := range x {
			// Don't descend into tool_use inputs — arbitrary user data
			// where a key called "cache_control" is not ours to touch.
			if k == "input" {
				continue
			}
			if scrubCacheControls(child) {
				changed = true
			}
		}
	case []any:
		for _, child := range x {
			if scrubCacheControls(child) {
				changed = true
			}
		}
	}
	return changed
}

// scrubCacheControl sanitizes the cache_control object directly on m,
// if present.
func scrubCacheControl(m map[string]any) bool {
	cc, ok := m["cache_control"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for k := range cc {
		if !cacheControlAllowedKeys[k] {
			delete(cc, k)
			changed = true
		}
	}
	return changed
}

// DecodeObject is json.Unmarshal with UseNumber, so integers above 2^53
// (IDs in a tool call's input) aren't rounded when the body is re-encoded.
func DecodeObject(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("data after the JSON value")
	}
	return obj, nil
}

func numberAsFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
