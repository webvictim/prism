//go:build !windows

package integration

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// appHeader is faketsh.AppHeader: which tunnel a request came through.
const appHeader = "X-Fake-App"

// fakeGateway plays the cluster: Teleport's LLM proxy behind both app
// tunnels, and the answers to every tsh command other than `proxy app`.
//
// Its refusals copy what docs/dev/gateway.md records about the real gateway, each
// verified live there, so a quirk prism works around is a test here
// instead of only a paragraph. It is strict where the real one is: a
// field prism should have scrubbed gets the real gateway's 400.
type fakeGateway struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	cfg      gatewayConfig
	requests []gatewayRequest
	tshCalls [][]string
}

// gatewayConfig is how the cluster behaves. Tests change it with
// configure while prism is running.
type gatewayConfig struct {
	// What the cluster serves. anthropic and responses models answer on
	// their own route; chat models only on /v1/chat/completions.
	anthropicModels []string
	responsesModels []string
	chatModels      []string
	// Models that refuse temperature, as reasoning models do.
	noTemperature []string
	// fallback, when set, serves any unlisted Anthropic model, as a
	// gateway with a fallback model configured does: silently.
	fallback string
	// quotaExhausted makes every inference request a quota refusal.
	quotaExhausted bool
	// unavailable makes every inference request a 503, as an upstream
	// provider outage does.
	unavailable bool
	// loginExpired makes tsh status report the login as expired.
	loginExpired bool
	// loginUntil is when the login expires; zero is 12 hours from now. As
	// with a real tsh, `tsh login` changes a live login only with --force.
	loginUntil time.Time
	// loggedOutOf are clusters (host:port) with no login at all, for a
	// tsh aimed at them with --proxy.
	loggedOutOf []string
	// beamsRefused makes `tsh beams ls` fail as it does for an account
	// without a Beams role.
	beamsRefused bool
	// anyAnthropicModel serves every model asked for by its own name, for a
	// client that picks its own.
	anyAnthropicModel bool
	// readFile makes the model call the Read tool on this path before it
	// answers, so that a client takes a second turn.
	readFile string
	// endedAppSessions are apps whose app session has ended: Teleport
	// refuses their tunnel's certificate with a plain-text 403 "invalid
	// session" until `tsh app login <app>` issues a new one.
	endedAppSessions []string
}

// gatewayRequest is one request as it reached the gateway, after prism.
type gatewayRequest struct {
	App    string
	Method string
	Path   string
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

func newFakeGateway(t *testing.T) *fakeGateway {
	g := &fakeGateway{t: t, cfg: gatewayConfig{
		anthropicModels: []string{"claude-sonnet-5", "claude-opus-5-5"},
		responsesModels: []string{"gpt-6-luna", "gpt-6.1-sol"},
		chatModels:      []string{"moonshotai.kimi-k2.5"},
		noTemperature:   []string{"gpt-6.1-sol"},
	}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) URL() string { return g.srv.URL }

func (g *fakeGateway) configure(fn func(*gatewayConfig)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(&g.cfg)
}

// Requests returns the inference requests the gateway has seen.
func (g *fakeGateway) Requests() []gatewayRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// last returns the most recent request to path, failing without one.
func (g *fakeGateway) last(t *testing.T, path string) gatewayRequest {
	t.Helper()
	rs := g.Requests()
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].Path == path {
			return rs[i]
		}
	}
	t.Fatalf("gateway saw no request to %s; saw %v", path, paths(rs))
	return gatewayRequest{}
}

func paths(rs []gatewayRequest) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// TshCalls returns every tsh command prism ran, `proxy app` excepted.
func (g *fakeGateway) TshCalls() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.tshCalls)
}

func (g *fakeGateway) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_fake/tsh" {
		g.serveTsh(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	req := gatewayRequest{
		App:    r.Header.Get(appHeader),
		Method: r.Method,
		Path:   r.URL.Path,
		Header: r.Header.Clone(),
		Raw:    raw,
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req.Body)
	}
	g.mu.Lock()
	g.requests = append(g.requests, req)
	c := g.cfg
	g.mu.Unlock()

	// The tunnel authenticates with mTLS. A client's own credential is
	// prism's dummy, which the gateway rejects.
	if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
		apiError(w, http.StatusUnauthorized, "invalid x-api-key")
		return
	}
	if slices.Contains(c.endedAppSessions, req.App) {
		// lib/web/app/handler.go: trace.AccessDenied("invalid session").
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "invalid session\n")
		return
	}
	if c.unavailable {
		apiError(w, http.StatusServiceUnavailable, "upstream provider unavailable")
		return
	}
	if c.quotaExhausted {
		apiError(w, http.StatusTooManyRequests, "tokens quota exceeded. Contact your Teleport administrator")
		return
	}

	switch {
	case req.App == "anthropic" && r.URL.Path == "/v1/messages":
		c.messages(w, req)
	case req.App == "openai" && r.URL.Path == "/v1/responses":
		c.responses(w, req)
	case req.App == "openai" && r.URL.Path == "/v1/chat/completions":
		c.chatCompletions(w, req)
	case req.App == "":
		http.Error(w, "fake gateway: request arrived without a tunnel", http.StatusBadRequest)
	default:
		// Teleport's own reply, from trace.NotFound: plain text, no JSON.
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "unsupported endpoint")
	}
}

