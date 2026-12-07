//go:build !windows

package integration

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEndedAppSessionRecovers: once the cluster refuses the tunnel's app
// certificate ("invalid session", seen after a re-login while the login
// itself was fine), the daemon logs in to the app again and restarts the
// tunnel by itself. Before, every request failed until `prism down &&
// prism up` or a `tsh logout`.
func TestEndedAppSessionRecovers(t *testing.T) {
	e := newEnv(t)
	e.up()

	e.gw.configure(func(c *gatewayConfig) { c.endedAppSessions = []string{"anthropic"} })
	resp, body := e.post("/v1/messages", map[string]any{
		"model": "claude-sonnet-5", "max_tokens": 16,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != http.StatusForbidden || strings.TrimSpace(string(body)) != "invalid session" {
		t.Fatalf("first request: status %d: %s", resp.StatusCode, body)
	}
	e.logLine("tunnel(anthropic):", "invalid session", "logging in to the app again")

	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, body = e.post("/v1/messages", map[string]any{
			"model": "claude-sonnet-5", "max_tokens": 16,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		if resp.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still status %d after the app login: %s\nlog:\n%s", resp.StatusCode, body, e.daemonLog())
		}
		time.Sleep(250 * time.Millisecond)
	}

	var appLogins []string
	for _, c := range e.gw.TshCalls() {
		if w := commandWords(c); has(w, "app", "login") {
			appLogins = append(appLogins, w[len(w)-1])
		}
	}
	// prism up logs in to both; the daemon then to anthropic alone.
	if n := len(slices.DeleteFunc(slices.Clone(appLogins), func(a string) bool { return a != "anthropic" })); n != 2 {
		t.Errorf("anthropic app logins %d, want 2 (prism up, then the daemon): %v", n, appLogins)
	}
	if n := len(slices.DeleteFunc(slices.Clone(appLogins), func(a string) bool { return a != "openai" })); n != 1 {
		t.Errorf("openai app logins %d, want 1: the openai tunnel was fine", n)
	}
}

// TestDoctorExplainsAnEndedAppSession: doctor names the refusal and the
// fix rather than leaving "403: invalid session" to be guessed at.
func TestDoctorExplainsAnEndedAppSession(t *testing.T) {
	e := newEnv(t)
	e.up()
	e.gw.configure(func(c *gatewayConfig) { c.endedAppSessions = []string{"anthropic"} })
	out, _, err := e.prism("doctor")
	if err == nil || !strings.Contains(out, "[FAIL] inference") || !strings.Contains(out, "no longer accepts the app certificate") {
		t.Errorf("prism doctor exited %v:\n%s", err, out)
	}
}
