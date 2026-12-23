package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/state"
	"github.com/webvictim/prism/internal/tbot"
	"github.com/webvictim/prism/internal/tshwrap"
)

// The safety property of `prism tbot reset`: the resources it deletes
// are derived from the local hostname, never from whatever the sidecar
// happens to name. A directory copied from another machine must not
// turn a reset into "delete the other machine's bot".
func TestResetPlanTouchesOnlyThisHost(t *testing.T) {
	want := tbot.NamesForHost("gaia")
	foreign := &tbot.SidecarConfig{
		TokenName: "prism-bot-token-athena",
		RoleName:  "prism-bot-role-athena",
		BotName:   "prism-bot-athena",
		MachineID: "MACHINE-A",
	}

	plan := resetPlan("/home/gus/.config/prism/tbot", "cluster.example.com:443", proxyFromConfig, want, foreign, nil)

	for _, mustSay := range []string{
		"bot/prism-bot-gaia",
		"role/prism-bot-role-gaia",
		"token/prism-bot-token-gaia",
		"cluster.example.com:443",
		"/home/gus/.config/prism/tbot",
		// The other machine's bot is named, but as something left alone.
		"currently names bot/prism-bot-athena",
		"will be left alone",
	} {
		if !strings.Contains(plan, mustSay) {
			t.Errorf("plan does not mention %q:\n%s", mustSay, plan)
		}
	}

	// Nothing in the delete list may name the other machine.
	for _, line := range strings.Split(plan, "\n") {
		if strings.Contains(line, "delete and recreate") && strings.Contains(line, "athena") {
			t.Errorf("plan would delete another machine's resource: %s", line)
		}
	}
}

func TestResetPlanWithoutAnExistingSidecar(t *testing.T) {
	plan := resetPlan("/tmp/tbot", "c:443", proxyFromConfig, tbot.NamesForHost("gaia"), nil, nil)
	if strings.Contains(plan, "left alone") {
		t.Errorf("plan mentions a previous bot when there isn't one:\n%s", plan)
	}
	if !strings.Contains(plan, "scoped to this hostname") {
		t.Errorf("plan drops the scoping reassurance:\n%s", plan)
	}
}

// A reset deletes cluster resources, so a run with nobody there to
// answer must stop rather than assume consent.
func TestConfirmReset(t *testing.T) {
	err := confirmReset(strings.NewReader(""), io.Discard, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("non-interactive confirm = %v, want it to point at --yes", err)
	}

	if err := confirmReset(strings.NewReader("reset\n"), io.Discard, true); err != nil {
		t.Errorf("typing reset = %v, want nil", err)
	}
	for _, answer := range []string{"\n", "y\n", "yes\n", "RESET\n", ""} {
		if err := confirmReset(strings.NewReader(answer), io.Discard, true); err == nil {
			t.Errorf("answer %q was accepted, want only an exact `reset`", answer)
		}
	}
}

