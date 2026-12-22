package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/config"
)

// cmdPi starts prism, refreshes Pi's model overrides, and launches Pi.
//
// `prism pi config` was prism's setup command until `prism setup pi`
// replaced it, and it shadows Pi's own `pi config`. It stays as a
// deprecated alias for now, saying where it went; once it goes, `prism pi
// config` reaches Pi's command like any other argument.
func cmdPi(args []string) error {
	if len(args) > 0 && args[0] == "config" {
		fmt.Fprintln(os.Stderr, "prism: `prism pi config` is deprecated and will pass through to Pi's own `pi config` in a future release — use `prism setup pi`")
		return setupPi(args[1:])
	}
	return runToolWithPrismSetup("pi", args, func(bin string, port int, env []string) error {
		piValidate = newPiValidator(bin, piCheckMemoPath())
		defer func() { piValidate = nil }()
		return configurePiForLaunch(bin, port, env, args)
	})
}

// piOffline reports whether Pi will run offline: --offline on its command
// line, or PI_OFFLINE set to anything, which is all Pi's model runtime
// checks.
func piOffline(args, env []string) bool {
	if slices.Contains(args, "--offline") {
		return true
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "PI_OFFLINE=") {
			return true
		}
	}
	return false
}

// Pi resolves a model's base URL from its own registry
// (~/.pi/agent/models-store.json), with per-id overrides in models.json.
// Overrides match *by id*, so an entry whose id Pi doesn't already know is
// simply an extra model nobody selects — it intercepts nothing.
//
// So `prism setup pi` (and `prism pi`, before each launch) does two things
// to models.json:
//
//   - mirrors Pi's registry for its built-in anthropic and openai
//     providers and rewrites only baseUrl, so whichever of Pi's own models
//     is picked goes through prism. The ids come from Pi at runtime, which
//     keeps model names out of prism while preserving each entry's
//     cost/context/compat metadata. The mirror carries prism's dummy key
//     only with pi_route_own_models: with a key Pi lists the provider's
//     whole catalog, most of which the cluster doesn't serve, and without
//     one Pi lists those models only when its environment supplies a key;
//   - adds a "<model> via prism" entry for every model the cluster serves,
//     under providers of prism's own (see via_prism.go), with Pi's
//     metadata for that id when its registry has it.
//
// Both kinds get the gateway's compat fixes. Messages entries routed
// through prism also disable native tool changes and enable session
// affinity by default (piSetMessagesCompat).
func setupPi(args []string) error {
	fs := flag.NewFlagSet("setup pi", flag.ContinueOnError)
	anthropicModel := fs.String("anthropic-model", "", "only route this one of Pi's own Anthropic models through prism, under prism's key (default: all of them)")
	openaiModel := fs.String("openai-model", "", "only route this one of Pi's own OpenAI models through prism, under prism's key (default: all of them)")
	overwrite := fs.Bool("overwrite", false, "replace every provider in models.json with prism's \"via prism\" models only (backs the file up first)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *overwrite && (*anthropicModel != "" || *openaiModel != "") {
		return errors.New("setup pi: --overwrite keeps only the \"via prism\" models, so --anthropic-model and --openai-model don't apply")
	}

	port := localPort()
	piDir, err := piModelsDir()
	if err != nil {
		return err
	}

	var via *viaPrismSource
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	apps, err := configModelApps(cfg)
	switch {
	case err == nil:
		if !portResponds(port) {
			fmt.Fprintf(os.Stderr, "prism: the router isn't answering on 127.0.0.1:%d, so new OpenAI models can't be checked and will be left out — `prism up` first\n", port)
		}
		src := newViaPrismSource(apps, port, os.Stderr)
		if !src.empty() {
			via = &src
		}
	case *overwrite:
		return err
	default:
		fmt.Fprintf(os.Stderr, "prism: not adding \"via prism\" models: %v\n", err)
	}
	if *overwrite && via == nil {
		return errNoViaPrismModels
	}

	if bin, err := resolveToolBin("pi"); err == nil {
		piValidate = newPiValidator(bin, piCheckMemoPath())
		defer func() { piValidate = nil }()
	}
	res, err := writePiModelsConfig(piDir, port, cfg.PiRouteOwnModels, *anthropicModel, *openaiModel, via, *overwrite)
	if err != nil {
		return err
	}
	if len(res.Dropped) > 0 {
		fmt.Fprintf(os.Stderr, "prism: left out of %s what this Pi refuses there, copied from its newer model catalog: %s\n", res.Path, piDroppedSummary(res.Dropped))
	}

	if res.Backup != "" {
		fmt.Fprintf(os.Stderr, "prism: backed up %s to %s\n", res.Path, res.Backup)
	}
	fmt.Fprintf(os.Stderr, "prism: wrote %s\n", res.Path)
	for _, provider := range sortedKeys(res.Hijacked) {
		if res.Keyed[provider] {
			fmt.Fprintf(os.Stderr, "prism: %d of Pi's own %s model(s) now route through prism on 127.0.0.1:%d\n",
				res.Hijacked[provider], provider, port)
			continue
		}
		fmt.Fprintf(os.Stderr, "prism: %d of Pi's own %s model(s) route through prism on 127.0.0.1:%d, listed by Pi only when it has a key for %s (pi_route_own_models adds prism's)\n",
			res.Hijacked[provider], provider, port, provider)
	}
	for _, p := range viaPrismProviders {
		if ms := res.Added[p.ID]; len(ms) > 0 {
			fmt.Fprintf(os.Stderr, "prism: added to %s: %s\n", p.ID, strings.Join(ms, ", "))
		}
	}
	if res.ViaPrism > 0 {
		fmt.Fprintf(os.Stderr, "prism: %d \"via prism\" model(s) on 127.0.0.1:%d\n", res.ViaPrism, port)
	}
	switch {
	case *overwrite:
		fmt.Fprintln(os.Stderr, "prism: launch with `prism exec pi` to keep only these; `prism pi` routes Pi's own models through prism again")
	case *anthropicModel != "" || *openaiModel != "":
		fmt.Fprintln(os.Stderr, "prism: launch with `prism exec pi` to keep this narrowed selection; `prism pi` restores all catalog models")
	default:
		fmt.Fprintln(os.Stderr, "prism: `prism pi` refreshes this configuration automatically before launch")
	}
	return nil
}

