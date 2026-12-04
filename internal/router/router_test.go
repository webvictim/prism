package router

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIsOpenAIPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/v1/chat/completions", true},
		{"/v1/chat/completions/", true},
		{"/v1/responses", true},
		{"/v1/responses/resp_123", true},
		{"/v1/models", true},
		{"/v1/models/gpt-4", true},
		{"/v1/embeddings", true},
		{"/v1/completions", true},
		{"/v1/messages", false},
		{"/v1/messages/batch", false},
		{"/_prism/health", false},
		{"/", false},
		{"/v1/complete", false},
	}
	for _, tt := range tests {
		if got := isOpenAIPath(tt.path); got != tt.want {
			t.Errorf("isOpenAIPath(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestRouting(t *testing.T) {
	anthropicBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "anthropic")
		w.WriteHeader(200)
	}))
	defer anthropicBackend.Close()

	openaiBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "openai")
		w.WriteHeader(200)
	}))
	defer openaiBackend.Close()

	// Extract ports from test servers.
	anthropicPort := portFromURL(t, anthropicBackend.URL)
	openaiPort := portFromURL(t, openaiBackend.URL)

	svc, err := New(Config{
		ListenPort:    9999,
		AnthropicPort: anthropicPort,
		OpenAIPort:    openaiPort,
		Logger:        log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path        string
		wantBackend string
	}{
		{"/v1/messages", "anthropic"},
		{"/v1/responses", "openai"},
		{"/v1/models", "openai"},
		{"/v1/embeddings", "openai"},
		{"/", "anthropic"},
	}

	for _, tt := range tests {
		rec := httptest.NewRecorder()
		req := localRequest("GET", tt.path, nil)
		svc.server.Handler.ServeHTTP(rec, req)

		got := rec.Header().Get("X-Backend")
		if got != tt.wantBackend {
			t.Errorf("path=%s: routed to %q, want %q", tt.path, got, tt.wantBackend)
		}
	}
}

