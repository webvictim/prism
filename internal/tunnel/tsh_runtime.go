package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sync"
	"sync/atomic"

	"github.com/webvictim/prism/internal/tshwrap"
)

// errNoLiveLogin is Prepare's refusal to start `tsh proxy app` with no
// live tsh login. It would start an SSO login of its own, in the user's
// browser, with nobody having asked: seen on apollo (2026-12-16), once
// from a tunnel left running past the login's expiry and once from a
// restart. The supervisor waits for the login instead (Service.Serve).
var errNoLiveLogin = errors.New("no live tsh login")

// appLoginMu runs the tunnels' `tsh app login`s one at a time. A new
// login marks both tunnels stale at once, and two tsh processes then
// rewrite the same profile together; the second tunnel on apollo
// (2026-12-16) asked for a browser login straight after its app login.
var appLoginMu sync.Mutex

// tshRuntime is the default Runtime: spawns `tsh proxy app <name> --port <localport>`.
// Identity is the user's interactive tsh login, which the supervisor's
// identity watcher tracks so the subprocess can be kicked when the user
// re-logs-in after expiry.
//
// `tsh proxy app` presents the app certificate `tsh app login` left on
// disk, and that certificate names an app session on the cluster. Once
// the session has ended, every request is refused with a 403 "invalid
// session" while the login itself looks fine, and restarting `tsh proxy
// app` changes nothing: it picks up the same certificate. So a restart
// for a new login, or for that refusal, first runs `tsh app login` again
// (stale), which `prism up` otherwise does only once.
type tshRuntime struct {
	logger *log.Logger
	stale  atomic.Bool

	// liveLogin and appLogin are tshwrap's, replaced in tests.
	liveLogin func() bool
	appLogin  func(ctx context.Context, app string) error
}

// newTshRuntime returns the default Runtime used when Config.Runtime is nil.
func newTshRuntime(logger *log.Logger) Runtime {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &tshRuntime{
		logger: logger,
		liveLogin: func() bool {
			st, err := tshwrap.StatusJSON()
			return err == nil && st.LoggedIn() && !st.IsExpired()
		},
		appLogin: tshwrap.AppLoginQuiet,
	}
}

// MarkStale has the next start log in to the app again first.
func (r *tshRuntime) MarkStale() { r.stale.Store(true) }

// Prepare refuses the start with errNoLiveLogin when there is no live tsh
// login, since `tsh proxy app` would then start an SSO login itself, and
// so would `tsh app login`. With one, it runs `tsh app login` when the
// certificate is marked stale. A failed app login doesn't fail the start:
// the certificate already there may still work, and it stays marked stale
// for the next start to try again.
func (r *tshRuntime) Prepare(ctx context.Context, info AppInfo) error {
	if !r.liveLogin() {
		// The login that ends this wait may leave the app session behind
		// the certificate on disk ended, as any new login can.
		r.stale.Store(true)
		return errNoLiveLogin
	}
	if !r.stale.Load() {
		return nil
	}
	appLoginMu.Lock()
	defer appLoginMu.Unlock()
	r.logger.Printf("tunnel: logging in to the %s app again (tsh app login)", info.AppName)
	if err := r.appLogin(ctx, info.AppName); err != nil {
		r.logger.Printf("tunnel: tsh app login %s failed: %v; starting with the certificate already there", info.AppName, err)
		return nil
	}
	r.stale.Store(false)
	return nil
}

func (*tshRuntime) Command(ctx context.Context, info AppInfo) *exec.Cmd {
	bin, err := tshwrap.LookPathStrict("tsh")
	if err != nil {
		bin = "tsh"
	}
	// Named cluster, not whichever profile the user's shell is on: see
	// tshwrap.SetProxy.
	args := tshwrap.Args("proxy", "app", info.AppName, "--port", fmt.Sprint(info.LocalPort))
	return exec.CommandContext(ctx, bin, args...)
}

func (*tshRuntime) Name() string { return "tsh" }

func (*tshRuntime) WatchTshIdentity() bool { return true }
