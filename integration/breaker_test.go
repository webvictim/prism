//go:build !windows

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Refusals the gateway charges open the breaker, and from then on prism
// answers inference itself, until `prism breaker reset`.
func TestBreaker(t *testing.T) {
	e := newEnv(t)
	// Three refused requests at the non-streaming cap (8192) cross it.
	e.mustPrism("config", "set", "circuit_breaker_tokens", "20k")
	e.up()

	e.gw.configure(func(c *gatewayConfig) { c.unavailable = true })
	for i := range 3 {
		if resp, body := e.post("/v1/messages", claudeCodeRequest()); resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("refusal %d: %d %s, want the gateway's 503 passed on", i, resp.StatusCode, body)
		}
	}
	e.gw.configure(func(c *gatewayConfig) { c.unavailable = false })

	sent := len(e.gw.Requests())
	resp, body := e.post("/v1/messages", claudeCodeRequest())
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "prism_breaker_open") ||
		!strings.Contains(string(body), "upstream provider unavailable") {
		t.Fatalf("with the breaker open: %d %s, want prism's 403 naming the last refusal", resp.StatusCode, body)
	}
	if n := len(e.gw.Requests()); n != sent {
		t.Errorf("%d requests reached the gateway with the breaker open", n-sent)
	}
	e.logLine("breaker: open:", "refused 3 requests")

	var st struct {
		Ready   bool    `json:"ready"`
		Reason  *string `json:"reason"`
		Breaker struct {
			Open   *bool   `json:"open"`
			Reason *string `json:"reason"`
		} `json:"breaker"`
	}
	if err := json.Unmarshal([]byte(e.mustPrism("status", "--json")), &st); err != nil {
		t.Fatal(err)
	}
	if st.Ready || st.Breaker.Open == nil || !*st.Breaker.Open || st.Reason == nil || !strings.Contains(*st.Reason, "prism breaker reset") {
		t.Errorf("status --json with the breaker open: %+v, want not ready, breaker open, the reset in the reason", st)
	}
	if out := e.mustPrism("breaker"); !strings.HasPrefix(out, "open since") {
		t.Errorf("prism breaker = %q, want it open", out)
	}
	if out := e.mustPrism("status"); !strings.Contains(out, "Breaker:     open since") || !strings.Contains(out, "prism doctor") {
		t.Errorf("prism status doesn't show the open breaker and the doctor pointer:\n%s", out)
	}

	_, errOut, err := e.prism("breaker", "reset")
	if err != nil || !strings.Contains(errOut+e.mustPrism("breaker"), "closed") {
		t.Fatalf("breaker reset: %v %s", err, errOut)
	}
	if resp, body := e.post("/v1/messages", claudeCodeRequest()); resp.StatusCode != http.StatusOK {
		t.Fatalf("after the reset: %d %s, want the request sent", resp.StatusCode, body)
	}
}
