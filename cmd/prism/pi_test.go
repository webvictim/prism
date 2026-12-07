package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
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

// Pi reads a models.json saved with a byte-order mark, so prism must too.
func TestLoadPiConfigReadsABOM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte("\xef\xbb\xbf{\"providers\":{\"llama-swap\":{}}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := loadPiConfig(path)
	if err != nil {
		t.Fatalf("loadPiConfig: %v", err)
	}
	if _, ok := config["providers"].(map[string]any)["llama-swap"]; !ok {
		t.Fatalf("providers = %v, want llama-swap kept", config["providers"])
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
	_, err := preparePiForLaunch(piDir, 7444, false, false, filepath.Join(t.TempDir(), "marker"), nil, func(routine bool) error {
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
		var wantAffinity any
		if provider == piAnthropic {
			wantAffinity = true
		}
		checkPiAffinity(t, model, wantAffinity)
	}
}

func TestWritePiModelsConfigPreservesBuiltInAffinityOptOut(t *testing.T) {
	piDir := t.TempDir()
	const disabled = "disabled"
	const enabled = "catalog-default"
	const narrowed = "not-in-catalog"
	writeJSONFixture(t, filepath.Join(piDir, "models-store.json"), map[string]piStoreProvider{
		piAnthropic: {Models: []map[string]any{
			{"id": disabled, "api": "anthropic-messages"},
			{"id": enabled, "api": "anthropic-messages", "compat": map[string]any{piSessionAffinity: false, "supportsTemperature": false}},
		}},
	})
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{
		"providers": map[string]any{piAnthropic: map[string]any{
			"models": []map[string]any{{"id": disabled, "compat": map[string]any{piSessionAffinity: false}}},
		}},
	})
	readModels := func(only string) []map[string]any {
		t.Helper()
		res, err := writePiModelsConfig(piDir, 7331, false, only, "", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := loadPiConfig(res.Path)
		if err != nil {
			t.Fatal(err)
		}
		return piConfiguredModels(cfg["providers"].(map[string]any)[piAnthropic].(map[string]any))
	}
	models := readModels("")
	if len(models) != 2 {
		t.Fatalf("built-in models = %v, want two", models)
	}
	checkPiAffinity(t, models[0], false)
	checkPiAffinity(t, models[1], true)
	if got := models[1]["compat"].(map[string]any)["supportsTemperature"]; got != false {
		t.Errorf("unrelated compat setting changed to %v", got)
	}
	models = readModels(narrowed)
	if len(models) != 1 || models[0]["id"] != narrowed {
		t.Fatalf("narrowed models = %v, want synthesized model %q", models, narrowed)
	}
	checkPiAffinity(t, models[0], true)
}

func checkPiAffinity(t *testing.T, model map[string]any, want any) {
	t.Helper()
	checkPiCompat(t, model, piSessionAffinity, want)
}

func checkPiCompat(t *testing.T, model map[string]any, key string, want any) {
	t.Helper()
	compat, _ := model["compat"].(map[string]any)
	if got := compat[key]; got != want {
		t.Errorf("model %v: %s = %v, want %v", model["id"], key, got, want)
	}
}

// Pi refreshes its built-in catalogs on its own only with a key, so a
// launch starts a refresh for it at most once a day, as recorded in
// prism's marker file. One that couldn't start only warns, and is
// recorded too, so the next launch doesn't try again straight away.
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
				writePiCatalogAttempt(marker, piCatalogAttempt{At: time.Now().Add(-tt.lastTry)})
			}
			refreshes := 0
			if _, err := preparePiForLaunch(piDir, 7331, tt.routeOwn, tt.offline, marker, nil, func(routine bool) error {
				refreshes++
				if !routine {
					t.Error("an existing catalog got a bootstrap refresh")
				}
				return errors.New("no pi")
			}); err != nil {
				t.Fatalf("preparePiForLaunch: %v", err)
			}
			if refreshes != tt.want {
				t.Errorf("catalog refreshes = %d, want %d", refreshes, tt.want)
			}
			if at := readPiCatalogAttempt(marker).At; tt.want == 1 && time.Since(at) > time.Minute {
				t.Errorf("attempt recorded at %v, want now, so the next launch doesn't try again", at)
			}
		})
	}
}

