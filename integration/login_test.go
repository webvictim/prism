//go:build !windows

package integration

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLoginRenewsALiveLogin: prism warns that the login is about to expire
// and says to run `prism login`. A plain `tsh login` does nothing to a login
// that is still valid, so prism has to ask for a new one.
func TestLoginRenewsALiveLogin(t *testing.T) {
	soon := time.Now().Add(30 * time.Minute)
	for _, c := range []struct {
		name  string
		cfg   func(*gatewayConfig)
		args  []string
		force bool // --force is passed
		renew bool // the login lasts longer afterwards
	}{
		{name: "still valid", args: []string{"login"}, force: true, renew: true},
		{name: "still valid, with a ttl", args: []string{"login", "--ttl=60"}, force: true, renew: true},
		{name: "expired", cfg: func(c *gatewayConfig) { c.loginExpired = true },
			args: []string{"login"}, force: true, renew: true},
		{name: "arguments for tsh are left alone", args: []string{"login", "--", "--request-roles=editor"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.gw.configure(func(g *gatewayConfig) {
				g.loginUntil = soon
				if c.cfg != nil {
					c.cfg(g)
				}
			})
			_, errOut, err := e.prism(c.args...)
			if err != nil {
				t.Fatalf("prism %q: %v\n%s", c.args, err, errOut)
			}
			var logins [][]string
			for _, call := range e.gw.TshCalls() {
				if has(commandWords(call), "login") {
					logins = append(logins, call)
				}
			}
			if len(logins) != 1 || slices.Contains(logins[0], "--force") != c.force {
				t.Fatalf("tsh logins %q; want one, with --force %v", logins, c.force)
			}
			ttl := "--ttl=1800" // 30 hours, the longest a stock role allows
			if slices.Contains(c.args, "--ttl=60") {
				ttl = "--ttl=60"
			}
			if !slices.Contains(logins[0], ttl) {
				t.Errorf("tsh login %q; want %s", logins[0], ttl)
			}
			var until time.Time
			e.gw.configure(func(g *gatewayConfig) { until = g.loginUntil })
			if renewed := until.After(soon); renewed != c.renew {
				t.Errorf("the login now expires at %s, was %s; want it renewed: %v", until, soon, c.renew)
			}
			if !strings.Contains(errOut, "beams can be started until then") {
				t.Errorf("stderr %q; want %q", errOut, "beams can be started until then")
			}
		})
	}
}
