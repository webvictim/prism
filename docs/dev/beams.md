# Beam egress

Recording local AI sessions in Teleport Beams by sending inference out through a beam.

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
  Codex via its provider's `http_headers`, percent-encoded outside
  printable ASCII (`egress.EncodeWorkspace`; read it with
  `egress.Workspace`), since Claude Code won't start on a header that
  isn't ASCII — and **stripped by the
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
  refusal until it's used or tsh gives up: Teleport's
  `SSOCallbackTimeout`, a fixed 180s after the link is printed
  (`tshwrap.SSOCallbackTimeout`). The message says the link lasts 3
  minutes; a request after that starts a new login with a new link. tsh mode's stopped tunnels share the
  same login for any `beam_mode` (`LoginLink`; see
  [daemon.md](daemon.md#tsh-mode-tunnels)). That is the whole flow in a VM: Lima
  forwards the guest's loopback port to the Mac, so opening the link there
  completes the login inside the VM (verified on Lima 2.3, Ubuntu,
  2026-11-22). `auto_login` (once `beam_auto_login`, still read) drops `--browser=none` instead and holds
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
  notify-send; none in a VM) per outage, and one per login while a beam is
  in use, within an hour of the login's expiry or of a beam's replacement
  after it (`warnLoginExpiry`). It says to run `prism login`, which has to
  renew a login that is still valid: `tsh login` alone only prints the
  status of one (`onLogin` in `tool/tsh/common/tsh.go`), so v1.2.2's
  warning led nowhere. So `cmdLogin` passes `--force`, which every tsh new
  enough for Beams has. Nothing else forces: every other login runs only
  when there is none.
- **A running beam outlives the login that started it.** Its forward is
  one open SSH connection, which [carries on past its
  certificate](testing.md#live-tests), so nothing stops it at the expiry:
  the beam runtime doesn't watch the identity (`WatchTshIdentity` false),
  unlike `tsh proxy app`, which would open a browser. v1.1.0 to v1.2.1
  stopped it too, and every open session got 502s until the user happened
  to log in. What does need a login is starting a beam and reconnecting a
  dropped forward (sleep, a change of network). `awaitForward` covers the
  second: `Acquire` checks the forward is up (`Connection.Up`), and if it
  isn't, waits up to `forwardWait` with a login, or refuses with the login
  link without one (`preferred` goes to the tunnels). Logging in brings the
  same beam back: `Prepare` waits out a logout, however long, checking
  every `loginPoll`. The manual beam in off mode refuses the same way,
  since its owner asked for everything to be recorded.
- The forward runs under the ordinary `tunnel.Service` supervisor, for its
  backoff. `--no-relogin` keeps a lapsed login from opening
  a browser from the daemon, and every beam call goes through
  `tshwrap.requireLogin` for the same reason. `Prepare` waits for the new
  beam's node to appear in `tsh ls --search=<uuid>`: right after `tsh beams
  add` it doesn't exist yet ("unable to locate node matching UUID-like
  target").
- Beams need the **user's** tsh login, even in tbot mode: the prism bot
  has no `beam` rules, can't gain the immutable bot field beams need (see
  [Live tests](testing.md#live-tests)), and the delegator should be the person. A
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
    true` is immutable (see [Live tests](testing.md#live-tests)), so reset and
    bootstrap would create it with the flag and `beam-user` beside
    prism's role, and every existing machine would need `prism tbot
    reset`. That needs v19 tctl and tbot.
  - **The daemon's identity output** (`tsh-identity/`) needs `allow_reissue:
    true`; the beam code then runs tsh with `TELEPORT_IDENTITY_FILE` set to
    it, instead of requiring a login. The login link, `auto_login`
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
