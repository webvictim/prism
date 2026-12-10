# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & test commands

```bash
make                         # build bin/prism for the host
make prism-linux-amd64       # cross-compile for Linux amd64
make prism-linux-arm64       # cross-compile for Linux arm64
make prism-windows-amd64     # cross-compile bin/prism-windows-amd64.exe
make clean                   # remove bin/
go test ./...                # run all Go tests
go vet ./...                 # vet host target
GOOS=windows GOARCH=amd64 go vet ./...   # vet Windows target too
```

Before pushing, also run what CI runs: `gofmt -l .`,
`GOOS=darwin GOARCH=arm64 go vet ./...`, the darwin builds
(`GOOS=darwin GOARCH=arm64 go build -o /dev/null ./cmd/prism`, and
amd64), `go test -race ./...`, `python3 tools/unwrap_md_test.py` and
`python3 tools/release_pr_comments_test.py`. There is no linter beyond
`go vet`.

`go test ./integration/` runs the real prism binary against a fake
cluster; `go test ./...` includes it. Testing against a real cluster
means running `prism up && prism test && prism down`. `prism test`
exercises both backends; `prism test anthropic` and `prism test openai`
scope it to one tunnel.

## Read before you change

This file holds what every change needs. Each subsystem's design, its
reasons and the gateway behaviour behind them live in `docs/dev/`. **Read
the doc for the area before changing it**: most of what's there is a
constraint that was found the hard way, live, and isn't visible in the
code.

| Working on | Read |
| --- | --- |
| CI, `integration/`, `live/`, the fake gateway, a new gateway quirk | [docs/dev/testing.md](docs/dev/testing.md) |
| `internal/scrub`, `internal/chatcompat`, a gateway 400, auto mode's classifier | [docs/dev/gateway.md](docs/dev/gateway.md) |
| model lists, `models_cache.go`, `probe_model.go`, `prism models`, substitution | [docs/dev/models.md](docs/dev/models.md) |
| `internal/beam`, `internal/egress`, `prism beam`, `prism move`, `beam_mode` | [docs/dev/beams.md](docs/dev/beams.md) |
| `claude_auth.go`, `claude_policy.go`, `toolEnv` for claude, `internal/mitm` | [docs/dev/claude-code.md](docs/dev/claude-code.md) |
| `prism codex`, `prism opencode`, `prism pi`, `prism setup <tool>`, `via_prism.go` | [docs/dev/clients.md](docs/dev/clients.md) |
| `quota.go`, `internal/quota`, `prism usage`, statusline | [docs/dev/quota.md](docs/dev/quota.md) |
| daemon start/stop, systemd/launchd, `service_path.go`, `binary_watch.go`, logs | [docs/dev/daemon.md](docs/dev/daemon.md) |
| tbot, `prism doctor`, `prism tbot reset/label`, locks, machine binding, tctl | [docs/dev/tbot.md](docs/dev/tbot.md) |
| cutting a release, CHANGELOG, the Homebrew tap | [docs/dev/releasing.md](docs/dev/releasing.md) |

Keep them current the same way as this file: when a change alters
behaviour a doc describes, update the doc in the same commit.

## Architecture: direct cluster app tunnels

Prism tunnels traffic to two cluster-wide Teleport apps (`anthropic` and
`openai`) via `tsh proxy app` (interactive login) or `tbot` (Machine ID).
A local HTTP router on 127.0.0.1:7331 dispatches by path and applies
Bedrock-compatibility scrubbing to Anthropic requests.

```
Client → 127.0.0.1:7331 (local HTTP router + Bedrock scrubbing)
  /v1/chat/completions          → chatcompat shim → /v1/responses → openai tunnel
  /v1/responses, /v1/models, /v1/embeddings                      → openai tunnel
  /v1/messages, everything else                                  → anthropic tunnel
```

**tsh mode**: Two `tsh proxy app` subprocesses (anthropic + openai).
**tbot mode** (default when configured): One `tbot start` process with
two `application-tunnel` services in a generated tbot.yaml.

