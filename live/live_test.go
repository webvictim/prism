//go:build live && !windows

// Package live runs prism against a real cluster: real beams, real
// inference, real tokens. It is behind the `live` build tag so that
// `go test ./...` never runs it, and it skips unless told which cluster
// and which identity to use:
//
//	PRISM_LIVE_PROXY=fresh-beans.beams.sh:443
//	TELEPORT_IDENTITY_FILE=<a bot's tbot identity output>   (CI)
//	  or PRISM_LIVE_TELEPORT_HOME=<a scratch tsh login dir>  (by hand)
//
// Never point PRISM_LIVE_TELEPORT_HOME at ~/.tsh: give the test a login of
// its own (`TELEPORT_HOME=/tmp/x tsh login --proxy=…`), so nothing it does
// can start an SSO login in your browser or touch your profile.
//
// Optional: PRISM_LIVE_ANTHROPIC_MODEL, PRISM_LIVE_OPENAI_MODEL.
//
//	go test -tags live -v ./live/
package live

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var prismBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "prism-live-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	prismBin = filepath.Join(dir, "prism")
	cmd := exec.Command("go", "build", "-o", prismBin, "-ldflags=-X main.version=live", "../cmd/prism")
	cmd.Stderr = os.Stderr
	code := 1
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "live: build:", err)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t     *testing.T
	proxy string
	cfg   string
	port  int
	vars  []string
	seen  map[string]bool // beam UUIDs this test saw, removed at cleanup
}

func newEnv(t *testing.T) *env {
	t.Helper()
	proxy := os.Getenv("PRISM_LIVE_PROXY")
	idFile := os.Getenv("TELEPORT_IDENTITY_FILE")
	tshHome := os.Getenv("PRISM_LIVE_TELEPORT_HOME")
	if proxy == "" || (idFile == "" && tshHome == "") {
		t.Skip("set PRISM_LIVE_PROXY and TELEPORT_IDENTITY_FILE or PRISM_LIVE_TELEPORT_HOME to run against a real cluster")
	}
	if home, _ := os.UserHomeDir(); tshHome != "" && filepath.Clean(tshHome) == filepath.Join(home, ".tsh") {
		t.Fatal("PRISM_LIVE_TELEPORT_HOME is ~/.tsh: give the test a login of its own")
	}
	root, err := os.MkdirTemp("", "pl-") // short: unix socket paths
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	e := &env{
		t:     t,
		proxy: proxy,
		cfg:   filepath.Join(root, "config"),
		port:  freePort(t),
		seen:  map[string]bool{},
	}
	home := filepath.Join(root, "home")
	if idFile != "" {
		tshHome = filepath.Join(root, "tsh")
	}
	for _, d := range []string{home, e.cfg, tshHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e.vars = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + e.cfg,
		"TELEPORT_HOME=" + tshHome,
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + os.TempDir(),
		"PRISM_NO_DESKTOP_NOTIFY=1",
	}
	for _, k := range []string{"TELEPORT_IDENTITY_FILE", "TELEPORT_TOOLS_VERSION"} {
		if v, ok := os.LookupEnv(k); ok {
			e.vars = append(e.vars, k+"="+v)
		}
	}
	e.must("config", "set", "proxy", proxy)
	e.must("config", "set", "identity", "tsh")
	t.Cleanup(e.cleanup)
	return e
}

func (e *env) prism(args ...string) (string, string, error) {
	cmd := exec.Command(prismBin, args...)
	cmd.Env = e.vars
	cmd.Dir = filepath.Dir(e.cfg)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return out.String(), errb.String(), err
}

func (e *env) must(args ...string) string {
	e.t.Helper()
	out, errOut, err := e.prism(args...)
	if err != nil {
		e.t.Fatalf("prism %s: %v\n%s%s\ndaemon log:\n%s", strings.Join(args, " "), err, out, errOut, e.daemonLog())
	}
	return out
}

