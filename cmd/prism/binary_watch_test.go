package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newWatch writes content to a fresh binary path and starts a watch on it.
func newWatch(t *testing.T, content string) (*binaryWatch, string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "prism")
	if err := os.WriteFile(bin, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	running, err := readBinaryFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	return &binaryWatch{path: bin, running: running}, bin
}

// replaceFile puts content at path the way most installers do: a new
// file renamed over the old one.
func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	next := path + ".new"
	if err := os.WriteFile(next, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

func checks(w *binaryWatch, n int) []bool {
	out := make([]bool, n)
	for i := range out {
		_, out[i] = w.check()
	}
	return out
}

// A replacement counts only once a second check sees it unchanged.
func TestBinaryWatchNeedsTwoChecks(t *testing.T) {
	w, bin := newWatch(t, "v1")
	if _, ok := w.check(); ok {
		t.Fatal("unchanged binary read as replaced")
	}
	replaceFile(t, bin, "v2")
	if got := checks(w, 2); got[0] || !got[1] {
		t.Fatalf("checks after a replacement = %v, want [false true]", got)
	}
}

// A file still being written, here growing in place between checks, keeps
// the watch waiting until it stops changing.
func TestBinaryWatchWaitsWhileTheFileChanges(t *testing.T) {
	w, bin := newWatch(t, "v1")
	if err := os.WriteFile(bin, []byte("v2-part"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.check(); ok {
		t.Fatal("restart on the first check")
	}
	if err := os.WriteFile(bin, []byte("v2-part-and-the-rest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := checks(w, 2); got[0] || !got[1] {
		t.Fatalf("checks after the file settled = %v, want [false true]", got)
	}
}

// The same bytes are not an upgrade: not a new file with identical
// contents (a reinstall), and not a touch (`go build` with nothing to
// rebuild updates the mtime only).
func TestBinaryWatchIgnoresTheSameBytes(t *testing.T) {
	w, bin := newWatch(t, "v1")
	replaceFile(t, bin, "v1")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(bin, later, later); err != nil {
		t.Fatal(err)
	}
	for i, ok := range checks(w, 3) {
		if ok {
			t.Fatalf("check %d: identical bytes read as an upgrade", i)
		}
	}
}

// A missing path is not a reason to restart, and forgets a replacement
// seen before it went missing: the file that comes back has to be seen
// twice again.
func TestBinaryWatchMissingPathResetsPending(t *testing.T) {
	w, bin := newWatch(t, "v1")
	replaceFile(t, bin, "v2")
	if _, ok := w.check(); ok {
		t.Fatal("restart on the first check")
	}
	if err := os.Rename(bin, bin+".away"); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.check(); ok {
		t.Fatal("restart for a missing binary")
	}
	if err := os.Rename(bin+".away", bin); err != nil {
		t.Fatal(err)
	}
	if got := checks(w, 2); got[0] || !got[1] {
		t.Fatalf("checks after the path came back = %v, want [false true]", got)
	}
}

// Homebrew upgrades by repointing a directory symlink and deleting the old
// keg. The watched path goes through the symlink, so the check sees the
// new keg's binary.
func TestBinaryWatchFollowsASwappedSymlink(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"1", "2"} {
		keg := filepath.Join(dir, "Cellar", "prism", v, "bin")
		if err := os.MkdirAll(keg, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keg, "prism"), []byte("v"+v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "opt"), 0o755); err != nil {
		t.Fatal(err)
	}
	opt := filepath.Join(dir, "opt", "prism")
	if err := os.Symlink(filepath.Join("..", "Cellar", "prism", "1"), opt); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(opt, "bin", "prism")
	running, err := readBinaryFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	w := binaryWatch{path: bin, running: running}

	if err := os.Remove(opt); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "Cellar", "prism", "2"), opt); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "Cellar", "prism", "1")); err != nil {
		t.Fatal(err)
	}
	if got := checks(&w, 2); got[0] || !got[1] {
		t.Fatalf("checks after a brew-style upgrade = %v, want [false true]", got)
	}
}

