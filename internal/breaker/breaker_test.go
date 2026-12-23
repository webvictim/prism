package breaker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// gateway answers every request with status and an Anthropic error
// (or a short success), counting what reaches it.
type gateway struct {
	status atomic.Int64
	hits   atomic.Int64
	body   string
}

func (g *gateway) RoundTrip(req *http.Request) (*http.Response, error) {
	g.hits.Add(1)
	if req.Body != nil {
		_, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	st := int(g.status.Load())
	body := `{"type":"message"}`
	if st >= 400 {
		body = g.body
		if body == "" {
			body = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.output_config: Extra inputs are not permitted"}}`
		}
	}
	return &http.Response{StatusCode: st, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Date(2026, 12, 18, 15, 30, 0, 0, time.UTC)} }
func limitOf(n int64) func() int64   { return func() int64 { return n } }
func messages(maxTokens int) string {
	return fmt.Sprintf(`{"model":"m","max_tokens":%d,"messages":[]}`, maxTokens)
}
func post(path, body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7333"+path, strings.NewReader(body))
}

func send(t *testing.T, b *Breaker, req *http.Request) (int, string) {
	t.Helper()
	resp, err := b.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The day it was written for: refusals at 16k each open it at the limit,
// and from then on nothing reaches the gateway.
func TestOpensOnRefusalsAndStopsInference(t *testing.T) {
	gw := &gateway{}
	gw.status.Store(400)
	c := newClock()
	var opened []State
	b := &Breaker{Base: gw, Limit: limitOf(100_000), Now: c.now, OnOpen: func(s State) { opened = append(opened, s) }}

	for i := range 6 {
		status, body := send(t, b, post("/v1/messages", messages(16000)))
		if status != 400 || !strings.Contains(body, "Extra inputs") {
			t.Fatalf("refusal %d: got %d %s, want the gateway's 400 passed on whole", i, status, body)
		}
		c.add(time.Second)
	}
	if b.State().Open {
		t.Fatal("open after 96k of a 100k limit")
	}
	send(t, b, post("/v1/messages", messages(16000)))
	if len(opened) != 1 || opened[0].Refused != 7 || opened[0].Tokens != 112_000 {
		t.Fatalf("OnOpen got %+v, want one call at 7 refusals, 112000 tokens", opened)
	}

	hits := gw.hits.Load()
	gw.status.Store(200)
	status, body := send(t, b, post("/v1/messages", messages(16000)))
	if status != http.StatusForbidden || !strings.Contains(body, "prism_breaker_open") ||
		!strings.Contains(body, "prism breaker reset") || !strings.Contains(body, "Extra inputs are not permitted") {
		t.Fatalf("open breaker answered %d %s, want a 403 that names the cause and the reset", status, body)
	}
	var e struct {
		Type  string `json:"type"`
		Error struct{ Type, Message string }
	}
	if json.Unmarshal([]byte(body), &e) != nil || e.Type != "error" || e.Error.Message == "" {
		t.Errorf("reply %s isn't an Anthropic error the client can show", body)
	}
	status, body = send(t, b, post("/v1/responses", `{"max_output_tokens":10}`))
	if status != http.StatusForbidden || !strings.Contains(body, `"code":"prism_breaker_open"`) {
		t.Errorf("an OpenAI request got %d %s, want the 403 in OpenAI's shape", status, body)
	}
	if gw.hits.Load() != hits {
		t.Error("a request reached the gateway with the breaker open")
	}

	// Listing models costs nothing, so it still works.
	resp, err := b.RoundTrip(httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7333/v1/models", nil))
	if err != nil || resp.StatusCode != 200 {
		t.Errorf("GET /v1/models with the breaker open: %v %v, want it sent", resp, err)
	}

	if was := b.Reset(); !was.Open {
		t.Error("Reset didn't report the open state")
	}
	if status, _ := send(t, b, post("/v1/messages", messages(16000))); status != 200 {
		t.Errorf("after a reset got %d, want the request sent", status)
	}
	if s := b.State(); s.Open || s.Refused != 0 {
		t.Errorf("after a reset: %+v, want closed with nothing counted", s)
	}
}

// Refusals older than the window don't count.
func TestRefusalsAgeOut(t *testing.T) {
	gw := &gateway{}
	gw.status.Store(529)
	gw.body = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	c := newClock()
	b := &Breaker{Base: gw, Limit: limitOf(50_000), Now: c.now}
	for range 20 {
		send(t, b, post("/v1/messages", messages(16000)))
		c.add(Window/3 + time.Second) // at most three in any window: 48k
	}
	if s := b.State(); s.Open {
		t.Fatalf("opened on refusals spread past the window: %+v", s)
	}
}

// What isn't a charged refusal doesn't count: the quota's own 429, a
// login problem, prism's own refusal, a model the cluster doesn't serve, a GET.
func TestCountsOnlyChargedRefusals(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		req    *http.Request
	}{
		{"quota exhausted", 429, `{"error":{"message":"tokens quota exceeded"}}`, nil},
		{"permission", 403, `{"error":{"message":"access denied"}}`, nil},
		{"prism's own refusal", 503, `{"type":"error","error":{"type":"api_error","message":"prism: request not sent."}}`, nil},
		{"model not served", 400, `{"error":{"message":"requested model \"claude-x\" is not supported"}}`, nil},
		{"model not served, with the list", 400, `{"error":{"message":"requested model \"claude-x\" is not supported. Use one of the allowed models instead: claude-y"}}`, nil},
		{"not inference", 500, `oops`, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7333/v1/models", nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gw := &gateway{body: tt.body}
			gw.status.Store(int64(tt.status))
			b := &Breaker{Base: gw, Limit: limitOf(1), Now: newClock().now}
			for range 3 {
				req := tt.req
				if req == nil {
					req = post("/v1/messages", messages(64000))
				} else {
					req = req.Clone(req.Context())
				}
				resp, err := b.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			}
			if s := b.State(); s.Open || s.Refused != 0 {
				t.Errorf("state %+v, want nothing counted", s)
			}
		})
	}
}

// A negative limit turns it off; zero is the default.
func TestLimitOffAndDefault(t *testing.T) {
	gw := &gateway{}
	gw.status.Store(400)
	off := &Breaker{Base: gw, Limit: limitOf(-1), Now: newClock().now}
	for range 50 {
		send(t, off, post("/v1/messages", messages(64000)))
	}
	if off.State().Open {
		t.Error("opened with the limit off")
	}
	def := &Breaker{Base: gw, Limit: limitOf(0), Now: newClock().now}
	if l := def.State().Limit; l != DefaultLimit {
		t.Errorf("limit 0 reads as %d, want DefaultLimit", l)
	}
}

// The request reaches the gateway whole, though the breaker read it.
func TestRequestBodyIsSentWhole(t *testing.T) {
	var got string
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		got = string(b)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
	})
	b := &Breaker{Base: base}
	want := messages(123)
	send(t, b, post("/v1/messages", want))
	if got != want {
		t.Errorf("gateway got %q, want %q", got, want)
	}
}

