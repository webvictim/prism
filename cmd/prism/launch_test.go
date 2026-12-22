package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/state"
)

// Claude Code refuses to start on a custom header that isn't ASCII, which
// every launch from such a directory gave it.
func TestLaunchFromANonASCIIDirectory(t *testing.T) {
	sb := newSandbox(t)
	sb.running(t)
	dir := filepath.Join(t.TempDir(), "проект")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	sb.fake(t, "claude", `printf '%s' "$ANTHROPIC_CUSTOM_HEADERS"`+"\n")
	sb.fake(t, "codex", `[ "$1" = debug ] && exit 1; printf '%s' "$*"`+"\n")
	for _, tool := range []string{"claude", "codex"} {
		run := sb.prism(t, true, tool)
		if !strings.Contains(run.stdout, "%D0%BF%D1%80%D0%BE%D0%B5%D0%BA%D1%82") {
			t.Errorf("%s wasn't given the directory, encoded: %q\n%s", tool, run.stdout, run.stderr)
		}
		for _, r := range run.stdout {
			if r > '~' {
				t.Errorf("%s got a header that isn't ASCII: %q", tool, run.stdout)
				break
			}
		}
	}
}

func TestToolKilledByASignal(t *testing.T) {
	sb := newSandbox(t)
	sb.running(t)
	sb.fake(t, "kid", "kill -TERM $$\n")
	if run := sb.prism(t, true, "exec", "kid"); run.code != 143 {
		t.Errorf("exit %d for a tool killed by SIGTERM, want a shell's 143\n%s", run.code, run.stderr)
	}
	sb.fake(t, "kid", "exit 7\n")
	if run := sb.prism(t, true, "exec", "kid"); run.code != 7 {
		t.Errorf("exit %d, want the tool's 7", run.code)
	}
}

// interruptScript runs its arguments either on a terminal of their own, where
// it types Ctrl-C, or without one, where it sends SIGINT to prism alone. It
// prints what they printed.
const interruptScript = `
import os, pty, signal, subprocess, sys
if sys.argv[1] == "terminal":
    pid, fd = pty.fork()
    if pid == 0:
        os.execv(sys.argv[2], sys.argv[2:])
    interrupt = lambda: os.write(fd, b"\x03")
else:
    p = subprocess.Popen(sys.argv[2:], stdout=subprocess.PIPE, start_new_session=True)
    fd = p.stdout.fileno()
    interrupt = lambda: p.send_signal(signal.SIGINT)
out, sent = b"", False
while True:
    try:
        b = os.read(fd, 1024)
    except OSError:
        break
    if not b:
        break
    out += b
    if b"ready" in out and not sent:
        sent = True
        interrupt()
sys.stdout.write(out.decode())
`

// A Ctrl-C reaches the tool once: the terminal sends it to the tool as well
// as to prism, and prism used to pass its own on too. A SIGINT sent to prism
// where there's no terminal still reaches the tool.
func TestInterruptReachesTheToolOnce(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3 for a terminal")
	}
	sb := newSandbox(t)
	sb.running(t)
	// Not a shell: it runs its trap once for two signals close together.
	sb.fake(t, "kid", `exec "`+python+`" -c '
import signal, time
n = 0
def count(*_):
    global n
    n += 1
signal.signal(signal.SIGINT, count)
print("ready", flush=True)
end = time.time() + 1.5
while time.time() < end:
    time.sleep(0.01)
print("interrupts=%d" % n, flush=True)
'
`)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, how := range []string{"terminal", "none"} {
		cmd := exec.Command(python, "-c", interruptScript, how, self, "exec", "kid")
		cmd.Env = append(sb.env, "PRISM_QUIET=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "interrupts=1") {
			t.Errorf("%s: %v, want interrupts=1:\n%s", how, err, out)
		}
	}
}