// A background refresh that didn't move the catalog's checkedAt is
// reported once, at a launch after it had time to finish, and the next
// attempt still waits for the day.
func TestPreparePiForLaunchReportsAFailedRefreshOnce(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	marker := filepath.Join(t.TempDir(), piCatalogMarkerFile)
	refresh := func(bool) error { t.Error("refreshed again within the day"); return nil }

	launch := func() string {
		return captureStderr(t, func() {
			if _, err := preparePiForLaunch(piDir, 7331, false, false, marker, nil, refresh); err != nil {
				t.Fatalf("preparePiForLaunch: %v", err)
			}
		})
	}

	// The fixture's catalog was checked two days ago.
	writePiCatalogAttempt(marker, piCatalogAttempt{At: time.Now().Add(-30 * time.Second)})
	if out := launch(); out != "" {
		t.Errorf("an attempt still within its grace was reported: %q", out)
	}
	writePiCatalogAttempt(marker, piCatalogAttempt{At: time.Now().Add(-time.Hour)})
	if out := launch(); !strings.Contains(out, "couldn't refresh Pi's model catalog") || !strings.Contains(out, marker+".log") {
		t.Errorf("first launch after a failed attempt said %q, want the failure and its log", out)
	}
	if out := launch(); out != "" {
		t.Errorf("second launch said %q, want nothing: the failure was reported", out)
	}

	// A refresh that worked moved checkedAt past its attempt.
	writePiCatalogAttempt(marker, piCatalogAttempt{At: time.Now().Add(-time.Hour)})
	store := map[string]piStoreProvider{}
	for _, p := range []string{piAnthropic, piOpenAI} {
		store[p] = piStoreProvider{Models: []map[string]any{{"id": p + "-model"}}, CheckedAt: time.Now().UnixMilli()}
	}
	writeJSONFixture(t, filepath.Join(piDir, "models-store.json"), store)
	if out := launch(); out != "" {
		t.Errorf("a refresh that worked was reported: %q", out)
	}
}

