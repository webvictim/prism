package mitm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/proxyerr"
)

func TestEnsureCA(t *testing.T) {
	dir := t.TempDir()
	certPath, err := EnsureCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if certPath != filepath.Join(dir, caCertFile) {
		t.Fatalf("unexpected cert path: %s", certPath)
	}
	if _, err := os.Stat(filepath.Join(dir, caCertFile)); err != nil {
		t.Fatalf("ca.pem not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, caKeyFile)); err != nil {
		t.Fatalf("ca-key.pem not written: %v", err)
	}

	// Second call should be a no-op (idempotent).
	certPath2, err := EnsureCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if certPath2 != certPath {
		t.Fatalf("expected same path, got %s vs %s", certPath, certPath2)
	}
}

func TestLoadCA(t *testing.T) {
	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	cert, key, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cert == nil || key == nil {
		t.Fatal("cert or key is nil")
	}
	if !cert.IsCA {
		t.Fatal("cert is not a CA")
	}
}

func TestIssueCert(t *testing.T) {
	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}

	leaf, err := IssueCert(ca, caKey, "api.anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if leaf == nil {
		t.Fatal("leaf cert is nil")
	}
	if len(leaf.Certificate) == 0 {
		t.Fatal("no certificate in chain")
	}

	// Verify the leaf can be parsed and validates against the CA.
	parsed, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	if _, err := parsed.Verify(x509.VerifyOptions{
		Roots:   pool,
		DNSName: "api.anthropic.com",
	}); err != nil {
		t.Fatalf("leaf cert does not verify: %v", err)
	}
}

func TestHandlerBlindTunnel(t *testing.T) {
	// Start a TCP echo server to simulate an upstream host.
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}

	handler := &Handler{
		CA:            ca,
		CAKey:         caKey,
		AnthropicPort: 0, // not used for blind tunnel
	}

	// Start an HTTP server with the handler.
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: handler}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	// Issue a CONNECT to the echo server's address (not api.anthropic.com).
	conn, err := net.Dial("tcp", proxyLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	connectReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n",
		echoLn.Addr().String(), echoLn.Addr().String())
	if _, err := conn.Write([]byte(connectReq)); err != nil {
		t.Fatal(err)
	}

	// Read 200 response.
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	resp := string(buf[:n])
	if !strings.Contains(resp, "200") {
		t.Fatalf("expected 200, got: %s", resp)
	}

	// Send data through the tunnel and verify echo.
	msg := "hello from blind tunnel"
	if _, err := conn.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	// ReadFull, not one Read: the echo can come back in pieces, since the
	// byte the server's background read took goes upstream on its own.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err = io.ReadFull(conn, buf[:len(msg)]); err != nil {
		t.Fatalf("echo: %v (got %q)", err, string(buf[:n]))
	}
	if string(buf[:n]) != msg {
		t.Fatalf("echo mismatch: got %q, want %q", string(buf[:n]), msg)
	}
}

// pipelinedConn is a client that doesn't wait for the proxy's 200: its
// first write carries the CONNECT and the first bytes meant for the
// tunnel, so the proxy's HTTP server reads both at once and holds the
// tunnel bytes in its buffer when the handler takes the connection over.
// That is where the hijacked connection used to lose them; a client that
// waits loses a byte only when it writes in the instant after the 200,
// which is why TestHandlerBlindTunnel failed about 1 run in 60.
type pipelinedConn struct {
	net.Conn
	connect []byte
	br      *bufio.Reader
	replied bool
}

func dialPipelined(t *testing.T, proxyAddr, target string) *pipelinedConn {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	// Lost bytes show up as a read that never completes.
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	return &pipelinedConn{
		Conn:    conn,
		connect: []byte(fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)),
		br:      bufio.NewReader(conn),
	}
}

