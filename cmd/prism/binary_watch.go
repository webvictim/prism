package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/config"
)

// A daemon keeps running the binary it was started from, so an upgrade
// does nothing until someone restarts it, and nothing prompts that. One
// machine ran a daemon for 73 days, three of them after an upgrade whose
// chat/completions fix it therefore didn't have. Pointing a systemd path
// unit at the binary doesn't cover Homebrew: the service records the opt
// path, `brew upgrade` swaps the opt symlink and deletes the old keg, and
// a path unit watching opt/prism/bin/prism fired for neither.
//
// So the daemon looks for itself. Every binaryCheckInterval it stats the
// binary its service definition names (upgradeWatchPath; the stat
// follows the opt symlink to whatever keg is current) and, when the stat
// differs from the file it started from, hashes the new file. Different
// bytes, unchanged across two checks and able to run `version`, make it
// ask the service manager for a restart (restartForUpgrade), once no
// request is in flight and unless auto_restart is off. Run without a
// service, nothing would start it again, so it only logs.

const binaryCheckInterval = 30 * time.Second

// idlePoll is how often the watch reads the in-flight count while it
// waits for a moment with no request, often enough to catch the gaps
// between an agent's requests.
const idlePoll = time.Second

// errBinaryReplaced is the daemon's exit reason where restartForUpgrade
// restarts by exiting.
var errBinaryReplaced = errors.New("prism binary was replaced; exiting so the service manager starts the new one")

// binaryFile is one version of the binary: its stat, to notice a change
// cheaply, and a hash of its contents, so that a rebuild that rewrote the
// same bytes or a touch isn't mistaken for an upgrade.
type binaryFile struct {
	info os.FileInfo
	sum  [sha256.Size]byte
}

