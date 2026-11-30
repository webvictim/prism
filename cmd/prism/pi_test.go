package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/webvictim/prism/internal/config"
)

func TestMergePiProvidersPreservesOtherProviders(t *testing.T) {
	config := map[string]any{
		"custom": "preserve me",
		"providers": map[string]any{
			"llama-swap": map[string]any{
				"baseUrl": "http://127.0.0.1:9292/v1",
			},
			"openai": map[string]any{
				"baseUrl": "https://api.openai.com/v1",
			},
		},
	}
	replacements := map[string]any{
		"openai": map[string]any{
			"baseUrl": "http://127.0.0.1:7331/v1",
		},
		"anthropic": map[string]any{
			"baseUrl": "http://127.0.0.1:7331",
		},
	}

	if err := mergePiProviders(config, replacements); err != nil {
		t.Fatalf("mergePiProviders: %v", err)
	}

	if config["custom"] != "preserve me" {
		t.Fatalf("merge dropped top-level custom value: %#v", config["custom"])
	}
	providers := config["providers"].(map[string]any)
	if _, ok := providers["llama-swap"]; !ok {
		t.Fatal("merge dropped unrelated llama-swap provider")
	}
	if got := providers["openai"].(map[string]any)["baseUrl"]; got != "http://127.0.0.1:7331/v1" {
		t.Fatalf("openai baseUrl = %v, want prism URL", got)
	}
	if _, ok := providers["anthropic"]; !ok {
		t.Fatal("merge did not add replacement provider")
	}
}

func TestLoadPiConfigMissingFile(t *testing.T) {
	config, err := loadPiConfig(filepath.Join(t.TempDir(), "models.json"))
	if err != nil {
		t.Fatalf("loadPiConfig: %v", err)
	}
	providers, ok := config["providers"].(map[string]any)
	if !ok {
		t.Fatalf("providers has type %T, want object", config["providers"])
	}
	if len(providers) != 0 {
		t.Fatalf("missing config has providers: %#v", providers)
	}
}

func TestLoadPiConfigRejectsMalformedProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(`{"providers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPiConfig(path); err == nil {
		t.Fatal("loadPiConfig accepted non-object providers")
	}
}

func TestLoadPiStoreMissingIsSentinel(t *testing.T) {
	_, err := loadPiStore(filepath.Join(t.TempDir(), "models-store.json"))
	if !errors.Is(err, errPiStoreMissing) {
		t.Fatalf("loadPiStore error = %v, want errPiStoreMissing", err)
	}
}

func TestPreparePiForLaunchBootstrapsAndPreservesCustomProviders(t *testing.T) {
	piDir := t.TempDir()
	configPath := filepath.Join(piDir, "models.json")
	if err := os.WriteFile(configPath, []byte(`{
  "providers": {
    "llama-swap": {
      "baseUrl": "http://127.0.0.1:9292/v1",
      "api": "openai-completions",
      "apiKey": "local",
      "models": [{"id": "local-model"}]
    }
  }
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	refreshes := 0
	err := preparePiForLaunch(piDir, 7444, false, false, filepath.Join(t.TempDir(), "marker"), nil, func(routine bool) error {
		refreshes++
		if routine {
			t.Error("a missing catalog got a routine refresh")
		}
		writePiStoreFixture(t, piDir)
		return nil
	})
	if err != nil {
		t.Fatalf("preparePiForLaunch: %v", err)
	}
	if refreshes != 1 {
		t.Fatalf("catalog refreshes = %d, want 1", refreshes)
	}

	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o600 {
		t.Errorf("models.json mode = %o, want existing mode 600 preserved", got)
	}
	if leftovers, err := filepath.Glob(filepath.Join(piDir, ".models.json-*.tmp")); err != nil {
		t.Fatal(err)
	} else if len(leftovers) != 0 {
		t.Errorf("atomic write left temporary files: %v", leftovers)
	}

	config, err := loadPiConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	providers := config["providers"].(map[string]any)
	if _, ok := providers["llama-swap"]; !ok {
		t.Fatal("automatic Pi setup dropped unrelated llama-swap provider")
	}
	for provider, wantURL := range map[string]string{
		piAnthropic: "http://127.0.0.1:7444",
		piOpenAI:    "http://127.0.0.1:7444/v1",
	} {
		entry, ok := providers[provider].(map[string]any)
		if !ok {
			t.Fatalf("provider %q missing from generated config", provider)
		}
		if got, ok := entry["apiKey"]; ok {
			t.Errorf("%s apiKey = %v, want none without pi_route_own_models", provider, got)
		}
		models, ok := entry["models"].([]any)
		if !ok || len(models) != 1 {
			t.Fatalf("%s models = %#v, want one model", provider, entry["models"])
		}
		model := models[0].(map[string]any)
		if got := model["baseUrl"]; got != wantURL {
			t.Errorf("%s baseUrl = %v, want %s", provider, got, wantURL)
		}
	}
}

// Pi refreshes its built-in catalogs on its own only with a key, so a
// launch refreshes them for it at most once a day, as recorded in prism's
// marker file. A failure only warns, and is recorded too, so the next
// launch doesn't try again straight away.
func TestPreparePiForLaunchRefreshesOncePerDay(t *testing.T) {
	for _, tt := range []struct {
		name              string
		lastTry           time.Duration // 0: never
		routeOwn, offline bool
		want              int
	}{
		{"never refreshed", 0, false, false, 1},
		{"last tried a day ago", 25 * time.Hour, false, false, 1},
		{"last tried an hour ago", time.Hour, false, false, 0},
		{"offline", 0, false, true, 0},
		{"pi_route_own_models, so Pi refreshes it itself", 0, true, false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			piDir := t.TempDir()
			writePiStoreFixture(t, piDir)
			marker := filepath.Join(t.TempDir(), piCatalogMarkerFile)
			if tt.lastTry != 0 {
				if err := os.WriteFile(marker, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				then := time.Now().Add(-tt.lastTry)
				if err := os.Chtimes(marker, then, then); err != nil {
					t.Fatal(err)
				}
			}
			refreshes := 0
			if err := preparePiForLaunch(piDir, 7331, tt.routeOwn, tt.offline, marker, nil, func(routine bool) error {
				refreshes++
				if !routine {
					t.Error("an existing catalog got a bootstrap refresh")
				}
				return errors.New("no network")
			}); err != nil {
				t.Fatalf("preparePiForLaunch: %v", err)
			}
			if refreshes != tt.want {
				t.Errorf("catalog refreshes = %d, want %d", refreshes, tt.want)
			}
			if tt.want == 1 && piCatalogRefreshDue(marker) {
				t.Error("the failed refresh wasn't recorded, so the next launch would try again")
			}
		})
	}
}

func TestPreparePiForLaunchRejectsIncompleteRefresh(t *testing.T) {
	piDir := t.TempDir()
	err := preparePiForLaunch(piDir, 7331, false, false, "", nil, func(bool) error {
		store := map[string]piStoreProvider{
			piOpenAI: {Models: []map[string]any{{"id": "openai-model"}}},
		}
		writeJSONFixture(t, filepath.Join(piDir, "models-store.json"), store)
		return nil
	})
	if err == nil {
		t.Fatal("preparePiForLaunch accepted a catalog without Anthropic models")
	}
}

// An earlier prism wrote its mirror under its key. A launch rewrites it
// without one and leaves other providers alone.
func TestPreparePiForLaunchDropsTheKeyFromAnEarlierMirror(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	llama := map[string]any{"baseUrl": "http://127.0.0.1:9292/v1", "models": []any{}}
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{
		"providers": map[string]any{
			"llama-swap": llama,
			piOpenAI: map[string]any{
				"apiKey": "teleport",
				"models": []any{map[string]any{"id": "openai-model", "baseUrl": "http://127.0.0.1:7331/v1"}},
			},
		},
	})

	if err := preparePiForLaunch(piDir, 7331, false, true, "", nil, func(bool) error {
		return errors.New("unexpected refresh")
	}); err != nil {
		t.Fatalf("preparePiForLaunch: %v", err)
	}
	cfg, err := loadPiConfig(filepath.Join(piDir, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	providers := cfg["providers"].(map[string]any)
	for provider, url := range map[string]string{piAnthropic: "http://127.0.0.1:7331", piOpenAI: "http://127.0.0.1:7331/v1"} {
		entry, _ := providers[provider].(map[string]any)
		models, _ := entry["models"].([]any)
		if entry == nil || entry["apiKey"] != nil || len(models) != 1 || models[0].(map[string]any)["baseUrl"] != url {
			t.Errorf("%s = %v, want the mirror at %s without a key", provider, entry, url)
		}
	}
	if !reflect.DeepEqual(providers["llama-swap"], llama) {
		t.Errorf("llama-swap changed: %v", providers["llama-swap"])
	}
}

// A routine refresh that gets no answer gives up at the timeout.
func TestRoutinePiRefreshGivesUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	stub := filepath.Join(t.TempDir(), "pi")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ntrap '' INT\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := piCatalogRefreshTimeout
	piCatalogRefreshTimeout = 200 * time.Millisecond
	t.Cleanup(func() { piCatalogRefreshTimeout = old })

	start := time.Now()
	err := refreshPiModelCatalog(stub, nil, true)
	if err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Errorf("err = %v, want a timeout", err)
	}
	// The stub ignores the interrupt, so this also covers the kill after
	// piCatalogStopGrace.
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s, want about the timeout plus the stop grace", took)
	}
}