func apiError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "invalid_request_error", "message": msg},
	})
}

// refuseModel is Teleport's own refusal, which quotes with Go's %q and
// lists what the cluster serves. Older clusters end at "not supported".
func refuseModel(w http.ResponseWriter, model string, served ...string) {
	slices.Sort(served)
	apiError(w, http.StatusBadRequest, fmt.Sprintf("requested model %q is not supported. Use one of the allowed models instead: %s",
		model, strings.Join(served, ", ")))
}

const bedrockRejected = "The inference provider rejected the request as invalid"

func (g gatewayConfig) messages(w http.ResponseWriter, req gatewayRequest) {
	b := req.Body
	model, _ := b["model"].(string)
	served := model
	if !g.anyAnthropicModel && !slices.Contains(g.anthropicModels, model) {
		if g.fallback == "" {
			refuseModel(w, model, slices.Clone(g.anthropicModels)...)
			return
		}
		served = g.fallback
	}
	// thread is Message Threads, which the gateway doesn't serve. Its
	// 400 is what switches Claude Code to stateless, so prism must leave
	// it in and let this refusal through.
	for _, f := range []string{"metadata", "context_management", "diagnostics", "fallbacks", "data_flow", "thread"} {
		if _, ok := b[f]; ok {
			apiError(w, http.StatusBadRequest, f+": Extra inputs are not permitted")
			return
		}
	}
	if oc, ok := b["output_config"].(map[string]any); ok {
		if _, ok := oc["format"]; ok {
			apiError(w, http.StatusBadRequest, "output_config.format: Extra inputs are not permitted")
			return
		}
		if _, ok := oc["task_budget"]; ok {
			apiError(w, http.StatusBadRequest, "output_config.task_budget: Extra inputs are not permitted")
			return
		}
	}
	// Claude Code's mid-conversation effort, in a system message.
	msgs, _ := b["messages"].([]any)
	for i, m := range msgs {
		if _, ok := m.(map[string]any)["output_config"]; ok {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("messages.%d.output_config: Extra inputs are not permitted", i))
			return
		}
	}
	if th, ok := b["thinking"].(map[string]any); ok {
		if th["type"] != "adaptive" {
			apiError(w, http.StatusBadRequest, fmt.Sprintf("thinking type %v is not supported for this model", th["type"]))
			return
		}
	}
	if tools, ok := b["tools"].([]any); ok {
		for _, tl := range tools {
			if typ, _ := tl.(map[string]any)["type"].(string); strings.HasPrefix(typ, "advisor_") {
				apiError(w, http.StatusBadRequest, fmt.Sprintf("tool type '%s' is not supported for this model", typ))
				return
			}
		}
	}
	if badCacheControl(b) {
		apiError(w, http.StatusBadRequest, bedrockRejected)
		return
	}
	stream, _ := b["stream"].(bool)
	if mt, _ := b["max_tokens"].(float64); !stream && mt > 8192 {
		apiError(w, http.StatusBadRequest, "request needs to use streaming")
		return
	}

	usage := map[string]any{"input_tokens": 12, "output_tokens": 5, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 2}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_fake", "type": "message", "role": "assistant", "model": served,
			"content":     []any{map[string]any{"type": "text", "text": "hi there friend"}},
			"stop_reason": "end_turn", "usage": usage,
		})
		return
	}
	start := sseEvent{"message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": served, "content": []any{},
		"usage": map[string]any{"input_tokens": 12, "output_tokens": 1, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 2},
	}}}
	if g.readFile != "" && offersTool(b, "Read") && !bytes.Contains(req.Raw, []byte(`"tool_result"`)) {
		input, _ := json.Marshal(map[string]string{"file_path": g.readFile})
		sse(w, []sseEvent{
			start,
			{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_fake", "name": "Read", "input": map[string]any{}}}},
			{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}}},
			{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
			{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 5}}},
			{"message_stop", map[string]any{"type": "message_stop"}},
		})
		return
	}
	sse(w, []sseEvent{
		start,
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "hi there"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": " friend"}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 5}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	})
}

// offersTool reports whether the request has a tool by this name.
func offersTool(b map[string]any, name string) bool {
	tools, _ := b["tools"].([]any)
	return slices.ContainsFunc(tools, func(t any) bool {
		m, _ := t.(map[string]any)
		return m["name"] == name
	})
}

// badCacheControl reports a cache_control carrying anything but type
// and ttl, anywhere in the body: Bedrock rejects Claude Code's scope.
func badCacheControl(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if k == "cache_control" {
				if cc, ok := x.(map[string]any); ok {
					for ck := range cc {
						if ck != "type" && ck != "ttl" {
							return true
						}
					}
				}
			}
			if badCacheControl(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if badCacheControl(x) {
				return true
			}
		}
	}
	return false
}