func (c *pipelinedConn) Write(p []byte) (int, error) {
	if c.connect == nil {
		return c.Conn.Write(p)
	}
	b := append(c.connect, p...)
	c.connect = nil
	if _, err := c.Conn.Write(b); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *pipelinedConn) Read(p []byte) (int, error) {
	if !c.replied {
		resp, err := http.ReadResponse(c.br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			return 0, err
		}
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("CONNECT answered %s", resp.Status)
		}
		c.replied = true
	}
	return c.br.Read(p)
}

func TestHandlerBlindTunnelKeepsPipelinedBytes(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: &Handler{}}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	conn := dialPipelined(t, proxyLn.Addr().String(), echoLn.Addr().String())
	msg := "hello from blind tunnel"
	if _, err := conn.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("echo of the bytes sent with the CONNECT: %v (got %q)", err, got)
	}
	if string(got) != msg {
		t.Fatalf("echo mismatch: got %q, want %q", got, msg)
	}
}

func TestHandlerAnthropicInterceptKeepsPipelinedBytes(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
	}))
	defer backend.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	var backendPort int
	fmt.Sscanf(portStr, "%d", &backendPort)

	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: &Handler{CA: ca, CAKey: caKey, AnthropicPort: backendPort}}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	// The TLS client's first write, its ClientHello, goes out with the CONNECT.
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	tlsConn := tls.Client(dialPipelined(t, proxyLn.Addr().String(), anthropicHost+":443"),
		&tls.Config{RootCAs: pool, ServerName: anthropicHost})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake with the ClientHello sent alongside the CONNECT: %v", err)
	}
	body := `{"model":"claude-3","max_tokens":100,"messages":[]}`
	req, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if err := req.Write(tlsConn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(got), `"path":"/v1/messages"`) {
		t.Fatalf("got %d %s, want 200 from the tunnel at /v1/messages", resp.StatusCode, got)
	}
}

func TestHandlerAnthropicIntercept(t *testing.T) {
	// Start a fake "anthropic tunnel" HTTP server.
	anthropicBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"path":"%s","auth":"%s"}`, r.URL.Path, r.Header.Get("Authorization"))
	}))
	defer anthropicBackend.Close()

	// Parse backend port.
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(anthropicBackend.URL, "http://"))
	var backendPort int
	fmt.Sscanf(portStr, "%d", &backendPort)

	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}

	handler := &Handler{
		CA:            ca,
		CAKey:         caKey,
		AnthropicPort: backendPort,
	}

	// Start proxy server.
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: handler}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	// Configure an HTTP client that uses our proxy and trusts our CA.
	pool := x509.NewCertPool()
	pool.AddCert(ca)

	transport := &http.Transport{
		Proxy: http.ProxyURL(&url.URL{
			Scheme: "http",
			Host:   proxyLn.Addr().String(),
		}),
		TLSClientConfig: &tls.Config{
			RootCAs: pool,
		},
	}
	client := &http.Client{Transport: transport}

	// Make an HTTPS request to api.anthropic.com/v1/messages (intercepted by our proxy).
	// Use POST since that's what gets routed to the tunnel.
	reqBody := strings.NewReader(`{"model":"claude-3","max_tokens":100,"messages":[]}`)
	req, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages", reqBody)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-test-should-be-stripped")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
	}
	// The fake backend should see the request at /v1/messages with auth stripped.
	if !strings.Contains(string(body), `"path":"/v1/messages"`) {
		t.Fatalf("unexpected body: %s", body)
	}
	if strings.Contains(string(body), `"auth":"Bearer`) {
		t.Fatal("Authorization header was not stripped")
	}
}

