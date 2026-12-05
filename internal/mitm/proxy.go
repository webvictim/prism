package mitm

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/webvictim/prism/internal/capture"
	"github.com/webvictim/prism/internal/proxyerr"
	"github.com/webvictim/prism/internal/scrub"
	"github.com/webvictim/prism/internal/usage"
)

const anthropicHost = "api.anthropic.com"

// Handler implements http.Handler for forward-proxy requests. CONNECT
// requests to api.anthropic.com are intercepted (TLS-terminating with a
// locally-generated cert, applying Bedrock scrubbing, and forwarding to
// the Anthropic tunnel) while CONNECTs to other hosts are
// blind-tunneled. Absolute-form plain-HTTP requests (clients like
// axios/undici that use HTTPS_PROXY without CONNECT — e.g. the Claude
// Code Remote Control bridge client) are served the same way: the
// anthropic host gets the scrub/tunnel/upstream split, other hosts get
// a generic forward.
type Handler struct {
	CA            *x509.Certificate
	CAKey         *ecdsa.PrivateKey
	AnthropicPort int
	// Transport carries requests to the Anthropic tunnel. Nil means
	// http.DefaultTransport; the daemon passes the same *egress.Switch
	// the router uses, so both paths leave from the same place.
	Transport   http.RoundTripper
	Logger      *log.Logger
	Debug       bool
	UsageWriter *usage.Writer
	Proxy       string

	// certCache avoids re-issuing certs on every CONNECT.
	certMu    sync.Mutex
	certCache map[string]*tls.Certificate

	// upstreamProxy forwards non-/v1/messages traffic to the real
	// api.anthropic.com (Remote Control, feature flags, etc.).
	upstreamOnce  sync.Once
	upstreamProxy *httputil.ReverseProxy

	// tunnelProxy forwards /v1/messages to the local Anthropic tunnel.
	tunnelOnce  sync.Once
	tunnelProxy *httputil.ReverseProxy

	// forwardProxy serves absolute-form requests for non-anthropic
	// hosts (the plain-HTTP analogue of the blind tunnel).
	forwardOnce  sync.Once
	forwardProxy *httputil.ReverseProxy
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		if r.URL.IsAbs() {
			h.handleAbsoluteForm(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}

	if host == anthropicHost {
		h.handleAnthropicConnect(w, r)
	} else {
		h.handleBlindTunnel(w, r)
	}
}

// handleAbsoluteForm serves a plain-HTTP proxy request (absolute URI in
// the request line, no CONNECT).
func (h *Handler) handleAbsoluteForm(w http.ResponseWriter, r *http.Request) {
	if r.URL.Hostname() == anthropicHost {
		h.scrubAndProxy(w, r)
		return
	}
	if h.Debug && h.Logger != nil {
		h.Logger.Printf("mitm: absolute-form forward to %s: %s %s", r.URL.Host, r.Method, r.URL.Path)
	}
	h.getForwardProxy().ServeHTTP(w, r)
}

// getForwardProxy lazily builds the generic absolute-form forward proxy.
func (h *Handler) getForwardProxy() *httputil.ReverseProxy {
	h.forwardOnce.Do(func() {
		h.forwardProxy = &httputil.ReverseProxy{
			// The inbound URL is already absolute; keep it as the target.
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.Host = pr.In.URL.Host
			},
			FlushInterval: -1,
		}
		h.forwardProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			if proxyerr.HandleClientCanceled(w, r, err, h.Logger, "mitm: forward "+r.URL.Host) {
				return
			}
			if h.Logger != nil {
				h.Logger.Printf("mitm: forward %s error: %s %s: %v", r.URL.Host, r.Method, r.URL.Path, err)
			}
			http.Error(w, fmt.Sprintf("prism: %s unavailable: %v", r.URL.Host, err), http.StatusBadGateway)
		}
	})
	return h.forwardProxy
}