func (g gatewayConfig) openAIModelCheck(w http.ResponseWriter, b map[string]any) (string, bool) {
	model, _ := b["model"].(string)
	if _, ok := b["temperature"]; ok && slices.Contains(g.noTemperature, model) {
		apiError(w, http.StatusBadRequest, "the inference provider rejected the request as invalid. Check the request "+
			"body for unsupported or invalid fields: Unsupported parameter: 'temperature' is not supported with this model.")
		return "", false
	}
	return model, true
}

func (g gatewayConfig) responses(w http.ResponseWriter, req gatewayRequest) {
	model, _ := req.Body["model"].(string)
	switch {
	case slices.Contains(g.chatModels, model):
		apiError(w, http.StatusBadRequest, fmt.Sprintf("The model '%s' does not support the '/openai/v1/responses' API", model))
		return
	case !slices.Contains(g.responsesModels, model):
		refuseModel(w, model, slices.Concat(g.responsesModels, g.chatModels)...)
		return
	}
	if _, ok := g.openAIModelCheck(w, req.Body); !ok {
		return
	}
	usage := map[string]any{"input_tokens": 20, "output_tokens": 7, "input_tokens_details": map[string]any{"cached_tokens": 4}}
	resp := map[string]any{
		"id": "resp_fake", "object": "response", "status": "completed", "model": model,
		"output": []any{
			map[string]any{"type": "reasoning", "summary": []any{}},
			map[string]any{"type": "message", "role": "assistant", "content": []any{
				map[string]any{"type": "output_text", "text": "hello from responses"},
			}},
		},
		"usage": usage,
	}
	if stream, _ := req.Body["stream"].(bool); stream {
		sse(w, []sseEvent{
			{"response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_fake", "model": model}}},
			{"response.output_text.delta", map[string]any{"type": "response.output_text.delta", "delta": "hello from "}},
			{"response.output_text.delta", map[string]any{"type": "response.output_text.delta", "delta": "responses"}},
			{"response.completed", map[string]any{"type": "response.completed", "response": resp}},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (g gatewayConfig) chatCompletions(w http.ResponseWriter, req gatewayRequest) {
	model, _ := req.Body["model"].(string)
	switch {
	case slices.Contains(g.responsesModels, model):
		apiError(w, http.StatusBadRequest, "model `"+model+"` isn't supported on this route")
		return
	case !slices.Contains(g.chatModels, model):
		refuseModel(w, model, slices.Concat(g.responsesModels, g.chatModels)...)
		return
	}
	if _, ok := g.openAIModelCheck(w, req.Body); !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "chatcmpl_fake", "object": "chat.completion", "model": model,
		"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": "hello from chat"}}},
		"usage": map[string]any{"prompt_tokens": 9, "completion_tokens": 4, "total_tokens": 13},
	})
}

type sseEvent struct {
	name string
	data any
}

func sse(w http.ResponseWriter, events []sseEvent) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	f, _ := w.(http.Flusher)
	for _, e := range events {
		b, _ := json.Marshal(e.data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.name, b)
		if f != nil {
			f.Flush()
		}
	}
}

// --- tsh ---

type tshReply struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
}

