package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
	"github.com/webvictim/prism/internal/tshwrap"
)

// cmdMove implements `prism move <cluster>`: the one command that moves a
// machine to another cluster. It always ends on the user's own tsh login,
// since prism's bot belongs to the old cluster.
//
// The company's central Beams tenant (centralCluster) is the exception
// for recording: policy there requires every AI session to be recorded,
// and nobody can create a bot, so a move there also switches on beam_mode
// required and clears beam_roles. A move to any other cluster, such as a
// tenant of one's own, keeps this machine's recording settings as they
// are.
//
// Nothing changes until the new cluster has been proven: the user logged
// in there, it serves the LLM apps, the login can use Beams and (unless
// --no-test) one request went through a test beam. A failure before that
// point leaves the machine exactly as it was. After it, the config is
// backed up, switched, and the daemon restarted on the same port.
//
// Left alone on purpose: prism's bot on the old cluster and the local tbot
// directory, so that moving back is only a matter of restoring the backup.
func cmdMove(args []string) error {
	fs := flag.NewFlagSet("move", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "print the plan and change nothing")
	yes := fs.Bool("yes", false, "don't ask before switching (needed without a terminal)")
	noTest := fs.Bool("no-test", false, "skip the test beam (about 30 seconds) before switching")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `prism move <cluster> [--dry-run] [--yes] [--no-test]

Moves this machine to another Teleport cluster: logs you in to the
cluster, checks it serves the LLM apps and, when sessions are recorded,
that you can use Beams and that inference works through a test beam, then
switches prism to it (your own login) and restarts the daemon on the same
port. Nothing changes if a check fails.

Moving to the company's central Beams tenant also switches on recording
every session (beam_mode required), as policy there requires. Any other
cluster keeps this machine's beam_mode and beam_roles.

  prism move my-tenant.beams.sh

Flags:
`)
		fs.PrintDefaults()
	}
	if wantsHelp(args) { // `prism move help` would otherwise name a cluster "help"
		fs.Usage()
		return nil
	}
	target, err := parseMoveArgs(fs, args)
	if err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	s, _ := state.Load()
	plan := newMovePlan(cfg, s, target)
	if plan.noop() {
		if plan.Central() {
			fmt.Fprintf(os.Stderr, "prism move: this machine is already on %s with your own login, recording every session in Beams. Nothing to do.\n", target)
		} else {
			fmt.Fprintf(os.Stderr, "prism move: this machine is already on %s. Nothing to do.\n", target)
		}
		return nil
	}
	fmt.Fprint(os.Stderr, plan.render())
	if *dryRun {
		fmt.Fprintln(os.Stderr, "prism move: --dry-run, nothing was changed.")
		return nil
	}
	if !*yes {
		if err := confirmMove(os.Stdin, os.Stderr, isTerminal(os.Stdin)); err != nil {
			return err
		}
	}

	step := func(n int, format string, a ...any) {
		fmt.Fprintf(os.Stderr, "prism: [%d/%d] %s\n", n, moveSteps, fmt.Sprintf(format, a...))
	}
	fail := func(n int, err error) error {
		return fmt.Errorf("[%d/%d] %w\nprism move: nothing was changed; this machine is still on %s", n, moveSteps, err, plan.from())
	}

	// Every tsh call from here on is aimed at the new cluster.
	tshwrap.SetProxy(target)

	// 1. A login there: prism's bot, if any, is the old cluster's, beams
	// belong to a person, and the central tenant offers no bot.
	if _, ok := loginUsable(); !ok {
		if !isTerminal(os.Stdin) {
			return fail(1, fmt.Errorf("no Teleport login for %s: run `tsh login --proxy=%s`, then this again", target, target))
		}
		fmt.Fprintf(os.Stderr, "prism: logging you in to %s…\n", target)
		if err := tshLogin(tshwrap.LoginTTLMinutes, nil); err != nil {
			return fail(1, err)
		}
	}
	step(1, "Teleport login %s", describeLogin())

	// 2. The LLM apps, with the models they serve.
	apps, err := tshwrap.AppsList()
	if err != nil {
		return fail(2, fmt.Errorf("list the apps on %s: %w", target, err))
	}
	served := servedModels(apps)
	if err := checkMoveApps(apps, served); err != nil {
		return fail(2, fmt.Errorf("%s: %w", target, err))
	}
	step(2, "%s serves %s", target, describeServed(served))

	// 3. Beams, as the login that will start them. Only when the machine
	// will record: a move that keeps recording off needs no Beams there.
	recording := plan.ToMode != config.BeamOff
	if recording {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err = tshwrap.BeamsList(ctx)
		cancel()
		if err != nil {
			return fail(3, fmt.Errorf("can't use Beams on %s: %w\nprism: an account needs a Beams role (beam-user)", target, err))
		}
		step(3, "Beams available on %s", target)
	} else {
		step(3, "Beams not checked: this machine doesn't record sessions (beam_mode off)")
	}

	// 4. One request through a test beam, started as the daemon will start
	// them: with the beam_roles the move leaves (none means all the user's
	// roles).
	a := fromCluster(served[router.AnthropicAppName], defaultAnthropicTestModel)
	o := fromCluster(served[router.OpenAIAppName], defaultOpenAITestModel)
	if !recording {
		step(4, "test beam skipped: nothing will go through a beam")
	} else if *noTest {
		step(4, "test beam skipped (--no-test)")
	} else {
		fmt.Fprintln(os.Stderr, "prism: [4/7] starting a test beam (about 30 seconds)…")
		sub := func(n int, format string, a ...any) {
			fmt.Fprintf(os.Stderr, "prism:       test %d/6: %s\n", n, fmt.Sprintf(format, a...))
		}
		if err := runBeamTrial(beamTrialSpec{Roles: plan.ToRoles, Proxy: target, AnthropicModel: a.Model, OpenAIModel: o.Model}, sub); err != nil {
			return fail(4, fmt.Errorf("test beam: %w", err))
		}
		step(4, "inference works through a beam on %s", target)
	}

	// 5. Switch. From here on the machine is on the new cluster.
	backup, err := backupConfig()
	if err != nil {
		return fail(5, err)
	}
	cfg.Proxy = target
	cfg.Identity = state.IdentitySourceTSH
	if plan.Central() {
		cfg.BeamMode = config.BeamRequired
	}
	cfg.BeamRoles = plan.ToRoles
	if err := config.Save(cfg); err != nil {
		return fail(5, err)
	}
	_ = os.Setenv("TELEPORT_PROXY", target)
	// The cached model list is the old cluster's, and nothing records which
	// cluster it came from: probes and Codex would keep using it.
	if err := saveModelsCache(apps, listedAsLogin, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "prism: warning: couldn't save %s's model list: %v (the daemon reads it within minutes)\n", target, err)
	}
	// The skill that teaches agents to link recordings in PRs, as the
	// launchers keep it (and not if `prism setup skill --remove` said no).
	keepSkillCurrent(cfg)
	note := "proxy=" + target + ", identity=tsh, beam_mode=" + plan.ToMode
	if plan.ToMode == plan.FromMode {
		note += " (unchanged)"
	}
	if plan.rolesCleared() {
		note += ", beam_roles unset"
	}
	if backup != "" {
		note += "; the old config is in " + backup
	}
	step(5, "switched: %s", note)

	// 6. The daemon, on the port it had.
	if plan.Port == 0 {
		step(6, "prism isn't running; `prism up` starts it on %s", target)
	} else {
		waitUntilIdle(5 * time.Minute)
		// The daemon on the new cluster can't find the old one's beams,
		// so this one ends them; 409 is none running, and 404 a daemon
		// from before beams, which has none.
		if plan.ClusterChanges() {
			if _, code, err := beamRequestIn(http.MethodPost, "end", 30*time.Second, false); err != nil &&
				code != http.StatusConflict && code != http.StatusNotFound {
				fmt.Fprintf(os.Stderr, "prism: [6/%d] warning: couldn't end the beams on %s: %v (each expires on its own)\n", moveSteps, plan.from(), err)
			}
		}
		// prism down removes what the old daemon couldn't, and logs out of
		// the apps, on the old cluster.
		if plan.From != "" {
			tshwrap.SetProxy(plan.From)
		}
		err := cmdDown(nil)
		tshwrap.SetProxy(target)
		if err != nil {
			return fmt.Errorf("[6/%d] stop prism: %w\nprism move: the config is switched; `prism down && prism up` applies it", moveSteps, err)
		}
		if err := withoutStdout(func() error { return cmdUp([]string{"--port", strconv.Itoa(plan.Port)}) }); err != nil {
			return fmt.Errorf("[6/%d] start prism: %w\nprism move: the config is switched; `prism up --port %d` applies it", moveSteps, err, plan.Port)
		}
		step(6, "prism restarted on 127.0.0.1:%d", plan.Port)
	}

	// 7. The daemon says it is recording.
	if plan.Port != 0 {
		if mode, err := waitForBeamMode(plan.ToMode, 30*time.Second); err != nil {
			fmt.Fprintf(os.Stderr, "prism: [7/%d] warning: %v — `prism doctor` explains\n", moveSteps, err)
		} else {
			step(7, "the daemon is back, with beam_mode %s", mode)
		}
	} else {
		step(7, "nothing to check until prism is started")
	}

	fmt.Fprint(os.Stderr, plan.afterword(cfg, served, backup))
	return nil
}

