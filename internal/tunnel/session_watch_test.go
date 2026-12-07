package tunnel

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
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
// login` would start an SSO login from the daemon, so it isn't run, and
// the next start tries again.
func TestTshRuntimeNeverLogsInWithoutALogin(t *testing.T) {
	var logins []string
	r := newTestTshRuntime(false, nil, &logins)
	r.MarkStale()
	if err := r.Prepare(context.Background(), AppInfo{AppName: "openai"}); err != nil {
		t.Fatal(err)
	}
	if len(logins) != 0 {
		t.Fatalf("app logins %v with no live login", logins)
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
