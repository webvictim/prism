package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/breaker"
	"github.com/webvictim/prism/internal/capture"
	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/egress"
	"github.com/webvictim/prism/internal/logfile"
	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/mitm"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/scrub"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
	"github.com/webvictim/prism/internal/tshwrap"
	"github.com/webvictim/prism/internal/tunnel"
	usagepkg "github.com/webvictim/prism/internal/usage"
)

func cmdDaemon(_ []string) error {
	s, err := state.Load()
	if err != nil {
		return fmt.Errorf("daemon: load state: %w", err)
	}
	if s == nil {
		// Exit 0, so neither systemd nor launchd keeps starting it again.
		fmt.Fprintln(os.Stderr, "prism: daemon: no state file — was prism up run?")
		return nil
	}

	logFlags := log.LstdFlags
	// A shell under any user unit (tmux, a terminal) passes JOURNAL_STREAM on.
	if os.Getenv("JOURNAL_STREAM") != "" && supervisedByServiceManager() {
		logFlags = 0
		logger := log.New(os.Stderr, "", logFlags)
		return runDaemon(s, logger)
	}

	logDir, err := state.DaemonLogDir()
	if err != nil {
		return fmt.Errorf("daemon: log dir: %w", err)
	}
	lw, err := logfile.Open(logDir)
	if err != nil {
		return fmt.Errorf("daemon: open log: %w", err)
	}
	defer lw.Close()

	logger := log.New(lw, "", logFlags)
	return runDaemon(s, logger)
}

