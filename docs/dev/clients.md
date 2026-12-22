# Codex, OpenCode and Pi

How prism wires the tools that don't read base-URL environment variables.

## Codex integration

Codex ignores `OPENAI_BASE_URL` — not a 0.165 regression, it behaves the
same way as far back as 0.145 — so it reaches OpenAI directly with
prism's dummy key. From 0.165 its built-in `openai` provider also opens
a WebSocket to `wss://api.openai.com/v1/responses`, a connection no base
URL redirects, which falls back to HTTPS against the same host after
five retries. Either way:

```
ERROR: unexpected status 401 Unauthorized: Incorrect API key provided:
teleport. … url: wss://api.openai.com/v1/responses
```

Overriding the built-in provider is refused ("only supports changing
`base_url`, `auth`, and `http_headers`; other non-default provider
fields are not supported"), so `cmd/prism/codex.go` registers a provider
of prism's own on the command line instead:

```
codex exec -c 'model_providers.prism={…,supports_websockets=false}' \
           -c model_provider=prism <user args…>
```

- **`supports_websockets=false` is the point.** A provider that isn't
  built-in defaults to false anyway, but prism says so explicitly: the
  router speaks plain HTTP, and a future default flip would silently
  send traffic back to api.openai.com. Codex only warns about provider
  fields it doesn't recognise ("Codex is ignoring 1 unrecognized
  configuration setting"), so naming it costs an older Codex a warning
  line rather than a failure.
- **Placement is load-bearing.** The overrides go immediately after the
  first non-flag argument — the subcommand, when there is one. Codex
  0.155 and older *replace* the root-level `-c` list with the
  subcommand's instead of merging them, so root-level overrides vanish
  the moment the user passes `prism codex exec -c sandbox_mode=…`.
  0.164+ merges, and a subcommand-level override is honoured either way.
  With nothing but flags there is no subcommand to land after and the
  root list is the only one. `codexOverrideIndex` skips a `-c` value so
  a user's own override isn't mistaken for the subcommand, and puts the
  overrides before a `--`, since Codex reads everything after it as the
  prompt.
- **prism's overrides come first**, because Codex applies `-c` in order
  and the last value for a key wins — that's the escape hatch, e.g.
  `prism codex exec -c model_provider=openai`.
- `prism env` can't express this, so a bare `codex` or `prism exec
  codex` needs the same provider in `~/.codex/config.toml`; the README
  has the block.
- Codex's `doctor` probes `GET <base_url>/models`, which the gateway
  answers 404 `unsupported endpoint`. Cosmetic — don't synthesize
  endpoints the gateway doesn't serve to quieten it. The row worth
  reading is `websocket`, which should say "not enabled for the active
  provider".

**Model discovery** (`model_discovery`, **on** by default;
`cmd/prism/codex_models.go`) narrows Codex's
model picker to what the `openai` app serves. It reads the app's model
list, asks Codex for its own catalog with `codex debug models`, keeps the
entries the app serves with their metadata, and passes the result as
`-c model_catalog_json=<temp file>`. The app list comes from the daemon's
cache, never the cluster — see
[Reading the model list without a login](models.md#reading-the-model-list-without-a-login).
On by default means **it fails open**: `prepareCodexModelCatalog` turns any
error from `buildCodexModelCatalog` (no cache yet, tsh too old, Codex not
answering in its 5s, nothing matching) into one stderr line, and Codex
launches with its own catalog. Never let a discovery failure stop the
launch. Three more things are load-bearing:

- **Ask Codex; never read `models_cache.json` directly.** Codex trusts
  its cache only when the same version wrote it, and otherwise uses the
  catalog bundled with the binary. A cache left by an older Codex lists
  models the gateway no longer serves, so reading it directly matched
  nothing and refused every launch — on the developer machine, a cache
  from Codex 0.117 under 0.166. prism's provider overrides go with the
  call, so a refresh attempt reaches the router rather than
  api.openai.com.
- **The catalog file goes in the OS temp dir.** It is removed when Codex
  exits, but a killed prism never gets to, and nothing would ever clean
  it out of `~/.config/prism`.

On Codex 0.166 the default model is served either way, so what discovery
buys is a `/model` picker without models that would now be a hard 400.
Kimi and GLM have no Codex metadata and are dropped, which is right:
they're chat-completions-only, and Codex speaks Responses.

Verify a change here with `prism codex exec --skip-git-repo-check -c
'sandbox_mode="read-only"' 'say hi'` — keep that user-supplied `-c`, it
is what catches the placement bug — and confirm a `POST /v1/responses
200` in `prism logs`. A 401 naming `api.openai.com`, or a banner reading
`provider: openai`, means the override didn't land. Old releases are
easy to test against: `gh release download rust-v0.155.0 --repo
openai/codex --pattern 'codex-aarch64-apple-darwin.tar.gz'`, then run
prism with that directory first on `PATH` and a scratch `CODEX_HOME`.

## OpenCode and Pi integration

Neither reads `ANTHROPIC_BASE_URL` / `OPENAI_BASE_URL`. **OpenCode v2**
ignores them entirely — verified on 2.2.5 with the variables present in
its background service's own environment — and talks to the vendors with
prism's dummy key (`invalid x-api-key`, `Incorrect API key provided:
teleport`). Its config file is the only lever. Pi reads base URLs from its
registry (`models-store.json`) with overrides in `models.json`.

### "via prism" entries (cmd/prism/via_prism.go)

`prism setup opencode` and `prism setup pi` add a `<model> via prism`
entry for every model `prism models` lists (`modelRows` names, aliases
folded), under three providers of prism's own — never the tools' built-in
ones, so a user can keep those disabled:

- `prism-anthropic` — Messages (`@ai-sdk/anthropic`; Pi
  `anthropic-messages`, router root);
- `prism-openai` — Responses (`@ai-sdk/openai`, which speaks Responses
  under any provider id; Pi `openai-responses`);
- `prism-openai-chat` — chat/completions-only models (Kimi, GLM)
  (`@ai-sdk/openai-compatible`; Pi `openai-completions`). Tool calls work
  because the shim relays tool requests natively.

**Which OpenAI model is which is asked, not known.** The list carries no
route and prism keeps no per-model knowledge, so `probeOpenAIRoute` sends
each *new* model one tiny `/v1/responses` request through the router;
`chatcompat.RefusesResponses` recognising the gateway's refusal means
chat. The answer is remembered by which provider the entry sits under, so
nothing is probed twice. **Only a 200 or a 400 is an answer.** Anything
else leaves the model out with a warning rather than guessing — a wrong
guess would be remembered, and a rate limit, a server error, or a model
the cluster lists before the provider serves it says nothing about the
route. Nor does a 403: that is prism refusing the request itself, with
the circuit breaker open or the login lapsed, and it used to file Kimi
under Responses for good. `--overwrite` asks about every model again,
which puts such an entry right; one it can't ask about keeps its route. A fresh setup probes every listed OpenAI model, and all at once
the gateway rate-limited five of six, so `place` keeps two in flight
(`probeConcurrency`) and a 429 is retried once after its `Retry-After`
(at most 2s). A model still unanswered is added on a later run.

**Thinking levels of a chat/completions-only model are asked too**
(`probeChatThinking`, Pi only). Pi's registry doesn't describe Kimi or
GLM, so when prism first adds one it sends one short chat/completions
request per Pi thinking level above off, as `reasoning_effort`, and
offers the levels whose reply carries reasoning (`piThinkingMap`: the
others map to null, and xhigh and max are left out, which hides them).
Verified 2026-11-29: both think only at `high`; `minimal`, `xhigh` and
`max` are refused and `low` and `medium` accepted and ignored. A 64-token
reply limit still shows the reasoning: they ignored `max_tokens` then,
but on 2026-12-02 `max_completion_tokens: 64` at `high`, which is what
the probe's `max_tokens` now becomes, still returned `message.reasoning`
from both, cut off at 64 tokens. Anything but a readable 200 or a
400 is no answer and leaves a new model out, as with routes. A normal run
doesn't ask about an entry already there; `--overwrite` asks only about
entries with no recorded `reasoning`, copies the levels of the rest, and
keeps the old entry when asking fails.

- **Additive by default.** Provider-level fields (base URL — the port can
  change — key, npm/api) are refreshed; a model gets an entry only if no
  prism provider has one, so user edits to an entry survive.
  `--overwrite` replaces every provider with prism's only, after copying
  the file to `.bak`, or to `.bak-<date>-<time>` when a `.bak` exists
  (`backupFile`): a second `--overwrite` would otherwise replace the only
  copy of the user's providers with a file that already lost them. Other
  top-level settings stay.
- **Launches refresh too**, additively, from the daemon's model cache only
  (`launchModelApps`) and failing open. The config commands look live,
  like `prism models`, falling back to the cache.
- **A file that changed meanwhile is left alone.** Asking the gateway
  about a new chat model takes several requests, so the file is read
  again just before the write (`unchangedSince`). If it differs from what
  prism started from, nothing is written: a launch says so in one line
  and starts, a setup command fails, and the next run adds the models. A
  launch that can't write the file at all (a link into a read-only
  directory) also starts after one line.
- **What the user set on a prism provider stays** (headers, Pi's
  `modelOverrides`), as on Pi's own two; only the fields above are
  prism's.
- **A `models.json` prism can't parse doesn't stop Pi.** Pi accepts
  `//` comments and trailing commas there. prism writes the whole file
  back, which would drop them, so it reads plain JSON only: a launch says
  so in one line and leaves the file, and `prism setup pi` fails. Don't
  switch only the parser.
- **OpenCode's config is JSONC and is edited in place** with
  `internal/jsonc`, so comments and trailing commas survive. Global config
  only: `$XDG_CONFIG_HOME/opencode` (default `~/.config/opencode`), writing
  the last of `config.json` < `opencode.json` < `opencode.jsonc` present,
  since OpenCode merges them in that order. After a change prism runs
  `opencode reload` (the service notices anyway; failure is a warning).
  It warns when `disabled_providers` / `enabled_providers` would hide a
  prism provider.

### Pi specifics

**`prism pi` also routes Pi's own models** (kept by decision alongside the
"via prism" entries): it mirrors Pi's catalog for the built-in anthropic
and openai providers and writes them back with `baseUrl` repointed and
Prism-specific compatibility settings applied. Only the provider entry's
`models` is prism's: anything else the user put there (a key of their
own, headers) stays, and their key lists the mirror.
**The mirror has no key unless `pi_route_own_models` is set** (or the
provider is narrowed to one id). Pi hides a provider's models without a
key, and with one it lists the provider's whole catalog (59 models across
both with Pi 1.7.0) while the cluster serves a handful; the rest fail
with "requested model ... is not supported". Keyless, the mirror shows up
only when Pi's environment has a key for that provider (`prism env`
exports `OPENAI_API_KEY`, and `ANTHROPIC_AUTH_TOKEN` when Claude Code gets
the gateway token), and then it keeps those requests on prism instead of
the vendor. A provider `prism pi`'s command line names (`--provider`, or
the `provider/` prefix of `--model` or a `--models` entry, read as Pi
reads them: up to `--`, lowercased) gets the dummy key in that launch's
environment (`piArgKeys`), since Pi refuses such a model without one
("No API key found for openai"). Never in models.json: Pi re-reads it
each time `/model` opens, so the next launch's rewrite would take the
key from a session still running. `prism exec pi` gets none: it doesn't
point Pi's own models at prism, so the key could go to the vendor. Pi
refreshes a built-in catalog on its own only when it has a key for the
provider (an interactive Pi with a key refreshes a stale one during the
session; without one it never does, verified with Pi 1.7.0), so `prism
pi` runs `pi update --models` with prism's keys itself, at most once per
`piCatalogMaxAge` (a day), unless Pi runs offline. `prism setup pi`
doesn't refresh.