// /v1/chat/completions is served by the chatcompat handler rather than
// proxied directly, so it gets its own coverage: it still reaches the
// openai tunnel, but which upstream path it lands on depends on whether
// the shim is translating.
func TestChatCompletionsRouting(t *testing.T) {
	for _, tt := range []struct {
		name     string
		shim     bool
		wantPath string
	}{
		{"shim on translates to responses", true, "/v1/responses"},
		{"shim off relays chat/completions", false, "/v1/chat/completions"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath string
			openaiBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"r","model":"m","output":[]}`)
			}))
			defer openaiBackend.Close()
			anthropicBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("chat/completions must not reach the anthropic tunnel")
			}))
			defer anthropicBackend.Close()

			svc, err := New(Config{
				ListenPort:          9999,
				AnthropicPort:       portFromURL(t, anthropicBackend.URL),
				OpenAIPort:          portFromURL(t, openaiBackend.URL),
				Logger:              log.New(io.Discard, "", 0),
				ChatCompletionsShim: tt.shim,
			})
			if err != nil {
				t.Fatal(err)
			}

			req := localRequest("POST", "/v1/chat/completions",
				strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Content-Type", "application/json")
			svc.server.Handler.ServeHTTP(httptest.NewRecorder(), req)

			if gotPath != tt.wantPath {
				t.Errorf("upstream path = %q, want %q", gotPath, tt.wantPath)
			}
		})
	}
}

func TestHelloAnsweredLocally(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s reached the tunnel", r.Method, r.URL.Path)
	}))
	defer backend.Close()
	port := portFromURL(t, backend.URL)

	svc, err := New(Config{
		ListenPort:    9999,
		AnthropicPort: port,
		OpenAIPort:    port,
		Logger:        log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"HEAD", "GET"} {
		rec := httptest.NewRecorder()
		svc.server.Handler.ServeHTTP(rec, httptest.NewRequest(method, "http://127.0.0.1:9999/api/hello", nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404 (what the gateway answers)", method, rec.Code)
		}
		if method == "GET" && rec.Body.String() != helloReply {
			t.Errorf("GET body = %q", rec.Body.String())
		}
	}
}

func TestChatCompletionsRejectsGET(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a GET should never reach the tunnel")
	}))
	defer backend.Close()
	port := portFromURL(t, backend.URL)

	svc, err := New(Config{
		ListenPort:          9999,
		AnthropicPort:       port,
		OpenAIPort:          port,
		Logger:              log.New(io.Discard, "", 0),
		ChatCompletionsShim: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.server.Handler.ServeHTTP(rec, localRequest("GET", "/v1/chat/completions", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}

func TestProxyHandlerDispatch(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "path-dispatch")
	}))
	defer backend.Close()
	port := portFromURL(t, backend.URL)

	var proxied []string
	svc, err := New(Config{
		ListenPort:    9999,
		AnthropicPort: port,
		OpenAIPort:    port,
		Logger:        log.New(io.Discard, "", 0),
		ProxyHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied = append(proxied, r.Method+" "+r.URL.String())
			w.Header().Set("X-Backend", "proxy")
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Absolute-form request (plain-HTTP forward proxy usage) goes to
	// the proxy handler, not path dispatch.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "https://api.anthropic.com/v1/environments/bridge", nil)
	svc.server.Handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Backend"); got != "proxy" {
		t.Errorf("absolute-form request routed to %q, want proxy handler", got)
	}

	// CONNECT goes to the proxy handler.
	rec = httptest.NewRecorder()
	req = localRequest(http.MethodConnect, "//example.com:443", nil)
	req.URL = &url.URL{Host: "example.com:443"}
	req.Host = "example.com:443"
	svc.server.Handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Backend"); got != "proxy" {
		t.Errorf("CONNECT routed to %q, want proxy handler", got)
	}

	// Ordinary origin-form request still path-dispatches.
	rec = httptest.NewRecorder()
	req = localRequest("POST", "/v1/messages", nil)
	svc.server.Handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Backend"); got != "path-dispatch" {
		t.Errorf("origin-form request routed to %q, want path-dispatch", got)
	}

	if len(proxied) != 2 {
		t.Errorf("proxy handler saw %d requests, want 2: %v", len(proxied), proxied)
	}
}

// A burst of concurrent requests reuses tunnel connections instead of
// opening most of them anew (2 idle per host kept 60 requests at ~52).
func TestTunnelConnectionsAreReused(t *testing.T) {
	var conns atomic.Int64
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	backend.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	backend.Start()
	defer backend.Close()
	port := portFromURL(t, backend.URL)
	svc, err := New(Config{ListenPort: 9999, AnthropicPort: port, OpenAIPort: port, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(svc.server.Handler)
	defer front.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 100}}
	for wave := 0; wave < 3; wave++ {
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if resp, err := client.Get(front.URL + "/v1/messages"); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}()
		}
		wg.Wait()
	}
	if n := conns.Load(); n > 35 {
		t.Errorf("60 requests in 3 waves of 20 opened %d tunnel connections, want at most 35", n)
	}
}

// localRequest is httptest.NewRequest with the Host a local client sends.
func localRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Host = "127.0.0.1:7331"
	return r
}

// A DNS-rebound web page arrives with its own Host, and a cross-origin
// page's text/plain POST carries its Origin; neither may reach the
// gateway, and each refusal is logged. Local names in any spelling, and
// requests with no Origin (SDKs, CLIs), still pass.
func TestForeignHostIsRefused(t *testing.T) {
	var hits atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer backend.Close()
	port := portFromURL(t, backend.URL)
	var logs bytes.Buffer
	svc, err := New(Config{ListenPort: 9999, AnthropicPort: port, OpenAIPort: port, Logger: log.New(&logs, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		host, origin string
		want         int
	}{
		{"evil.example:7331", "", http.StatusForbidden},
		{"127.0.0.1:7331", "http://evil.example", http.StatusForbidden},
		{"127.0.0.1:7331", "null", http.StatusForbidden},
		{"127.0.0.1:7331", "", http.StatusOK},
		{"localhost:7331", "", http.StatusOK},
		{"LOCALHOST:7331", "", http.StatusOK},
		{"[::1]:7331", "", http.StatusOK},
		{"localhost", "", http.StatusOK},
		{"host.docker.internal:7331", "", http.StatusOK},
		{"host.lima.internal:7331", "", http.StatusOK},
		{"host.containers.internal:7331", "", http.StatusOK},
		{"host.orb.internal:7331", "", http.StatusOK},
		{"127.0.0.1:7331", "http://localhost:3000", http.StatusOK},
	} {
		logs.Reset()
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`))
		req.Host = tt.host
		if tt.origin != "" {
			req.Header.Set("Origin", tt.origin)
		}
		rec := httptest.NewRecorder()
		svc.server.Handler.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("Host %s Origin %q: status %d, want %d", tt.host, tt.origin, rec.Code, tt.want)
		}
		if refused := strings.Contains(logs.String(), "router: refused POST /v1/messages"); refused != (tt.want == http.StatusForbidden) {
			t.Errorf("Host %s Origin %q: log = %q", tt.host, tt.origin, logs.String())
		}
	}
	if hits.Load() != 10 {
		t.Errorf("gateway saw %d requests, want 10", hits.Load())
	}
}

