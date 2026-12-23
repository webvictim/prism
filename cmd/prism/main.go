// prism: route local AI traffic through Teleport cluster apps.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/tshwrap"
)

var version = "dev"

func applyConfigEnv() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "prism: warning: read config: %v\n", err)
		return
	}
	// Not for `version`, which an older daemon runs to check an upgrade, or
	// help. The notice waits for someone to read it.
	if args := os.Args[1:]; len(args) > 0 && !slices.Contains([]string{"version", "--version", "-v"}, args[0]) && !wantsHelp(args) {
		var notice io.Writer
		if isTerminal(os.Stderr) {
			notice = os.Stderr
		}
		keepBetaBeamMode(cfg, notice)
	}
	if cfg.Proxy != "" && os.Getenv("TELEPORT_PROXY") == "" {
		_ = os.Setenv("TELEPORT_PROXY", cfg.Proxy)
	}
	// Aim every tsh call prism makes at the configured cluster, rather
	// than at whichever profile the user's shell last logged into. The
	// env var above only applies when the user hasn't set one, so on
	// its own it lets a stray TELEPORT_PROXY decide where prism looks.
	tshwrap.SetProxy(cfg.Proxy)
}

func usage() { writeUsage(os.Stderr) }

func writeUsage(w io.Writer) {
	fmt.Fprintf(w, `prism %s — route local AI traffic through Teleport cluster apps

Usage:
  prism claude [args...]        # up + exec claude with prism env
  prism codex [args...]         # up + exec codex with prism env
  prism opencode [args...]      # up + add "via prism" models + exec opencode
  prism pi [args...]            # up + configure Pi's models + exec pi
  prism exec <cmd> [args...]    # up + exec arbitrary command with prism env
  prism --no-beam claude|codex [args...]
                                  # this launch skips the beams: no wait, not recorded
  prism --beam claude|codex [args...]
                                  # this launch is recorded in a beam, whatever beam_mode
  prism setup opencode [--overwrite]
                                  # add "via prism" models to OpenCode's config
  prism setup pi [--overwrite] [--anthropic-model <m>] [--openai-model <m>]
                                  # configure Pi's models without launching it
  prism setup statusline [--all-sessions] [--remove]
                                  # show the tenant's token quota in statusline
  prism up [--proxy <addr>] [--port <n>] [--tsh]
  prism down
  prism status [--json]
  prism env
  prism logs
  prism test [anthropic|openai|all] [--model <m>] [--format <f>] [--stream]
                                  # exercise the local router end-to-end
  prism models [--cached] [--json]
                                  # the models the cluster serves, and the probe model
  prism usage [--week|--all|--json] [--refresh]
  prism usage --statusline      # statusline's usage source (tenant quota; see setup statusline)
  prism doctor [--no-request] [--model <m>]
                                  # check everything and say what is wrong
  prism config [show|set <k> <v>|unset <k>|clear]
  prism beam [start|status|end|link [--pr]|test]
                                  # record agent sessions in Teleport Beams
  prism breaker [status|reset]
                                  # stop inference when refused requests spend the quota
  prism login [--ttl <minutes>]   # the Teleport login beams need (tsh login)
  prism setup beams               # record every session in Beams on this cluster
  prism move <cluster> [--dry-run]
                                  # move to another cluster, on your own login
  prism tbot [bootstrap|configure|status|reset]
  prism install                   # install as system service (Linux/macOS)
  prism uninstall                 # remove system service
  prism version

  (internal: prism __daemon)
`, version)
}

func main() {
	// `prism --no-beam claude …` / `prism --beam codex …`: one launch's
	// beam_mode override, which comes before the command (beam_override.go).
	override, rest, err := takeBeamOverride(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "prism:", err)
		os.Exit(2)
	}
	os.Args = append(os.Args[:1], rest...)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	if err := checkBeamOverride(override, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "prism:", err)
		os.Exit(2)
	}
	beamOverride = override
	applyConfigEnv()
	tshwrap.SetStdio(childStdio())
	args := os.Args[2:]
	switch os.Args[1] {
	case "claude":
		err = cmdClaude(args)
	case "codex":
		err = cmdCodex(args)
	case "opencode":
		err = cmdOpencode(args)
	case "exec":
		err = cmdExec(args)
	case "up":
		err = cmdUp(args)
	case "down":
		err = cmdDown(args)
	case "status":
		err = cmdStatus(args)
	case "env":
		err = cmdEnv(args)
	case "logs":
		err = cmdLogs(args)
	case "config":
		err = cmdConfig(args)
	case "test":
		err = cmdTest(args)
	case "usage":
		err = cmdUsage(args)
	case "models":
		err = cmdModels(args)
	case "doctor":
		err = cmdDoctor(args)
	case "tbot":
		err = cmdTbot(args)
	case "install":
		err = cmdInstall(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "pi":
		err = cmdPi(args)
	case "setup":
		err = cmdSetup(args)
	case "beam":
		err = cmdBeam(args)
	case "breaker":
		err = cmdBreaker(args)
	case "login":
		err = cmdLogin(args)
	case "move":
		err = cmdMove(args)
	case "version", "--version", "-v":
		fmt.Println("prism", version)
	case daemonArg:
		err = cmdDaemon(args)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "prism: unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	os.Exit(exitCode(err, os.Stderr))
}

// exitCode reports a command's error on w, and returns what prism exits
// with: 2 for a command line it wouldn't act on, 1 for a failure.
func exitCode(err error, w io.Writer) int {
	var badUsage usageError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp): // the help is printed already
		return 0
	case errors.As(err, &badUsage):
		if badUsage != "" {
			fmt.Fprintf(w, "prism: %v\n", err)
		}
		return 2
	}
	fmt.Fprintf(w, "prism: %v\n", err)
	return 1
}
