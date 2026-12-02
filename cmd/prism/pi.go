package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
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
		return configurePiForLaunch(bin, port, env, piOffline(args, env))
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
// So `prism setup pi` does two things to models.json:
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
func setupPi(args []string) error {
	fs := flag.NewFlagSet("setup pi", flag.ExitOnError)
	anthropicModel := fs.String("anthropic-model", "", "only route this one of Pi's own Anthropic models through prism, under prism's key (default: all of them)")
	openaiModel := fs.String("openai-model", "", "only route this one of Pi's own OpenAI models through prism, under prism's key (default: all of them)")
	overwrite := fs.Bool("overwrite", false, "replace every provider in models.json with prism's \"via prism\" models only (backs the file up first)")
	if err := fs.Parse(args); err != nil {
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

	res, err := writePiModelsConfig(piDir, port, cfg.PiRouteOwnModels, *anthropicModel, *openaiModel, via, *overwrite)
	if err != nil {
		return err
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
func configurePiForLaunch(bin string, port int, env []string, offline bool) error {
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
	return preparePiForLaunch(piDir, port, cfg.PiRouteOwnModels, offline, piCatalogMarkerPath(piDir), via, func(routine bool) error {
		return refreshPiModelCatalog(bin, piCatalogEnv(env), routine)
	})
}

// preparePiForLaunch refreshes Pi's catalog when it has to and then writes
// models.json. A missing catalog is fetched first, and a launch stops if
// that fails. Pi refreshes a built-in provider's catalog on its own only
// when it has a key for that provider, and without pi_route_own_models it
// usually has none, so prism refreshes the catalog itself, at most once
// per piCatalogMaxAge, as recorded in the file at marker (prism's own,
// since Pi rewrites models-store.json for other providers too). Unless Pi
// runs offline. That refresh only warns when it fails, since the catalog
// already there still works, and a failure also waits for the next day.
func preparePiForLaunch(piDir string, port int, routeOwn, offline bool, marker string, via *viaPrismSource, refresh func(routine bool) error) error {
	storePath := filepath.Join(piDir, "models-store.json")
	store, err := loadPiStore(storePath)
	if err != nil && !errors.Is(err, errPiStoreMissing) {
		return err
	}

	missing := missingPiStoreProviders(store)
	switch {
	case errors.Is(err, errPiStoreMissing) || len(missing) > 0:
		fmt.Fprintln(os.Stderr, "prism: Pi model catalog is missing or incomplete; running `pi update --models`…")
		if err := refresh(false); err != nil {
			return err
		}
		recordPiCatalogRefresh(marker)
		store, err = loadPiStore(storePath)
		if err != nil {
			return err
		}
		missing = missingPiStoreProviders(store)
		if len(missing) > 0 {
			return fmt.Errorf("pi setup: `pi update --models` did not populate %s in %s", strings.Join(missing, " and "), storePath)
		}
	case !routeOwn && !offline && marker != "" && piCatalogRefreshDue(marker):
		err := refresh(true)
		recordPiCatalogRefresh(marker)
		if err != nil {
			fmt.Fprintf(os.Stderr, "prism: couldn't refresh Pi's model catalog, using the one in %s (next try in a day): %v\n", storePath, err)
		}
	}

	_, err = writePiModelsConfig(piDir, port, routeOwn, "", "", via, false)
	return err
}

// piCatalogMaxAge is how often at most a launch refreshes Pi's catalog for
// it (see preparePiForLaunch). A refresh took 0.6 to 0.8 s on 2026-11-29,
// and piCatalogRefreshTimeout bounds one that gets no answer. At the
// timeout Pi is asked to stop, and killed piCatalogStopGrace later: Pi
// writes models-store.json in place, so a kill mid-write could cut it.
const (
	piCatalogMaxAge     = 24 * time.Hour
	piCatalogStopGrace  = time.Second
	piCatalogMarkerFile = "pi-catalog-refreshed"
)

var piCatalogRefreshTimeout = 5 * time.Second

// piCatalogRefreshDue reports whether the last refresh recorded at marker
// is more than piCatalogMaxAge ago, or there is none.
func piCatalogRefreshDue(marker string) bool {
	info, err := os.Stat(marker)
	return err != nil || time.Since(info.ModTime()) > piCatalogMaxAge
}

func recordPiCatalogRefresh(marker string) {
	if marker == "" {
		return
	}
	if err := os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "prism: couldn't record the Pi catalog refresh in %s: %v\n", marker, err)
	}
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

// refreshPiModelCatalog runs `pi update --models`. A routine refresh keeps
// Pi's "Model catalogs refreshed" off the terminal (its errors still show)
// and gives up after piCatalogRefreshTimeout.
func refreshPiModelCatalog(bin string, env []string, routine bool) error {
	ctx := context.Background()
	if routine {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, piCatalogRefreshTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, bin, "update", "--models")
	cmd.Env = env
	cmd.Stdin, cmd.Stdout = childStdio()
	if routine {
		// nil is the null device, with no pipe for a child of Pi's to
		// hold open past the timeout.
		cmd.Stdin, cmd.Stdout = nil, nil
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = piCatalogStopGrace
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("`pi update --models` got no answer within %s", piCatalogRefreshTimeout)
		}
		return fmt.Errorf("run `pi update --models`: %w", err)
	}
	return nil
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
	Keyed    map[string]bool     // Pi's own provider → its mirror carries prism's key
	Added    map[string][]string // prism provider → models added
	ViaPrism int                 // models under prism's providers afterwards
}

// writePiModelsConfig writes models.json: Pi's own anthropic and openai
// models repointed at prism (narrowed to one id by anthropicModel or
// openaiModel), plus prism's "via prism" providers when via is set. The
// mirror of Pi's own models gets prism's dummy key when routeOwn is set
// or the provider was narrowed to one id, and none otherwise.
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
			models := piOverrides(store[provider], only[provider], piBaseURL(provider, base))
			if len(models) == 0 {
				continue
			}
			entry := map[string]any{"models": models}
			// Pi hides a provider's models when it has no key, and with
			// one it lists the provider's whole catalog, most of which the
			// cluster doesn't serve. So the mirror gets prism's dummy key
			// only when asked for. Without it the mirror still matters: a
			// key in Pi's environment (after `eval "$(prism env)"`, say)
			// lists these models, and they then go through prism instead
			// of to the vendor. The router strips the key — the tunnel uses
			// mTLS.
			if routeOwn || only[provider] != "" {
				entry["apiKey"] = "teleport"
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
	if string(data) == string(orig) {
		return res, nil
	}
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		return res, err
	}
	if overwrite && len(orig) > 0 {
		res.Backup = res.Path + ".bak"
		if err := os.WriteFile(res.Backup, orig, 0o600); err != nil {
			return res, fmt.Errorf("back up %s: %w", res.Path, err)
		}
	}
	if err := writeFileAtomic(res.Path, data); err != nil {
		return res, err
	}
	return res, nil
}