// router_allowed_hosts adds names on top of the built-in ones, in any
// case and on any port, and nothing else gets through with them.
func TestAllowedHostsAddToLocalHosts(t *testing.T) {
	SetAllowedHosts([]string{" MyVM.local ", "192.168.5.2", "[fd00::1]", ""})
	t.Cleanup(func() { SetAllowedHosts(nil) })
	for host, want := range map[string]bool{
		"myvm.local:7331":   true,
		"MYVM.LOCAL":        true,
		"192.168.5.2:7331":  true,
		"[fd00::1]:7331":    true,
		"127.0.0.1:7331":    true,
		"other.local:7331":  false,
		"evil.example:7331": false,
		":7331":             false,
	} {
		if got := isLocalHost(host); got != want {
			t.Errorf("isLocalHost(%q) = %v, want %v", host, got, want)
		}
	}
	SetAllowedHosts(nil)
	if isLocalHost("myvm.local:7331") {
		t.Error("myvm.local still allowed after the list was cleared")
	}
}

func portFromURL(t *testing.T, rawURL string) int {
	t.Helper()
	var port int
	// URL is http://127.0.0.1:<port>
	_, err := fmt.Sscanf(rawURL, "http://127.0.0.1:%d", &port)
	if err != nil {
		t.Fatalf("parse port from %q: %v", rawURL, err)
	}
	return port
}

// The request log should show where a translated request actually went.
func TestRequestLogAnnotatesTranslatedPath(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	openaiBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"r","model":"m","output":[]}`)
	}))
	defer openaiBackend.Close()
	port := portFromURL(t, openaiBackend.URL)

	for _, tt := range []struct {
		name    string
		shim    bool
		wantVia bool
	}{
		{"translated", true, true},
		{"relayed unchanged", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			buf.Reset()
			svc, err := New(Config{
				ListenPort:          9999,
				AnthropicPort:       port,
				OpenAIPort:          port,
				Logger:              logger,
				ChatCompletionsShim: tt.shim,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := localRequest("POST", "/v1/chat/completions",
				strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Content-Type", "application/json")
			svc.server.Handler.ServeHTTP(httptest.NewRecorder(), req)

			got := buf.String()
			hasVia := strings.Contains(got, "[-> /v1/responses]")
			if hasVia != tt.wantVia {
				t.Errorf("log = %q, want [-> /v1/responses] present=%v", got, tt.wantVia)
			}
			if !strings.Contains(got, "POST /v1/chat/completions") {
				t.Errorf("log should name the client-facing path, got %q", got)
			}
		})
	}
}

func TestNewProxyErrorHandler(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	rp := newProxy(9999, logger, "anthropic", nil)

	t.Run("client canceled", func(t *testing.T) {
		buf.Reset()
		w := httptest.NewRecorder()
		r := localRequest(http.MethodPost, "/v1/messages", nil)

		rp.ErrorHandler(w, r, context.Canceled)

		if w.Code != 499 {
			t.Errorf("status = %d, want 499", w.Code)
		}
		if got := buf.String(); strings.Contains(got, "upstream error") {
			t.Errorf("log line reads as an upstream error, want a distinct client-canceled note: %q", got)
		} else if !strings.Contains(got, "client canceled") {
			t.Errorf("log line missing client-canceled note: %q", got)
		}
	})

	t.Run("wrapped context.Canceled", func(t *testing.T) {
		buf.Reset()
		w := httptest.NewRecorder()
		r := localRequest(http.MethodPost, "/v1/messages", nil)

		rp.ErrorHandler(w, r, fmt.Errorf("dial: %w", context.Canceled))

		if w.Code != 499 {
			t.Errorf("status = %d, want 499", w.Code)
		}
	})

	t.Run("real upstream failure still 502s", func(t *testing.T) {
		buf.Reset()
		w := httptest.NewRecorder()
		r := localRequest(http.MethodPost, "/v1/messages", nil)

		rp.ErrorHandler(w, r, errors.New("connection refused"))

		if w.Code != http.StatusBadGateway {
			t.Errorf("status = %d, want %d", w.Code, http.StatusBadGateway)
		}
		if got := buf.String(); !strings.Contains(got, "upstream error") {
			t.Errorf("log line should still read as an upstream error: %q", got)
		}
	})
}