- **In the background, never in front of the launch.** It starts, in a
  session of its own (`setDetachedAttrs`) with its output in
  `<marker>.log`, and Pi launches at once; nothing waits for it, and it
  may outlive prism. That's safe because Pi reads and writes
  models-store.json under a cross-process lock (`proper-lockfile`, 30 s
  staleness), so the starting Pi waits out a write rather than reading
  half of one. Nothing kills it, either: a kill mid-write would leave
  that lock behind and hold up Pi's next start for 30 s. This launch
  writes models.json from the catalog already there, the next from the
  refreshed one. prism's own read (`loadPiStore`) doesn't take the lock,
  so it rereads a file that doesn't parse for up to a second, and treats
  an empty one (Pi creates it before its first write) as no catalog.
- **The attempt is recorded, the outcome read from the catalog.** The
  marker is prism's own, one `pi-catalog-refreshed-<hash>` JSON file per
  Pi directory in prism's config directory (not models-store.json's
  mtime, which Pi bumps for other providers). A successful `pi update
  --models` moves each provider's `checkedAt`, even when nothing changed,
  and a failed one leaves it (both verified), so a later launch, once
  `piCatalogRefreshGrace` has passed, sees a `checkedAt` older than the
  attempt and reports it once (`Reported`), naming the log. The next try
  still waits for the day, since the catalog already there works. A
  catalog without `checkedAt` can't say, and isn't reported.