// configurePiForLaunch prepares the same environment and model configuration
// that Pi will read, bootstrapping its catalog on a fresh installation.
// args are Pi's.
func configurePiForLaunch(bin string, port int, env, args []string) error {
	offline := piOffline(args, env)
	piDir, err := piModelsDir()
	if err != nil {
		return err
	}
	var via *viaPrismSource
	cfg, _ := config.Load()
	if cfg == nil {
		cfg = &config.Config{}
	}
	if apps := launchModelApps(cfg, "Pi"); apps != nil {
		if src := newViaPrismSource(apps, port, os.Stderr); !src.empty() {
			via = &src
		}
	}
	marker := piCatalogMarkerPath(piDir)
	res, err := preparePiForLaunch(piDir, port, cfg.PiRouteOwnModels, offline, marker, via, func(routine bool) error {
		return refreshPiModelCatalog(bin, piCatalogEnv(env), routine, marker+".log")
	})
	if err != nil {
		return err
	}
	// For a person: a program running `prism pi -p` reads Pi's output.
	if note := piDefaultModelNote(piDir, res, args); note != "" && isTerminal(os.Stderr) {
		fmt.Fprintln(os.Stderr, note)
	}
	return nil
}

// preparePiForLaunch refreshes Pi's catalog when it has to and then writes
// models.json. A missing catalog is fetched first, in the foreground, and
// a launch stops if that fails.
//
// Pi refreshes a built-in provider's catalog on its own only when it has a
// key for that provider, and without pi_route_own_models it usually has
// none, so prism refreshes the catalog itself, at most once per
// piCatalogMaxAge, unless Pi runs offline. That refresh runs in the
// background (refresh(true) only starts it), beside the Pi it launches:
// Pi reads and writes models-store.json under a cross-process lock
// (proper-lockfile), so the two can't see each other's half-written file.
// This launch writes models.json from the catalog already there, and the
// next one from the refreshed one. Nothing waits for it, so nothing kills
// it either: a kill mid-write could leave Pi's lock behind, which would
// hold up Pi's next start for its 30 s staleness limit.
//
// The attempt is recorded in marker (prism's own file, since Pi rewrites
// models-store.json for other providers too). Whether it worked is read
// at a later launch from the catalog itself: a successful `pi update
// --models` moves each provider's checkedAt, even when nothing changed,
// and a failed one leaves it. A failure is reported once, and the next
// attempt still waits for the day to pass, since the catalog already
// there keeps working.
func preparePiForLaunch(piDir string, port int, routeOwn, offline bool, marker string, via *viaPrismSource, refresh func(routine bool) error) (piResult, error) {
	storePath := filepath.Join(piDir, "models-store.json")
	store, err := loadPiStore(storePath)
	if err != nil && !errors.Is(err, errPiStoreMissing) {
		return piResult{}, err
	}

	missing := missingPiStoreProviders(store)
	switch {
	case errors.Is(err, errPiStoreMissing) || len(missing) > 0:
		fmt.Fprintln(os.Stderr, "prism: Pi model catalog is missing or incomplete; running `pi update --models`…")
		if err := refresh(false); err != nil {
			return piResult{}, err
		}
		writePiCatalogAttempt(marker, piCatalogAttempt{At: time.Now()})
		store, err = loadPiStore(storePath)
		if err != nil {
			return piResult{}, err
		}
		missing = missingPiStoreProviders(store)
		if len(missing) > 0 {
			return piResult{}, fmt.Errorf("pi setup: `pi update --models` did not populate %s in %s", strings.Join(missing, " and "), storePath)
		}
	case !routeOwn && !offline && marker != "":
		now := time.Now()
		last := readPiCatalogAttempt(marker)
		if piCatalogAttemptFailed(last, store, now) {
			fmt.Fprintf(os.Stderr, "prism: couldn't refresh Pi's model catalog at %s, so Pi keeps the one it has (next try in a day); see %s\n",
				last.At.Local().Format("Jan 2 15:04"), marker+".log")
			last.Reported = true
			writePiCatalogAttempt(marker, last)
		}
		if last.At.IsZero() || now.Sub(last.At) > piCatalogMaxAge {
			if err := refresh(true); err != nil {
				fmt.Fprintf(os.Stderr, "prism: couldn't start a refresh of Pi's model catalog (next try in a day): %v\n", err)
			}
			writePiCatalogAttempt(marker, piCatalogAttempt{At: now})
		}
	}

	res, err := writePiModelsConfig(piDir, port, routeOwn, "", "", via, false)
	if errors.Is(err, errUnreadablePiConfig) {
		// Pi may well read it, so it's no reason not to start.
		fmt.Fprintf(os.Stderr, "prism: not refreshing Pi's models, so Pi starts with the file as it is: %v (prism can't edit one with comments or trailing commas)\n", err)
		return res, nil
	}
	if errors.Is(err, errChangedMeanwhile) || errors.Is(err, errNotWritten) {
		fmt.Fprintf(os.Stderr, "prism: not refreshing Pi's models: %v\n", err)
		return res, nil
	}
	if err == nil && len(res.Dropped) > 0 {
		fmt.Fprintf(os.Stderr, "prism: left out of Pi's models.json what this Pi refuses there, copied from its newer model catalog: %s\n", piDroppedSummary(res.Dropped))
	}
	return res, err
}

