package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/logfile"
	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
	"github.com/webvictim/prism/internal/tshwrap"
)

// `prism doctor` is written to be pasted. Someone whose prism has
// stopped working usually cannot say which part broke — the symptoms of
// an expired login, a tbot that never joined, a stale service
// definition and a cluster app that has gone away are all "it doesn't
// work" — and whoever helps them has no access to the machine. So this
// prints one self-contained report: what prism is, what it is pointed
// at, and a line per check with the fix on it.
//
// Rules it follows, because the output goes to other people:
//
//   - every check is read-only, and nothing here repairs anything;
//   - the registration secret and the contents of requests never
//     appear, only whether a secret is present;
//   - a check that cannot run says so rather than guessing, since a
//     wrong "ok" is worse than a "couldn't tell".

type checkStatus int

const (
	statusOK checkStatus = iota
	statusWarn
	statusFail
	statusInfo
)

func (s checkStatus) label() string {
	switch s {
	case statusOK:
		return "[ ok ]"
	case statusWarn:
		return "[warn]"
	case statusFail:
		return "[FAIL]"
	default:
		return "[    ]"
	}
}

type check struct {
	Name   string
	Status checkStatus
	Detail string
	// Fix is the one command or action that addresses this line.
	Fix string
}

// report accumulates checks so the verdict can count them.
type report struct {
	checks []check
	out    io.Writer
}

func (r *report) add(c check) {
	r.checks = append(r.checks, c)
	fmt.Fprintf(r.out, "%s %-18s %s\n", c.Status.label(), c.Name, c.Detail)
	if c.Fix != "" {
		fmt.Fprintf(r.out, "       → %s\n", c.Fix)
	}
}

func (r *report) ok(name, detail string) { r.add(check{Name: name, Status: statusOK, Detail: detail}) }
func (r *report) info(name, detail string) {
	r.add(check{Name: name, Status: statusInfo, Detail: detail})
}
func (r *report) warn(name, detail, fix string) {
	r.add(check{Name: name, Status: statusWarn, Detail: detail, Fix: fix})
}
func (r *report) fail(name, detail, fix string) {
	r.add(check{Name: name, Status: statusFail, Detail: detail, Fix: fix})
}

// suggestsReset reports whether a failed check's own fix is a reset.
func (r *report) suggestsReset() bool {
	return slices.ContainsFunc(r.checks, func(c check) bool {
		return c.Status == statusFail && strings.Contains(c.Fix, "prism tbot reset")
	})
}