func (h *Handler) handleAnthropicConnect(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack not supported", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	conn, buf, err := hj.Hijack()
	if err != nil {
		if h.Logger != nil {
			h.Logger.Printf("mitm: hijack failed: %v", err)
		}
		return
	}
	defer conn.Close()
	conn = &bufferedConn{Conn: conn, r: buf.Reader}

	cert, err := h.getCert(anthropicHost)
	if err != nil {
		if h.Logger != nil {
			h.Logger.Printf("mitm: issue cert: %v", err)
		}
		return
	}

	tlsConn := tls.Server(conn, &tls.Config{
		Certificates: []tls.Certificate{*cert},
	})
	if err := tlsConn.Handshake(); err != nil {
		if h.Logger != nil {
			h.Logger.Printf("mitm: tls handshake: %v", err)
		}
		return
	}
	defer tlsConn.Close()

	h.serveHTTPOverTLS(tlsConn)
}

// serveHTTPOverTLS reads HTTP requests from the TLS connection and
// proxies them to the local Anthropic tunnel with scrubbing applied.
func (h *Handler) serveHTTPOverTLS(conn net.Conn) {
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.scrubAndProxy(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}

	// Serve exactly one connection.
	listener := &singleConnListener{conn: conn}
	_ = server.Serve(listener)
}

// getTunnelProxy lazily builds the ReverseProxy for the local Anthropic
// tunnel, shared by the TLS-intercept and absolute-form paths.
func (h *Handler) getTunnelProxy() *httputil.ReverseProxy {
	h.tunnelOnce.Do(func() {
		target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", h.AnthropicPort))
		h.tunnelProxy = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.Out.Host = target.Host
			},
			FlushInterval: -1,
			Transport:     h.Transport,
			ModifyResponse: func(resp *http.Response) error {
				if h.Debug && h.Logger != nil {
					h.Logger.Printf("mitm: tunnel response: %d %s", resp.StatusCode, resp.Status)
				}
				return nil
			},
		}
		h.tunnelProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			if proxyerr.HandleClientCanceled(w, r, err, h.Logger, "mitm") {
				return
			}
			if h.Logger != nil {
				h.Logger.Printf("mitm: upstream error: %s %s: %v", r.Method, r.URL.Path, err)
			}
			http.Error(w, fmt.Sprintf("prism: anthropic gateway unavailable: %v", err), http.StatusBadGateway)
		}
	})
	return h.tunnelProxy
}

// scrubAndProxy applies the shared Bedrock scrubbing (identical to the
// router's middleware) then proxies to the Anthropic tunnel. Only
// /v1/messages requests are routed to the local tunnel; all other paths
// are forwarded to the real api.anthropic.com with credentials intact
// (needed for Remote Control, feature flags, telemetry, etc.).
func (h *Handler) scrubAndProxy(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/v1/messages") {
		h.forwardUpstream(w, r)
		return
	}
	// Counted like the router's requests, so an upgrade restart waits
	// for them. Requests passed on to the real api.anthropic.com are
	// not, like blind tunnels: Remote Control's bridge talks there, and a
	// request it held open would keep the daemon from ever restarting.
	capture.InFlight.Add(1)
	defer capture.InFlight.Add(-1)

	start := time.Now()
	reqSize := r.Header.Get("Content-Length")
	if reqSize == "" {
		reqSize = "?"
	}

	sr := capture.NewStatusRecorder(w)

	// Usage capture only applies to model calls, matching the router.
	var rw http.ResponseWriter = sr
	var cw *capture.Writer
	if h.UsageWriter != nil && r.Method == http.MethodPost {
		cw = capture.New(sr, capture.Options{
			Backend:     capture.BackendAnthropic,
			Model:       capture.ExtractModel(r),
			Proxy:       h.Proxy,
			UsageWriter: h.UsageWriter,
		})
		rw = cw
	}

	if !scrub.AnthropicRequest(rw, r, h.Logger, h.Debug) {
		h.getTunnelProxy().ServeHTTP(rw, r)
	}

	// One line per request, same shape as the router's — the formatting
	// is shared so the two paths cannot drift.
	var fields string
	if cw != nil {
		rec, _ := cw.Finalize()
		fields = " " + capture.Summary(rec) + cw.QuotaNote()
	}

	if h.Logger != nil {
		h.Logger.Printf("%s %s %d req=%sB resp=%dB%s %s",
			r.Method, r.URL.Path, sr.Status(), reqSize, sr.Bytes(), fields,
			time.Since(start).Round(time.Millisecond))
	}
}