// piCatalogMaxAge is how often at most a launch refreshes Pi's catalog for
// it (see preparePiForLaunch). piCatalogRefreshGrace is how long a
// background refresh gets before a later launch judges it: one took 0.6
// to 0.8 s on 2026-11-29.
const (
	piCatalogMaxAge       = 24 * time.Hour
	piCatalogRefreshGrace = 2 * time.Minute
	piCatalogMarkerFile   = "pi-catalog-refreshed"
)

// piCatalogAttempt is prism's record of its last refresh of one Pi
// directory's catalog.
type piCatalogAttempt struct {
	At time.Time `json:"at"`
	// Reported is set once a failure of this attempt has been reported.
	Reported bool `json:"reported,omitempty"`
}

// readPiCatalogAttempt reads marker, a zero attempt when there is none or
// it can't be read. A bare RFC 3339 time is the format before the record
// became JSON.
func readPiCatalogAttempt(marker string) piCatalogAttempt {
	b, err := os.ReadFile(marker)
	if err != nil {
		return piCatalogAttempt{}
	}
	var a piCatalogAttempt
	if json.Unmarshal(b, &a) == nil {
		return a
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil {
		return piCatalogAttempt{At: t, Reported: true}
	}
	return piCatalogAttempt{}
}

func writePiCatalogAttempt(marker string, a piCatalogAttempt) {
	if marker == "" {
		return
	}
	b, _ := json.Marshal(a)
	if err := os.WriteFile(marker, append(b, '\n'), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "prism: couldn't record the Pi catalog refresh in %s: %v\n", marker, err)
	}
}

// piCatalogAttemptFailed reports whether the attempt last, not yet
// reported and given piCatalogRefreshGrace to finish, left a provider's
// checkedAt in store older than itself. A catalog without checkedAt can't
// say, and isn't taken for a failure.
func piCatalogAttemptFailed(last piCatalogAttempt, store map[string]piStoreProvider, now time.Time) bool {
	if last.At.IsZero() || last.Reported || now.Sub(last.At) < piCatalogRefreshGrace {
		return false
	}
	for _, provider := range []string{piAnthropic, piOpenAI} {
		checked := store[provider].CheckedAt
		if checked != 0 && time.UnixMilli(checked).Before(last.At) {
			return true
		}
	}
	return false
}

// piCatalogMarkerPath is where the last refresh of the catalog in piDir is
// recorded: in prism's config directory, one file per Pi directory, since
// PI_CODING_AGENT_DIR can point Pi at another.
func piCatalogMarkerPath(piDir string) string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(piDir))
	return filepath.Join(dir, fmt.Sprintf("%s-%x", piCatalogMarkerFile, sum[:4]))
}

// piCatalogEnv is the environment for `pi update --models`. Pi fetches a
// built-in provider's catalog only when that provider has a key, so the
// refresh gets prism's dummy keys. Pi itself doesn't (see toolEnv): with a
// key it would also list the provider's whole catalog.
func piCatalogEnv(env []string) []string {
	out := make([]string, 0, len(env)+2)
	out = append(out, env...)
	return append(out, "ANTHROPIC_API_KEY=teleport", "OPENAI_API_KEY=teleport")
}

// refreshPiModelCatalog runs `pi update --models`. A routine refresh only
// starts it, in a session of its own so that a Ctrl-C meant for Pi doesn't
// interrupt a write, with its output in logPath rather than on a terminal
// Pi's TUI owns. It is left to finish after Pi, and prism, have exited.
func refreshPiModelCatalog(bin string, env []string, routine bool, logPath string) error {
	cmd := exec.Command(bin, "update", "--models")
	cmd.Env = env
	if !routine {
		cmd.Stdin, cmd.Stdout = childStdio()
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("run `pi update --models`: %w", err)
		}
		return nil
	}
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd.Stdout, cmd.Stderr = out, out
	setDetachedAttrs(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start `pi update --models`: %w", err)
	}
	// Reaped if it ends while prism still runs; otherwise it outlives it.
	go func() { _ = cmd.Wait() }()
	return nil
}