// A tool behind a wrapper whose child lives on doesn't hold a launch up.
func TestHelperCommandsKeepToTheirLimit(t *testing.T) {
	sb := newSandbox(t)
	sb.fake(t, "tool", `sleep 20 &
echo '{"loggedIn":true,"authMethod":"claude.ai","models":[{"slug":"m"}]}'
`)
	bin := filepath.Join(sb.bin, "tool")
	start := time.Now()
	if login, err := claudeLoginStatus(bin, os.Environ()); err != nil || !login.LoggedIn {
		t.Errorf("claude's login: %+v %v", login, err)
	}
	if c, err := loadCodexModelCatalog(bin, 1, os.Environ()); err != nil || len(c.Models) != 1 {
		t.Errorf("codex's models: %+v %v", c, err)
	}
	reloadOpencode(bin, os.Environ())
	if _, err := runPiModelsCheck(bin, []byte("{}")); err != nil {
		t.Errorf("pi's check: %v", err)
	}
	if took := time.Since(start); took > 12*time.Second {
		t.Errorf("took %s: they waited for the wrapper's child", took)
	}
}

// Pi reads comments and trailing commas in models.json. prism doesn't, which
// is no reason to keep Pi from starting, or to touch the file.
func TestPiStartsWithACommentInItsModels(t *testing.T) {
	dir := t.TempDir()
	writePiStore(t, dir)
	path := filepath.Join(dir, "models.json")
	const body = "{\n  // mine\n  \"providers\": {},\n}\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := preparePiForLaunch(dir, 7331, false, true, "", nil, func(bool) error { return nil })
	if err != nil {
		t.Errorf("the launch stopped: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != body {
		t.Errorf("the file changed: %s", b)
	}
}

// What the user set on prism's own providers survives a launch.
func TestPiKeepsSettingsOnPrismsProviders(t *testing.T) {
	dir := t.TempDir()
	writePiStore(t, dir)
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, []byte(`{"providers":{"prism-anthropic":{"baseUrl":"http://old","headers":{"X-Team":"a"},
	  "modelOverrides":{"claude-x":{"name":"Mine"}},"models":[{"id":"claude-x"}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &viaPrismSource{Anthropic: []string{"claude-x"}, Warn: os.Stderr}
	if _, err := writePiModelsConfig(dir, 7331, false, "", "", src, false); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Providers map[string]struct {
			BaseURL        string            `json:"baseUrl"`
			Headers        map[string]string `json:"headers"`
			ModelOverrides map[string]any    `json:"modelOverrides"`
		} `json:"providers"`
	}
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	p := got.Providers["prism-anthropic"]
	if p.BaseURL != "http://127.0.0.1:7331" || p.Headers["X-Team"] != "a" || p.ModelOverrides["claude-x"] == nil {
		t.Errorf("prism-anthropic after a launch: %+v\n%s", p, b)
	}
}

// writePiStore gives dir a Pi model catalog with one model per provider.
func writePiStore(t *testing.T, dir string) {
	t.Helper()
	const store = `{"anthropic":{"models":[{"id":"claude-a","api":"anthropic-messages"}]},
	  "openai":{"models":[{"id":"gpt-a","api":"openai-responses"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "models-store.json"), []byte(store), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The CA's path goes into a shell's eval, so it is quoted, and the lowercase
// proxy variable some clients prefer is cleared, as `prism claude` does.
func TestEnvForwardProxyIsSafeToEval(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "John Smith"))
	if err := config.Save(&config.Config{ClaudeForwardProxyMode: true, ClaudeAuth: claudeAuthToken}); err != nil {
		t.Fatal(err)
	}
	if err := state.Save(&state.State{LocalPort: 7331, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var exports strings.Builder
	if err := printEnv(&exports, false); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", `eval "$EXPORTS"; printf '%s|%s' "$NODE_EXTRA_CA_CERTS" "$https_proxy"`)
	cmd.Env = []string{"EXPORTS=" + exports.String(), "https_proxy=http://corp:3128"}
	out, err := cmd.Output()
	dir, _ := config.Dir()
	if got := string(out); err != nil || !strings.HasPrefix(got, dir) || !strings.HasSuffix(got, "|") {
		t.Errorf("a shell got %q (%v), want a path in %q and no https_proxy", got, err, dir)
	}
}