- **The default model.** Pi's settings can name one of its own anthropic
  or openai models, which anyone using prism's earlier, keyed mirror would
  have. Without a key Pi doesn't list it and falls back, silently, to the
  first model of the first provider it does list, in models.json order,
  which is alphabetical since prism writes the file from a map: a
  user's `llama-swap` beats `prism-anthropic` (verified with Pi 1.7.0,
  print and interactive). An explicit `--model anthropic/…` fails
  clearly ("No API key found for anthropic"). So `piDefaultModelNote`
  prints a line, terminal only, naming the "via prism" entry of the same
  id when there is one, unless the launch names a model or provider, Pi's
  auth.json has a credential for it, or the mirror is keyed. Keying the
  default's provider instead was rejected: it would bring back the whole
  catalog for exactly these users.
Only chat models are mirrored (`piChatModel`: `type` is `chat` or
unset), since an override replaces every model of its id and a copied
classifier would hide the chat model of the same id.
**Overrides match by model id** — an entry whose id Pi doesn't know
intercepts nothing — which is why the catalog is copied rather than
invented. Other custom providers in `models.json` (llama-swap) are
preserved. `--anthropic-model` / `--openai-model` narrow that rerouting to
one id, under the key, so Pi lists the provider's whole catalog; launch a
narrowed or `--overwrite` config with `prism exec pi`.

