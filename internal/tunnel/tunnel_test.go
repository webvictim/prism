package tunnel

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every probe URL has to pass: in tbot mode they are the two tunnel
// services, and either one being down is a tunnel that's down.
func TestProbeHealthNeedsEveryURL(t *testing.T) {
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ready.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()

	s := &Service{cfg: Config{HealthProbeURLs: []string{ready.URL, ready.URL}}}
	if err := s.probeHealth(context.Background()); err != nil {
		t.Errorf("all ready: %v", err)
	}
	s.cfg.HealthProbeURLs = []string{ready.URL, down.URL}
	err := s.probeHealth(context.Background())
	if err == nil || !strings.Contains(err.Error(), down.URL) {
		t.Errorf("one down: err = %v, want a failure naming %s", err, down.URL)
	}
}

// wrapperRuntime runs a shell that forks its child instead of exec'ing it,
// like a wrapper script around tbot. Killing the shell leaves the child
// holding the output pipes.
type wrapperRuntime struct{}

func (wrapperRuntime) Prepare(context.Context, AppInfo) error { return nil }
func (wrapperRuntime) Command(ctx context.Context, _ AppInfo) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", "sleep 15; :")
}
func (wrapperRuntime) Name() string           { return "wrapper" }
func (wrapperRuntime) WatchTshIdentity() bool { return false }

// Serve used to wait for that child to close the pipes, so a daemon with a
// wrapped tbot never finished shutting down.
func TestServeReturnsWhenAWrapperChildHoldsThePipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper")
	}
	s, err := New(Config{AppName: "anthropic", LocalPort: 1, Runtime: wrapperRuntime{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		started := s.proc != nil
		s.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the wrapper never started")
		}
	}
	time.Sleep(200 * time.Millisecond) // let the shell fork its child
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve still waiting 10s after shutdown")
	}
}

// loginRuntime is a Runtime with a switchable tsh login: Prepare refuses
// like tshRuntime's with none, and Command counts the starts it is asked
// for, running a subprocess that never listens.
type loginRuntime struct {
	live   atomic.Bool
	starts atomic.Int32
}

func (r *loginRuntime) Prepare(context.Context, AppInfo) error {
	if !r.live.Load() {
		return errNoLiveLogin
	}
	return nil
}
func (r *loginRuntime) Command(ctx context.Context, _ AppInfo) *exec.Cmd {
	r.starts.Add(1)
	return exec.CommandContext(ctx, "sleep", "30")
}
func (*loginRuntime) Name() string           { return "tsh" }
func (*loginRuntime) WatchTshIdentity() bool { return false }

// With no live tsh login the supervisor never starts the subprocess,
// since `tsh proxy app` would open an SSO login in the user's browser
// (apollo, 2026-12-16). It starts once the login is back, woken by the
// identity watcher's recovery rather than its own poll.
func TestNoSubprocessWithoutALogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep")
	}
	defer func(d time.Duration) { loginPoll = d }(loginPoll)
	loginPoll = time.Hour // only the wake-up may start it

	r := &loginRuntime{}
	s, err := New(Config{AppName: "anthropic", LocalPort: 1, Runtime: r})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	time.Sleep(200 * time.Millisecond)
	if n := r.starts.Load(); n != 0 {
		t.Fatalf("started %d subprocess(es) with no live login", n)
	}
	r.live.Store(true)
	s.loginBack <- struct{}{}
	for deadline := time.Now().Add(5 * time.Second); r.starts.Load() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no start after the login came back")
		}
	}
}

// The identity watcher's recovery wakes a waiting supervisor and kills
// nothing: a tunnel running then was started after the login came back,
// and may be carrying a request (apollo, 2026-12-16, lost a stream to a
// recovery restart).
func TestLoginRestoredKillsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep")
	}
	r := &loginRuntime{}
	r.live.Store(true)
	s, err := New(Config{AppName: "anthropic", LocalPort: 1, Runtime: r})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	for deadline := time.Now().Add(5 * time.Second); r.starts.Load() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never started")
		}
	}
	s.loginRestored()
	time.Sleep(300 * time.Millisecond)
	if n := r.starts.Load(); n != 1 {
		t.Fatalf("%d starts after a recovery, want the running tunnel left alone", n)
	}
}

// AwaitStart waits for a tunnel to listen once its login is back, and
// gives up at its timeout while the tunnel still waits for one.
func TestAwaitStart(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := &Service{cfg: Config{LocalPort: l.Addr().(*net.TCPAddr).Port}, loginBack: make(chan struct{}, 1)}
	s.loginNeeded.Store(true)
	if s.AwaitStart(context.Background(), 300*time.Millisecond) {
		t.Fatal("AwaitStart = true while the tunnel waits for a login")
	}
	go func() { time.Sleep(200 * time.Millisecond); s.loginNeeded.Store(false) }()
	if !s.AwaitStart(context.Background(), 5*time.Second) {
		t.Fatal("AwaitStart = false once the tunnel listens")
	}
}