func (g *fakeGateway) serveTsh(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Args []string `json:"args"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	g.mu.Lock()
	g.tshCalls = append(g.tshCalls, in.Args)
	// A new app certificate comes with a new app session.
	if cmd := commandWords(in.Args); has(cmd, "app", "login") {
		app := cmd[len(cmd)-1]
		g.cfg.endedAppSessions = slices.DeleteFunc(slices.Clone(g.cfg.endedAppSessions), func(a string) bool { return a == app })
	} else if len(cmd) > 0 && cmd[0] == "login" {
		// A login is live afterwards, as a real one is once the user
		// finishes it: the daemon starts no tunnel without one.
		proxy := cmp.Or(proxyOf(in.Args), fakeProxy)
		if g.cfg.loginExpired || slices.Contains(g.cfg.loggedOutOf, proxy) || slices.Contains(in.Args, "--force") {
			g.cfg.loginUntil = time.Now().Add(30 * time.Hour)
		}
		g.cfg.loggedOutOf = slices.DeleteFunc(slices.Clone(g.cfg.loggedOutOf), func(p string) bool { return p == proxy })
		g.cfg.loginExpired = false
	}
	c := g.cfg
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c.tsh(in.Args))
}

// tsh answers a tsh command as a cluster with one live login would.
func (g gatewayConfig) tsh(args []string) tshReply {
	cmd := commandWords(args)
	switch {
	case has(cmd, "status") && g.loginExpired:
		return tshReply{Stderr: "ERROR: Active profile expired.\n", Exit: 1}
	case has(cmd, "status") && slices.Contains(g.loggedOutOf, proxyOf(args)):
		return tshReply{Stderr: "ERROR: Not logged in.\n", Exit: 1}
	case has(cmd, "status"):
		until := g.loginUntil
		if until.IsZero() {
			until = time.Now().Add(12 * time.Hour)
		}
		b, _ := json.Marshal(map[string]any{"active": map[string]any{
			"profile_url": "https://" + cmp.Or(proxyOf(args), fakeProxy),
			"username":    "alice@example.com",
			"cluster":     "fake",
			"valid_until": until.UTC().Format(time.RFC3339),
		}})
		return tshReply{Stdout: string(b)}
	case has(cmd, "login") && slices.Contains(args, "--browser=none"):
		// What the daemon's own login reads its link from.
		return tshReply{Stdout: "If browser window does not open automatically, open it by clicking on the link:\n " + fakeLoginLink + "\n> Profile URL: https://" + cmp.Or(proxyOf(args), fakeProxy) + "\n"}
	case has(cmd, "login"):
		return tshReply{Stdout: "> Profile URL: https://" + cmp.Or(proxyOf(args), fakeProxy) + "\n"}
	case has(cmd, "app", "login"):
		return tshReply{Stdout: "Logged into app " + cmd[len(cmd)-1] + ".\n"}
	case has(cmd, "app", "logout"):
		return tshReply{}
	case has(cmd, "apps", "ls"):
		return tshReply{Stdout: g.appsJSON()}
	case has(cmd, "version"):
		return tshReply{Stdout: `{"version":"18.11.13"}`}
	case has(cmd, "beams", "ls") && g.beamsRefused:
		return tshReply{Stderr: "ERROR: access denied to perform action \"list\" on \"beam\"\n", Exit: 1}
	case has(cmd, "beams", "ls"):
		return tshReply{Stdout: "[]\n"}
	}
	return tshReply{Stderr: fmt.Sprintf("faketsh: no fake answer for %q\n", args), Exit: 1}
}

// fakeLoginLink is the callback link faketsh's `tsh login --browser=none`
// prints, as a real one's local callback.
const fakeLoginLink = "http://127.0.0.1:54321/fake-sso-callback"

// proxyOf is the cluster a tsh command was aimed at with --proxy, or "".
func proxyOf(args []string) string {
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, "--proxy="); ok {
			return p
		}
	}
	return ""
}

// commandWords drops tsh's global flags, so a command can be matched
// whatever prism puts in front of it.
func commandWords(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-i":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			out = append(out, a)
		}
	}
	return out
}

func has(cmd []string, words ...string) bool {
	return len(cmd) >= len(words) && slices.Equal(cmd[:len(words)], words)
}

func (g gatewayConfig) appsJSON() string {
	app := func(name, format string, models ...[]string) map[string]any {
		var ms []any
		for _, list := range models {
			for _, m := range list {
				ms = append(ms, map[string]any{"name": m, "provider_name": m})
			}
		}
		return map[string]any{
			"kind":     "app",
			"metadata": map[string]any{"name": name},
			"spec": map[string]any{
				"public_addr": name + "." + fakeProxyHost,
				"uri":         "https://example.invalid",
				"inference":   map[string]any{"format": format, "provider": name, "models": ms},
			},
		}
	}
	b, _ := json.Marshal([]any{
		app("anthropic", "anthropic", g.anthropicModels),
		app("openai", "openai", g.responsesModels, g.chatModels),
	})
	return string(b)
}