// cleanup ends the daemon's beams, including any a failed test never read
// the status of, stops the daemon, and removes every beam the test saw,
// so a failed run leaves nothing billing its owner.
func (e *env) cleanup() {
	_, _, _ = e.prism("beam", "end", "--all")
	_, _, _ = e.prism("down")
	for uuid := range e.seen {
		cmd := exec.Command("tsh", "--proxy="+e.proxy, "beams", "rm", uuid)
		cmd.Env = e.vars
		if out, err := cmd.CombinedOutput(); err != nil && !strings.Contains(string(out), "not found") {
			e.t.Logf("removing beam %s: %v: %s", uuid, err, out)
		}
	}
}

func (e *env) daemonLog() string {
	matches, _ := filepath.Glob(filepath.Join(e.cfg, "prism", "logs", "daemon-*.log"))
	var b strings.Builder
	for _, m := range matches {
		data, _ := os.ReadFile(m)
		b.Write(data)
	}
	return b.String()
}

// TestLiveTunnels is prism's everyday path: `prism up` in tsh mode, the
// two tunnels, and `prism test` sending one request to each app through
// the router.
func TestLiveTunnels(t *testing.T) {
	e := newEnv(t)
	e.up()
	_, errOut, err := e.prism("test",
		"--anthropic-model", cmp.Or(os.Getenv("PRISM_LIVE_ANTHROPIC_MODEL"), "claude-sonnet-5"),
		"--openai-model", cmp.Or(os.Getenv("PRISM_LIVE_OPENAI_MODEL"), "gpt-6-luna"))
	t.Log(errOut)
	if err != nil {
		t.Fatalf("prism test: %v\ndaemon log:\n%s", err, e.daemonLog())
	}
}

// TestLiveRefusedModel checks that prism still recognises Teleport refusing
// a model the cluster doesn't serve. The wording is Teleport's, and has
// changed before. It costs nothing: the refusal comes before any quota is
// reserved, and the breaker, set to open on the first charged refusal,
// must not count it.
func TestLiveRefusedModel(t *testing.T) {
	const model = "prism-no-such-model"
	e := newEnv(t)
	e.must("config", "set", "circuit_breaker_tokens", "1")
	e.up()
	for _, format := range []string{"anthropic", "openai-responses", "openai-completions"} {
		_, errOut, err := e.prism("test", "--format", format, "--model", model)
		t.Log(errOut)
		if err == nil {
			t.Errorf("%s: prism test passed with a model that doesn't exist", format)
		} else if !strings.Contains(errOut, "the gateway doesn't serve "+model) {
			t.Errorf("%s: prism didn't recognise the refusal; see proxyerr.RefusedModel", format)
		}
	}
	if out := e.must("breaker"); !strings.HasPrefix(out, "closed") {
		t.Errorf("the refusals counted towards the circuit breaker: %s", out)
	}
}

type laneStatus struct {
	Beam struct {
		UUID     string `json:"uuid"`
		Alias    string `json:"alias"`
		Requests int64  `json:"requests"`
	} `json:"beam"`
	Link string `json:"link"`
}

type beamStatus struct {
	Mode  string       `json:"mode"`
	Beams []laneStatus `json:"beams"`
}

func (e *env) beamStatus() beamStatus {
	e.t.Helper()
	var st beamStatus
	if err := json.Unmarshal([]byte(e.must("beam", "status", "--json")), &st); err != nil {
		e.t.Fatal(err)
	}
	for _, l := range st.Beams {
		e.seen[l.Beam.UUID] = true
	}
	return st
}

// TestLiveBeamTrial is `prism beam test`: a beam of its own, a forward,
// one request to each app, and the beam removed.
func TestLiveBeamTrial(t *testing.T) {
	e := newEnv(t)
	_, errOut, err := e.prism("beam", "test")
	t.Log(errOut)
	if err != nil || !strings.Contains(errOut, "beam test passed") {
		t.Fatalf("prism beam test: %v", err)
	}
}

