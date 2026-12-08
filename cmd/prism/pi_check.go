package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/config"
)

// Pi's catalog (models-store.json) is published apart from Pi's releases
// and loaded without the models.json validator, so it can carry values
// the installed Pi refuses in models.json: on 2026-12-08 it gained
// compat.supportsTemperature "effort-none", where Pi 1.8.0's models.json
// schema takes only a boolean (#39). prism copies catalog entries into
// models.json, and Pi rejects that file whole, prism's own providers
// included. So before writing, prism has the installed Pi check the file
// and leaves out what it rejects in the entries that are prism's.
//
// Left out, a field is unset, which is how the installed Pi reads most
// values it doesn't know anyway: 1.8.0 reads supportsTemperature only on
// Messages requests, as `?? true`.

// piValidator checks a models.json with the Pi that will read it. A nil
// piValidate writes without checking (tests, and no Pi to ask).
type piValidator struct {
	// check returns the paths Pi rejects, as Pi prints them
	// ("providers.openai.models.11.compat.supportsTemperature").
	check func(data []byte) ([]string, error)
	// stamp names the Pi binary (path, size, mtime) and memo is where the
	// last check is remembered, so an unchanged catalog and Pi aren't
	// checked again at every launch.
	stamp, memo string
}

var piValidate *piValidator

// newPiValidator checks with bin, the Pi prism runs. memo may be empty.
func newPiValidator(bin, memo string) *piValidator {
	return &piValidator{
		check: func(data []byte) ([]string, error) { return runPiModelsCheck(bin, data) },
		stamp: piStamp(bin),
		memo:  memo,
	}
}

// piStamp identifies the Pi behind bin, so an upgrade is checked again:
// the file it resolves to, and for Pi's own installer, whose launcher
// script stays the same across upgrades, the version it runs.
func piStamp(bin string) string {
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		real = bin
	}
	stamp := real
	if info, err := os.Stat(real); err == nil {
		stamp += fmt.Sprintf("|%d|%d", info.Size(), info.ModTime().UnixNano())
	}
	if v, err := os.ReadFile(filepath.Join(filepath.Dir(real), "..", "install", "current-version")); err == nil {
		stamp += "|" + strings.TrimSpace(string(v))
	}
	return stamp
}

// piCheckMemoPath is where the last check is remembered, in prism's
// config directory; empty when there is none.
func piCheckMemoPath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "pi-models-check.json")
}

// piCheckTimeout bounds one check; Pi 1.8.0 takes about 0.3s.
const piCheckTimeout = 15 * time.Second

// runPiModelsCheck loads data as models.json in a scratch agent directory,
// offline, and reads what Pi reports about it.
func runPiModelsCheck(bin string, data []byte) ([]string, error) {
	dir, err := os.MkdirTemp("", "prism-pi-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "models.json"), data, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), piCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--list-models")
	cmd.Env = append(os.Environ(), "PI_CODING_AGENT_DIR="+dir, "PI_OFFLINE=1")
	cmd.Stdin = nil
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s --list-models: %w", bin, err)
	}
	return parsePiSchemaErrors(stderr.String()), nil
}

