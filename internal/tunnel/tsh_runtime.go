package tunnel

import (
	"context"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sync/atomic"

	"github.com/webvictim/prism/internal/tshwrap"
)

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

// Prepare runs `tsh app login` when the certificate is marked stale. It
// never fails the start: with no live login it waits (an app login would
// start an SSO login from the daemon), and a failed app login leaves the
// certificate already there, which may still work, marked stale for the
// next start to try again.
func (r *tshRuntime) Prepare(ctx context.Context, info AppInfo) error {
	if !r.stale.Load() {
		return nil
	}
	if !r.liveLogin() {
		r.logger.Printf("tunnel: not logging in to the %s app again: no live tsh login", info.AppName)
		return nil
	}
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