// piViaPrismProviders builds prism's providers for models.json. Existing
// entries under them are kept as they are (unless overwrite), and say
// which route a model was given, so it isn't probed again.
func piViaPrismProviders(existing map[string]any, store map[string]piStoreProvider, base string, via viaPrismSource, overwrite bool, added map[string][]string) map[string]map[string]any {
	kept := map[string][]map[string]any{}
	known := map[string]string{}
	previous := map[string]map[string]any{}
	for _, p := range viaPrismProviders {
		prov, _ := existing[p.ID].(map[string]any)
		models, _ := prov["models"].([]any)
		for _, m := range models {
			entry, ok := m.(map[string]any)
			id, _ := entry["id"].(string)
			if !ok || id == "" {
				continue
			}
			known[id] = p.Route
			previous[id] = entry
			// The user's edits stay; only what the gateway refuses goes.
			piForGateway(entry)
			kept[p.ID] = append(kept[p.ID], entry)
		}
	}
	placed := via.place(known)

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
			url, api = base, "anthropic-messages"
		case routeChat:
			api = "openai-completions"
		}
		out[p.ID] = map[string]any{
			"baseUrl": url,
			"api":     api,
			"apiKey":  "teleport",
			"models":  models,
		}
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
	cp := make(map[string]any, len(compat))
	for k, v := range compat {
		cp[k] = v
	}
	cp["supportsMidConvoEffort"] = false
	entry["compat"] = cp
}

// writeFileAtomic replaces a tool's config file atomically, keeping its
// permissions, so an interrupted launch can't leave the tool's whole
// configuration truncated.
func writeFileAtomic(path string, data []byte) error {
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
}

var errPiStoreMissing = errors.New("no Pi model catalog")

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
	if err := json.Unmarshal(b, &config); err != nil {
		return nil, fmt.Errorf("pi setup: parse %s: %w", path, err)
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

func loadPiStore(path string) (map[string]piStoreProvider, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pi setup: %w at %s — start `prism pi` once to populate it (a plain `pi update --models` fetches nothing without a key)", errPiStoreMissing, path)
		}
		return nil, err
	}
	var store map[string]piStoreProvider
	if err := json.Unmarshal(b, &store); err != nil {
		return nil, fmt.Errorf("pi setup: parse %s: %w", path, err)
	}
	return store, nil
}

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
	return "anthropic-messages"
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

func piModelsDir() (string, error) {
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		return expandHome(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi", "agent"), nil
}