// clearLocalTbotState removes what prism wrote and nothing else: the
// directory is user-chosen, so a stray RemoveAll there would be
// unforgivable.
func TestClearLocalTbotState(t *testing.T) {
	dir := t.TempDir()
	mine := []string{tbot.SidecarFilename, "tbot.yaml", "role.yaml", "bot.yaml", "token.yaml"}
	for _, name := range mine {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "storage", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "storage", "bkp_state"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The short-lived tsh identity belongs to the identity being rebuilt.
	if err := os.MkdirAll(tbot.IdentityDirPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tbot.IdentityFilePath(dir), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const stranger = "notes-i-left-here.txt"
	if err := os.WriteFile(filepath.Join(dir, stranger), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	removed, err := clearLocalTbotState(dir)
	if err != nil {
		t.Fatalf("clearLocalTbotState: %v", err)
	}
	if len(removed) != len(mine)+2 { // +2 for storage and tsh-identity
		t.Errorf("removed %v, want every file prism writes", removed)
	}
	for _, name := range append(mine, filepath.Join("storage", "bkp_state"), filepath.Join(tbot.IdentityDirName, "identity")) {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s survived the reset", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, stranger)); err != nil {
		t.Errorf("%s was removed, but prism did not write it", stranger)
	}
	// tbot needs the storage directory to exist before it joins.
	if fi, err := os.Stat(tbot.StorageDirPath(dir)); err != nil || !fi.IsDir() {
		t.Errorf("storage/ was not recreated: %v", err)
	}

	// Running it again is not an error: the only thing left to clear is
	// the empty storage directory the first run recreated.
	again, err := clearLocalTbotState(dir)
	if err != nil {
		t.Fatalf("second clearLocalTbotState: %v", err)
	}
	if len(again) != 1 || again[0] != "storage" {
		t.Errorf("second run removed %v, want just the empty storage dir", again)
	}

	// And on a directory prism has never written to, there is nothing
	// to say.
	empty, err := clearLocalTbotState(t.TempDir())
	if err != nil {
		t.Fatalf("clearLocalTbotState on an empty dir: %v", err)
	}
	if len(empty) != 1 || empty[0] != "nothing to remove" {
		t.Errorf("empty dir removed %v, want nothing", empty)
	}
}

// The one case where a reset would hurt somebody else: an identity
// copied from another machine, onto a machine answering to the same
// hostname. The names would collide, so resetting would take over the
// other machine's bot.
func TestResetPreflightRefusesSameHostnameClone(t *testing.T) {
	current, err := machineid.Current()
	if err != nil {
		t.Skipf("no machine id on this platform: %v", err)
	}
	want := tbot.NamesForHost("gaia")
	foreign := &tbot.SidecarConfig{
		TokenName:          want.Token,
		RoleName:           want.Role,
		BotName:            want.Bot,
		MachineID:          current + "-SOMEONE-ELSE",
		RegistrationSecret: "s",
	}

	problems := resetPreflight("cluster.example.com:443", want, foreign)
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "came from another machine") {
		t.Errorf("preflight allowed a same-hostname clone to reset:\n%s", joined)
	}
	if !strings.Contains(joined, "Rename this machine") {
		t.Errorf("preflight does not say how to get unstuck:\n%s", joined)
	}

	// The same directory on the machine it was issued to is fine, so
	// the only problems left are about the environment (tctl, login),
	// never about the machine binding.
	own := *foreign
	own.MachineID = current
	problems = resetPreflight("cluster.example.com:443", want, &own)
	if joined := strings.Join(problems, "\n"); strings.Contains(joined, "another machine") {
		t.Errorf("preflight blocked a reset on the machine that owns the identity:\n%s", joined)
	}
}

// fakeTeleport isolates HOME and prism's config, and puts tsh, tctl and
// tbot on PATH, each appending "<name> <args>" to the returned log. tsh
// reports a live login; tctl runs tctlCases, shell case branches matched
// against its arguments.
func fakeTeleport(t *testing.T, tctlCases string) (root, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses shell fixtures")
	}
	root = t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(root, "calls.log")
	for name, body := range map[string]string{
		"tsh":  `printf '%s' '{"active":{"cluster":"c","valid_until":"2999-01-01T00:00:00Z"}}'`,
		"tbot": "",
		"tctl": "case \"$*\" in\n" + tctlCases + "\nesac",
	} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> " + log + "\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "cfg"))
	t.Setenv("TELEPORT_PROXY", "") // a reset sets it for the daemon it starts
	t.Cleanup(func() { tshwrap.SetProxy("") })
	return root, log
}

// tctlAnswersReset is what fakeTeleport's tctl answers for a reset of
// names: a generation-mismatch lock on its token, and a join secret.
func tctlAnswersReset(names tbot.Names) string {
	genLock := `[{"kind":"lock","metadata":{"name":"gen"},"spec":{"target":{"join_token":"` + names.Token +
		`"},"message":"Bot joins via the token \"` + names.Token + `\" have been locked due to a certificate generation mismatch by x/y"}}]`
	return `  *"get locks"*) printf '%s' '` + genLock + `' ;;
  *"get token/"*) printf '%s' '[{"status":{"bound_keypair":{"registration_secret":"s"}}}]' ;;`
}

// runResetToStep7 runs `prism tbot reset --yes` with args, and holds the
// router port busy so it stops at step 7, before it would start a daemon.
func runResetToStep7(t *testing.T, args ...string) {
	t.Helper()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if err := state.Save(&state.State{LocalPort: busy.Addr().(*net.TCPAddr).Port}); err != nil {
		t.Fatal(err)
	}
	err = cmdTbotReset(append([]string{"--yes"}, args...))
	if err == nil || !strings.Contains(err.Error(), "step 7/8") {
		t.Fatalf("reset = %v, want it stopped at step 7 by the busy port", err)
	}
}

