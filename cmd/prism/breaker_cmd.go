package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/breaker"
	"github.com/webvictim/prism/internal/state"
)

// cmdBreaker implements `prism breaker [status|reset]`: the circuit
// breaker that stops inference once the gateway has refused enough of it
// to cost real quota (internal/breaker).
func cmdBreaker(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("breaker")
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return breakerStatus(args)
	}
	switch args[0] {
	case "status":
		return breakerStatus(args[1:])
	case "reset":
		if len(args) > 1 {
			return fmt.Errorf("prism breaker reset takes no arguments")
		}
		return breakerReset(os.Stdout)
	default:
		return fmt.Errorf("unknown breaker command %q (use status or reset)", args[0])
	}
}

func breakerRequest(method, action string) (breaker.State, error) {
	var st breaker.State
	s, err := state.Load()
	if err != nil {
		return st, err
	}
	if s == nil || s.LocalPort == 0 {
		return st, errors.New("prism isn't running — start it with `prism up`")
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", s.LocalPort, breaker.ControlPath)
	if action != "" {
		url += "/" + action
	}
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		return st, err
	}
	req.Header.Set(breaker.ControlHeader, "1")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return st, fmt.Errorf("talk to the prism daemon: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return st, errors.New("the running daemon predates the circuit breaker — restart it with `prism down && prism up`")
	}
	if resp.StatusCode/100 != 2 {
		return st, fmt.Errorf("daemon answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return st, json.Unmarshal(b, &st)
}

func breakerStatus(args []string) error {
	fs := flag.NewFlagSet("breaker status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the breaker's state as JSON")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	st, err := breakerRequest(http.MethodGet, "")
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(st)
	}
	fmt.Println(breakerLine(st))
	return nil
}

// breakerLine is the breaker's state for people: status's line, and
// `prism breaker status`.
func breakerLine(st breaker.State) string {
	if st.Open {
		return fmt.Sprintf("open since %s — prism is refusing inference: the gateway refused %d requests asking for %s output tokens within %s (last: %s)",
			st.Since.Local().Format("15:04"), st.Refused, tokenCount(st.Tokens), breaker.Window, st.LastError)
	}
	if st.Limit < 0 {
		return "off (circuit_breaker_tokens off)"
	}
	if st.Refused == 0 {
		return fmt.Sprintf("closed (opens at %s output tokens refused within %s)", tokenCount(st.Limit), breaker.Window)
	}
	return fmt.Sprintf("closed: %d refused requests asking for %s of %s within %s (last: %s)",
		st.Refused, tokenCount(st.Tokens), tokenCount(st.Limit), breaker.Window, st.LastError)
}

func breakerReset(w io.Writer) error {
	was, err := breakerRequest(http.MethodPost, "reset")
	if err != nil {
		return err
	}
	if !was.Open {
		fmt.Fprintln(w, "prism: the breaker wasn't open; its count is cleared")
		return nil
	}
	fmt.Fprintf(w, "prism: breaker reset; inference goes through again. It opened at %s on: %s\n",
		was.Since.Local().Format("15:04"), was.LastError)
	return nil
}

func tokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}
