//go:build !windows

package integration

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// centralProxy is prism's own centralCluster, read from its source, so
// the address is written in one place only.
var centralProxy = func() string {
	f, err := parser.ParseFile(token.NewFileSet(), "../cmd/prism/move.go", nil, 0)
	if err != nil {
		panic(err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			if len(v.Names) == 1 && v.Names[0].Name == "centralCluster" {
				s, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
				if err != nil {
					panic(err)
				}
				return s
			}
		}
	}
	panic("centralCluster not found in cmd/prism/move.go")
}()

// centralHost is centralProxy as someone would type it.
var centralHost, _, _ = strings.Cut(centralProxy, ":")

// TestMove drives `prism move` from a running tsh-mode prism on one
// cluster to another: the checks that must leave everything as it was,
// then the switch itself.
func TestMove(t *testing.T) {
	e := newEnv(t)
	e.up()
	configPath := filepath.Join(e.cfg, "prism", "config.json")
	readConfig := func() map[string]any {
		t.Helper()
		b, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]any
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	unchanged := func(t *testing.T, before map[string]any, pid int) {
		t.Helper()
		if after := readConfig(); !mapsEqual(before, after) {
			t.Errorf("config changed: %v → %v", before, after)
		}
		if got := e.state().DaemonPID; got != pid {
			t.Errorf("daemon restarted (%d → %d) by a move that didn't happen", pid, got)
		}
	}
	pid := e.state().DaemonPID
	before := readConfig()

	t.Run("dry run prints the plan and changes nothing", func(t *testing.T) {
		_, errOut, err := e.prism("move", "https://"+centralHost+"/web", "--dry-run")
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		for _, want := range []string{fakeProxy + " → " + centralProxy, "off → required", "--dry-run, nothing was changed"} {
			if !strings.Contains(errOut, want) {
				t.Errorf("plan doesn't say %q:\n%s", want, errOut)
			}
		}
		unchanged(t, before, pid)
	})

	t.Run("without a terminal it wants --yes", func(t *testing.T) {
		_, errOut, err := e.prism("move", centralHost)
		if err == nil || !strings.Contains(errOut, "--yes") {
			t.Fatalf("err %v:\n%s", err, errOut)
		}
		unchanged(t, before, pid)
	})

	t.Run("no login on the new cluster changes nothing", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.loggedOutOf = []string{centralProxy} })
		defer e.gw.configure(func(c *gatewayConfig) { c.loggedOutOf = nil })
		_, errOut, err := e.prism("move", centralHost, "--yes", "--no-test")
		if err == nil || !strings.Contains(errOut, "tsh login --proxy="+centralProxy) ||
			!strings.Contains(errOut, "nothing was changed") {
			t.Fatalf("err %v:\n%s", err, errOut)
		}
		unchanged(t, before, pid)
	})

	t.Run("no Beams on the new cluster changes nothing", func(t *testing.T) {
		e.gw.configure(func(c *gatewayConfig) { c.beamsRefused = true })
		defer e.gw.configure(func(c *gatewayConfig) { c.beamsRefused = false })
		_, errOut, err := e.prism("move", centralHost, "--yes", "--no-test")
		if err == nil || !strings.Contains(errOut, "[3/7] can't use Beams") || !strings.Contains(errOut, "nothing was changed") {
			t.Fatalf("err %v:\n%s", err, errOut)
		}
		unchanged(t, before, pid)
	})

	t.Run("the move", func(t *testing.T) {
		calls := len(e.gw.TshCalls())
		_, errOut, err := e.prism("move", centralHost, "--yes", "--no-test")
		if err != nil {
			t.Fatalf("%v\n%s\ndaemon log:\n%s", err, errOut, e.daemonLog())
		}
		c := readConfig()
		if c["proxy"] != centralProxy || c["identity"] != "tsh" || c["beam_mode"] != "required" {
			t.Errorf("config after the move = %v", c)
		}
		if b, err := os.ReadFile(configPath + ".bak"); err != nil || !strings.Contains(string(b), fakeProxy) {
			t.Errorf("no backup of the old config: %v", err)
		}
		st := e.state()
		if st.LocalPort != e.port || st.DaemonPID == pid {
			t.Errorf("state after the move: port %d (want %d), pid %d (was %d)", st.LocalPort, e.port, st.DaemonPID, pid)
		}
		if !strings.Contains(errOut, "beam_mode required") || !strings.Contains(errOut, "To go back") {
			t.Errorf("move output:\n%s", errOut)
		}
		// Every tsh call from the move on names the new cluster, except
		// stopping the old daemon, which logs out of the old cluster's apps
		// (and would remove its leftover beams there).
		for _, call := range e.gw.TshCalls()[calls:] {
			want := centralProxy
			if slices.Contains(call, "logout") {
				want = fakeProxy
			}
			if !slices.Contains(call, "--proxy="+want) {
				t.Errorf("tsh %q isn't aimed at %s", call, want)
			}
		}
		if b, err := os.ReadFile(filepath.Join(e.cfg, "prism", "models.json")); err != nil || !strings.Contains(string(b), "claude-opus-5-5") {
			t.Errorf("models cache not written from the new cluster: %v", err)
		}
		// Recording is on: the fake cluster can't start a beam, so a
		// request is refused rather than sent unrecorded.
		resp, body := e.post("/v1/messages", claudeCodeRequest())
		if resp.StatusCode == http.StatusOK || !strings.Contains(string(body), "request not sent") {
			t.Errorf("after the move a request got %d: %s", resp.StatusCode, body)
		}
	})

	t.Run("moving again is a no-op", func(t *testing.T) {
		_, errOut, err := e.prism("move", centralProxy)
		if err != nil || !strings.Contains(errOut, "Nothing to do") {
			t.Fatalf("err %v:\n%s", err, errOut)
		}
	})
}

func mapsEqual(a, b map[string]any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// TestMoveElsewhereKeepsSettings moves to a cluster that isn't the central
// tenant: only the cluster and the login change. Recording stays off, so
// Beams aren't even asked about (the cluster refuses them here), and
// beam_roles stays as it was.
func TestMoveElsewhereKeepsSettings(t *testing.T) {
	const other = "my-tenant.example.com:443"
	e := newEnv(t)
	e.mustPrism("config", "set", "beam_roles", "beam-user")
	e.up()
	e.gw.configure(func(c *gatewayConfig) { c.beamsRefused = true })
	_, errOut, err := e.prism("move", "my-tenant.example.com", "--yes")
	if err != nil {
		t.Fatalf("%v\n%s\ndaemon log:\n%s", err, errOut, e.daemonLog())
	}
	b, err := os.ReadFile(filepath.Join(e.cfg, "prism", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c["proxy"] != other || c["identity"] != "tsh" || c["beam_mode"] != "off" {
		t.Errorf("config after the move = %v", c)
	}
	if roles, _ := c["beam_roles"].([]any); len(roles) != 1 || roles[0] != "beam-user" {
		t.Errorf("beam_roles after the move = %v", c["beam_roles"])
	}
	if !strings.Contains(errOut, "Beams not checked") || !strings.Contains(errOut, "beam_mode=off (unchanged)") {
		t.Errorf("move output:\n%s", errOut)
	}
	// Not recording, so a request goes straight through the tunnels, which
	// the move has just restarted.
	e.waitTunnels()
	resp, body := e.post("/v1/messages", claudeCodeRequest())
	if resp.StatusCode != http.StatusOK {
		t.Errorf("after the move a request got %d: %s", resp.StatusCode, body)
	}
}