// piDefaultModelNote explains a launch on which Pi won't start on its
// default model. Pi's settings can name one of its own anthropic or openai
// models, as anyone would have picked while prism keyed those, and Pi
// doesn't list a provider without a key. It then falls back, silently, to
// the first model of the first provider in models.json that it does list,
// which is alphabetical there since prism writes it from a map, so it can
// be a local model of the user's own (seen with Pi 1.7.0). Nothing to say
// when the launch names a model, which Pi refuses clearly itself, when
// Pi's auth.json has a credential for the provider, or when the mirror
// carries prism's key (pi_route_own_models).
func piDefaultModelNote(piDir string, res piResult, args []string) string {
	for _, a := range args {
		for _, flag := range []string{"--model", "--models", "--provider"} {
			if a == flag || strings.HasPrefix(a, flag+"=") {
				return ""
			}
		}
	}
	var settings struct {
		Provider string `json:"defaultProvider"`
		Model    string `json:"defaultModel"`
	}
	// Pi strips a byte-order mark before parsing; Go's decoder refuses one.
	if b, err := os.ReadFile(filepath.Join(piDir, "settings.json")); err != nil || json.Unmarshal(bytes.TrimPrefix(b, utf8BOM), &settings) != nil {
		return ""
	}
	p := settings.Provider
	if (p != piAnthropic && p != piOpenAI) || settings.Model == "" || res.Hijacked[p] == 0 || res.Keyed[p] {
		return ""
	}
	var auth map[string]json.RawMessage
	if b, err := os.ReadFile(filepath.Join(piDir, "auth.json")); err == nil && json.Unmarshal(bytes.TrimPrefix(b, utf8BOM), &auth) == nil && auth[p] != nil {
		return ""
	}
	twin := piViaPrismTwin(res.Path, settings.Model)
	pick := "pick another with /model"
	if twin != "" {
		pick = fmt.Sprintf("pick %q with /model", twin)
	}
	return fmt.Sprintf("prism: Pi's default model, %s/%s, isn't listed without a key, so Pi will start on another; %s, which Pi keeps as its default, or run `prism config set pi_route_own_models true` to list Pi's own models again",
		p, settings.Model, pick)
}

// piViaPrismTwin is the name of the "via prism" entry in the models.json
// at path whose id is id, or "" when there is none.
func piViaPrismTwin(path, id string) string {
	cfg, err := loadPiConfig(path)
	if err != nil {
		return ""
	}
	providers, _ := cfg["providers"].(map[string]any)
	for _, vp := range viaPrismProviders {
		entry, _ := providers[vp.ID].(map[string]any)
		models, _ := entry["models"].([]any)
		for _, m := range models {
			mm, _ := m.(map[string]any)
			if mm["id"] != id {
				continue
			}
			if name, _ := mm["name"].(string); name != "" {
				return name
			}
			return vp.ID + "/" + id
		}
	}
	return ""
}

func missingPiStoreProviders(store map[string]piStoreProvider) []string {
	var missing []string
	for _, provider := range []string{piAnthropic, piOpenAI} {
		if len(store[provider].Models) == 0 {
			missing = append(missing, provider)
		}
	}
	return missing
}

type piResult struct {
	Path     string
	Backup   string
	Hijacked map[string]int      // Pi's own provider → models repointed
	Keyed    map[string]bool     // Pi's own provider → its mirror carries a key, prism's or the user's
	Added    map[string][]string // prism provider → models added
	ViaPrism int                 // models under prism's providers afterwards
	Dropped  []string            // catalog fields left out because Pi rejects them (pi_check.go)
}

