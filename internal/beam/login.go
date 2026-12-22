package beam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/egress"
	"github.com/webvictim/prism/internal/tshwrap"
)

// unavailable answers a request no beam can be had for.
func (m *Manager) unavailable(mode string, cause error) (*egress.Target, error) {
	m.mu.Lock()
	first := !m.outage
	m.outage = true
	m.lastErr = cause.Error()
	m.mu.Unlock()
	noLogin := errors.Is(cause, tshwrap.ErrNoLogin)
	if mode == config.BeamPreferred {
		if first {
			m.cfg.Logger.Printf("beam: WARNING: no beam (%v) — inference goes through the tunnels and is NOT recorded under a beam", cause)
			if noLogin {
				m.cfg.Notify("Inference isn't being recorded in Beams: your Teleport login has expired. Run `prism login`.")
			} else {
				m.cfg.Notify("Inference isn't being recorded in Beams: no beam could be started. `prism doctor` explains.")
			}
		}
		return nil, nil
	}
	if first {
		m.cfg.Logger.Printf("beam: refusing inference until a beam can be started: %v", cause)
		if noLogin {
			m.cfg.Notify("Inference is paused: recording it in Beams needs your Teleport login. Open the link your agent shows, or run `prism login`.")
		} else {
			m.cfg.Notify("Inference is paused: no beam could be started to record it. `prism doctor` explains.")
		}
	}
	return nil, &egress.Refusal{Status: RefusalStatus(cause), Message: RefusalMessage(cause)}
}

// RefusalStatus is the HTTP status of a refused request, and what decides
// how an agent reacts. Measured with Claude Code: a 503 is retried, 11
// times over three minutes, before the message is shown at all; a 400 is
// shown at once. So a missing login, which only the user can fix, is a
// 400, and a beam that failed to start, which may well start on a retry
// (failures are remembered for retryFailedStart), is a 503.
func RefusalStatus(cause error) int {
	if errors.Is(cause, tshwrap.ErrNoLogin) {
		return http.StatusBadRequest
	}
	return http.StatusServiceUnavailable
}

// RefusalMessage is what an agent shows its user when required mode
// refuses a request. It is the only thing they may see, so it says what
// happened, why, and how to fix it. It never suggests sending inference
// unrecorded instead: recording is the policy, and prism stays compliant
// by default. (beam_mode off exists, for power users, in the docs.)
func RefusalMessage(cause error) string {
	const why = "prism sends inference only through a Teleport beam, so that the session is recorded in Beams"
	if errors.Is(cause, tshwrap.ErrNoLogin) {
		var need *LoginNeeded
		if errors.As(cause, &need) && need.Link != "" {
			return "prism: request not sent. " + why + ", and connecting to a beam needs your own Teleport login, which has expired. " +
				"Log in by opening " + need.Link + " within " + tshwrap.SSOLinkLife + " (or run `prism login` in a terminal), then retry; once it has expired, a retry brings a new one."
		}
		return "prism: request not sent. " + why + ", and connecting to a beam needs your own Teleport login, which has expired. " +
			"Run `prism login` in a terminal, then retry."
	}
	return "prism: request not sent. " + why + ", and none could be started: " + cause.Error() +
		". Retry in a moment; `prism doctor` explains if it persists."
}

// forwardWait bounds how long a request waits for its beam's forward to
// reconnect while there is a login to reconnect with.
const forwardWait = 20 * time.Second

// awaitForward makes sure s's forward is up before a request is sent down
// it. A forward outlives the login that opened it, but one that drops
// (sleep, a change of network) needs a login to reconnect. With one, the
// request waits for that, up to forwardWait, and is then sent whatever
// happened. Without one it can only fail, so the error is the missing
// login: a refusal carrying the login link tells the user what to do,
// where a connection error looks like the gateway being down.
func (m *Manager) awaitForward(ctx context.Context, s *session, mode string) error {
	if !s.conn.Up() {
		var err error
		if m.cfg.AutoLogin() {
			err = m.ensureLogin(ctx)
		} else if _, err = m.login(); err != nil && mode != config.BeamPreferred {
			err = m.loginLink(ctx)
		}
		if err != nil {
			m.mu.Lock()
			s.cutOff = true
			m.mu.Unlock()
			return err
		}
		deadline := time.NewTimer(forwardWait)
		defer deadline.Stop()
		for !s.conn.Up() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-deadline.C:
				return nil
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.cutOff {
		// The outage this beam's requests met is over; the next one is news.
		s.cutOff, m.outage, m.lastErr = false, false, ""
	}
	return nil
}

// autoLoginEvery bounds how often the daemon runs a login on its own.
const autoLoginEvery = 5 * time.Minute

// autoLoginTimeout bounds one: tsh's own SSO wait, which starts once it
// has opened the browser, plus linkWait for getting that far. Never less
// than tsh's: killing it early can land just as the user finishes.
const autoLoginTimeout = tshwrap.SSOCallbackTimeout + linkWait

// ensureLogin makes sure there's a login to start a beam with. With
// AutoLogin it runs one — a request waiting meanwhile — at most every
// autoLoginEvery, and a request arriving during one waits for it;
// otherwise a missing login is ErrNoLogin.
func (m *Manager) ensureLogin(ctx context.Context) error {
	if _, err := m.login(); err == nil {
		return nil
	} else if !m.cfg.AutoLogin() {
		return err
	}
	m.loginMu.Lock()
	if running := m.autoLogin; running != nil {
		m.loginMu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return ctx.Err()
		}
		return m.ensureLogin(ctx)
	}
	if !m.autoLoginAt.IsZero() && m.cfg.Now().Sub(m.autoLoginAt) < autoLoginEvery {
		m.loginMu.Unlock()
		return fmt.Errorf("%w (an automatic login was tried at %s; run `prism login`)",
			tshwrap.ErrNoLogin, m.autoLoginAt.Local().Format("15:04"))
	}
	running := make(chan struct{})
	m.autoLoginAt, m.autoLogin = m.cfg.Now(), running
	m.loginMu.Unlock()
	defer func() {
		m.loginMu.Lock()
		m.autoLogin = nil
		m.loginMu.Unlock()
		close(running)
	}()
	m.cfg.Logger.Printf("beam: no Teleport login; logging in (auto_login)")
	lctx, cancel := context.WithTimeout(ctx, autoLoginTimeout)
	defer cancel()
	err := m.cfg.Ops.LogIn(lctx, true, nil)
	m.loginMu.Lock()
	m.loginAt = time.Time{} // look again
	m.loginMu.Unlock()
	if err != nil {
		m.cfg.Logger.Printf("beam: automatic login failed: %v", err)
		return fmt.Errorf("%w (the automatic login failed: %v)", tshwrap.ErrNoLogin, err)
	}
	if _, err := m.login(); err != nil {
		return err
	}
	m.cfg.Logger.Printf("beam: logged in")
	return nil
}