func TestPiOffline(t *testing.T) {
	for _, tt := range []struct {
		args, env []string
		want      bool
	}{
		{nil, []string{"PATH=/bin"}, false},
		{[]string{"--offline", "-p", "hi"}, nil, true},
		{nil, []string{"PI_OFFLINE=1"}, true},
		// Pi's model runtime only asks whether PI_OFFLINE is set.
		{nil, []string{"PI_OFFLINE=0"}, true},
	} {
		if got := piOffline(tt.args, tt.env); got != tt.want {
			t.Errorf("piOffline(%q, %q) = %v, want %v", tt.args, tt.env, got, tt.want)
		}
	}
}

// The catalog refresh gets the dummy keys Pi itself no longer does.
func TestPiCatalogEnvHasDummyKeys(t *testing.T) {
	env := piCatalogEnv(toolEnv("pi", 7331, false, "", claudeAuthPlan{}, []string{"PATH=/bin"}))
	for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
		if got, _ := envValue(env, key); got != "teleport" {
			t.Errorf("%s = %q, want teleport", key, got)
		}
	}
	if got, _ := envValue(env, "PATH"); got != "/bin" {
		t.Errorf("PATH = %q, want the inherited /bin", got)
	}
}

func TestPiRouteOwnModelsConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for value, want := range map[string]bool{"true": true, "1": true, "on": true, "false": false, "0": false, "off": false} {
		if err := configSet("pi_route_own_models", value); err != nil {
			t.Fatal(err)
		}
		if cfg, err := config.Load(); err != nil || cfg.PiRouteOwnModels != want {
			t.Errorf("pi_route_own_models %s: config = %+v, %v; want %v", value, cfg, err, want)
		}
	}
	if err := configSet("pi_route_own_models", "maybe"); err == nil {
		t.Error("accepted an invalid boolean")
	}
	if err := configSet("pi_route_own_models", "true"); err != nil {
		t.Fatal(err)
	}
	if err := configUnset("pi_route_own_models"); err != nil {
		t.Fatal(err)
	}
	if cfg, err := config.Load(); err != nil || cfg.PiRouteOwnModels {
		t.Errorf("unset left %+v, %v; want it off", cfg, err)
	}
}

func TestPiModelsDirHonorsEnvironmentOverride(t *testing.T) {
	want := filepath.Join(t.TempDir(), "custom-agent-dir")
	t.Setenv("PI_CODING_AGENT_DIR", want)
	got, err := piModelsDir()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("piModelsDir = %q, want %q", got, want)
	}
}

// A ~/ prefix goes through the same expandHome helper the tbot.dir config
// uses, rather than pi.go carrying its own path handling.
func TestPiModelsDirExpandsTilde(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "~/pi-agent")
	got, err := piModelsDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "pi-agent"); got != want {
		t.Fatalf("piModelsDir = %q, want %q", got, want)
	}
}

func writePiStoreFixture(t *testing.T, piDir string) {
	t.Helper()
	store := map[string]piStoreProvider{
		piAnthropic: {Models: []map[string]any{{
			"id":       "anthropic-model",
			"provider": piAnthropic,
			"api":      "anthropic-messages",
			"baseUrl":  "https://api.anthropic.com",
		}}},
		piOpenAI: {Models: []map[string]any{{
			"id":       "openai-model",
			"provider": piOpenAI,
			"api":      "openai-responses",
			"baseUrl":  "https://api.openai.com/v1",
		}}},
	}
	writeJSONFixture(t, filepath.Join(piDir, "models-store.json"), store)
}

func writeJSONFixture(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