// writePiModelsConfig writes models.json: Pi's own anthropic and openai
// models repointed at prism (narrowed to one id by anthropicModel or
// openaiModel), plus prism's "via prism" providers when via is set. The
// mirror of Pi's own models gets prism's dummy key when routeOwn is set
// or the provider was narrowed to one id, and none otherwise; the rest of
// the user's entry for the provider, a key of their own included, stays.
// Its Messages entries also get the Messages-specific settings for tool
// changes and session affinity (piSetMessagesCompat).
//
// The "via prism" part only adds: each provider's baseUrl, api and apiKey
// are kept current, and a model gets an entry only if none of prism's
// providers has one. overwrite instead drops every provider — Pi's own
// overrides and custom ones such as llama-swap — for prism's alone,
// after backing the file up; top-level keys other than providers stay.
func writePiModelsConfig(piDir string, port int, routeOwn bool, anthropicModel, openaiModel string, via *viaPrismSource, overwrite bool) (piResult, error) {
	res := piResult{Hijacked: map[string]int{}, Keyed: map[string]bool{}, Added: map[string][]string{}}
	storePath := filepath.Join(piDir, "models-store.json")
	store, err := loadPiStore(storePath)
	if err != nil {
		return res, err
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	res.Path = filepath.Join(piDir, "models.json")
	orig, err := os.ReadFile(res.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	configFile, err := loadPiConfig(res.Path)
	if err != nil {
		return res, err
	}
	existing := configFile["providers"].(map[string]any)

	providers := map[string]any{}
	if !overwrite {
		only := map[string]string{
			piAnthropic: anthropicModel,
			piOpenAI:    openaiModel,
		}
		for _, provider := range []string{piAnthropic, piOpenAI} {
			modelBaseURL := piBaseURL(provider, base)
			models := piOverrides(store[provider], only[provider], modelBaseURL)
			if len(models) == 0 {
				continue
			}
			if provider == piAnthropic {
				previous, _ := existing[provider].(map[string]any)
				// A catalog entry without an api is Pi's built-in Messages.
				piSetMessagesCompat(models, piAnthropicMessagesAPI, modelBaseURL, base, piAffinityChoices(previous))
			}
			// Only models is prism's: the user's own settings there (a key, headers) stay.
			entry, _ := existing[provider].(map[string]any)
			if entry == nil {
				entry = map[string]any{}
			}
			entry["models"] = models
			// Pi hides a provider's models when it has no key, and with
			// one it lists the provider's whole catalog, most of which the
			// cluster doesn't serve. So the mirror gets prism's dummy key
			// only when asked for. Without it the mirror still matters: a
			// key in Pi's environment (after `eval "$(prism env)"`, say)
			// lists these models, and they then go through prism instead
			// of to the vendor. The router strips the key — the tunnel uses
			// mTLS.
			// Pi skips a key that isn't a string or expands to nothing.
			usable := func() bool { k, _ := entry["apiKey"].(string); return os.ExpandEnv(k) != "" }
			if routeOwn || only[provider] != "" {
				if !usable() { // a key of the user's stays theirs
					entry["apiKey"] = "teleport"
				}
			} else if entry["apiKey"] == "teleport" {
				delete(entry, "apiKey") // an earlier prism's
			}
			if usable() {
				res.Keyed[provider] = true
			}
			providers[provider] = entry
			res.Hijacked[provider] = len(models)
		}
		if len(providers) == 0 && via == nil {
			return res, fmt.Errorf("pi setup: no models to write (checked %s)", storePath)
		}
	}

	if via != nil {
		for id, p := range piViaPrismProviders(existing, store, base, *via, overwrite, res.Added) {
			providers[id] = p
			res.ViaPrism += len(p["models"].([]map[string]any))
		}
	} else if !overwrite {
		// Discovery may be unavailable on launch. Update existing Messages
		// entries in place without rebuilding their provider or probing.
		p, _ := existing[viaPrismProviderFor(routeMessages).ID].(map[string]any)
		api, _ := p["api"].(string)
		url, _ := p["baseUrl"].(string)
		piSetMessagesCompat(piConfiguredModels(p), api, url, base, piAffinityChoices(p))
	}

	if overwrite {
		configFile["providers"] = providers
	} else if err := mergePiProviders(configFile, providers); err != nil {
		return res, err
	}
	data, err := json.MarshalIndent(configFile, "", "  ")
	if err != nil {
		return res, err
	}
	data = append(data, '\n')
	// Checked even when it matches the file, which an earlier prism may
	// have written with what this Pi refuses; remembered, so only a change
	// costs a check.
	data, res.Dropped = piCheckModels(piValidate, data, orig)
	if string(data) == string(orig) {
		return res, nil
	}
	if err := unchangedSince(res.Path, orig); err != nil {
		return res, err
	}
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		return res, err
	}
	if overwrite && len(orig) > 0 {
		if res.Backup, err = backupFile(res.Path, orig); err != nil {
			return res, err
		}
	}
	if err := writeFileAtomic(res.Path, data); err != nil {
		return res, fmt.Errorf("%w %s: %w", errNotWritten, res.Path, err)
	}
	return res, nil
}

// piViaPrismProviders builds prism's providers for models.json. Existing
// entries retain their settings (except prism's gateway compatibility
// changes) and say which route a model was given, so it isn't probed again.
func piViaPrismProviders(existing map[string]any, store map[string]piStoreProvider, base string, via viaPrismSource, overwrite bool, added map[string][]string) map[string]map[string]any {
	kept := map[string][]map[string]any{}
	known := map[string]string{}
	previous := map[string]map[string]any{}
	for _, p := range viaPrismProviders {
		prov, _ := existing[p.ID].(map[string]any)
		for _, entry := range piConfiguredModels(prov) {
			id, _ := entry["id"].(string)
			if id == "" {
				continue
			}
			known[id] = p.Route
			previous[id] = entry
			// The user's edits stay; only what the gateway refuses goes.
			piForGateway(entry)
			kept[p.ID] = append(kept[p.ID], entry)
		}
	}
	placed := via.place(known, overwrite)

	out := map[string]map[string]any{}
	for _, p := range viaPrismProviders {
		var models []map[string]any
		if !overwrite {
			models = kept[p.ID]
		}
		for _, m := range byRoute(placed)[p.Route] {
			if _, had := known[m]; had && !overwrite {
				continue
			}
			entry, ok := piChatThinking(piViaPrismModel(store, p.Route, m), previous[m], via, p.Route, m)
			if !ok {
				continue
			}
			if _, had := known[m]; !had {
				added[p.ID] = append(added[p.ID], m)
			}
			models = append(models, entry)
		}
		if len(models) == 0 {
			continue
		}
		url, api := base+"/v1", "openai-responses"
		switch p.Route {
		case routeMessages:
			url, api = base, piAnthropicMessagesAPI
			var choices map[string]bool // --overwrite forgets them with the rest
			if !overwrite {
				previous, _ := existing[p.ID].(map[string]any)
				choices = piAffinityChoices(previous)
			}
			piSetMessagesCompat(models, api, url, base, choices)
		case routeChat:
			api = "openai-completions"
		}
		// The user's own settings on the provider stay (headers,
		// modelOverrides), as they do on Pi's own two.
		entry := map[string]any{}
		if had, ok := existing[p.ID].(map[string]any); ok && !overwrite {
			entry = maps.Clone(had)
		}
		entry["baseUrl"] = url
		entry["api"] = api
		entry["apiKey"] = "teleport"
		entry["models"] = models
		out[p.ID] = entry
	}
	return out
}

// piViaPrismModel is one "via prism" entry: Pi's registry metadata for the
// id when it has it — cost, context window, capabilities — else the
// minimum Pi needs. Where the request goes is the provider's business, so
// the registry's own routing fields are dropped.
func piViaPrismModel(store map[string]piStoreProvider, route, id string) map[string]any {
	catalog := piOpenAI
	if route == routeMessages {
		catalog = piAnthropic
	}
	entry := map[string]any{"input": []string{"text"}}
	for _, m := range store[catalog].Models {
		if mid, _ := m["id"].(string); mid == id && piChatModel(m) {
			entry = make(map[string]any, len(m))
			for k, v := range m {
				entry[k] = v
			}
			break
		}
	}
	for _, k := range []string{"baseUrl", "api", "provider"} {
		delete(entry, k)
	}
	entry["id"] = id
	entry["name"] = viaPrismModelName(id)
	piForGateway(entry)
	return entry
}

// piChatThinking fills in the thinking levels of a chat/completions-only
// model that Pi's registry doesn't describe. Levels the model's previous
// entry already has (--overwrite rebuilds every entry) are kept, so each
// model is asked once; otherwise the gateway is asked (via.Thinking). When
// it can't be asked, the previous entry stays as it was, or a new model is
// left out (false) to be asked again next time.
func piChatThinking(entry, previous map[string]any, via viaPrismSource, route, id string) (map[string]any, bool) {
	if route != routeChat || via.Thinking == nil {
		return entry, true
	}
	if _, described := entry["reasoning"]; described {
		return entry, true
	}
	if _, asked := previous["reasoning"]; asked {
		entry["reasoning"] = previous["reasoning"]
		if levels, ok := previous["thinkingLevelMap"]; ok {
			entry["thinkingLevelMap"] = levels
		}
		return entry, true
	}
	if !quiet() {
		fmt.Fprintf(via.Warn, "prism: asking the gateway which thinking levels %s has…\n", id)
	}
	thinks, err := via.Thinking(id)
	if err != nil {
		if previous != nil {
			fmt.Fprintf(via.Warn, "prism: kept %s as it was: couldn't ask the gateway which thinking levels it has: %v\n", id, err)
			return previous, true
		}
		fmt.Fprintf(via.Warn, "prism: left out %s: couldn't ask the gateway which thinking levels it has: %v\n", id, err)
		return nil, false
	}
	levels := piThinkingMap(thinks)
	if levels == nil {
		// Recorded, so --overwrite doesn't ask again.
		entry["reasoning"] = false
		fmt.Fprintf(via.Warn, "prism: %s doesn't think at any level the gateway accepts\n", id)
		return entry, true
	}
	entry["reasoning"] = true
	entry["thinkingLevelMap"] = levels
	return entry, true
}

// piThinkingMap is the thinkingLevelMap for the levels that make a model
// think, or nil when none does. Pi offers off through high unless a level
// maps to null, and xhigh and max only when they map to a string.
func piThinkingMap(thinks map[string]bool) map[string]any {
	thinksAtAll := false
	for _, level := range piThinkingLevels {
		thinksAtAll = thinksAtAll || thinks[level]
	}
	if !thinksAtAll {
		return nil
	}
	m := map[string]any{}
	for _, level := range piThinkingLevels {
		switch {
		case thinks[level]:
			m[level] = level
		case level == "xhigh" || level == "max":
		default:
			m[level] = nil
		}
	}
	return m
}

// piChatModel reports whether a registry entry is a chat model. Since Pi
// 1.7.0 the catalog also lists classifier and image models, some under the
// same id as a chat model (openai's gpt-6-luna is both). models.json keys
// overrides by id alone, so copying such an entry replaces the chat model
// of that id with one Pi can't hold a conversation with. Entries without a
// type predate the field and are chat models.
func piChatModel(m map[string]any) bool {
	t, _ := m["type"].(string)
	return t == "" || t == "chat"
}

// piForGateway turns off what Pi's registry says a model supports on the
// vendor's own API but the gateway refuses — a capability of the gateway,
// not of any one model.
//
// supportsMidConvoEffort makes Pi carry the thinking level in
// `configuration_update` input items to OpenAI models, which the
// Bedrock-backed gateway rejects outright ("The 'configuration_update'
// item type is not supported with this model"), and in a role "system"
// message's output_config to Claude models, which it rejects too. Without
// it Pi sends reasoning.effort or output_config.effort, which the gateway
// takes, so the chosen thinking level still applies.
func piForGateway(entry map[string]any) {
	compat, ok := entry["compat"].(map[string]any)
	if !ok {
		return
	}
	if on, _ := compat["supportsMidConvoEffort"].(bool); !on {
		return
	}
	piSetCompatBool(entry, "supportsMidConvoEffort", false)
}

// piSessionAffinity is the compat flag that makes Pi send its session id
// on Anthropic Messages (X-Session-Affinity), which is how prism gives each
// Pi session a beam of its own (internal/beam, keys.go): without it Pi's
// Messages traffic carries no session at all.
//
// Pi's catalog may say false for a model, and prism overrides that on
// purpose. The catalog describes the vendor's API, where the header would
// arrive; through prism it never does, because Teleport's LLM proxy sends
// the provider a header set of its own. Only a choice the user made in
// models.json is kept.
const piSessionAffinity = "sendSessionAffinityHeaders"

// piConfiguredModels reads the model entries from a decoded models.json
// provider. Writers build their replacement lists as []map[string]any.
func piConfiguredModels(provider map[string]any) []map[string]any {
	raw, _ := provider["models"].([]any)
	var models []map[string]any
	for _, m := range raw {
		if entry, ok := m.(map[string]any); ok {
			models = append(models, entry)
		}
	}
	return models
}

// piAffinityChoices is the user's explicit piSessionAffinity value per
// model id in one provider of models.json, set on a `models` entry or in
// `modelOverrides` (which wins, as it does in Pi).
func piAffinityChoices(provider map[string]any) map[string]bool {
	choices := map[string]bool{}
	read := func(id string, entry any) {
		e, _ := entry.(map[string]any)
		compat, _ := e["compat"].(map[string]any)
		if v, ok := compat[piSessionAffinity].(bool); ok && id != "" {
			choices[id] = v
		}
	}
	for _, entry := range piConfiguredModels(provider) {
		id, _ := entry["id"].(string)
		read(id, entry)
	}
	overrides, _ := provider["modelOverrides"].(map[string]any)
	for id, entry := range overrides {
		read(id, entry)
	}
	return choices
}

// piSetMessagesCompat configures models that send Anthropic Messages to
// prism's router at base. Models inherit the provider's api and url unless
// they override them. Session affinity defaults to on unless the user
// chose a value for the model. Native tool changes and message threads
// are forced off even over a user's own true, unlike affinity: the gateway
// refuses both, so a true there could only break the session.
func piSetMessagesCompat(models []map[string]any, api, url, base string, choices map[string]bool) {
	for _, entry := range models {
		a, _ := entry["api"].(string)
		if a == "" {
			a = api
		}
		u, _ := entry["baseUrl"].(string)
		if u == "" {
			u = url
		}
		if a != piAnthropicMessagesAPI || strings.TrimRight(u, "/") != base {
			continue
		}
		// The gateway rejects Pi's inline tool_addition blocks. Keep
		// tool definitions in the top-level tools list instead.
		piSetCompatBool(entry, "supportsMidConvoToolChanges", false)
		// Message threads require a beta header and upstream state. Do
		// not let catalog metadata opt in to sending only new messages.
		piSetCompatBool(entry, "supportsMessageThreads", false)
		id, _ := entry["id"].(string)
		on, chosen := choices[id]
		piSetCompatBool(entry, piSessionAffinity, on || !chosen)
	}
}

// A model entry generated for models.json can still share its compat map
// with the entry read from models-store.json. Copy the map so the change
// affects only the generated override, not the in-memory source catalog.
func piSetCompatBool(entry map[string]any, key string, value bool) {
	compat, _ := entry["compat"].(map[string]any)
	if got, ok := compat[key].(bool); ok && got == value {
		return
	}
	cp := make(map[string]any, len(compat)+1)
	maps.Copy(cp, compat)
	cp[key] = value
	entry["compat"] = cp
}

// writeFileAtomic replaces a tool's config file atomically, keeping its
// permissions, so an interrupted launch can't leave the tool's whole
// configuration truncated. A symlinked file is written through the link.
func writeFileAtomic(path string, data []byte) error {
	// Renaming onto the link would replace it, detaching a dotfiles-managed config.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// piAnthropicMessagesAPI is Pi's models.json API identifier for Anthropic
// Messages. It selects the request format, not a provider or a model.
const piAnthropicMessagesAPI = "anthropic-messages"

// backupFile saves orig beside path, as path.bak or, when that is taken, a
// timestamped name: an earlier backup may be the only copy of what an
// --overwrite removed.
func backupFile(path string, orig []byte) (string, error) {
	backup := path + ".bak"
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		backup = path + ".bak-" + time.Now().Format("20060102-150405")
		f, err = os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if err == nil {
		_, err = f.Write(orig)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return "", fmt.Errorf("back up %s: %w", path, err)
	}
	return backup, nil
}

// errChangedMeanwhile means a config file changed after prism read it.
// Asking the gateway about new models can take minutes, and two launches
// can overlap; writing then would throw the change away.
var errChangedMeanwhile = errors.New("changed while prism was working on it, so prism left it alone; the next run tries again")

// errNotWritten is a config file prism couldn't write, such as one linked
// into a read-only directory.
var errNotWritten = errors.New("couldn't write")

// unchangedSince returns errChangedMeanwhile unless path still holds orig.
func unchangedSince(path string, orig []byte) error {
	now, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !bytes.Equal(now, orig) {
		return fmt.Errorf("%s %w", path, errChangedMeanwhile)
	}
	return nil
}

// Pi's provider keys. Only these two are tunnelled; any other provider in
// Pi's registry is left pointing at its own endpoint.
const (
	piAnthropic = "anthropic"
	piOpenAI    = "openai"
)

// piStoreProvider is one provider's slice of Pi's model registry. Models
// stay as raw maps so every field survives the round trip.
type piStoreProvider struct {
	Models []map[string]any `json:"models"`
	// CheckedAt is when Pi last fetched this catalog, in Unix
	// milliseconds, whether or not it had changed.
	CheckedAt int64 `json:"checkedAt,omitempty"`
}

var errPiStoreMissing = errors.New("no Pi model catalog")

// utf8BOM is the byte-order mark some editors put at the start of a file.
// Pi strips it from the JSON files it reads; Go's decoder refuses it.
var utf8BOM = []byte("\xef\xbb\xbf")

// errUnreadablePiConfig is a models.json that isn't plain JSON. Pi also
// takes // comments and trailing commas there. prism doesn't: it writes the
// whole file back, which would drop the comments.
var errUnreadablePiConfig = errors.New("couldn't parse")

func loadPiConfig(path string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{
				"providers": map[string]any{},
			}, nil
		}
		return nil, err
	}

	var config map[string]any
	if err := json.Unmarshal(bytes.TrimPrefix(b, utf8BOM), &config); err != nil {
		return nil, fmt.Errorf("pi setup: %w %s: %w", errUnreadablePiConfig, path, err)
	}
	if config == nil {
		config = map[string]any{}
	}
	if providers, ok := config["providers"]; ok && providers != nil {
		if _, ok := providers.(map[string]any); !ok {
			return nil, fmt.Errorf("pi setup: %s: providers must be an object", path)
		}
	} else {
		config["providers"] = map[string]any{}
	}
	return config, nil
}

