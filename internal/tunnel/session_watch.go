package tunnel

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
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
}

// OnInvalid sets what an "invalid session" reply calls, with the port of
// the tunnel that answered. Until it is set, replies only pass through.
func (w *SessionWatch) OnInvalid(f func(port int)) { w.onInvalid.Store(&f) }

func (w *SessionWatch) RoundTrip(req *http.Request) (*http.Response, error) {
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
