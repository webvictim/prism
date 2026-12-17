package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/router"
	"github.com/webvictim/prism/internal/state"
)

// The sandbox case: prism-rc linked and run, prism upgraded beside it,
// so `brew upgrade prism` brings a release this machine never runs.
func TestCheckBrewFormulas(t *testing.T) {
	cellar := filepath.Join(t.TempDir(), "Cellar")
	mk := func(formula, ver string) string {
		bin := filepath.Join(cellar, formula, ver, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(bin, "prism")
		if err := os.WriteFile(exe, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		return exe
	}
	rc := mk("prism-rc", "1.0.0-rc.1")

	r := &report{out: io.Discard}
	checkBrewFormulas(r, rc)
	if len(r.checks) != 0 {
		t.Fatalf("one formula installed: got %+v, want no line", r.checks)
	}

	mk("prism", "1.1.0")
	r = &report{out: io.Discard}
	checkBrewFormulas(r, rc)
	if r.count(statusWarn) != 1 {
		t.Fatalf("both installed: got %+v, want one warning", r.checks)
	}
	c := r.checks[0]
	for _, want := range []string{"prism-rc 1.0.0-rc.1", "prism 1.1.0 is installed but not run"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("detail %q lacks %q", c.Detail, want)
		}
	}
	if !strings.Contains(c.Fix, "brew uninstall prism`") || !strings.Contains(c.Fix, "brew link prism") {
		t.Errorf("fix %q should offer both ways out", c.Fix)
	}

	// A symlinked path, as on macOS's PATH, resolves to the Cellar.
	link := filepath.Join(t.TempDir(), "prism")
	if err := os.Symlink(rc, link); err != nil {
		t.Fatal(err)
	}
	r = &report{out: io.Discard}
	checkBrewFormulas(r, link)
	if r.count(statusWarn) != 1 {
		t.Errorf("through a symlink: got %+v, want one warning", r.checks)
	}

	// Not a brew install at all.
	r = &report{out: io.Discard}
	checkBrewFormulas(r, "/usr/local/bin/prism")
	if len(r.checks) != 0 {
		t.Errorf("non-brew binary: got %+v", r.checks)
	}
}

func TestCheckDaemonVersion(t *testing.T) {
	for _, tc := range []struct {
		daemon string
		want   string // "" means no line
	}{
		{"1.1.1", ""},
		{"1.1.0", "the daemon runs prism 1.1.0, but this binary is 1.1.1"},
		{"", "an older prism that doesn't report its version"},
	} {
		r := &report{out: io.Discard}
		checkDaemonVersion(r, tc.daemon, "1.1.1", true)
		if tc.want == "" {
			if len(r.checks) != 0 {
				t.Errorf("daemon %q: got %+v, want no line", tc.daemon, r.checks)
			}
			continue
		}
		if r.count(statusWarn) != 1 || !strings.Contains(r.checks[0].Detail, tc.want) {
			t.Errorf("daemon %q: got %+v, want a warning with %q", tc.daemon, r.checks, tc.want)
		}
	}
}

// The version comes back with an unhealthy reply too: an expired login
// is exactly when an old daemon is worth naming.
func TestRouterHealthReportsVersion(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(router.VersionHeader, "9.9.9")
			w.WriteHeader(code)
		}))
		u, _ := url.Parse(srv.URL)
		port, _ := strconv.Atoi(u.Port())
		got, err := routerHealth(port)
		srv.Close()
		if got != "9.9.9" {
			t.Errorf("status %d: version %q, want 9.9.9", code, got)
		}
		if (err != nil) != (code != http.StatusOK) {
			t.Errorf("status %d: err %v", code, err)
		}
	}
}

// tsh mode with no login: the tunnels are stopped on purpose, so the
// daemon's 503 is reported as that, not as a failure of its own, and the
// beam line doesn't repeat the login's failure.
func TestDoctorWithoutLoginSkipsWhatNeedsIt(t *testing.T) {
	newStatusTestEnv(t) // no tsh, so no login
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(router.VersionHeader, version)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	s := &state.State{LocalPort: port}

	r := &report{out: io.Discard}
	checkDaemon(r, s, true)
	if len(r.checks) != 1 || r.checks[0].Status != statusInfo || !strings.Contains(r.checks[0].Detail, "stopped until you log in") {
		t.Errorf("no login: got %+v, want one info line about the stopped tunnels", r.checks)
	}

	r = &report{out: io.Discard}
	checkDaemon(r, s, false)
	if r.count(statusFail) != 1 {
		t.Errorf("logged in: got %+v, want the 503 to fail", r.checks)
	}

	r = &report{out: io.Discard}
	checkBeam(r, &config.Config{BeamMode: config.BeamRequired}, true)
	if r.count(statusFail)+r.count(statusWarn) != 0 || !strings.Contains(r.checks[0].Detail, skippedNoLogin) {
		t.Errorf("beam with no login: got %+v, want it skipped", r.checks)
	}
}
