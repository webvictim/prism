package main

import (
	"fmt"
	"io"
	"os"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/mitm"
	"github.com/webvictim/prism/internal/state"
)

func cmdEnv(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("env")
	}
	if err := noArgs("env", args); err != nil {
		return err
	}
	return printEnv(os.Stdout, true)
}

// printEnv writes the exports that point a shell's tools at prism. With
// statusline, they include prism's usage source for Claude Code's status
// line, which can also update statusline's settings (statusline_auto.go).
func printEnv(w io.Writer, statusline bool) error {
	s, err := state.Load()
	if err != nil {
		return err
	}
	if s == nil {
		fmt.Fprintln(os.Stderr, "prism: no active session (run `prism up`)")
		return nil
	}

	// Local auto mode classifier, unless already chosen; see toolEnv.
	defer fmt.Fprintf(w, "export %s=\"${%s:-0}\"\n", autoModeServerEnv, autoModeServerEnv)

	cfg, _ := config.Load()
	forwardProxy := cfg != nil && cfg.ClaudeForwardProxyMode

	// Same decision `prism claude` makes; see claude_auth.go. Any note
	// goes to stderr — stdout here is eval'd by a shell.
	mode := claudeAuthAuto
	if cfg != nil && cfg.ClaudeAuth != "" {
		mode = cfg.ClaudeAuth
	}
	auth := planClaudeAuth(mode, forwardProxy, claudeLoginPinned(), func() (claudeLogin, error) {
		// The claude `prism claude` would run, so an override is probed too.
		bin, err := resolveToolBin("claude")
		if err != nil {
			return claudeLogin{}, err
		}
		return claudeLoginStatus(bin, os.Environ())
	})
	// Only for a person, as in `prism claude`: a script capturing stderr
	// shouldn't find it ahead of a real error.
	if auth.Note != "" && isTerminal(os.Stderr) {
		fmt.Fprintln(os.Stderr, auth.Note)
	}
	anthropicCredential := "unset ANTHROPIC_AUTH_TOKEN\n"
	if auth.GatewayToken {
		anthropicCredential = "export ANTHROPIC_AUTH_TOKEN=" + claudeGatewayToken + "\n"
	}

	// Platform mode replaces the credential with a provider, so these
	// three go out together with the token left unset.
	defer func() {
		if !auth.Platform {
			fmt.Fprintf(w, "unset %s\nunset %s\nunset %s\n",
				claudePlatformEnv, claudePlatformSkipAuthEnv, claudePlatformBaseURLEnv)
			return
		}
		fmt.Fprintf(w, "export %s=1\nexport %s=1\nexport %s=http://127.0.0.1:%d\n",
			claudePlatformEnv, claudePlatformSkipAuthEnv, claudePlatformBaseURLEnv, s.LocalPort)
	}()

	if statusline {
		// Claude Code in this shell goes through prism, so its status line
		// shows the tenant's quota, as `prism claude`'s does.
		var notes io.Writer
		if isTerminal(os.Stderr) {
			notes = os.Stderr
		}
		fmt.Fprint(w, statuslineExport(cfg, os.Environ(), notes))
	}

	if forwardProxy {
		configDir, _ := config.Dir()
		caPath := mitm.CACertPath(configDir)
		fmt.Fprintf(w, "export HTTPS_PROXY=http://127.0.0.1:%d\n", s.LocalPort)
		fmt.Fprintf(w, "export NODE_EXTRA_CA_CERTS=%s\n", shellQuote(caPath))
		// As toolEnv does: some clients read this one first.
		fmt.Fprintln(w, "unset https_proxy")
		fmt.Fprintf(w, "unset ANTHROPIC_BASE_URL\n")
		fmt.Fprint(w, anthropicCredential)
		fmt.Fprintf(w, "unset ANTHROPIC_API_KEY\n")
		fmt.Fprintf(w, "export OPENAI_BASE_URL=http://127.0.0.1:%d/v1\n", s.LocalPort)
		fmt.Fprintf(w, "export OPENAI_API_KEY=teleport\n")
	} else {
		fmt.Fprintf(w, "export ANTHROPIC_BASE_URL=http://127.0.0.1:%d\n", s.LocalPort)
		fmt.Fprint(w, anthropicCredential)
		fmt.Fprintf(w, "unset ANTHROPIC_API_KEY\n")
		fmt.Fprintf(w, "export OPENAI_BASE_URL=http://127.0.0.1:%d/v1\n", s.LocalPort)
		fmt.Fprintf(w, "export OPENAI_API_KEY=teleport\n")
	}
	return nil
}
