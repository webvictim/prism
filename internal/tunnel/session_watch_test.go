package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/egress"
)

// TestSessionWatchReportsInvalidSession: Teleport's refusal of an ended
// app session names the tunnel's port, and the client still gets the
// reply byte for byte. Other replies, a longer 403 included, report
// nothing.
func TestSessionWatchReportsInvalidSession(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"invalid session", http.StatusForbidden, "invalid session\n", true},
		{"other 403", http.StatusForbidden, `{"error":{"message":"invalid session token for this request, and more"}}`, false},
		{"403 starting the same", http.StatusForbidden, "invalid session, and some more text after it", false},
		{"200", http.StatusOK, "invalid session\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			wantPort, _ := strconv.Atoi(u.Port())

			w := &SessionWatch{Base: http.DefaultTransport}
			got := -1
			w.OnInvalid(func(port int) { got = port })
			req, _ := http.NewRequest("POST", srv.URL+"/v1/messages", strings.NewReader("{}"))
			resp, err := w.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != tc.body {
				t.Errorf("client got %q, want %q", body, tc.body)
			}
			if tc.want && got != wantPort {
				t.Errorf("reported port %d, want %d", got, wantPort)
			}
			if !tc.want && got != -1 {
				t.Errorf("reported port %d for a reply that isn't the refusal", got)
			}
		})
	}
}

// newTestTshRuntime is a tshRuntime whose login check answers live and
// whose app logins are recorded in logins.
func newTestTshRuntime(live bool, loginErr error, logins *[]string) *tshRuntime {
	return &tshRuntime{
		logger:    log.New(io.Discard, "", 0),
		liveLogin: func() bool { return live },
		appLogin: func(_ context.Context, app string) error {
			*logins = append(*logins, app)
			return loginErr
		},
	}
}