const moveSteps = 7

// parseMoveArgs takes the one cluster argument wherever it sits among the
// flags: the flag package stops at the first argument that isn't one, and
// `prism move my-tenant.beams.sh --dry-run` is the natural way to type it.
func parseMoveArgs(fs *flag.FlagSet, args []string) (string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return "", err
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(rest) != 1 {
		fs.Usage()
		return "", errors.New("move: name one cluster, e.g. `prism move my-tenant.beams.sh`")
	}
	target := normalizeCluster(rest[0])
	if target == "" {
		return "", fmt.Errorf("move: %q isn't a cluster address", rest[0])
	}
	return target, nil
}

// normalizeCluster turns what someone might paste — a bare host, a URL
// from the browser, an address with a port — into prism's host:port.
func normalizeCluster(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		s = u.Host
	}
	s = strings.ToLower(strings.TrimSuffix(strings.SplitN(s, "/", 2)[0], "."))
	if s == "" || strings.ContainsAny(s, " @") {
		return ""
	}
	return withDefaultPort(s)
}

// centralCluster is the company's shared Beams tenant. Policy there
// requires every AI session to be recorded, so a move there switches
// recording on; a move anywhere else leaves it as the machine had it.
const centralCluster = "central.beams.run:443"

// movePlan is what a move changes, read before anything is touched.
type movePlan struct {
	From, To     string // proxies as host:port; From may be ""
	FromIdentity string // state.IdentitySourceTSH or ...Tbot
	FromMode     string // the effective beam mode
	ToMode       string // the effective beam mode after the move
	BeamRoles    []string
	ToRoles      []string // beam_roles after the move
	Port         int      // the running daemon's router port, or 0
	Bot          string   // prism's bot on the old cluster, when leaving tbot
}

