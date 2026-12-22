package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/egress"
	"github.com/webvictim/prism/internal/jsonc"
)

// fakeVia is a source whose probe answers from a table and counts calls,
// so tests can tell which models were asked about.
func fakeVia(anthropic, openai []string, chatOnly ...string) (*viaPrismSource, *[]string) {
	var mu sync.Mutex
	var probed []string
	src := &viaPrismSource{
		Anthropic: anthropic,
		OpenAI:    openai,
		Warn:      &bytes.Buffer{},
		Probe: func(m string) (string, error) {
			mu.Lock()
			defer mu.Unlock()
			probed = append(probed, m)
			if slices.Contains(chatOnly, m) {
				return routeChat, nil
			}
			return routeResponses, nil
		},
	}
	return src, &probed
}

func TestPlaceProbesOnlyUnknownOpenAIModels(t *testing.T) {
	src, probed := fakeVia([]string{"claude-a"}, []string{"gpt-a", "kimi", "gpt-b"}, "kimi")
	got := src.place(map[string]string{"gpt-b": routeResponses}, false)
	want := map[string]string{"claude-a": routeMessages, "gpt-a": routeResponses, "kimi": routeChat, "gpt-b": routeResponses}
	if len(got) != len(want) {
		t.Fatalf("place = %v, want %v", got, want)
	}
	for m, r := range want {
		if got[m] != r {
			t.Errorf("%s: route %q, want %q", m, got[m], r)
		}
	}
	slices.Sort(*probed)
	if !slices.Equal(*probed, []string{"gpt-a", "kimi"}) {
		t.Errorf("probed %v, want only the models the config didn't have", *probed)
	}
}

// A model whose route can't be learned is left out, not guessed: the
// guess would be remembered by the provider it was filed under.
func TestPlaceLeavesOutUnprobeableModels(t *testing.T) {
	warn := &bytes.Buffer{}
	src := viaPrismSource{OpenAI: []string{"gpt"}, Warn: warn,
		Probe: func(string) (string, error) { return "", os.ErrDeadlineExceeded }}
	if got := src.place(nil, false); len(got) != 0 {
		t.Errorf("place = %v, want nothing", got)
	}
	if !strings.Contains(warn.String(), "left out gpt") {
		t.Errorf("warning = %q", warn.String())
	}
}