// linkWait bounds how long a refused request waits for tsh to print its
// login link. A first login on a machine can download tsh's managed
// client tools before it gets that far.
const linkWait = 45 * time.Second

// linkLoginTTL bounds a link login. tsh itself gives up
// SSOCallbackTimeout after printing the link, which ends the login and
// clears m.pending, so the next request starts a new one with a new link;
// this only backstops a tsh that never prints one or never exits.
const linkLoginTTL = tshwrap.SSOCallbackTimeout + linkWait

// LoginNeeded is ErrNoLogin with the link that finishes a login the
// daemon has already started, when there is one.
type LoginNeeded struct{ Link string }

func (e *LoginNeeded) Error() string { return tshwrap.ErrNoLogin.Error() }
func (e *LoginNeeded) Unwrap() error { return tshwrap.ErrNoLogin }

// loginLink starts a link login if none is waiting, and returns a
// LoginNeeded carrying its link — or without one if tsh couldn't produce
// one in time.
func (m *Manager) loginLink(ctx context.Context) error {
	return &LoginNeeded{Link: m.LoginLink(ctx)}
}

// LoginForRequest is the login a request starts when it needs one and
// there is none: with auto_login, a browser login that the request waits
// for (ensureLogin), nil once it's done; otherwise the shared link login,
// as a *LoginNeeded carrying its link. tsh mode's stopped tunnels use it,
// so they log in exactly as a beam does.
func (m *Manager) LoginForRequest(ctx context.Context) error {
	if m.cfg.AutoLogin() {
		return m.ensureLogin(ctx)
	}
	return m.loginLink(ctx)
}

// LoginLink starts a link login if none is waiting, and returns its link,
// or "" if tsh couldn't produce one in time. Every caller shares the one
// login: required mode's refusals here, and tsh mode's stopped tunnels
// (tunnel.SessionWatch), so a request in any beam_mode starts at most one.
func (m *Manager) LoginLink(ctx context.Context) string {
	m.loginMu.Lock()
	p := m.pending
	if p == nil {
		p = &pendingLogin{ready: make(chan struct{}), done: make(chan struct{})}
		m.pending = p
		go m.runLinkLogin(p)
	}
	m.loginMu.Unlock()
	select {
	case <-p.ready:
	case <-p.done:
	case <-ctx.Done():
	case <-time.After(linkWait):
	}
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	return p.link
}

func (m *Manager) runLinkLogin(p *pendingLogin) {
	ctx, cancel := context.WithTimeout(context.Background(), linkLoginTTL)
	defer cancel()
	m.cfg.Logger.Printf("beam: no Teleport login; waiting up to %s for one through its link", linkLoginTTL)
	var once sync.Once
	err := m.cfg.Ops.LogIn(ctx, false, func(link string) {
		once.Do(func() {
			m.loginMu.Lock()
			p.link = link
			m.loginMu.Unlock()
			close(p.ready)
		})
	})
	m.loginMu.Lock()
	if m.pending == p {
		m.pending = nil
	}
	m.loginAt = time.Time{} // look again
	m.loginMu.Unlock()
	close(p.done)
	if err != nil {
		m.cfg.Logger.Printf("beam: the login link went unused or failed: %v", err)
		return
	}
	m.cfg.Logger.Printf("beam: logged in through the link; the next request starts a beam")
}

// login is Ops.Login, cached briefly: Acquire asks on every request that
// finds no beam.
func (m *Manager) login() (time.Time, error) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	now := m.cfg.Now()
	if !m.loginAt.IsZero() && now.Sub(m.loginAt) < loginCacheFor && now.After(m.loginAt) {
		return m.loginUntil, m.loginErr
	}
	m.loginUntil, m.loginErr = m.cfg.Ops.Login()
	if m.loginErr == nil && !m.loginUntil.After(now) {
		m.loginErr = tshwrap.ErrNoLogin
	}
	m.loginAt = now
	return m.loginUntil, m.loginErr
}