func (r *report) count(s checkStatus) int {
	n := 0
	for _, c := range r.checks {
		if c.Status == s {
			n++
		}
	}
	return n
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	noRequest := fs.Bool("no-request", false, "skip the live request through the router")
	model := fs.String("model", "", "Anthropic model for the live request (default: anthropic_test_model, else the cluster's list, else "+defaultAnthropicTestModel+")")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	out := os.Stdout
	r := &report{out: out}

	hostname, _ := os.Hostname()
	cfg, cfgErr := config.Load()
	if cfg == nil {
		cfg = &config.Config{}
	}
	s, _ := state.Load()

	fmt.Fprintln(out, "prism doctor")
	fmt.Fprintln(out, strings.Repeat("─", 60))
	self, _ := os.Executable()
	fmt.Fprintf(out, "prism %s · %s/%s · host %s · %s\n", version, runtime.GOOS, runtime.GOARCH,
		hostname, time.Now().Format(time.RFC3339))
	fmt.Fprintf(out, "binary %s\n", self)
	// Shortened on purpose: the report is written to be pasted to
	// somebody else, and all anyone needs from a machine id is whether
	// two of them differ.
	if id, err := machineid.Current(); err == nil {
		fmt.Fprintf(out, "machine %s\n", oneLine(truncate(id, 12)))
	}
	logs := "journalctl --user -u prism"
	if !logsInJournal() {
		logDir, _ := state.DaemonLogDir()
		logs = logfile.LatestPath(logDir)
	}
	fmt.Fprintf(out, "logs %s\n\n", logs)

	if cfgErr != nil {
		r.fail("config", fmt.Sprintf("could not read prism's config: %v", cfgErr),
			"check ~/.config/prism/config.json is valid JSON")
	}

	identity := cfg.Identity
	if s != nil && s.IdentitySource != "" {
		identity = s.Identity()
	}
	if identity == "" {
		identity = state.IdentitySourceTSH
	}
	// Without a live tsh login, tsh mode's tunnels are stopped, and a beam
	// can't be started in any mode. The checks that need one are skipped
	// rather than run to fail: they can't pass, and the inference probe
	// would start a login in the daemon, which doctor mustn't do.
	_, loggedIn := loginUsable()
	tunnelsNeedLogin := identity == state.IdentitySourceTSH && !loggedIn
	inferenceNeedsLogin := !loggedIn && (identity == state.IdentitySourceTSH || cfg.Beam() == config.BeamRequired)

	checkBrewFormulas(r, self)
	checkService(r)
	checkDaemon(r, s, tunnelsNeedLogin)
	r.info("identity mode", identity)

	switch identity {
	case state.IdentitySourceTbot:
		dir := tbotDirFor(cfg, s)
		checkTbot(r, dir, s)
		checkTbotProcesses(r, dir, s)
	default:
		checkTsh(r, cfg.Proxy)
	}
	// Both modes list the cluster's models with tsh.
	checkTshVersion(r, cfg.Proxy)
	checkBeam(r, cfg, tunnelsNeedLogin)
	checkQuota(r, cfg, time.Now())
	breakerOpen := checkBreaker(r)

	switch {
	case *noRequest:
	case inferenceNeedsLogin:
		r.info("inference", skippedNoLogin)
	case breakerOpen:
		r.info("inference", "skipped: the circuit breaker is open, so prism would answer the probe itself")
	default:
		checkGateway(r, s, cmp.Or(*model, anthropicProbeModel(cfg)))
	}

	fmt.Fprintln(out, strings.Repeat("─", 60))
	failed, warned := r.count(statusFail), r.count(statusWarn)
	switch {
	case failed == 0 && warned == 0:
		fmt.Fprintln(out, "prism doctor: everything checks out.")
		return nil
	case failed == 0:
		fmt.Fprintf(out, "prism doctor: %d warning(s), nothing broken.\n", warned)
		return nil
	}
	fmt.Fprintf(out, "prism doctor: %d check(s) failed, %d warning(s).\n", failed, warned)
	if r.suggestsReset() {
		fmt.Fprintln(out, "`prism tbot reset` rebuilds this machine's identity from scratch and checks it")
		fmt.Fprintln(out, "works. It deletes the old one, so try the other fixes above first.")
	}
	return fmt.Errorf("%d check(s) failed — see the report above", failed)
}

// checkBreaker reports the circuit breaker (internal/breaker), and
// whether it is open. A daemon that isn't running, or predates the
// breaker, has nothing to report: checkDaemon covers the first.
func checkBreaker(r *report) (open bool) {
	st, err := breakerRequest(http.MethodGet, "")
	switch {
	case err != nil:
		return false
	case st.Open:
		r.fail("circuit breaker", breakerLine(st),
			"fix what the gateway refuses (the last refusal names it; a prism upgrade or a client setting may be the cure), then `prism breaker reset`")
		return true
	case st.Limit < 0:
		r.info("circuit breaker", breakerLine(st))
	default:
		r.ok("circuit breaker", breakerLine(st))
	}
	return false
}

// checkService covers the service definition, including the staleness
// the repair in service_path.go acts on: doctor reports, never repairs.
func checkService(r *report) {
	if !isServiceManaged() {
		r.info("service", "not installed (prism runs as a background process)")
		return
	}
	detail := serviceManagedLabel()
	if serviceIsActive() {
		detail += ", loaded"
	} else {
		detail += ", NOT loaded"
	}
	if st := serviceStale(); st.stale() {
		fix := "`prism up` repairs it, or `prism install` rewrites it now"
		if st.Breaks {
			r.fail("service", detail+" — "+st.Reason, fix)
		} else {
			r.warn("service", detail+" — "+st.Reason, fix)
		}
		return
	}
	if !serviceIsActive() {
		r.warn("service", detail, "run `prism up`")
		return
	}
	r.ok("service", detail)
}

