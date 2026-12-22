package beam

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/egress"
	"github.com/webvictim/prism/internal/tshwrap"
	"github.com/webvictim/prism/internal/tunnel"
)

// A session whose forward dropped with no login to reconnect it is told to
// log in, rather than sent down a dead forward for a bare 502. Once the
// forward is back it carries on in the same beam, and a later outage is
// notified again.
func TestDroppedForwardWithoutALogin(t *testing.T) {
	for _, tt := range []struct {
		name, mode string
		refused    bool
	}{
		{"required", config.BeamRequired, true},
		{"preferred", config.BeamPreferred, false},
		{"manual beam", config.BeamOff, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, tt.mode, nil)
			if tt.mode == config.BeamOff {
				if _, err := r.m.Start(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
			}
			target := r.acquire(t, claude(t, "s1", "/repo/a"))
			conn := r.cluster.conns[0]
			for outage := 1; outage <= 2; outage++ {
				conn.setDown(true)
				r.cluster.setLogin(time.Time{})
				r.clock.advance(loginCacheFor)
				for range 2 {
					got, err := r.m.Acquire(claude(t, "s1", "/repo/a"))
					var refusal *egress.Refusal
					if refused := errors.As(err, &refusal); got != nil || refused != tt.refused {
						t.Fatalf("Acquire = %v, %v, want refused %v", got, err, tt.refused)
					}
					if tt.refused && (refusal.Status != http.StatusBadRequest ||
						!strings.Contains(refusal.Message, "http://127.0.0.1:5555/link")) {
						t.Errorf("refusal = %d %q, want a 400 with the login link", refusal.Status, refusal.Message)
					}
				}
				if n := r.notes.all(); len(n) != outage {
					t.Errorf("after outage %d: notifications = %q, want one each", outage, n)
				}
				r.cluster.setLogin(r.clock.now().Add(30 * time.Hour))
				r.clock.advance(loginCacheFor)
				conn.setDown(false)
				if again := r.acquire(t, claude(t, "s1", "/repo/a")); again != target {
					t.Error("the session didn't carry on in its own beam")
				}
				if msg := r.m.Status("").LastError; msg != "" {
					t.Errorf("status still reports %q", msg)
				}
			}
			if r.added() != 1 {
				t.Errorf("started %d beams, want 1", r.added())
			}
		})
	}
}

// With a login, a request waits for its forward to reconnect, and is sent
// anyway once forwardWait has passed.
func TestDroppedForwardIsWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, config.BeamRequired, nil)
		target := r.acquire(t, claude(t, "s1", "/repo/a"))
		conn := r.cluster.conns[0]

		conn.setDown(true)
		go func() { time.Sleep(3 * time.Second); conn.setDown(false) }()
		start := time.Now()
		if got := r.acquire(t, claude(t, "s1", "/repo/a")); got != target {
			t.Error("the request went elsewhere")
		}
		if d := time.Since(start); d < 3*time.Second || d > 4*time.Second {
			t.Errorf("waited %s, want until the forward was back at 3s", d)
		}

		conn.setDown(true)
		start = time.Now()
		r.acquire(t, claude(t, "s1", "/repo/a"))
		if d := time.Since(start); d != forwardWait {
			t.Errorf("waited %s for a forward that never came back, want %s", d, forwardWait)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.m.Acquire(claude(t, "s1", "/repo/a").WithContext(ctx)); !errors.Is(err, context.Canceled) {
			t.Errorf("a request given up on = %v, want context.Canceled", err)
		}
	})
}

// With auto_login the request logs in itself, then waits for the forward.
func TestDroppedForwardWithAutoLogin(t *testing.T) {
	r := newRig(t, config.BeamRequired, nil)
	r.m.cfg.AutoLogin = func() bool { return true }
	target := r.acquire(t, claude(t, "s1", "/repo/a"))
	conn := r.cluster.conns[0]
	conn.setDown(true)
	r.cluster.setLogin(time.Time{})
	r.clock.advance(loginCacheFor)
	go func() {
		for {
			if until, _ := r.cluster.Login(); !until.IsZero() {
				conn.setDown(false)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if got := r.acquire(t, claude(t, "s1", "/repo/a")); got != target || r.cluster.autoLogins != 1 {
		t.Errorf("same beam = %v, logins = %d; want the same beam after one login", got == target, r.cluster.autoLogins)
	}
}

// Without a login Prepare waits for one past nodeWait, so the forward is
// back within a poll of the user logging in, not at the end of a backoff.
func TestPrepareOutwaitsALogout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		const out = 3 * time.Hour
		orig := nodeVisible
		nodeVisible = func(context.Context, string) (bool, error) {
			if time.Since(start) < out {
				return false, tshwrap.ErrNoLogin
			}
			return true, nil
		}
		defer func() { nodeVisible = orig }()
		if err := (&runtime{fwd: Forward{UUID: "u"}}).Prepare(t.Context(), tunnel.AppInfo{}); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > out+loginPoll {
			t.Errorf("ready %s after the login", d-out)
		}
	})
}