// forwardUpstream proxies the request to the real api.anthropic.com
// over TLS with original credentials intact. Used for non-model paths
// (Remote Control, feature flags, telemetry, etc.).
func (h *Handler) forwardUpstream(w http.ResponseWriter, r *http.Request) {
	proxy := h.getUpstreamProxy()
	if h.Debug && h.Logger != nil {
		h.Logger.Printf("mitm: forwarding to real api.anthropic.com: %s %s", r.Method, r.URL.Path)
	}
	proxy.ServeHTTP(w, r)
}

// dropPrismHeaders removes prism's own headers (X-Prism-*), which are for
// the daemon alone. Claude Code sends ANTHROPIC_CUSTOM_HEADERS, and with it
// X-Prism-Workspace, a local repository path, to the host it thinks is
// the API. The paths that go to the gateway lose them in egress.Switch;
// these go to the real api.anthropic.com.
func dropPrismHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Prism-") {
			h.Del(k)
		}
	}
}

// getUpstreamProxy lazily builds the proxy to the real api.anthropic.com.
func (h *Handler) getUpstreamProxy() *httputil.ReverseProxy {
	h.upstreamOnce.Do(func() {
		target, _ := url.Parse("https://api.anthropic.com")
		h.upstreamProxy = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.Out.Host = "api.anthropic.com"
				dropPrismHeaders(pr.Out.Header)
			},
			FlushInterval: -1,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					ServerName: "api.anthropic.com",
				},
				MaxIdleConns:        10,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		}
		h.upstreamProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			if proxyerr.HandleClientCanceled(w, r, err, h.Logger, "mitm: api.anthropic.com") {
				return
			}
			if h.Logger != nil {
				h.Logger.Printf("mitm: upstream api.anthropic.com error: %s %s: %v", r.Method, r.URL.Path, err)
			}
			http.Error(w, fmt.Sprintf("prism: api.anthropic.com unavailable: %v", err), http.StatusBadGateway)
		}
	})
	return h.upstreamProxy
}

func (h *Handler) handleBlindTunnel(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack not supported", http.StatusInternalServerError)
		return
	}

	target := r.Host
	upstream, err := net.DialTimeout("tcp", target, 10*time.Second)
	if err != nil {
		http.Error(w, fmt.Sprintf("prism: connect to %s: %v", target, err), http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	w.WriteHeader(http.StatusOK)
	conn, buf, err := hj.Hijack()
	if err != nil {
		if h.Logger != nil {
			h.Logger.Printf("mitm: hijack failed for blind tunnel to %s: %v", target, err)
		}
		return
	}
	defer conn.Close()

	// What the server already read past the CONNECT (see bufferedConn)
	// goes upstream first; the rest is copied off the raw connection,
	// which on Linux keeps io.Copy's splice in both directions.
	if n := buf.Reader.Buffered(); n > 0 {
		b, _ := buf.Reader.Peek(n)
		if _, err := upstream.Write(b); err != nil {
			return
		}
	}

	if h.Debug && h.Logger != nil {
		h.Logger.Printf("mitm: blind tunnel to %s", target)
	}

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
}

// bufferedConn reads a hijacked connection through the reader Hijack
// returned, which can already hold the client's first bytes: any it sent
// along with the CONNECT, and the byte the HTTP server's pending
// background read took if the client wrote straight after the 200. Read
// off the raw connection, those bytes are lost, and with them the start
// of a TLS handshake.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (h *Handler) getCert(host string) (*tls.Certificate, error) {
	h.certMu.Lock()
	defer h.certMu.Unlock()

	if h.certCache == nil {
		h.certCache = make(map[string]*tls.Certificate)
	}
	if cert, ok := h.certCache[host]; ok {
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err == nil && time.Now().Before(leaf.NotAfter.Add(-5*time.Minute)) {
			return cert, nil
		}
		delete(h.certCache, host)
	}

	cert, err := IssueCert(h.CA, h.CAKey, host)
	if err != nil {
		return nil, err
	}
	h.certCache[host] = cert
	return cert, nil
}

// singleConnListener adapts a net.Conn into a net.Listener that
// returns the conn exactly once, then blocks until the conn closes.
type singleConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	accepted := false
	l.once.Do(func() {
		if l.done == nil {
			l.done = make(chan struct{})
		}
		accepted = true
	})
	if accepted {
		return &notifyCloseConn{Conn: l.conn, done: l.done}, nil
	}
	<-l.done
	return nil, fmt.Errorf("listener closed")
}

func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyCloseConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *notifyCloseConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}