func newMovePlan(cfg *config.Config, s *state.State, target string) movePlan {
	p := movePlan{
		From:         withDefaultPort(cfg.Proxy),
		To:           target,
		FromIdentity: state.IdentitySourceTSH,
		FromMode:     cfg.Beam(),
		ToMode:       cfg.Beam(),
		BeamRoles:    cfg.BeamRoles,
		ToRoles:      cfg.BeamRoles,
	}
	if p.Central() {
		p.ToMode = config.BeamRequired
		// Roles narrowed for another cluster would keep beams from the
		// tenant's MCP servers, a reason to move there.
		if p.ClusterChanges() {
			p.ToRoles = nil
		}
	}
	if cfg.Identity != "" {
		p.FromIdentity = cfg.Identity
	}
	if s != nil {
		p.Port = s.LocalPort
		if s.IdentitySource != "" {
			p.FromIdentity = s.Identity()
		}
	}
	if p.FromIdentity == state.IdentitySourceTbot {
		host, _ := os.Hostname()
		p.Bot = tbot.NamesForHost(host).Bot
		if sc, err := tbot.LoadSidecar(cfg.TbotDir); err == nil && sc != nil && sc.BotName != "" {
			p.Bot = sc.BotName
		}
	}
	return p
}

// ClusterChanges reports whether the move changes cluster, rather than
// only switching an existing one over.
func (p movePlan) ClusterChanges() bool { return !strings.EqualFold(p.From, p.To) }

// Central reports whether the move is to the central Beams tenant.
func (p movePlan) Central() bool {
	host, _, _ := strings.Cut(p.To, ":")
	want, _, _ := strings.Cut(centralCluster, ":")
	return strings.EqualFold(host, want)
}

