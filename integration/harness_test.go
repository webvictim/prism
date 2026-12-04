// Package integration runs the real prism binary against a fake cluster.
//
// Unit tests check prism's pieces; these check that they still meet:
// `prism up` starts a daemon, the daemon starts tunnels, the router sends
// a client's request through scrubbing to the right tunnel, the gateway's
// reply comes back with its usage recorded and logged, and `prism down`
// leaves nothing running. The cluster is faketsh (a tsh whose tunnels
// lead to fakeGateway) and the gateway, which runs in the test process
// so each test can see exactly what prism sent.
//
// Nothing here reaches a real cluster, a real tsh or the user's own
// prism: every test gets a scratch HOME, XDG_CONFIG_HOME and
// TELEPORT_HOME, a PATH with only the fakes ahead of the system
// directories, and a router port of its own.
package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	fakeProxyHost = "fake.example.com"
	fakeProxy     = fakeProxyHost + ":443"
)

// binDir holds prism and the fakes, built once for the whole run.
var binDir string

func TestMain(m *testing.M) {
	if runtime.GOOS == "windows" {
		// The daemon detaches with Unix sessions, and the fakes are
		// built for a Unix PATH. Windows gets vet and a build in CI.
		fmt.Println("integration: skipped on windows")
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "prism-integration-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binDir = dir
	code := 1
	if err := build(dir); err != nil {
		fmt.Fprintln(os.Stderr, "integration: build:", err)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func build(dir string) error {
	var flags []string
	if raceEnabled {
		// The daemon is where the concurrency is.
		flags = append(flags, "-race")
	}
	for _, b := range []struct{ out, pkg string }{
		{"prism", "../cmd/prism"},
		{"tsh", "./faketsh"},
	} {
		args := append([]string{"build", "-o", filepath.Join(dir, b.out)}, flags...)
		args = append(args, "-ldflags=-X main.version=integration", b.pkg)
		cmd := exec.Command("go", args...)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("go build %s: %w", b.pkg, err)
		}
	}
	return nil
}

// env is one test's machine: a scratch home, the fake cluster, and the
// port its router is on.
type env struct {
	t    *testing.T
	gw   *fakeGateway
	home string
	cfg  string
	port int
	pids string // where faketsh writes each tunnel's pid
	vars []string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// macOS caps a unix socket path near 104 bytes; t.TempDir's are long.
	root, err := os.MkdirTemp("", "pi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	e := &env{
		t:    t,
		gw:   newFakeGateway(t),
		home: filepath.Join(root, "home"),
		cfg:  filepath.Join(root, "config"),
		port: freePortRun(t),
	}
	e.pids = filepath.Join(root, "pids")
	for _, d := range []string{e.home, e.cfg, e.pids, filepath.Join(root, "tsh")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e.vars = []string{
		"HOME=" + e.home,
		"XDG_CONFIG_HOME=" + e.cfg,
		"TELEPORT_HOME=" + filepath.Join(root, "tsh"),
		"PATH=" + binDir + ":/usr/bin:/bin",
		"TMPDIR=" + os.TempDir(),
		"PRISM_FAKE_GATEWAY=" + e.gw.URL(),
		"PRISM_FAKE_TSH_PIDS=" + e.pids,
	}
	if v := os.Getenv("GORACE"); v != "" {
		e.vars = append(e.vars, "GORACE="+v)
	}
	t.Cleanup(e.stop)
	return e
}

// prism runs a prism command to completion.
func (e *env) prism(args ...string) (stdout, stderr string, err error) {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(binDir, "prism"), args...)
	cmd.Env = e.vars
	cmd.Dir = e.home
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

// mustPrism runs a prism command that has to succeed.
func (e *env) mustPrism(args ...string) string {
	e.t.Helper()
	out, errOut, err := e.prism(args...)
	if err != nil {
		e.t.Fatalf("prism %s: %v\nstdout:\n%s\nstderr:\n%s\ndaemon log:\n%s",
			strings.Join(args, " "), err, out, errOut, e.daemonLog())
	}
	return out
}

// up starts prism in tsh mode and waits for both tunnels.
func (e *env) up() {
	e.t.Helper()
	e.mustPrism("up", "--proxy", fakeProxy, "--port", fmt.Sprint(e.port))
	st := e.state()
	for _, p := range []int{st.AnthropicPort, st.OpenAIPort} {
		if !waitDial(p, 10*time.Second) {
			e.t.Fatalf("tunnel on %d never came up\ndaemon log:\n%s", p, e.daemonLog())
		}
	}
}

type stateFile struct {
	LocalPort     int `json:"local_port"`
	AnthropicPort int `json:"anthropic_port"`
	OpenAIPort    int `json:"openai_port"`
	DaemonPID     int `json:"daemon_pid"`
}

func (e *env) statePath() string { return filepath.Join(e.cfg, "prism", "state.json") }

func (e *env) state() stateFile {
	e.t.Helper()
	b, err := os.ReadFile(e.statePath())
	if err != nil {
		e.t.Fatalf("read state: %v", err)
	}
	var s stateFile
	if err := json.Unmarshal(b, &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// stop makes sure no daemon outlives its test, whatever the test did.
func (e *env) stop() {
	b, err := os.ReadFile(e.statePath())
	if err != nil {
		return
	}
	var s stateFile
	if json.Unmarshal(b, &s) != nil || s.DaemonPID == 0 {
		return
	}
	_, _, _ = e.prism("down")
	if alive(s.DaemonPID) {
		_ = syscall.Kill(s.DaemonPID, syscall.SIGKILL)
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// daemonLog is everything the daemon has logged, for failure messages
// and for checking the request log.
func (e *env) daemonLog() string {
	dir := filepath.Join(e.cfg, "prism", "logs")
	ents, _ := os.ReadDir(dir)
	var b strings.Builder
	for _, ent := range ents {
		if strings.HasSuffix(ent.Name(), ".log") {
			data, _ := os.ReadFile(filepath.Join(dir, ent.Name()))
			b.Write(data)
		}
	}
	return b.String()
}

// logLine waits for the daemon to log a line containing every part, and
// returns it. The request line is written once the reply has finished,
// which can be just after the client has read it.
func (e *env) logLine(parts ...string) string {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sc := bufio.NewScanner(strings.NewReader(e.daemonLog()))
		for sc.Scan() {
			if containsAll(sc.Text(), parts) {
				return sc.Text()
			}
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("no daemon log line with %q\nlog:\n%s", parts, e.daemonLog())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// post sends a JSON body to the router as a client would: with the
// dummy credential prism hands out, which must not reach the gateway.
func (e *env) post(path string, body any, header ...string) (*http.Response, []byte) {
	e.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", e.port, path), bytes.NewReader(b))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer teleport")
	req.Header.Set("X-Api-Key", "teleport")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if req.Header.Get("Host") != "" {
		req.Host = req.Header.Get("Host")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

// freePortRun finds a port with the three after it free too, since
// `prism up` puts the tunnels just above the router.
func freePortRun(t *testing.T) int {
	t.Helper()
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		if p > 65000 {
			continue
		}
		ok := true
		for i := 1; i <= 3; i++ {
			c, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p+i))
			if err != nil {
				ok = false
				break
			}
			_ = c.Close()
		}
		if ok {
			return p
		}
	}
	t.Fatal("no run of four free ports")
	return 0
}

func waitDial(port int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func (e *env) url(path string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", e.port, path) }