// skippedNoLogin is the line for a check that needs a live tsh login,
// which the tsh login line above already reports missing.
const skippedNoLogin = "not checked: needs a live Teleport login (see tsh login)"

// checkDaemon checks the router answers. noLogin says tsh mode has no
// login, so its tunnels are stopped on purpose and an unhealthy reply is
// expected rather than a fault of its own.
func checkDaemon(r *report, s *state.State, noLogin bool) {
	if s == nil {
		r.fail("daemon", "no session recorded", "run `prism up`")
		return
	}
	detail := fmt.Sprintf("router 127.0.0.1:%d", s.LocalPort)
	if s.DaemonPID != 0 {
		detail += fmt.Sprintf(", pid %d", s.DaemonPID)
		if !daemonAlive(s.DaemonPID) {
			detail += " (not running)"
		}
	}
	if !portResponds(s.LocalPort) {
		r.fail("daemon", detail+" — nothing is listening", "run `prism up` (or `prism down && prism up`)")
		return
	}
	daemonVersion, err := routerHealth(s.LocalPort)
	// Ahead of health: an old daemon is often why it's unhealthy.
	checkDaemonVersion(r, daemonVersion, version, isServiceManaged())
	switch {
	case err != nil && noLogin:
		r.info("daemon", detail+", running; its tunnels are stopped until you log in")
	case err != nil:
		r.fail("daemon", detail+" — "+err.Error(), "check `prism logs`")
	default:
		r.ok("daemon", detail+", health ok")
	}
}

// checkDaemonVersion warns when the running daemon isn't the version of
// this binary, typically after an upgrade the daemon hasn't restarted
// into yet. A daemon reporting no version predates the header.
func checkDaemonVersion(r *report, daemon, self string, serviceManaged bool) {
	if daemon == self {
		return
	}
	running := "an older prism that doesn't report its version"
	if daemon != "" {
		running = "prism " + daemon
	}
	detail := fmt.Sprintf("the daemon runs %s, but this binary is %s", running, self)
	if serviceManaged {
		detail += "; the service restarts into it once nothing is going through prism"
	}
	r.warn("daemon version", detail, "`prism down && prism up` restarts it now")
}

func checkTsh(r *report, proxy string) {
	// tsh is already aimed at prism's cluster (see applyConfigEnv), so
	// this reports the login prism would actually use, not whichever
	// one the shell is on.
	// `prism login` is `tsh login` to this cluster, for as long as the
	// cluster allows: the one login command prism tells anyone to run.
	login := "run `prism login`"
	st, err := tshwrap.StatusJSON()
	switch {
	case err != nil:
		r.fail("tsh login", err.Error(), login)
	case !st.LoggedIn():
		// Not the same as expired: StatusJSON reports "nobody is
		// logged in" as a zero Status, whose zero expiry would
		// otherwise read as "expired at 0001-01-01".
		r.fail("tsh login", "not logged in"+forCluster(proxy), login)
	case st.IsExpired():
		r.fail("tsh login", fmt.Sprintf("expired at %s", st.ValidUntil.Local().Format(time.RFC3339)), login)
	default:
		r.ok("tsh login", fmt.Sprintf("%s on %s, %s left", st.Username, st.Cluster,
			time.Until(st.ValidUntil).Round(time.Minute)))
	}
}

func forCluster(proxy string) string {
	if proxy == "" {
		return ""
	}
	return " to " + proxy
}

// checkTbot is the reason this command exists: every way a Machine ID
// setup can be broken, named, in the order that makes the next one
// meaningful.
// tbotDirFor is the directory prism would use right now: the running
// session's, else the configured one.
func tbotDirFor(cfg *config.Config, s *state.State) string {
	if s != nil && s.TbotDir != "" {
		return s.TbotDir
	}
	if cfg != nil {
		return cfg.TbotDir
	}
	return ""
}