// parsePiSchemaErrors reads the paths out of Pi's report on models.json:
//
//	Warning: models.json error: Invalid models.json schema:
//	  - providers.openai.models.0.compat.supportsTemperature: must be boolean
func parsePiSchemaErrors(out string) []string {
	var paths []string
	in := false
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "Invalid models.json schema:") {
			in = true
			continue
		}
		if !in {
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if !ok {
			in = false
			continue
		}
		if path, _, ok := strings.Cut(rest, ": "); ok && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// piCheckMemo is the last check's input and output, by hash.
type piCheckMemo struct {
	Pi        string `json:"pi"`
	Candidate string `json:"candidate"`
	Result    string `json:"result"`
}

func piHash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// piCheckModels returns data with the fields Pi rejects left out of
// prism's providers, and which fields those were ("openai/gpt-6-luna:
// compat.supportsTemperature"). A Pi that can't be run, or a rejection
// outside prism's entries, leaves the rest as it is: the file is written
// as before.
//
// orig is the file as it is now: when the memo says the same input gave
// it last time, it is the answer without asking Pi again.
func piCheckModels(v *piValidator, data, orig []byte) ([]byte, []string) {
	if v == nil {
		return data, nil
	}
	var memo piCheckMemo
	if v.memo != "" {
		if b, err := os.ReadFile(v.memo); err == nil && json.Unmarshal(b, &memo) == nil &&
			memo.Pi == v.stamp && memo.Candidate == piHash(data) {
			if memo.Result == memo.Candidate {
				return data, nil
			}
			if piHash(orig) == memo.Result {
				return orig, nil
			}
		}
	}

	candidate := data
	var dropped []string
	clean := false // remembered only once Pi accepts prism's part
	for range 5 {
		paths, err := v.check(data)
		if err != nil {
			break
		}
		// What's wrong in a provider of the user's own isn't prism's to
		// change, nor a reason to ask again next time.
		paths = slices.DeleteFunc(paths, func(path string) bool {
			parts := strings.Split(path, ".")
			return len(parts) < 2 || parts[0] != "providers" || !piPrismProvider(parts[1])
		})
		if len(paths) == 0 {
			clean = true
			break
		}
		next, gone := piDropPaths(data, paths)
		if len(gone) == 0 {
			break
		}
		data, dropped = next, append(dropped, gone...)
	}
	if clean && v.memo != "" {
		if b, err := json.Marshal(piCheckMemo{Pi: v.stamp, Candidate: piHash(candidate), Result: piHash(data)}); err == nil {
			_ = os.WriteFile(v.memo, b, 0o600)
		}
	}
	return data, dropped
}

// piDropPaths deletes the fields the paths name in model entries of
// prism's providers, and returns the result and what went. Pi lists only
// the first few errors, so a rejected value goes from that field in every
// one of prism's entries: the schema judges a value by its type, the same
// in every entry, and the catalog repeats a new value across models.
func piDropPaths(data []byte, paths []string) ([]byte, []string) {
	var root map[string]any
	if json.Unmarshal(data, &root) != nil {
		return data, nil
	}
	providers, _ := root["providers"].(map[string]any)
	type rejected struct {
		field []string
		value string // as JSON
	}
	var rejects []rejected
	for _, path := range paths {
		parts := strings.Split(path, ".")
		// providers.<id>.models.<n>.<field>[.<field>…]
		if len(parts) < 5 || parts[0] != "providers" || parts[2] != "models" || !piPrismProvider(parts[1]) {
			continue
		}
		models, _ := providers[parts[1]].(map[string]any)["models"].([]any)
		n, err := strconv.Atoi(parts[3])
		if err != nil || n < 0 || n >= len(models) {
			continue
		}
		entry, _ := models[n].(map[string]any)
		if v, ok := piField(entry, parts[4:]); ok {
			b, _ := json.Marshal(v)
			r := rejected{parts[4:], string(b)}
			if !slices.ContainsFunc(rejects, func(o rejected) bool { return slices.Equal(o.field, r.field) && o.value == r.value }) {
				rejects = append(rejects, r)
			}
		}
	}
	var gone []string
	for _, id := range sortedKeys(providerSet(providers)) {
		models, _ := providers[id].(map[string]any)["models"].([]any)
		for _, m := range models {
			entry, _ := m.(map[string]any)
			for _, r := range rejects {
				v, ok := piField(entry, r.field)
				if !ok {
					continue
				}
				if b, _ := json.Marshal(v); string(b) != r.value {
					continue
				}
				parent, _ := piField(entry, r.field[:len(r.field)-1])
				delete(parent.(map[string]any), r.field[len(r.field)-1])
				model, _ := entry["id"].(string)
				gone = append(gone, fmt.Sprintf("%s/%s: %s", id, model, strings.Join(r.field, ".")))
			}
		}
	}
	if len(gone) == 0 {
		return data, nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return data, nil
	}
	return append(out, '\n'), gone
}

// providerSet is the ids of prism's providers in a models.json, for
// sortedKeys.
func providerSet(providers map[string]any) map[string]int {
	ids := map[string]int{}
	for id := range providers {
		if piPrismProvider(id) {
			ids[id] = 0
		}
	}
	return ids
}

// piField follows field through nested objects from entry; an empty field
// is entry itself.
func piField(entry map[string]any, field []string) (any, bool) {
	var cur any = entry
	for _, k := range field {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[k]; !ok {
			return nil, false
		}
	}
	return cur, cur != nil || len(field) == 0
}

// piPrismProvider reports whether a models.json provider's models are
// prism's to write: the mirror of Pi's own two, and the "via prism" ones.
func piPrismProvider(id string) bool {
	if id == piAnthropic || id == piOpenAI {
		return true
	}
	for _, p := range viaPrismProviders {
		if p.ID == id {
			return true
		}
	}
	return false
}

// piDroppedSummary says what was left out, by field: "compat.
// supportsTemperature (26 openai models)".
func piDroppedSummary(dropped []string) string {
	type count struct {
		field     string
		providers map[string]int
	}
	var order []*count
	byField := map[string]*count{}
	for _, d := range dropped {
		where, field, _ := strings.Cut(d, ": ")
		provider, _, _ := strings.Cut(where, "/")
		c := byField[field]
		if c == nil {
			c = &count{field: field, providers: map[string]int{}}
			byField[field] = c
			order = append(order, c)
		}
		c.providers[provider]++
	}
	var parts []string
	for _, c := range order {
		var ps []string
		for _, p := range sortedKeys(c.providers) {
			ps = append(ps, fmt.Sprintf("%d %s", c.providers[p], p))
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", c.field, strings.Join(ps, ", ")))
	}
	return strings.Join(parts, "; ")
}