func mergePiProviders(config map[string]any, replacements map[string]any) error {
	providers, ok := config["providers"].(map[string]any)
	if !ok {
		return errors.New("pi setup: providers must be an object")
	}
	for provider, value := range replacements {
		providers[provider] = value
	}
	return nil
}

// loadPiStore reads Pi's catalog. Pi writes it in place, under a lock
// prism doesn't take, and a refresh may be running beside this read (see
// preparePiForLaunch), so a file that doesn't parse is read again for up
// to piStoreReadPatience before it counts as broken. An empty file holds
// no catalog: Pi creates one before its first write.
func loadPiStore(path string) (map[string]piStoreProvider, error) {
	deadline := time.Now().Add(piStoreReadPatience)
	for {
		b, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("pi setup: %w at %s — start `prism pi` once to populate it (a plain `pi update --models` fetches nothing without a key)", errPiStoreMissing, path)
			}
			return nil, err
		}
		var store map[string]piStoreProvider
		err = json.Unmarshal(b, &store)
		if err == nil {
			return store, nil
		}
		if time.Now().After(deadline) {
			if len(bytes.TrimSpace(b)) == 0 {
				return nil, fmt.Errorf("pi setup: %w at %s (the file is empty) — start `prism pi` once to populate it", errPiStoreMissing, path)
			}
			return nil, fmt.Errorf("pi setup: parse %s: %w", path, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// piStoreReadPatience is how long loadPiStore waits out a catalog that is
// being written.
var piStoreReadPatience = time.Second

// piBaseURL is the local router URL for a provider. Anthropic clients hit
// the router root; OpenAI clients expect the /v1 suffix.
func piBaseURL(provider, base string) string {
	if provider == piOpenAI {
		return base + "/v1"
	}
	return base
}

// piOverrides copies each registry model with baseUrl repointed at prism.
// When only is set, just that id is overridden — and if Pi's catalog
// doesn't have it as a chat model, a minimal entry is synthesised so it
// still shows up.
func piOverrides(p piStoreProvider, only, baseURL string) []map[string]any {
	var out []map[string]any
	for _, m := range p.Models {
		id, _ := m["id"].(string)
		if only != "" && id != only {
			continue
		}
		if !piChatModel(m) {
			continue
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["baseUrl"] = baseURL
		piForGateway(cp)
		out = append(out, cp)
	}
	if only != "" && len(out) == 0 {
		out = append(out, map[string]any{
			"id":       only,
			"name":     only + " (via prism)",
			"api":      piAPIForBase(baseURL),
			"provider": piProviderForBase(baseURL),
			"baseUrl":  baseURL,
			"input":    []string{"text"},
		})
	}
	return out
}

func piAPIForBase(baseURL string) string {
	if len(baseURL) >= 3 && baseURL[len(baseURL)-3:] == "/v1" {
		return "openai-responses"
	}
	return piAnthropicMessagesAPI
}

func piProviderForBase(baseURL string) string {
	if len(baseURL) >= 3 && baseURL[len(baseURL)-3:] == "/v1" {
		return piOpenAI
	}
	return piAnthropic
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// piArgKeys is prism's dummy key, for this launch only, for each of Pi's
// own providers its command line names: --provider, or the provider/
// prefix of --model or a --models entry, up to a `--`, where Pi stops
// reading flags. Pi refuses those without a key ("No API key found for
// openai"), and the copy of Pi's own models in models.json has none. The
// key goes in this launch's environment, not models.json, because Pi
// re-reads models.json when /model opens: a key written there for this
// launch would be taken from it by the next launch's rewrite.
//
// shortcut: a bare id (--model gpt-5.6-luna) gets no key, though Pi looks
// for it among its own keyless providers when no "via prism" entry has
// that exact id, and then refuses it; parse those too if they turn up.
func piArgKeys(args []string) []string {
	named := map[string]bool{}
	for i := 0; i+1 < len(args) && args[i] != "--"; i++ {
		switch args[i] {
		case "--provider":
			named[piOwnProvider(args[i+1]+"/")] = true
		case "--model":
			named[piOwnProvider(args[i+1])] = true
		case "--models":
			for _, pattern := range strings.Split(args[i+1], ",") {
				named[piOwnProvider(pattern)] = true
			}
		}
	}
	var env []string
	if named[piAnthropic] {
		env = append(env, "ANTHROPIC_API_KEY=teleport")
	}
	if named[piOpenAI] {
		env = append(env, "OPENAI_API_KEY=teleport")
	}
	return env
}

// piOwnProvider is the provider of a provider/id pattern when it is one of
// Pi's own two, and "" otherwise. Pi lowercases provider names.
func piOwnProvider(pattern string) string {
	p, _, ok := strings.Cut(pattern, "/")
	if p = strings.ToLower(strings.TrimSpace(p)); ok && (p == piAnthropic || p == piOpenAI) {
		return p
	}
	return ""
}

// piAgentDirArg is the directory Pi's command line moves its agent dir to,
// read the way Pi reads --agent-dir (cli/agent-dir-arg.js): the argument
// after it, the last one winning, and none after "--", where Pi stops
// reading flags. "" when there is none.
func piAgentDirArg(args []string) string {
	dir := ""
	for i := 0; i+1 < len(args) && args[i] != "--"; i++ {
		if args[i] == "--agent-dir" {
			i++
			dir = args[i]
		}
	}
	return dir
}

// piExpandHome expands a leading ~ the way Pi's normalizePath does: a bare
// ~ too, and ~\ on Windows, which expandHome (shared with tbot.dir) leaves
// alone.
func piExpandHome(dir string) (string, error) {
	if dir == "~" || (filepath.Separator == '\\' && strings.HasPrefix(dir, `~\`)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, dir[1:]), nil
	}
	return expandHome(dir)
}

func piModelsDir() (string, error) {
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		return piExpandHome(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi", "agent"), nil
}
