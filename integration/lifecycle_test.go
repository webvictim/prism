//go:build !windows

package integration

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestUpTestStatusDown is a user's first five minutes: bring prism up,
// check it with `prism test`, ask `prism status --json`, read the usage
// it recorded, and take it down again with nothing left behind.
func TestUpTestStatusDown(t *testing.T) {
	e := newEnv(t)
	e.up()
	st := e.state()

	out := e.mustPrism("test")
	for _, want := range []string{"claude-sonnet-5", "gpt-6-luna"} {
		if !strings.Contains(out, want) {
			t.Errorf("prism test output doesn't name %s:\n%s", want, out)
		}
	}

	var status struct {
		Ready  bool `json:"ready"`
		Daemon struct {
			Running bool `json:"running"`
		} `json:"daemon"`
		Router struct {
			Port   int    `json:"port"`
			Health string `json:"health"`
		} `json:"router"`
	}
	if err := json.Unmarshal([]byte(e.mustPrism("status", "--json")), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Ready || !status.Daemon.Running || status.Router.Port != e.port || status.Router.Health != "ok" {
		t.Errorf("status --json = %+v, want ready, running, port %d, health ok", status, e.port)
	}

	// One probe per wire format, each recorded with its tokens.
	var records []map[string]any
	for line := range strings.Lines(e.mustPrism("usage", "--json")) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("usage --json line %q: %v", line, err)
		}
		records = append(records, r)
	}
	if len(records) != 3 {
		t.Fatalf("usage recorded %d requests, want 3: %v", len(records), records)
	}
	for _, r := range records {
		if r["proxy"] != fakeProxy || r["input_tokens"] == nil || r["output_tokens"] == nil {
			t.Errorf("usage record %v: want proxy %s and token counts", r, fakeProxy)
		}
		// The gateway reports cached input on both backends; the
		// translated chat/completions probe once dropped it.
		if r["cache_read"] == nil {
			t.Errorf("usage record %v has no cache_read", r)
		}
	}

	// The gateway saw no client credential: every one was prism's dummy.
	for _, r := range e.gw.Requests() {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("%s %s reached the gateway with a client credential", r.Method, r.Path)
		}
	}
	// Every tsh command was aimed at the configured cluster.
	for _, c := range e.gw.TshCalls() {
		if len(c) == 0 || c[0] != "--proxy="+fakeProxy {
			t.Errorf("tsh %q isn't aimed at %s", c, fakeProxy)
		}
	}

	e.mustPrism("down")
	deadline := time.Now().Add(10 * time.Second)
	for alive(st.DaemonPID) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(st.DaemonPID) {
		t.Errorf("daemon %d still running after prism down", st.DaemonPID)
	}
	for _, p := range []int{st.LocalPort, st.AnthropicPort, st.OpenAIPort} {
		if !portFreed(p, 5*time.Second) {
			t.Errorf("port %d still held after prism down", p)
		}
	}
}

func portFreed(port int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = l.Close()
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestUpLogsInForPrismsTTL: with no login, `prism up` logs in itself,
// asking for prism's 30 hours, before `tsh app login` can log in for
// tsh's default 12. With a login it doesn't log in again.
func TestUpLogsInForPrismsTTL(t *testing.T) {
	logins := func(e *env) (n int, ttl bool) {
		for _, call := range e.gw.TshCalls() {
			words := commandWords(call)
			if len(words) > 0 && words[0] == "login" {
				n++
				ttl = ttl || slices.Contains(call, "--ttl=1800")
			}
		}
		return n, ttl
	}

	e := newEnv(t)
	e.gw.configure(func(c *gatewayConfig) { c.loggedOutOf = []string{fakeProxy} })
	e.up()
	if n, ttl := logins(e); n != 1 || !ttl {
		t.Errorf("with no login: %d tsh logins, --ttl=1800 %v; want one, asking for 30 hours\ntsh calls: %q", n, ttl, e.gw.TshCalls())
	}

	e2 := newEnv(t)
	e2.up()
	if n, _ := logins(e2); n != 0 {
		t.Errorf("with a login, prism up logged in again %d times", n)
	}
}
