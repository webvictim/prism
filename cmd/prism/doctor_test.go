package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/webvictim/prism/internal/beam"
	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
)

// The exit code is what makes `prism doctor` scriptable, and it comes
// from these counts: a warning must never fail the run, and a fail
// must never be reported as a warning.
func TestReportCounts(t *testing.T) {
	var buf bytes.Buffer
	r := &report{out: &buf}
	r.ok("a", "fine")
	r.info("b", "just so you know")
	r.warn("c", "odd", "do this")
	r.warn("d", "odd", "do that")
	r.fail("e", "broken", "fix it")

	if got := r.count(statusFail); got != 1 {
		t.Errorf("fails = %d, want 1", got)
	}
	if got := r.count(statusWarn); got != 2 {
		t.Errorf("warns = %d, want 2", got)
	}
	if got := r.count(statusOK); got != 1 {
		t.Errorf("oks = %d, want 1", got)
	}

	out := buf.String()
	// Every fix hint has to reach the reader — it is the whole point of
	// the line it hangs off.
	for _, want := range []string{"[ ok ]", "[warn]", "[FAIL]", "→ fix it", "→ do this"} {
		if !strings.Contains(out, want) {
			t.Errorf("report output is missing %q:\n%s", want, out)
		}
	}
	// An info line carries no verdict, so it must not be decorated
	// like one.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "just so you know") && strings.Contains(line, "ok") {
			t.Errorf("info line reads as a pass: %s", line)
		}
	}
}

func TestTbotDirFor(t *testing.T) {
	cfg := &config.Config{TbotDir: "/configured"}
	if got := tbotDirFor(cfg, nil); got != "/configured" {
		t.Errorf("tbotDirFor(cfg, nil) = %q, want the configured dir", got)
	}
	// A running session wins: it is the directory prism is actually
	// using, which is what a diagnosis has to describe.
	s := &state.State{TbotDir: "/running"}
	if got := tbotDirFor(cfg, s); got != "/running" {
		t.Errorf("tbotDirFor = %q, want the running session's dir", got)
	}
	if got := tbotDirFor(nil, nil); got != "" {
		t.Errorf("tbotDirFor(nil, nil) = %q, want empty", got)
	}
}

// Report lines are read in a terminal and pasted into chat, so a
// multi-line blob from a gateway or from tbot's /readyz has to collapse
// onto one line.
func TestOneLine(t *testing.T) {
	got := oneLine("  tunnel not ready:\n  {\"error\": \"join failed\"}\n\n")
	if want := `tunnel not ready: {"error": "join failed"}`; got != want {
		t.Errorf("oneLine = %q, want %q", got, want)
	}
	// Truncated to 300 characters plus the ellipsis that says so.
	if n := utf8.RuneCountInString(oneLine(strings.Repeat("x", 1000))); n != 301 {
		t.Errorf("oneLine kept %d characters, want 301", n)
	}
	if got := oneLine(""); got != "" {
		t.Errorf("oneLine(\"\") = %q", got)
	}
}