func TestCost(t *testing.T) {
	for body, want := range map[string]int64{
		messages(16000):                 16000,
		`{"max_output_tokens":2048}`:    2048,
		`{"max_completion_tokens":512}`: 512,
		`{"messages":[]}`:               unknownCost,
		`not json`:                      unknownCost,
	} {
		if got := cost([]byte(body)); got != want {
			t.Errorf("cost(%s) = %d, want %d", body, got, want)
		}
	}
}

func TestHandler(t *testing.T) {
	gw := &gateway{}
	gw.status.Store(400)
	b := &Breaker{Base: gw, Limit: limitOf(1), Now: newClock().now}
	send(t, b, post("/v1/messages", messages(16000)))
	h := b.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ControlPath, nil))
	var s State
	if json.Unmarshal(rec.Body.Bytes(), &s) != nil || !s.Open {
		t.Fatalf("GET %s = %s, want the open state", ControlPath, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, ControlPath+"/reset", nil))
	if rec.Code != http.StatusForbidden || !b.State().Open {
		t.Fatalf("reset without %s: %d, want refused and still open", ControlHeader, rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, ControlPath+"/reset", nil)
	req.Header.Set(ControlHeader, "1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || b.State().Open {
		t.Fatalf("reset: %d %s, want closed", rec.Code, rec.Body)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
