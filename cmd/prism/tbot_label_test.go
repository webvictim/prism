package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/tbot"
)

// The bot is read as tctl prints it and written back with only the label
// added, so nothing set on it by hand is lost.
func TestBotLabelKeepsEveryOtherField(t *testing.T) {
	out := []byte(`[{"kind":"bot","version":"v1","metadata":{"name":"other"}},
	 {"kind":"bot","version":"v1","metadata":{"name":"prism-bot-x","labels":{"team":"a"}},
	  "spec":{"roles":["prism-bot-role-x"],"max_session_ttl":{"seconds":3600},"traits":[{"name":"logins","values":["u"]}]}}]`)
	bot, err := oneBot(out, "prism-bot-x")
	if err != nil {
		t.Fatal(err)
	}
	if got := botLabel(bot); got != "" {
		t.Fatalf("label before = %q", got)
	}
	setBotLabel(bot, "abc")
	b, _ := json.Marshal(bot)
	var back map[string]any
	_ = json.Unmarshal(b, &back)
	if botLabel(back) != "abc" {
		t.Errorf("label not set: %s", b)
	}
	md := back["metadata"].(map[string]any)
	if md["labels"].(map[string]any)["team"] != "a" {
		t.Errorf("existing label lost: %s", b)
	}
	spec := back["spec"].(map[string]any)
	if spec["max_session_ttl"] == nil || spec["traits"] == nil {
		t.Errorf("spec fields lost: %s", b)
	}
	if _, err := oneBot(out, "missing"); err == nil {
		t.Error("a missing bot was found")
	}

	// A bot with no metadata labels at all gets the map made.
	bare := map[string]any{"metadata": map[string]any{"name": "b"}}
	setBotLabel(bare, "h")
	if botLabel(bare) != "h" {
		t.Error("label not set on a bot with no labels")
	}
}