- "via prism" entries copy Pi's registry metadata for the id when it has
  one (its chat entry, by `piChatModel`: the catalog can list an id
  twice, once as a `classifier` with `api: openai-decisions`), minus
  `baseUrl`/`api`/`provider`, which the provider supplies.
- **`piForGateway` turns off `compat.supportsMidConvoEffort`** on every
  entry prism writes, kept ones included. With it, Pi carries the thinking
  level in `configuration_update` input items to OpenAI models, which the
  gateway rejects ("The 'configuration_update' item type is not supported
  with this model"), and to Claude models it sends effort `low` at the top
  and the real level in a `role: "system"` message's `output_config`,
  which the gateway rejects too. Without it Pi sends `reasoning.effort` or
  `output_config.effort`, which it accepts. A gateway capability, not a
  model quirk — verified for GPT-6 Luna and 6.1 Sol, including `:high`,
  and from a captured request for claude-opus-5-5 (2026-11-29).
- **Pi's Messages models routed through prism get
  `compat.supportsMidConvoToolChanges` and `supportsMessageThreads`
  false** (`piSetMessagesCompat`, #34), kept entries included, and even
  over a user's own `true`. Pi's catalog marks claude-opus-5-5 and
  claude-sonnet-5-5 for tool changes, which prism copies, so a tool
  enabled mid-session (an extension's `pi.setActiveTools`) went out as a
  `tool_addition` content block, and the gateway refused the request
  ("Input tag 'tool_addition' found using 'type' does not match any of
  the expected tags"). Off, Pi puts the tool in the top-level `tools`.
  Threads (the `thread` field, sending only new messages) are off in Pi
  for anything but api.anthropic.com unless the catalog says otherwise,
  and the gateway refuses them too. `supportsMidConvoSystemMessages`
  stays on, and the test below passed with it on. Verified
  with Pi 1.8.0 on claude-opus-5-5 (2026-12-07): an extension tool that
  activates a second one fails on the old config and works on this one.
- **The installed Pi checks models.json before prism writes it**
  (cmd/prism/pi_check.go, #39). Pi's catalog is published apart from its
  releases and loaded without the models.json validator, so it can carry
  values that the same Pi refuses in models.json, and Pi then rejects the
  whole file, prism's providers included. On 2026-12-08 the catalog gained
  `compat.supportsTemperature: "effort-none"` on every OpenAI model, where
  Pi 1.8.0 takes only a boolean there. So `prism setup pi` and `prism pi`
  run `pi --list-models` with `PI_OFFLINE=1` on the new file in a scratch
  `PI_CODING_AGENT_DIR`, read the paths in its "Invalid models.json
  schema" report, and leave those fields out of prism's providers (the
  mirror and the "via prism" ones), never a user's own. Pi lists only eight
  errors a run, so a rejected value is dropped from that field in every
  one of prism's entries at once. Left out, a field is unset, which is
  how that Pi reads a value it doesn't know anyway. A check that passes is
  remembered (`pi-models-check.json`: the file's hash and the Pi's, which
  for Pi's installer includes `install/current-version`, since its
  launcher script never changes), so only a new catalog or a new Pi costs
  the 0.3 s. A Pi that can't be run writes the file as before.
- **Pi's Messages models routed through prism get
  `compat.sendSessionAffinityHeaders: true`.** `prism setup pi` and
  launcher refreshes apply it even to existing entries with no model
  discovery result, and preserve an explicit per-model `false` in
  `models.json` during additive setup. Pi's normal API-key flow sends
  the session ID when caching is enabled; prism uses the header as a
  beam-selector fallback, without changing Responses configuration.
  **It overrides a `false` in Pi's catalog, by decision**: that describes
  the vendor's API, and the header never gets there, because Teleport's
  LLM proxy sends the provider a header set of its own
  (`lib/srv/app/llm/anthropic/anthropic.go`). Verified 2026-11-26 with Pi
  1.6.1 and 1.5.0: the value is Pi's session id (its session file's name),
  unchanged on `--session-id` resume; two concurrent sessions in one
  repository got two beams.
- On a fresh install, or when either provider is absent from the catalog,
  `prism pi` runs `pi update --models` first. Pi fetches a built-in
  provider's catalog only when the provider has a key (Pi 1.7.0), so the
  refresh runs with dummy keys (`piCatalogEnv`); a refresh without them
  keeps the catalogs already there. Pi itself gets none from `toolEnv`.
  prism's entries carry `"apiKey": "teleport"`, since Pi hides a
  provider's models without one. `PI_CODING_AGENT_DIR` is honoured, and
  so is Pi's own `--agent-dir X` (read as `cli/agent-dir-arg.js` reads
  it: two arguments, last one wins, none after `--`), which prism applies
  the way Pi does, by setting `PI_CODING_AGENT_DIR` to X's absolute path
  before building Pi's environment. Both go through `piExpandHome`, which
  expands a bare `~` as Pi's `normalizePath` does; `expandHome` doesn't,
  and stays that way for `tbot.dir`.
- **Setup is `prism setup <tool>`, never `prism <tool> <word>`.**
  Everything after `prism <tool>` belongs to the tool: `prism pi config`
  hid Pi's own `pi config` TUI from v0.1.12 until `prism setup`
  (cmd/prism/setup.go) replaced it. It survives as a deprecated alias
  that prints a notice; when it's removed, `prism pi config` reaches Pi.
  Until then Pi's command is `prism exec pi config`.

## Launching a tool

Shared by every launcher (`runToolWithPrism`, cmd/prism/claude.go):

- **A Ctrl-C reaches the tool once.** The tool shares prism's process
  group, so the terminal interrupts it directly. prism passes on a SIGINT
  only when the terminal wouldn't have (`terminalSignalsUs`): a second one
  makes some tools quit without cleaning up. A `kill -INT` of a prism in a
  terminal's foreground can't be told from a Ctrl-C, so it isn't passed
  on; SIGTERM and SIGHUP always are.
- **A tool killed by signal n exits as 128 + n**, as in a shell.
- **Questions to a tool before it starts go through `helperCommand`**
  (its login, its models). A context alone doesn't bound them: a wrapper
  script's child keeps the output open, and the launch waited for it.