// The daemon log is where the reason a join failed actually lands —
// tbot's diag endpoint only ever says "initializing" — so this reader
// has to find tbot's own last error and nothing else.
func TestLastTbotError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	log := strings.Join([]string{
		`2026/11/03 09:39:19 POST /v1/messages 200 req=12B resp=34B model=a in=1 out=2 cache_read=0 cache_write=0 0.3s`,
		`2026/11/03 09:40:25 tbot: 2026-11-03T09:40:25.000-04:00 ERRO [TBOT] something earlier`,
		`2026/11/03 09:40:29 tunnel(anthropic): health probe failed: health 503 (failures=7)`,
		`2026/11/03 09:40:30 tbot: Original Error: trace.aggregate could not lookup signer for public key`,
		`2026/11/03 09:40:31 POST /v1/messages 502 req=12B resp=99B model=? in=0 out=0 cache_read=0 cache_write=0 0.1s`,
	}, "\n")
	if err := os.WriteFile(path, []byte(log+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := lastTbotError(path)
	if want := "trace.aggregate could not lookup signer for public key"; got != want {
		t.Errorf("lastTbotError = %q, want %q", got, want)
	}

	// Nothing from tbot: the request log and the tunnel supervisor's
	// own lines are not tbot errors, and quoting them would send
	// someone chasing the wrong thing.
	quiet := filepath.Join(dir, "quiet.log")
	if err := os.WriteFile(quiet, []byte("2026/11/03 09:39:19 POST /v1/messages 200\n2026/11/03 09:40:29 tunnel(anthropic): health probe failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastTbotError(quiet); got != "" {
		t.Errorf("lastTbotError = %q, want \"\" when tbot logged no error", got)
	}

	// The journal's lines (journalctl -o cat) carry no prism timestamp.
	journal := "tbot: 2026-12-03T13:31:22.000-05:00 ERRO [TBOT:CA-R] rotation failed\nPOST /v1/messages 200 req=1B\n"
	if got := lastTbotErrorIn(journal); got != "2026-12-03T13:31:22.000-05:00 ERRO [TBOT:CA-R] rotation failed" {
		t.Errorf("lastTbotErrorIn(journal) = %q", got)
	}

	if got := lastTbotError(filepath.Join(dir, "absent.log")); got != "" {
		t.Errorf("lastTbotError on a missing file = %q, want \"\"", got)
	}

	// Only the tail of a large log is read, so an error in the last
	// window is still found while an ancient one is not.
	big := filepath.Join(dir, "big.log")
	var b strings.Builder
	b.WriteString("2026/11/03 00:00:00 tbot: Original Error: ancient failure\n")
	for b.Len() < 200<<10 {
		b.WriteString("2026/11/03 09:00:00 POST /v1/messages 200 req=1B resp=1B\n")
	}
	b.WriteString("2026/11/03 09:40:30 tbot: Original Error: recent failure\n")
	if err := os.WriteFile(big, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastTbotError(big); got != "recent failure" {
		t.Errorf("lastTbotError = %q, want the recent failure", got)
	}
}

// A model the gateway won't take is its configuration, not a fault: it
// must be told apart from every other refusal, or doctor fails a working
// machine and reset retries a 400 that will never change. The bodies are
// the gateway's own, captured from a tenant with no fallback configured.
func TestGatewayRefusedModel(t *testing.T) {
	const ok, no = true, false
	cases := []struct {
		name      string
		status    int
		body      string
		want      bool
		wantModel string
	}{
		{"omitted model, no fallback", 400,
			`{"type":"error","error":{"type":"invalid_request_error","message":"requested model \"\" is not supported"}}`, ok, ""},
		{"a named model that isn't served", 400,
			`{"type":"error","error":{"type":"invalid_request_error","message":"requested model \"claude-opus-5\" is not supported"}}`, ok, "claude-opus-5"},
		{"omitted model, with the list", 400,
			`{"type":"error","error":{"type":"invalid_request_error","message":"requested model \"\" is not supported. Use one of the allowed models instead: claude-opus-5-5, claude-sonnet-5"}}`, ok, ""},
		{"a named model, with the list", 400,
			`{"type":"error","error":{"type":"invalid_request_error","message":"requested model \"claude-opus-5\" is not supported. Use one of the allowed models instead: claude-opus-5-5, claude-sonnet-5"}}`, ok, "claude-opus-5"},
		{"another refusal that starts the same", 400,
			`{"error":{"message":"requested model \"x\" is not supported with this tool"}}`, no, ""},
		// %q escapes a quote inside the name; the name must come back whole.
		{"a name %q had to escape", 400,
			`{"type":"error","error":{"message":"requested model \"we\\\"ird\" is not supported"}}`, ok, `we"ird`},
		{"provider rejected the body", 400,
			`{"type":"error","error":{"type":"invalid_request_error","message":"the inference provider rejected the request as invalid"}}`, no, ""},
		// A model in the list that the provider won't run — the
		// half-deployed tenant — is a real problem and stays one.
		{"provider refused access", 403,
			`{"type":"error","error":{"type":"authentication_error","message":"the inference provider rejected the request due to authentication or authorization configuration"}}`, no, ""},
		{"right words, wrong status", 403,
			`{"type":"error","error":{"type":"invalid_request_error","message":"requested model \"\" is not supported"}}`, no, ""},
		{"quoted inside something longer", 400,
			`{"error":{"message":"upstream said: requested model \"x\" is not supported"}}`, no, ""},
		{"not JSON", 400, `requested model "" is not supported`, no, ""},
		{"served", 200, `{"model":"claude-sonnet-5"}`, no, ""},
	}
	for _, c := range cases {
		refused, got := gatewayRefusedModel(c.status, []byte(c.body))
		if got != c.want {
			t.Errorf("%s: refused = %v, want %v", c.name, got, c.want)
			continue
		}
		if got && refused.Model != c.wantModel {
			t.Errorf("%s: model = %q, want %q", c.name, refused.Model, c.wantModel)
		}
	}
}

// prism tbot reset waits up to 90s for inference, because a tunnel still
// coming up answers 502. A refused model answers the same 400 forever —
// a stale built-in default, or none on a gateway with no fallback — so
// the wait must end on the first one, and report it as a refusal so reset
// can count the rebuilt identity as working.
func TestWaitForInferenceStopsOnRefusedModel(t *testing.T) {
	for _, model := range []string{"claude-sonnet-5", ""} {
		calls := 0
		var sent map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			_ = json.NewDecoder(r.Body).Decode(&sent)
			name, _ := sent["model"].(string)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`,
				fmt.Sprintf("requested model %q is not supported", name))
		}))
		u, _ := url.Parse(srv.URL)
		port, _ := strconv.Atoi(u.Port())

		start := time.Now()
		_, err := waitForInference(port, model, 30*time.Second)
		srv.Close()
		var refused *modelRefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("model %q: err = %v, want a *modelRefusedError", model, err)
		}
		if refused.Model != model {
			t.Errorf("model %q: refusal names %q", model, refused.Model)
		}
		if got, _ := sent["model"].(string); got != model {
			t.Errorf("model %q: the probe sent model %q", model, got)
		}
		if calls != 1 {
			t.Errorf("model %q: gateway asked %d times, want 1 — the answer can't change", model, calls)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("model %q: took %s, waiting on a refusal that never clears", model, d)
		}
	}
}

// With auto_login the daemon logs in by itself when a beam needs it,
// so a lapsed login isn't a failure.
func TestCheckBeamWithAutoLoginAndNoLogin(t *testing.T) {
	newStatusTestEnv(t) // no tsh, so no login
	beamDaemon(t, beam.Status{Mode: config.BeamRequired})
	for _, mode := range []string{config.BeamRequired, config.BeamPreferred} {
		r := &report{out: io.Discard}
		checkBeam(r, &config.Config{BeamMode: mode, AutoLogin: true}, false)
		if r.count(statusFail)+r.count(statusWarn) > 0 {
			t.Errorf("mode %s: %+v, want no complaint", mode, r.checks)
		}
	}
}

// tbotReport runs doctor's tbot checks on a tbot directory holding sc, with
// a state file naming router and diag, and returns the report.
func tbotReport(t *testing.T, sc tbot.SidecarConfig, router, diag int) (*report, string) {
	t.Helper()
	root, _ := fakeTeleport(t, "")
	dir := filepath.Join(root, "tbot")
	if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := tbot.SaveSidecar(dir, &sc); err != nil {
		t.Fatal(err)
	}
	if err := writePlaceholderTbotYAML(dir, &sc); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	r := &report{out: &out}
	checkTbot(r, dir, &state.State{LocalPort: router, TbotDiagPort: diag})
	return r, out.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Doctor suggests a reset, which deletes the identity, only for something a
// reset fixes: not for a prism that isn't running, nor for a tunnel that
// can't come up because the cluster is out of reach.
func TestDoctorSuggestsAResetOnlyWhenItHelps(t *testing.T) {
	current, err := machineid.Current()
	if err != nil {
		t.Skipf("no machine id on this platform: %v", err)
	}
	listen := func(h http.HandlerFunc) int {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().(*net.TCPAddr).Port
	}
	notReady := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/readyz") {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}
	reachable := fmt.Sprintf("127.0.0.1:%d", listen(func(http.ResponseWriter, *http.Request) {}))
	unreachable := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	router := listen(func(http.ResponseWriter, *http.Request) {})
	local := tbot.LocalNames()
	chosen := tbot.Names{Bot: "prism-bot-mine", Role: "prism-bot-role-mine", Token: "prism-bot-token-mine"}

	for _, tt := range []struct {
		name         string
		names        tbot.Names
		proxy        string
		router, diag int
		reset        string // the reset it should suggest, "" for none
	}{
		{"not running", local, reachable, freePort(t), freePort(t), ""},
		{"cluster out of reach", local, unreachable, router, listen(notReady), ""},
		{"can't join", local, reachable, router, listen(notReady), "`prism tbot reset`"},
		{"can't join, names chosen by hand", chosen, reachable, router, listen(notReady),
			"`prism tbot reset --bot-name prism-bot-mine --role-name prism-bot-role-mine --token-name prism-bot-token-mine`"},
		{"not running, names chosen by hand", chosen, reachable, freePort(t), freePort(t), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, out := tbotReport(t, tbot.SidecarConfig{ProxyServer: tt.proxy, RegistrationSecret: "s", MachineID: current,
				BotLabel: tbot.MachineHash(current), BotName: tt.names.Bot, RoleName: tt.names.Role, TokenName: tt.names.Token}, tt.router, tt.diag)
			if got := r.suggestsReset(); got != (tt.reset != "") {
				t.Errorf("suggests a reset = %v, want %v:\n%s", got, tt.reset != "", out)
			}
			if tt.reset == "" && strings.Contains(out, "tbot reset") {
				t.Errorf("mentions a reset:\n%s", out)
			}
			if !strings.Contains(out, tt.reset) {
				t.Errorf("doesn't suggest %s:\n%s", tt.reset, out)
			}
			if !strings.Contains(out, "[ ok ] bot name") {
				t.Errorf("complains about the bot's name:\n%s", out)
			}
		})
	}
}