// recordBotLabel writes the sidecar only when something changed, never
// on a dry run, and fills in a missing machine id.
func TestRecordBotLabel(t *testing.T) {
	dir := t.TempDir()
	sc := &tbot.SidecarConfig{ProxyServer: "p:443", TokenName: "t", BotName: "b"}
	if err := tbot.SaveSidecar(dir, sc); err != nil {
		t.Fatal(err)
	}
	if err := recordBotLabel(dir, sc, "mid", "h", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := tbot.LoadSidecar(dir); got.BotLabel != "" {
		t.Errorf("dry run wrote %q", got.BotLabel)
	}
	if err := recordBotLabel(dir, sc, "mid", "h", false); err != nil {
		t.Fatal(err)
	}
	got, _ := tbot.LoadSidecar(dir)
	if got.BotLabel != "h" || got.MachineID != "mid" || got.TokenName != "t" {
		t.Errorf("sidecar after = %+v", got)
	}
}

// labelFixture is a machine set up with bot/name, which the fake tctl
// holds in bot.json: `get bot/` prints it, `create --force -f` replaces
// it. label "self" is this machine's own. Skipped where this machine has
// no readable id, since there is then nothing to label with.
func labelFixture(t *testing.T, label string) (dir, botFile, log, mine string) {
	t.Helper()
	id, err := machineid.Current()
	if err != nil || id == "" {
		t.Skip("no readable machine id")
	}
	mine = tbot.MachineHash(id)
	// Builtins only: the fake's PATH holds nothing but the fakes.
	root, log := fakeTeleport(t, `  *"get bot/"*) IFS= read -r b < "$BOTFILE"; printf '[%s]' "$b" ;;
  *"create --force -f "*) for f; do :; done; IFS= read -r b < "$f"; printf '%s\n' "$b" > "$BOTFILE" ;;`)
	botFile = filepath.Join(root, "bot.json")
	t.Setenv("BOTFILE", botFile)
	if label == "self" {
		label = mine
	}
	labels := ""
	if label != "" {
		labels = `,"labels":{"` + tbot.MachineLabel + `":"` + label + `"}`
	}
	bot := `{"kind":"bot","version":"v1","metadata":{"name":"prism-bot-x"` + labels + `},` +
		`"spec":{"roles":["prism-bot-role-x"],"max_session_ttl":{"seconds":3600}}}`
	if err := os.WriteFile(botFile, []byte(bot+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, "tbot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := tbot.SaveSidecar(dir, &tbot.SidecarConfig{ProxyServer: "cluster.example.com:443",
		TokenName: "prism-bot-token-x", BotName: "prism-bot-x", MachineID: id}); err != nil {
		t.Fatal(err)
	}
	return dir, botFile, log, mine
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	b, _ := os.ReadFile(log)
	if s := strings.TrimSpace(string(b)); s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

func sidecarLabel(t *testing.T, dir string) string {
	t.Helper()
	sc, err := tbot.LoadSidecar(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sc.BotLabel
}

// An unlabelled bot gets this machine's label, written back with every
// other field as the cluster had it, checked by reading it back, and
// recorded in the sidecar for doctor.
func TestTbotLabelLabelsAnUnlabelledBot(t *testing.T) {
	dir, botFile, log, mine := labelFixture(t, "")
	if err := cmdTbotLabel([]string{"--dir", dir, "--proxy", "cluster.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	tsh, tctl := "tsh --proxy=cluster.example.com:443 ", "tctl --auth-server=cluster.example.com:443 "
	want := []string{
		tsh + "status --format=json",
		tctl + "get bot/prism-bot-x --format=json",
		tctl + "create --force -f " + filepath.Join(dir, ".bot-label.json"),
		tctl + "get bot/prism-bot-x --format=json",
	}
	if got := calls(t, log); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	b, _ := os.ReadFile(botFile)
	var bot map[string]any
	if err := json.Unmarshal(b, &bot); err != nil {
		t.Fatal(err)
	}
	if botLabel(bot) != mine {
		t.Errorf("bot written back as %s", b)
	}
	if spec, _ := bot["spec"].(map[string]any); spec["max_session_ttl"] == nil {
		t.Errorf("spec field lost: %s", b)
	}
	if got := sidecarLabel(t, dir); got != mine {
		t.Errorf("sidecar bot_label = %q, want %q", got, mine)
	}
	if _, err := os.Stat(filepath.Join(dir, ".bot-label.json")); !os.IsNotExist(err) {
		t.Error("the temporary bot file was left behind")
	}
}

// A bot this machine already labelled (by reset, or by an earlier build)
// is only recorded: the cluster isn't written.
func TestTbotLabelRecordsABotLabelledAlready(t *testing.T) {
	dir, _, log, mine := labelFixture(t, "self")
	if err := cmdTbotLabel([]string{"--dir", dir, "--proxy", "cluster.example.com:443"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls(t, log) {
		if strings.Contains(c, "create") {
			t.Errorf("wrote to the cluster: %s", c)
		}
	}
	if got := sidecarLabel(t, dir); got != mine {
		t.Errorf("sidecar bot_label = %q, want %q", got, mine)
	}
}

// Another machine's label is refused, and neither the bot nor the
// sidecar changes.
func TestTbotLabelRefusesAnotherMachinesBot(t *testing.T) {
	dir, botFile, log, _ := labelFixture(t, "deadbeefdeadbeef")
	before, _ := os.ReadFile(botFile)
	err := cmdTbotLabel([]string{"--dir", dir, "--proxy", "cluster.example.com:443"})
	if err == nil || !strings.Contains(err.Error(), "another machine's") {
		t.Fatalf("label = %v, want a refusal", err)
	}
	after, _ := os.ReadFile(botFile)
	if string(before) != string(after) {
		t.Error("the bot was changed")
	}
	for _, c := range calls(t, log) {
		if strings.Contains(c, "create") {
			t.Errorf("wrote to the cluster: %s", c)
		}
	}
	if got := sidecarLabel(t, dir); got != "" {
		t.Errorf("sidecar bot_label = %q after a refusal", got)
	}
}

// --dry-run reads the bot and changes nothing, here or in the cluster.
func TestTbotLabelDryRun(t *testing.T) {
	dir, botFile, log, _ := labelFixture(t, "")
	before, _ := os.ReadFile(botFile)
	if err := cmdTbotLabel([]string{"--dir", dir, "--proxy", "cluster.example.com:443", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(botFile)
	if string(before) != string(after) || sidecarLabel(t, dir) != "" {
		t.Error("a dry run changed something")
	}
	for _, c := range calls(t, log) {
		if strings.Contains(c, "create") {
			t.Errorf("wrote to the cluster: %s", c)
		}
	}
}

// --mark-done records the label without running tsh or tctl at all, so
// it works with no login.
func TestTbotLabelMarkDoneAsksNobody(t *testing.T) {
	dir, _, log, mine := labelFixture(t, "")
	if err := cmdTbotLabel([]string{"--dir", dir, "--mark-done"}); err != nil {
		t.Fatal(err)
	}
	if got := calls(t, log); len(got) != 0 {
		t.Errorf("--mark-done ran: %v", got)
	}
	if got := sidecarLabel(t, dir); got != mine {
		t.Errorf("sidecar bot_label = %q, want %q", got, mine)
	}
}

// A tbot directory set up on another machine names that machine's bot,
// so it isn't labelled as this one's, and nothing is asked.
func TestTbotLabelRefusesACopiedDirectory(t *testing.T) {
	dir, _, log, _ := labelFixture(t, "")
	sc, _ := tbot.LoadSidecar(dir)
	sc.MachineID = "some-other-machine"
	if err := tbot.SaveSidecar(dir, sc); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--dir", dir}, {"--dir", dir, "--mark-done"}} {
		if err := cmdTbotLabel(args); err == nil || !strings.Contains(err.Error(), "another machine") {
			t.Errorf("label %v = %v, want a refusal", args, err)
		}
	}
	if got := calls(t, log); len(got) != 0 {
		t.Errorf("ran: %v", got)
	}
}

// doctor suggests `prism tbot label` until the sidecar records this
// machine's label, and stops once it does.
func TestDoctorSuggestsLabellingTheBot(t *testing.T) {
	dir, _, _, mine := labelFixture(t, "")
	if err := os.MkdirAll(tbot.StorageDirPath(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tbot.TbotYAMLPath(dir), []byte("version: v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Nothing in this test should reach a network.
	sc, _ := tbot.LoadSidecar(dir)
	sc.ProxyServer = "127.0.0.1:1"
	_ = tbot.SaveSidecar(dir, sc)

	labelCheck := func() *check {
		r := &report{out: io.Discard}
		checkTbot(r, dir, nil)
		for i := range r.checks {
			if r.checks[i].Name == "bot label" {
				return &r.checks[i]
			}
		}
		return nil
	}
	c := labelCheck()
	if c == nil || c.Status != statusWarn || !strings.Contains(c.Fix, "prism tbot label") {
		t.Fatalf("unlabelled: bot label check = %+v, want a warning naming prism tbot label", c)
	}
	sc.BotLabel = mine
	_ = tbot.SaveSidecar(dir, sc)
	if c := labelCheck(); c != nil {
		t.Errorf("labelled: bot label check = %+v, want none", c)
	}
	sc.BotLabel = "deadbeefdeadbeef"
	_ = tbot.SaveSidecar(dir, sc)
	if c := labelCheck(); c == nil {
		t.Error("a label recorded for another machine silenced the check")
	}
}