// The marker #10 first wrote held a bare time. It still counts as an
// attempt, and one not to report.
func TestReadPiCatalogAttemptReadsTheOldFormat(t *testing.T) {
	marker := filepath.Join(t.TempDir(), piCatalogMarkerFile)
	if err := os.WriteFile(marker, []byte("2026-12-01T10:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := readPiCatalogAttempt(marker)
	if !a.At.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || !a.Reported {
		t.Errorf("attempt = %+v", a)
	}
}

func TestPreparePiForLaunchRejectsIncompleteRefresh(t *testing.T) {
	piDir := t.TempDir()
	_, err := preparePiForLaunch(piDir, 7331, false, false, "", nil, func(bool) error {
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

	if _, err := preparePiForLaunch(piDir, 7331, false, true, "", nil, func(bool) error {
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

// The user's own settings on Pi's built-in providers survive a launch, and
// a key of theirs there means Pi lists the mirror.
func TestWritePiModelsConfigKeepsTheUsersProviderSettings(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	headers := map[string]any{"OpenAI-Organization": "org-1"}
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{
		"providers": map[string]any{piOpenAI: map[string]any{"apiKey": "sk-users-own", "headers": headers}},
	})
	res, err := writePiModelsConfig(piDir, 7331, false, "", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadPiConfig(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	entry := cfg["providers"].(map[string]any)[piOpenAI].(map[string]any)
	models, _ := entry["models"].([]any)
	if entry["apiKey"] != "sk-users-own" || !reflect.DeepEqual(entry["headers"], headers) || len(models) != 1 {
		t.Errorf("openai = %v, want the user's key and headers beside the mirror", entry)
	}
	if !res.Keyed[piOpenAI] || res.Keyed[piAnthropic] {
		t.Errorf("Keyed = %v, want openai only", res.Keyed)
	}

	// Keying the mirror (pi_route_own_models) leaves the user's key alone.
	if _, err := writePiModelsConfig(piDir, 7331, true, "", "", nil, false); err != nil {
		t.Fatal(err)
	}
	if cfg, err = loadPiConfig(res.Path); err != nil {
		t.Fatal(err)
	}
	if k := cfg["providers"].(map[string]any)[piOpenAI].(map[string]any)["apiKey"]; k != "sk-users-own" {
		t.Errorf("keyed mirror: openai apiKey = %v, want the user's", k)
	}
}

// A key Pi skips (a variable that is empty, or null) doesn't list the mirror.
func TestWritePiModelsConfigIgnoresAnUnusableKey(t *testing.T) {
	t.Setenv("PRISM_TEST_NO_KEY", "")
	for _, key := range []any{"$PRISM_TEST_NO_KEY", nil} {
		piDir := t.TempDir()
		writePiStoreFixture(t, piDir)
		writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{
			"providers": map[string]any{piOpenAI: map[string]any{"apiKey": key}},
		})
		res, err := writePiModelsConfig(piDir, 7331, false, "", "", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if res.Keyed[piOpenAI] {
			t.Errorf("apiKey %v counted as a key", key)
		}
	}
}

// A models.json linked into a read-only directory (the Nix store, say)
// can't be written; the launch says so and goes ahead.
func TestPreparePiForLaunchStartsWhenModelsJSONIsReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user can't write")
	}
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	ro := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFixture(t, filepath.Join(ro, "models.json"), map[string]any{"providers": map[string]any{}})
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	if err := os.Symlink(filepath.Join(ro, "models.json"), filepath.Join(piDir, "models.json")); err != nil {
		t.Fatal(err)
	}
	var err error
	warned := captureStderr(t, func() {
		_, err = preparePiForLaunch(piDir, 7331, false, true, "", nil, func(bool) error { return errors.New("unexpected refresh") })
	})
	if err != nil {
		t.Fatalf("preparePiForLaunch: %v", err)
	}
	if !strings.Contains(warned, "not refreshing Pi's models") {
		t.Errorf("stderr = %q, want a line saying models.json wasn't written", warned)
	}
}

// An edit saved while a launch asks the gateway about a new model is kept,
// and the launch goes ahead.
func TestPreparePiForLaunchKeepsAnEditMadeDuringTheProbe(t *testing.T) {
	piDir := t.TempDir()
	writePiStoreFixture(t, piDir)
	path := filepath.Join(piDir, "models.json")
	writeJSONFixture(t, path, map[string]any{"providers": map[string]any{}})
	edit := `{"providers":{"llama-swap":{"baseUrl":"http://127.0.0.1:9292/v1"}}}`
	src, _ := fakeVia(nil, []string{"kimi"}, "kimi")
	probe := src.Probe
	src.Probe = func(m string) (string, error) {
		if err := os.WriteFile(path, []byte(edit), 0o600); err != nil {
			t.Error(err)
		}
		return probe(m)
	}
	var err error
	warned := captureStderr(t, func() {
		_, err = preparePiForLaunch(piDir, 7331, false, true, "", src, func(bool) error { return errors.New("unexpected refresh") })
	})
	if err != nil {
		t.Fatalf("preparePiForLaunch: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != edit {
		t.Errorf("models.json = %s, want the edit kept", b)
	}
	if !strings.Contains(warned, "models.json changed") {
		t.Errorf("stderr = %q, want a line saying the file was left alone", warned)
	}
}

// A config linked from a dotfiles repo (stow, chezmoi) is
// written through the link.
func TestWriteFileAtomicKeepsASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "opencode.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := writeFileAtomic(link, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced by a file (%v)", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != `{"a":1}` {
		t.Fatalf("target = %q, %v; want the new contents", b, err)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("target mode = %v, want 0600 kept", fi.Mode().Perm())
	}
}

// A routine refresh returns once Pi has started, leaves it running, and
// puts its output in the log rather than on the terminal.
func TestRoutinePiRefreshRunsInTheBackground(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "pi")
	done := filepath.Join(dir, "done")
	script := "#!/bin/sh\necho \"refreshing $*\"\nsleep 1\ntouch " + done + "\n"
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "refresh.log")

	start := time.Now()
	if err := refreshPiModelCatalog(stub, nil, true, logPath); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("took %s, want it not to wait for the refresh", took)
	}
	if _, err := os.Stat(done); err == nil {
		t.Error("the refresh had already finished when it returned")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(done); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the refresh never finished")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if b, _ := os.ReadFile(logPath); !strings.Contains(string(b), "refreshing update --models") {
		t.Errorf("log = %q, want the refresh's output", b)
	}
}

// Pi may be writing its catalog while prism reads it.
func TestLoadPiStoreWaitsOutAWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-store.json")
	if err := os.WriteFile(path, []byte(`{"anthropic": {"models": [{"id"`), 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = os.WriteFile(path, []byte(`{"anthropic": {"models": [{"id": "m"}], "checkedAt": 5}}`), 0o600)
	}()
	store, err := loadPiStore(path)
	if err != nil {
		t.Fatalf("loadPiStore: %v", err)
	}
	if got := store[piAnthropic]; len(got.Models) != 1 || got.CheckedAt != 5 {
		t.Errorf("store = %+v", store)
	}
}

func TestLoadPiStoreEmptyAndBroken(t *testing.T) {
	old := piStoreReadPatience
	piStoreReadPatience = 100 * time.Millisecond
	t.Cleanup(func() { piStoreReadPatience = old })
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.json")
	broken := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPiStore(empty); !errors.Is(err, errPiStoreMissing) {
		t.Errorf("empty file: err = %v, want errPiStoreMissing", err)
	}
	if _, err := loadPiStore(broken); err == nil || errors.Is(err, errPiStoreMissing) {
		t.Errorf("broken file: err = %v, want a parse error", err)
	}
}

// When Pi's default is one of its own models and the mirror has no key,
// Pi starts on another model without a word, so prism says so.
func TestPiDefaultModelNote(t *testing.T) {
	piDir := t.TempDir()
	writeJSONFixture(t, filepath.Join(piDir, "models.json"), map[string]any{"providers": map[string]any{
		"prism-anthropic": map[string]any{"models": []any{map[string]any{"id": "claude-x", "name": "claude-x via prism"}}},
	}})
	unkeyed := piResult{Path: filepath.Join(piDir, "models.json"), Hijacked: map[string]int{piAnthropic: 3, piOpenAI: 3}, Keyed: map[string]bool{}}
	keyed := piResult{Path: unkeyed.Path, Hijacked: unkeyed.Hijacked, Keyed: map[string]bool{piAnthropic: true}}
	settings := func(provider, model string) {
		writeJSONFixture(t, filepath.Join(piDir, "settings.json"), map[string]any{"defaultProvider": provider, "defaultModel": model})
	}

	settings(piAnthropic, "claude-x")
	if note := piDefaultModelNote(piDir, unkeyed, nil); !strings.Contains(note, "anthropic/claude-x") || !strings.Contains(note, `"claude-x via prism"`) || !strings.Contains(note, "pi_route_own_models") {
		t.Errorf("note = %q, want the default, its via prism twin and the config key", note)
	}
	settings(piOpenAI, "gpt-y")
	if note := piDefaultModelNote(piDir, unkeyed, nil); !strings.Contains(note, "openai/gpt-y") || !strings.Contains(note, "pick another with /model") {
		t.Errorf("note without a twin = %q", note)
	}
	// Pi reads a settings.json that starts with a byte-order mark.
	if err := os.WriteFile(filepath.Join(piDir, "settings.json"), []byte("\xef\xbb\xbf{\"defaultProvider\":\"openai\",\"defaultModel\":\"gpt-y\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if note := piDefaultModelNote(piDir, unkeyed, nil); !strings.Contains(note, "openai/gpt-y") {
		t.Errorf("settings.json with a BOM: note = %q, want the default", note)
	}

	settings(piAnthropic, "claude-x")
	for name, tt := range map[string]struct {
		res  piResult
		args []string
	}{
		"mirror keyed":     {keyed, nil},
		"--model given":    {unkeyed, []string{"--model", "anthropic/claude-x"}},
		"--model= given":   {unkeyed, []string{"--model=claude-x"}},
		"--provider given": {unkeyed, []string{"--provider", "anthropic"}},
		"--models given":   {unkeyed, []string{"--models", "anthropic/claude-x"}},
	} {
		if note := piDefaultModelNote(piDir, tt.res, tt.args); note != "" {
			t.Errorf("%s: note = %q, want none", name, note)
		}
	}
	writeJSONFixture(t, filepath.Join(piDir, "auth.json"), map[string]any{piAnthropic: map[string]any{"type": "api_key", "key": "k"}})
	if note := piDefaultModelNote(piDir, unkeyed, nil); note != "" {
		t.Errorf("with a credential in auth.json: note = %q, want none", note)
	}
	// Pi reads an auth.json that starts with a byte-order mark too.
	if err := os.WriteFile(filepath.Join(piDir, "auth.json"), []byte("\xef\xbb\xbf{\"anthropic\":{\"type\":\"api_key\",\"key\":\"k\"}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if note := piDefaultModelNote(piDir, unkeyed, nil); note != "" {
		t.Errorf("with a credential in an auth.json with a BOM: note = %q, want none", note)
	}
	if err := os.Remove(filepath.Join(piDir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	settings("llama-swap", "local")
	if note := piDefaultModelNote(piDir, unkeyed, nil); note != "" {
		t.Errorf("a default of the user's own: note = %q, want none", note)
	}
}

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	fn()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
	// Pi expands a bare ~ in PI_CODING_AGENT_DIR too.
	t.Setenv("PI_CODING_AGENT_DIR", "~")
	if got, err := piModelsDir(); err != nil || got != home {
		t.Fatalf("piModelsDir with ~ = %q, %v; want %q", got, err, home)
	}
}

func writePiStoreFixture(t *testing.T, piDir string) {
	t.Helper()
	// Pi last fetched it two days ago.
	checked := time.Now().Add(-48 * time.Hour).UnixMilli()
	store := map[string]piStoreProvider{
		piAnthropic: {Models: []map[string]any{{
			"id":       "anthropic-model",
			"provider": piAnthropic,
			"api":      "anthropic-messages",
			"baseUrl":  "https://api.anthropic.com",
			"compat": map[string]any{
				"supportsMessageThreads":         true,
				"supportsMidConvoSystemMessages": true,
				"supportsMidConvoToolChanges":    true,
			},
		}}, CheckedAt: checked},
		piOpenAI: {Models: []map[string]any{{
			"id":       "openai-model",
			"provider": piOpenAI,
			"api":      "openai-responses",
			"baseUrl":  "https://api.openai.com/v1",
		}}, CheckedAt: checked},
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

// Pi 1.7.0 refuses one of its own models whose provider has no key, so a
// provider its command line names gets one, read the way Pi reads them.
func TestPiArgKeys(t *testing.T) {
	const (
		anthropicKey = "ANTHROPIC_API_KEY=teleport"
		openaiKey    = "OPENAI_API_KEY=teleport"
	)
	for _, tt := range []struct {
		args []string
		env  []string
	}{
		{[]string{"-p", "hi"}, nil},
		{[]string{"-p", "--model", "openai/gpt-6-luna", "hi"}, []string{openaiKey}},
		{[]string{"--model", "openai/gpt-6-luna:high"}, []string{openaiKey}},
		{[]string{"--provider", "Anthropic", "--model", "claude-sonnet-5"}, []string{anthropicKey}},
		{[]string{"--provider", "prism-openai"}, nil},
		{[]string{"--models", "anthropic/claude-sonnet-5, OPENAI/gpt-6-luna"}, []string{anthropicKey, openaiKey}},
		{[]string{"--model", "claude-sonnet-5", "--models", "prism-openai/gpt-6-luna"}, nil},
		// Pi reads no flags after "--", and refuses a flag with no value.
		{[]string{"-p", "--", "--model", "openai/gpt-6-luna"}, nil},
		{[]string{"-p", "--model"}, nil},
	} {
		if got := piArgKeys(tt.args); !slices.Equal(got, tt.env) {
			t.Errorf("piArgKeys(%q) = %v, want %v", tt.args, got, tt.env)
		}
	}
}

func TestPiAgentDirArg(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"-p", "hi"}, ""},
		{[]string{"--agent-dir", "/x", "-p", "hi"}, "/x"},
		{[]string{"--agent-dir", "/x", "--agent-dir", "/y"}, "/y"},
		// Pi has no --agent-dir=X form, and reads no flags after "--".
		{[]string{"--agent-dir=/x"}, ""},
		{[]string{"-p", "--", "--agent-dir", "/x"}, ""},
		// With no value Pi refuses to start.
		{[]string{"--agent-dir"}, ""},
	} {
		if got := piAgentDirArg(tt.args); got != tt.want {
			t.Errorf("piAgentDirArg(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}