The cluster-wide apps are permanent and don't expire. The tunnels don't
depend on a beam. An *optional* beam egress (`prism beam`) can send the same
traffic out through a beam so that it is recorded there; see
[Beam egress](docs/dev/beams.md#beam-egress-recording-sessions-in-beams). It is unrelated to
the old architecture that ran a proxy *inside* a beam, which stays removed.

## Where the pieces live

```
cmd/prism/             local CLI (up, down, claude, codex, exec, daemon, etc.)
  daemon.go            starts tunnel services + router; branches tsh/tbot
  up.go                resolves identity, app login, picks ports, launches daemon
  claude.go            shared runToolWithPrism() for claude/codex/pi/exec
  tool_bin.go          which binary a launcher runs: PATH, or PRISM_<TOOL>_BIN
  claude_auth.go       which credential `prism claude` hands Claude Code
  claude_policy.go     reads Claude Code's managed settings for a sign-in pin
  codex.go             the `model_providers` override `prism codex` injects
  pi.go                `prism pi` launcher + ~/.pi/agent/models.json setup
  opencode.go          `prism opencode` launcher + opencode.jsonc setup
  setup.go             `prism setup <tool>`: prism's own verb for writing
                       a tool's config, so `prism <tool> …` stays the tool's
  setup_skill.go       `prism setup skill`: the embedded prism-beams skill
  beam.go              `prism beam start|status|end|link` (talks to the daemon)
  beam_check.go        `prism beam test`: a beam of its own, end to end
  login.go             `prism login`, and the launchers' login + standby warm-up
  setup_beams.go       `prism setup beams`: switch recording on, this cluster
  move.go              `prism move <cluster>`: another cluster, recording on
  workspace.go         the repository a launch or beam command is in
  notify.go            the daemon's desktop notifications
  via_prism.go         the "<model> via prism" entries both write, and
                       the per-model route probe they're filed by
  usage_cmd.go         `prism usage` subcommand (reads usage.jsonl)
  quota.go             reads the tenant's token quota (tctl, login-gated)
                       and the daemon's refresher for quota.json
  quota_display.go     the quota in usage / status / --json / doctor,
                       and `prism usage --statusline`
  setup_statusline.go  `prism setup statusline`
  statusline_auto.go   `prism claude`'s per-session statusline source
  doctor.go            `prism doctor` — read-only health report
  doctor_tbot_version.go  doctor's tbot-vs-cluster version check
  status_json.go       `prism status --json` — readiness for scripts and apps
  tbot_reset.go        `prism tbot reset` — rebuild a machine's identity
  tbot_label.go        `prism tbot label` — label an existing bot with
                       its machine, which doctor suggests until done
  tbot_locks.go        which cluster locks block a reset, and which it clears
  tbot_orphans.go      stops a leftover tbot before the daemon starts one
  cluster_apps.go      lists the cluster's apps (and models): tbot identity, then tsh login
  probe_model.go       which model prism's own probes send, and why
  models.go            `prism models` — the cluster's served models
  models_cache.go      the daemon's hourly, sleep-aware model-list cache
  help.go              per-command `--help` for the commands that act
  tctl.go              tctl invocations, aimed at an explicit cluster
  launchd.go           macOS LaunchAgent management (darwin only)
  systemd.go           systemd user service management (linux only)
  service_path.go      which prism path a service definition records,
                       and when an installed one has gone stale
  service_stub.go      no-op stubs for non-linux/non-darwin platforms
internal/egress/       the RoundTripper every upstream request goes through:
                       the tunnels, or a beam's forwards (docs/dev/beams.md)
internal/beam/         beam lifecycle, one beam per agent session (keys.go):
                       start, rotate, idle out, end, reattach; logins and
                       refusals (login.go); the tsh ssh -L forwards
                       (ops.go); beams.json; /_prism/beam; Trial (beam test)
internal/router/       local HTTP router: path dispatch
  router.go            mux, proxy setup, path canonicalisation, request logging
  capture.go           usage-capture middleware (parsing lives in internal/capture)
internal/capture/      shared response capture: token usage, status/size;
                       used by both the router and the MITM proxy
  substitution.go      spots a model the gateway swapped for another
internal/scrub/        shared request scrubbing (Bedrock + OpenAI compat);
                       used by both the router and the MITM proxy
internal/jsonc/        in-place JSONC edits that keep comments (OpenCode config)
internal/proxyerr/     shared ReverseProxy ErrorHandler classification
                       (client cancel vs real upstream failure);
                       used by both the router and the MITM proxy
internal/chatcompat/   /v1/chat/completions → Responses API shim
  chatcompat.go        handler + adaptive unsupported-parameter retry
  translate.go         request/reply body translation
  stream.go            SSE event translation
internal/mitm/         forward-proxy MITM for Claude Code Remote Control compat
  ca.go                CA generation/persistence, leaf cert issuance
  proxy.go             CONNECT handler: intercept anthropic, blind-tunnel rest
internal/logfile/      date-rotating log writer with compression
internal/tunnel/       subprocess supervisor (tsh proxy app or tbot) + health loop
internal/tbot/         tbot config rendering, sidecar, bootstrap/configure, diag probing
internal/identity/     polls tsh status, fires OnExpired/OnRecovered callbacks
internal/state/        ~/.config/prism/state.json persistence
internal/config/       ~/.config/prism/config.json (proxy, identity, tbot.dir,
                       claude_forward_proxy_mode, claude_auth)
internal/machineid/    stable per-machine id (clone detection)
internal/usage/        token usage tracking (JSONL writer, reader, aggregation)
internal/quota/        the tenant's LLM token quota: parsing tctl's
                       llm_endpoint_quota, assumed limits, quota.json,
                       statusline's external usage protocol
internal/tshwrap/      thin wrappers around tsh apps/status commands
integration/           the real binary against a fake cluster
  faketsh/             a tsh whose tunnels lead to the test's gateway
  gateway_test.go      the fake gateway, strict where the real one is
live/                  the real binary against a real cluster (`-tags live`)
```

## State file

`~/.config/prism/state.json` stores the daemon PID and port assignments.
It holds no certificates or bearer tokens. Beam egress
keeps its own records in `beams.json` beside it.
`prism up` holds an exclusive lock on `state.json.lock` (`lockUp`) from
reading the state until the router answers, so two at once take turns:
otherwise both start a daemon and the loser's pid can be saved last.

## Listener ports

A running prism in tbot mode owns four 127.0.0.1 listeners:

- **Router** (default 7331): user-facing HTTP. Path-dispatches to the
  tunnels and serves `/_prism/health`.
- **Anthropic tunnel** (~7333): internal, fronted by tsh/tbot.
- **OpenAI tunnel** (~7334): internal, fronted by tsh/tbot.
- **tbot diag** (~7332): tbot's `--diag-addr`; serves `/livez` and
  `/readyz/<service>`. Only present in tbot mode.

In tsh mode there's no diag port, so three listeners total. There is no
separate control/health port — `/_prism/health` is hung off the router.
Each running beam adds two more, whatever `beam_mode` says (a `prism
beam start` or `--beam` beam too): its `tsh ssh -L` forwards, on free ports (`freePorts(2)` in `internal/beam/manager.go`).

The router takes no credential, so it answers an origin-form request
with a logged 403 (`router: refused …`) when its Host, or its `Origin`
header if it has one, names anything but `127.0.0.1`, `localhost`,
`::1`, a host name a container or VM tool gives its guests
(`localHosts`), or a name in `router_allowed_hosts`, on any port and in
any case:

- **Host** stops DNS rebinding, a page whose own name resolves to
  127.0.0.1 and so reads the replies as same-origin.
- **Origin** stops any page sending a `text/plain` POST, which needs no
  preflight: the browser hides the reply, but the request still spends
  the tenant's quota. SDKs and CLIs send no Origin; a local web UI sends
  a loopback one.
- **The guest names**, `host.docker.internal` (Docker Desktop, OrbStack),
  `host.orb.internal`, `host.containers.internal` (Podman) and
  `host.lima.internal`, are how an agent in a container or VM reaches the
  host's 127.0.0.1, and a web page can't carry them. Lima is the one
  that matters most: prism's own login flow is verified from a Lima VM
  (see [docs/dev/beams.md](docs/dev/beams.md)).
- **`router_allowed_hosts`** (comma-separated, read at daemon startup,
  `router.SetAllowedHosts`) adds names for any other route, such as a
  bare address. It is the escape hatch, so a refused client needs no
  release; the 403 and the log line both name what was refused.

CONNECT and absolute-form requests go to the forward proxy first and
aren't checked, since their Host names the destination. Everything prism
hands out or calls itself uses `127.0.0.1`.

## Identity backends

- **tsh** (default): uses the user's interactive `tsh login`. Subject to
  12-24h SSO expiry. The identity watcher detects expiry and restarts the
  subprocess when the user re-logs-in. With no login, `prism up` logs in
  first with prism's own `--ttl` (`tshwrap.Login`: `LoginTTLMinutes`, 30
  hours, as `prism login`): otherwise `tsh app login` logs in by itself for
  tsh's default 12 hours. It goes through tshwrap's stdio like the app
  logins, so a quiet launch keeps tsh's output off the tool's stdout.
  - **A restart alone doesn't renew the app certificate.** `tsh proxy
    app` presents the certificate `tsh app login` left on disk, which
    names an app session on the cluster. Once that session has ended,
    Teleport refuses every request with a plain-text 403 `invalid session`
    (`lib/web/app/handler.go`) while the login looks fine, and a restarted
    `tsh proxy app` picks up the same certificate. Seen on a 0.6.1 machine
    (2026-12-07) after a re-login: every request refused until a `tsh
    logout`, with doctor reporting the login ok. So the tsh runtime runs
    `tsh app login` again (`AppLoginQuiet`: no stdin, 30s) before a start
    marked stale: on the identity watcher's recovery, and when
    `tunnel.SessionWatch`, under the egress Switch, sees that 403 from a
    tunnel (`RefreshCredentials`, at most once a minute). Never without a
    live login, since an app login would then start an SSO login from the
    daemon, and a failed one starts the tunnel with the old certificate.
    `prism doctor` names the refusal and the fix. faketsh's gateway
    reproduces it (`endedAppSessions`, cleared by `app login`).
  - **The supervisor waits for the subprocess alongside its port**, so
    one killed before it listens restarts at once.
- **tbot** (recommended for unattended use): Machine ID with bound-keypair
  join. Self-refreshing. Configure via `prism tbot bootstrap` +
  `prism tbot configure`. Resource names include the hostname
  (e.g. `prism-bot-athena`, `prism-bot-role-athena`).

## Auth header stripping

Both the Anthropic and OpenAI scrub middlewares strip client-supplied
auth headers (`Authorization`, `X-Api-Key`) before forwarding to the
tunnel. The tunnel authenticates via mTLS — dummy tokens from env vars
(e.g. `teleport`) would otherwise be rejected by the gateway.

`internal/chatcompat` gets there differently: it builds a fresh upstream
request carrying `Content-Type`, `Accept` and the identification headers in
`chatcompat.ForwardedHeaders` (never credentials), so client auth headers
can't leak through by accident.

## Token usage tracking

The router captures token usage from API responses (both streaming SSE
and non-streaming JSON) and appends records to
`~/.config/prism/usage.jsonl`. Each record includes timestamp, model,
backend (anthropic/openai), Teleport proxy, and token counts (input,
output, cache read, cache creation).

The capture writer (`internal/capture`) wraps the ResponseWriter to
inspect response data without adding latency:
- Non-streaming: buffers the response body, extracts the `usage` object.
- Streaming: scans SSE lines inline as they flush through (Anthropic
  `message_start`/`message_delta`; OpenAI final chunk `usage` field).

It is shared by the router (`internal/router/capture.go` supplies the
middleware) and the MITM forward proxy, for the same reason
`internal/scrub` is: both front the same gateway and must account for it
identically. Records prefer the model the **response** reports — the
gateway aliases unknown names and clients may omit the field entirely.
Don't re-fork this per path; the copies drifted last time and the
forward proxy spent that time logging `usage: ?`.

## One log line per request

`observeRequests` (`internal/router/capture.go`) does request logging and
usage capture in a single middleware, emitting one line:

```
POST /v1/messages 200 req=747024B resp=2073B model=claude-opus-5 in=2 out=89 cache_read=18807 cache_write=209741 2.721s
```

They are one middleware on purpose. Token counts are only known once the
response has streamed through, so as separate layers the request line and
the usage line were printed by different wrappers — two writes that
interleave under concurrency, with no reliable way to pair them.

`capture.Summary` owns the usage fields and is used by the forward proxy
too, so the two paths can't drift. **Every field is always present,
zeros included, and an unreported model is `model=?`** — the line is
meant to be parseable without checking which fields it happens to carry.
Requests that never had usage capture (GETs, non-`/v1` paths) get the
line without the usage fields; don't add a sixth field without updating
`TestSummaryFieldCount`.

`prism usage [--week|--all|--json]` reads the JSONL file and displays
per-model and per-proxy summaries.

## Client cancels aren't gateway failures

`httputil.ReverseProxy` derives the outbound request's context from the
inbound one, so a client that aborts its own request (Claude Code
dropping a stale or speculative call) cancels the outbound call too and
arrives at `ErrorHandler` as `context.Canceled`. Reported as an upstream
error that reads like the gateway died, and sent a 502 nobody is left to
receive.

`internal/proxyerr` owns that distinction: `HandleClientCanceled` logs a
`client canceled` line and answers 499 (nginx's "client closed request";
net/http has no constant, so `proxyerr.StatusClientClosedRequest`).
Every `ErrorHandler` calls it first and returns early — one in
`internal/router`, three in `internal/mitm` — and so does
`internal/chatcompat` when its own upstream call fails, since it builds
its requests itself. It is shared for the same
reason `scrub` and `capture` are: both paths front the same tunnels, and
five private copies of this check is how they drift.

`context.DeadlineExceeded` is deliberately **not** treated as a cancel —
a timeout talking to the gateway is a real upstream failure and keeps its
502. Match with `errors.Is`, never on message text.

## Request path canonicalisation

Prism hands out `ANTHROPIC_BASE_URL` as a bare root because the official
Anthropic SDKs append `/v1/messages` themselves. The Vercel AI SDK
(OpenCode and anything else built on it) appends only `/messages`, and
the gateway accepts both — so version-less requests used to work while
silently skipping everything gated on the `/v1` prefix: dispatch,
logging, usage capture and Bedrock scrubbing.

`canonicalAPIPath` (`internal/router/router.go`) rewrites a known
version-less endpoint to its `/v1` spelling as the outermost layer of
the non-proxy chain, so every downstream gate sees one spelling and
upstream receives the path the official SDKs send. Unknown paths are
forwarded untouched — in particular `/` must not become `/v1/`.

When adding a `/v1`-gated behaviour, gate on the canonical path rather
than adding another prefix test. The request log deliberately covers
*everything proxied* (only `/_prism/` is skipped) so an unfamiliar path
shape can never go completely dark again.

## `prism status` reports, `prism doctor` explains

status offers no fixes, so anything it finds unhealthy — a stale
service definition, a dead daemon, a tbot health line or identity line
that doesn't start with "ok", a stale tbot TTL — ends the output with a
pointer at `prism doctor`. Keep that list in step with the lines status
actually prints; it is a string check on purpose, since those lines are
built for people rather than parsing.

## `prism status --json` is a contract

Other tools parse it to decide whether to start work, and run it before
every batch, so keep it cheap. Adding a field is fine. Removing one or
changing what it means bumps `schema`. Every key is printed on every
run (`null` when unknown), and `prism status` without the flag doesn't
change. 1.0 made a quota's `output_tokens` and `input_tokens`
nullable, for limits read without usage, and kept schema 1 by decision
(2026-12-05): only a script reading those two fields on a login without
`editor` would notice, and a bump would turn away callers checking for 1.

## `--help` must never act

`cmdDown`, `cmdInstall` and `cmdUninstall` take no flag set, so they
used to ignore their arguments entirely: `prism down --help` stopped
the daemon and `prism uninstall --help` removed the service. They now
guard on `wantsHelp` (cmd/prism/help.go) first. Commands that own a
`flag.FlagSet` get this from the flag package already.

## Cross-platform notes

`proc_unix.go` / `proc_windows.go` carry platform-specific bits (signal
handling, detach attrs). Windows has no SIGTERM — `prism down` uses
`p.Kill()`.

## What not to do

- Don't bring back the old in-beam architecture (embedded binaries, a
  proxy running in the beam, beam-hosted tunnels). Beam *egress*
  (`internal/beam`, `internal/egress`) is the supported way prism uses beams:
  only the inference leaves through one, and the tunnels work without it.
- Don't hardcode model names, or per-model behaviour keyed off a name.
  Per-model quirks are learned from the gateway's error messages. The
  probe models are the single exception, with a config lever and the
  cluster's own list ahead of them; see
  [No hardcoded model names](docs/dev/models.md#no-hardcoded-model-names).
- Don't reach for `golang.org/x/sys` for things stdlib `syscall` provides.
- Don't depend on `tsh` version-specific behaviour — use `--format=json`.
- Don't let prism start an SSO login by surprise. Anything that runs tsh
  or tctl in the background (the daemon, probes, model and quota reads,
  beam calls) checks `tsh status` for a live login first, has no stdin
  and a deadline, and treats no login as a reported problem, not an
  error. Without a login `tsh apps ls` and `tsh app login` open a
  browser and wait.
- Don't let tsh or tctl pick the cluster: every call names prism's
  configured proxy (`tshwrap.SetProxy`, `tctlArgs`). See
  [docs/dev/tbot.md](docs/dev/tbot.md#every-tsh-and-tctl-call-names-the-cluster).
- Don't put anything on a launch path that asks the cluster. Launchers
  and probes read the daemon's caches (`models.json`, `quota.json`), and
  optional launch-time work fails open with one stderr line.
- Don't strip more than a field the gateway refuses, and never `thread`
  or `tool_addition` blocks: Claude Code's own retry handles those, and
  stripping them breaks the conversation. Don't scrub `safeguards`
  either. See [docs/dev/gateway.md](docs/dev/gateway.md).
- Don't let upstream traffic bypass `egress.Switch`: a new transport goes
  *under* it, or that traffic is never recorded in a beam. No `X-Prism-*`
  header may leave prism.
- Don't set Claude Code's `ANTHROPIC_DEFAULT_*_MODEL` or otherwise pick
  models for users; reporting substitution is the whole intervention.
- Don't make a refusal, fix line or the skill suggest `beam_mode off` or
  `--no-beam`.
- Don't SIGKILL a tbot or start a second one on prism's config without
  a reason: two renewers, or a kill mid-renewal, get the bot's join
  token locked ([docs/dev/tbot.md](docs/dev/tbot.md#generation-mismatch-locks)).
- `prism doctor` stays read-only and secret-free, and `prism status
  --json` and `prism version`'s output are interfaces other programs read.
- Don't run tsh against `~/.tsh` from a test or a verification run: a
  lapsed login starts SSO in the user's browser. Use a scratch
  `TELEPORT_HOME`, `HOME`, `XDG_CONFIG_HOME` and a port other than 7331.