func readBinaryFile(path string) (binaryFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return binaryFile{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return binaryFile{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return binaryFile{}, err
	}
	b := binaryFile{info: info}
	copy(b.sum[:], h.Sum(nil))
	return b, nil
}

// statSame reports whether two stats describe the same, untouched file.
// It is a quick check, the way rsync's is: a new file that reuses the old
// one's inode and matches its size and mtime to the timestamp tick would
// pass, which an upgrade written minutes or days later doesn't.
func statSame(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// binaryWatch decides, one look at a time, whether the binary at path
// has been replaced by a different one.
type binaryWatch struct {
	path    string
	running binaryFile // what this daemon started from, or the same bytes since
	// pending is a replacement seen once. It has to look the same at the
	// next check before it counts: an installer may still be writing it,
	// and a restart into half a binary fails.
	pending *binaryFile
	// noted is the last thing logged about a replacement, so that a
	// binary which keeps failing, or keeps waiting, is logged once rather
	// than at every check. A replacement that failed is still retried:
	// the failure may have been a timeout or a file still held open by
	// its installer.
	noted string

	logf       func(string, ...any)
	supervised bool
	// autoRestart reads the auto_restart config key, at each check.
	autoRestart func() bool
	// busy is the number of requests in flight (capture.InFlight).
	busy    func() int64
	restart func() error
	// poll and within pace the wait for an idle moment: idlePoll and
	// binaryCheckInterval outside tests.
	poll, within time.Duration
}

// check looks at the path once and returns a replacement to restart
// into, if there is one.
func (w *binaryWatch) check() (binaryFile, bool) {
	info, err := os.Stat(w.path)
	if err != nil {
		// Mid-upgrade, or uninstalled: nothing to start yet.
		w.pending = nil
		return binaryFile{}, false
	}
	if statSame(w.running.info, info) {
		w.pending = nil
		return binaryFile{}, false
	}
	cur, err := readBinaryFile(w.path)
	if err != nil {
		w.pending = nil
		return binaryFile{}, false
	}
	if cur.sum == w.running.sum {
		// The same bytes again (`make` with nothing to rebuild, a
		// reinstall of this version). Keep its stat so the next check
		// doesn't hash it again.
		w.running = cur
		w.pending = nil
		return binaryFile{}, false
	}
	if w.pending == nil || w.pending.sum != cur.sum || !statSame(w.pending.info, cur.info) {
		w.pending = &cur
		return binaryFile{}, false
	}
	return cur, true
}

// runsAsPrism checks that the binary at path starts and answers
// `version` the way prism does, so a truncated or wrong-architecture file
// doesn't replace a daemon that works with one that can't start.
func runsAsPrism(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(string(out), "prism ") {
		return fmt.Errorf("unexpected output %q", strings.TrimSpace(string(out)))
	}
	return nil
}

// step runs one check and acts on it. It returns true once the watch is
// over: the daemon is being restarted, or it isn't supervised and has
// said so.
func (w *binaryWatch) step(ctx context.Context) bool {
	next, ok := w.check()
	if !ok {
		return false
	}
	if !w.supervised {
		w.logf("daemon: %s was replaced; run `prism down && prism up` to use the new binary", w.path)
		return true
	}
	if !w.autoRestart() {
		w.note(next, "off", "daemon: %s was replaced; auto_restart is off, so run `prism down && prism up` to use it", w.path)
		return false
	}
	if err := runsAsPrism(ctx, w.path); err != nil {
		w.note(next, "fails", "daemon: %s was replaced, but the new binary doesn't run (%v); staying on this one", w.path, err)
		w.pending = nil
		return false
	}
	if n := w.busy(); n > 0 {
		w.note(next, "busy", "daemon: %s was replaced; restarting once the %d request(s) in flight are done", w.path, n)
	}
	// shortcut: a request that arrives between this zero reading and the
	// stop (milliseconds) is still cut off; closing that would need the
	// router to stop accepting first.
	if !w.waitIdle(ctx) {
		// Still busy: the next check looks at the file and the config
		// again before waiting some more.
		return false
	}
	// The wait can take a check interval, time enough for another
	// installer to start writing: restart only into the file that ran.
	if info, err := os.Stat(w.path); err != nil || !statSame(next.info, info) {
		return false
	}
	first := w.note(next, "restart", "daemon: %s was replaced; restarting into the new binary", w.path)
	if err := w.restart(); err != nil {
		if first {
			w.logf("daemon: restart failed (%v); trying again at the next check", err)
		}
		return false
	}
	return true
}

// note logs a conclusion about the replacement next once, however many
// checks in a row reach it, and reports whether it logged.
func (w *binaryWatch) note(next binaryFile, why, format string, args ...any) bool {
	key := fmt.Sprintf("%s %x", why, next.sum)
	if w.noted == key {
		return false
	}
	w.noted = key
	w.logf(format, args...)
	return true
}

// waitIdle reads the in-flight count every w.poll until it is zero, for
// at most w.within, and reports whether it saw zero.
func (w *binaryWatch) waitIdle(ctx context.Context) bool {
	deadline := time.Now().Add(w.within)
	for w.busy() > 0 {
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(w.poll):
		}
	}
	return true
}

// upgradeWatchPath is the binary to watch: under the service, the one
// its definition names, which is what the service manager will start;
// otherwise the path prism would record (serviceProgramPath).
func upgradeWatchPath(supervised bool) (string, error) {
	if supervised {
		if p := serviceDefinitionProgram(); p != "" {
			return p, nil
		}
	}
	return serviceProgramPath()
}

// watchOwnBinary runs until ctx ends or the binary has been replaced,
// calling restart (see restartForUpgrade) when the daemon runs under its
// service, auto_restart allows it and busy reads zero.
func watchOwnBinary(ctx context.Context, logger *log.Logger, supervised bool, busy func() int64, restart func() error) {
	path, err := upgradeWatchPath(supervised)
	if err != nil {
		logger.Printf("daemon: not watching for upgrades: %v", err)
		return
	}
	running, err := readBinaryFile(path)
	if err != nil {
		logger.Printf("daemon: not watching for upgrades: %v", err)
		return
	}
	w := binaryWatch{
		path: path, running: running,
		logf: logger.Printf, supervised: supervised,
		autoRestart: func() bool {
			// An unreadable config doesn't turn it off: the default is on.
			c, _ := config.Load()
			return c.AutoRestartEnabled()
		},
		busy: busy, restart: restart,
		poll: idlePoll, within: binaryCheckInterval,
	}
	t := time.NewTicker(binaryCheckInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if w.step(ctx) {
			return
		}
	}
}

// cgroupInUnit reports whether /proc/self/cgroup content places the
// process in the user-manager unit named unit, on cgroup v2
// ("0::/…/user@1000.service/…/unit") and v1 ("1:name=systemd:/…") alike.
// A system unit of the same name doesn't count: restartForUpgrade talks
// to the user manager.
func cgroupInUnit(content, unit string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, "/"+unit) && strings.Contains(line, "/user@") {
			return true
		}
	}
	return false
}