func (p movePlan) rolesCleared() bool { return len(p.BeamRoles) > 0 && len(p.ToRoles) == 0 }

// noop: already on the cluster. Only the central tenant has more to
// change on the same cluster, the login and recording, and only when the
// machine doesn't already have them.
func (p movePlan) noop() bool {
	if p.ClusterChanges() {
		return false
	}
	return !p.Central() || (p.FromIdentity == state.IdentitySourceTSH && p.FromMode == config.BeamRequired)
}

func (p movePlan) from() string {
	if p.From == "" {
		return "no cluster"
	}
	return p.From
}

func (p movePlan) render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "prism move: this machine moves to %s\n\n", p.To)
	row := func(k, v string) { fmt.Fprintf(&b, "  %-10s %s\n", k, v) }
	if p.ClusterChanges() {
		row("cluster", p.from()+" → "+p.To)
	} else {
		row("cluster", p.To+" (unchanged)")
	}
	if p.FromIdentity == state.IdentitySourceTbot {
		row("identity", "tbot → your own Teleport login (`tsh login`)")
	} else {
		row("identity", "your own Teleport login (unchanged)")
	}
	switch {
	case p.FromMode == p.ToMode && p.ToMode == config.BeamOff:
		row("Beams", "off (unchanged): sessions aren't recorded; `prism setup beams` switches it on")
	case p.FromMode == p.ToMode:
		row("Beams", p.ToMode+" (unchanged)")
	default:
		row("Beams", p.FromMode+" → required: every session is recorded, as policy on this tenant requires, and inference pauses when your login runs out")
	}
	if p.rolesCleared() {
		row("beam_roles", strings.Join(p.BeamRoles, ",")+" → unset, so beams carry your roles there (and reach its MCP servers)")
	} else if p.ClusterChanges() && len(p.ToRoles) > 0 {
		row("beam_roles", strings.Join(p.ToRoles, ",")+" (unchanged), so those roles must exist there")
	}
	if p.Port != 0 {
		row("daemon", fmt.Sprintf("restarts on 127.0.0.1:%d once nothing is in flight; agent sessions using prism lose their connection, this one included", p.Port))
	} else {
		row("daemon", "not running; it starts on the new cluster with `prism up`")
	}
	if p.ToMode == config.BeamOff {
		fmt.Fprintf(&b, "\nNothing changes until %s is proven: your login there and its LLM apps.\n", p.To)
	} else {
		fmt.Fprintf(&b, "\nNothing changes until %s is proven: your login there, its LLM apps,\nBeams, and one request through a test beam.\n", p.To)
	}
	if p.FromIdentity == state.IdentitySourceTbot && p.ClusterChanges() {
		fmt.Fprintf(&b, "Left alone: prism's bot on %s and the tbot directory, so you can move back.\n", p.from())
	}
	b.WriteString("\n")
	return b.String()
}

// afterword is what the user needs once the move is done: how to go back,
// what was left behind, and the config that may name the old cluster's
// models.
func (p movePlan) afterword(cfg *config.Config, served map[string][]string, backup string) string {
	var b strings.Builder
	switch p.ToMode {
	case config.BeamOff:
		fmt.Fprintf(&b, "\nprism move: done. prism is on %s, with your own login.\n", p.To)
		b.WriteString("  - Sessions aren't recorded in Beams, as before: `prism setup beams` switches it on.\n")
	default:
		fmt.Fprintf(&b, "\nprism move: done. prism is on %s and records sessions in Beams (beam_mode %s).\n", p.To, p.ToMode)
		b.WriteString("  - The first request of a session starts its beam (about 15 seconds; the\n" +
			"    launchers start one ahead). `prism beam link --pr` puts the recordings in a PR.\n")
		if p.ToMode == config.BeamRequired {
			b.WriteString("  - When your login runs out, prism pauses inference and says so: `prism login`.\n")
		}
	}
	for _, k := range []struct{ key, app, model string }{
		{"anthropic_test_model", router.AnthropicAppName, cfg.AnthropicTestModel},
		{"openai_test_model", router.OpenAIAppName, cfg.OpenAITestModel},
	} {
		if k.model != "" && !slices.ContainsFunc(served[k.app], func(m string) bool { return strings.EqualFold(m, k.model) }) {
			fmt.Fprintf(&b, "  - %s is %s, which %s doesn't serve: `prism config unset %s`.\n", k.key, k.model, p.To, k.key)
		}
	}
	b.WriteString("  - OpenCode and Pi gain the new models at their next launch; `prism setup\n" +
		"    opencode --overwrite` (or `pi`) also drops models only the old cluster served.\n")
	if p.FromIdentity == state.IdentitySourceTbot && p.ClusterChanges() {
		fmt.Fprintf(&b, "  - prism's bot %s is still on %s. Once you won't move back, remove it there\n"+
			"    with `tctl --auth-server=%s bots rm %s` (and its role and token).\n", p.Bot, p.from(), p.from(), p.Bot)
		if !p.Central() {
			b.WriteString("  - To use a bot (tbot) here instead of your login, `prism tbot bootstrap --proxy\n" +
				"    " + p.To + "` prints the steps.\n")
		}
	}
	if backup != "" {
		path, _ := config.Path()
		fmt.Fprintf(&b, "  - To go back: `prism beam end --all; cp %s %s && prism down && prism up`\n", backup, path)
	}
	return b.String()
}

