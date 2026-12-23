# Tenant token quotas

Reading and displaying a Beams tenant's LLM token quota.

## Tenant token quotas

Beams tenants cap tokens per LLM app. The counters are
`llm_endpoint_quota` resources, one per app (`anthropic`, `openai`), each
with active windows: `interval_name` (`daily`, `lifetime`, …),
`starts_at`/`ends_at` (absent for lifetime), and `input_tokens`/
`output_tokens` (protojson strings). An exhausted window makes the LLM
proxy answer **429** `tokens quota exceeded. Contact your Teleport
administrator` (core `lib/srv/app/llm/errors`). The proxy sets no quota
headers, so polling is the only option.

**A failed request costs its whole `max_tokens`.** The gateway reserves a
request's `max_tokens` from the output quota up front and keeps it when
the provider fails the request (core 72cd7bfdf03): a 400 for a field
Bedrock rejects, or a 529, charges as much as a full-length answer. So
any request prism lets through knowing the gateway will refuse it, on
the grounds that the client's retry fixes it, spends quota; see
[the gateway's message `output_config`](gateway.md#bedrock-scrubbing).
A client can bound the cost by sending a smaller `max_tokens`.

Everything prism does with the quota itself is display only:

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
  statusline` writes two `usage_limit` segments, seeds
  statusline's two required threshold fields in a new file, takes a
  `usage_source` of prism's own out of the file, and refuses to
  touch another. Only `--all-sessions` writes the source there (recorded
  as `statusline_all_sessions`), because an external source turns off
  statusline's claude.ai `five_hour`/`seven_day` fetching in every
  session on the machine. It is for someone whose plain `claude` goes
  through prism by a route prism doesn't start, such as a base URL in
  Claude Code's settings.
- **What sends a session through prism also sets its source**
  (`statusline_auto`, on by default; cmd/prism/statusline_auto.go):
  `prism claude` for the session it starts, and `prism env` as an export
  beside the base URL. `prism up` prints the same exports, but includes
  this one only when its stdout is captured, since typed at a terminal it
  points nothing at prism. It applies when Claude Code's user settings
  run statusline, as a `statusLine` command or the `statusline@ryanclark`
  plugin, **and its binary exists** (for the plugin, its `binary` option,
  `statusline` by default): the plugin draws nothing without one, and
  settings copied between machines can enable it alone. statusline runs
  only under Claude Code, so nothing else is wired. **The source never goes
  in the settings file**, which every Claude Code session on the machine
  reads: that would take claude.ai usage away from sessions prism didn't
  start. It goes in `STATUSLINE_USAGE_SOURCE` in that one Claude Code's
  environment. statusline reads it ahead of the file, and the native
  status line inherits it (verified 2026-11-23 on a pty). The file only
  gains the two segments, which render nothing without prism's source, and
  a divider that statusline drops when nothing follows it. Left alone: an
  inherited `STATUSLINE_USAGE_SOURCE` that isn't prism's (its own, from an
  outer `prism env`, is replaced), a file with someone else's
  `usage_source`, or invalid JSON. **prism's own source in the file is
  moved out of it**, with one line on stderr naming `--all-sessions`: up
  to v1.2.0 a plain `prism setup statusline` wrote it, which hid the
  claude.ai limits of every session not through prism. The move waits for
  a launch with a terminal, since it changes other sessions and has to be
  said, and never happens after `--all-sessions`. **A source that stays
  has a broken path repaired**: when it
  names a prism that no longer runs (`programPathStale`'s Breaks, the
  service definitions' rule), the launch points it at this prism
  (`repairPrismUsageSource`). statusline otherwise fails every call
  quietly and shows its last answer, marked (stale), for good: seen
  2026-12-04, a source naming a beta copied into `/usr/local/bin` that
  was removed for Homebrew's prism-rc. Any failure leaves the launch
  untouched. **Segments taken out by hand stay out**: `statusline-segments`
  in prism's config directory records that the file has this version's
  layout (`statuslineLayout`; raise it when the segments change, and each
  file gets the change once). **`settings.json.bak` is the user's file
  from before prism**: once the file has prism's parts in it, a write
  doesn't replace an earlier backup. `prism setup
  statusline --remove` sets `statusline_auto false` so the segments stay
  gone, and `prism setup statusline` clears it (each also clears
  `statusline_all_sessions`). **Plugin mode works the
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

## The circuit breaker

The gateway reserves a request's `max_tokens` from the output quota before
it calls the provider and keeps the reservation when the provider fails the
request (core 72cd7bfdf03): a 400 for a field Bedrock rejects, or a 529,
costs as much as a full-length answer. A client whose requests keep
failing, or that retries them, spends the tenant's day producing nothing.
On 2026-12-18 an unattended summary job spent 4.3M of a 5M daily quota in
ten minutes on one refused field (`messages.N.output_config`), at 16k a
request, and the user was locked out of inference until the reset.

`internal/breaker` is an `http.RoundTripper` over `egress.Switch`, so it
sees every upstream request by any route: the router, chatcompat and the
forward proxy, tunnel or beam. For each inference request (a POST under
`/v1/`) it keeps the body, and when the reply is a refusal it counts the
request at its `max_tokens` (`max_output_tokens`, `max_completion_tokens`;
4096 without one). When the refusals within 10 minutes (`breaker.Window`)
add up to `circuit_breaker_tokens` (500k by default, a tenth of a 5M day;
read live, `off` turns it off) it opens:

- every inference request is answered by prism with a 403 in the API's
  error shape, code `prism_breaker_open`, saying what happened, quoting
  the last refusal and naming `prism breaker reset`. A 403 rather than a
  5xx for the same reason as the login reply: Claude Code shows it at once
  instead of retrying it as "a server-side issue". GETs (`/v1/models`)
  still go through;
- the daemon logs `breaker: open: …` and sends a desktop notification;
- `/_prism/health` carries the reason in `X-Prism-Breaker`, which `prism
  status --json` reads from the request it already makes (it stays at
  one): `breaker.open` is true and the report is not ready, with the
  reason, so a script that checks before a batch stops there. `prism
  status` prints a `Breaker:` line and the doctor pointer; `prism doctor`
  fails the check with the fix and skips its live probe.

It stays open until `prism breaker reset` (`POST /_prism/breaker/reset`,
which needs `X-Prism-Control`, as the beam controls do, so a web page
can't send it) or a daemon restart. An upgrade restarts the daemon, and is
often the fix.

What counts is a reply of 400 or above, except:

- 401, 403 and 404, which never reach a model;
- 429, the quota's own refusal, made before anything is reserved;
- 499, the client went away;
- prism's own answers, whose message starts `prism:` (a beam refusal);
- `requested model "…" is not supported`, which Teleport answers before
  it reserves anything. Claude Code 2.1.356 defaults to a newer Opus than
  some clusters serve and asked for it four times in its first turn, at
  128k, which stopped inference for every session. Left alone, it moves
  to a model the cluster has.

It is still broader than what is known to be charged: an unattended client
repeating any failure is worth stopping. Claude Code's first request in a
forward-proxy session is refused once on purpose (`thread`,
[gateway.md](gateway.md)), at 32–64k, which is why the default leaves room
for several sessions starting together.