func runDaemon(s *state.State, logger *log.Logger) error {
	logger.Printf("daemon starting (identity=%s): router=127.0.0.1:%d anthropic=127.0.0.1:%d openai=127.0.0.1:%d",
		s.Identity(), s.LocalPort, s.AnthropicPort, s.OpenAIPort)

	usageDir, err := usagepkg.Dir()
	if err != nil {
		logger.Printf("warning: usage tracking disabled: %v", err)
	}
	var uw *usagepkg.Writer
	if usageDir != "" {
		uw, err = usagepkg.NewWriter(usageDir)
		if err != nil {
			logger.Printf("warning: usage tracking disabled: %v", err)
		} else {
			defer uw.Close()
		}
	}

	proxy := daemonProxy()

	// Every upstream request — router, chat/completions shim, forward
	// proxy — goes through one switch, so that a beam, when there is
	// one, carries all of it (see internal/egress and internal/beam).
	// Requests for the tunnels themselves go through the shared transport,
	// which keeps enough idle connections for several agents at once.
	// The watch spots the tunnels' app certificate going stale (tsh mode
	// sets what it does about it).
	sessions := &tunnel.SessionWatch{Base: router.TunnelTransport}
	egressSwitch := egress.NewSwitch(sessions)

	// Build the forward-proxy handler if enabled. The variable is a
	// plain http.Handler so a disabled forward proxy stays a true nil
	// interface — assigning a nil *mitm.Handler would make router.New
	// mount a proxy branch that panics on use.
	var proxyHandler http.Handler
	// Fail closed: without the config, beam_mode would read as off and a
	// machine set to record would send its inference unrecorded.
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	liveCfg := liveBeamConfig(cfg, logger)

	// Over the switch, so it sees every upstream request by any route: it
	// stops inference once the gateway has refused enough of it to cost
	// real quota (internal/breaker).
	guard := &breaker.Breaker{
		Base:  egressSwitch,
		Limit: func() int64 { return liveCfg().CircuitBreakerTokens },
		OnOpen: func(st breaker.State) {
			logger.Printf("breaker: open: %s", st.Reason())
			desktopNotify(logger, fmt.Sprintf("prism stopped sending inference: the gateway refused %d requests in %s (last: %s). Run `prism breaker reset` once fixed.",
				st.Refused, breaker.Window, st.LastError))
		},
	}
	if cfg != nil && cfg.ClaudeForwardProxyMode {
		configDir, err := config.Dir()
		if err != nil {
			return fmt.Errorf("daemon: config dir: %w", err)
		}
		if _, err := mitm.EnsureCA(configDir); err != nil {
			return fmt.Errorf("daemon: ensure CA: %w", err)
		}
		ca, caKey, err := mitm.LoadCA(configDir)
		if err != nil {
			return fmt.Errorf("daemon: load CA: %w", err)
		}
		proxyHandler = &mitm.Handler{
			CA:            ca,
			CAKey:         caKey,
			AnthropicPort: s.AnthropicPort,
			Transport:     guard,
			Logger:        logger,
			Debug:         s.Debug,
			UsageWriter:   uw,
			Proxy:         proxy,
		}
		logger.Printf("daemon: forward-proxy mode enabled (MITM for api.anthropic.com)")
	}

	// Config-supplied strip lists: the no-release escape hatch for a new
	// client field or tool the gateway rejects. router_allowed_hosts is
	// the same for a way of reaching the router it doesn't know.
	if cfg != nil {
		router.SetAllowedHosts(cfg.RouterAllowedHosts)
		scrub.SetExtra(scrub.Extra{
			AnthropicFields:    cfg.AnthropicStripFields,
			AnthropicToolTypes: cfg.AnthropicStripToolTypes,
			OpenAIFields:       cfg.OpenAIStripFields,
			OpenAIToolTypes:    cfg.OpenAIStripToolTypes,
			AnthropicMaxEffort: cfg.AnthropicMaxEffort,
		})
		switch v := cfg.AnthropicMaxEffort; {
		case v == "":
		case slices.Contains(scrub.EffortLevels, v):
			logger.Printf("daemon: anthropic_max_effort=%s", v)
		default:
			// Only `prism config set` checks the value; a hand edit would
			// otherwise read as a cap in force.
			logger.Printf("daemon: ignoring anthropic_max_effort=%q (use one of %s)", v, strings.Join(scrub.EffortLevels, ", "))
		}
		for _, l := range []struct {
			key  string
			vals []string
		}{
			{"anthropic_strip_fields", cfg.AnthropicStripFields},
			{"anthropic_strip_tool_types", cfg.AnthropicStripToolTypes},
			{"openai_strip_fields", cfg.OpenAIStripFields},
			{"openai_strip_tool_types", cfg.OpenAIStripToolTypes},
			{"router_allowed_hosts", cfg.RouterAllowedHosts},
		} {
			if len(l.vals) > 0 {
				logger.Printf("daemon: %s=%v", l.key, l.vals)
			}
		}
	}

	// Enabled unless the config turns it off; see
	// config.ChatCompletionsShimEnabled.
	chatShim := cfg.ChatCompletionsShimEnabled()
	if !chatShim {
		logger.Printf("daemon: chat/completions shim disabled — relaying /v1/chat/completions unchanged")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), forwardedSignals()...)
	defer cancel()
	// Restarts into an upgraded binary under the service manager; see
	// binary_watch.go. stop ends this daemon with errBinaryReplaced where
	// the restart is an exit (launchd).
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Busy is the higher of two counts: the router's and forward proxy's
	// handlers (capture.InFlight), and the Switch's, which also covers a
	// request waiting for its beam to start and a stream until its body
	// closes, and is what restartIfOutdated waits on (Status.Busy).
	busy := func() int64 { return max(capture.InFlight.Load(), egressSwitch.InFlight()) }
	go watchOwnBinary(ctx, logger, supervisedByServiceManager(), busy, func() error { return restartForUpgrade(stop) })

	// Keeps the cluster's model list cached, so launches never wait on it.
	go runModelsRefresher(ctx, logger)
	// And the tenant's token quota, for prism usage / status / statusline.
	go runQuotaRefresher(ctx, logger)

	beams, err := beam.New(beam.Config{
		Switch:              egressSwitch,
		Logger:              logger,
		AnthropicTunnelPort: s.AnthropicPort,
		OpenAITunnelPort:    s.OpenAIPort,
		Proxy:               proxy,
		Mode:                func() string { return liveCfg().Beam() },
		AutoLogin:           func() bool { return liveCfg().AutoLogin },
		Ops:                 beam.NewTshOps(logger, func() []string { return liveCfg().BeamRoles }),
		Scope:               func() string { return cmp.Or(liveCfg().BeamScope, beam.ScopeSession) },
		Max:                 func() int { return liveCfg().BeamMax },
		Notify:              func(msg string) { desktopNotify(logger, msg) },
		RotateBefore:        beamRotateOverride(logger),
		Version:             version,
	})
	if err != nil {
		return fmt.Errorf("daemon: beams: %w", err)
	}
	logger.Printf("daemon: beam_mode=%s — %s", cfg.Beam(), beamModeMeaning(cfg.Beam()))
	// With no beam in use, a request asks the Manager for one.
	egressSwitch.SetProvider(beams)
	beamsDone := make(chan struct{})
	go func() {
		beams.Run(ctx)
		close(beamsDone)
	}()
	// Run closes the forwards when ctx ends; wait for that so no tsh ssh
	// outlives the daemon. Cancel first: a tunnel mode that returns an
	// error does so with ctx still live.
	defer func() {
		cancel()
		<-beamsDone
	}()

	d := daemonDeps{egress: guard, breaker: guard, beams: beams.Handler(), sessions: sessions, login: beams.LoginForRequest}

	// In tbot mode, a single tbot process manages both tunnels via
	// multi-service yaml. In tsh mode, we run two tsh proxy app subprocesses.
	if s.Identity() == state.IdentitySourceTbot {
		err = runTbotDaemon(ctx, s, logger, uw, proxy, proxyHandler, chatShim, d)
	} else {
		err = runTshDaemon(ctx, s, logger, uw, proxy, proxyHandler, chatShim, d)
	}
	if err == nil && errors.Is(context.Cause(ctx), errBinaryReplaced) {
		// Non-zero, so KeepAlive.SuccessfulExit=false starts it again.
		return errBinaryReplaced
	}
	return err
}

