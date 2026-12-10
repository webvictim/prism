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

There is no linter wired up beyond `go vet`. CI
(`.github/workflows/ci.yml`) runs on every pull request and every push to
`main`: gofmt, vet for linux/darwin/windows, a build of
every release target, `go test -race ./...` on Linux, `go test ./...` on
macOS, and the release tooling's tests (`tools/unwrap_md_test.py`,
`tools/release_pr_comments_test.py`). `pi-compat.yml` runs nightly (and
on pull requests touching prism's Pi code): it builds prism, fetches Pi's
live catalog with the latest Pi and 1.7.0, runs `prism setup pi` in a
scratch home and fails if Pi refuses the models.json
(`tools/pi-compat.sh`, no cluster or tokens), warning when prism had to
leave catalog values out. Pi's catalog changes without a release (#39),
so nothing else would notice first. Keep it passing locally first: the
block above, plus `gofmt -l .`, `GOOS=darwin GOARCH=arm64 go vet ./...`,
the darwin builds (`GOOS=darwin GOARCH=arm64 go build -o /dev/null
./cmd/prism`, and amd64), `go test -race ./...`, `python3
tools/unwrap_md_test.py` and `python3 tools/release_pr_comments_test.py`.
`main` has two rulesets: no force pushes (nobody bypasses it), and the
`linux` and `macos` jobs must pass
and a pull request needs one approving review (re-approved after any
later push) before a merge. Repository admins bypass the second, so
release-notes commits can still go straight to `main`; collaborators
can't, since on a personal repo a collaborator always has write access.

`go test ./integration/` runs the real prism binary against a fake
cluster; `go test ./...` includes it. See
[Integration tests](#integration-tests). Testing against a real cluster
means running `prism up && prism test && prism down`. `prism test`
exercises both backends; `prism test anthropic` and `prism test openai`
scope it to one tunnel.

### Integration tests

`integration/` builds prism and `integration/faketsh` once
(`TestMain`), then each test gets a scratch `HOME`, `XDG_CONFIG_HOME`
and `TELEPORT_HOME`, a `PATH` of the fakes then `/usr/bin:/bin`, and
its own router port, and drives prism with real commands in tsh mode.
Nothing reaches a real cluster, a real tsh or the developer's own prism.

- **faketsh** has no behaviour of its own. `tsh proxy app <app> --port N`
  becomes a reverse proxy to the fake gateway, adding `X-Fake-App: <app>`;
  every other command is POSTed to the gateway's `/_fake/tsh`, which
  answers it and records the argv (so tests can check every call carried
  `--proxy=`).
- **fakeGateway** (`gateway_test.go`) runs in the test process, so tests
  read exactly what prism sent (`gw.last(t, path)`), and change how the
  cluster behaves mid-test with `gw.configure`. It is strict where the
  real gateway is: every refusal this file records (the extra fields,
  `thread`, `cache_control.scope`, `advisor_` tools, the 8192
  non-streaming cap, the two wrong-route errors, the refused parameter,
  Teleport's model refusal and quota 429, the 404 `unsupported
  endpoint`, a client credential) gets the real error. **When a new
  gateway quirk is found, add it there** with a test, as well as
  documenting it here.
- `e.logLine(parts...)` waits for the daemon's request log line, which
  is written just after the reply finishes.
- It is built only off Windows (Unix sessions, a Unix PATH). Under `-race` prism
  is built with the race detector too, for the daemon; on macOS a race
  build takes about a second to start, so a local race run is slow.
- tbot mode and the forward proxy aren't covered yet: they need a fake
  tbot (tbot.yaml in, two tunnels and a diag port out) and a client that
  trusts prism's CA.
- **Beam egress is off in it** (`beam_mode off`, the default, which
  `newEnv` also sets explicitly), so the suite covers the direct path to
  the tunnels. faketsh answers `tsh beams ls` (and per-cluster logins,
  `gatewayConfig.loggedOutOf`) for `prism move`'s checks, but can't start
  a beam: covering beams needs `tsh beams add`/`rm` and a `tsh ssh -N -L`
  turned into a forward to the gateway. `TestMove` therefore runs with
  `--no-test` and checks that recording is on by the refusal.
- **The daemons post no desktop notifications**: `newEnv` sets
  `PRISM_NO_DESKTOP_NOTIFY=1`, which `desktopNotify` honours by logging
  the message instead. A scratch `HOME` and `PATH` don't stop it, since
  the daemons run in the developer's login session and osascript is
  called by absolute path; without it, a test run that hits a beam
  refusal puts "Inference is paused" on the developer's desktop.

### Live tests

`live/` (build tag `live`, so `go test ./...` never runs it) runs the
real prism and the real tsh against a real cluster: `prism up` in tsh
mode, waiting for both tunnels, then `prism test`, one request each to
Messages, chat/completions and Responses; `prism beam test`; and a
`beam_mode required` daemon that starts beams for a Claude Code and a
Codex session, carries a request each, and ends them. It spends real
tokens. It skips unless given `PRISM_LIVE_PROXY` and an identity:
`TELEPORT_IDENTITY_FILE` (a bot's tbot identity output; CI) or
`PRISM_LIVE_TELEPORT_HOME` (a scratch login of its own, never `~/.tsh`,
which it refuses). Cleanup removes every beam the test saw.

```bash
PRISM_LIVE_PROXY=fresh-beans.beams.sh:443 TELEPORT_IDENTITY_FILE=… \
  go test -tags live -count=1 -v ./live/
```

**prism needs nothing special to run as a bot**: tsh reads
`TELEPORT_IDENTITY_FILE`, so every tsh call prism makes (status, `proxy
app`, beams add/rm, `ssh -L`, apps ls) uses it. Verified 2026-12-04 on
fresh-beans with the stock 18.11 tsh: every test passes, and the bot's
beams record `beam_id` chunks as `bot-beam-<uuid>` like anyone's.

**`prism up` returns before the tunnels listen**: it waits for the
router, and `tsh proxy app` binds its port a moment later, so a request
sent at once gets a 502. Both harnesses wait for the tunnel ports after
`up`; the first live run failed without it.

What a bot needs from the cluster to start beams, all found live:

- **`spec.direct_unscoped_role_assignment: true` on the bot.** Without
  it `tsh beams add` answers "Creating a beam or phase from a bot
  requires that `spec.direct_unscoped_role_assignment` is enabled on the
  bot resource". It is **immutable**, so an existing bot can't gain it:
  prism's own `prism-bot-<host>` bots can't start beams, and that stays
  the user's login (see Beam egress).
- **v19 tctl and tbot.** 18.x tctl rejects the field ("unknown field"),
  and an 18.x tbot asks for no roles ("at least one role request is
  required") or, given `roles:`, impersonation, which is refused. Under
  managed updates the installed tctl re-executes into the cluster's
  pinned 18.11.10, so a v19 build needs `TELEPORT_TOOLS_VERSION=off`.
  tsh can stay 18.x. Published 19.0.2 (CDN tarballs, and
  `public.ecr.aws/gravitational/tbot-distroless:19.0.2`) works end to end,
  verified 2026-12-04.
- **A forward outlives its certificate.** The `tsh ssh -L` forward is
  one long-lived SSH connection, and new requests through it are new
  channels on it, so the 20-minute identity file rotating underneath
  doesn't matter: with 2-minute credentials, a forward opened before
  expiry still carried a request after it (19.0.2, 2026-12-04). A
  reconnect reads the file again, which tbot keeps current.
- **`allow_reissue: true`** on the identity output, and a non-renewable
  join (bound keypair, or GitHub): the token join method is refused.
- **Roles**: stock `beam-user` alone. Its expressions key on
  `user.metadata.name`, which is `bot-<name>` for a bot.

**CI** (`.github/workflows/live.yml`) joins as the `prism-ci` bot on
fresh-beans (beam-user, direct assignment) with GitHub's OIDC token.
Its join token `prism-ci-github`
accepts `webvictim/prism` in the `live` environment only. The workflow
runs on `pull_request`, so only people who can push a branch here (the
owner and collaborators) can run it: a fork's pull request gets no OIDC
token, and the job is skipped for one. To run the live tests on a fork's
change, review it and push its branch here, or dispatch the workflow on
it; that review is the approval step. **Not `pull_request_target`**: it
gave forks the token behind an approval environment, but GitHub has
blocked it on public repositories by default since 2026-12-02 ("GitHub
restricts `pull_request_target` on public repositories by default"),
allowing it only through a repository Actions policy, and `actions/checkout`
now wants `allow-unsafe-pr-checkout: true` to check out a pull request's
code under it. Being a collaborator means being invited to the
repository; merged code alone (`CONTRIBUTOR`) doesn't make anyone one.
It runs only when the repository
variables `PRISM_LIVE_ENABLED=true` and `PRISM_LIVE_TELEPORT_VERSION`
(`19.0.2` or later, for tbot) are set.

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
[Beam egress](#beam-egress-recording-sessions-in-beams). It is unrelated to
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
                       the tunnels, or a beam's forwards (see Beam egress)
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
  (see Beam egress).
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

## Reading the model list without a login

The LLM apps say which models they serve, in `tsh apps ls --format=json`
(`spec.inference.models`), and that is the only source short of probing:
both gateways answer `/v1/models` with a 404. A machine on tbot usually has
no tsh login to ask with, so the daemon's tbot also keeps an `identity`
output — a `tsh -i` identity file in `<tbot dir>/tsh-identity/` — and
`clusterApps` asks as that first, then as the user's login, reporting both
reasons if both fail. **The login is used only if `tsh status` shows a live
one**: without one, `tsh apps ls` doesn't fail but starts an interactive
SSO login and waits on a browser — a hang, or a login window, on every
`prism test`. The listing also carries a 10s timeout for the same reason.

**Nothing on a launch path asks the cluster.** A listing takes about a
second, and up to that timeout when the cluster is unreachable, so the
daemon keeps a copy instead: `runModelsRefresher` (cmd/prism/models_cache.go)
writes `<config dir>/models.json` (atomically, 0600) shortly after the
daemon starts and hourly after, retrying failures after 1 minute backing
off to 10, and keeping the last good copy meanwhile. Codex discovery and the
probe defaults read only that file; `prism models` queries live and writes
back what it reads, and `prism models --cached` shows the copy and its age.

- **Laptops sleep, so it polls.** Go's timers use the monotonic clock,
  which on macOS stops during sleep: an hourly timer set before a night's
  sleep fires an hour of *awake* time later. The refresher instead ticks
  every minute and compares wall-clock times (`Round(0)` strips the
  monotonic reading), so the first tick after waking sees a stale list. A
  gap between ticks longer than three minutes is a wake and earns a
  minute's grace, because the network may not be back and tbot's
  20-minute identity has lapsed until tbot renews it. The schedule is a
  pure state machine (`modelsRefresher`) so tests can simulate the sleep.
- **It reads `fetched_at` from the file every time**, so a `prism models`
  refresh counts and the daemon doesn't repeat it.
- **`model_discovery=false` switches all of it off**, re-read on
  every tick: no refresh, and the cache is ignored by every reader, since
  nothing would keep it current. The probes then use their config keys and
  built-ins. Before any release it was `codex_model_discovery`, from when
  it only governed Codex; `Config.UnmarshalJSON` still reads that key, the
  same way it reads the legacy `tbot_dir`.
- **A deferral is logged once per daemon.** On its first check after
  starting beside a fresh cache, the refresher logs the cache's age and
  when it will next refresh. Without that, a refresher waiting out the
  hour is indistinguishable from one that isn't running — which is
  exactly what it looked like the first time it was deployed.

Verified with a throwaway bot on the prism role: the identity sees exactly
the two LLM apps, with full model lists; no servers, databases or Kubernetes;
and tctl reads of users, roles, tokens, bots and locks are denied. What it
can't be is list-only. Teleport lists only apps a role can access — a role
with `list`/`read` rules on `app_server` and no `app_labels` sees zero apps —
so the file grants use of the two apps, the same as the tunnels hold. Hence:

- **Its own short lifetime**: `credential_ttl: 20m`, `renewal_interval:
  10m`, against the tunnels' 12h. Locally it adds nothing — any process
  running as the user can already reach the tunnel ports, which take no
  credential — but unlike them the file works from another machine, so a
  stolen copy should be stale in minutes.
- **A service of the one tbot, never a second tbot.** A oneshot `tbot` on
  the same storage would be a second renewer, which is how bots get locked.
- **It can't restart the tunnels**: the health loop probes the tunnel
  services only (see [Health-based restart](#health-based-restart)).
- `prism tbot reset` clears `tsh-identity/` with the rest of the local
  state, and nothing prints the file. The bot's role needs no change: it
  has been the same `app_labels` grant since the first commit.
- **tsh 18.8.3+** shows the `inference` field (gravitational/teleport#66909);
  an older tsh lists the apps without it.
- **The tsh that runs isn't necessarily the installed one.** Under
  Teleport's managed client-tools updates the installed tsh re-executes
  into the version recorded per cluster (`$TELEPORT_HOME/bin/.config.json`)
  at the last `tsh login`, older or not, and keeps it after the cluster
  moves on: seen on artemis, 18.11.9 installed running 18.8.1 while the
  cluster asked for 18.11.7, so every list came back without models.
  `tshwrap.ClientVersions` asks `tsh version --client --format=json` as
  prism runs tsh and again with `TELEPORT_TOOLS_VERSION=off` (tsh's own
  switch); `tshVerdict` (cmd/prism/tsh_version.go) compares that against
  the cluster's `auto_update.tools_version` from `/webapi/find` to pick
  the fix — log in again, or turn managed updates off when the cluster
  itself pins an old tsh. `prism doctor` reports it as a warning (readers
  fail open, so nothing breaks), and `prism models` explains an empty
  list with it. prism never sets `TELEPORT_TOOLS_VERSION` itself: that
  would override a cluster admin's update policy without saying so.

## Bedrock scrubbing

The cluster's Anthropic gateway is Bedrock-backed. The shared scrub
package (`internal/scrub/anthropic.go`) mutates `/v1/messages`
requests, identically for the router and the MITM forward proxy:

- **Trims `thinking` and `output_config`** to what the gateway accepts,
  so the thinking level a client picks reaches the model: `thinking` of
  type `adaptive` with `display` `summarized` or `omitted`, and
  `output_config.effort`. Checked 2026-11-29 against claude-opus-5-5 and
  claude-sonnet-5: the gateway rejects display `updates` and
  `output_config.task_budget`, and both models refuse type `enabled`, as
  Anthropic's API does for adaptive-only models. prism drops a thinking
  object of any other type whole, so the model's default applies: on a
  cluster serving older models their thinking budget still doesn't reach
  them. **`disabled` is dropped too, on purpose**: claude-sonnet-5 takes
  it but claude-opus-5-5 answers it with a 400, so passing it would break
  a client that switches thinking off for a side request, where dropping
  it leaves the model's default, as prism always has. A capped
  non-streaming request also loses an effort above `medium`, since
  thinking shares the 8192-token cap with the answer. Both fields used to be stripped
  outright, so neither Pi's thinking level nor Claude Code's effort
  reached the model. Claude Code also puts an `output_config` inside a
  message (a mid-conversation effort change), which the gateway rejects;
  prism leaves messages alone, and in the requests captured on 2026-11-29
  Claude Code's retry dropped it. For the same reason `piForGateway` turns
  off `supportsMidConvoEffort` on every entry prism writes, Claude ones
  included: with it, Pi sends the level inside `role: "system"` messages.
- **Caps the effort at `anthropic_max_effort`** when it's set (empty by
  default): an `output_config.effort` above it, in the API's order `low`
  < `medium` < `high` < `xhigh` < `max` (`scrub.EffortLevels`), is
  lowered to it. A value outside that list passes untouched. Output
  tokens bind the tenant's daily quota (see
  [Tenant token quotas](#tenant-token-quotas)) and a user's own effort
  setting can ask for `xhigh` or `max`, so this is the lever for a
  tenant that runs short. Claude Code itself asks for `medium` on
  claude-opus-5-5 and `high` on claude-sonnet-5 when nothing is set
  (captured from 2.1.334 with an empty config directory, 2026-12-02).
  A request with `xhigh` comes from a chosen setting, not the default.
  The cap lives in `scrub.Extra` and is read at daemon startup, like the
  strip lists, and
  runs before the non-streaming cap, so `low` survives that cap. Both
  the lowering and the non-streaming drop log a `scrub:` line in debug
  mode, as the `max_tokens` cap does.
- **Strips top-level fields**: `metadata`, `context_management`,
  `diagnostics`, `fallbacks`, `data_flow`. Pi sends
  `fallbacks` for models with refusal fallbacks, but the Bedrock-backed
  gateway does not support Anthropic's server-side fallback beta. Claude
  Code adds `data_flow` only when it thinks it's talking to
  api.anthropic.com (forward-proxy mode); the gateway rejects it with
  "Extra inputs are not permitted", and Claude Code's retry drops exactly
  that field and stops sending it for the session ("[data-flow] this
  session stops sending data_flow"), so stripping it sends what the retry
  would (checked 2026-12-02, Claude Code 2.1.333/2.1.334). **Never strip
  `thread`**, which the same request carries: it is Message Threads,
  where the server keeps the conversation and later turns send only the
  new messages. The gateway's 400 is what switches Claude Code to
  stateless for the session ("resending this turn stateless; this thread
  stays stateless on this model for the session"). Stripped, the first
  request would succeed, Claude Code would believe the thread exists, and
  the next turn would reach the model without the conversation. The same
  first request also carries `tool_addition` content
  blocks (tool definitions added mid-conversation), which the gateway
  also rejects; those are left alone, because Claude Code's retry
  doesn't just drop them: it rewrites the message text, moving the tools
  from "just became available" into its deferred-tools list, so
  stripping them would leave the model told about tools it was never
  given. Add new
  fields to `anthropicStripFields` when a client feature breaks; as a
  stopgap before a release, `prism config set anthropic_strip_fields
  a,b` adds to the list at daemon startup.
- **Sanitizes `cache_control`** objects everywhere (system, message
  content, tools) down to `{type, ttl}`. Claude Code in forward-proxy
  (OAuth) mode adds `scope` (prompt-caching-scope beta), which Bedrock
  rejects with a generic "inference provider rejected the request" 400.
- **Drops unsupported server tools** from `tools` by type prefix
  (`anthropicStripToolTypePrefixes`, currently `advisor_`). Claude Code
  adds the `advisor_YYYYMMDD` tool, which Bedrock rejects with "tool
  type '...' is not supported for this model". A `tool_choice` naming a
  dropped tool goes too, as do `tools`/`tool_choice` if nothing is left.
  Extra prefixes can be added without a release via
  `prism config set anthropic_strip_tool_types a_,b_` (comma-separated,
  additive to the built-ins, read at daemon startup). For some users
  prism is the only path to inference, so this is the escape hatch.
- **Caps `max_tokens`** to 8192 for non-streaming requests. Confirmed
  required: above 8192 Bedrock rejects non-streaming calls with
  "request needs to use streaming" (8192 → 200, 8193 → 400).
- **Short-circuits** requests with `output_config.format` (400
  immediately; Claude Code strips the field and retries on its own).

Everything else is forwarded untouched — tamper with requests as little
as possible. The gateway takes `Anthropic-Version`, `Anthropic-Beta`
and `X-Stainless-*` headers without complaint, and ignores unknown
per-tool keys (e.g. Claude Code's `defer_loading`/`eager_input_streaming`
advanced-tool-use fields), so none of those are stripped. **Taking a
header isn't passing it on**: Teleport's LLM proxy builds the provider
request with a header set of its own (`anthropic-version` and
`content-type`, plus SigV4 for Bedrock; `lib/srv/app/llm/anthropic/
anthropic.go`, `NewRequest`), so a client's `anthropic-beta` never
reaches the provider, and a body field that needs a beta is refused
there ("Extra inputs are not permitted"). The body itself is passed on
with every unknown field.
A "The inference provider rejected the request as invalid" 400 is a
Bedrock-side rejection of some body field — bisect the body (replay it
through the router with fields removed) rather than guessing.

## OpenAI scrubbing

The scrub package (`internal/scrub/openai.go`) normalises OpenAI requests
on the paths that are proxied directly:

- **Config-supplied strip lists** (`openai_strip_fields`,
  `openai_strip_tool_types`, empty by default) apply to `/v1/responses`
  here and to `/v1/chat/completions` inside `internal/chatcompat`, which
  builds its own upstream request and calls `scrub.StripOpenAIFields`.
  Tool types only matter on `/v1/responses` (the shim rejects tools).
  With nothing configured, Responses bodies pass byte-for-byte. All four
  `{anthropic,openai}_strip_*` lists live in `scrub.Extra`, installed once
  by the daemon via `scrub.SetExtra`.

It deliberately holds **no per-model knowledge**. Reasoning models reject
parameters like `temperature` and `top_p`, but which ones varies by model,
so `internal/chatcompat` discovers that at runtime instead. Don't
reintroduce a hardcoded model list here — the `strings.HasPrefix` version
that used to live here silently stopped matching once model ids gained an
`openai.` vendor prefix.

## chat/completions shim

Newer gateways serve OpenAI models only on `/v1/responses`, rejecting
them on `/v1/chat/completions` ("model ... isn't supported on this
route"). `internal/chatcompat` translates, so chat/completions-only
clients (MacWhisper, Teleport session summaries) keep working.

But a gateway can also serve models that exist **only** on
`/v1/chat/completions` — Kimi K2.5 and GLM 5 since the 2026-11-03 tenant
roll — and refuses those on `/v1/responses` ("The model '...' does not
support the '/openai/v1/responses' API"). So no single setting serves a
whole tenant, and the route is learned per model:

- **The config picks the default route, not the only one.**
  `prism config set openai_chat_completions_shim false` makes native relay
  the default, which is what lets a current prism talk to a legacy Beam.
  The config field is a `*bool` so an absent key means translate.
- **Per-model route learning.** When the gateway refuses a model with the
  other route's error (`wrongRoute`), the handler rebuilds the request
  from the client's original bytes for that route — never un-translates —
  retries, and remembers the model's route in memory, logging it once.
  It switches **once** per request: a model refused on both isn't served,
  and that error goes to the client. In-memory for the same reason as the
  parameter cache below. Both directions are covered by tests, and both
  error strings were verified live.
- **Adaptive parameter retry.** The gateway names the field it won't
  accept (`Unsupported parameter: 'temperature' is not supported with this
  model.`). The handler parses that name, drops the field, retries, and
  remembers it per model in memory. In-memory on purpose: a persisted
  cache would keep stripping a parameter after the gateway started
  accepting it again. The retry runs in both modes, so legacy gateways get
  the same treatment without a model list.
- **A native relay sends `max_tokens` as `max_completion_tokens`**,
  unless the client sent both. Kimi K2.5 and GLM 5 ignore `max_tokens`
  there: checked 2026-12-02, `max_tokens: 16` got 200 tokens and
  `finish_reason: "stop"`, `max_completion_tokens: 16` got 16 and
  `"length"`. Translation maps either onto `max_output_tokens`.
- **Translation is text only, so tools go native.** A request carrying
  `tools` is never translated: it is relayed to `/v1/chat/completions`
  whatever the default, which is what lets Kimi and GLM work in an agent
  (OpenCode's `prism-openai-chat`). If the gateway answers that the model
  lives on `/v1/responses`, the route is learned and the client gets a
  400 pointing there — no switch, since tools can't follow — and the next
  tool request for that model is refused without a round trip. Unknown
  fields are forwarded untouched — the retry cleans up whatever the
  gateway actually rejects.
- Translated requests log as
  `POST /v1/chat/completions [-> /v1/responses] 200 ...`, plumbed through
  `chatcompat.PathNote` on the request context. A request relayed natively
  gets no annotation, because its upstream path is the one it arrived on.
- Reasoning items in the Responses `output` array carry no plaintext, so
  only `output_text` parts of `message` items may be concatenated.
- Reasoning tokens count against `max_output_tokens`, so a client sending
  a small `max_tokens` can get `finish_reason: "length"` with little text.
  That's gateway accounting, not something to paper over.

## No hardcoded model names

prism names two models, and only for its own probes. A gateway with a
fallback configured aliases unknown model names to it, and accepts a
request with `model` omitted entirely while reporting which model it
used. So `prism setup pi` writes placeholder ids unless given
`--anthropic-model` / `--openai-model`, usage records prefer the
response's model over the request's, and nothing that carries a user's
traffic ever chooses a model for them.

**The one exception: the probe models.** `prism test`, `prism doctor` and
`prism tbot reset` used to send no model and let the gateway pick — until
odd-firefly's 2026-11-03 tenant roll left it with no fallback, which
refuses that outright (`requested model "" is not supported`). So each
probe names a model, resolved per backend in `cmd/prism/probe_model.go`:

1. **its flag** — `--anthropic-model` / `--openai-model`, then `--model`
   (`resolveProbeModels`), a one-run override;
2. **its config key** — `anthropic_test_model` / `openai_test_model`. A set
   key means the cluster isn't asked at all;
3. **the cluster's list**, from the daemon's cache (see
   [Reading the model list without a login](#reading-the-model-list-without-a-login));
   never a live query, which would put up to the listing timeout in front
   of every `prism test`.
   The built-in is taken when the cluster serves it, otherwise the first
   model listed (`fromCluster`). Not simply the first: on the cluster this
   was written against that is the most expensive Claude, and a reordered
   OpenAI list could lead with a chat/completions-only model that fails
   the Responses probe;
4. **the built-in** — `defaultAnthropicTestModel` (`claude-sonnet-5`, served
   both before and after the roll) and `defaultOpenAITestModel`
   (`gpt-6-luna`, the cheapest GPT model the roll introduced). These keep
   the probes working out of the box when the list can't be read: no
   identity yet, no login, a tsh before 18.8.3.

`prism models` (cmd/prism/models.go) prints the cluster's lists and the
probe model each backend would use, with where it came from.

What makes compiled-in names tolerable is that they never need a release
to change:

- **Config is the lever**, and the cluster's list usually makes it
  unnecessary. Each command reads config as it runs, so there is no
  daemon restart.
- **A refusal points at the lever.** The gateway refuses a stale name and
  a missing one with the same Teleport message, and `gatewayRefusedModel`
  (cmd/prism/doctor.go) recognises both as a `*modelRefusedError`.
  `prism test` names the flag and the key, and `prism models`; `prism
  doctor` warns rather than fails, because the request got as far as the
  gateway's model check and nothing on the machine is broken; `prism tbot
  reset` counts it as success for the same reason, without waiting out its
  90s. Other refusals, such as a provider 403 for a listed model, stay
  failures.

Don't let the exception spread. Defaulting a model for Claude Code, Codex
or Pi would mean prism choosing models for users; see
[What prism does about it](#what-prism-does-about-it).

`rg -n '"(claude-|gpt-|o[134]-|openai\.gpt)' --type go -g '!*_test.go'`
should find the two `default*TestModel` constants and nothing else.

## The gateway substitutes models silently

Teleport's LLM proxy rewrites a model it does not serve to one it does
and tells nobody. `lib/srv/app/llm/anthropic/anthropic.go` (and the
identical path in `.../openai/openai.go`):

```go
info.requestedModel = req.Model
providerModel, found := models.ConvertName(llm.Models, llm.FallbackModel, req.Model)
if !found { return res, trace.BadParameter("requested model %q is not supported", req.Model) }
info.providerModel = providerModel
req.Model = providerModel
```

`models.ConvertName` tries a case-insensitive exact match against the
cluster's model list, falls back to the configured `FallbackModel`, and
only 400s when there is no fallback either. An empty list passes the
name through untouched, so this is per-cluster configuration, not a
constant.

**The pair never reaches the client.** No response header carries it
and nothing rewrites the reply, so to a client the response body, naming
the model that actually ran, is the only trace. The cluster does keep it:
the app session recording's `app.session.llm.request.{success,failure}`
events carry `requested_model` and `model` (seen 2026-11-20, e.g.
`claude-opus-5-5` → `anthropic.claude-opus-5-5`), readable with
`tsh play --format json <chunk>` by whoever may read the recording.

Measured on `odd-firefly.beams.sh`, 2026-10-30 — an illustration of the
shape, **not** a list to encode anywhere:

| asked for | served |
| --- | --- |
| `claude-sonnet-5`, `claude-opus-5` | themselves |
| `claude-opus-5-5`, `claude-haiku-5`, anything else | `claude-sonnet-5` |
| `gpt-5.6-{luna,sol,terra}`, with or without an `openai.` prefix | themselves |
| `openai.gpt-6-astra`, anything else | `openai.gpt-5.6-luna` |

Note `claude-opus-5-5` — Claude Code's own default — was *not* served,
so an untouched install was silently downgraded while reporting Opus.

After its 2026-11-03 tenant roll the same cluster has **no fallback at
all**: `claude-opus-5-5`, `claude-sonnet-5`, `gpt-6-luna` and
`gpt-6.1-{terra,sol}` serve themselves, and every other name — an omitted
one included — is a 400. Nothing is substituted there any more; the table
stays because a tenant with a fallback still behaves this way.
The list itself *is* readable: `tsh apps ls --format=json` shows each LLM
app's `spec.inference.models`, as `name` (what clients send) and
`provider_name` (what goes upstream), for both apps. It's `tctl get apps`
that returns `[]`, because these are config-file resources on the app
service. `tsh` before 18.8.3 drops the field, which arrived in
gravitational/teleport#66909, and shows the apps without it.

The response headers are **not** Teleport's: the LLM proxy sets none at
all, which is why the one reply it generates itself (`unsupported
endpoint`, from `trace.NotFound`) comes back `text/plain` with no CORS
and no `x-request-id`, while everything else carries the upstream
gateway's header set. Don't look for a model hint in them.

### What prism does about it

`internal/capture` is the only place both names exist at once, so it
keeps the request's model apart from the response's — `Writer.requested`
exists because `Writer.model` is overwritten by `message_start` on
streaming replies. `usage.Record.RequestedModel` is then set **only when
the two differ**, which is what makes an empty field mean "honoured"
rather than "unknown".

- The log line gains two tokens, the documented exception to its fixed
  field count: `requested=claude-opus-5-5 model=claude-sonnet-5 [!]`.
  The served model keeps the `model=` key it always had, so existing
  parsing of that field is unaffected.
- `prism usage` grows a `Substituted by gateway [!]` section counting
  requests per pair (`usage.Substitutions`).
- Nothing is printed at launch. `prism claude` and `prism env` used to
  print a stderr line for any swap in the last 24h, but `prism env` runs
  in every new shell, so it repeated until it was ignored. Removed by
  decision — `prism usage` and `prism logs` are where to look.

**Reporting is the whole intervention, by decision.** Claude Code honours
`ANTHROPIC_DEFAULT_{OPUS,SONNET,HAIKU,FABLE}_MODEL` (plus `_NAME`,
`_DESCRIPTION`, `_SUPPORTED_CAPABILITIES`) even in router mode —
verified: setting `ANTHROPIC_DEFAULT_OPUS_MODEL=claude-sonnet-5` moves
`modelUsage`, `canonicalModel` and `costUSD` to Sonnet. prism
deliberately does not set them. It would mean prism choosing models for
the user, which collides with
[No hardcoded model names](#no-hardcoded-model-names), and replacing a
silent remap with a different silent remap is not a fix. Don't add it
without being asked.

Why the client can't notice on its own: it reports the model from its
own config and never reads the response's. `claude -p --output-format
json` on a substituted call returns `modelUsage: {"claude-opus-5-5":
{..., "canonicalModel": "claude-opus-5-5", "costUSD": 0.271832}}` for
inference `claude-sonnet-5` performed — wrong name, wrong price.

## Beam egress (recording sessions in Beams)

Policy wants each AI-assisted PR to link a session
recorded in Beams. prism gets local work recorded that way by sending its
inference **out through a beam** — `internal/beam`, `internal/egress`,
`prism beam …`. Nothing else runs in the beam.

**Why this works** (read from core `e/lib/beams/v1/{summarizer,replay}`
and cloud `tenantoperator/beamservice`, then verified live 2026-11-21):

- The Beams session view, summary and classifiers are built at beam GC
  time *only* from LLM proxy recordings: `loadChunkIDs` collects the
  `app.session.chunk` events whose `beam_id` is the beam, and the replay
  rebuilds every exchange from their bodies. The beam's other audit events
  make the timeline.
- `beam_id` comes from the certificate (`tlsca.Identity.BeamID`, an
  extension): the beam's tbot holds certs delegated from its owner and
  labelled with the beam, and its `beams/vnet` service applies them to
  every connection that leaves the beam.
- So `tsh ssh -N -L p:anthropic.<cluster>:443 beams@<uuid>` from the
  laptop — the forward is dialled from inside the beam, through the VNet —
  is recorded as `user=bot-beam-<uuid>`, `beam_id=<uuid>`, client headers
  intact. No client credential, and TLS is verified end to end against the
  app's real certificate: the forward only carries bytes.
- **Address the node by bare UUID.** `beams@beam-<uuid>` fails the host
  check ("principal … not in the set of valid principals … [<uuid>]").
- A beam's recording link is `/web/cluster/<c>/session/<uuid>?recordingType=beam`
  (`beam.destroyed`'s `sid` is the UUID); its summary appears about 15
  minutes after the beam is removed.

**Rejected alternatives**, so they aren't re-proposed: uploading local
transcripts to build a recording (clients can't — `CreateAuditStream` is
server-only — and the chunks already hold everything the replay uses), and
running the agent in the beam (only the inference needs to be there).

**How prism does it:**

- **Opt-in, by decision for 1.0.** `beam_mode` unset is `off`, on every
  machine and every new install, so an upgrade never changes where
  anyone's inference goes. It used to be `required` (with tbot machines
  exempt and reminded on every command). **A beta machine that relied on
  that keeps it**: `keepBetaBeamMode` (cmd/prism/beam_upgrade.go, run from
  `applyConfigEnv` on every command but `version`, which an older daemon
  runs to check an upgrade, and help) saves `beam_mode required` when the
  mode is unset, identity isn't tbot (the beta's own rule) and
  `beams.json` exists, which only a beta writes since 0.6.x has no beam
  code. No version is recorded anywhere, so that file is the evidence. It
  runs once per machine (marker `.beam-mode-upgrade-checked` in the config
  directory, which also holds a notice nobody saw, such as the daemon's,
  until a command whose stderr is a terminal prints it), so a later
  `prism config unset beam_mode` means off, and never creates the config
  directory. `prism setup beams` (this cluster)
  and `prism move` to the central tenant are the two switches, and both write
  `beam_mode required`; a move to any other cluster keeps the mode. In
  `required` a request no beam can be had for is *refused*, never sent
  unrecorded; `preferred` falls back to the tunnels with a warning; `off`
  is unrecorded unless `prism beam start` (then that one `manual` beam
  carries everything). A refusal still never suggests `beam_mode off`
  (`TestSkillIsWellFormed` guards the skill, `TestAcquireWithoutLogin` the
  refusal): someone in required mode chose it, usually for policy.
- **`prism move <cluster>`** (cmd/prism/move.go) is the migration to the
  shared staff tenant (`centralCluster`), where nobody can create a bot,
  so it always ends on the user's own login. **Only the central tenant
  forces `beam_mode required`** (and clears `beam_roles`), by decision
  (2026-12-04): policy there requires recording. Any other cluster (a
  tenant of one's own) keeps the machine's `beam_mode` and `beam_roles`;
  with recording off the Beams check and test beam are skipped, and a move
  to the cluster it's already on is a no-op. `centralCluster` matches by
  host. Guide: docs/moving-to-central.md.
  - **Nothing changes until the cluster is proven**: a login there
    (`tsh --proxy=<new> status` reports that cluster's profile, from
    `FullProfileStatus(c.Proxy)`), the `anthropic` app visible, `tsh beams
    ls` working, and a trial beam (`runBeamTrial`, the core of `prism beam
    test`) carrying one request to each app. A failure before step 5 says
    "nothing was changed"; `TestMove` checks config and daemon pid after
    each refusal.
  - **Then**: config backed up (`backupFile`), `proxy`, `identity tsh`,
    and on central only `beam_mode required` and `beam_roles` cleared when
    the cluster changes (narrowed roles would keep beams from the tenant's
    MCP servers, the reason to move), the models cache rewritten from the new cluster's
    list (it records no cluster, so probes and Codex would keep the old
    one's), the skill kept current, and the daemon restarted on its port
    once `Status.Busy` is zero (at most 5 minutes), after it ends its
    beams when the cluster changes: the next daemon can't find them on
    the new cluster. The `prism down` in between runs with tsh aimed at
    the old cluster, so it removes what the old daemon couldn't, and a
    removal still pending afterwards waits for its own cluster
    (`finishRemovals` skips a record whose `proxy` names another), rather
    than being cleared because the new cluster's list lacks it.
  - **Left alone**: the old cluster's bot, role and token and the tbot
    directory, so restoring the backup goes back. The afterword names the
    `tctl bots rm` for later, and any `*_test_model` the new cluster
    doesn't serve.
  - The cluster argument may sit before or after the flags, and may be a
    pasted URL (`normalizeCluster`).
- **Per-launch override: `prism --no-beam|--beam <tool>`**
  (cmd/prism/beam_override.go). It comes before the tool, since
  everything after `prism <tool>` is the tool's. The launcher adds
  `egress.BeamHeader` (`X-Prism-Beam: off|required`) to every request:
  Claude Code through `ANTHROPIC_CUSTOM_HEADERS`, Codex through
  `http_headers`. Any other command is refused, since OpenCode/Pi read
  config files and `exec` runs anything. `off` is routed by the Switch
  straight to the tunnels, never asking the Provider, so no beam start and
  no wait. It's counted (`Switch.Unrecorded`, shown by `prism beam
  status`), and `prepareBeamForLaunch` skips its login and standby too.
  This is for quick one-off requests where recording doesn't matter.
  `required` makes `Manager.modeFor` treat the request as required mode
  whatever `beam_mode` says. In off mode such a launch gets a session
  beam of its own; the launcher skips warming a standby there, because a
  started beam in off mode is the manual one, which would carry
  everything. The lifecycle checks (idle end, idle-at-rotation, lose,
  login warning) therefore ask "is this the manual beam" (`rec.Key ==
  ManualLane`), not "is the mode off": otherwise a `--beam` session's
  beam would never idle out. Idle end and idle-at-rotation spare the
  manual beam only while the mode is off (`leftToOwner`): in any other
  mode nothing sends it traffic. Like `beam_mode off`, `--no-beam` is
  README-only for power users and never suggested by a refusal, fix line
  or the skill.
- **`--beam` launches share a beam per repository.** Each `claude -p`
  is a new session, so without this every one-off waited ~15s for a beam
  of its own and left one to idle out two hours later. A beam started
  for a `--beam` launch is `Record.Adoptable` (saved in beams.json,
  inherited by its successor at rotation, also set when such a launch
  claims the standby). A later `--beam` launch from the same repository
  joins it (`adoptLocked`, through the same `joined` map as a beam_max
  join), and its requests keep that beam from idling out. Adoption works
  in both directions only between `--beam` launches: a one-off never lands
  in an interactive session's recording, and an ordinary session never
  adopts a one-off's beam. Workspace `""` (not in a repository) matches
  only `""`. Each conversation stays distinct within the shared recording,
  since Beams groups by the session header. Tests: `TestBeamLaunches*`,
  `TestAdopt*`.
- **One beam per agent session (a lane).** `beam.Manager` keys each
  request by its session header (`keys.go`, read from recorded traffic:
  Claude Code's `X-Claude-Code-Session-Id`; Codex's `Session-Id`, which
  equals its thread id, with `X-Codex-Parent-Thread-Id` folding a
  subagent into its parent; OpenCode's `X-Opencode[-Parent]-Session-Id`;
  Pi's `Session-Id` on Responses (`session_id` in Pi 1.5.0) and
  `X-Session-Affinity` on Messages (`X-Session-Id` with the OpenRouter
  format), all keyed the same for a matching ID). **The two affinity
  headers count on `/v1/messages` only**: they aren't one harness's names,
  and a client sending a fresh value per request would start a beam per
  request (`TestAffinityHeadersCountOnMessagesOnly`). No session → the
  repository's lane, if tagged → else the `shared` lane (e.g. Pi Messages
  with caching or affinity disabled). `beam_scope repo` keys by
  repository instead. A lane's beam starts on its first request, which is held (one
  start per lane, `starting`); the launchers warm a `standby` beam first
  that the next new session claims, so that request needn't wait. Each
  lane rotates, idles out and is lost on its own.
- **`beam_max` (`MaxBeams` = 10, about a tenant's per-user limit).** At
  the cap a new session *joins* a running lane of the same repository
  (`joined`); else the lane idle ≥15 min is ended to make room; else a
  503 naming the limit.
- **The repository tag**: `egress.WorkspaceHeader` (`X-Prism-Workspace`,
  the git top level) is added by the launchers — Claude Code via
  `ANTHROPIC_CUSTOM_HEADERS` (verified sent in router and platform mode),
  Codex via its provider's `http_headers` — and **stripped by the
  `egress.Switch` from everything it sends**: a local path never reaches a
  recording (verified in a chunk). The forward proxy's passthrough to the
  real api.anthropic.com (`forwardUpstream`, every path but
  `/v1/messages*`) bypasses the Switch, so it drops every `X-Prism-*`
  header itself (`dropPrismHeaders`): Claude Code sends its custom
  headers to whatever it takes for the API. It drives cap-time sharing
  and which beams `prism beam link --pr` and `prism beam end` pick.
  **`prism beam end` ends this repository's beams and the manual one, and
  nothing else**: with none for the repository it says how many others
  run and points at `--all`. It used to end every beam then, so an agent
  following the skill from the wrong directory ended every session's.
- `egress.Switch` is the `Transport` of the router's proxies, chatcompat's
  client and the MITM tunnel proxy. Its base, what reaches the tunnels
  directly, is `router.TunnelTransport` (main's pooled transport, with 64
  idle connections per host). On a merge from main, that transport goes
  *under* the Switch, never in its place: anything that bypassed the
  Switch would never be recorded. It asks its `Provider` (the Manager)
  per request — `Acquire` may start a beam, return nil (tunnels) or a
  `*Refusal` rendered as an API error in the request's shape; `Peek` never
  starts one. `Switch.Activate` is only for `prism beam test`'s `Trial`.
  `Target` counts in-flight requests (by response body close) so a
  retired beam is torn down after its last stream.
- **Refusal status was measured, not guessed**: Claude Code retries a 503
  eleven times over three minutes before showing anything, and shows a
  400 at once (Codex likewise). So a missing login (only the user can fix
  it) is a **400**; a beam that failed to start (may succeed on retry;
  failures are remembered `retryFailedStart`) is a **503**.
- **The login link.** With no login, the Manager starts one
  `tsh login --browser=none` (`tshwrap.LoginUnattended`), takes the
  `http://127.0.0.1:<port>/<id>` callback tsh prints, and puts it in every
  refusal until it's used (10 min). That is the whole flow in a VM: Lima
  forwards the guest's loopback port to the Mac, so opening the link there
  completes the login inside the VM (verified on Lima 2.3, Ubuntu,
  2026-11-22). `beam_auto_login` drops `--browser=none` instead and holds
  the request — for an identity provider that signs in without a prompt;
  at most one attempt per 5 min, so an abandoned login can't open a tab
  per request. A session arriving during one waits for it.
- **Lifecycle per lane**: **rotate** (11h beams; the successor starts
  `RotateBefore` = 10m ahead, the old one is removed once drained, unless
  the lane is idle ≥30m, when it is just ended); **idle end** after
  `IdleEnd` = 2h unused (which also triggers the summary — but removing
  needs a login, so a beam idled out after the login lapsed is only
  summarised when it expires); **lose** (vanished or expired); **reattach**
  every lane in `beams.json` `lanes` after a daemon restart, retried each
  tick while the cluster can't be listed, the lanes kept recorded
  meanwhile (`resume`) and the failure logged once; one whose recorded
  expiry has passed is forgotten without asking. One that exists but
  can't be reconnected, or whose session started another beam meanwhile,
  is marked `remove_pending` and not resumed. `prism beam end` ends those
  waiting too.
  Whatever a new beam replaces in its lane is ended (`activate`), so two
  starts racing for one lane never leave a beam running unused.
- **Warnings**: one desktop notification (`notify.go`: osascript /
  notify-send; none in a VM) per outage, and one per login expiry when it
  lands before a busy beam's replacement.
- The forward runs under the ordinary `tunnel.Service` supervisor (backoff,
  tsh identity watcher). `--no-relogin` keeps a lapsed login from opening
  a browser from the daemon, and every beam call goes through
  `tshwrap.requireLogin` for the same reason. `Prepare` waits for the new
  beam's node to appear in `tsh ls --search=<uuid>`: right after `tsh beams
  add` it doesn't exist yet ("unable to locate node matching UUID-like
  target").
- Beams need the **user's** tsh login, even in tbot mode: the prism bot
  has no `beam` rules, can't gain the immutable bot field beams need (see
  [Live tests](#live-tests)), and the delegator should be the person. A
  delegation session can't be narrowed to beams either:
  `blockedInDelegationSession` (`lib/services/access_checker.go`) allows
  a resource-restricted session list/read verbs only, so `beam:create`
  needs the full wildcard — and a beam then carries its owner's standing
  roles, unless `--roles` pins them (`beam_roles`; `beam-user` alone is
  enough for inference, verified 2026-11-22).
- **Not built, by decision (2026-12-04): beams owned by the machine's
  bot.** It works, so tbot users (a personal cluster, a VM) could record
  without a periodic `prism login`, but it is a lot of change for a niche
  case, and logging in again periodically is the better practice anyway.
  Verified with published 19.0.2 on fresh-beans: one throwaway bot ran a
  tbot app tunnel, started beams and carried inference through their
  forwards, and read usage. If it is ever wanted:
  - **Opt-in only.** The login stays the default, and the only option on
    central, where nobody can create a bot. Bot-owned recordings belong
    to `bot-prism-bot-<host>`, not the person, which is weak attribution
    for a shared cluster's policy. A plain `beam-user` can't see them
    either: only someone with `editor`/`auditor` can.
  - **The bot must be recreated**: `direct_unscoped_role_assignment:
    true` is immutable (see [Live tests](#live-tests)), so reset and
    bootstrap would create it with the flag and `beam-user` beside
    prism's role, and every existing machine would need `prism tbot
    reset`. That needs v19 tctl and tbot.
  - **The daemon's identity output** (`tsh-identity/`) needs `allow_reissue:
    true`; the beam code then runs tsh with `TELEPORT_IDENTITY_FILE` set to
    it, instead of requiring a login. The login link, `beam_auto_login`
    and the expiry warnings don't apply. Its 20-minute credential is fine
    for forwards, which outlive their certificate.
  - **Usage would be a separate choice**: it needs `create` on
    `app_server` (the `authorizeView` placeholder), which also lets the
    holder register app servers.
- **`isTerminal` excludes the null device**, which is a character device
  too: a child started with no stdin (exec, launchd, `</dev/null`) used
  to count as a terminal, so `prism move` and friends prompted it and ran
  an interactive `tsh login` on it. Found by `TestMove`. On Windows,
  where every console handle has file id zero and so matches NUL, it asks
  `GetConsoleMode` instead (proc_windows.go).
- **Zero-effort upgrades.** The launchers run `keepSkillCurrent` (the
  `prism setup skill` install, quietly: missing → installed, a stale
  prism copy → updated, a file without the marker → untouched) whenever
  recording is on, unless `skill_auto` is false, which `prism setup skill
  --remove` sets so a removal sticks (`prism setup beams` honours it too).
  `restartIfOutdated` restarts a daemon whose `Status.Version` is an older
  release than the CLI's (`daemonOutdated`, semver order; a build that
  isn't a release, such as `git describe`'s, never counts), keeping its
  port, **only when `Status.Busy` (the Switch's in-flight count, every
  route) is zero** and only on an interactive launch: a restart cuts every stream,
  the user's own prism-hosted sessions included. No v0.x daemon has
  `/_prism/beam`, so upgrading from v0.x needs `prism down && prism up`,
  unless a v0.6 service's binary watch restarts it.
- `/_prism/beam/*` POSTs require `X-Prism-Control`, which a web page can't
  send cross-origin without a preflight prism never answers — beams are
  billed to their owner.
- `egress.InternalHeader` keeps prism's own setup probes (`via_prism.go`)
  off the beam; `prism test` / `prism doctor` send `egress.NoStartHeader`
  instead, so they use a running beam but never start one (doctor must
  not change anything). All three send a `prism/<version> (purpose)`
  User-Agent.
- **`/api/hello` is answered by the router**, never forwarded: the one
  exception to forwarding unknown paths untouched. It is Claude Code's
  bodyless `HEAD` reachability check, and the gateway only ever answers
  it 404 `unsupported endpoint`, which prism reproduces byte for byte.
  Forwarded through a beam, it marked every beam "Recording incomplete":
  Teleport's recorder writes no body chunk for a request without a body,
  and the replay (`replay/sink.go`, `reconstructExchanges`) counts that
  body as unfinished. Found on steady-sector, 2026-11-21, by pairing every
  request in its chunks with its response and body chunks; those three
  were the only exchanges that didn't pair. Any other bodyless request
  through a beam does the same — the real fix is upstream.

**Conversation grouping** is by request header in the replay
(`segment_transcript.go`): `x-claude-code-session-id`, Codex's
`x-codex-turn-metadata` / `x-codex-parent-thread-id`, and only those
survive `identityHeaderNames` (`sink.go`). **Pi's session headers and
OpenCode's `x-opencode[-parent]-session-id` aren't recognised by replay**
(upstream change needed). Prism uses them to pick a beam, but replay
still shows their traffic within a beam as one undivided conversation.
chatcompat forwards `chatcompat.ForwardedHeaders` (identification only,
never credentials — `TestForwardedHeadersCarryNoCredentials`).

**Verifying** needs a real beam and must not touch the developer's own
daemon: scratch `HOME` (so `isServiceManaged()` is false) and
`XDG_CONFIG_HOME`, a scratch `TELEPORT_HOME` with its own login (so its
expiry can be chosen, `tsh login --ttl`), `prism up --tsh --port 17331`.
`prism beam test` proves the path in 20 seconds without a daemon. Then one
prompt per harness (concurrently, from two git repos, to see lanes),
`prism beam status`, `tsh recordings ls` for chunks with each beam's
`beam_id`, `tsh play --format json` for their headers (session headers
present, no `X-Prism-*`), `prism beam end`, and the summary ~15 minutes
later. **Never run tsh against `~/.tsh` from a test**: with its login
lapsed, tsh starts an SSO login in the user's browser. Claude Code's
auto-mode classifier refuses to run `tsh ssh -L` itself; have the user run
it with `!`.

A rollover can't be seen inside a login shorter than a beam's 11 hours.
For a soak test, `PRISM_BEAM_ROTATE_BEFORE=4h` in the daemon's environment
replaces each beam that long before it expires instead of 10 minutes before
(the daemon logs a TEST OVERRIDE line). Stock Beams roles allow a 30h login,
but any extra role with a shorter `max_session_ttl` wins.

## Auto mode classifier

Newer Claude Code builds can run auto mode's safety classifier
server-side: the request carries a top-level `safeguards` field plus
`anthropic-beta: dangerous-tool-use-2026-09-03`, and the response
carries `safeguard_results` (top level, or in the last `message_delta`
when streaming). Bedrock Mantle, behind the gateway, supports it. The
gateway can't: its LLM proxy drops `anthropic-beta` (see
[Bedrock scrubbing](#bedrock-scrubbing)), so Mantle refuses the field,
and the request fails with "safeguards: Extra inputs are not permitted".
Reproduced 2026-12-10 on fresh-beans with the beta header sent. That's
an upstream fix (forward the header before signing), reported to the
Beams team.

Without a verdict, Claude Code falls back to its local classifier, an
ordinary `/v1/messages` side request per checked action, except when it
thinks it's talking to the first-party API (`ANTHROPIC_BASE_URL` unset
or `api.anthropic.com`, i.e. forward-proxy mode): there it has no
fallback, and every auto-mode tool call is denied with "The server-side
auto mode classifier gave no verdict ...". In router mode with nothing
set, the first checked action still fails (`auto_mode_unchecked`) after
the 400.

`toolEnv` therefore sets `CLAUDE_CODE_AUTO_MODE_SERVER=0` for `claude`
(unless the user already set it), and `prism env` exports it with a
`${...:-0}` default. Don't try to fix this by scrubbing `safeguards`:
the client still waits for a verdict that never comes.

**The deprecation warning is kept on purpose.** Claude Code 2.1.341
warns in gateway mode that the local fallback ends by January 15, 2027,
naming whatever turned the check off: prism's variable, or a beam's
managed `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`. On the Mantle
provider (platform mode, and a stock beam) it shows no warning, with
either variable, and `/status` reads "Auto mode server: Disabled".
Whether that provider keeps working after the date couldn't be tested
(libfaketime hangs Claude Code, and a beam refuses `date -s`). Copying a
beam's setup would hide the warning for prism users too, and that was
rejected by decision (2026-12-10): the warning is how more people find
out, and report it, before the date. Don't switch router mode to the
Mantle provider to quieten it.

## Claude Code's login gate

Nothing in prism needs an Anthropic credential: the Teleport LLM app
holds the provider key (or SigV4-signs for Bedrock) and prism strips the
client's `Authorization`/`X-Api-Key`. But Claude Code won't send a
request until it believes it holds a credential, so a machine with no
claude.ai login — or a lapsed one — stops at
`Not logged in · Please run /login`.

`cmd/prism/claude_auth.go` decides what to hand it:

- **Router mode: always inject** `ANTHROPIC_AUTH_TOKEN=teleport`.
  `ANTHROPIC_BASE_URL` already points away from the first-party API, so a
  subscription buys nothing — and never consulting the stored login is
  what makes a lapsed one harmless.
- **Forward-proxy mode: probe first.** Remote Control needs a signed-in
  first-party session, so a usable login is left alone.
  `claude auth status --json` is the probe, run with prism's own
  `ANTHROPIC_*` vars cleared (`withoutPrismAuthVars`) or prism reads its
  own dummy token back as a login. **It exits 1 when nobody is logged in
  while still printing the report** — parse stdout, never branch on the
  exit status, or "nobody is logged in" reads as "don't touch the login".
  A probe that genuinely fails leaves auth alone.
- `claude_auth` (`auto`/`token`/`login`/`platform`) overrides both. `token` is the
  escape hatch for a login that still *reports* as usable but isn't —
  the report is Claude Code's cached state and survives the network
  being unplugged, so prism can't detect a dead account itself.

It must be `ANTHROPIC_AUTH_TOKEN`, not `ANTHROPIC_API_KEY`: an env API
key is untrusted until approved, and raises a "Detected a custom API key
… use this API key?" onboarding step whose pre-selected answer is "No
(recommended)", which lands the user in the browser login flow. The
token path has no such gate. That's also why `opencode` keeps the
dummy `ANTHROPIC_API_KEY` and `claude` doesn't — OpenCode needs a key to
list a provider's models, and doesn't show that prompt. Pi gets no dummy
key from `toolEnv`: with one it lists the provider's whole catalog (the
exceptions are under Pi specifics).

### Managed settings that pin sign-ins

A managed machine can pin Anthropic sign-ins to an organization
(`forceLoginOrgUUID`) or a method (`forceLoginMethod`). Claude Code then
refuses to start while any Anthropic credential is configured — prism's
dummy token included:

```
This machine's managed settings require a first-party login: they pin
Anthropic sign-ins to your organization (forceLoginOrgUUID), and this
session is configured with a bearer token from ANTHROPIC_AUTH_TOKEN,
which cannot be checked against that policy.
```

Verified against a machine carrying the policy, on Claude Code 2.1.314:

| provider | Anthropic credential | result |
| --- | --- | --- |
| first-party | token | refused (the message above) |
| first-party | none | `Not logged in · Please run /login` |
| third-party platform | token | refused — "A non-OAuth Anthropic credential cannot satisfy the org pin" |
| third-party platform | **none** | **works** |

So *both* halves are load-bearing: no credential **and** a provider that
isn't first-party. A pin is only ever checked against first-party OAuth —
Claude Code says so itself ("… needs no Anthropic sign-in"). `toolEnv`
therefore sets, for `claude` only:

```
CLAUDE_CODE_USE_MANTLE=1
CLAUDE_CODE_SKIP_MANTLE_AUTH=1
ANTHROPIC_BEDROCK_MANTLE_BASE_URL=http://127.0.0.1:<router>
```

- **This is what a Teleport beam ships**, pointed at the same cluster
  gateway, which is why prism uses this provider rather than inventing
  one. Don't swap it for `bedrock` or `vertex` without checking the wire
  shape: those really do speak their cloud's API (`/model/{id}/invoke`,
  AWS event-stream framing). Mantle is the plain Messages API —
  `POST /v1/messages?beta=true`, `model` in the body, SSE — so the
  router, scrubbing and usage capture need no special case at all.
  `CLAUDE_CODE_USE_ANTHROPIC_AWS` works the same way but is absent from
  older builds (not in 2.1.258) and wants a dummy key plus a workspace
  id, so mantle is the cheaper emulation.
- **Platform mode and a credential are mutually exclusive**, enforced by
  `TestPlanClaudeAuthNeverMixesCredentialAndProvider`. A token arriving
  alongside the provider puts the machine straight back in row three.
- **A pin is the test, not managed settings in general.** The token is
  what lets prism work with no Anthropic account, so a policy that says
  nothing about sign-ins keeps it. `pinsLogin` reads only the two keys,
  and any value for either counts.
- Sources are the local files Claude Code reads, in its own order: the
  per-user and device-level managed plists under
  `/Library/Managed Preferences` on macOS (binary, so converted with
  `/usr/bin/plutil`, exactly as Claude Code does), then
  `managed-settings.json` (`/Library/Application Support/ClaudeCode`,
  `/etc/claude-code`, `C:\Program Files\ClaudeCode`). Server-delivered
  settings and a `policyHelper` are deliberately not read — the first
  needs an authenticated connection, the second would mean running an
  administrator's program — and `claude_auth platform` covers the
  remainder, including the Windows registry source.
- **An unreadable source is not a pin** and doesn't stop the search. A
  stray or root-owned file must never cost every user their credential.
- Remote Control is unavailable under a pin whichever way prism jumps, so
  platform mode outranks forward-proxy mode rather than negotiating with
  it.

`prism env` makes the same decision, with the note on stderr because its
stdout is eval'd, and emits `unset` for the three variables when platform
mode is *not* chosen so a shell can't carry them to an unpinned machine.

Verifying a change here needs a machine with the policy, which a beam
supplies for free: write the profile to `/etc/claude-code/
managed-settings.json` (the Linux source), then run `prism env` with
nothing configured and check the three exports appear, and
`claude -p` with `ANTHROPIC_API_KEY`/`ANTHROPIC_AUTH_TOKEN` unset.
`prism config set claude_auth platform` exercises the same path locally
on an unpinned machine.

## Auth header stripping

Both the Anthropic and OpenAI scrub middlewares strip client-supplied
auth headers (`Authorization`, `X-Api-Key`) before forwarding to the
tunnel. The tunnel authenticates via mTLS — dummy tokens from env vars
(e.g. `teleport`) would otherwise be rejected by the gateway.

`internal/chatcompat` gets there differently: it builds a fresh upstream
request carrying `Content-Type`, `Accept` and the identification headers in
`chatcompat.ForwardedHeaders` (never credentials), so client auth headers
can't leak through by accident.

## Forward proxy mode (Remote Control compatibility)

Claude Code disables Remote Control when `ANTHROPIC_BASE_URL` points at
a non-Anthropic host. To work around this, prism offers an opt-in
forward-proxy mode (`prism config set claude_forward_proxy_mode true`).

When enabled, `prism claude` sets `HTTPS_PROXY` and `NODE_EXTRA_CA_CERTS`
instead of `ANTHROPIC_BASE_URL`. The daemon's CONNECT handler
(`internal/mitm/proxy.go`) intercepts connections to
`api.anthropic.com:443`: TLS-terminates using a locally-generated CA
(`~/.config/prism/ca.pem`), applies the same Bedrock scrubbing, and
forwards to the Anthropic tunnel. All other CONNECT requests are
blind-tunneled (TCP passthrough) so Remote Control, telemetry, MCP
connectors, etc. pass through unmodified.

The CA is generated once on first daemon start with the flag enabled
(`internal/mitm/ca.go`). Leaf certs for `api.anthropic.com` are issued
on demand and cached in memory.

## Token usage tracking

The router captures token usage from API responses (both streaming SSE
and non-streaming JSON) and appends records to
`~/.config/prism/usage.jsonl`. Each record includes timestamp, model,
backend (anthropic/openai), Teleport proxy, and token counts (input,
output, cache read, cache creation).

## Tenant token quotas

Beams tenants cap tokens per LLM app. The counters are
`llm_endpoint_quota` resources, one per app (`anthropic`, `openai`), each
with active windows: `interval_name` (`daily`, `lifetime`, …),
`starts_at`/`ends_at` (absent for lifetime), and `input_tokens`/
`output_tokens` (protojson strings). An exhausted window makes the LLM
proxy answer **429** `tokens quota exceeded. Contact your Teleport
administrator` (core `lib/srv/app/llm/errors`). The proxy sets no quota
headers, so polling is the only option. Everything prism does with this is
display only:

- **Two reads, two permissions, each degrading on its own**
  (`readQuota`, cmd/prism/quota.go):
  - **limits** come from the apps listing's `spec.inference.quota`, which
    needs only access to the apps: tbot identity, login or beam identity,
    `beam-user` included. They're read from the daemon's model cache
    (`cachedApps`), else a listing now via `clusterAppsFrom` (written back
    to the cache). It's a v19 field: an 18.x tsh omits it and the defaults
    apply. `tshwrap.TokenCount` takes a number or a protojson string and
    never fails, so a surprise there can't cost prism its model list.
  - **usage** (`GetLLMEndpointQuota`) wants `create` on `app_server` for a
    user (`lib/auth/llm/llmv1/usage_service.go`, `authorizeView`, with a
    TODO for a proper permission). Beams gives a tenant's first user
    `editor`, which has it. **prism's tbot identity is refused**
    (verified 2026-11-22), and by decision the bot role is not widened. So
    it is read as the tsh login.

  Limits with no usage (a login or beam without `editor`) are shown alone,
  with the reason. `TestReadQuotaKeepsTheLimitsWhenUsageIsRefused` covers
  it.
- **Never an SSO login.** `readQuota` (cmd/prism/quota.go) checks
  `tsh status` first, the same gate as `clusterAppsFrom`, and runs tctl
  only with a live login. `captureTctlQuiet` has no stdin, captures stderr
  and has a 10s deadline. No login, no tctl or access denied is a
  *problem string* saved in the cache and shown dimly, never an error.
  `TestReadQuotaNeverRunsTctlWithoutALogin` guards it.
- **Always the configured cluster.** tctl gets `--auth-server=<proxy>` for
  `quotaProxy(cfg)`: `config.Proxy`, and only inside a beam (`BEAM_ID`
  set) with none configured, the beam's own `TELEPORT_PROXY`. A beam
  belongs to one cluster. There's no sidecar or tsh-profile fallback, and
  nothing at all with no proxy. `captureTctlQuiet` refuses an empty proxy, because
  `tctlArgs` would drop the flag. `quota.json` records its proxy, and
  `quota.Load` ignores a file written for another one.
- **Limit order** (`quota.Resolve`): the cluster's, else compiled-in
  defaults, with `quota_limits` (`anthropic=5M,…`) replacing the output
  limit only, so the input limit (`Limit.InputSource`) still applies and
  is marked assumed when it's the default. The defaults match the
  live values (daily → 5M output / 35M input, reset at the server's
  `ends_at`; lifetime → 30M / 90M; others unknown, so no percentage). The
  defaults are the only constants besides the probe models, and are there
  for the 18.x tsh that clusters pin today (`quota: null`). **The
  percentage is the larger of output and input use**, because either
  running out refuses requests, and which binds depends on the accounting.
  The Anthropic endpoint counts uncached input alone (cache reads and
  writes are excluded), so for Claude Code its input barely moves and
  output binds. OpenAI's input includes cached tokens, and an agent
  resends its context every turn, so input binds: odd-firefly's openai
  lifetime window was 12.6M input / 0.6M output, 14% vs 2%. In the cloud
  repo the values are environment-wide, set by the tenant operator
  (`deploy/fluxcd/config/**/values.yaml`, `beam.*_tokens_quota`,
  `quota_interval`), not per tenant.
- **A stale reading is topped up** (`staleReadingRows`): once the cached
  reading is older than `quotaReadingStale` (35m, statusline's max_age)
  and its window is still open, each row is the reading plus this
  machine's records since `fetched_at`, marked `≈` like an estimate.
  **Its timestamp stays the reading's**: statusline gets that as
  `observed_at` and adds `(stale)`, and `status --json` keeps
  `fetched_at`, by decision, because the stale mark is what gets people to
  log in again. When the cached problem is a missing login, the account
  label also carries `• prism login expired`, or `• no prism login` with no
  earlier reading (`statuslineLoginNote`, `statuslineAccountLabel`):
  once, after the beam or tenant, rather than on both limits, and even
  with `statusline_beam false`, which is why prism always installs the
  account segment and blanks its label instead (statusline renders an
  empty label as nothing). A divider separates the two limits.
- **Estimates when the usage can't be read** (`estimatedRows`,
  `quota.EstimateWindow`): this machine's own usage records for the
  proxy, over the window the quota would count, shown marked `≈`
  everywhere. In statusline that's the label `Claude ≈` plus
  `"approximate": true`, a field statusline ignores today and that a
  statusline change could render. In `status --json` it's
  `approximate: true` with `fetched_at: null` (an estimate from this
  machine alone; a topped-up reading keeps its `fetched_at`). An estimate is a lower
  bound in principle (other users and beams count too), but it can briefly
  read above the tenant's counter, which lags about 2 minutes. It is made
  only on evidence that the tenant has a quota: an earlier reading, whose
  daily or weekly window is rolled forward (keeping the tenant's reset
  time; months can't roll), else the cluster's limits (daily from 00:00
  UTC, since the listing carries no custom reset, or lifetime), else
  `quota_limits` being set (daily from 00:00 UTC). A successful read finding no windows means no quota, and no
  estimate. An app with no local records in the window gets no row: where
  prism carries no traffic, a confident 0% would mislead.
- **An idle app keeps its old window.** Teleport rewrites
  `active_windows` only when usage is reported (core
  `lib/auth/llm/llmv1/report_usage.go`, `activeWindows`), so an app unused
  since the reset still reports the window that ended: seen on
  fresh-beans, 2026-11-26, openai's daily window ending 11-25 until a
  `prism test` rolled it. `measuredRows` shows such a window as the next
  one, from zero (`quota.Window.Current`), and a stale reading's top-up
  counts from the later of the reading and the window's start. Only an
  interval that can't be moved forward (monthly) is still dropped.
- **Tenant-wide counts.** They include every user and beam, so displays
  show this machine's output over the same window beside them. On the same
  window they agree with prism's own Anthropic counts to within a few
  percent: the app service reports to auth every 2 minutes.
- **The refresher** (`runQuotaRefresher`) is sleep-aware like the models
  one. It reads after 20s, then every 2 minutes whether or not this
  machine sent anything, since other users move the tenant's counts,
  backing off from 1 to 10 minutes on failure. It ticks once a minute and
  schedules the next read half a tick short of 2 minutes after the last
  one finished: a full 2 minutes lands a moment after the tick it was
  meant for, and every read slipped to 3 minutes until that was measured
  (`TestQuotaRefresherKeepsItsCadence`). A refusal seen in `internal/capture` (`QuotaNote`, which also
  adds `quota=exhausted` to the log line) nudges it to read within seconds.
  `prism usage --refresh` reads it live, like `prism models`.
- **statusline** (github.com/ryanclark/statusline) runs `prism usage
  --statusline` as its external usage source (protocol v1,
  `docs/external-usage.md` there). It answers from the cache, reading the
  quota first only when that is over 5 minutes old (`quotaInlineStale`).
  That's the beam case, where no daemon runs: 0.34s cold in a beam, 2ms
  warm. `prism setup statusline` sets a 20s timeout for it. It answers
  `limits: null` when there's nothing, and leaves out windows whose
  `ends_at` has passed. Limit ids are `beams_<app>`. `prism setup
  statusline` writes the source and two `usage_limit` segments, seeds
  statusline's two required threshold fields in a new file, and refuses to
  replace another `usage_source`. An external source turns off
  statusline's claude.ai `five_hour`/`seven_day` fetching.
- **`prism claude` sets it up by itself** (`statusline_auto`, on by
  default; cmd/prism/statusline_auto.go) when Claude Code's user settings
  run statusline: a `statusLine` command naming a `statusline` binary that
  exists, or the `statusline@ryanclark` plugin enabled. statusline runs
  only under Claude Code, so nothing else is wired. **The source never goes
  in the settings file**, which every Claude Code session on the machine
  reads: that would take claude.ai usage away from sessions prism didn't
  start. It goes in `STATUSLINE_USAGE_SOURCE` in that one Claude Code's
  environment. statusline reads it ahead of the file, and the native
  status line inherits it (verified 2026-11-23 on a pty). The file only
  gains the two segments, which render nothing without prism's source, and
  a divider that statusline drops when nothing follows it. Left alone: an
  inherited `STATUSLINE_USAGE_SOURCE`, a file with any `usage_source`
  (someone else's is theirs; prism's own already covers every session) or
  invalid JSON. **Except a broken path in prism's own source**: when it
  names a prism that no longer runs (`programPathStale`'s Breaks, the
  service definitions' rule), the launch points it at this prism
  (`repairPrismUsageSource`). statusline otherwise fails every call
  quietly and shows its last answer, marked (stale), for good: seen
  2026-12-04, a source naming a beta copied into `/usr/local/bin` that
  was removed for Homebrew's prism-rc. Any failure leaves the launch
  untouched. `prism setup
  statusline --remove` sets `statusline_auto false` so the segments stay
  gone, and `prism setup statusline` clears it. **Plugin mode works the
  same way** (verified 2026-11-23, statusline 2.5.0, Claude Code
  2.1.319): the plugin runs the binary through Claude Code's
  `$.process.run`, which passes the session's environment through. The
  test was a pty running `claude --plugin-dir
  <statusline>/crates/statusline/plugin` with the native `statusLine`
  set to `echo`, which drew prism's segments. `statusline install
  --plugin` installs at user scope, so the plugin appears in the
  `enabledPlugins` of `~/.claude/settings.json`, the file prism reads.
  A fake source must echo the request's `key`, or statusline drops its
  answer silently.
- **Inside a beam** (verified 2026-11-22 with a linux prism copied into two
  beams, no config): with standing roles, `prism usage` shows usage
  against the cluster's limits. With `--roles beam-user` it shows the
  limits alone, saying why. `prism status --json` and `doctor` follow, and
  statusline gets `limits: null`. Background: beams ship tsh
  **and tctl** at the cluster's version (19.0.0-dev.beams.launch.2) with
  `TELEPORT_TOOLS_VERSION=off`, logged in as `bot-beam-<uuid>`, delegated
  from the owner. So in a beam, `tsh apps ls --format=json` shows the
  **live limits** (`spec.inference.quota.intervals`), and that needs only
  access to the apps (a `beam-user`-only beam sees them). `tctl get
  llm_endpoint_quota` works when the beam carries the owner's standing
  roles (`editor`): its delegation isn't resource-restricted, so the
  `create` check passes. A `--roles beam-user` beam is refused the usage.
  Live values seen: fresh-beans daily 5M out / 35M in, odd-firefly lifetime
  30M / 90M, which match the defaults. Outside a beam, a v19 tctl built
  from core reads the same limits from `app_servers`
  (`spec.app.spec.inference.quota`); only the pinned 18.x drops them.

## Daemon log rotation

The daemon writes to dated log files (`~/.config/prism/logs/daemon-YYYY-MM-DD.log`)
via `internal/logfile`. On date rollover, older `.log` files are gzip'd
in the background. On first startup after upgrade from the old single-file
layout, `~/.config/prism/daemon.log` is compressed to
`~/.config/prism/logs/daemon-legacy.log.gz`.

Panics and early fatal errors (before the rotating writer initializes)
go to `~/.config/prism/logs/crash.log` (set via launchd plist or
fork-exec stderr redirect).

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

## Daemon lifecycle

`prism up` resolves identity, picks ports, writes state.json, then
launches the daemon. On Linux with systemd installed (`prism install`),
it delegates to `systemctl --user start prism.service`. Otherwise it
fork-execs with `Setsid: true` (Unix) so it survives the parent terminal.

The daemon owns the tbot/tsh subprocess(es) and exits cleanly on SIGTERM
(sent by `prism down`). On Unix, if the daemon dies uncleanly, the tbot
subprocess gets reparented to PID 1 and keeps running — holding its port
and, worse, **renewing**. Two tbots on one bound keypair get its join
token locked (see [Generation-mismatch locks](#generation-mismatch-locks)),
so the next daemon start stops it: `stopOrphanedTbots`
(cmd/prism/tbot_orphans.go) runs right after the machine-binding check,
finds tbots on prism's own `tbot.yaml` by command line (the same
`isPrismTbot` doctor uses), and sends SIGTERM with a 10s grace before
SIGKILL — SIGTERM lets tbot finish an in-flight renewal. A tbot whose
parent is a *live* `prism __daemon` is that daemon's, and killing it would
only get it restarted, so the new daemon refuses to start instead. Two
daemons started at the same moment both get past that check, so the
daemon binds its router port before it starts tbot (`Service.Listen` in
internal/router): the one that loses the port exits without starting
anything. On
Windows, Job Objects
(`internal/tunnel/job_windows.go`) tie subprocess lifetime to the daemon.

### Health-based restart

In tbot mode, the tunnel supervisor's health loop polls the tbot diag
endpoint every 10s — `/readyz/prism-tunnel` and `/readyz/prism-openai-tunnel`,
the two tunnel services, never the overall `/readyz`, which goes unhealthy
when *any* service does, the identity output included. Restarting the
tunnels for anything but a tunnel being down is all cost: they drop, and
SIGKILLing tbot mid-renewal is itself a way to get the bot locked. The
per-service route shipped with `/readyz` itself (#55761), so this needs no
newer tbot. After 6 consecutive failures (~60s), it
kills the tbot subprocess; the supervisor then restarts it with
exponential backoff. This handles cases where tbot loses connectivity
to the Auth Service but doesn't exit on its own.

### systemd / launchd integration

`cmd/prism/systemd.go` (linux) / `cmd/prism/launchd.go` (darwin) /
`cmd/prism/service_stub.go` (!linux && !darwin) provide platform-agnostic
function names: `isServiceManaged()`, `serviceStale()`,
`serviceStart()`, `serviceStop()`, `serviceIsActive()`, `journalFollow()`.
These are called from `up.go`, `down.go`, `logs.go`, and `status.go`.

The plist uses `KeepAlive.SuccessfulExit=false` for crash restart and
`RunAtLoad=true` for login persistence.

`prism down` deletes the state file and leaves the unit or plist, so at
the next login the service starts a daemon with no state. That daemon
exits 0, never 1: either manager would restart a failure forever
(systemd every 5 s, launchd every 10). For the same reason the launchd
`serviceIsActive` looks for `state = running`, since `launchctl print`
also succeeds for a job that is loaded and not running, and `prism up`
and the launchers don't treat an active service as a session unless the
state file exists.

A `config.json` that doesn't parse is the opposite case, on purpose: the
daemon exits 1 with the parse error, and the manager retries until the
file is fixed. Running on without it would mean `beam_mode` off, and
inference sent unrecorded on a machine set to record.

### Service definitions record a path that survives upgrades

A unit or plist names an absolute path to the prism binary, and
Homebrew — how most people install prism — hands out a version-pinned
one. The next `brew upgrade` deletes that directory:

```
ExecStart=/home/linuxbrew/.linuxbrew/Cellar/prism/0.1.21/bin/prism __daemon
  (code=exited, status=203/EXEC)
```

`cmd/prism/service_path.go` is the shared answer. `serviceProgramPath`
prefers a version-free spelling of the running binary — Homebrew's
`opt/<formula>` symlink derived from the Cellar path, then a fixed list
of bin directories, then PATH — and falls back to the binary itself.
**`os.Executable()` can't supply it**: on Linux that reads
`/proc/self/exe`, which the kernel has already resolved, so the symlink
the user invoked is gone before prism looks. The candidate list is fixed
and ordered, with PATH last, because a path that varied with the
caller's environment would make every `prism up` rewrite the definition.

`serviceStale` (per platform, reading the installed file back with the
shared `execStartProgram`/`plistProgram`) classifies the mismatch, and
`healServiceDefinition` decides whether to act:

- **Repaired whenever `prism up` is about to start the service** — any
  mismatch, including a definition naming a different prism, which is
  how a dev build takes over a brew-installed unit.
- **Repaired even mid-session** when the recorded path breaks on its own
  (`serviceStaleness.Breaks`): it is already gone, or it names a version
  an upgrade will delete. Nothing else notices before the next login or
  crash-restart, and by then the user is reading a 203/EXEC.
- **Left alone** when the recorded path is another working spelling of
  the same binary and neither is versioned. Rewriting there is churn.

`prism status` reports staleness *before* the state file, because a
definition pointing at a deleted binary is exactly why there may be no
session to report.

Two adjacent details that are part of the same fix: a systemd unit that
crash-looped is parked at its start limit, so `serviceStart` and
`cmdInstall` run `reset-failed` (without it, `systemctl start` answers
"start request repeated too quickly" and the repair looks like it
failed); and launchd keeps the plist it loaded and refuses to bootstrap
a label it already holds, so `serviceStart` boots the old copy out
first, or a rewritten plist never takes effect.

Verifying the Linux half needs no systemd: put a fake `systemctl` on
PATH that exits 0 for `--user status` (prism's user-bus probe) and 3 for
`is-active`, build a fake Cellar + `opt`/`bin` symlink layout, and run
the real `prism install`/`up`/`status` against a scratch `HOME`.

### The daemon restarts itself after an upgrade

A running daemon keeps the binary it started from, so an upgrade
changes nothing until something restarts it, and nothing used to. One
machine ran a daemon for 73 days, three of them after an upgrade whose
chat/completions fix it therefore didn't have. `cmd/prism/binary_watch.go`
closes that from inside the daemon:

- **Every 30 seconds it stats the binary the service definition names**
  (`upgradeWatchPath`: `serviceDefinitionProgram` reads it back from the
  unit or plist, since that is what the service manager will start;
  without a service it is `serviceProgramPath()`). The stat follows
  Homebrew's `opt` symlink, so a `brew upgrade` shows up as a new file.
- **A changed stat is only a candidate; the contents decide.** The new
  file is hashed (sha256, about 8 ms for an 8 MB binary) and compared
  with the running one. Same bytes (a reinstall, or `go build` with
  nothing to rebuild, which only touches the mtime) are not an upgrade.
- **A replacement has to look the same on two consecutive checks**, since
  an installer may still be writing it, and **it has to answer
  `<path> version` like prism** before the daemon leaves a binary that
  works. One that doesn't is logged once and retried, because the failure
  may be a timeout or a file its installer still holds open. A missing
  path (mid-upgrade, or uninstalled) resets the wait.
- **It waits until no request is in flight.** `capture.InFlight` counts
  what the router's `observeRequests` is serving and what the forward
  proxy sends to the Anthropic tunnel. It doesn't count blind-tunneled
  CONNECTs, or what the forward proxy passes on to the real
  api.anthropic.com, because a long-lived one (Remote Control) would
  keep the daemon from ever restarting. The daemon passes the higher of
  that and the egress Switch's count (`Switch.InFlight`, what
  `Status.Busy` reports), which also covers a request held while its beam
  starts and a stream until its body closes. Once a replacement qualifies,
  the watch reads the count every second (`idlePoll`), which catches the
  gaps between an agent's requests, and logs once that it is waiting.
  After a check interval with no idle moment it checks the file and the
  config again before waiting more.
- **`auto_restart false` holds it back**, for choosing the moment
  yourself. It is read at each check that finds a replacement, so it
  takes effect either way without a restart, and the daemon logs once
  that it is holding.
- **The restart goes through the service manager**
  (`restartForUpgrade`), only when `supervisedByServiceManager` says this
  process is prism's service: its cgroup ends in `/prism.service` under
  the user manager (`/user@…`; not just `INVOCATION_ID`, which any
  process under any unit inherits), or launchd's `XPC_SERVICE_NAME` is
  prism's label. Run directly by `prism up`, nothing would start it
  again, so it only logs. A refused restart is tried again at the next
  check.
  - **systemd**: `systemctl --user restart --no-block prism.service`. The
    job stops the daemon with the usual SIGTERM and starts the new
    binary straight away (about 45 ms between "Stopping" and "Started" on
    orion). Exiting non-zero for `Restart=on-failure` also works, but
    leaves `RestartSec` during which the unit reads as inactive, and a
    `prism down` then deletes the state the restarted daemon needs,
    which leaves it failing "no state file" every 5 s. The stop signals
    every process in the unit, and `systemctl` is one if it hasn't
    exited yet, so a `systemctl` killed by a signal counts as success:
    until that, the restart sometimes logged "restart failed (signal:
    terminated)" while it was working.
  - **launchd**: the daemon exits with `errBinaryReplaced` and
    `KeepAlive.SuccessfulExit=false` starts the new binary, after
    launchd's 10-second throttle only if the job started less than 10 s
    before. `launchctl kickstart -k` from inside the job would skip the
    exit, but it ended a test job with SIGKILL. A `prism down` while
    the job waits deletes the state, and the restarted daemon then finds
    none and exits 0, which launchd doesn't restart.

**What a restart still costs.** It is the same shutdown as any other:
`run*Daemon` returns without waiting for the router (it does wait for
tbot or tsh to be killed, so none outlives the daemon, and gives up after
5 s on output a wrapper script's child still holds). The idle wait means
no reply is streaming when it starts, except one that arrived in the
milliseconds between the zero reading and the stop. And tbot is killed
rather than stopped (`internal/tunnel/tunnel.go`), the open follow-up in
[Generation-mismatch locks](#generation-mismatch-locks): every automatic
restart is one more SIGKILL, so it makes that window a little more
frequent. And the gate restarts in the gap between an agent's requests,
so the next one can arrive while tbot is still binding the tunnel, a
few seconds after the router listens (what `prism tbot reset`'s final
check waits out), and get a 502. A client that retries a 5xx rides it
out. In tsh mode the tunnels were back within 0.2 s.

**`prism version` output is an interface.** Every daemon with the binary
watch runs the new binary's `version` and looks for a line starting
`prism ` before restarting into it. A release that changed that output
would quietly stop older daemons from restarting into it.

**Upgrading from a release without this check needs a manual restart.** The
daemon already running predates the check, so that upgrade takes
`prism down && prism up` (or a reboot).

**Why not a path unit or WatchPaths.** A systemd `PathChanged=` on
`opt/prism/bin/prism` fired for neither the opt symlink swap nor the
deletion of the old keg (systemd 255), so it would have missed the
install method most people use. A stat every 30 seconds costs nothing
and works the same on both platforms.

## Diagnosing a broken setup: `prism doctor` and `prism tbot reset`

A broken tbot is the one prism failure a user can't talk their way out
of. The local keypair, the cluster's token/role/bot and prism's own
config all have to agree, and when they don't the symptoms are
identical from the outside: an expired login, a token whose secret was
already redeemed, an app removed from the cluster and an identity
copied from another laptop all read as "it doesn't work". The person
hitting it is usually not Teleport-savvy and the person helping has no
access to the machine, which is what these two commands are for.

### `prism doctor` (cmd/prism/doctor.go)

A read-only report, written to be **pasted to somebody else**:

- one line per check, `[ ok ] / [warn] / [FAIL] / [    ]` (the last for
  facts that carry no verdict), each with its own `→ fix` line;
- a header naming the version, platform, hostname, binary, truncated
  machine id and log path;
- a verdict, and a non-zero exit when anything failed, so
  `gaia-setup.sh` and friends can call it.

One check was deliberately left out: reading the certificate subject
out of `storage/` to confirm the identity on disk is the bot the sidecar
names. That means parsing tbot's own storage layout, which is internal
and undocumented, and `tbot health` already answers the question that
matters (did it join?). Don't add it without a reason.

It must stay **read-only and secret-free**: it reports whether a
registration secret is set, never its value, and never request bodies.
That is also why its machine-binding check only calls
`tbot.CheckMachine` when an id is already recorded — that function
*adopts* the current machine when the field is empty, which is a write.

Three details worth knowing about:

- **`inference`** sends one real request through the router, naming the
  probe model (`--model`, else `anthropic_test_model`, else the built-in;
  see [No hardcoded model names](#no-hardcoded-model-names)), and reports
  what the gateway says served it. Everything else can pass while this
  fails, and that distinction is the one users can't make. A gateway that
  refuses the probe's model is a `[warn]`, not a `[FAIL]`: the request
  reached it, but no inference ran. `--no-request` skips it.
- **`last tbot error`** quotes the most recent error tbot wrote to the
  daemon log when a health check fails. Under systemd that log is the
  journal (`logsInJournal`, the same test `prism status` uses), and the
  report's `logs` line says so; the log directory's newest file is then
  left over from before the service was installed. tbot's diag endpoint only ever
  says `{"status":"initializing"}`, so the log is the only place the
  reason exists — "could not lookup signer for public key …" for a
  missing bound keypair, say. It is the line a remote helper most wants
  to see. Only tbot's own error lines are quoted, never the surrounding
  request log.
- **`tbot process`** identifies prism's tbot by the **config path on
  its command line**, not by parentage. A service-managed daemon's pid
  isn't recorded anywhere, so `ppid == DaemonPID` reports every tbot as
  a stray; and a machine may legitimately run other tbots from other
  configs, which get their own `other tbots` **info** line — running
  tbot for other things alongside prism is normal, so it must not read
  as a complaint and must not count towards the verdict. Two tbots on
  prism's own config *is* a hard failure: same duplicate-renewal hazard
  as a cloned machine. The fix for both that and a leftover is `prism
  up`, since the daemon stops leftovers itself (`stopOrphanedTbots`).
- **`tbot version`** names the tbot the daemon will run (found the way
  the daemon finds it) and the cluster's version from the proxy's public
  `/webapi/find`. Below the cluster's `min_client_version` is a FAIL; a
  newer major than the cluster is a warning (Teleport doesn't support
  clients past the server); and a running tbot whose version, as its
  diag port's `/metrics` reports it (`teleport_build_info`), differs from
  the installed one is a warning — `brew upgrade teleport` doesn't touch
  a tbot that's already running. Not the daemon log: under systemd that
  is the journal, and the newest file in the log directory was from July,
  so doctor reported a tbot that had stopped months before. When the
  metric can't be read, the running version is unknown and not judged.
- **`tsh version`** names the tsh that actually runs prism's commands and,
  when managed client-tools updates swapped it, the installed one. Below
  18.8.3 is a warning with the fix; see
  [Reading the model list without a login](#reading-the-model-list-without-a-login).
  It runs in both identity modes, since both list models with tsh.

### `prism tbot reset` (cmd/prism/tbot_reset.go)

Eight numbered steps: stop prism, delete this machine's cluster
resources, clear the local tbot state, recreate the resources, read the
new join secret, write the local config, start prism, and send a
request through it. Design rules:

- **Names come from the hostname, never from the sidecar.**
  `tbot.NamesForHost` is the only source, so a reset can only ever
  affect the machine it runs on. A directory copied from another
  machine gets *this* machine its own bot and leaves the original's
  alone — the plan says so explicitly.
- **It refuses the two cases that would hurt someone else**, where the
  names collide: a copied identity on a machine answering to the same
  hostname, and another machine whose hostname starts the same
  (`devbox.team-a` and `devbox.team-b`, or two VMs called `ubuntu`;
  `NamesForHost` keeps only the first label on purpose). For the second,
  the bot prism creates carries a `prism/machine` label, a short sha256
  of the machine id (`tbot.MachineHash`; the raw id is never published),
  and preflight reads `tctl get bots` and refuses when the label names
  another machine, or when this machine has no readable id to compare.
  A bot without the label predates it and passes. So
  does a failed read, with a warning, so that a tctl that answers
  differently can't block every reset. Pass explicit names, or remove
  the other bot if nothing uses it. Verified against fresh-beans
  (2026-12-03): the cluster stores the label, `tctl get bots
  --format=json` has the shape `botMachine` parses, and reset passes an
  unlabelled bot, refuses a foreign one and labels the one it rebuilds.
- **Existing bots are labelled by `prism tbot label`** (tbot_label.go),
  never by re-applying prism's `bot.yaml`. Teleport's `UpsertBot`
  rebuilds the bot's user and role from the spec it is sent, keeping
  only the legacy generation label and the delegation, so a template
  would reset anything set on the bot by hand. The command reads the bot
  as the cluster has it (`tctl get bot/<name> --format=json`), adds the
  label, writes it back with `tctl create --force`, and reads it back.
  The join state lives on the token and the bot instances, which an
  upsert doesn't touch: verified live, the running tbot carried on and
  rejoined after a restart. It refuses a bot labelled for another
  machine and a tbot directory recorded for another machine.
- **Doctor knows from the sidecar** (`SidecarConfig.BotLabel`), since it
  never asks the cluster and prism's bot can't read bots. A fresh
  bootstrap (its `bot.yaml` carries the label), reset and `label` record
  it; an in-place bootstrap keeps what was recorded. Doctor warns until
  it matches this machine's hash, suggesting `prism tbot label`. A bot
  labelled already, by an earlier build's reset for instance, is just
  recorded by `label`, and `--mark-done` records it with no login and no
  cluster call, for anyone who labelled a bot by hand.
- **Preflight before anything changes.** Missing `tctl`/`tbot`, no
  login *for the target cluster*, an expired one: all reported
  together, up front, naming `tsh login --proxy=<that cluster>`. A reset
  that stops the daemon and *then* finds tctl missing has left the user
  worse off than they started.
- **Deletes are best effort, creates must succeed.** A resource that is
  already gone is the state we're heading for; a permissions problem
  surfaces unambiguously at `tctl create`.
- **Locks are read in preflight and cleared first.** A lock targets a
  *name*, and a reset brings the bot, role and token back under the same
  names, so a lock on any of them refuses the rebuilt bot exactly as it
  refused the old one. `blockingLocks` (cmd/prism/tbot_locks.go) finds
  those in force for the token, the bot's user (`bot-<name>`) or the
  role. Teleport's own generation-mismatch lock — target `join_token`
  only, message exactly as `tryLockBotDueToGenerationMismatch` writes it
  — is shown in the plan and removed at the start of step 2, and its
  removal is **not** best effort: with it in force step 8 fails after
  everything has been torn down. Any other lock was placed by a person,
  so the reset refuses up front and names it rather than undoing it.
  Listing is preflight too: a reset that can't see locks doesn't start.
- **Local state means the files prism writes** —
  `storage/`, `tsh-identity/`, `.prism-tbot.json`, `tbot.yaml`,
  `role/bot/token.yaml` —
  and nothing else, because the directory is user-chosen.
- **It restarts prism on the port it was using**, read from the state
  file before step 1 stops it, so a reset doesn't move the router out
  from under whatever is pointed at it.
- **The final check retries for 90s.** tbot joins and binds the tunnel
  a few seconds *after* the router starts listening, so a single probe
  reports a 502 for being early — which is exactly what happened the
  first time this was run end to end. `waitForInference` waits; `prism
  doctor` deliberately does not, because it reports the state it finds.
  A refused probe model ends the wait at once and counts as success:
  that 400 is the gateway's configuration, never a tunnel still coming up.
- `runTctl` attaches the user's stdin and tees stderr so a per-session
  MFA prompt is visible and answerable rather than a hang.
- tctl prints its own red ERROR for each resource that isn't there,
  which on a first reset is all three, so prism says up front that an
  error there is expected.
- It confirms interactively (`--yes` required when stdin isn't a tty)
  and `--dry-run` prints the plan and changes nothing.

### Generation-mismatch locks

The failure behind most "prism stopped working" reports, and the reason
`prism doctor` and `prism tbot reset` exist:

```
lock targeting JoinToken:"prism-bot-token-<host>" is in force: Bot joins via the
token "prism-bot-token-<host>" have been locked due to a certificate generation
mismatch by prism-bot-<host>/<instance>, possibly indicating a stolen certificate.
```

Teleport (`lib/auth/bot.go`, `updateBotInstance`) records generation N+1
for a bound-keypair bot *while issuing* its renewed certs. Presenting
anything older afterwards is taken for a stolen certificate and locks the
join token, with no expiry. **No copying is needed**; seen on the
developer machine's own logs:

- **A lost reply** (2026-06-30): renewal sent, Mac asleep for 44 minutes,
  EOF on wake, retry → `stored=7, presented=6`. One tbot, nothing killed.
  Outside prism's control.
- **A second renewer** (2026-07-20, the likely cause): a new daemon
  started with no shutdown of the old one, and the lock appeared with no
  mismatch line in prism's log at all — the error went to a process whose
  output nobody captured. `stopOrphanedTbots` now prevents this.
- **A lost write**: SIGKILL between the server committing and tbot saving
  storage. prism still SIGKILLs its own tbot on every stop and on the
  health-loop restart (152 + 70 times on that machine), which widens the
  window; making those graceful is an open follow-up. The daemon's
  restart into an upgraded binary adds one more SIGKILL per upgrade.

To tell them apart from a user's logs: a `renewable cert generation
mismatch … stored=X presented=Y` line means the logged tbot presented the
stale generation (look at what precedes it — a sleep-sized gap, or
`killing tbot subprocess`); only "lock … is in force", never a mismatch
line, means something else did. Recovery is `prism tbot reset`, which
clears the lock itself.

### Every tsh and tctl call names the cluster

`tsh` and `tctl` act on whichever profile the user's shell last logged
into. prism's configured proxy is the authority instead, so:

- `tshwrap.SetProxy` is called once from `applyConfigEnv` with
  `config.Proxy`, and every tsh invocation gets `--proxy=<addr>` in
  front (`proxyArgs`, applied in `run`/`runStream`, and exported as
  `tshwrap.Args` for the tunnel's long-running `tsh proxy app`).
- tctl calls go through `cmd/prism/tctl.go`, which prepends
  `--auth-server=<host:port>` (`withDefaultPort` fills in `:443`, since
  a bare hostname is a normal thing to find in prism's config and not
  something tctl accepts). With no proxy `tctlArgs` refuses, so no tctl
  call can fall back to the shell's last login: `prism tbot configure`
  on a tbot directory with no cluster recorded used to read that
  cluster's join secret. `runTctl` tees stderr for MFA prompts;
  `captureTctl` keeps stdout clean for the JSON prism parses.
- tctl also runs with `TELEPORT_CONFIG_FILE` set but empty (`tctlEnv`),
  unless the user set the variable, even empty. tctl reads it with
  `LookupEnv`, so empty means no config file at all, and it uses the tsh
  login (teleport#5483 added the variable for this; v16–v19 read it the
  same way). A config file with `auth_service` disabled would also work,
  but means writing one. Otherwise tctl reads
  `/etc/teleport.yaml` whenever it exists, and on a machine that also
  runs a Teleport agent that file is root-only, so every call failed
  ("failed to open file for Teleport configuration"): quota reads and
  `prism tbot label` on orion and hefestus, 2026-12-03.

**Why it matters more than it looks.** Without it, `prism tbot reset`
creates and deletes bots on whatever cluster the shell happens to be
on: step 4 succeeds there, the sidecar names the cluster prism meant,
and the only symptom is tbot failing to join at step 8 — after three
resources have been left behind somewhere nobody asked about. The
"obvious" alternative, telling people to switch logins first, gets
worse as soon as a team shares one centralised cluster.

`resolveProxy` therefore resolves in this order, and reports which one
it used so a command can say so:

1. `--proxy`, which bootstrap and reset save to the config, as
   `prism up --proxy` does,
2. **`config.Proxy`** — the authority,
3. the existing sidecar's proxy,
4. `tsh status`, only when nothing is configured at all (a first
   bootstrap).

The daemon's own record of its cluster follows the same rule
(`daemonProxy`, cmd/prism/daemon.go): `config.Proxy`, and only with none
configured an inherited `TELEPORT_PROXY`. It used to be the environment
first, so a shell still exporting another cluster's value — found on a
soak run, 2026-11-22 — labelled every usage record (and every beam
and recording link) with a cluster none of the traffic went
to.

So **moving clusters means `prism config set proxy <addr>` first**, then
bootstrap or reset, or passing either of them `--proxy`. Both save the
cluster they used, so the config always names the cluster the identity
lives on. A machine configured for one cluster never follows
a stray `tsh login` elsewhere, and `prism tbot reset`'s plan prints a
"this moves it from A to B" note when the target differs from the
sidecar's, because that is a migration rather than a repair.

`tshwrap.StatusJSON` answers "no usable login" with a zero `Status`
rather than an error, for a missing profile *and* an expired one
(`noUsableLogin` matches both, so prism's messages don't carry tsh's
wrapped stderr and ANSI codes). A zero `Status` is `IsExpired() == true`
but `LoggedIn() == false`, and callers need both: without `LoggedIn` a
machine that never logged in gets told its login "expired at
0001-01-01".

### Machine binding (internal/machineid, internal/tbot/machine.go)

prism's tbot identity is a bound keypair on disk, so a cloned Mac
inherits it along with a LaunchAgent that starts at login: two machines
renew one join state, which can lock the bot and break prism on the
*original* machine. A hostname proves nothing here — the clone answers
to the old name until renamed.

`SidecarConfig.MachineID` records `IOPlatformUUID` on macOS (hardware
derived; Migration Assistant does not carry it over) or
`/etc/machine-id` on Linux. **The Linux source is weaker**: a disk-image
clone copies it verbatim, and the hardware equivalent
(`/sys/class/dmi/id/product_uuid`) is root-only. Documented, not
papered over.

- `tbot.CheckMachine` refuses on a mismatch, **adopts** the current id
  when none is recorded (the upgrade path — so the protection only
  covers a clone whose *source* ran a recording prism at least once),
  and never blocks when this platform has no readable id.
- Enforced in the **daemon** (`runTbotDaemon`, before the Runtime is
  built) because that is the path a clone actually takes at login, and
  in `prism up` so an interactive user gets the message directly.
  Refusing is the whole intervention: neither one touches `storage/`.
- `prism tbot bootstrap` tells **cloned** and **renamed** apart, because
  they want opposite advice: only the same-machine rename suggests
  `tctl rm` for the old token/role/bot, and the clone path says to leave
  them alone, since on a clone the old host is alive and using them.
- **A rename is a `--token-name` the user passed** that differs from the
  sidecar's. The hostname default can't count: the sidecar doesn't say
  which hostname its names came from, so names chosen by hand (which
  reset's clone message tells people to use) read as an old hostname,
  and a plain bootstrap wiped that working identity. With a matching
  recorded id the names stay. With none recorded they may be a renamed
  clone's, so bootstrap stops and asks for `--token-name <old>` to keep
  them or new names to replace them.
- Flag defaults can't say what the user asked for, so bootstrap reads
  `fs.Visit` to decide whether an existing sidecar's names win.

### `prism status` reports, `prism doctor` explains

status offers no fixes, so anything it finds unhealthy — a stale
service definition, a dead daemon, a tbot health line or identity line
that doesn't start with "ok", a stale tbot TTL — ends the output with a
pointer at `prism doctor`. Keep that list in step with the lines status
actually prints; it is a string check on purpose, since those lines are
built for people rather than parsing.

### `prism status --json` is a contract

Other tools parse it to decide whether to start work, and run it before
every batch, so keep it cheap. Adding a field is fine. Removing one or
changing what it means bumps `schema`. Every key is printed on every
run (`null` when unknown), and `prism status` without the flag doesn't
change. 1.0 made a quota's `output_tokens` and `input_tokens`
nullable, for limits read without usage, and kept schema 1 by decision
(2026-12-05): only a script reading those two fields on a login without
`editor` would notice, and a bump would turn away callers checking for 1.

### `--help` must never act

`cmdDown`, `cmdInstall` and `cmdUninstall` take no flag set, so they
used to ignore their arguments entirely: `prism down --help` stopped
the daemon and `prism uninstall --help` removed the service. They now
guard on `wantsHelp` (cmd/prism/help.go) first. Commands that own a
`flag.FlagSet` get this from the flag package already.

### Verifying this without wrecking anything

`prism doctor` is safe to run anywhere: it changes nothing, locally or
in the cluster.

The whole loop has been run end to end against a live cluster — fresh
bootstrap, inference through the new bot, break the identity, doctor,
reset, inference again — **on the developer machine**, not in a beam. A
beam cannot do it: beams ship `tsh` and `tctl` but no `tbot`, and the
beam's own identity has no rights to manage bots. The recipe:

```bash
S=/tmp/e2e; mkdir -p $S/{home,cfg,tbot}
export TELEPORT_HOME=$HOME/.tsh                  # real tsh credentials
export TELEPORT_AUTH_SERVER=<proxy>:443          # tctl targets this cluster
export HOME=$S/home                              # isServiceManaged() -> false
export XDG_CONFIG_HOME=$S/cfg                    # isolated config + state
NAMES="--bot-name prism-bot-e2etest --role-name prism-bot-role-e2etest
       --token-name prism-bot-token-e2etest"

prism tbot bootstrap --dir $S/tbot --proxy <proxy>:443 $NAMES
tctl create -f $S/tbot/role.yaml   # and bot.yaml, token.yaml
prism tbot configure --dir $S/tbot
prism config set identity tbot && prism config set proxy <proxy>:443
prism up --port 17331 && prism doctor          # expect inference ok

prism down && rm $S/tbot/storage/id_bkp && prism up --port 17331
prism doctor                                   # expect tbot health FAIL
prism tbot reset --dry-run --dir $S/tbot $NAMES  # check no real name appears
prism tbot reset --yes --dir $S/tbot $NAMES      # expect 8/8 ok
```

Each piece of that is load-bearing:

- **`TELEPORT_HOME`** keeps tsh/tctl credentials reachable once `HOME`
  is scratched; **`TELEPORT_AUTH_SERVER`** is tctl's own env var for
  `--auth-server`, so prism's unmodified `tctl` calls reach a cluster
  that isn't the active `tsh` profile.
- **Scratched `HOME`** makes `isServiceManaged()` false, so step 7
  fork-execs a daemon instead of early-returning "already running"
  behind the real machine's LaunchAgent.
- **`--port 17331`** keeps it off the real router's 7331, and reset
  preserves it because the seeded session was on it.
- **Explicit throwaway names everywhere.** Reset derives names from the
  *hostname* by default, which on a developer machine is the real
  `prism-bot-<host>`: running it without these flags would delete and
  recreate the identity the machine is actually using. The `--dry-run`
  gate exists to catch exactly that.
- **`rm storage/id_bkp`** is the realistic break: the bound-keypair
  private key goes while `bkp_state` still claims the bot is bound, so
  the join fails with "could not lookup signer for public key" rather
  than silently re-joining. Deleting the issued identity instead
  (`key`, `tlscert`) is *not* a break — tbot just renews.

Clean up afterwards with `tctl bots rm` / `tctl rm token/…` /
`tctl rm role/…`, and `prism down` with the same scratch environment.

Two bugs came out of running it, both of which only a live run could
show: reset left `proxy` unset in the config it wrote (so the `prism up`
it triggers warned about a missing proxy), and step 8 probed before the
tunnel existed.

The clone protection is separately verified on a beam, which needs no
cluster rights: write a sidecar carrying a foreign `machine_id`, then
check that `prism up` refuses, that `prism __daemon` refuses with a
state file present (the path a cloned Mac actually takes at login),
that `storage/` is left alone, and that blanking the id makes the next
daemon start adopt this machine's.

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
[Reading the model list without a login](#reading-the-model-list-without-a-login).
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
nothing is probed twice. A failed probe (no answer, a 404, a 429, or a
5xx) leaves the model out with a warning rather than guessing — a wrong
guess would be remembered, and a rate limit, a server error, or a model
the cluster lists before the provider serves it says nothing about the
route. A fresh setup probes every listed OpenAI model, and all at once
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

## Cross-platform notes

`proc_unix.go` / `proc_windows.go` carry platform-specific bits (signal
handling, detach attrs). Windows has no SIGTERM — `prism down` uses
`p.Kill()`.

## Releasing

Releases are cut by pushing a lightweight `vX.Y.Z` tag; the GitHub Actions
workflow (`.github/workflows/release.yml`) runs the tests, builds the five
platform binaries and publishes the release. There is no version constant to
bump — `main.version` comes from `-ldflags`.

Every release gets a **public-facing changelog entry**, written for users
rather than paraphrased from commit subjects:

1. Add the version's section to the top of `CHANGELOG.md` (newest first,
   Added / Changed / Fixed, plus its compare link at the bottom). Describe
   user-visible impact and the symptom a fix cures; note when an entry
   supersedes an earlier one.
2. Tag and push, then set the GitHub release body to that section —
   `gh release edit vX.Y.Z --notes-file <file>`. Don't leave releases with
   only the auto-generated compare link.

   **Unwrap first.** `CHANGELOG.md` is hard-wrapped to ~80 columns to match
   the repo's other docs, but a release body is free text and those breaks
   read badly there. Pipe the section through `tools/unwrap-md.py`, which
   collapses each bullet or paragraph onto one line while leaving headings,
   list structure, fenced code blocks and indented sub-paragraphs alone.
   Release bodies must not be hard-wrapped.

   That script has its own tests — `python3 tools/unwrap_md_test.py`, also run
   by the release workflow. They cover the real `CHANGELOG.md` sections, so run
   them after changing the script: a subtle break there silently mangles a
   release body, which is how a paragraph following a bullet list once got
   swallowed into the last bullet.
   **Pre-releases** are tags with a suffix (`v1.0.0-beta.2`): the workflow
   marks them pre-release and never latest, uploading to a draft first
   because the repo's releases are immutable once published (v1.0.0-beta.1
   was published empty that way, and its tag can't be reused). Their CHANGELOG section is
   titled with the full tag, and in step 3 they update `prism-rc` only.
3. Update the homebrew-tap repo: `url`, `sha256` of
   `https://github.com/webvictim/prism/archive/refs/tags/vX.Y.Z.tar.gz`, and
   the `caveats` summary. Commit as `prism X.Y.Z: <summary>`.
   - **`Formula/prism-rc.rb` gets every release**, stable ones included,
     so it is never behind `prism`: it is the channel for anyone who
     doesn't mind the bleeding edge, and testers can stay on it. It
     `conflicts_with "prism"`, so trying it is `brew unlink prism && brew
     install webvictim/tap/prism-rc && prism down && prism up`, and going
     back is `brew uninstall prism-rc && brew link prism && prism down &&
     prism up`. The `down && up` is needed once per switch, because the
     service definition records `opt/prism-rc/bin/prism`; after that, a
     `brew upgrade` brings each new release and the daemon restarts into
     it by itself.
   - **`Formula/prism.rb` gets stable releases only.**
4. **Contributors are told which release has their change**, by the
   release workflow's `comment-prs` job (`tools/release-pr-comments.py`)
   once the release is published: every merged pull request in the
   release whose author isn't the owner or a bot gets a comment from
   `github-actions[bot]` naming the version and the `brew upgrade` that
   brings it. A pre-release counts from the previous tag, a stable release
   from the previous stable one, so a change that shipped in an rc is
   announced again when it reaches stable. A pull request with a comment
   already linking that release's page is skipped, so a re-run, or a
   comment posted by hand, gets no duplicate.
   Check the job's log after a release; `--dry-run` shows what it would
   post for any tag. The job is its own workflow (`release-comments.yml`),
   so it can be re-run without the release:
   `gh workflow run release-comments.yml -f tag=vX.Y.Z [-f dry_run=true]`.
   It runs the script from the workflow's commit, not the tag, so it works
   for releases older than the script. (Re-running Release itself fails:
   its release already exists, and published releases are immutable.)

## What not to do

- Don't bring back the old in-beam architecture (embedded binaries, a
  proxy running in the beam, beam-hosted tunnels). Beam *egress*
  (`internal/beam`, `internal/egress`) is the supported way prism uses beams:
  only the inference leaves through one, and the tunnels work without it.
- Don't hardcode model names, or per-model behaviour keyed off a name.
  Per-model quirks are learned from the gateway's error messages. The
  probe models are the single exception, with a config lever and the
  cluster's own list ahead of them; see
  [No hardcoded model names](#no-hardcoded-model-names).
- Don't reach for `golang.org/x/sys` for things stdlib `syscall` provides.
- Don't depend on `tsh` version-specific behaviour — use `--format=json`.
