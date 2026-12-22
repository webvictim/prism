// Package tunnel supervises a `tsh proxy app` or `tbot start` subprocess
// bound to 127.0.0.1, restarting it on crash with exponential backoff.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/webvictim/prism/internal/identity"
	"github.com/webvictim/prism/internal/tshwrap"
)

// AppInfo is what the Runtime needs to know to spawn its subprocess.
type AppInfo struct {
	AppName   string // Teleport app name (e.g. "anthropic").
	LocalPort int    // 127.0.0.1 port the subprocess should listen on.
}

// Runtime abstracts the subprocess the tunnel supervises.
type Runtime interface {
	Prepare(ctx context.Context, info AppInfo) error
	Command(ctx context.Context, info AppInfo) *exec.Cmd
	Name() string
	WatchTshIdentity() bool
}

// Config bundles the supervisor's startup parameters.
type Config struct {
	AppName   string
	LocalPort int
	Logger    *log.Logger
	Runtime   Runtime // nil = default tsh runtime.
	// HealthProbeURLs must all answer 2xx for the subprocess to count as
	// healthy. Empty = skip health probing.
	HealthProbeURLs []string
}

// Service is the running supervisor.
type Service struct {
	cfg      Config
	job      *processJob
	identity *identity.Watcher

	mu          sync.Mutex
	proc        *exec.Cmd
	lastError   error
	lastOK      time.Time
	lastRefresh time.Time

	// loginBack wakes a supervisor waiting for a tsh login (errNoLiveLogin)
	// as soon as the identity watcher sees one, rather than at its next poll.
	loginBack chan struct{}
	// loginNeeded is set while the supervisor waits for one (LoginNeeded).
	loginNeeded atomic.Bool
	// listening is set while the subprocess runs and its port answers.
	listening atomic.Bool
}

// Listening reports whether the subprocess is running and has opened its
// port. It is false before the first start, and from an exit until the
// restart is up.
func (s *Service) Listening() bool { return s.listening.Load() }

// loginExpired is the identity watcher's expiry. The tunnel is stopped,
// not left running: a `tsh proxy app` past its login starts an SSO login
// in the browser at the next request. Prepare keeps it stopped until the
// login is back.
func (s *Service) loginExpired() {
	s.cfg.Logger.Printf("tunnel(%s): tsh session expired — stopping the tunnel until `tsh login`", s.cfg.AppName)
	s.killSubprocess("tsh session expired")
}

// loginRestored is the identity watcher's recovery: it wakes a supervisor
// waiting for the login. It kills nothing. Nothing runs through an expiry
// (loginExpired), so a tunnel already running was started after the login
// came back, by the supervisor's own poll or a request's login, and may
// be carrying a request; killing it is how a stream was cut off on apollo
// (2026-12-16). The certificate is marked stale for a start still to come
// (Prepare marks it too, whenever it waited for a login).
func (s *Service) loginRestored() {
	s.cfg.Logger.Printf("tunnel(%s): tsh session restored", s.cfg.AppName)
	s.markStale()
	s.wake()
}

func (s *Service) wake() {
	select {
	case s.loginBack <- struct{}{}:
	default:
	}
}

