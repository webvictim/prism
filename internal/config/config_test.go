package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	in := &Config{
		Proxy:                  "teleport.example.com:443",
		Identity:               "tbot",
		TbotDir:                "/var/lib/prism-tbot",
		ClaudeForwardProxyMode: true,

		AnthropicStripToolTypes: []string{"advisor_", "web_fetch_"},
		AnthropicStripFields:    []string{"speed"},
		OpenAIStripFields:       []string{"speed"},
		OpenAIStripToolTypes:    []string{"web_search"},
	}
	if err := Save(in); err != nil {
		t.Fatal(err)
	}

	out, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Errorf("round trip mismatch:\n got: %+v\nwant: %+v", out, in)
	}
}

// An older prism saving the config keeps the keys only a newer one knows.
// A key it knows and cleared stays cleared, and a legacy key it migrated
// doesn't come back.
func TestSaveKeepsKeysThisBuildDoesNotKnow(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	path := filepath.Join(tmp, "prism", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"from_a_newer_prism":{"level":"low"},"anthropic_max_effort":"medium","tbot_dir":"/legacy","codex_model_discovery":false,"Proxy":"old.example.com:443"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// "Proxy" is a known key whatever its case: Load reads it, so unset clears it.
	c.Identity, c.AnthropicMaxEffort, c.TbotDir, c.ModelDiscovery, c.Proxy = "tsh", "", "", nil, ""
	if err := Save(c); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"identity": "tsh", "from_a_newer_prism": map[string]any{"level": "low"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("saved %s, want %v", b, want)
	}
}

func TestLoadMissingReturnsZeroConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c == nil || !reflect.DeepEqual(*c, Config{}) {
		t.Errorf("Load = %+v, want zero config for missing file", c)
	}
}

func TestLoadLegacyTbotDirKey(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)

	dir := filepath.Join(tmp, "prism")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"tbot_dir":"/legacy/path"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.TbotDir != "/legacy/path" {
		t.Errorf("TbotDir = %q, want legacy key honoured", c.TbotDir)
	}

	// Current key wins over legacy.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"tbot.dir":"/new/path","tbot_dir":"/legacy/path"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.TbotDir != "/new/path" {
		t.Errorf("TbotDir = %q, want current key to win", c.TbotDir)
	}
}

// model_discovery was codex_model_discovery before it governed more than
// Codex; a config written under the old name keeps its setting.
func TestLegacyModelDiscoveryKey(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"codex_model_discovery":false}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.ModelDiscoveryEnabled() {
		t.Error("codex_model_discovery=false was lost in the rename")
	}
	if err := json.Unmarshal([]byte(`{"model_discovery":true,"codex_model_discovery":false}`), &c); err != nil {
		t.Fatal(err)
	}
	if !c.ModelDiscoveryEnabled() {
		t.Error("the current key must win over the legacy one")
	}
}

// auto_login was beam_auto_login; a file with the old name still turns it
// on, and the next save writes only the new one.
func TestAutoLoginWasBeamAutoLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "prism", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"beam_auto_login":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.AutoLogin {
		t.Fatal("beam_auto_login=true didn't turn auto_login on")
	}
	if err := Save(c); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "beam_auto_login") || !strings.Contains(string(b), `"auto_login": true`) {
		t.Fatalf("saved %s, want auto_login only", b)
	}
}
