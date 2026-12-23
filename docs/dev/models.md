# Models

How prism learns what a cluster serves, the one place it names models itself, and what the gateway does with names it does not serve.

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
  services only (see [Health-based restart](daemon.md#health-based-restart)).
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
  (cmd/prism/doctor.go) recognises both as a `*modelRefusedError`. The
  wording is matched in one place, `proxyerr.RefusedModel`, which the
  circuit breaker uses too: newer clusters add "Use one of the allowed
  models instead: …", and with a copy each only the breaker coped. The
  live suite checks it against the real gateway every night.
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