// AwaitStart is for a request that just finished a login itself (config
// auto_login): it wakes the supervisor and waits, up to timeout, for the
// tunnel to listen, so the request can go on. It reports whether it does.
func (s *Service) AwaitStart(ctx context.Context, timeout time.Duration) bool {
	s.wake()
	addr := fmt.Sprintf("127.0.0.1:%d", s.cfg.LocalPort)
	deadline := time.Now().Add(timeout)
	for {
		if !s.LoginNeeded() {
			if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
				c.Close()
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// LoginNeeded reports whether the tunnel is stopped until there is a live
// tsh login: tsh mode, with the login expired or absent. The daemon fails
// requests for it with ErrLoginNeeded (SessionWatch.OnStopped).
func (s *Service) LoginNeeded() bool { return s.loginNeeded.Load() }

// New constructs a Service.
func New(cfg Config) (*Service, error) {
	if cfg.AppName == "" {
		return nil, fmt.Errorf("tunnel.New: AppName required")
	}
	if cfg.LocalPort <= 0 {
		return nil, fmt.Errorf("tunnel.New: LocalPort required")
	}
	if cfg.Logger == nil {
		cfg.Logger = log.New(io.Discard, "", 0)
	}
	if cfg.Runtime == nil {
		cfg.Runtime = newTshRuntime(cfg.Logger)
	}
	job, err := newProcessJob()
	if err != nil {
		cfg.Logger.Printf("tunnel: warning: could not create subprocess job: %v", err)
		job = nil
	}
	s := &Service{cfg: cfg, job: job, loginBack: make(chan struct{}, 1)}
	if cfg.Runtime.WatchTshIdentity() {
		s.identity = identity.New(identity.Config{
			Logger:      cfg.Logger,
			OnExpired:   s.loginExpired,
			OnRecovered: s.loginRestored,
		})
	}
	return s, nil
}

// staleMarker is a Runtime whose credentials can be renewed before its
// next start (tshRuntime).
type staleMarker interface{ MarkStale() }

func (s *Service) markStale() bool {
	m, ok := s.cfg.Runtime.(staleMarker)
	if ok {
		m.MarkStale()
	}
	return ok
}

// refreshEvery limits RefreshCredentials, so a refusal that a new app
// login doesn't cure can't restart the tunnel on every request.
const refreshEvery = time.Minute

// RefreshCredentials renews the runtime's credentials and restarts the
// subprocess with them, at most once per refreshEvery. It is for a
// refusal that says they are no longer good, such as Teleport's 403
// "invalid session". A runtime with nothing to renew (tbot) is left alone.
func (s *Service) RefreshCredentials(reason string) {
	s.mu.Lock()
	if !s.lastRefresh.IsZero() && time.Since(s.lastRefresh) < refreshEvery {
		s.mu.Unlock()
		return
	}
	s.lastRefresh = time.Now()
	s.mu.Unlock()
	if !s.markStale() {
		return
	}
	s.cfg.Logger.Printf("tunnel(%s): %s — logging in to the app again and restarting", s.cfg.AppName, reason)
	s.killSubprocess(reason)
}

// Serve runs the supervisor until ctx is cancelled.
func (s *Service) Serve(ctx context.Context) error {
	if s.identity != nil {
		go s.identity.Run(ctx)
	}

	supervisorDone := make(chan struct{})
	go func() {
		s.superviseSubprocess(ctx)
		close(supervisorDone)
	}()

	if len(s.cfg.HealthProbeURLs) > 0 {
		go s.healthLoop(ctx)
	}

	<-ctx.Done()
	s.cfg.Logger.Printf("tunnel(%s): shutdown signal received", s.cfg.AppName)

	s.killSubprocess("shutting down")
	<-supervisorDone
	if s.job != nil {
		_ = s.job.close()
	}
	return nil
}

func (s *Service) superviseSubprocess(ctx context.Context) {
	const (
		minBackoff = 500 * time.Millisecond
		maxBackoff = 30 * time.Second
	)
	backoff := minBackoff
	logPrefix := s.cfg.Runtime.Name() + ": "
	waitingForLogin := false
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		info := AppInfo{AppName: s.cfg.AppName, LocalPort: s.cfg.LocalPort}

		prepErr := s.cfg.Runtime.Prepare(ctx, info)
		if errors.Is(prepErr, errNoLiveLogin) {
			if !waitingForLogin {
				s.cfg.Logger.Printf("tunnel(%s): not starting %s: no live tsh login, and it would start an SSO login itself; waiting for `tsh login`",
					s.cfg.AppName, s.cfg.Runtime.Name())
				waitingForLogin = true
				s.loginNeeded.Store(true)
			}
			s.waitForLogin(ctx)
			continue
		}
		if waitingForLogin {
			waitingForLogin = false
			s.loginNeeded.Store(false)
			backoff = minBackoff
		}
		if prepErr != nil {
			s.cfg.Logger.Printf("tunnel: %s prepare failed: %v (retry in %s)", s.cfg.Runtime.Name(), prepErr, backoff)
			s.sleepCtx(ctx, backoff)
			backoff = nextBackoff(backoff, maxBackoff)
			continue
		}

		s.cfg.Logger.Printf("tunnel: starting %s subprocess (app=%s port=%d)", s.cfg.Runtime.Name(), info.AppName, info.LocalPort)
		cmd := s.cfg.Runtime.Command(ctx, info)
		cmd.Stdout = newPrefixedWriter(s.cfg.Logger, logPrefix)
		cmd.Stderr = newPrefixedWriter(s.cfg.Logger, logPrefix)
		// A wrapper script's child can hold the output pipes after it is killed.
		cmd.WaitDelay = 5 * time.Second
		tshwrap.HideWindow(cmd)

		if err := cmd.Start(); err != nil {
			s.cfg.Logger.Printf("tunnel: failed to start %s: %v (retry in %s)", s.cfg.Runtime.Name(), err, backoff)
			s.sleepCtx(ctx, backoff)
			backoff = nextBackoff(backoff, maxBackoff)
			continue
		}

		if s.job != nil {
			if err := s.job.assign(cmd); err != nil {
				s.cfg.Logger.Printf("tunnel: warning: could not assign %s to job: %v", s.cfg.Runtime.Name(), err)
			}
		}

		s.mu.Lock()
		s.proc = cmd
		s.mu.Unlock()

		// Waited for alongside the port, so a subprocess that exits or is
		// killed before it listens (a restart for a new login, say) is
		// restarted at once rather than after the 60s wait.
		var err error
		exited := make(chan struct{})
		go func() {
			err = cmd.Wait()
			close(exited)
		}()
		if waitPortListening(ctx, s.cfg.LocalPort, 60*time.Second, exited) {
			s.cfg.Logger.Printf("tunnel: 127.0.0.1:%d up", s.cfg.LocalPort)
			s.listening.Store(true)
			backoff = minBackoff
		} else {
			select {
			case <-exited:
			default:
				if ctx.Err() == nil {
					s.cfg.Logger.Printf("tunnel: 127.0.0.1:%d did not become reachable in 60s; killing subprocess", s.cfg.LocalPort)
				}
				_ = cmd.Process.Kill()
			}
		}

		<-exited
		s.listening.Store(false)
		s.mu.Lock()
		s.proc = nil
		s.mu.Unlock()

		if ctx.Err() != nil {
			return
		}
		s.cfg.Logger.Printf("tunnel: %s subprocess exited: %v (retry in %s)", s.cfg.Runtime.Name(), err, backoff)
		s.sleepCtx(ctx, backoff)
		backoff = nextBackoff(backoff, maxBackoff)
	}
}

func (s *Service) killSubprocess(reason string) {
	s.mu.Lock()
	proc := s.proc
	s.mu.Unlock()
	if proc == nil || proc.Process == nil {
		return
	}
	s.cfg.Logger.Printf("tunnel: killing %s subprocess (%s)", s.cfg.Runtime.Name(), reason)
	_ = proc.Process.Kill()
}

// --- health loop ---

// restartThreshold is how many consecutive health probe failures trigger
// a subprocess kill (the supervisor will restart it with backoff).
const restartThreshold = 6 // 6 × 10s = ~60s of sustained failure

func (s *Service) healthLoop(ctx context.Context) {
	const interval = 10 * time.Second
	t := time.NewTicker(interval)
	defer t.Stop()
	consecutiveFailures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := s.probeHealth(ctx); err != nil {
			consecutiveFailures++
			if consecutiveFailures%6 == 1 {
				s.cfg.Logger.Printf("tunnel(%s): health probe failed: %v (failures=%d)", s.cfg.AppName, err, consecutiveFailures)
			}
			s.mu.Lock()
			s.lastError = err
			s.mu.Unlock()
			if consecutiveFailures == restartThreshold {
				s.cfg.Logger.Printf("tunnel(%s): %d consecutive health failures — restarting subprocess", s.cfg.AppName, consecutiveFailures)
				s.killSubprocess("sustained health failure")
			}
		} else {
			if consecutiveFailures > 0 {
				s.cfg.Logger.Printf("tunnel(%s): health recovered after %d failures", s.cfg.AppName, consecutiveFailures)
			}
			consecutiveFailures = 0
			s.mu.Lock()
			s.lastOK = time.Now()
			s.lastError = nil
			s.mu.Unlock()
		}
	}
}

func (s *Service) probeHealth(ctx context.Context) error {
	for _, url := range s.cfg.HealthProbeURLs {
		if err := probeURL(ctx, url); err != nil {
			return err
		}
	}
	return nil
}

func probeURL(ctx context.Context, url string) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("health %d from %s", resp.StatusCode, url)
	}
	return nil
}