// supervisedForward is the fake cluster with ops.go's own Login and
// Connect, short of the TLS handshake: `tsh` is the script fakeTsh writes.
type supervisedForward struct{ *fakeCluster }

func (*supervisedForward) Login() (time.Time, error) { return (&tshOps{}).Login() }

func (o *supervisedForward) Connect(ctx context.Context, f Forward) (Connection, error) {
	svc, err := tunnel.New(tunnel.Config{AppName: "beam " + f.UUID, LocalPort: f.AnthropicPort, Runtime: &runtime{fwd: f}})
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = svc.Serve(runCtx); close(done) }()
	c := &tunnelConn{svc: svc, cancel: cancel, done: done}
	for deadline := time.Now().Add(20 * time.Second); !c.Up(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.Close()
			return nil, errors.New("the forward never came up")
		}
	}
	return c, nil
}

// TestForwardProcess isn't a test: it is the `tsh ssh -L` of the script
// below. It listens, and exits when a connection sends it anything.
func TestForwardProcess(t *testing.T) {
	spec := os.Getenv("PRISM_TEST_FORWARD")
	if spec == "" {
		t.Skip("run by TestForwardOutlivesTheLogin")
	}
	parts := strings.Split(spec, ":")
	l, err := net.Listen("tcp", parts[0]+":"+parts[1])
	if err != nil {
		t.Fatal(err)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			if n, _ := c.Read(make([]byte, 1)); n > 0 {
				os.Exit(1)
			}
			c.Close()
		}()
	}
}

// The login expiring under a running beam changes nothing for it: v1.1.0
// to v1.2.1 stopped its forward, and its session got 502s with no word of
// the login. If the forward then drops, the session gets the login link,
// and logging in brings the same beam back.
func TestForwardOutlivesTheLogin(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	login := func(until time.Time) {
		t.Helper()
		tmp := filepath.Join(dir, "status.tmp")
		body := fmt.Sprintf(`{"active":{"username":"u","cluster":"c","valid_until":%q}}`, until.Format(time.RFC3339Nano))
		if err := errors.Join(os.WriteFile(tmp, []byte(body), 0o600), os.Rename(tmp, filepath.Join(dir, "status.json"))); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
case "$1" in
status) cat "` + dir + `/status.json";;
ls) echo '[{"metadata":{"name":"uuid-1"}}]';;
ssh) PRISM_TEST_FORWARD="$5" exec "` + os.Args[0] + `" -test.run='^TestForwardProcess$';;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	defer func(d time.Duration) { loginPoll = d }(loginPoll)
	loginPoll = 50 * time.Millisecond

	until := time.Now().Add(3 * time.Second)
	login(until)
	r := newRig(t, config.BeamRequired, nil)
	r.m.cfg.Now, r.cluster.now = time.Now, time.Now
	r.m.cfg.Ops = &supervisedForward{r.cluster}
	target := r.acquire(t, claude(t, "s1", "/repo/a"))
	defer r.lane("claude:s1").conn.Close()

	time.Sleep(time.Until(until) + 2*time.Second) // the watcher polled 1s past the expiry
	addr := ""
	for _, rt := range r.lane("claude:s1").target.Routes() {
		if rt.TunnelPort == 7333 {
			addr = rt.ForwardAddr
		}
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("the forward stopped with the login: %v", err)
	}
	defer c.Close()
	if again := r.acquire(t, claude(t, "s1", "/repo/a")); again != target {
		t.Fatal("the session lost its beam with the login")
	}

	if _, err := c.Write([]byte("x")); err != nil { // the forward drops
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); r.lane("claude:s1").conn.Up(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the drop went unnoticed")
		}
	}
	var refusal *egress.Refusal
	if _, err := r.m.Acquire(claude(t, "s1", "/repo/a")); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "http://127.0.0.1:5555/link") {
		t.Fatalf("Acquire = %v, want a refusal with the login link", err)
	}

	login(time.Now().Add(time.Hour))
	r.m.loginMu.Lock()
	pending := r.m.pending
	r.m.loginMu.Unlock()
	close(r.cluster.finishLink)
	<-pending.done
	if again := r.acquire(t, claude(t, "s1", "/repo/a")); again != target || !r.lane("claude:s1").conn.Up() {
		t.Error("logging in didn't bring the session's beam back")
	}
	if r.added() != 1 {
		t.Errorf("started %d beams, want 1", r.added())
	}
}