// TestHandlerAnthropicScrub verifies the intercept path applies the same
// Bedrock scrubbing as the router: cache_control scope and unsupported
// top-level fields are removed, while API headers and unknown tool keys
// (which the gateway ignores) pass through untouched.
func TestHandlerAnthropicScrub(t *testing.T) {
	type seen struct {
		body    []byte
		version string
		beta    string
	}
	seenCh := make(chan seen, 1)
	anthropicBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenCh <- seen{
			body:    b,
			version: r.Header.Get("Anthropic-Version"),
			beta:    r.Header.Get("Anthropic-Beta"),
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer anthropicBackend.Close()

	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(anthropicBackend.URL, "http://"))
	var backendPort int
	fmt.Sscanf(portStr, "%d", &backendPort)

	dir := t.TempDir()
	if _, err := EnsureCA(dir); err != nil {
		t.Fatal(err)
	}
	ca, caKey, err := LoadCA(dir)
	if err != nil {
		t.Fatal(err)
	}

	handler := &Handler{
		CA:            ca,
		CAKey:         caKey,
		AnthropicPort: backendPort,
	}

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: handler}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca)
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: proxyLn.Addr().String()}),
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}}

	reqBody := `{"model":"claude-3","max_tokens":100,"stream":true,"thinking":{"type":"enabled"},"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}],"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"},"eager_input_streaming":true},{"name":"DeferredToolPlaceholder","description":"d","input_schema":{"type":"object"},"defer_loading":true}],"messages":[]}`
	req, _ := http.NewRequest("POST", "https://api.anthropic.com/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, b)
	}

	got := <-seenCh
	for _, field := range []string{"thinking", "scope"} {
		if strings.Contains(string(got.body), field) {
			t.Errorf("backend body still contains %q: %s", field, got.body)
		}
	}
	for _, keep := range []string{"Bash", "DeferredToolPlaceholder", "eager_input_streaming", "defer_loading"} {
		if !strings.Contains(string(got.body), keep) {
			t.Errorf("backend body lost %q: %s", keep, got.body)
		}
	}
	if got.version != "2023-06-01" {
		t.Errorf("Anthropic-Version = %q, want it forwarded intact", got.version)
	}
	if got.beta != "oauth-2025-04-20" {
		t.Errorf("Anthropic-Beta = %q, want it forwarded intact", got.beta)
	}
}

// TestHandlerAbsoluteForm verifies plain-HTTP proxy requests (absolute
// URI in the request line, no CONNECT — how axios-style clients such as
// the Remote Control bridge use HTTPS_PROXY). Anthropic-host
// /v1/messages requests must be scrubbed and sent to the tunnel; other
// hosts must be forwarded as-is.
func TestHandlerAbsoluteForm(t *testing.T) {
	tunnelBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"backend":"tunnel","path":"%s","body":%q}`, r.URL.Path, b)
	}))
	defer tunnelBackend.Close()

	otherBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"backend":"other","path":"%s","auth":"%s"}`, r.URL.Path, r.Header.Get("Authorization"))
	}))
	defer otherBackend.Close()

	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(tunnelBackend.URL, "http://"))
	var tunnelPort int
	fmt.Sscanf(portStr, "%d", &tunnelPort)

	handler := &Handler{AnthropicPort: tunnelPort}

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	proxySrv := &http.Server{Handler: handler}
	go proxySrv.Serve(proxyLn)
	defer proxySrv.Close()

	// Write an absolute-form request by hand, the way the bridge
	// client does: no CONNECT, https:// URL in the request line.
	sendAbsolute := func(rawURL, body string) string {
		t.Helper()
		conn, err := net.Dial("tcp", proxyLn.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		u, _ := url.Parse(rawURL)
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nAuthorization: Bearer tok\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			rawURL, u.Host, len(body), body)
		resp, err := io.ReadAll(conn)
		if err != nil {
			t.Fatal(err)
		}
		return string(resp)
	}

	t.Run("anthropic messages goes to tunnel scrubbed", func(t *testing.T) {
		resp := sendAbsolute("https://api.anthropic.com/v1/messages",
			`{"model":"claude-3","max_tokens":10,"thinking":{"type":"enabled"},"messages":[]}`)
		if !strings.Contains(resp, `"backend":"tunnel"`) {
			t.Fatalf("request did not reach the tunnel: %s", resp)
		}
		if strings.Contains(resp, "thinking") {
			t.Errorf("body was not scrubbed: %s", resp)
		}
	})

	t.Run("other host is forwarded with credentials", func(t *testing.T) {
		resp := sendAbsolute(otherBackend.URL+"/v1/environments/bridge", `{}`)
		if !strings.Contains(resp, `"backend":"other"`) {
			t.Fatalf("request did not reach the other host: %s", resp)
		}
		if !strings.Contains(resp, `"path":"/v1/environments/bridge"`) {
			t.Errorf("path not preserved: %s", resp)
		}
		if !strings.Contains(resp, `"auth":"Bearer tok"`) {
			t.Errorf("credentials not preserved for non-anthropic host: %s", resp)
		}
	})
}