// confirmMove asks before switching. Without a terminal to ask on, --yes
// is required rather than the prompt being answered for the user.
func confirmMove(in io.Reader, out io.Writer, interactive bool) error {
	if !interactive {
		return errors.New("refusing to move without a confirmation: re-run with --yes (or --dry-run to see the plan)")
	}
	fmt.Fprint(out, "Move? [y/N] ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("read confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return errors.New("not confirmed — nothing was changed")
}

// checkMoveApps refuses a cluster prism couldn't work on: no anthropic app
// at all. An openai app is optional, as it is for `prism up`.
func checkMoveApps(apps []tshwrap.App, served map[string][]string) error {
	for _, a := range apps {
		if a.Metadata.Name == router.AnthropicAppName {
			return nil
		}
	}
	return fmt.Errorf("no %q app is visible to you, so prism would have nothing to send inference to", router.AnthropicAppName)
}

func describeServed(served map[string][]string) string {
	var parts []string
	for _, app := range []string{router.AnthropicAppName, router.OpenAIAppName} {
		ms, ok := served[app]
		switch {
		case !ok:
			parts = append(parts, app+" (no app)")
		case len(ms) == 0:
			parts = append(parts, app+" (models not listed: tsh before 18.8.3?)")
		default:
			parts = append(parts, fmt.Sprintf("%s (%d models)", app, len(ms)))
		}
	}
	return strings.Join(parts, ", ")
}

// backupConfig copies config.json aside before it is switched, returning
// where to ("" when there was no file yet).
func backupConfig() (string, error) {
	path, err := config.Path()
	if err != nil {
		return "", err
	}
	orig, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return backupFile(path, orig)
}

// waitUntilIdle holds the restart until the daemon has no request in
// flight, so a reply isn't cut off mid-stream, for at most max.
func waitUntilIdle(max time.Duration) {
	deadline := time.Now().Add(max)
	said := false
	for {
		b, _, err := beamRequest(http.MethodGet, "", 3*time.Second)
		var st beam.Status
		if err != nil || json.Unmarshal(b, &st) != nil || st.Busy == 0 {
			return
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(os.Stderr, "prism: still %d requests in flight after %s; restarting anyway\n", st.Busy, max)
			return
		}
		if !said {
			fmt.Fprintf(os.Stderr, "prism: waiting for %d requests in flight to finish before restarting…\n", st.Busy)
			said = true
		}
		time.Sleep(time.Second)
	}
}

// waitForBeamMode waits for the restarted daemon to answer with the mode
// the move set.
func waitForBeamMode(want string, max time.Duration) (string, error) {
	deadline := time.Now().Add(max)
	var last error
	for time.Now().Before(deadline) {
		b, _, err := beamRequest(http.MethodGet, "", 3*time.Second)
		var st beam.Status
		switch {
		case err != nil:
			last = err
		case json.Unmarshal(b, &st) != nil:
			last = errors.New("unreadable status from the daemon")
		case st.Mode == want:
			return st.Mode, nil
		default:
			last = fmt.Errorf("the daemon reports beam_mode %q, not %q", st.Mode, want)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return "", last
}
