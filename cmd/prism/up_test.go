package main

import (
	"strings"
	"testing"
	"time"
)

// Two `prism up` at once both started a daemon, and state.json could end
// up naming the one that lost the router port. The second has to wait
// for the first, and then finds its daemon.
func TestUpWaitsForAnotherUp(t *testing.T) {
	sb := newSandbox(t)
	sb.fake(t, "tsh", "exit 1\n") // stops `prism up` at its first step
	unlock, err := lockUp()
	if err != nil {
		t.Fatal(err)
	}
	const held = 500 * time.Millisecond
	time.AfterFunc(held, unlock)

	start := time.Now()
	run := sb.prism(t, false, "up")
	if d := time.Since(start); d < held {
		t.Errorf("prism up finished in %s while another held the lock for %s", d, held)
	}
	if !strings.Contains(run.stderr, "prism: logging into anthropic app") {
		t.Errorf("prism up did not carry on once the lock was free; stderr:\n%s", run.stderr)
	}
}