func TestProbeOpenAIRoute(t *testing.T) {
	defer func(d time.Duration) { probeRateLimitWait = d }(probeRateLimitWait)
	probeRateLimitWait = time.Millisecond
	var busyOnce atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("probe went to %s", r.URL.Path)
		}
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		switch {
		case strings.Contains(b.String(), `"kimi"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"The model 'moonshotai.kimi-k2.5' does not support the '/openai/v1/responses' API"}}`))
		case strings.Contains(b.String(), `"down"`):
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`tunnel down`))
		case strings.Contains(b.String(), `"busy-once"`) && !busyOnce.Swap(true):
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case strings.Contains(b.String(), `"busy"`):
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		case strings.Contains(b.String(), `"gone"`):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"invalid_request_error","message":"The model 'openai.gone' does not exist"}`))
		case strings.Contains(b.String(), `"flaky"`):
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"try again"}}`))
		case strings.Contains(b.String(), `"refused"`):
			// prism's own reply with its circuit breaker open, or no login.
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"prism: request not sent"}}`))
		case strings.Contains(b.String(), `"unauthorized"`):
			w.WriteHeader(http.StatusUnauthorized)
		case strings.Contains(b.String(), `"odd"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"something else"}}`))
		default:
			_, _ = w.Write([]byte(`{"object":"response"}`))
		}
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	// "busy-once" is rate limited the first time only: the retry answers.
	for model, want := range map[string]string{"gpt": routeResponses, "kimi": routeChat, "odd": routeResponses, "busy-once": routeResponses} {
		got, err := probeOpenAIRoute(port, model)
		if err != nil || got != want {
			t.Errorf("%s: route %q, err %v; want %q", model, got, err, want)
		}
	}
	for _, model := range []string{"refused", "unauthorized"} {
		if route, err := probeOpenAIRoute(port, model); err == nil {
			t.Errorf("%s: filed under %q, which would be remembered", model, route)
		}
	}
	if _, err := probeOpenAIRoute(port, "down"); err == nil {
		t.Error("a 502 from the router should be an error, not a route")
	}
	// A 429, a 404 or a 5xx says nothing about the route: filing the model
	// under Responses would be remembered, and a chat-only model would stay
	// broken.
	for _, model := range []string{"busy", "gone", "flaky"} {
		if got, err := probeOpenAIRoute(port, model); err == nil {
			t.Errorf("%s: route %q, want an error", model, got)
		}
	}
}

// A fresh setup probes every listed OpenAI model; all at once, the gateway
// rate-limits most of them, so place keeps probeConcurrency in flight.
func TestPlaceCapsProbesInFlight(t *testing.T) {
	var inFlight, peak atomic.Int32
	s := viaPrismSource{Warn: io.Discard, Probe: func(string) (string, error) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		inFlight.Add(-1)
		return routeResponses, nil
	}}
	for i := range 8 {
		s.OpenAI = append(s.OpenAI, fmt.Sprintf("m%d", i))
	}
	if got := len(s.place(nil, false)); got != 8 {
		t.Fatalf("placed %d models, want 8", got)
	}
	if p := peak.Load(); p > probeConcurrency {
		t.Errorf("%d probes in flight, want at most %d", p, probeConcurrency)
	}
}

func TestRetryWait(t *testing.T) {
	defer func(d time.Duration) { probeRateLimitWait = d }(probeRateLimitWait)
	probeRateLimitWait = 2 * time.Second
	for h, want := range map[string]time.Duration{
		"": 2 * time.Second, "soon": 2 * time.Second, "1": time.Second,
		"0": time.Millisecond, "60": 2 * time.Second,
	} {
		if got := retryWait(h); got != want {
			t.Errorf("retryWait(%q) = %v, want %v", h, got, want)
		}
	}
}

const opencodeFixture = `{
  "$schema": "https://opencode.ai/config.json",
  // These bill straight to the vendor.
  "disabled_providers": ["openai", "anthropic"],
  "plugins": ["opencode-brave-websearch"],
  "provider": {
    // llama-swap on the LAN
    "gaia": {
      "npm": "@ai-sdk/openai-compatible",
      "options": { "baseURL": "http://127.0.0.1:8080/v1" },
      "models": { "qwen": { "name": "Qwen" } }
    }
  }
}
`

func readOpencode(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := jsonc.Unmarshal(b, &v); err != nil {
		t.Fatalf("written config doesn't parse: %v\n%s", err, b)
	}
	return v
}

func dig(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

// The gateway serves Kimi and GLM thinking only at reasoning_effort
// "high"; this server answers the way it did on 2026-11-29.
func TestProbeChatThinking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("probe went to %s", r.URL.Path)
		}
		// Setup's own requests: without these, required mode with a lapsed
		// login refuses every level with a 400, saved as "doesn't think".
		if r.Header.Get(egress.InternalHeader) == "" || r.Header.Get(egress.NoStartHeader) == "" {
			t.Errorf("probe headers: %v", r.Header)
		}
		var body struct {
			Model  string `json:"model"`
			Effort string `json:"reasoning_effort"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case body.Model == "busy":
			w.WriteHeader(http.StatusTooManyRequests)
		case body.Model == "gone":
			w.WriteHeader(http.StatusNotFound)
		case body.Model == "flaky":
			w.WriteHeader(http.StatusServiceUnavailable)
		case body.Model == "forbidden":
			w.WriteHeader(http.StatusForbidden)
		case body.Model == "html":
			_, _ = w.Write([]byte(`<html>gateway</html>`))
		case body.Model == "rc" && body.Effort == "high":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"$12","reasoning_content":"3 pens cost $2..."}}]}`))
		case body.Effort == "minimal" || body.Effort == "xhigh" || body.Effort == "max":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"the inference provider rejected the request as invalid"}}`))
		case body.Effort == "high" && body.Model != "plain":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"$12","reasoning":"3 pens cost $2, so 18 pens..."}}]}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"$12"}}]}`))
		}
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	got, err := probeChatThinking(port, "kimi")
	if err != nil || len(got) != 1 || !got["high"] {
		t.Errorf("kimi: %v, %v; want only high", got, err)
	}
	if got, err := probeChatThinking(port, "plain"); err != nil || len(got) != 0 {
		t.Errorf("a model that never thinks: %v, %v; want no levels", got, err)
	}
	if got, err := probeChatThinking(port, "rc"); err != nil || len(got) != 1 || !got["high"] {
		t.Errorf("reasoning_content: %v, %v; want only high", got, err)
	}
	// Only a readable 200 or a 400 is an answer; anything else is asked again.
	for _, m := range []string{"busy", "gone", "flaky", "forbidden", "html"} {
		if got, err := probeChatThinking(port, m); err == nil {
			t.Errorf("%s counted as an answer: %v", m, got)
		}
	}
}

func TestPiThinkingMap(t *testing.T) {
	for _, tt := range []struct {
		thinks map[string]bool
		want   map[string]any
	}{
		{map[string]bool{"high": true}, map[string]any{"minimal": nil, "low": nil, "medium": nil, "high": "high"}},
		{map[string]bool{"medium": true, "high": true, "max": true}, map[string]any{"minimal": nil, "low": nil, "medium": "medium", "high": "high", "max": "max"}},
		{map[string]bool{}, nil},
	} {
		if got := piThinkingMap(tt.thinks); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("piThinkingMap(%v) = %v, want %v", tt.thinks, got, tt.want)
		}
	}
}

// A chat/completions-only model Pi's registry doesn't describe gets the
// thinking levels the gateway answers for. One whose levels couldn't be
// asked is left out and asked again next time; one already in the file is
// kept as it was, and --overwrite keeps the levels an entry already has
// rather than asking again.
func TestWritePiModelsConfigAsksChatThinking(t *testing.T) {
	piDir := t.TempDir()
	writeJSONFixture(t, filepath.Join(piDir, "models-store.json"), map[string]piStoreProvider{
		piAnthropic: {Models: []map[string]any{{"id": "anthropic-model"}}},
		piOpenAI:    {Models: []map[string]any{{"id": "dsc", "reasoning": true}}},
	})
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{"providers": map[string]any{
		"prism-openai-chat": map[string]any{"models": []any{map[string]any{"id": "old", "name": "old via prism"}}},
	}})
	src, _ := fakeVia(nil, []string{"dsc", "glm", "gpt", "kimi", "old", "plain"}, "dsc", "glm", "kimi", "old", "plain")
	var asked []string
	answer := func(m string) (map[string]bool, error) {
		asked = append(asked, m)
		switch m {
		case "glm":
			return nil, errors.New("rate limited")
		case "plain":
			return map[string]bool{}, nil
		}
		return map[string]bool{"high": true}, nil
	}
	src.Thinking = answer
	chatModels := func(t *testing.T) map[string]map[string]any {
		t.Helper()
		cfg, _ := loadPiConfig(filepath.Join(piDir, "models.json"))
		out := map[string]map[string]any{}
		for _, m := range cfg["providers"].(map[string]any)["prism-openai-chat"].(map[string]any)["models"].([]any) {
			entry := m.(map[string]any)
			out[entry["id"].(string)] = entry
		}
		return out
	}

	if _, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"glm", "kimi", "plain"}) {
		t.Errorf("asked %v, want the new chat models Pi's registry doesn't describe", asked)
	}
	chat := chatModels(t)
	if _, ok := chat["glm"]; ok {
		t.Error("glm was written although its levels couldn't be asked")
	}
	want := map[string]any{"minimal": nil, "low": nil, "medium": nil, "high": "high"}
	if kimi := chat["kimi"]; kimi["reasoning"] != true || !reflect.DeepEqual(kimi["thinkingLevelMap"], want) {
		t.Errorf("kimi = %v, want reasoning with only high offered", kimi)
	}
	if plain := chat["plain"]; plain == nil || plain["reasoning"] != false || plain["thinkingLevelMap"] != nil {
		t.Errorf("plain = %v, want an entry recorded as not thinking", plain)
	}
	if dsc := chat["dsc"]; dsc["reasoning"] != true || dsc["thinkingLevelMap"] != nil {
		t.Errorf("dsc = %v, want the registry's reasoning and no probe", dsc)
	}
	warn := src.Warn.(*bytes.Buffer).String()
	for _, w := range []string{"left out glm", "plain doesn't think"} {
		if !strings.Contains(warn, w) {
			t.Errorf("no %q in %q", w, warn)
		}
	}

	asked = nil
	src.Thinking = func(m string) (map[string]bool, error) {
		asked = append(asked, m)
		return map[string]bool{"high": true}, nil
	}
	if _, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"glm"}) {
		t.Errorf("second run asked %v, want only the model left out before", asked)
	}

	asked = nil
	src.Thinking = func(m string) (map[string]bool, error) {
		asked = append(asked, m)
		return nil, errors.New("rate limited")
	}
	src.Warn = &bytes.Buffer{}
	if _, err := writePiModelsConfig(piDir, 7331, false, "", "", src, true); err != nil {
		t.Fatal(err)
	}
	chat = chatModels(t)
	if chat["kimi"]["reasoning"] != true || chat["glm"]["reasoning"] != true {
		t.Errorf("--overwrite lost levels an entry had: kimi %v, glm %v", chat["kimi"], chat["glm"])
	}
	if old := chat["old"]; old == nil {
		t.Error("--overwrite dropped old, whose levels couldn't be asked")
	}
	if chat["plain"]["reasoning"] != false {
		t.Errorf("--overwrite lost plain's answer: %v", chat["plain"])
	}
	if !slices.Equal(asked, []string{"old"}) {
		t.Errorf("--overwrite asked %v, want only the entry never asked", asked)
	}
}

func TestWriteOpencodeConfigAddsViaPrismProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.jsonc")
	if err := os.WriteFile(path, []byte(opencodeFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	src, probed := fakeVia([]string{"claude-a"}, []string{"gpt-a", "kimi"}, "kimi")

	res, err := writeOpencodeConfig(path, 7331, *src, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Total != 3 || res.Backup != "" {
		t.Errorf("result = %+v", res)
	}
	raw, _ := os.ReadFile(path)
	for _, keep := range []string{"// These bill straight to the vendor.", "// llama-swap on the LAN", `"plugins": ["opencode-brave-websearch"]`} {
		if !strings.Contains(string(raw), keep) {
			t.Errorf("lost %q", keep)
		}
	}
	doc := readOpencode(t, path)
	if dig(doc, "provider", "gaia", "models", "qwen", "name") != "Qwen" {
		t.Error("an unrelated provider changed")
	}
	for id, want := range map[string]struct{ npm, model string }{
		"prism-anthropic":   {"@ai-sdk/anthropic", "claude-a"},
		"prism-openai":      {"@ai-sdk/openai", "gpt-a"},
		"prism-openai-chat": {"@ai-sdk/openai-compatible", "kimi"},
	} {
		if got := dig(doc, "provider", id, "npm"); got != want.npm {
			t.Errorf("%s npm = %v, want %s", id, got, want.npm)
		}
		if got := dig(doc, "provider", id, "options", "baseURL"); got != "http://127.0.0.1:7331/v1" {
			t.Errorf("%s baseURL = %v", id, got)
		}
		if got := dig(doc, "provider", id, "options", "apiKey"); got != "teleport" {
			t.Errorf("%s apiKey = %v", id, got)
		}
		if got := dig(doc, "provider", id, "models", want.model, "name"); got != want.model+" via prism" {
			t.Errorf("%s model name = %v", id, got)
		}
	}

	// Again, on a new port and with a user's edit to an entry: nothing is
	// probed again, the edit stays, and only the URLs move.
	edited, _ := jsonc.Set(raw, []string{"provider", "prism-openai-chat", "models", "kimi", "limit"}, map[string]any{"context": 262144})
	_ = os.WriteFile(path, edited, 0o600)
	*probed = nil
	res, err = writeOpencodeConfig(path, 7400, *src, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(*probed) != 0 {
		t.Errorf("re-probed %v", *probed)
	}
	doc = readOpencode(t, path)
	if dig(doc, "provider", "prism-openai-chat", "models", "kimi", "limit", "context") != float64(262144) {
		t.Error("user's edit to an entry was lost")
	}
	if got := dig(doc, "provider", "prism-anthropic", "options", "baseURL"); got != "http://127.0.0.1:7400/v1" {
		t.Errorf("baseURL after port change = %v", got)
	}

	// And with nothing to change, nothing is written.
	if res, err = writeOpencodeConfig(path, 7400, *src, false); err != nil || res.Changed {
		t.Errorf("idempotent run: changed=%v err=%v", res.Changed, err)
	}
}

func TestWriteOpencodeConfigKeepsAnEditMadeDuringTheProbe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.jsonc")
	if err := os.WriteFile(path, []byte(opencodeFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	edit := `{"provider":{"gaia":{"npm":"@ai-sdk/openai-compatible"}}}`
	src, _ := fakeVia(nil, []string{"kimi"}, "kimi")
	probe := src.Probe
	src.Probe = func(m string) (string, error) {
		if err := os.WriteFile(path, []byte(edit), 0o600); err != nil {
			t.Error(err)
		}
		return probe(m)
	}
	if _, err := writeOpencodeConfig(path, 7331, *src, false); !errors.Is(err, errChangedMeanwhile) {
		t.Errorf("err = %v, want errChangedMeanwhile", err)
	}
	if b, _ := os.ReadFile(path); string(b) != edit {
		t.Errorf("config = %s, want the edit kept", b)
	}
}

func TestWriteOpencodeConfigOverwriteKeepsOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.jsonc")
	if err := os.WriteFile(path, []byte(opencodeFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ := fakeVia([]string{"claude-a"}, nil)
	res, err := writeOpencodeConfig(path, 7331, *src, true)
	if err != nil {
		t.Fatal(err)
	}
	if bak, _ := os.ReadFile(res.Backup); string(bak) != opencodeFixture {
		t.Errorf("backup %q doesn't hold the original", res.Backup)
	}
	doc := readOpencode(t, path)
	providers := dig(doc, "provider").(map[string]any)
	if len(providers) != 1 || providers["prism-anthropic"] == nil {
		t.Errorf("providers = %v, want prism-anthropic only", providers)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "// These bill straight to the vendor.") || dig(doc, "plugins") == nil {
		t.Error("--overwrite touched settings outside the provider block")
	}

	// The port moved; a second --overwrite must not replace the only copy
	// of the user's own providers.
	again, err := writeOpencodeConfig(path, 7400, *src, true)
	if err != nil {
		t.Fatal(err)
	}
	if bak, _ := os.ReadFile(res.Backup); string(bak) != opencodeFixture {
		t.Errorf("the second --overwrite replaced %s", res.Backup)
	}
	if bak, _ := os.ReadFile(again.Backup); again.Backup == res.Backup || string(bak) != string(raw) {
		t.Errorf("second backup %q doesn't hold the file it replaced", again.Backup)
	}
}

func TestWriteOpencodeConfigCreatesFileAndWarns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode", "opencode.json")
	src, _ := fakeVia([]string{"claude-a"}, nil)
	res, err := writeOpencodeConfig(path, 7331, *src, false)
	if err != nil || !res.Changed {
		t.Fatalf("changed=%v err=%v", res.Changed, err)
	}
	if dig(readOpencode(t, path), "$schema") == nil {
		t.Error("a new file should carry OpenCode's $schema")
	}

	_ = os.WriteFile(path, []byte(`{"disabled_providers": ["prism-anthropic"]}`), 0o600)
	res, _ = writeOpencodeConfig(path, 7331, *src, false)
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "disabled_providers") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestOpencodeConfigPathPrefersJSONC(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if p, _ := opencodeConfigPath(); p != filepath.Join(dir, "opencode", "opencode.json") {
		t.Errorf("with no file, path = %s", p)
	}
	_ = os.MkdirAll(filepath.Join(dir, "opencode"), 0o755)
	for _, name := range []string{"config.json", "opencode.json", "opencode.jsonc"} {
		_ = os.WriteFile(filepath.Join(dir, "opencode", name), []byte("{}"), 0o600)
		if p, _ := opencodeConfigPath(); p != filepath.Join(dir, "opencode", name) {
			t.Errorf("after creating %s, path = %s", name, p)
		}
	}
}

func TestWritePiModelsConfigAddsViaPrismProviders(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{
		"providers": map[string]any{"llama-swap": map[string]any{"baseUrl": "http://x/v1", "models": []any{}}},
	})
	src, probed := fakeVia([]string{"anthropic-model", "claude-new"}, []string{"kimi"}, "kimi")

	res, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.ViaPrism != 3 || res.Hijacked[piAnthropic] != 1 {
		t.Errorf("result = %+v", res)
	}
	cfg, _ := loadPiConfig(res.Path)
	providers := cfg["providers"].(map[string]any)
	for _, keep := range []string{"llama-swap", piAnthropic, piOpenAI} {
		if providers[keep] == nil {
			t.Errorf("lost provider %s", keep)
		}
	}
	anth := providers["prism-anthropic"].(map[string]any)
	if anth["baseUrl"] != "http://127.0.0.1:7331" || anth["api"] != "anthropic-messages" || anth["apiKey"] != "teleport" {
		t.Errorf("prism-anthropic = %v", anth)
	}
	models := anth["models"].([]any)
	first := models[0].(map[string]any)
	if first["id"] != "anthropic-model" || first["name"] != "anthropic-model via prism" {
		t.Errorf("first model = %v", first)
	}
	if _, ok := first["baseUrl"]; ok {
		t.Error("a via-prism entry kept the registry's baseUrl, which would bypass prism")
	}
	for _, entry := range piConfiguredModels(anth) {
		checkPiAffinity(t, entry, true)
		checkPiCompat(t, entry, "supportsMessageThreads", false)
		checkPiCompat(t, entry, "supportsMidConvoToolChanges", false)
	}
	checkPiCompat(t, first, "supportsMidConvoSystemMessages", true)
	for _, entry := range piConfiguredModels(providers[piAnthropic].(map[string]any)) {
		checkPiCompat(t, entry, "supportsMessageThreads", false)
		checkPiCompat(t, entry, "supportsMidConvoToolChanges", false)
		checkPiCompat(t, entry, "supportsMidConvoSystemMessages", true)
	}
	chat := providers["prism-openai-chat"].(map[string]any)
	if chat["api"] != "openai-completions" || chat["baseUrl"] != "http://127.0.0.1:7331/v1" {
		t.Errorf("prism-openai-chat = %v", chat)
	}
	for _, entry := range piConfiguredModels(chat) {
		checkPiAffinity(t, entry, nil)
		checkPiCompat(t, entry, "supportsMessageThreads", nil)
		checkPiCompat(t, entry, "supportsMidConvoToolChanges", nil)
	}

	*probed = nil
	if _, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false); err != nil {
		t.Fatal(err)
	}
	if len(*probed) != 0 {
		t.Errorf("second run re-probed %v", *probed)
	}

	res, err = writePiModelsConfig(piDir, 7331, false, "", "", src, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Backup == "" {
		t.Error("--overwrite made no backup")
	}
	cfg, _ = loadPiConfig(res.Path)
	providers = cfg["providers"].(map[string]any)
	if len(providers) != 2 || providers["prism-anthropic"] == nil || providers["prism-openai-chat"] == nil {
		t.Errorf("after --overwrite, providers = %v", providers)
	}
}

func TestWritePiModelsConfigRefreshesRetainedMessagesCompat(t *testing.T) {
	for _, discovery := range []string{"offline", "with-discovery"} {
		t.Run(discovery, func(t *testing.T) {
			piDir := t.TempDir()
			writePiStoreFixture(t, piDir)
			path := filepath.Join(piDir, "models.json")
			writeJSONFixture(t, path, map[string]any{
				"providers": map[string]any{
					"prism-anthropic": map[string]any{
						"name":    "My Prism provider",
						"api":     "anthropic-messages",
						"baseUrl": "http://127.0.0.1:7331",
						"models": []map[string]any{
							{"id": "retained", "compat": map[string]any{"supportsMessageThreads": true, "supportsMidConvoToolChanges": true, "supportsTemperature": false}},
							{"id": "disabled", "compat": map[string]any{piSessionAffinity: false, "supportsMidConvoToolChanges": true}},
							{"id": "other-api", "api": "openai-responses"},
							{"id": "other-url", "baseUrl": "https://elsewhere.example", "compat": map[string]any{"supportsMessageThreads": true, "supportsMidConvoToolChanges": true}},
						},
					},
					"custom": map[string]any{
						"api":     "anthropic-messages",
						"baseUrl": "https://elsewhere.example",
						"models": []map[string]any{
							{"id": "custom", "compat": map[string]any{"supportsMidConvoToolChanges": true}},
						},
					},
				},
			})
			var src *viaPrismSource
			if discovery == "with-discovery" {
				src, _ = fakeVia([]string{"retained", "disabled"}, nil)
			}
			run := func() []byte {
				t.Helper()
				if _, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false); err != nil {
					t.Fatal(err)
				}
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			if first, next := run(), run(); !bytes.Equal(first, next) {
				t.Fatal("re-running setup changed models.json")
			}
			cfg, err := loadPiConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			providers := cfg["providers"].(map[string]any)
			anth := providers["prism-anthropic"].(map[string]any)
			if src == nil && anth["name"] != "My Prism provider" {
				t.Errorf("offline refresh rebuilt the provider: %v", anth)
			}
			models := piConfiguredModels(anth)
			if len(models) != 4 {
				t.Fatalf("retained models = %v, want four", models)
			}
			checkPiAffinity(t, models[0], true)
			checkPiCompat(t, models[0], "supportsMessageThreads", false)
			checkPiCompat(t, models[0], "supportsTemperature", false)
			checkPiCompat(t, models[0], "supportsMidConvoToolChanges", false)
			checkPiAffinity(t, models[1], false)
			checkPiCompat(t, models[1], "supportsMidConvoToolChanges", false)
			checkPiAffinity(t, models[2], nil)
			checkPiCompat(t, models[2], "supportsMidConvoToolChanges", nil)
			checkPiAffinity(t, models[3], nil)
			checkPiCompat(t, models[3], "supportsMessageThreads", true)
			checkPiCompat(t, models[3], "supportsMidConvoToolChanges", true)
			custom := piConfiguredModels(providers["custom"].(map[string]any))[0]
			checkPiAffinity(t, custom, nil)
			checkPiCompat(t, custom, "supportsMidConvoToolChanges", true)
		})
	}
}

// Pi's registry marks models supportsMidConvoEffort, which makes it send
// configuration_update items the gateway rejects; prism's entries turn it
// off without touching the registry's own copy.
func TestPiForGatewayDropsMidConvoEffort(t *testing.T) {
	compat := map[string]any{"supportsMidConvoEffort": true, "supportsStrictMode": true}
	store := map[string]piStoreProvider{
		piOpenAI:    {Models: []map[string]any{{"id": "gpt", "compat": compat}}},
		piAnthropic: {Models: []map[string]any{{"id": "claude", "compat": compat}}},
	}
	for name, entry := range map[string]map[string]any{
		"via prism":        piViaPrismModel(store, routeResponses, "gpt"),
		"override":         piOverrides(store[piOpenAI], "", "http://127.0.0.1:7331/v1")[0],
		"claude via prism": piViaPrismModel(store, routeMessages, "claude"),
		"claude override":  piOverrides(store[piAnthropic], "", "http://127.0.0.1:7331")[0],
	} {
		got := entry["compat"].(map[string]any)
		if got["supportsMidConvoEffort"] != false || got["supportsStrictMode"] != true {
			t.Errorf("%s: compat = %v", name, got)
		}
	}
	if compat["supportsMidConvoEffort"] != true {
		t.Error("the registry's own compat map was modified")
	}
}

// The mirror of Pi's own models gets prism's key only when asked for: all
// of it with pi_route_own_models, a provider narrowed to one id always.
// Without a key Pi lists those models only when its environment has one.
func TestWritePiModelsConfigKeysPiOwnModelsOnlyWhenAsked(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	src, _ := fakeVia([]string{"anthropic-model"}, nil)
	keys := func(t *testing.T, res piResult) map[string]any {
		t.Helper()
		cfg, _ := loadPiConfig(res.Path)
		providers := cfg["providers"].(map[string]any)
		out := map[string]any{}
		for _, p := range []string{piAnthropic, piOpenAI} {
			entry := providers[p].(map[string]any)
			out[p] = entry["apiKey"]
		}
		return out
	}

	res, err := writePiModelsConfig(piDir, 7331, false, "", "", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(t, res); got[piAnthropic] != nil || got[piOpenAI] != nil || len(res.Keyed) != 0 {
		t.Errorf("default: keys = %v, keyed = %v; want none", got, res.Keyed)
	}

	res, err = writePiModelsConfig(piDir, 7331, true, "", "", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(t, res); got[piAnthropic] != "teleport" || got[piOpenAI] != "teleport" {
		t.Errorf("pi_route_own_models: keys = %v, want teleport on both", got)
	}

	res, err = writePiModelsConfig(piDir, 7331, false, "anthropic-model", "", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(t, res); got[piAnthropic] != "teleport" || got[piOpenAI] != nil || res.Hijacked[piAnthropic] != 1 {
		t.Errorf("--anthropic-model: keys = %v, hijacked = %v; want only anthropic keyed, with one model", got, res.Hijacked)
	}
}

// Pi 1.7.0's catalog lists a classifier under the same id as a chat model.
// Copying it into models.json, where overrides are keyed by id, would hide
// the chat model; prism's entries take only the chat one.
func TestPiSkipsNonChatCatalogEntries(t *testing.T) {
	store := map[string]piStoreProvider{piOpenAI: {Models: []map[string]any{
		{"id": "luna", "type": "classifier", "api": "openai-decisions", "contextWindow": 922000},
		{"id": "luna", "type": "chat", "api": "openai-responses", "contextWindow": 272000},
		{"id": "sol", "contextWindow": 400000},
	}}}

	got := piOverrides(store[piOpenAI], "", "http://127.0.0.1:7331/v1")
	if len(got) != 2 {
		t.Fatalf("overrides = %v, want the chat luna and sol", got)
	}
	for _, m := range got {
		if m["type"] == "classifier" {
			t.Errorf("override copied the classifier: %v", m)
		}
	}
	if only := piOverrides(store[piOpenAI], "luna", "http://127.0.0.1:7331/v1"); len(only) != 1 || only[0]["contextWindow"] != 272000 {
		t.Errorf("--openai-model luna = %v, want only the chat entry", only)
	}

	via := piViaPrismModel(store, routeResponses, "luna")
	if via["contextWindow"] != 272000 || via["type"] == "classifier" {
		t.Errorf("via prism luna = %v, want the chat entry's metadata", via)
	}
}

// With model_discovery=false the cached list is off for setup too, not
// only for launches.
func TestConfigModelAppsIgnoresTheCacheWithDiscoveryOff(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", filepath.Join(dir, "empty")) // no tsh, so the live look fails
	cacheApps(t, "gpt-a")
	off := false
	if apps, err := configModelApps(&config.Config{ModelDiscovery: &off}); err == nil {
		t.Fatalf("configModelApps = %v from the cache, want an error", apps)
	}
}

// --overwrite asks again about models already filed, so a wrong route can be
// put right; a model that can't be asked keeps the one it had.
func TestOverwriteAsksForRoutesAgain(t *testing.T) {
	src := viaPrismSource{OpenAI: []string{"kimi", "gpt"}, Warn: io.Discard, Probe: func(m string) (string, error) {
		if m == "kimi" {
			return routeChat, nil
		}
		return "", errors.New("busy")
	}}
	known := map[string]string{"kimi": routeResponses, "gpt": routeResponses}
	if got := src.place(known, false); got["kimi"] != routeResponses {
		t.Errorf("a normal run asked again: %v", got)
	}
	if got := src.place(known, true); got["kimi"] != routeChat || got["gpt"] != routeResponses {
		t.Errorf("--overwrite: %v", got)
	}
}