func checkTbot(r *report, dir string, s *state.State) {
	if _, err := tshwrap.LookPathStrict("tbot"); err != nil {
		r.fail("tbot binary", "not on PATH", "install Teleport: `brew install teleport`")
	}

	if dir == "" {
		r.fail("tbot dir", "identity is tbot but tbot.dir is not set",
			"run `prism tbot reset` to set this machine up from scratch")
		return
	}
	if problems := tbot.Validate(dir); len(problems) > 0 {
		r.fail("tbot dir", dir+" is incomplete: "+strings.Join(problems, "; "),
			"run `prism tbot reset`")
		return
	}
	r.ok("tbot dir", dir)

	sidecar, err := tbot.LoadSidecar(dir)
	if err != nil {
		r.fail("tbot config", err.Error(), "run `prism tbot reset`")
		return
	}

	// The clone check. Deliberately before anything that talks to the
	// cluster: if this fails, every later failure is explained by it.
	current, idErr := machineid.Current()
	switch {
	case idErr != nil:
		r.info("machine binding", "cannot read this machine's id: "+idErr.Error())
	case sidecar.MachineID == "":
		r.info("machine binding", "not recorded yet (recorded on the next prism start)")
	default:
		if err := tbot.CheckMachine(dir, current); err != nil {
			r.fail("machine binding", "this identity was issued to a different machine",
				"run `prism tbot reset` — this machine needs its own bot")
		} else {
			r.ok("machine binding", "issued to this machine")
		}
	}

	// The bot's label is what stops a reset on another machine with the
	// same short hostname deleting this machine's bot. Bots made before
	// prism labelled them have none; doctor can't ask the cluster, so it
	// goes by what the sidecar records. Skipped for a copied identity,
	// which fails above, and where this machine's id can't be read.
	if idErr == nil && current != "" && (sidecar.MachineID == "" || sidecar.MachineID == current) &&
		sidecar.BotLabel != tbot.MachineHash(current) {
		bot := sidecar.BotName
		if bot == "" {
			bot = "this machine's bot"
		} else {
			bot = "bot/" + bot
		}
		r.warn("bot label", bot+" isn't labelled with this machine, so a `prism tbot reset` on another machine with the same short hostname could delete it",
			"run `prism tbot label` once (it needs a tsh login with rights to update bots, and changes nothing else); "+
				"if the bot is labelled already, that just records it, and `prism tbot label --mark-done` records it without asking the cluster")
	}

	// Names follow the hostname unless they were chosen by hand, so one
	// that doesn't match means that, or that the machine was renamed (a
	// copied directory fails above). It works either way, and there is
	// nothing to fix: the hostname's name may be another machine's, which
	// is why reset and bootstrap tell people to choose their own.
	if local := tbot.LocalNames(); sidecar.BotName != "" && sidecar.BotName != local.Bot {
		r.ok("bot name", fmt.Sprintf("%s (this hostname's would be %s; either works)", sidecar.BotName, local.Bot))
	} else {
		r.ok("bot name", sidecar.BotName)
	}
	// A reset takes its names from the hostname unless told, so on such a
	// machine the command has to spell them out. A copied identity is the
	// exception: its names belong to the machine it came from.
	reset := "prism tbot reset"
	if idErr == nil && sidecar.MachineID == current {
		reset = resetCommand(tbot.Names{Bot: sidecar.BotName, Role: sidecar.RoleName, Token: sidecar.TokenName})
	}

	if sidecar.RegistrationSecret == "" {
		r.fail("join secret", "not set", "run `"+reset+"`")
	} else {
		r.ok("join secret", "set")
	}

	// Reachability of the proxy, separately from anything tbot does
	// with it: a Beams cluster that has been torn down looks exactly
	// like a broken bot from inside prism.
	proxyDown := false
	if sidecar.ProxyServer == "" {
		r.fail("proxy", "no proxy recorded", "run `"+reset+" --proxy <host:port>`")
	} else if err := dialProxy(sidecar.ProxyServer); err != nil {
		proxyDown = true
		r.fail("proxy", sidecar.ProxyServer+" is not reachable: "+err.Error(),
			"check the cluster still exists and you are on the right network")
	} else {
		r.ok("proxy", sidecar.ProxyServer+" reachable")
	}

	// state.json outlives a reboot or a crash, still naming the ports.
	running := s != nil && portResponds(s.LocalPort)
	diagPort := 0
	if running {
		diagPort = s.TbotDiagPort
	}
	checkTbotVersion(r, sidecar.ProxyServer, diagPort)

	// tbot's own view of itself. The body of a non-ready /readyz is the
	// single most useful line in this whole report when a tunnel won't
	// come up, so it is printed verbatim.
	if s == nil || s.TbotDiagPort == 0 {
		r.info("tbot health", "no diag endpoint (prism not running in tbot mode right now)")
		return
	}
	if !running {
		r.info("tbot health", "not checked: prism isn't running (see daemon)")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := tbot.ProbeDiag(ctx, s.TbotDiagPort)
	switch {
	case !h.Reachable:
		// Worth saying, because a doctor run moments after `prism up`
		// catches tbot before it has bound anything.
		r.fail("tbot health", fmt.Sprintf("diag port 127.0.0.1:%d is not answering (%v)", s.TbotDiagPort, h.Err),
			"if prism only just started, re-run in a few seconds; otherwise check `prism logs`, then `"+reset+"`")
		reportLastTbotError(r)
	case !h.Live:
		r.fail("tbot health", "tbot is running but not live", "check `prism logs`")
		reportLastTbotError(r)
	case !h.Ready && proxyDown:
		r.fail("tbot health", "tunnel not ready: "+oneLine(h.ReadyBody),
			"tbot can't join while the proxy is unreachable (see proxy): fix that first")
	case !h.Ready:
		r.fail("tbot health", "tunnel not ready: "+oneLine(h.ReadyBody),
			"usually a join failure — `"+reset+"` rebuilds the identity")
		reportLastTbotError(r)
	case h.Degraded:
		r.warn("tbot health", "tunnel ready but degraded: "+oneLine(h.DegradedReason),
			"credentials may expire — watch `prism logs`")
	default:
		r.ok("tbot health", "live and ready")
	}
}

// reportLastTbotError adds the most recent error tbot wrote to the
// daemon log. The diag endpoint only ever says "initializing", so this
// is where the actual reason lives — "could not lookup signer for
// public key …" for a missing bound keypair, for instance. It is the
// line a remote helper most wants to see, and without it the report
// says only that the tunnel isn't ready.
//
// Only tbot's own error lines are quoted, never the surrounding
// request log.
func reportLastTbotError(r *report) {
	var msg string
	if logsInJournal() {
		// Bounded like doctor's other probes: a stuck journald mustn't hang it.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, _ := exec.CommandContext(ctx, "journalctl", "--user", "-u", "prism", "-n", "2000", "--no-pager", "-o", "cat").Output()
		cancel()
		msg = lastTbotErrorIn(string(out))
	} else if logDir, err := state.DaemonLogDir(); err == nil {
		msg = lastTbotError(logfile.LatestPath(logDir))
	}
	if msg != "" {
		r.info("last tbot error", msg)
	}
}

// logsInJournal is true when the daemon logs to systemd's journal rather
// than the log directory, whose newest file is then left over from before
// the service was installed (orion's was four months old). Same test as
// `prism status`.
func logsInJournal() bool {
	return isServiceManaged() && serviceManagedLabel() == "systemd-managed"
}

func lastTbotError(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	// The tail is enough, and a daemon log can be large.
	const window = 64 << 10
	if fi.Size() > window {
		if _, err := f.Seek(-window, io.SeekEnd); err != nil {
			return ""
		}
	}
	body, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return lastTbotErrorIn(string(body))
}

// lastTbotErrorIn is lastTbotError for log text already read.
func lastTbotErrorIn(body string) string {
	best := ""
	for line := range strings.SplitSeq(body, "\n") {
		if !strings.Contains(line, "tbot:") {
			continue
		}
		if strings.Contains(line, "Original Error:") || strings.Contains(line, "ERRO") {
			best = line
		}
	}
	if best == "" {
		return ""
	}
	// Keep the message, drop prism's timestamp and tbot's own prefixes.
	if _, after, found := strings.Cut(best, "Original Error: "); found {
		best = after
	} else if _, after, found := strings.Cut(best, "tbot: "); found {
		best = after
	}
	return oneLine(best)
}

// checkTbotProcesses counts the tbot processes running against
// prism's own tbot.yaml.
//
// Parentage is not the test, even though the stray case is a daemon
// that was SIGKILL'd and left tbot reparented to PID 1: a
// service-managed daemon's pid isn't recorded anywhere, and a machine
// may legitimately run other tbots from other configs (a
// configuration-management one, say) which are none of prism's
// business. The config path is what identifies prism's.
func checkTbotProcesses(r *report, dir string, s *state.State) {
	if runtime.GOOS == "windows" || dir == "" {
		return
	}
	procs, err := tbotProcesses()
	if err != nil {
		r.info("tbot process", "not checked: couldn't list processes ("+err.Error()+")")
		return
	}
	wanted := tbot.TbotYAMLPath(dir)
	var mine, others []string
	for pid, cmdline := range procs {
		if isPrismTbot(cmdline, wanted) {
			mine = append(mine, strconv.Itoa(pid))
			continue
		}
		others = append(others, strconv.Itoa(pid))
	}
	sort.Strings(mine)
	sort.Strings(others)

	running := s != nil && portResponds(s.LocalPort)
	switch {
	case len(mine) > 1:
		// Two tbots sharing one storage directory renew the same bound
		// keypair against each other, which is the same hazard as a
		// cloned machine.
		r.fail("tbot process", "more than one tbot is running on prism's config: pid "+strings.Join(mine, ", "),
			"`prism down && prism up` — the daemon stops leftovers before starting its own")
	case len(mine) == 1 && !running:
		r.warn("tbot process", "pid "+mine[0]+" is still running but prism is not — it keeps holding the tunnel port and renewing",
			"`prism up` stops it before starting its own")
	case len(mine) == 1:
		r.ok("tbot process", "pid "+mine[0])
	case running:
		r.fail("tbot process", "none running on prism's config", "check `prism logs`, then `prism down && prism up`")
	default:
		r.info("tbot process", "none running")
	}
	if len(others) > 0 {
		// Running tbot for other things alongside prism is normal and
		// fine. It is listed because it explains a lot when someone is
		// debugging renewals remotely, and as an info line it counts
		// towards neither the warnings nor the failures.
		r.info("other tbots", "pid "+strings.Join(others, ", ")+" — another tbot config, nothing to do with prism")
	}
}

// checkGateway is the end-to-end answer: one small request through the
// router. Everything else can pass while this fails (an app that has
// been removed from the cluster, a gateway with no credit), and that
// distinction is what a user cannot make on their own.
//
// A gateway that refuses the probe's model gets a warning, not a
// failure: the request reached it, so nothing on this machine is broken,
// but no inference ran either, and the fix is a config key, not a repair.
func checkGateway(r *report, s *state.State, model string) {
	if s == nil || !portResponds(s.LocalPort) {
		r.info("inference", "not checked (prism is not running)")
		return
	}
	served, err := probeInference(s.LocalPort, model, 60*time.Second)
	var refused *modelRefusedError
	if errors.As(err, &refused) {
		r.warn("inference", "reached the gateway, but it "+refused.reason()+", so no request was completed",
			"`prism config set anthropic_test_model <id>` names one it does (`--model <id>` for one run)")
		return
	}
	if errors.Is(err, errInvalidAppSession) {
		r.fail("inference", err.Error()+": the cluster no longer accepts the app certificate prism's tunnel holds, although your login may be fine",
			"the daemon logs in to the app again when it sees this, so run `prism doctor` again in a few seconds; if it still fails, `prism down && prism up` does it")
		return
	}
	if err != nil {
		r.fail("inference", err.Error(), "the lines above usually say why; `prism logs` has the request")
		return
	}
	r.ok("inference", "the gateway answered as "+served)
}

// errInvalidAppSession is Teleport refusing the tunnel's app certificate
// because the app session it names has ended (tunnel.SessionWatch). The
// daemon renews it, but doctor may run before that has happened.
var errInvalidAppSession = errors.New("the cluster answered 403: invalid session")

// modelRefusedError is the gateway turning away the model a request
// named, or the lack of one. Teleport's LLM proxy checks the name against
// the cluster's model list after the router, the tunnel and app access
// have all let the request through, so a refusal proves the identity
// works — just not inference. It is the gateway's configuration: waiting
// doesn't change it, and naming a model it serves does.
type modelRefusedError struct {
	Model string // as sent; empty when none was named
}

func (e *modelRefusedError) Error() string { return "the gateway " + e.reason() }

// reason is the refusal with no subject, for a sentence that has one.
func (e *modelRefusedError) reason() string {
	if e.Model == "" {
		return "has no default model, so it can't be left to choose one"
	}
	return "doesn't serve " + e.Model
}

// modelRefusedRe is Teleport's own refusal, which quotes the name with
// Go's %q: `requested model "some-model" is not supported`, or
// `requested model "" is not supported` for an omitted one on a gateway
// with no fallback to send it to.
var modelRefusedRe = regexp.MustCompile(`^requested model ("(?:[^"\\]|\\.)*") is not supported$`)

// gatewayRefusedModel reports whether a reply is the gateway refusing a
// model by name, and which.
func gatewayRefusedModel(status int, body []byte) (*modelRefusedError, bool) {
	if status != http.StatusBadRequest {
		return nil, false
	}
	var reply struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &reply) != nil {
		return nil, false
	}
	m := modelRefusedRe.FindStringSubmatch(reply.Error.Message)
	if m == nil {
		return nil, false
	}
	model, err := strconv.Unquote(m[1])
	if err != nil {
		return nil, false
	}
	return &modelRefusedError{Model: model}, true
}