// --- health endpoint ---

// HealthHandler returns an http.Handler that reports this tunnel's
// health. Intended to be mounted by the local router so we don't need a
// separate listener.
func (s *Service) HealthHandler() http.Handler {
	return http.HandlerFunc(s.handleHealth)
}

func (s *Service) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	lastOK := s.lastOK
	lastErr := s.lastError
	s.mu.Unlock()

	if s.identity != nil {
		snap := s.identity.Snapshot()
		if snap.State == identity.StateExpired {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "identity expired — run `tsh login`\n")
			return
		}
	}
	if lastErr != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "unhealthy: %v (lastOK=%s)\n", lastErr, lastOK.Format(time.RFC3339))
		return
	}
	fmt.Fprintf(w, "ok (app=%s)\n", s.cfg.AppName)
}

// --- helpers ---

// waitPortListening reports whether port accepts a connection within
// timeout, giving up early when ctx ends or exited is closed.
func waitPortListening(ctx context.Context, port int, timeout time.Duration, exited <-chan struct{}) bool {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false
		}
		select {
		case <-exited:
			return false
		default:
		}
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

// loginPoll is how often a supervisor waiting for a tsh login checks
// again by itself. The identity watcher's recovery wakes it sooner; this
// covers a login the watcher can't see (it only reports transitions).
var loginPoll = 5 * time.Second

func (s *Service) waitForLogin(ctx context.Context) {
	t := time.NewTimer(loginPoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-s.loginBack:
	case <-t.C:
	}
}

func (s *Service) sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	n := cur * 2
	if n > max {
		return max
	}
	return n
}

type prefixedWriter struct {
	logger *log.Logger
	prefix string
	buf    []byte
}

func newPrefixedWriter(l *log.Logger, prefix string) *prefixedWriter {
	return &prefixedWriter{logger: l, prefix: prefix}
}

func (w *prefixedWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		nl := -1
		for i, x := range w.buf {
			if x == '\n' {
				nl = i
				break
			}
		}
		if nl < 0 {
			break
		}
		line := string(w.buf[:nl])
		w.buf = w.buf[nl+1:]
		w.logger.Printf("%s%s", w.prefix, line)
	}
	return len(p), nil
}
