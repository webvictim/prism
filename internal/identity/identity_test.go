package identity

import (
	"context"
	"fmt"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/tshwrap"
)

// TestWatcherTransitions exercises the full Healthy → Expired → Healthy
// cycle that the real daemon will see when a user runs `tsh logout` and
// later `tsh login`. Uses a stubbed StatusFn so the test doesn't shell
// out to tsh.
func TestWatcherTransitions(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		current  *tshwrap.Status
		callErr  error
		expired  atomic.Int64
		restored atomic.Int64
	)
	setStatus := func(s *tshwrap.Status, err error) {
		mu.Lock()
		current = s
		callErr = err
		mu.Unlock()
	}
	getStatus := func() (*tshwrap.Status, error) {
		mu.Lock()
		defer mu.Unlock()
		return current, callErr
	}

	// Start healthy.
	setStatus(&tshwrap.Status{
		Username:   "alice",
		Cluster:    "example",
		ValidUntil: time.Now().Add(1 * time.Hour),
	}, nil)

	w := New(Config{
		Logger:          log.New(io.Discard, "", 0),
		HealthyInterval: 30 * time.Millisecond,
		ExpiredInterval: 30 * time.Millisecond,
		StatusFn:        getStatus,
		OnExpired:       func() { expired.Add(1) },
		OnRecovered:     func() { restored.Add(1) },
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	if err := waitFor(func() bool { return w.Snapshot().State == StateHealthy }, time.Second); err != nil {
		t.Fatalf("initial poll never produced healthy state: %v", err)
	}

	// Simulate `tsh logout`: tshwrap.StatusJSON returns &Status{} (zero
	// ValidUntil) with no error. The watcher should classify that as
	// Expired and fire OnExpired once.
	setStatus(&tshwrap.Status{}, nil)
	if err := waitFor(func() bool { return w.Snapshot().State == StateExpired }, time.Second); err != nil {
		t.Fatalf("watcher did not detect logged-out state: %v (snap=%+v)", err, w.Snapshot())
	}
	// The snapshot changes before the callback runs, so wait for the count.
	if err := waitFor(func() bool { return expired.Load() == 1 }, time.Second); err != nil {
		t.Fatalf("OnExpired fired %d times, want 1", expired.Load())
	}

	// Simulate `tsh login`: a future ValidUntil. OnRecovered must fire
	// exactly once, even across multiple subsequent polls.
	setStatus(&tshwrap.Status{
		Username:   "alice",
		Cluster:    "example",
		ValidUntil: time.Now().Add(1 * time.Hour),
	}, nil)
	if err := waitFor(func() bool { return w.Snapshot().State == StateHealthy }, time.Second); err != nil {
		t.Fatalf("watcher did not detect re-login: %v (snap=%+v)", err, w.Snapshot())
	}
	if err := waitFor(func() bool { return restored.Load() == 1 }, time.Second); err != nil {
		t.Fatalf("OnRecovered fired %d times, want 1", restored.Load())
	}

	// Stay healthy across additional polls — no spurious callbacks.
	time.Sleep(200 * time.Millisecond)
	if got := expired.Load(); got != 1 {
		t.Fatalf("OnExpired re-fired during healthy stretch: %d", got)
	}
	if got := restored.Load(); got != 1 {
		t.Fatalf("OnRecovered re-fired during healthy stretch: %d", got)
	}
}

// TestWatcherStatusErrorIsNotATransition guards against the regression
// where a transient `tsh status` failure (binary missing, profile
// unreadable) would spuriously fire OnExpired and trigger a cascade of
// pointless rotation attempts.
func TestWatcherStatusErrorIsNotATransition(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		current  *tshwrap.Status
		callErr  error
		expired  atomic.Int64
		restored atomic.Int64
	)
	setStatus := func(s *tshwrap.Status, err error) {
		mu.Lock()
		current, callErr = s, err
		mu.Unlock()
	}
	getStatus := func() (*tshwrap.Status, error) {
		mu.Lock()
		defer mu.Unlock()
		return current, callErr
	}

	setStatus(&tshwrap.Status{
		ValidUntil: time.Now().Add(1 * time.Hour),
	}, nil)

	w := New(Config{
		Logger:          log.New(io.Discard, "", 0),
		HealthyInterval: 20 * time.Millisecond,
		ExpiredInterval: 20 * time.Millisecond,
		StatusFn:        getStatus,
		OnExpired:       func() { expired.Add(1) },
		OnRecovered:     func() { restored.Add(1) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	if err := waitFor(func() bool { return w.Snapshot().State == StateHealthy }, time.Second); err != nil {
		t.Fatalf("never healthy: %v", err)
	}

	// Inject a transient tsh failure (StateError). Should not call
	// OnExpired — we don't know whether the session is actually gone.
	setStatus(nil, fmt.Errorf("simulated tsh binary error"))
	if err := waitFor(func() bool { return w.Snapshot().State == StateError }, time.Second); err != nil {
		t.Fatalf("never reached error state: %v", err)
	}
	if got := expired.Load(); got != 0 {
		t.Fatalf("OnExpired fired during transient error: %d", got)
	}
	if got := restored.Load(); got != 0 {
		t.Fatalf("OnRecovered fired during transient error: %d", got)
	}
}

// Expired, then one failed `tsh status`, then a fresh login: the tunnel
// must still be restarted onto the new login, and a second expired poll
// after a failed one is not a second expiry.
func TestWatcherTransitionsAcrossAFailedPoll(t *testing.T) {
	expired := &tshwrap.Status{}
	healthy := &tshwrap.Status{ValidUntil: time.Now().Add(time.Hour)}
	var polls []*tshwrap.Status
	var expiredCalls, recovered int
	w := New(Config{
		Logger: log.New(io.Discard, "", 0),
		StatusFn: func() (*tshwrap.Status, error) {
			s := polls[0]
			polls = polls[1:]
			if s == nil {
				return nil, fmt.Errorf("simulated tsh failure")
			}
			return s, nil
		},
		OnExpired:   func() { expiredCalls++ },
		OnRecovered: func() { recovered++ },
	})
	polls = []*tshwrap.Status{expired, nil, expired, nil, healthy}
	for range len(polls) {
		w.poll()
	}
	if expiredCalls != 1 || recovered != 1 {
		t.Fatalf("expired -> error -> expired -> error -> healthy fired OnExpired %d times and OnRecovered %d times, want 1 and 1",
			expiredCalls, recovered)
	}
}

// waitFor polls cond every 5ms until it returns true or timeout elapses.
func waitFor(cond func() bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("condition never became true within %s", timeout)
}

// A healthy login is checked again just after it expires, not up to a
// whole healthy interval later: until then the tunnels keep running on it,
// and `tsh proxy app` past its login opens an SSO login at the next request.
func TestNextPollStopsAtTheLoginsExpiry(t *testing.T) {
	cfg := Config{HealthyInterval: 30 * time.Second, ExpiredInterval: 5 * time.Second}
	now := time.Now()
	cases := []struct {
		name string
		snap Snapshot
		want time.Duration
	}{
		{"expired", Snapshot{State: StateExpired, ValidUntil: now.Add(-time.Hour)}, 5 * time.Second},
		{"healthy, far from expiry", Snapshot{State: StateHealthy, ValidUntil: now.Add(time.Hour)}, 30 * time.Second},
		{"healthy, expiring in 10s", Snapshot{State: StateHealthy, ValidUntil: now.Add(10 * time.Second)}, 11 * time.Second},
		{"healthy, already past", Snapshot{State: StateHealthy, ValidUntil: now.Add(-time.Minute)}, 0},
		{"healthy, no expiry known", Snapshot{State: StateHealthy}, 30 * time.Second},
		{"error", Snapshot{State: StateError, ValidUntil: now.Add(time.Second)}, 30 * time.Second},
	}
	for _, c := range cases {
		if got := nextPoll(c.snap, cfg, now); got != c.want {
			t.Errorf("%s: next poll in %s, want %s", c.name, got, c.want)
		}
	}
}