// TestErrorHandlersClientCancel covers all three forward-proxy
// ErrorHandlers. The router has its own copy of this test; both paths
// front the same gateway and must report a client cancel identically,
// which is why the decision lives in internal/proxyerr.
func TestErrorHandlersClientCancel(t *testing.T) {
	var buf bytes.Buffer
	h := &Handler{AnthropicPort: 9999, Logger: log.New(&buf, "", 0)}

	handlers := []struct {
		name     string
		handler  func() func(http.ResponseWriter, *http.Request, error)
		wantNote string
	}{
		{
			name:     "tunnel",
			handler:  func() func(http.ResponseWriter, *http.Request, error) { return h.getTunnelProxy().ErrorHandler },
			wantNote: "mitm: client canceled",
		},
		{
			name:     "forward",
			handler:  func() func(http.ResponseWriter, *http.Request, error) { return h.getForwardProxy().ErrorHandler },
			wantNote: "mitm: forward example.com: client canceled",
		},
		{
			name:     "upstream",
			handler:  func() func(http.ResponseWriter, *http.Request, error) { return h.getUpstreamProxy().ErrorHandler },
			wantNote: "mitm: api.anthropic.com: client canceled",
		},
	}

	for _, tc := range handlers {
		t.Run(tc.name+" cancel is not an upstream error", func(t *testing.T) {
			buf.Reset()
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "https://example.com/v1/messages", nil)

			tc.handler()(w, r, fmt.Errorf("dial: %w", context.Canceled))

			if w.Code != proxyerr.StatusClientClosedRequest {
				t.Errorf("status = %d, want %d", w.Code, proxyerr.StatusClientClosedRequest)
			}
			got := buf.String()
			if !strings.Contains(got, tc.wantNote) {
				t.Errorf("log line = %q, want it to contain %q", got, tc.wantNote)
			}
			if strings.Contains(got, "error:") || strings.Contains(got, "upstream error") {
				t.Errorf("log line reads as an upstream error: %q", got)
			}
		})

		t.Run(tc.name+" real failure still 502s", func(t *testing.T) {
			buf.Reset()
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "https://example.com/v1/messages", nil)

			tc.handler()(w, r, errors.New("connection refused"))

			if w.Code != http.StatusBadGateway {
				t.Errorf("status = %d, want %d", w.Code, http.StatusBadGateway)
			}
			if got := buf.String(); !strings.Contains(got, "connection refused") {
				t.Errorf("log line should report the upstream failure: %q", got)
			}
		})
	}
}

// Requests the forward proxy passes to the real api.anthropic.com keep
// the client's own headers but lose prism's: X-Prism-Workspace is a local
// repository path.
func TestUpstreamDropsPrismHeaders(t *testing.T) {
	h := &Handler{}
	in := httptest.NewRequest(http.MethodGet, "https://api.anthropic.com/api/oauth/profile", nil)
	in.Header.Set("X-Prism-Workspace", "/Users/me/secret-repo")
	in.Header.Set("x-prism-beam", "off")
	in.Header.Set("Authorization", "Bearer real-token")
	in.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	pr := &httputil.ProxyRequest{In: in, Out: in.Clone(context.Background())}
	h.getUpstreamProxy().Rewrite(pr)
	for k := range pr.Out.Header {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Prism-") {
			t.Errorf("%s reached api.anthropic.com", k)
		}
	}
	if pr.Out.Header.Get("Authorization") == "" || pr.Out.Header.Get("Anthropic-Beta") == "" {
		t.Errorf("client headers lost: %v", pr.Out.Header)
	}
}