func TestRunsAsPrism(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		script string
		ok     bool
	}{
		"prism":    {"#!/bin/sh\necho 'prism v9.9.9'\n", true},
		"fails":    {"#!/bin/sh\nexit 1\n", false},
		"stranger": {"#!/bin/sh\necho hello\n", false},
		"garbage":  {"\x00\x01not a program", false},
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(tc.script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := runsAsPrism(context.Background(), p); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

func TestCgroupInUnit(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          bool
	}{
		{"v2 service", "0::/user.slice/user-1000.slice/user@1000.service/app.slice/prism.service\n", true},
		{"v1 service", "12:pids:/user.slice\n1:name=systemd:/user.slice/user-1000.slice/user@1000.service/prism.service\n0::/\n", true},
		{"another unit", "0::/user.slice/user-1000.slice/user@1000.service/app.slice/tmux.service\n", false},
		{"a scope", "0::/user.slice/user-1000.slice/session-4.scope\n", false},
		{"system unit", "0::/system.slice/prism.service\n", false},
		{"prefix only", "0::/user.slice/user-1000.slice/user@1000.service/app.slice/myprism.service\n", false},
	} {
		if got := cgroupInUnit(tc.content, "prism.service"); got != tc.want {
			t.Errorf("%s: cgroupInUnit = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// scriptWatch starts a supervised watch on an executable shell script
// that answers `version` with the given line, standing in for a prism
// binary. auto_restart is on, nothing is in flight, and restarts are
// counted in *restarts.
func scriptWatch(t *testing.T, versionLine string) (*binaryWatch, string, *stepLog, *int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts")
	}
	w, bin := newWatch(t, "#!/bin/sh\necho '"+versionLine+"'\n")
	l, restarts := &stepLog{}, new(int)
	w.logf = l.logf
	w.supervised = true
	w.autoRestart = func() bool { return true }
	w.busy = func() int64 { return 0 }
	w.restart = func() error { *restarts++; return nil }
	w.poll, w.within = time.Millisecond, 50*time.Millisecond
	return w, bin, l, restarts
}

type stepLog struct{ lines []string }

func (l *stepLog) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

// Run directly (no service), a replaced binary is only reported.
func TestStepUnsupervisedOnlyLogs(t *testing.T) {
	w, bin, l, restarts := scriptWatch(t, "prism v1")
	w.supervised = false
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	if w.step(context.Background()) || !w.step(context.Background()) {
		t.Fatal("unsupervised watch didn't end at the second check")
	}
	if *restarts != 0 || len(l.lines) != 1 || !strings.Contains(l.lines[0], "prism down && prism up") {
		t.Fatalf("restarts=%d log=%q", *restarts, l.lines)
	}
}

// Under the service, a replacement that runs gets one restart.
func TestStepRestartsOnceWhenTheBinaryRuns(t *testing.T) {
	w, bin, l, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	if w.step(context.Background()) {
		t.Fatal("restart at the first check")
	}
	if !w.step(context.Background()) || *restarts != 1 {
		t.Fatalf("second check: restarts=%d log=%q", *restarts, l.lines)
	}
}

// A replacement that doesn't run leaves the daemon where it is, is logged
// once however often it is retried, and doesn't stop a later fix from
// being picked up.
func TestStepStaysOnABinaryThatDoesntRun(t *testing.T) {
	w, bin, l, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\nexit 1\n")
	for i := range 6 {
		if w.step(context.Background()) {
			t.Fatalf("check %d: watch ended on a binary that doesn't run", i)
		}
	}
	if *restarts != 0 || len(l.lines) != 1 || !strings.Contains(l.lines[0], "doesn't run") {
		t.Fatalf("restarts=%d log=%q", *restarts, l.lines)
	}
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-fixed'\n")
	if w.step(context.Background()) || !w.step(context.Background()) || *restarts != 1 {
		t.Fatalf("fixed binary: restarts=%d log=%q", *restarts, l.lines)
	}
}

// A restart the service manager refused is tried again at the next
// check, and the attempt and its failure are logged once.
func TestStepRetriesAFailedRestart(t *testing.T) {
	w, bin, l, _ := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	calls := 0
	w.restart = func() error {
		calls++
		if calls <= 2 {
			return errors.New("bus busy")
		}
		return nil
	}
	done := []bool{}
	for range 4 {
		done = append(done, w.step(context.Background()))
	}
	if !slices.Equal(done, []bool{false, false, false, true}) || calls != 3 {
		t.Fatalf("steps=%v calls=%d log=%q", done, calls, l.lines)
	}
	if len(l.lines) != 2 || !strings.Contains(l.lines[1], "restart failed") {
		t.Fatalf("log=%q, want the attempt and its failure once", l.lines)
	}
}

// A file replaced again while the restart waited for an idle moment
// isn't restarted into: it may be half written. It has to be seen twice
// like any other replacement.
func TestStepDoesntRestartIntoAFileReplacedDuringTheWait(t *testing.T) {
	w, bin, _, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	w.step(context.Background()) // the first sight of the replacement
	reads := 0
	w.busy = func() int64 {
		reads++
		if reads < 3 {
			return 1
		}
		if reads == 3 {
			replaceFile(t, bin, "#!/bin/sh\necho 'prism v3-newest'\n")
		}
		return 0
	}
	done := []bool{}
	for range 3 {
		done = append(done, w.step(context.Background()))
	}
	if !slices.Equal(done, []bool{false, false, true}) || *restarts != 1 {
		t.Fatalf("steps=%v restarts=%d", done, *restarts)
	}
}

// While requests are in flight the restart waits, across as many checks
// as it takes, says so once, and happens as soon as the count reads zero.
func TestStepWaitsForNoRequestsInFlight(t *testing.T) {
	w, bin, l, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	var inFlight atomic.Int64
	inFlight.Store(2)
	w.busy = inFlight.Load
	w.step(context.Background()) // the first sight of the replacement
	for i := range 3 {
		if w.step(context.Background()) {
			t.Fatalf("check %d: restarted with requests in flight", i)
		}
	}
	if *restarts != 0 || len(l.lines) != 1 || !strings.Contains(l.lines[0], "2 request(s) in flight") {
		t.Fatalf("restarts=%d log=%q", *restarts, l.lines)
	}

	// The last request finishes partway through a check's wait.
	w.within = 5 * time.Second
	time.AfterFunc(20*time.Millisecond, func() { inFlight.Store(0) })
	start := time.Now()
	if !w.step(context.Background()) || *restarts != 1 {
		t.Fatalf("after the requests finished: restarts=%d log=%q", *restarts, l.lines)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("restart came %s after the count reached zero, want within a poll", waited)
	}
}

// The wait ends with the daemon: shutting down isn't held up by it.
func TestStepWaitEndsWithTheDaemon(t *testing.T) {
	w, bin, _, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	w.busy = func() int64 { return 1 }
	w.within = time.Hour
	w.step(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if w.step(ctx) || *restarts != 0 {
		t.Fatalf("restarts=%d after the daemon's context ended", *restarts)
	}
}

// auto_restart off holds the restart, says so once, and is read again at
// every check, so turning it back on restarts without anything else.
func TestStepAutoRestartOff(t *testing.T) {
	w, bin, l, restarts := scriptWatch(t, "prism v1")
	replaceFile(t, bin, "#!/bin/sh\necho 'prism v2-newer'\n")
	on := false
	w.autoRestart = func() bool { return on }
	for i := range 4 {
		if w.step(context.Background()) {
			t.Fatalf("check %d: watch ended with auto_restart off", i)
		}
	}
	if *restarts != 0 || len(l.lines) != 1 || !strings.Contains(l.lines[0], "auto_restart is off") {
		t.Fatalf("restarts=%d log=%q", *restarts, l.lines)
	}
	on = true
	if !w.step(context.Background()) || *restarts != 1 {
		t.Fatalf("after turning it on: restarts=%d log=%q", *restarts, l.lines)
	}
}