// tunnelStartWait bounds how long a request that finished a login itself
// (auto_login) waits for its tunnel: `tsh app login` and `tsh proxy app`.
const tunnelStartWait = 45 * time.Second

// daemonDeps are what both identity modes hand the router unchanged.
type daemonDeps struct {
	egress   http.RoundTripper
	breaker  *breaker.Breaker
	beams    http.Handler
	sessions *tunnel.SessionWatch
	// login is the login a request for a tunnel stopped for want of one
	// starts: beam.Manager.LoginForRequest.
	login func(context.Context) error
}

func runTshDaemon(ctx context.Context, s *state.State, logger *log.Logger, uw *usagepkg.Writer, proxy string, proxyHandler http.Handler, chatShim bool, d daemonDeps) error {
	// Anthropic tunnel — also exposes the health endpoint we hang off the router.
	anthropicSvc, err := tunnel.New(tunnel.Config{
		AppName:   router.AnthropicAppName,
		LocalPort: s.AnthropicPort,
		Logger:    logger,
	})
	if err != nil {
		return fmt.Errorf("anthropic tunnel: %w", err)
	}

	openaiSvc, err := tunnel.New(tunnel.Config{
		AppName:   router.OpenAIAppName,
		LocalPort: s.OpenAIPort,
		Logger:    logger,
	})
	if err != nil {
		return fmt.Errorf("openai tunnel: %w", err)
	}

	// Teleport refusing a tunnel's app certificate ("invalid session")
	// means its app session has ended; a new `tsh app login` is the cure.
	d.sessions.OnInvalid(func(port int) {
		switch port {
		case s.AnthropicPort:
			anthropicSvc.RefreshCredentials("the cluster answered \"invalid session\"")
		case s.OpenAIPort:
			openaiSvc.RefreshCredentials("the cluster answered \"invalid session\"")
		}
	})
	// A tunnel stopped for want of a tsh login gets a request a reply that
	// says so and how to log in, not "connection refused". tsh mode only:
	// tbot has no login for the user to renew.
	// The request starts a login, the one the beam manager runs for
	// required mode, so every mode shares it and none starts two. Its link
	// goes in the reply (tsh opens no browser), or with auto_login the
	// browser opens and the request waits for the login and the tunnel.
	d.sessions.OnStopped(func(ctx context.Context, port int) error {
		var svc *tunnel.Service
		switch port {
		case s.AnthropicPort:
			svc = anthropicSvc
		case s.OpenAIPort:
			svc = openaiSvc
		default:
			return nil
		}
		if !svc.LoginNeeded() {
			return nil
		}
		if d.login == nil {
			return tunnel.ErrLoginNeeded
		}
		err := d.login(ctx)
		var need *beam.LoginNeeded
		switch {
		case err == nil:
			if svc.AwaitStart(ctx, tunnelStartWait) {
				return nil
			}
			return fmt.Errorf("prism: logged in, but the tunnel didn't start within %s; retry in a moment (`prism doctor` explains if it persists)", tunnelStartWait)
		case errors.As(err, &need):
			return tunnel.LoginNeededWith(need.Link)
		default:
			logger.Printf("tunnel: login for a request: %v", err)
			return tunnel.ErrLoginNeeded
		}
	})

	// Local HTTP router with scrubbing — also serves /_prism/health.
	rtr, err := router.New(router.Config{
		ListenPort:    s.LocalPort,
		AnthropicPort: s.AnthropicPort,
		OpenAIPort:    s.OpenAIPort,
		Logger:        logger,
		Debug:         s.Debug,
		HealthHandler: anthropicSvc.HealthHandler(),
		Version:       version,
		ProxyHandler:  proxyHandler,
		UsageWriter:   uw,
		Proxy:         proxy,

		ChatCompletionsShim: chatShim,
		Egress:              d.egress,
		BeamHandler:         d.beams,
		Breaker:             d.breaker,
	})
	if err != nil {
		return fmt.Errorf("router: %w", err)
	}
	// Bound before any tunnel starts: the port is what stops a second daemon.
	ln, err := rtr.Listen()
	if err != nil {
		return fmt.Errorf("router: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	var tunnels sync.WaitGroup
	tunnels.Go(func() { _ = anthropicSvc.Serve(ctx) })
	tunnels.Go(func() { _ = openaiSvc.Serve(ctx) })
	errCh := make(chan error, 1)
	go func() { errCh <- rtr.Serve(ctx, ln) }()

	select {
	case <-ctx.Done():
	case err = <-errCh:
	}
	// The daemon must not exit while a tsh it started is still running.
	cancel()
	tunnels.Wait()
	return err
}

func runTbotDaemon(ctx context.Context, s *state.State, logger *log.Logger, uw *usagepkg.Writer, proxy string, proxyHandler http.Handler, chatShim bool, d daemonDeps) error {
	if s.TbotDir == "" {
		return fmt.Errorf("daemon: tbot mode but TbotDir is empty")
	}
	sidecar, err := tbot.LoadSidecar(s.TbotDir)
	if err != nil {
		return fmt.Errorf("daemon: load tbot sidecar: %w", err)
	}

	// Refuse to spawn tbot against an identity issued to another
	// machine. This is the backstop that matters: a cloned Mac starts
	// the daemon from its LaunchAgent at first login, before anyone
	// runs a prism command, and two machines renewing one bound
	// keypair can lock the bot out from under the original. Refusing is
	// the whole intervention — the daemon never touches storage/.
	current, idErr := machineid.Current()
	if idErr != nil {
		logger.Printf("tbot: could not read this machine's id (%v); skipping the clone check", idErr)
	}
	if err := tbot.CheckMachine(s.TbotDir, current); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}

	// And refuse to run alongside a tbot an earlier daemon left on this
	// identity, for the same reason one machine level down: two renewers
	// get the bot locked. See tbot_orphans.go.
	if err := stopOrphanedTbots(s.TbotDir, logger); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}

	// tbot manages both tunnels in a single process. We use the
	// anthropic port as the "primary" for the tunnel.Service supervisor.
	runtime := &tbot.Runtime{
		Dir:        s.TbotDir,
		LocalPort:  s.AnthropicPort,
		OpenAIPort: s.OpenAIPort,
		DiagPort:   s.TbotDiagPort,
		Sidecar:    sidecar,
		Logger:     logger,
	}

	tbotSvc, err := tunnel.New(tunnel.Config{
		AppName:         router.AnthropicAppName,
		LocalPort:       s.AnthropicPort,
		Logger:          logger,
		Runtime:         runtime,
		HealthProbeURLs: tbotHealthProbeURLs(s.TbotDiagPort, s.OpenAIPort),
	})
	if err != nil {
		return fmt.Errorf("tbot tunnel: %w", err)
	}

	rtr, err := router.New(router.Config{
		ListenPort:    s.LocalPort,
		AnthropicPort: s.AnthropicPort,
		OpenAIPort:    s.OpenAIPort,
		Logger:        logger,
		Debug:         s.Debug,
		HealthHandler: tbotSvc.HealthHandler(),
		Version:       version,
		ProxyHandler:  proxyHandler,
		UsageWriter:   uw,
		Proxy:         proxy,

		ChatCompletionsShim: chatShim,
		Egress:              d.egress,
		BeamHandler:         d.beams,
		Breaker:             d.breaker,
	})
	if err != nil {
		return fmt.Errorf("router: %w", err)
	}
	// Bound before tbot starts: the port is what stops a second daemon,
	// and two tbots on one identity get its join token locked.
	ln, err := rtr.Listen()
	if err != nil {
		return fmt.Errorf("router: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	var tunnels sync.WaitGroup
	tunnels.Go(func() { _ = tbotSvc.Serve(ctx) })
	errCh := make(chan error, 1)
	go func() { errCh <- rtr.Serve(ctx, ln) }()

	select {
	case <-ctx.Done():
	case err = <-errCh:
	}
	// The daemon must not exit while its tbot is still running: `prism
	// tbot reset` deletes tbot's storage as soon as `prism down` returns.
	cancel()
	tunnels.Wait()
	return err
}

// tbotHealthProbeURLs are the readiness endpoints of the tunnel services
// alone. tbot's overall /readyz goes unhealthy when any service does, and
// a restart is the wrong answer to anything but a tunnel that's down: it
// takes the tunnels with it, and SIGKILLing tbot mid-renewal is itself a
// way to get the bot locked. The identity output in particular is
// none of the health loop's business.
func tbotHealthProbeURLs(diagPort, openaiPort int) []string {
	if diagPort <= 0 {
		return nil
	}
	base := fmt.Sprintf("http://127.0.0.1:%d/readyz/", diagPort)
	urls := []string{base + tbot.AppTunnelServiceName}
	if openaiPort > 0 {
		urls = append(urls, base+tbot.OpenAITunnelServiceName)
	}
	return urls
}

// daemonProxy is the cluster this daemon serves: the configured proxy,
// which applyConfigEnv has already aimed every tsh call at. Only with none
// configured does an inherited TELEPORT_PROXY count. The other way round,
// a shell still exporting another cluster's TELEPORT_PROXY — easily left
// over from working on it — labelled this daemon's usage records, beams
// and recording links with a cluster they never touched, while every
// request went to the configured one.
func daemonProxy() string {
	if p := tshwrap.Proxy(); p != "" {
		return p
	}
	return os.Getenv("TELEPORT_PROXY")
}

// beamRotateOverride reads PRISM_BEAM_ROTATE_BEFORE, a test hook that moves
// a beam's rollover earlier, so a soak test can see one inside a tsh login
// shorter than a beam's 11 hours. Unset (the normal case) means the default.
// liveBeamConfig returns the config as it is now, re-reading the file at
// most every few seconds, so the beam settings (beam_mode,
// auto_login, beam_roles) apply to a running daemon. A config that
// can't be read keeps the last one.
func liveBeamConfig(initial *config.Config, logger *log.Logger) func() *config.Config {
	var (
		mu   sync.Mutex
		cur  = cmp.Or(initial, &config.Config{})
		read = time.Now()
	)
	return func() *config.Config {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(read) < 3*time.Second {
			return cur
		}
		read = time.Now()
		next, err := config.Load()
		if err != nil || next == nil {
			return cur
		}
		if next.Beam() != cur.Beam() {
			logger.Printf("daemon: beam_mode is now %s — %s", next.Beam(), beamModeMeaning(next.Beam()))
		}
		if next.AutoLogin != cur.AutoLogin {
			logger.Printf("daemon: auto_login is now %v", next.AutoLogin)
		}
		if !slices.Equal(next.BeamRoles, cur.BeamRoles) {
			logger.Printf("daemon: beam_roles is now %v (for beams started from now on)", next.BeamRoles)
		}
		cur = next
		return cur
	}
}

func beamRotateOverride(logger *log.Logger) time.Duration {
	v := os.Getenv("PRISM_BEAM_ROTATE_BEFORE")
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		logger.Printf("daemon: ignoring PRISM_BEAM_ROTATE_BEFORE=%q: not a positive duration", v)
		return 0
	}
	logger.Printf("daemon: TEST OVERRIDE: beams are replaced %s before they expire (PRISM_BEAM_ROTATE_BEFORE)", d)
	return d
}