// probeInference sends one short request through the router and returns
// the model the gateway says served it. A model the gateway won't take —
// including none, on a gateway with no fallback — is a *modelRefusedError.
func probeInference(port int, model string, timeout time.Duration) (string, error) {
	req := map[string]any{
		"max_tokens": 16,
		"messages":   []map[string]string{{"role": "user", "content": "say ok"}},
	}
	if model != "" {
		req["model"] = model
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/v1/messages", port)
	hreq, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("anthropic-version", "2023-06-01")
	setProbeHeaders(hreq, "doctor")

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(hreq)
	if err != nil {
		return "", fmt.Errorf("the request never completed: %w", err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if refused, ok := gatewayRefusedModel(resp.StatusCode, reply); ok {
		return "", refused
	}
	if resp.StatusCode == http.StatusForbidden && strings.TrimSpace(string(reply)) == "invalid session" {
		return "", errInvalidAppSession
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the gateway answered %d: %s", resp.StatusCode, oneLine(string(reply)))
	}
	served := modelFromReply(reply)
	if served == "" {
		served = "an unnamed model"
	}
	return served, nil
}

// waitForInference retries the probe until the gateway answers or the
// budget runs out, returning the last failure.
//
// tbot joins the cluster and binds the tunnel a few seconds *after* the
// router starts listening, so the first request after a restart
// routinely comes back 502. Waiting through that is right where the
// point is to end up working — `prism tbot reset` — and wrong in
// `prism doctor`, which reports the state it finds.
//
// A refused model returns at once: it is the gateway's configuration,
// not a tunnel still coming up, so no amount of waiting changes it.
func waitForInference(port int, model string, budget time.Duration) (string, error) {
	deadline := time.Now().Add(budget)
	for attempt := 1; ; attempt++ {
		served, err := probeInference(port, model, time.Minute)
		var refused *modelRefusedError
		if err == nil || errors.As(err, &refused) {
			return served, err
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%w (after %d attempts over %s)", err, attempt, budget)
		}
		time.Sleep(2 * time.Second)
	}
}

// routerHealth asks the router for its health. daemonVersion is what the
// daemon reports, whatever its health, and empty when it reports none.
func routerHealth(port int) (daemonVersion string, err error) {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/_prism/health", port))
	if err != nil {
		return "", fmt.Errorf("health check failed: %w", err)
	}
	defer resp.Body.Close()
	daemonVersion = resp.Header.Get(router.VersionHeader)
	if resp.StatusCode/100 != 2 {
		return daemonVersion, fmt.Errorf("health check answered %d", resp.StatusCode)
	}
	return daemonVersion, nil
}

func dialProxy(addr string) error {
	c, err := net.DialTimeout("tcp", withDefaultPort(addr), 5*time.Second)
	if err != nil {
		return err
	}
	return c.Close()
}

// tbotProcesses maps the pid of every running tbot to its command
// line. `pgrep -x` finds them (the full-command form differs between
// macOS and Linux, so it is avoided), and one `ps` reads the command
// lines back.
func tbotProcesses() (map[int]string, error) {
	out, err := exec.Command("pgrep", "-x", "tbot").Output()
	if err != nil {
		// Exit 1 means nothing matched. Anything else, such as a Linux
		// image with no pgrep, isn't "no tbots running".
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("pgrep: %w", err)
	}
	var pids []string
	for field := range strings.FieldsSeq(string(out)) {
		if _, err := strconv.Atoi(field); err == nil {
			pids = append(pids, field)
		}
	}
	if len(pids) == 0 {
		return nil, nil
	}
	out, err = exec.Command("ps", "-ww", "-o", "pid=,command=", "-p", strings.Join(pids, ",")).Output()
	if err != nil {
		return nil, err
	}
	procs := make(map[int]string, len(pids))
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		field, rest, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		pid, err := strconv.Atoi(field)
		if err != nil {
			continue
		}
		procs[pid] = rest
	}
	return procs, nil
}

// truncate shortens s to n characters, marking that it did.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// oneLine flattens a message for a single report line, keeping it short
// enough to read in a pasted transcript.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// checkBeam reports whether inference is being recorded in Beams, and
// whether the agents know how to put that recording in a PR. Only
// required mode can fail: there, no beam means no inference at all.
func checkBeam(r *report, cfg *config.Config, noLogin bool) {
	mode := cfg.Beam()
	_, loggedIn := loginUsable()
	if noLogin && mode != config.BeamOff {
		// tsh mode: nothing goes out at all without the login, recorded or
		// not, so the mode's own consequence adds nothing.
		r.info("beam", "mode "+mode+"; "+skippedNoLogin)
		checkBeamSkill(r)
		return
	}
	b, _, err := beamRequest(http.MethodGet, "", 3*time.Second)
	var st beam.Status
	switch {
	case err != nil:
		r.info("beam", fmt.Sprintf("mode %s; status unavailable (%v)", mode, err))
	case json.Unmarshal(b, &st) != nil:
		r.info("beam", "mode "+mode+"; unreadable status from the daemon")
	case st.Active && st.Beam != nil:
		r.ok("beam", fmt.Sprintf("inference is recorded in %s (mode %s), expires %s",
			st.Beam.Alias, mode, st.Beam.Expires.Local().Format(time.Kitchen)))
	case mode == config.BeamOff:
		r.info("beam", "mode off: inference isn't recorded in Beams (`prism setup beams` records every session)")
	case !loggedIn && !cfg.AutoLogin && mode == config.BeamRequired:
		r.fail("beam", "mode required, and no Teleport login to start a beam with: inference is refused until there is one",
			"`prism login`")
	case !loggedIn && !cfg.AutoLogin:
		r.warn("beam", "mode preferred, and no Teleport login to start a beam with: inference is sent unrecorded", "`prism login`")
	case st.LastError != "":
		r.warn("beam", fmt.Sprintf("mode %s, no beam in use: %s", mode, st.LastError),
			"`prism beam start` shows the error as it happens")
	default:
		r.ok("beam", "mode "+mode+"; no beam in use yet — the next request starts one")
	}
	checkBeamSkill(r)
}

func checkBeamSkill(r *report) {
	if missing := skillInstalled(); len(missing) > 0 {
		r.info("beam skill", "not installed in "+strings.Join(missing, ", ")+
			" — `prism setup skill` teaches agents to link Beams recordings in PRs")
	} else {
		r.ok("beam skill", "installed for Claude Code, Codex, OpenCode and Pi")
	}
}
