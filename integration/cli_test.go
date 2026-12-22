//go:build !windows

package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCommands(t *testing.T) {
	e := newEnv(t)
	e.up()

	t.Run("models lists the cluster's models and the probe models", func(t *testing.T) {
		out := e.mustPrism("models")
		for _, m := range []string{"claude-sonnet-5", "claude-opus-5-5", "gpt-6-luna", "gpt-6.1-sol", "moonshotai.kimi-k2.5"} {
			if !strings.Contains(out, m) {
				t.Errorf("prism models doesn't list %s:\n%s", m, out)
			}
		}
		if !strings.Contains(out, "from the cluster's list") {
			t.Errorf("prism models doesn't say the probe models came from the cluster:\n%s", out)
		}
	})

	// Claude Code in a shell that evals this goes through prism, so its
	// status line shows the tenant's quota; without statusline, nothing.
	t.Run("env sets statusline's source only where statusline is installed", func(t *testing.T) {
		const name = "STATUSLINE_USAGE_SOURCE"
		if out := e.mustPrism("env"); strings.Contains(out, name) {
			t.Errorf("prism env without statusline:\n%s", out)
		}
		bin := filepath.Join(e.home, "statusline")
		write := func(path, body string, mode os.FileMode) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), mode); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(e.home, ".claude", "settings.json"), `{"statusLine":{"type":"command","command":"`+bin+`"}}`, 0o600)
		if out := e.mustPrism("env"); strings.Contains(out, name) {
			t.Errorf("prism env with statusline configured but missing:\n%s", out)
		}
		write(bin, "#!/bin/sh\n", 0o700)
		cmd := exec.Command("/bin/sh", "-c", `eval "$1"; printf %s "$`+name+`"`, "sh", e.mustPrism("env"))
		cmd.Env = e.vars
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var src struct{ Command []string }
		if err := json.Unmarshal(out, &src); err != nil || len(src.Command) != 3 || src.Command[2] != "--statusline" {
			t.Errorf("%s after eval = %q (%v)", name, out, err)
		}
		b, err := os.ReadFile(filepath.Join(e.home, ".statusline", "settings.json"))
		if err != nil || !strings.Contains(string(b), "beams_anthropic") || strings.Contains(string(b), "usage_source") {
			t.Errorf("statusline's settings (%v):\n%s", err, b)
		}
	})

	t.Run("doctor finds nothing wrong", func(t *testing.T) {
		out := e.mustPrism("doctor")
		if !strings.Contains(out, "everything checks out") || !strings.Contains(out, "[ ok ] inference") {
			t.Errorf("prism doctor:\n%s", out)
		}
	})

	t.Run("test names the levers for a model the gateway refuses", func(t *testing.T) {
		_, errOut, err := e.prism("test", "anthropic", "--anthropic-model", "claude-nope")
		if err == nil {
			t.Fatal("prism test passed against a refused model")
		}
		for _, want := range []string{"doesn't serve claude-nope", "--anthropic-model", "anthropic_test_model", "prism models"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("prism test's error doesn't mention %q:\n%s", want, errOut)
			}
		}
	})

	t.Run("doctor warns, not fails, on a refused model", func(t *testing.T) {
		out := e.mustPrism("doctor", "--model", "claude-nope")
		if !strings.Contains(out, "[warn] inference") {
			t.Errorf("prism doctor --model claude-nope:\n%s", out)
		}
	})

	t.Run("doctor fails when the gateway does", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.unavailable = true })
		defer e.gw.configure(func(c *gatewayConfig) { c.unavailable = false })
		out, _, err := e.prism("doctor")
		if err == nil || !strings.Contains(out, "[FAIL] inference") {
			t.Errorf("prism doctor exited %v against a failing gateway:\n%s", err, out)
		}
	})

	t.Run("doctor fails on an expired login and names the cluster", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.loginExpired = true })
		defer e.gw.configure(func(c *gatewayConfig) { c.loginExpired = false })
		out, _, err := e.prism("doctor", "--no-request")
		if err == nil || !strings.Contains(out, "[FAIL] tsh login") || !strings.Contains(out, fakeProxy) {
			t.Errorf("prism doctor exited %v with an expired login:\n%s", err, out)
		}
	})

	t.Run("a second up leaves the running daemon alone", func(t *testing.T) {
		pid := e.state().DaemonPID
		_, errOut, err := e.prism("up", "--port", strconv.Itoa(e.port))
		if err != nil || !strings.Contains(errOut, "already running") {
			t.Fatalf("second prism up: %v\n%s", err, errOut)
		}
		if got := e.state().DaemonPID; got != pid {
			t.Errorf("daemon pid went from %d to %d", pid, got)
		}
	})

	t.Run("a tunnel that dies is restarted", func(t *testing.T) {
		pidFile := filepath.Join(e.pids, "anthropic.pid")
		b, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		old, _ := strconv.Atoi(string(b))
		if err := syscall.Kill(old, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			b, _ := os.ReadFile(pidFile)
			if p, _ := strconv.Atoi(string(b)); p != old && p != 0 && waitDial(e.state().AnthropicPort, time.Second) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the anthropic tunnel wasn't restarted\ndaemon log:\n%s", e.daemonLog())
			}
			time.Sleep(100 * time.Millisecond)
		}
		if resp, body := e.post("/v1/messages", claudeCodeRequest()); resp.StatusCode != http.StatusOK {
			t.Errorf("after the restart: status %d: %s", resp.StatusCode, body)
		}
	})

	// A `tsh proxy app` with no live login opens an SSO login in the
	// user's browser (apollo, 2026-12-16), so a tunnel that dies then
	// stays down. A request for it starts one login of the daemon's own,
	// with no browser, and its reply carries the link; finishing it
	// brings the tunnel back.
	t.Run("no tunnel starts without a login, and a request gets a login link", func(t *testing.T) {
		pidFile := filepath.Join(e.pids, "anthropic.pid")
		b, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		old, _ := strconv.Atoi(string(b))
		e.gw.configure(func(c *gatewayConfig) { c.loginExpired = true })
		if err := syscall.Kill(old, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for !strings.Contains(e.daemonLog(), "tunnel(anthropic): not starting") {
			if time.Now().After(deadline) {
				e.gw.configure(func(c *gatewayConfig) { c.loginExpired = false })
				t.Fatalf("the supervisor never held the tunnel for a login\ndaemon log:\n%s", e.daemonLog())
			}
			time.Sleep(100 * time.Millisecond)
		}
		if b, _ := os.ReadFile(pidFile); string(b) != strconv.Itoa(old) {
			t.Errorf("a tunnel was started with no login (pid %s, was %d)", b, old)
		}
		loginsBefore := 0
		for _, call := range e.gw.TshCalls() {
			if w := commandWords(call); len(w) > 0 && w[0] == "login" {
				loginsBefore++
			}
		}
		resp, body := e.post("/v1/messages", claudeCodeRequest())
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "Log in by opening "+fakeLoginLink) {
			t.Errorf("with no login: status %d: %s; want a 403 carrying the login link", resp.StatusCode, body)
		}
		var logins [][]string
		for _, call := range e.gw.TshCalls() {
			if w := commandWords(call); len(w) > 0 && w[0] == "login" {
				logins = append(logins, call)
			}
		}
		if got := logins[loginsBefore:]; len(got) != 1 || !slices.Contains(got[0], "--browser=none") {
			t.Errorf("tsh logins for the request: %q; want one, opening no browser", got)
		}

		// Finishing that login (faketsh's returns at once) brings it back
		// by itself.
		deadline = time.Now().Add(20 * time.Second)
		for {
			b, _ := os.ReadFile(pidFile)
			if p, _ := strconv.Atoi(string(b)); p != old && p != 0 && waitDial(e.state().AnthropicPort, time.Second) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the anthropic tunnel didn't come back after the login\ndaemon log:\n%s", e.daemonLog())
			}
			time.Sleep(100 * time.Millisecond)
		}
		if resp, body := e.post("/v1/messages", claudeCodeRequest()); resp.StatusCode != http.StatusOK {
			t.Errorf("after the login: status %d: %s", resp.StatusCode, body)
		}
	})
	// With auto_login (set here by its old name, beam_auto_login), the
	// request's login opens the browser instead, and the request waits for
	// it and for the tunnel, then goes through.
	t.Run("with auto_login a request logs in and goes through", func(t *testing.T) {
		if _, errOut, err := e.prism("config", "set", "beam_auto_login", "true"); err != nil {
			t.Fatalf("config set beam_auto_login: %v\n%s", err, errOut)
		}
		defer e.prism("config", "unset", "auto_login")
		if out, _, _ := e.prism("config", "show"); !strings.Contains(out, `"auto_login": true`) || strings.Contains(out, "beam_auto_login") {
			t.Fatalf("config show after setting beam_auto_login:\n%s", out)
		}
		time.Sleep(3500 * time.Millisecond) // the daemon re-reads its config every 3s

		pidFile := filepath.Join(e.pids, "anthropic.pid")
		b, _ := os.ReadFile(pidFile)
		old, _ := strconv.Atoi(string(b))
		waits := strings.Count(e.daemonLog(), "tunnel(anthropic): not starting")
		e.gw.configure(func(c *gatewayConfig) { c.loginExpired = true })
		defer e.gw.configure(func(c *gatewayConfig) { c.loginExpired = false })
		if err := syscall.Kill(old, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(15 * time.Second); strings.Count(e.daemonLog(), "tunnel(anthropic): not starting") == waits; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the supervisor never held the tunnel for a login\ndaemon log:\n%s", e.daemonLog())
			}
		}
		before := len(e.gw.TshCalls())
		if resp, body := e.post("/v1/messages", claudeCodeRequest()); resp.StatusCode != http.StatusOK {
			t.Fatalf("with auto_login: status %d: %s; want the request held through the login\ndaemon log:\n%s", resp.StatusCode, body, e.daemonLog())
		}
		var logins [][]string
		for _, call := range e.gw.TshCalls()[before:] {
			if w := commandWords(call); len(w) > 0 && w[0] == "login" {
				logins = append(logins, call)
			}
		}
		if len(logins) != 1 || slices.Contains(logins[0], "--browser=none") {
			t.Errorf("tsh logins for the request: %q; want one, opening the browser", logins)
		}
	})
}