// TestLiveRecordedSession is what a user in required mode gets: the
// daemon starts a beam for a session's first request, carries both
// APIs through it, and ends it on request.
func TestLiveRecordedSession(t *testing.T) {
	e := newEnv(t)
	e.must("config", "set", "beam_mode", "required")
	e.up()

	session := fmt.Sprintf("prism-live-%d", time.Now().UnixNano())
	anthropic := cmp.Or(os.Getenv("PRISM_LIVE_ANTHROPIC_MODEL"), "claude-sonnet-5")
	openai := cmp.Or(os.Getenv("PRISM_LIVE_OPENAI_MODEL"), "gpt-6-luna")
	e.post("/v1/messages", map[string]string{"X-Claude-Code-Session-Id": session},
		fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"Say hi."}]}`, anthropic))
	e.post("/v1/responses", map[string]string{"Session-Id": session},
		fmt.Sprintf(`{"model":%q,"input":"Say hi.","max_output_tokens":16}`, openai))

	st := e.beamStatus()
	if st.Mode != "required" {
		t.Errorf("mode %q", st.Mode)
	}
	var total int64
	for _, l := range st.Beams {
		total += l.Beam.Requests
		t.Logf("beam %s (%s): %d requests, %s", l.Beam.Alias, l.Beam.UUID, l.Beam.Requests, l.Link)
	}
	if len(st.Beams) == 0 || total < 2 {
		t.Fatalf("after two requests, beams %+v\ndaemon log:\n%s", st.Beams, e.daemonLog())
	}

	// End, then stop at once: the removal happens after the beams drain,
	// and `prism down` straight after used to leave them running.
	e.must("beam", "end", "--all")
	if st := e.beamStatus(); len(st.Beams) > 0 {
		t.Errorf("beams still listed after prism beam end: %+v", st.Beams)
	}
	_, downErr, err := e.prism("down")
	t.Log(downErr)
	if err != nil {
		t.Fatalf("prism down: %v", err)
	}
	ls := exec.Command("tsh", "--proxy="+e.proxy, "beams", "ls", "--format=json")
	ls.Env = e.vars
	out, err := ls.Output()
	if err != nil {
		t.Fatalf("tsh beams ls: %v", err)
	}
	for uuid := range e.seen {
		if strings.Contains(string(out), uuid) {
			t.Errorf("beam %s still running after prism beam end && prism down\ndaemon log:\n%s", uuid, e.daemonLog())
		}
	}
}

// up starts prism in tsh mode and waits for both tunnels: `prism up`
// returns once the router answers, a moment before tsh is listening.
func (e *env) up() {
	e.t.Helper()
	e.must("up", "--tsh", "--port", fmt.Sprint(e.port))
	b, err := os.ReadFile(filepath.Join(e.cfg, "prism", "state.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	var st struct {
		Anthropic int `json:"anthropic_port"`
		OpenAI    int `json:"openai_port"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		e.t.Fatal(err)
	}
	for _, p := range []int{st.Anthropic, st.OpenAI} {
		deadline := time.Now().Add(30 * time.Second)
		for {
			c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), time.Second)
			if err == nil {
				_ = c.Close()
				break
			}
			if time.Now().After(deadline) {
				e.t.Fatalf("tunnel on %d never came up\ndaemon log:\n%s", p, e.daemonLog())
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func (e *env) post(path string, headers map[string]string, body string) {
	e.t.Helper()
	req, err := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d%s", e.port, path), strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Generous: a beam start, a cold tunnel and a slow model all take time.
	resp, err := (&http.Client{Timeout: 3 * time.Minute}).Do(req)
	if err != nil {
		e.t.Fatalf("POST %s: %v\ndaemon log:\n%s", path, err, e.daemonLog())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("POST %s: %d %s\ndaemon log:\n%s", path, resp.StatusCode, b, e.daemonLog())
	}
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
