package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/webvictim/prism/internal/tshwrap"
)

// invalidSessionBody is Teleport's refusal of an app certificate whose
// app session has ended (lib/web/app/handler.go): a 403 with this text
// alone. Seen as a 16-byte reply to every request after a re-login, with
// the login itself fine, until the app certificate was replaced.
const invalidSessionBody = "invalid session"

// SessionWatch is a RoundTripper over the tunnels' transport that spots
// that refusal and reports which tunnel port answered it, so the daemon
// can renew that tunnel's app certificate (Service.RefreshCredentials).
// The reply itself goes back to the client unchanged.
type SessionWatch struct {
	Base      http.RoundTripper
	onInvalid atomic.Pointer[func(port int)]
	stopped   atomic.Pointer[func(ctx context.Context, port int) error]
}

// ErrLoginNeeded is why a tunnel is stopped for want of a tsh login (tsh
// mode only: Service.LoginNeeded). A request for it gets loginNeededReply,
// not "connection refused", which says nothing about why or what to do.
var ErrLoginNeeded = errors.New("prism: no live Teleport login, so prism's tunnels are stopped: run `prism login` in a terminal")

// LoginNeededWith is ErrLoginNeeded with the link that finishes a login
// the daemon has started for this request, or ErrLoginNeeded itself when
// there is no link.
func LoginNeededWith(link string) error {
	if link == "" {
		return ErrLoginNeeded
	}
	return &loginNeeded{link: link}
}

type loginNeeded struct{ link string }

func (e *loginNeeded) Error() string {
	return "prism: no live Teleport login, so prism's tunnels are stopped. Log in by opening " + e.link +
		" within " + tshwrap.SSOLinkLife + " (or run `prism login` in a terminal), then retry; once it has expired, a retry brings a new one."
}
func (e *loginNeeded) Unwrap() error { return ErrLoginNeeded }

// loginNeededReply answers a request for a stopped tunnel itself, as the
// gateway answers a refusal: a 403 whose JSON error both the Anthropic and
// the OpenAI SDKs read error.message from, so the client shows the fix.
// Not a 5xx, which Claude Code retries and then calls "a server-side
// issue, usually temporary".
func loginNeededReply(req *http.Request, err error) *http.Response {
	body, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    "permission_error",
			"code":    "prism_login_needed",
			"message": err.Error(),
		},
	})
	return &http.Response{
		Status:        "403 Forbidden",
		StatusCode:    http.StatusForbidden,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

// OnStopped sets what is asked before a request goes to a tunnel, with
// the request's context: an error, such as ErrLoginNeeded, is answered
// with loginNeededReply rather than dialing a port nothing listens on.
// Until it is set, every request is sent.
func (w *SessionWatch) OnStopped(f func(ctx context.Context, port int) error) { w.stopped.Store(&f) }

// OnInvalid sets what an "invalid session" reply calls, with the port of
// the tunnel that answered. Until it is set, replies only pass through.
func (w *SessionWatch) OnInvalid(f func(port int)) { w.onInvalid.Store(&f) }

func (w *SessionWatch) RoundTrip(req *http.Request) (*http.Response, error) {
	if f := w.stopped.Load(); f != nil {
		if port, err := strconv.Atoi(req.URL.Port()); err == nil {
			if err := (*f)(req.Context(), port); err != nil {
				if req.Body != nil {
					_ = req.Body.Close() // a RoundTripper closes it, even unsent
				}
				return loginNeededReply(req, err), nil
			}
		}
	}
	resp, err := w.Base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		return resp, err
	}
	f := w.onInvalid.Load()
	if f == nil {
		return resp, nil
	}
	// Only the start is needed: the refusal is short, and anything longer
	// is some other 403, passed on whole.
	head, _ := io.ReadAll(io.LimitReader(resp.Body, int64(len(invalidSessionBody))+8))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	if strings.TrimSpace(string(head)) == invalidSessionBody {
		if port, err := strconv.Atoi(req.URL.Port()); err == nil {
			(*f)(port)
		}
	}
	return resp, nil
}