// TestTshRuntimeLogsInToTheAppWhenStale: a start after a re-login (or an
// "invalid session") runs `tsh app login` first, once; an ordinary
// restart doesn't.
func TestTshRuntimeLogsInToTheAppWhenStale(t *testing.T) {
	var logins []string
	r := newTestTshRuntime(true, nil, &logins)
	info := AppInfo{AppName: "anthropic", LocalPort: 7333}

	if err := r.Prepare(context.Background(), info); err != nil || len(logins) != 0 {
		t.Fatalf("fresh start: err %v, app logins %v; want none", err, logins)
	}
	r.MarkStale()
	if err := r.Prepare(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	if strings.Join(logins, ",") != "anthropic" {
		t.Fatalf("stale start: app logins %v, want [anthropic]", logins)
	}
	_ = r.Prepare(context.Background(), info)
	if len(logins) != 1 {
		t.Fatalf("the start after: app logins %v, want still one", logins)
	}
}

// TestTshRuntimeNeverLogsInWithoutALogin: with no live login, `tsh app
// login` and `tsh proxy app` would both start an SSO login from the
// daemon, so neither runs: Prepare refuses the start, stale or not, and
// the next start tries again.
func TestTshRuntimeNeverLogsInWithoutALogin(t *testing.T) {
	var logins []string
	r := newTestTshRuntime(false, nil, &logins)
	if err := r.Prepare(context.Background(), AppInfo{AppName: "openai"}); !errors.Is(err, errNoLiveLogin) {
		t.Fatalf("fresh start with no login: err %v, want errNoLiveLogin", err)
	}
	r.MarkStale()
	if err := r.Prepare(context.Background(), AppInfo{AppName: "openai"}); !errors.Is(err, errNoLiveLogin) {
		t.Fatalf("stale start with no login: err %v, want errNoLiveLogin", err)
	}
	if len(logins) != 0 {
		t.Fatalf("app logins %v with no live login", logins)
	}

	// A start that waited for a login logs in to the app first even
	// without MarkStale: the new login may have ended the app session.
	var fresh []string
	f := newTestTshRuntime(false, nil, &fresh)
	_ = f.Prepare(context.Background(), AppInfo{AppName: "anthropic"})
	f.liveLogin = func() bool { return true }
	if err := f.Prepare(context.Background(), AppInfo{AppName: "anthropic"}); err != nil || len(fresh) != 1 {
		t.Fatalf("after waiting for a login: err %v, app logins %v; want one", err, fresh)
	}
	r.liveLogin = func() bool { return true }
	_ = r.Prepare(context.Background(), AppInfo{AppName: "openai"})
	if len(logins) != 1 {
		t.Fatalf("app logins %v once the login is back, want one", logins)
	}
}

// TestTshRuntimeStartsAnywayWhenAppLoginFails: a failed app login never
// keeps the tunnel down; the next start tries it again.
func TestTshRuntimeStartsAnywayWhenAppLoginFails(t *testing.T) {
	var logins []string
	r := newTestTshRuntime(true, errors.New("network down"), &logins)
	r.MarkStale()
	if err := r.Prepare(context.Background(), AppInfo{AppName: "anthropic"}); err != nil {
		t.Fatalf("Prepare failed the start: %v", err)
	}
	_ = r.Prepare(context.Background(), AppInfo{AppName: "anthropic"})
	if len(logins) != 2 {
		t.Fatalf("app logins %v, want a retry on the next start", logins)
	}
}

// TestRefreshCredentialsIsLimited: a refusal a new app login doesn't cure
// restarts the tunnel at most once a minute, not on every request.
func TestRefreshCredentialsIsLimited(t *testing.T) {
	var logins []string
	r := newTestTshRuntime(true, nil, &logins)
	s, err := New(Config{AppName: "anthropic", LocalPort: 7333, Runtime: r})
	if err != nil {
		t.Fatal(err)
	}
	s.RefreshCredentials("test")
	if !r.stale.Load() {
		t.Fatal("first refusal didn't mark the certificate stale")
	}
	r.stale.Store(false)
	s.RefreshCredentials("test")
	if r.stale.Load() {
		t.Fatal("second refusal within a minute marked it stale again")
	}
}

// TestSessionWatchAnswersAStoppedTunnel: a request for a tunnel stopped
// for want of a login is answered without dialing, with a 403 whose JSON
// error.message names the fix; a request for one that runs is sent.
func TestSessionWatchAnswersAStoppedTunnel(t *testing.T) {
	var sent int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent++ }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	w := &SessionWatch{Base: http.DefaultTransport}
	stopped := true
	w.OnStopped(func(_ context.Context, p int) error {
		if p == port && stopped {
			return ErrLoginNeeded
		}
		return nil
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/messages", strings.NewReader("{}"))
	resp, err := w.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Error struct{ Type, Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body.Error.Message, "run `prism login` in a terminal") || sent != 0 {
		t.Fatalf("stopped tunnel: %d %+v, %d sent; want a 403 naming `prism login` and nothing sent", resp.StatusCode, body, sent)
	}

	stopped = false
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/v1/messages", strings.NewReader("{}"))
	resp, err = w.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || sent != 1 {
		t.Fatalf("running tunnel: %d, %d sent; want it sent", resp.StatusCode, sent)
	}
}

type beamProvider func() (*egress.Target, error)

func (f beamProvider) Acquire(*http.Request) (*egress.Target, error) { return f() }
func (f beamProvider) Peek(*http.Request) *egress.Target             { return nil }

// TestBeamRefusalComesFirst: under the egress Switch, beam_mode required
// asks the beam manager before any tunnel, and with no login that
// refusal (a 400 carrying the login link the daemon's own login printed)
// is what the client sees, not a stopped tunnel's 403. With no beam to
// ask for (off, or preferred going without), the tunnel's answer is.
func TestBeamRefusalComesFirst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request reached the tunnel")
	}))
	defer srv.Close()
	w := &SessionWatch{Base: http.DefaultTransport}
	w.OnStopped(func(context.Context, int) error { return ErrLoginNeeded })
	sw := egress.NewSwitch(w)
	c := &http.Client{Transport: sw}

	post := func() (int, string) {
		resp, err := c.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	const link = "https://proxy.example/web/cli/sso?token=abc"
	sw.SetProvider(beamProvider(func() (*egress.Target, error) {
		return nil, &egress.Refusal{Status: http.StatusBadRequest, Message: "prism: request not sent. Log in by opening " + link + " (or run `prism login` in a terminal), then retry."}
	}))
	if status, body := post(); status != http.StatusBadRequest || !strings.Contains(body, link) {
		t.Errorf("required mode, no login: %d %s; want the beam refusal with the link", status, body)
	}

	sw.SetProvider(beamProvider(func() (*egress.Target, error) { return nil, nil }))
	if status, body := post(); status != http.StatusForbidden || !strings.Contains(body, "run `prism login` in a terminal") {
		t.Errorf("no beam: %d %s; want the stopped tunnel's 403", status, body)
	}
}

// A login the daemon started for the request puts its link in the reply,
// still ErrLoginNeeded underneath; with no link, the reply names `prism
// login` alone.
func TestLoginNeededWith(t *testing.T) {
	const link = "http://127.0.0.1:5555/link"
	err := LoginNeededWith(link)
	if !errors.Is(err, ErrLoginNeeded) || !strings.Contains(err.Error(), "Log in by opening "+link) || !strings.Contains(err.Error(), "`prism login`") {
		t.Errorf("with a link: %v", err)
	}
	if err := LoginNeededWith(""); err != ErrLoginNeeded {
		t.Errorf("with no link: %v, want ErrLoginNeeded", err)
	}

	var got context.Context
	w := &SessionWatch{Base: http.DefaultTransport}
	w.OnStopped(func(ctx context.Context, _ int) error { got = ctx; return LoginNeededWith(link) })
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, 1)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:1/v1/messages", nil)
	resp, rerr := w.RoundTrip(req)
	if rerr != nil {
		t.Fatal(rerr)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), link) {
		t.Errorf("reply %s doesn't carry the link", b)
	}
	if got == nil || got.Value(key{}) == nil {
		t.Error("OnStopped wasn't given the request's context, so waiting for the link isn't bounded by it")
	}
}