// The whole reset against fake tsh, tctl and tbot: every call, in order,
// each naming the cluster.
func TestResetRunsItsStepsInOrder(t *testing.T) {
	want := tbot.NamesForHost("laptop")
	root, log := fakeTeleport(t, tctlAnswersReset(want))
	dir := filepath.Join(root, "tbot")
	runResetToStep7(t, "--dir", dir, "--proxy", "cluster.example.com:443",
		"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token)

	tsh, tctl := "tsh --proxy=cluster.example.com:443 ", "tctl --auth-server=cluster.example.com:443 "
	wantCalls := []string{
		tsh + "status --format=json",
		tctl + "get locks --format=json",
		tctl + "get bots --format=json",
		tsh + "app logout anthropic",
		tsh + "app logout openai",
		tctl + "rm lock/gen",
		tctl + "bots rm " + want.Bot,
		tctl + "rm token/" + want.Token,
		tctl + "rm role/" + want.Role,
		tctl + "create -f " + filepath.Join(dir, "role.yaml"),
		tctl + "create -f " + filepath.Join(dir, "bot.yaml"),
		tctl + "create -f " + filepath.Join(dir, "token.yaml"),
		tctl + "get token/" + want.Token + " --format=json",
	}
	b, _ := os.ReadFile(log)
	if got := strings.Split(strings.TrimSpace(string(b)), "\n"); !slices.Equal(got, wantCalls) {
		t.Errorf("calls:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantCalls, "\n"))
	}
	// The rebuilt bot names this machine, so the next reset can tell, and
	// the sidecar records that for doctor.
	if id, _ := machineid.Current(); id != "" {
		if b, _ := os.ReadFile(filepath.Join(dir, "bot.yaml")); !strings.Contains(string(b), tbot.MachineHash(id)) {
			t.Errorf("bot.yaml carries no machine label:\n%s", b)
		}
		if sc, _ := tbot.LoadSidecar(dir); sc == nil || sc.BotLabel != tbot.MachineHash(id) {
			t.Errorf("sidecar doesn't record the bot's label: %+v", sc)
		}
	}
}

// `prism tbot reset --proxy B` on a machine set for A rebuilds the
// identity on B, so prism's config has to move to B with it.
func TestResetSavesTheClusterItRebuiltOn(t *testing.T) {
	want := tbot.NamesForHost("laptop")
	root, _ := fakeTeleport(t, tctlAnswersReset(want))
	if err := config.Save(&config.Config{Proxy: "a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	runResetToStep7(t, "--dir", filepath.Join(root, "tbot"), "--proxy", "b.example.com:443",
		"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy != "b.example.com:443" {
		t.Errorf("config proxy = %q after a reset on b.example.com:443", cfg.Proxy)
	}
}

// `--proxy host` on a config holding host:443 is the same cluster: the
// config keeps its spelling, which quota.json is matched against, and
// the next reset's plan doesn't call the sidecar's spelling a move.
func TestResetKeepsTheProxySpelling(t *testing.T) {
	want := tbot.NamesForHost("laptop")
	root, _ := fakeTeleport(t, tctlAnswersReset(want))
	dir := filepath.Join(root, "tbot")
	if err := config.Save(&config.Config{Proxy: "a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	runResetToStep7(t, "--dir", dir, "--proxy", "a.example.com",
		"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token)
	cfg, _ := config.Load()
	if cfg == nil || cfg.Proxy != "a.example.com:443" {
		t.Fatalf("config now %+v, want proxy a.example.com:443 kept", cfg)
	}
	sc, _ := tbot.LoadSidecar(dir)
	if plan := resetPlan(dir, cfg.Proxy, proxyFromConfig, want, sc, nil); strings.Contains(plan, "moves it to") {
		t.Errorf("the next reset's plan claims a cluster move:\n%s", plan)
	}
}

// Two machines with the same short hostname get the same names, so a
// reset on one would delete the bot the other is using. The bot's
// machine label tells them apart; a bot without one predates the label
// and passes, as does a bot that isn't there.
func TestResetRefusesAnotherMachinesBot(t *testing.T) {
	current, err := machineid.Current()
	if err != nil {
		t.Skipf("no machine id on this platform: %v", err)
	}
	want := tbot.NamesForHost("devbox")
	labelled := func(id string) string {
		return `,"labels":{"` + tbot.MachineLabel + `":"` + tbot.MachineHash(id) + `"}`
	}
	for name, tc := range map[string]struct {
		bots    string
		refused bool
	}{
		"another machine's": {`[{"kind":"bot","metadata":{"name":"` + want.Bot + `"` + labelled(current+"-other") + `}}]`, true},
		"this machine's":    {`[{"kind":"bot","metadata":{"name":"` + want.Bot + `"` + labelled(current) + `}}]`, false},
		"unlabelled":        {`[{"kind":"bot","metadata":{"name":"` + want.Bot + `"}}]`, false},
		"missing":           {`[{"kind":"bot","metadata":{"name":"prism-bot-other"` + labelled(current+"-other") + `}}]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := fakeTeleport(t, `  *"get bots"*) printf '%s' '`+tc.bots+`' ;;`)
			err := cmdTbotReset([]string{"--dry-run", "--dir", filepath.Join(root, "tbot"), "--proxy", "c.example.com:443",
				"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token})
			switch {
			case !tc.refused && err != nil:
				t.Errorf("reset refused: %v", err)
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "another machine") || !strings.Contains(err.Error(), "--bot-name")):
				t.Errorf("reset = %v, want a refusal naming explicit names as the way out", err)
			}
		})
	}
}

// A machine with no readable id can't show a labelled bot is its own.
func TestForeignBotWithoutAMachineID(t *testing.T) {
	want := tbot.NamesForHost("devbox")
	if foreignBot(want, tbot.MachineHash("MACHINE-A"), "") == "" {
		t.Error("a labelled bot passed on a machine with no readable id")
	}
	if p := foreignBot(want, "", ""); p != "" {
		t.Errorf("an unlabelled bot was refused: %s", p)
	}
}

// When the cluster won't delete one of the resources, the reset stops with
// the local identity untouched: `tctl create` would fail next, and that
// identity may still work. A resource that isn't there is no obstacle,
// however tctl words it.
func TestResetStopsWhenADeleteIsRefused(t *testing.T) {
	want := tbot.NamesForHost("laptop")
	const denied = `echo "ERROR: access denied to perform action \"delete\"" >&2; exit 1 ;;`
	const inUse = `echo "ERROR: failed to delete a role that is still in use by a user" >&2; exit 1 ;;`
	const odd = `echo "ERROR: no such thing" >&2; exit 1 ;;`
	roles := func(name string) string {
		return `  *"get roles"*) printf '%s' '[{"metadata":{"name":"` + name + `"}}]' ;;` + "\n"
	}
	for _, tt := range []struct {
		name, tctl string
		stops      bool
		says       string
	}{
		{"bot denied", `  *"bots rm"*) ` + denied + "\n" + `  *"get bots"*) printf '%s' '[{"metadata":{"name":"` + want.Bot + `"}}]' ;;`, true, "Nothing in the cluster"},
		{"role still in use", `  *"rm role/"*) ` + inUse + "\n" + roles(want.Role), true, "resources listed as removed"},
		{"role list unreadable", `  *"rm role/"*) ` + inUse + "\n" + `  *"get roles"*) ` + denied, true, "resources listed as removed"},
		{"not found", `  *"rm role/"*) echo "ERROR: role is not found" >&2; exit 1 ;;`, false, ""},
		{"gone, in other words", `  *"rm role/"*) ` + odd + "\n" + roles("another-role"), false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, _ := fakeTeleport(t, tt.tctl+"\n"+tctlAnswersReset(want))
			dir := filepath.Join(root, "tbot")
			if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			identity := filepath.Join(tbot.StorageDirPath(dir), "bkp_state")
			if err := os.WriteFile(identity, []byte("identity"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"--dir", dir, "--proxy", "c.example.com:443",
				"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token}
			if !tt.stops {
				runResetToStep7(t, args...)
				return
			}
			err := cmdTbotReset(append([]string{"--yes"}, args...))
			if err == nil || !strings.Contains(err.Error(), "step 2/8") {
				t.Fatalf("reset = %v, want it stopped at step 2", err)
			}
			for _, s := range []string{tt.says, "prism tbot reset --bot-name " + want.Bot, "--proxy c.example.com:443", dir} {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("the error doesn't say %q:\n%v", s, err)
				}
			}
			if _, err := os.Stat(identity); err != nil {
				t.Errorf("the local identity was wiped: %v", err)
			}
		})
	}
}
