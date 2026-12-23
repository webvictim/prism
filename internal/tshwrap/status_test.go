//go:build !windows

package tshwrap

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// With a live login, `tsh status` prints it and then connects to the
// cluster, which on a dead network hangs. Everything else it can say comes
// with an exit, and keeps its meaning.
func TestStatusJSONDoesNotWaitForTheCluster(t *testing.T) {
	profile := func(until time.Time) string {
		return fmt.Sprintf(`echo '{"active":{"cluster":"c","username":"u","valid_until":%q},"profiles":[]}'`, until.UTC().Format(time.RFC3339))
	}
	live, lapsed := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	for _, tt := range []struct {
		name, script   string
		loggedIn, fail bool
	}{
		{"live, then the cluster doesn't answer", profile(live) + "\nexec sleep 30", true, false},
		{"live, behind a wrapper", "(" + profile(live) + "; sleep 30)", true, false},
		{"expired", profile(lapsed) + "\necho 'ERROR: Active profile expired.' >&2\nexit 1", false, false},
		{"no login", "echo 'ERROR: Not logged in.' >&2\nexit 1", false, false},
		{"no active profile", `echo '{"profiles":[]}'`, false, false},
		{"broken", "echo 'ERROR: disk on fire' >&2\nexit 1", false, true},
		{"not JSON", "echo hello", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tsh"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":/usr/bin:/bin")
			start := time.Now()
			st, err := StatusJSON()
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %s", took)
			}
			if (err != nil) != tt.fail || (err == nil && st.LoggedIn() != tt.loggedIn) {
				t.Errorf("got %+v, %v", st, err)
			}
		})
	}
}
