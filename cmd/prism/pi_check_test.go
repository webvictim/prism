package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// Pi 1.8.0's report on a models.json carrying a newer catalog's value.
const piSchemaReport = `Warning: models.json error: Invalid models.json schema:
  - providers.openai.models.0.compat.supportsTemperature: must be boolean
  - providers.openai.models.0.compat.supportsTemperature: must be boolean
  - providers.llama-swap.models.0.contextWindow: must be number

File: /tmp/x/models.json
provider  model
`

func TestParsePiSchemaErrors(t *testing.T) {
	got := parsePiSchemaErrors(piSchemaReport)
	want := []string{"providers.openai.models.0.compat.supportsTemperature", "providers.llama-swap.models.0.contextWindow"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := parsePiSchemaErrors("provider  model\nopenai  gpt-6-luna\n"); got != nil {
		t.Fatalf("a clean listing: got %q", got)
	}
}

// piIssue39 is models.json as prism wrote it after the 2026-12-08 catalog:
// "effort-none" on OpenAI entries, booleans on Claude ones, and a user's
// own provider that prism doesn't touch.
const piIssue39 = `{
  "providers": {
    "anthropic": {"models": [{"id": "claude-opus-5-5", "compat": {"supportsTemperature": false, "supportsMidConvoEffort": false}}]},
    "openai": {"models": [
      {"id": "gpt-6-luna", "compat": {"supportsTemperature": "effort-none", "supportsMidConvoEffort": false}},
      {"id": "gpt-6.1-sol", "compat": {"supportsTemperature": "effort-none"}}
    ]},
    "prism-openai": {"models": [{"id": "gpt-6-luna", "compat": {"supportsTemperature": "effort-none"}}]},
    "llama-swap": {"models": [{"id": "local", "compat": {"supportsTemperature": "effort-none"}}]}
  }
}`

// fakePi rejects "effort-none" as Pi 1.8.0 does, reporting at most two
// errors a run (Pi reports eight), so dropping must not need one run per
// entry.
func fakePi(calls *int) func([]byte) ([]string, error) {
	return func(data []byte) ([]string, error) {
		*calls++
		var root struct {
			Providers map[string]struct {
				Models []map[string]any `json:"models"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(data, &root); err != nil {
			return nil, err
		}
		var paths []string
		for _, id := range []string{"openai", "prism-openai", "llama-swap"} {
			for i, m := range root.Providers[id].Models {
				if c, _ := m["compat"].(map[string]any); c != nil {
					if _, ok := c["supportsTemperature"].(string); ok && len(paths) < 2 {
						paths = append(paths, "providers."+id+".models."+strconv.Itoa(i)+".compat.supportsTemperature")
					}
				}
			}
		}
		return paths, nil
	}
}

func TestPiCheckModelsDropsWhatPiRefuses(t *testing.T) {
	calls := 0
	v := &piValidator{check: fakePi(&calls)}
	out, dropped := piCheckModels(v, []byte(piIssue39), nil)

	var root struct {
		Providers map[string]struct {
			Models []map[string]any `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(out, &root); err != nil {
		t.Fatal(err)
	}
	compat := func(p string, i int) map[string]any {
		c, _ := root.Providers[p].Models[i]["compat"].(map[string]any)
		return c
	}
	for _, at := range []struct {
		p string
		i int
	}{{"openai", 0}, {"openai", 1}, {"prism-openai", 0}} {
		if _, ok := compat(at.p, at.i)["supportsTemperature"]; ok {
			t.Errorf("%s model %d still has supportsTemperature", at.p, at.i)
		}
	}
	if compat("openai", 0)["supportsMidConvoEffort"] != false {
		t.Error("prism's own compat setting went with it")
	}
	if compat("anthropic", 0)["supportsTemperature"] != false {
		t.Error("a boolean Pi accepts was dropped")
	}
	if compat("llama-swap", 0)["supportsTemperature"] != "effort-none" {
		t.Error("a provider that isn't prism's was changed")
	}
	if len(dropped) != 3 {
		t.Errorf("dropped %q, want the three of prism's", dropped)
	}
	if got := piDroppedSummary(dropped); got != "compat.supportsTemperature (2 openai, 1 prism-openai)" {
		t.Errorf("summary %q", got)
	}
	// The first run drops the value everywhere; the next sees only the
	// user's provider, which prism leaves, and stops.
	if calls > 3 {
		t.Errorf("%d checks", calls)
	}
}

func TestPiCheckModelsRemembersAcceptedResults(t *testing.T) {
	calls := 0
	accept := func([]byte) ([]string, error) { calls++; return nil, nil }
	v := &piValidator{check: accept, stamp: "pi 1.8.0", memo: filepath.Join(t.TempDir(), "memo.json")}
	data := []byte(`{"providers": {}}` + "\n")

	piCheckModels(v, data, nil)
	piCheckModels(v, data, data)
	if calls != 1 {
		t.Fatalf("the same file and Pi were checked %d times", calls)
	}
	v.stamp = "pi 1.9.0"
	piCheckModels(v, data, data)
	if calls != 2 {
		t.Fatal("a new Pi wasn't asked")
	}
}

func TestPiCheckModelsRemembersTheFixedFile(t *testing.T) {
	calls := 0
	v := &piValidator{check: fakePi(&calls), stamp: "pi", memo: filepath.Join(t.TempDir(), "memo.json")}
	fixed, _ := piCheckModels(v, []byte(piIssue39), nil)
	before := calls
	// The next launch builds the same file from the same catalog, and
	// finds the fixed one on disk.
	again, dropped := piCheckModels(v, []byte(piIssue39), fixed)
	if calls != before || string(again) != string(fixed) || dropped != nil {
		t.Fatalf("checked again (%d → %d), or a different answer", before, calls)
	}
}

func TestPiCheckModelsWithoutAPi(t *testing.T) {
	broken := func([]byte) ([]string, error) { return nil, errFakePi }
	memo := filepath.Join(t.TempDir(), "memo.json")
	out, dropped := piCheckModels(&piValidator{check: broken, memo: memo}, []byte(piIssue39), nil)
	if string(out) != piIssue39 || dropped != nil {
		t.Fatal("a Pi that can't run changed the file")
	}
	if _, err := os.Stat(memo); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a check that never ran was remembered")
	}
	if out, _ := piCheckModels(nil, []byte(piIssue39), nil); string(out) != piIssue39 {
		t.Fatal("no validator changed the file")
	}
}

var errFakePi = errors.New("pi: not found")

// A launch asks the Pi it runs, offline and in a scratch directory, never
// Pi's own, about the models.json it writes.
func TestPiLaunchChecksModelsWithPi(t *testing.T) {
	sb := newToolSandbox(t, "pi")
	sb.launch(t, cmdPi, []string{"-p", "hi"})
	var checks []toolRun
	for _, r := range sb.runs(t) {
		if isPiCheckRun(r) {
			checks = append(checks, r)
		}
	}
	if len(checks) != 1 {
		t.Fatalf("%d checks, want one", len(checks))
	}
	if got, _ := envValue(checks[0].env, "PI_OFFLINE"); got != "1" {
		t.Errorf("PI_OFFLINE = %q, want 1", got)
	}
	if piValidate != nil {
		t.Error("the launch left its validator behind")
	}
}
