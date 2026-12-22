package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/config"
	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/tbot"
)

// The documented first bootstrap: nothing configured, the cluster from
// --proxy. `prism up` and every tsh call after it need that cluster.
func TestBootstrapRecordsTheCluster(t *testing.T) {
	root, _ := fakeTeleport(t, "")
	if err := cmdTbotBootstrap([]string{"--dir", filepath.Join(root, "tbot"), "--proxy", "a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Proxy != "a.example.com:443" {
		t.Errorf("config proxy = %q after bootstrapping on a.example.com:443", cfg.Proxy)
	}

	// The same cluster spelled without its port keeps the saved spelling,
	// which quota.json is matched against.
	if err := cmdTbotBootstrap([]string{"--dir", filepath.Join(root, "tbot"), "--proxy", "a.example.com"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(); cfg == nil || cfg.Proxy != "a.example.com:443" {
		t.Errorf("config now %+v, want proxy a.example.com:443 kept", cfg)
	}
}

// A working identity under names of its own, such as the ones reset's
// clone message suggests. A plain bootstrap, run to refresh role.yaml,
// must keep it; asking for other names is what starts a new identity.
func TestBootstrapKeepsAWorkingIdentityWithCustomNames(t *testing.T) {
	root, _ := fakeTeleport(t, "")
	dir := filepath.Join(root, "tbot")
	bkpState := filepath.Join(tbot.StorageDirPath(dir), "bkp_state")
	id, err := machineid.Current()
	if err != nil {
		t.Skipf("no machine id on this platform: %v", err)
	}
	custom := tbot.SidecarConfig{ProxyServer: "a.example.com:443", TokenName: "prism-bot-token-custom",
		RoleName: "prism-bot-role-custom", BotName: "prism-bot-custom", RegistrationSecret: "s3cret", MachineID: id}
	seed := func(machineID string) {
		t.Helper()
		if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bkpState, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		sc := custom
		sc.MachineID = machineID
		if err := tbot.SaveSidecar(dir, &sc); err != nil {
			t.Fatal(err)
		}
	}

	seed(id)
	if err := cmdTbotBootstrap([]string{"--dir", dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bkpState); err != nil {
		t.Errorf("storage wiped: %v", err)
	}
	if sc, _ := tbot.LoadSidecar(dir); sc == nil || sc.RegistrationSecret != custom.RegistrationSecret || sc.TokenName != custom.TokenName {
		t.Errorf("sidecar now %+v, want the custom identity kept", sc)
	}

	seed(id)
	if err := cmdTbotBootstrap([]string{"--dir", dir, "--token-name", "prism-bot-token-new"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bkpState); err == nil {
		t.Error("storage kept for a new token, which tbot can't join with")
	}
	if sc, _ := tbot.LoadSidecar(dir); sc == nil || sc.RegistrationSecret != "" || sc.TokenName != "prism-bot-token-new" {
		t.Errorf("sidecar now %+v, want the new token and no secret", sc)
	}
}

// With no machine id recorded, custom names may be this machine's or a
// renamed clone's. A plain bootstrap asks rather than wiping, and
// --token-name with the old name keeps the identity.
func TestBootstrapAsksAboutCustomNamesWithNoMachineID(t *testing.T) {
	root, _ := fakeTeleport(t, "")
	dir := filepath.Join(root, "tbot")
	bkpState := filepath.Join(tbot.StorageDirPath(dir), "bkp_state")
	if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bkpState, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tbot.SaveSidecar(dir, &tbot.SidecarConfig{ProxyServer: "a.example.com:443", TokenName: "prism-bot-token-custom",
		RoleName: "prism-bot-role-custom", BotName: "prism-bot-custom", RegistrationSecret: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	kept := func() {
		t.Helper()
		if _, err := os.Stat(bkpState); err != nil {
			t.Errorf("storage wiped: %v", err)
		}
		if sc, _ := tbot.LoadSidecar(dir); sc == nil || sc.RegistrationSecret != "s3cret" || sc.TokenName != "prism-bot-token-custom" || sc.BotName != "prism-bot-custom" {
			t.Errorf("sidecar now %+v, want the custom identity kept", sc)
		}
	}

	err := cmdTbotBootstrap([]string{"--dir", dir})
	if err == nil || !strings.Contains(err.Error(), "--token-name prism-bot-token-custom") {
		t.Errorf("bootstrap = %v, want it to ask, naming --token-name prism-bot-token-custom", err)
	}
	kept()

	if err := cmdTbotBootstrap([]string{"--dir", dir, "--token-name", "prism-bot-token-custom"}); err != nil {
		t.Fatal(err)
	}
	kept()
}

// With no cluster recorded, configure must not ask tctl, which would
// read the join secret from whichever cluster the shell last logged in to.
func TestConfigureRefusesTctlWithoutACluster(t *testing.T) {
	root, log := fakeTeleport(t, `  *) printf '%s' '[{"status":{"bound_keypair":{"registration_secret":"wrong-cluster"}}}]' ;;`)
	dir := filepath.Join(root, "tbot")
	if err := tbot.SaveSidecar(dir, &tbot.SidecarConfig{TokenName: "prism-bot-token-orion"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdTbotConfigure([]string{"--dir", dir}); err == nil {
		t.Error("configure succeeded with no cluster to name")
	}
	if b, _ := os.ReadFile(log); len(b) > 0 {
		t.Errorf("ran %s", b)
	}
}

// An in-place bootstrap asks for role.yaml to be re-applied only when it
// changed, with --force, since the role already exists in the cluster.
func TestBootstrapUpdateNextSteps(t *testing.T) {
	changed := bootstrapUpdateNextSteps(true, "/d/role.yaml")
	if !strings.Contains(changed, "tctl create -f --force /d/role.yaml") {
		t.Errorf("changed role: no re-apply step:\n%s", changed)
	}
	same := bootstrapUpdateNextSteps(false, "/d/role.yaml")
	if strings.Contains(same, "tctl create") || !strings.Contains(same, "nothing to re-apply") {
		t.Errorf("unchanged role: asked to re-apply:\n%s", same)
	}
	for _, s := range []string{changed, same} {
		if !strings.Contains(s, "prism down && prism up") {
			t.Errorf("no restart step:\n%s", s)
		}
	}
}

// A fresh bootstrap's bot.yaml carries the label, so its sidecar records
// it and doctor has nothing to suggest. An in-place bootstrap leaves the
// bot in the cluster alone, so it keeps whatever was recorded, including
// nothing: the bot it updates may predate labels.
func TestBootstrapRecordsTheBotLabel(t *testing.T) {
	id, err := machineid.Current()
	if err != nil || id == "" {
		t.Skip("no readable machine id")
	}
	root, _ := fakeTeleport(t, "")
	dir := filepath.Join(root, "tbot")
	args := []string{"--dir", dir, "--proxy", "a.example.com:443",
		"--bot-name", "prism-bot-x", "--role-name", "prism-bot-role-x", "--token-name", "prism-bot-token-x"}
	if err := cmdTbotBootstrap(args); err != nil {
		t.Fatal(err)
	}
	sc, err := tbot.LoadSidecar(dir)
	if err != nil {
		t.Fatal(err)
	}
	if sc.BotLabel != tbot.MachineHash(id) {
		t.Errorf("fresh bootstrap: bot_label = %q, want this machine's", sc.BotLabel)
	}

	for _, recorded := range []string{"", tbot.MachineHash(id)} {
		sc.BotLabel = recorded
		sc.RegistrationSecret = "s"
		if err := tbot.SaveSidecar(dir, sc); err != nil {
			t.Fatal(err)
		}
		if err := cmdTbotBootstrap([]string{"--dir", dir}); err != nil {
			t.Fatal(err)
		}
		after, _ := tbot.LoadSidecar(dir)
		if after.BotLabel != recorded {
			t.Errorf("in-place bootstrap: bot_label = %q, want the %q it had", after.BotLabel, recorded)
		}
	}
}

// Bootstrapping an existing directory for another cluster starts a new
// identity there: the old cluster's join secret and stored keypair mean
// nothing to it, and "nothing to re-apply" left tbot unable to join.
func TestBootstrapOnAnotherClusterStartsAfresh(t *testing.T) {
	id, err := machineid.Current()
	if err != nil {
		t.Skipf("no machine id on this platform: %v", err)
	}
	for _, tt := range []struct {
		name, proxy string
		fresh       bool
	}{
		{"another cluster", "b.example.com:443", true},
		{"the same one, spelled without a port", "a.example.com", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, _ := fakeTeleport(t, "")
			dir := filepath.Join(root, "tbot")
			bkpState := filepath.Join(tbot.StorageDirPath(dir), "bkp_state")
			if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bkpState, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := tbot.SaveSidecar(dir, &tbot.SidecarConfig{ProxyServer: "a.example.com:443", TokenName: "prism-bot-token-custom",
				RoleName: "prism-bot-role-custom", BotName: "prism-bot-custom", RegistrationSecret: "secret-of-a", MachineID: id}); err != nil {
				t.Fatal(err)
			}
			if err := cmdTbotBootstrap([]string{"--dir", dir, "--proxy", tt.proxy}); err != nil {
				t.Fatal(err)
			}
			sc, err := tbot.LoadSidecar(dir)
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(bkpState)
			if fresh := sc.RegistrationSecret == "" && statErr != nil; fresh != tt.fresh {
				t.Errorf("started afresh = %v, want %v: %+v, storage %v", fresh, tt.fresh, sc, statErr)
			}
			if sc.ProxyServer != tt.proxy || sc.BotName != "prism-bot-custom" || sc.TokenName != "prism-bot-token-custom" || sc.RoleName != "prism-bot-role-custom" {
				t.Errorf("sidecar: %+v", sc)
			}
		})
	}
}

// A tbot directory is saved as an absolute path, since commands run elsewhere
// and a daemon read it back.
func TestTbotDirIsSavedAbsolute(t *testing.T) {
	root, _ := fakeTeleport(t, "")
	t.Chdir(root)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cwd, "tbot")
	if err := cmdTbotBootstrap([]string{"--dir", "tbot", "--proxy", "a.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(); cfg == nil || cfg.TbotDir != want {
		t.Errorf("bootstrap saved %+v, want %s", cfg, want)
	}
	if err := cmdConfig([]string{"set", "tbot.dir", "./tbot"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := config.Load(); cfg == nil || cfg.TbotDir != want {
		t.Errorf("config set saved %+v, want %s", cfg, want)
	}
}

// The daemon a reset starts inherits its environment. On a machine set for
// one cluster and reset onto another, that has to name the new one.
func TestResetHandsTheDaemonTheNewCluster(t *testing.T) {
	want := tbot.NamesForHost("laptop")
	root, _ := fakeTeleport(t, tctlAnswersReset(want))
	t.Setenv("TELEPORT_PROXY", "old.example.com:443") // applyConfigEnv's
	runResetToStep7(t, "--dir", filepath.Join(root, "tbot"), "--proxy", "new.example.com:443",
		"--bot-name", want.Bot, "--role-name", want.Role, "--token-name", want.Token)
	if got := os.Getenv("TELEPORT_PROXY"); got != "new.example.com:443" {
		t.Errorf("TELEPORT_PROXY = %q for the daemon", got)
	}
}
