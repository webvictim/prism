# Changelog

All notable changes to prism, newest first. Dates are release dates.

Each version links to its full commit range. Upgrading generally means
`prism down && prism up` so the daemon picks up the new binary — entries
call out when more than that is needed.

## [v1.2.5] — 2026-12-22

**Claude Code 2.1.356 no longer stops all inference on a cluster without
Opus 5.6.**

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Fixed

- **The circuit breaker ignores requests for a model the cluster doesn't
  serve.** Claude Code 2.1.356 defaults to Opus 5.6, and asks several
  times before it settles for another model. prism counted each refusal
  as charged, so one launch could open the breaker and stop inference for
  every session until `prism breaker reset`. Those refusals are free: the
  gateway makes them before it reserves any quota. Claude Code now moves
  to a model the cluster has by itself.

  In forward-proxy mode Claude Code doesn't do that, and stops with
  "requested model … is not supported". Choose a model with `--model` or
  `/model`; `prism models` lists them.

## [v1.2.4] — 2026-12-22

**Fixes for commands that did damage nobody asked for, launches that
failed or hung, and tbot joining the wrong cluster.**

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Changed

- **Commands stop at an argument they don't understand**, and exit 2.
  `prism setup statusline remove` (no dashes) used to install the
  segments, and `prism up help` started prism. A script that passes an
  argument prism used to ignore will now fail. `prism status` still
  ignores them.
- **A tool killed by a signal exits as it does in a shell**, 143 for
  SIGTERM or 137 for SIGKILL, instead of 255.
- **`prism tbot bootstrap --proxy` for another cluster starts a new
  identity there**, removing the old one from that directory. Before, it
  kept the old cluster's join secret and could never join. The output
  gives the command to go back.
- **prism's tbot ignores `TELEPORT_PROXY`, `TELEPORT_AUTH_SERVER`,
  `TELEPORT_BOT_TOKEN` and `TBOT_CONFIG`.** Set in the shell that started
  prism, they could send tbot to a different cluster. Use prism's own
  config instead.

### Fixed

- **`prism tbot reset` no longer wipes a working identity when the
  cluster refuses a delete.** It stops before touching the local
  identity, says what state things are in and gives the command to run
  again.
- **`--help` never acts.** `prism config clear --help` deleted the
  config, and `prism config set proxy --help` saved `--help` as the
  proxy.
- **`prism doctor` suggests a reset only when one would help**, and keeps
  bot names you chose by hand.
- **`prism claude` starts in a directory with a non-ASCII path**, such as
  `~/проект`.
- **`prism pi` starts when `models.json` has a comment or trailing
  comma**, and keeps the `headers` and `modelOverrides` you set on
  prism's providers.
- **Kimi and GLM are no longer filed under the wrong API** when prism
  first sees them while logged out or with the circuit breaker open. To
  repair a wrong entry, run `prism setup pi --overwrite` or `prism setup
  opencode --overwrite`.
- **The backup of your settings from `prism setup statusline` stays your
  own file**, and segments you remove by hand stay removed. Any you
  removed before this version come back once more.
- **No more waiting on a dead network.** Launches, `prism status --json`
  and `prism down` could hang after sleep or behind a captive portal.
  Launches could also hang on a tool installed behind a wrapper script.
- **Ctrl-C reaches the tool once**, not twice, which made some tools quit
  without cleaning up.

## [v1.2.3] — 2026-12-22

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Fixed

- **`prism login` renews a login that hasn't expired yet.** v1.2.2 warns
  you up to an hour before your Teleport login expires and says to run
  `prism login`, but that left the expiry as it was, because `tsh login`
  does nothing while a login is still valid. It now always logs you in
  again, for up to 30 hours if your roles allow it. A script that runs
  `prism login` will open a browser login every time.

  Arguments for tsh still work on the login you have: add `--force` to
  renew it as well, as in `prism login -- --force --request-roles=editor`.

## [v1.2.2] — 2026-12-22

**Sessions recorded in a beam no longer break when your Teleport login
expires.** Since v1.1.0, every open session would start getting 502
errors at that moment, with no mention of the login, until you logged in
again or its beam ended.

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Changed

- **You're warned up to an hour before your login expires** whenever a
  beam is in use, with a desktop notification. Before, the warning came
  only if a beam was also about to be replaced.

### Fixed

- **Open sessions carry on after your login expires.** prism itself
  was closing their connections to the beam, which it didn't need to do.
- **A session that loses its beam connection while you're logged out**,
  after sleep or a change of network, now shows the login link instead
  of a 502. Once you log in, it goes back to the same beam within
  seconds. With `beam_mode preferred`, it carries on without the beam and
  warns you, as it does whenever a beam isn't available.
- **A beam connection that drops while you're logged in** no longer fails
  requests straight away. They wait up to 20 seconds for it to reconnect.

## [v1.2.1] — 2026-12-22

### Changed

- **`prism setup statusline` no longer hides your claude.ai limits.** It
  made prism the usage source for every Claude Code session on the
  machine, so sessions that don't go through prism showed the tenant's
  quota instead of your plan's 5-hour and 7-day limits. The quota now
  shows only in sessions through prism. If you ran the command with an
  earlier version, the next `prism claude` or `prism env` in a terminal
  fixes your settings and says so. If your plain `claude` always goes
  through prism, `prism setup statusline --all-sessions` puts the quota
  back in every session.
- **`prism env` sets up statusline too.** Claude Code started from a
  shell that ran `eval "$(prism env)"` shows the tenant's quota, as
  `prism claude` does. Nothing is exported unless
  [statusline](https://github.com/ryanclark/statusline) is Claude Code's
  status line and its binary is installed.

### Fixed

- **prism no longer sets up statusline where its binary is missing.**
  Claude Code settings copied from another machine can have statusline's
  plugin enabled without the program that draws it.

## [v1.2.0] — 2026-12-18

**A failing client can no longer spend the tenant's whole day.** The
gateway charges a request it refuses its full `max_tokens` against the
tenant's output quota, so requests that fail over and over can empty a
daily quota in minutes. prism now stops sending inference when that
happens, and fixes the refusal that set it off for Claude Code 2.1.352
and later.

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Added

- **A circuit breaker for the token quota.** When the requests the
  gateway refused within 10 minutes asked for 500k output tokens between
  them, prism stops sending inference and answers every request itself
  with the reason, quoting the gateway's last refusal. It stays that way
  until you fix the cause and run `prism breaker reset`, or the daemon
  restarts (an upgrade restarts it). While it's open, `prism status`
  shows a `Breaker:` line, `prism status --json` reports `breaker.open`
  and `ready: false` with the reason, `prism doctor` fails the check, and
  you get a desktop notification. A quota that's simply used up (`tokens
  quota exceeded`) and login problems don't count towards it. `prism
  config set circuit_breaker_tokens 1M` moves the limit; `off` turns it
  off. `prism breaker` shows where it stands.

### Fixed

- **Claude Code 2.1.352 and later no longer burn 16–64k output tokens of
  quota on every request.** They send the effort setting a second time,
  inside a system message, and the gateway refuses it
  ("messages.1.output_config: Extra inputs are not permitted"). Claude Code retried
  without it, so requests still worked, but each refusal was charged its
  whole `max_tokens`: one unattended job spent 4.3M of a 5M daily quota
  in ten minutes. prism now drops the field before it's sent, which is
  exactly what Claude Code's retry sends.

## [v1.1.1] — 2026-12-17

**`prism doctor` now says when an upgrade hasn't taken effect, and gives
one clear answer when you're logged out.**

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Added

- **`prism doctor` warns when the daemon is running a different
  version** from the prism you ran, typically after an upgrade the
  service hasn't restarted into yet, and says how to restart it now. A
  daemon older than 1.1.1 is reported as one that doesn't give its
  version.
- **`prism doctor` warns when both `prism` and `prism-rc` are installed
  from Homebrew.** Only one is linked, but `brew upgrade` still upgrades
  the other, so an upgrade can look applied while the prism you run is
  unchanged. The warning names which one runs and how to keep it or go
  back to stable.

### Changed

- **With no live Teleport login, `prism doctor` reports just that.** In
  tsh mode it no longer fails the daemon (its tunnels are stopped on
  purpose) or the beam on the same cause. It also skips the test request,
  which couldn't succeed and would have made the daemon start a login, in
  tsh mode or with `beam_mode required`. Run `prism login`, then `prism
  doctor` again.

## [v1.1.0] — 2026-12-17

**A lapsed Teleport login no longer opens your browser by surprise.** In
tsh mode, prism now stops its tunnels when your login expires, and your
agent tells you how to log back in. tbot users are unaffected.

Upgrade with `brew upgrade prism` (or `prism-rc`). A service installed
with `prism install` restarts into it by itself once idle; otherwise run
`prism down && prism up`.

### Added

- **`auto_login`**: with `prism config set auto_login true`, a request
  that needs a login opens your browser, waits for you to finish, and then
  goes through. It replaces `beam_auto_login`, which now covers the tsh
  tunnels as well as beams. The old name still works. Off by default.

### Changed

- **When your login expires, the agent shows a login link.** A request
  that arrives with no live login starts one login and gets back an error
  your agent shows: a link to open within 3 minutes, or `prism login` in
  a terminal. Every request gets the same link until the login is used.
  Once you've logged in, the tunnels come back by themselves and a retry
  goes through. Before, a request hit a tunnel left running on an expired
  login, and tsh opened a browser login itself.
- **The README is much shorter**, covering what a new user needs.

### Fixed

- **Two browser logins in a row, and a reply cut off mid-stream, when a
  login lapsed in tsh mode.** prism no longer runs tsh without a live
  login, runs one app login at a time, and doesn't restart a running
  tunnel when the login comes back.
- **A login link that had already expired.** The beam refusal's link was
  presented as valid for 10 minutes, but tsh gives up after 3. A retry
  after that now brings a new link, and `beam_auto_login` no longer
  stops tsh just before its own deadline.

## [v1.0.0] — 2026-12-08

**prism 1.0 can record your agent sessions in Teleport Beams, and it is
off until you switch it on.** Upgrading changes nothing about where your
inference goes. Policy asks for every pull request with AI-generated code
to link to a session recorded in Beams; with recording on you get one
without working in a beam.

Upgrade with `brew upgrade prism`. A service installed with `prism
install` restarts into it by itself once nothing is going through prism;
otherwise run `prism down && prism up`. On `prism-rc`, `brew upgrade`
brings it too: it is rc.4 plus the Pi fix below.

To record your sessions:

- **On the company's central Beams tenant:** `prism move <cluster>`
  moves this machine there and switches recording on. See [Moving to the
  central Beams
  tenant](https://github.com/webvictim/prism/blob/main/docs/moving-to-central.md).
- **On the cluster prism already uses:** `prism setup beams`.

Then open a pull request as usual and add the output of `prism beam link
--pr` to its description. The `prism-beams` skill, which prism installs
for Claude Code once recording is on, teaches your agents to do it for
you.

### Added

- **Recording in Beams** (`beam_mode`). Your agent, code and tools stay
  on this machine; only the LLM traffic goes out through a beam, so the
  session is recorded, summarised and classified as if it had run there.
  - Each agent session gets a beam of its own, started with its first
    request (about 15 seconds; `prism claude` and the other launchers
    start one ahead). It is ended, and summarised, after two hours
    unused, and work running past a beam's 11-hour life moves to a
    successor without a pause.
  - With recording on, a request no beam can be had for, usually because
    your Teleport login ran out, is refused rather than sent unrecorded.
    Your agent shows why, with a link that logs you back in.
  - `prism beam link --pr` prints the section for a PR description, and
    the `prism-beams` skill teaches your agents to add it themselves.
  - `prism beam status`, `end` and `test`, and `prism login`.
- **`prism setup beams`** switches recording on for the cluster prism
  already uses, after checking you can start a beam there.
- **`prism move <cluster>`** moves this machine to another cluster. It
  logs you in there, checks the cluster serves the LLM apps and, when
  your sessions will be recorded, that Beams work end to end with a test
  beam, then switches prism over and restarts it on the same port.
  Nothing changes if a check fails, and your old config is backed up.
  Moving to the company's central Beams tenant also switches recording
  on, as policy there requires; any other cluster keeps your recording
  settings. Either way prism ends on your own login, since a tbot
  identity belongs to the old cluster.

### Changed

- **`prism up` logs you in for 30 hours, not 12.** With no Teleport
  login, `prism up` (and a launcher bringing prism up) let `tsh app
  login` sign you in for tsh's default 12 hours. It now asks for 30, as
  `prism login` does (your roles may allow less).
- **A `config.json` that doesn't parse stops the daemon**, with the
  parse error in its log, rather than running as if it were empty. Under
  `prism install` the service retries every few seconds until the file
  is fixed; every prism command already warns about it.
- **`prism status --json`**: a quota's `output_tokens` and
  `input_tokens` can now be `null`, when the limits could be read but
  the usage couldn't. Scripts reading those two fields should allow for
  it.

### Fixed

- **Pi showed none of prism's models after its catalog refreshed.** Pi's
  model catalog changes without a Pi release, and it began carrying a
  value (`compat.supportsTemperature`) that Pi 1.8.0 refuses in
  models.json. prism copied it into the entries it writes, and Pi then
  rejected the whole file ("Invalid models.json schema"), `prism-*`
  providers included. prism now has the installed Pi check the file
  before writing it, leaves out whatever Pi refuses, and says what it
  left out. `prism pi` applies it at the next launch; otherwise run
  `prism setup pi`. Thanks to Maja Cieślak for the report (#39).
- **Pi on Claude models failed once a tool was enabled mid-session.**
  An extension that turns on a tool partway through a session made the
  next request fail with a 400 naming `tool_addition`. prism now turns
  that off for the Claude models it routes, and message threads too,
  which the gateway doesn't accept either. Thanks to Isaiah Becker-Mayer
  (#34).
- **In tsh mode, every request failed with a 403 `invalid session` after
  logging in to Teleport again**, until `tsh logout` and a new login.
  prism now renews the app certificate when your login comes back, and
  when the cluster answers `invalid session`, only ever with a live
  login, so it never opens a browser by itself. `prism doctor` explains
  that 403 when it sees it (#33).
- **statusline recovers when the prism it runs is gone.** When the prism
  binary `prism setup statusline` recorded was removed, statusline kept
  showing its last quota reading, marked `(stale)`, for good. The next
  `prism claude` now points it at the current prism.
- **A command started with no input no longer asks you questions.**
  prism took `/dev/null` for a terminal, so a prism run from a script or
  launchd could start an interactive `tsh login`.

Recording in Beams and `prism move` are supported on macOS and Linux.
They build for Windows, but haven't been tested there.

## [v1.0.0-rc.4] — 2026-12-07

**A release candidate for 1.0, on Homebrew as `prism-rc`.** On an
earlier rc, `brew upgrade` brings it, and a service installed with
`prism install` restarts into it by itself once nothing is going through
prism. To try it from v0.6.x, see
[v1.0.0-rc.1](https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.1),
which also describes everything new in 1.0.

Two fixes: Pi on Claude models after a tool is enabled mid-session, and
tsh mode after logging in to Teleport again.

### Fixed

- **Pi on Claude models failed once a tool was enabled mid-session.**
  An extension that turns on a tool partway through a session (with
  `pi.setActiveTools`) made the next request fail with a 400 naming
  `tool_addition`, because prism copied the setting from Pi's catalog
  that sends new tools that way, and the cluster's gateway doesn't
  accept it. prism now turns that off for Claude models it routes, and
  also turns off message threads, which the gateway doesn't accept
  either, so Pi lists new tools the ordinary way and sends the whole
  conversation. `prism pi` applies it at the next launch; otherwise run
  `prism setup pi`. Thanks to Isaiah Becker-Mayer (#34).
- **In tsh mode, every request failed with a 403 `invalid session` after
  logging in to Teleport again**, until `tsh logout` and a new login,
  while `prism doctor` reported the login fine. The tunnels kept
  presenting an app certificate whose session had ended. prism now
  renews it (`tsh app login`) when your login comes back after
  expiring, and when the cluster answers `invalid session` anyway, at
  most once a minute per app. It does this only while you have a live
  login, so it never opens a browser by itself. `prism doctor` now
  explains that 403 when it sees it. Restarting a tunnel that was
  stopped before it started listening no longer waits a minute first
  (#33).

## [v1.0.0-rc.3] — 2026-12-07

**A release candidate for 1.0, on Homebrew as `prism-rc`.** On an
earlier rc, `brew upgrade` brings it, and a service installed with
`prism install` restarts into it by itself once nothing is going through
prism. To try it from v0.6.x, see
[v1.0.0-rc.1](https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.1),
which also describes everything new in 1.0.

Mostly fixes from a review of the beam code: beams that could be left
running with nothing to end them, and a few ways a request could get
past `beam_mode required` unrecorded.

### Changed

- **`prism beam end` ends only this repository's beams**, plus the one
  `prism beam start` runs with recording off. In a repository with no
  beam it ends nothing, says how many other beams are running, and
  points at `prism beam end --all`. Before, it ended every beam there,
  so running it from the wrong directory ended every session's.
- **A `config.json` that doesn't parse stops the daemon**, with the
  parse error in its log. Before, the daemon ran as if recording were
  off, which with `beam_mode required` sent inference unrecorded. Under
  `prism install` the service retries every few seconds until the file
  is fixed; every prism command already warns about it.
- **A launch restarts the daemon only for a newer release.** A daemon
  from a later release, or from a source build, is left running.

### Fixed

- **Beams left running.** A beam replaced in its session's slot (two
  launches at once, a request during reattach, a standby claimed over a
  session's own beam) is now ended, not left to expire. After a restart
  with no network yet, the daemon keeps its beams' records and retries,
  instead of losing track of them. `prism beam end` also ends beams
  still waiting to be resumed, and `prism move` ends the old cluster's
  beams before switching.
- **Requests sent unrecorded in `beam_mode required`.** A request whose
  beam was ended while it started is refused rather than sent straight
  to the cluster.
- **The local repository path no longer reaches Anthropic.** In
  forward-proxy mode (`claude_forward_proxy_mode`), requests prism
  passes on to api.anthropic.com itself (every path but
  `/v1/messages`) no longer carry prism's `X-Prism-*` headers.
- **`help` never acts.** `prism beam end help` ended the repository's
  beams; `prism beam`, `login`, `setup` and `move` now print help for a
  bare `help`, as they already did for `--help`.
- **Pi thinking levels.** With a lapsed login, `prism setup pi` (or a
  launch) recorded a Kimi or GLM model as having no thinking levels, and
  never asked again. It now leaves the model to ask about next time.
- **Beam limits and idling.** At `beam_max`, prism ends one idle beam and
  stays within the cap. Time asleep counts towards a beam's two idle
  hours. The login-expiry warning comes once, not every 5 minutes, and a
  second session waits for a login already in progress instead of being
  refused.
- **`prism beam link --pr`** shows an expired beam as ended at its
  expiry, not "(in use)".
- **`prism beam test`** removes its beam when interrupted with Ctrl-C.
- **`prism setup beams`** no longer reinstalls a skill removed with
  `prism setup skill --remove`.
- **`prism status --json`**: since 1.0, a quota's `output_tokens` and
  `input_tokens` can be `null`, when the limits could be read but the
  usage couldn't. Scripts reading those two fields should allow for it.

Recording in Beams and `prism move` are supported on macOS and Linux.
They build for Windows, but haven't been tested there.

## [v1.0.0-rc.2] — 2026-12-04

**A release candidate for 1.0, on Homebrew as `prism-rc`.** On rc.1,
`brew upgrade` brings it, and a service installed with `prism install`
restarts into it by itself once nothing is going through prism. To try
it from v0.6.x, see
[v1.0.0-rc.1](https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.1),
which also describes everything new in 1.0.

### Fixed

- **`prism up` logs you in for 30 hours, not 12.** With no Teleport
  login, `prism up` (and `prism claude` or another launcher bringing
  prism up) let `tsh app login` sign you in, for tsh's default 12 hours.
  It now logs in the way `prism login` does, asking for 30 hours (your
  roles may allow less).
- **statusline recovers when the prism it runs is gone.** `prism setup
  statusline` records the path of the prism that ran it. When that binary
  was removed, for instance a beta copied into `/usr/local/bin` before
  switching to Homebrew's `prism-rc`, statusline kept showing its last
  quota reading, marked `(stale)`, for good. The next `prism claude` now
  points statusline at the current prism and says so. To fix it at once,
  run `prism setup statusline`.

## [v1.0.0-rc.1] — 2026-12-04

**A release candidate for 1.0, on Homebrew as `prism-rc`.** `brew upgrade
prism` stays on v0.6.3. To try it:

```bash
brew unlink prism && brew install webvictim/tap/prism-rc && prism down && prism up
```

From then on `brew upgrade` brings each new release, release candidates
and stable ones alike. To go back: `brew uninstall prism-rc && brew link
prism && prism down && prism up`.

**prism can now record your agent sessions in Teleport Beams, and it is
off until you switch it on.** Upgrading changes nothing about where your
inference goes. Policy asks for every pull request with AI-generated code
to link to a session recorded in Beams; with recording on you get one
without working in a beam.

- **On v0.6.x:** nothing changes until you run `prism setup beams` (this
  cluster) or `prism move` (to the company's central Beams tenant).
- **On a 1.0 beta with your `tsh login`:** recording was on without a
  setting, so the first prism command after upgrading saves `beam_mode
  required` for you and says so. Your sessions carry on being recorded.
- **On a 1.0 beta with tbot:** recording was off, and stays off. The
  reminder on every command is gone.

### Added

- **Recording in Beams** (`beam_mode`), from the 1.0 betas. Your agent,
  code and tools stay on this machine; only the LLM traffic goes out
  through a beam, so the session is recorded, summarised and classified as
  if it had run there.
  - Each agent session gets a beam of its own, started with its first
    request (about 15 seconds; `prism claude` and the other launchers start
    one ahead). It is ended, and summarised, after two hours unused, and
    work running past a beam's 11-hour life moves to a successor without a
    pause.
  - With recording on, a request no beam can be had for, usually because
    your Teleport login ran out, is refused rather than sent unrecorded.
    Your agent shows why, with a link that logs you back in.
  - `prism beam link --pr` prints the section for a PR description, and
    the `prism-beams` skill teaches your agents to add it themselves.
  - `prism beam status`, `end` and `test`, and `prism login`.
- **`prism setup beams`** switches recording on for the cluster prism
  already uses, after checking you can start a beam there.
- **`prism move <cluster>`** moves this machine to another cluster. It
  logs you in there, checks the cluster serves the LLM apps and, when your
  sessions will be recorded, that Beams work end to end with a test beam,
  then switches prism over and restarts it on the same port. Nothing
  changes if a check fails, and your old config is backed up. Moving to
  the company's central Beams tenant also switches recording on, as
  policy there requires; any other cluster keeps your recording settings.
  Either way prism ends on your own login, since a tbot identity belongs
  to the old cluster. See [Moving to the central Beams
  tenant](https://github.com/webvictim/prism/blob/main/docs/moving-to-central.md).

### Fixed

- **`prism beam end` followed at once by `prism down` removes the beams.**
  The removal happened in the background after the beam drained, and the
  daemon didn't wait for it, so the beam kept running, unsummarised, until
  it expired. Stopping now waits for it, and `prism down` finishes any
  removal the daemon couldn't.
- **A command started with no input no longer asks you questions.** prism
  took `/dev/null` for a terminal, so a prism run from a script or
  launchd could start an interactive `tsh login`.

## [v0.6.3] — 2026-12-03

Two fixes and a fresher quota, two of them from @kurktchiev (#21, #23).
Upgrade with `brew upgrade prism`; a service installed with `prism
install` restarts into it by itself once nothing is going through
prism, otherwise run `prism down && prism up`.

### Changed

- **The quota is read every 2 minutes, busy or idle.** The daemon read
  the tenant's quota every 2 minutes while this machine was sending
  traffic and every 30 minutes otherwise. The counts are tenant-wide,
  though, so other people move them while your machine sits idle, and
  two machines on one tenant could show 10.0% and 6.1% at the same
  moment. Every machine with a live `tsh login` now reads it every 2
  minutes. The busy rate had also slipped to every 3 minutes, which is
  fixed too. Thanks to @kurktchiev (#21).

### Fixed

- **Forward-proxy mode no longer loses the first bytes of a
  connection.** With `claude_forward_proxy_mode` on, a connection
  through prism's proxy could lose the bytes a client sent with, or
  just after, its CONNECT. On a passed-through connection (Remote
  Control, telemetry, MCP connectors) that corrupted the start of the
  stream; on api.anthropic.com it broke the TLS handshake, so a request
  failed now and then for no visible reason. Thanks to @kurktchiev
  (#23).
- **Cache reads are counted for chat/completions requests.** Usage
  records for `/v1/chat/completions`, whether prism translated the
  request to the Responses API or relayed it, left out the cached input
  tokens the gateway reported, so `prism usage` under-reported cache
  reads for clients such as MacWhisper. Found by prism's new integration
  tests, which run the real binary against a fake cluster on every pull
  request.

## [v1.0.0-beta.9] — 2026-12-03

**A pre-release, not on Homebrew.** `brew upgrade` installs v0.6.2. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from an earlier beta, the next idle
`prism claude` restarts the daemon for you. To go back, run Homebrew's
`prism down && prism up`.

### Changed

- **Everything in [v0.6.2](https://github.com/webvictim/prism/releases/tag/v0.6.2).**
  prism's tctl calls work on a machine that also runs a Teleport agent,
  which `prism tbot label` and the quota display need, and `prism doctor`
  reads the right logs when systemd runs prism.

## [v0.6.2] — 2026-12-03

Two fixes from @kurktchiev (#19). Upgrade with `brew upgrade prism`; a
service installed with `prism install` restarts into it by itself once
nothing is going through prism, otherwise run `prism down && prism up`.
If you run a Teleport agent on the same machine, this is the release
that makes `prism tbot label` from v0.6.1 work there.

### Fixed

- **prism's tctl calls work on a machine that also runs a Teleport
  agent.** tctl reads `/etc/teleport.yaml` whenever it exists, and an
  agent's copy is readable only by root, so every tctl call prism made
  failed with `failed to open file for Teleport configuration`: the quota
  in `prism usage`, the status line and `prism doctor`, `prism tbot
  label`, and the cluster steps of `prism tbot reset`. prism now tells
  tctl to read no config file, so it uses your `tsh login` for the
  cluster prism names, as intended. A `TELEPORT_CONFIG_FILE` you set
  yourself is left alone. Thanks to @kurktchiev (#19).
- **`prism doctor` reads the right logs under systemd.** There the daemon
  logs to the journal, so the newest file in prism's log directory can be
  months old, and doctor reported the tbot version and last tbot error
  from it. It now asks the running tbot for its version, and reads the
  journal for its errors and names it as the log. Thanks to @kurktchiev
  (#19).
## [v1.0.0-beta.8] — 2026-12-03

**A pre-release, not on Homebrew.** `brew upgrade` installs v0.6.1. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from an earlier beta, the next idle
`prism claude` restarts the daemon for you. To go back, run Homebrew's
`prism down && prism up`.

### Changed

- **Everything in [v0.6.1](https://github.com/webvictim/prism/releases/tag/v0.6.1).**
  Fixes from an audit of prism, and `prism tbot label`: on a machine set
  up for tbot, run it once so that a `prism tbot reset` on another machine
  with the same short hostname can't delete this one's bot; `prism doctor`
  reminds you until it's done. The router also refuses requests addressed
  to a name that isn't this machine's, so a web page can't use it, or
  start a beam billed to you; agents in Docker, OrbStack, Podman or a
  Lima VM still reach it by their usual host names, and
  `router_allowed_hosts` allows another.
- **The quota uses the cluster's input limit beside a configured output
  limit.** `quota_limits` replaces the output limit only. With v0.6.1's
  fix the input limit beside it is the assumed default; in this line,
  where the cluster's own limits are read, it's the cluster's when the
  cluster says, and marked assumed only when it doesn't.

## [v0.6.1] — 2026-12-03

Fixes from an audit of prism by @kurktchiev (#14 to #18), and one
command. Upgrade with `brew upgrade prism`. A service installed with
`prism install` on v0.6.0 restarts into it by itself once nothing is
going through prism; otherwise run `prism down && prism up`.

Two things to know:

- **On a machine set up for tbot, run `prism tbot label` once.** It
  protects this machine's bot from a `prism tbot reset` on another
  machine with the same short hostname. `prism doctor` suggests it until
  it's done.
- **The router now refuses requests addressed to a name that isn't
  this machine's**, so a web page can't use it. Every base URL prism
  writes is `127.0.0.1`, and agents in Docker, OrbStack, Podman or a Lima
  VM still reach it by their usual host names. If something you run gets
  a 403 naming its Host, `prism config set router_allowed_hosts <name>`
  allows it.

### Added

- **`prism tbot label`** labels an existing bot with the machine it was
  made for, so that `prism tbot reset` on another machine with the same
  short hostname refuses to delete it (below). It reads the bot from the
  cluster and writes it back with only the label added, so nothing set
  on the bot by hand is lost; `--dry-run` says what it would do. Verified
  against a live cluster: the bot was otherwise unchanged, and the
  running tbot carried on and rejoined after a restart.

### Fixed

- **`prism tbot bootstrap` asked you to re-apply `role.yaml` every
  time**, saying it had been updated to include OpenAI access even when
  nothing had changed, and with a `tctl create -f` that fails on a role
  that already exists. It now asks only when the role changed, and says
  `tctl create -f --force`.

- **Long numbers in a conversation reach the model as sent.** prism
  rewrites most Claude requests on their way to the gateway, and it
  rounded every number with more than about 16 digits as it did. An ID
  such as `1790000000000000123` in an earlier tool call reached the model
  as `1790000000000000000`, so the next call could name the wrong thing.
  The same happened to OpenAI requests that prism rewrites. prism now
  keeps the digits as they were.
- **`prism logs` shows the requests prism refuses in forward-proxy
  mode.** With `claude_forward_proxy_mode` on, a Claude request that
  prism answered itself, such as the 400 for structured output, left no
  line in the log. It now gets the same line as any other request, as it
  already did without forward-proxy mode.
- **A chat/completions client that hangs up is no longer logged as a
  gateway failure.** When a client gave up on a `/v1/chat/completions`
  request, prism logged `chatcompat: upstream error ... context canceled`
  and answered 502, which read as the gateway being down. It now logs
  `client canceled` and answers 499, as it already did on every other
  path.
- **`max_tokens` limits Kimi and GLM replies again.** These models
  ignore `max_tokens` on `/v1/chat/completions` and only honour
  `max_completion_tokens`, and prism no longer renamed it there, so a
  client asking for 16 tokens got 200. prism now sends it as
  `max_completion_tokens` when the client didn't send that too.
- **A web page can no longer use prism behind your back.** prism's
  router at 127.0.0.1:7331 needs no key, and it answered any request
  that reached it. A page in your browser could point its own domain at
  127.0.0.1 (DNS rebinding) and send requests through prism on your
  tenant's quota, reading the replies, and any page could send it a
  plain-text POST without asking first. The router now refuses, with a
  403 and a line in `prism logs`, a request addressed to a name other
  than `127.0.0.1`, `localhost`, `::1` or one of the names container and
  VM tools give the host (`host.docker.internal`, `host.orb.internal`,
  `host.containers.internal`, `host.lima.internal`), or sent by a web
  page from anywhere else. Every base URL prism writes uses `127.0.0.1`,
  so nothing you set up through prism changes, and an agent in a Docker,
  OrbStack or Podman container or a Lima VM still reaches prism by those
  names. If you reach the router some other way, such as by an address,
  `prism config set router_allowed_hosts 192.168.5.2,myvm.local` adds
  it; restart the daemon to apply.
- **Two prism commands started at once no longer start two tbots.**
  Without `prism install`, two `prism up` or `prism claude` started
  within a fraction of a second each started a daemon, and both daemons
  started tbot on the same identity. The second daemon then exited and
  left its tbot running. Two tbots renewing one identity get its join
  token locked, and prism stops working until `prism tbot reset`. The
  second `prism up` now waits for the first and uses its daemon, and a
  second daemon that starts anyway finds the router port taken and exits
  before it starts tbot.
- **tbot no longer outlives the daemon.** On shutdown the daemon exited
  without waiting for tbot to be stopped, so for a moment tbot could
  still be running after `prism down` returned. `prism tbot reset`
  deletes tbot's files right after that step. The daemon now exits only
  after its tbot, or its two `tsh` processes, have stopped.
- **`prism down` no longer stops a process that isn't prism.** After a
  reboot without `prism down`, the daemon's process id saved in prism's
  state could belong to another program. `prism up` and `prism claude`
  then said prism was already running, and `prism down` sent that
  program the signal to quit. prism now checks that the process is a
  prism daemon first, and `prism status`, `prism status --json` and
  `prism doctor` no longer report that program as the daemon.
- **An installed service no longer restarts forever after `prism
  down`.** `prism down` stops the daemon and keeps the service that
  `prism install` set up, so at the next login the service started a
  daemon with nothing to run. It failed, and systemd started it again
  every 5 seconds, launchd every 10, for as long as you were logged in.
  On macOS, `prism up` then said prism was already running, and `prism
  claude` crashed. The same crash could happen on Linux when prism's
  state file couldn't be read. That daemon now exits without an error,
  so it isn't restarted, and `prism up`, `prism claude` and the other
  launchers start prism as usual.
- **The daemon log is written again when prism runs inside tmux or a
  terminal started by systemd.** Without `prism install`, a daemon
  started from such a shell took it for the systemd service and wrote
  its log, without timestamps, to `crash.log`. `prism logs` and `prism
  doctor` then found no log. It now writes the usual dated daemon log
  unless it really is prism's service.
- **prism picks up a new `tsh login` even if one check failed first.**
  With the tsh identity, prism checks the login every few seconds once
  it has expired, and restarts its tunnels when you log in again. If
  one of those checks failed in between, prism missed the change and
  kept the tunnels on the expired login until `prism down && prism up`.
  It now compares each check with the last one that worked, so the
  tunnels restart.
- **`prism codex -- "<prompt>"` keeps prism's Codex settings.** prism
  put them after the `--`, where Codex reads everything as the prompt, so
  they ended up in the prompt and Codex ran without prism's provider. They
  now go before the `--`.
- **`prism claude` finds statusline at a path starting with `~/`.** A
  `statusLine` command such as `~/.cargo/bin/statusline` wasn't
  recognised, so the token quota never appeared in the status line. prism
  now expands the `~` the way Claude Code's shell does.
- **`model_discovery false` also stops `prism setup pi` and `prism setup
  opencode` using the cached model list.** When they couldn't ask the
  cluster, they fell back to the daemon's old copy, which with discovery
  off nothing keeps current. Now they don't use it, and launches already
  didn't.
- **A config file that is a symlink stays one.** When Pi's `models.json`
  or OpenCode's config was a link into a dotfiles repo (stow, chezmoi),
  `prism pi`, `prism opencode` and `prism setup` replaced the link with a
  plain file, cutting the tool off from the copy in the repo. prism now
  writes to the file the link points at. When that file can't be written,
  `prism pi` says so in one line and starts Pi, as `prism opencode`
  already did.
- **Two `prism claude` sessions started together both get the quota in
  statusline.** The first launch adds prism's segments to statusline's
  settings, and two at once wrote through the same temporary file: one
  failed with "rename … no such file or directory" and started without
  the quota. Each write now uses a temporary file of its own.
- **A second `--overwrite` keeps the first backup.** `prism setup pi
  --overwrite` and `prism setup opencode --overwrite` always backed the
  file up to `<file>.bak`. Run a second time, they replaced that backup
  with a copy of a file that had already lost your own providers, so
  nothing held them any more. When a `.bak` exists, the new backup now
  goes to `<file>.bak-<date>-<time>`, and prism prints which name it used.
- **`prism pi` keeps your own settings on Pi's `anthropic` and `openai`
  providers.** Each launch rewrote those two entries in `models.json`
  with only prism's copy of their models, so an `apiKey`, `headers` or
  anything else you had put there was gone after one launch, with no
  backup. prism now changes only `models` there, and removes a key only
  when it is prism's own `teleport`.
- **An edit saved while prism checks new models is kept.** The first time
  prism sees a new model it asks the gateway about it, which for a
  chat/completions-only model takes several requests. Anything saved to
  Pi's `models.json` or OpenCode's config in that time, by you or by another `prism pi` or `prism setup`, was overwritten.
  prism now reads the file again before writing, and if it changed, leaves
  it alone with a one-line note. The next run adds the new models.
- **`prism down` logs out of prism's own cluster.** With prism set to one
  cluster and your shell last logged in to another, `prism down` (and
  `prism tbot reset`, which runs it) logged out of the other cluster's
  `anthropic` and `openai` apps. It now names prism's cluster, as every
  other tsh call does.
- **`prism up --proxy` logs in to the cluster it names.** On a machine set
  to one cluster, `prism up --proxy <other>` saved the new cluster but
  still ran `tsh app login` against the old one, so the daemon started
  on the new cluster without its app logins. The login now goes to the
  cluster `--proxy` names.
- **`prism tbot bootstrap` and `prism tbot reset` save the cluster they
  use.** Following bootstrap's printed steps left prism's config with no
  proxy, so every `prism up` warned about it, the quota display stayed
  off, and tsh calls went to whichever cluster your shell last logged in
  to. `prism tbot reset --proxy <other>` rebuilt the identity on the
  other cluster but left the config on the old one. Both now save the
  cluster to the config, and reset's plan says so.
- **A plain `prism tbot bootstrap` keeps an identity with names of its
  own.** With names other than the hostname's, such as the ones `prism
  tbot reset` suggests for a copied machine, bootstrap took them for a
  changed hostname: it deleted the joined identity, dropped the join
  secret, switched to the hostname's names, and told you to remove the
  bot that was working. It now updates such an identity in place, and
  starts a new one only when you pass a different `--token-name`. If the
  directory records no machine id, so prism can't tell your own names
  from a copied machine's, bootstrap stops and asks you to pass
  `--token-name` either way.
- **`prism tbot configure` won't read a join secret from the wrong
  cluster.** On a tbot directory with no cluster recorded, it ran tctl
  without naming one, so tctl used whichever cluster your shell last
  logged in to, and prism saved that cluster's secret. prism now refuses
  to run tctl without a cluster to name.
- **`prism tbot reset` no longer deletes another machine's bot that has
  the same name.** prism names a machine's bot after the first part of
  its hostname, so `devbox.team-a` and `devbox.team-b`, or two VMs called
  `ubuntu`, both got `prism-bot-devbox` (or `prism-bot-ubuntu`). A reset
  on one deleted the bot, role and token the other was using, while
  saying no other machine was touched. Bots that bootstrap or reset
  create now carry a label made from a hash of the machine's id, and a
  reset refuses to go ahead when the bot belongs to another machine,
  telling you to pass names of your own. A machine whose own id can't
  be read is refused for any labelled bot. On a cluster that asks for
  MFA on admin actions, reading the bots asks for it too, `--dry-run`
  included. A bot made before this has no label, so a reset can't tell
  whose it is and goes ahead as before: **on a machine set up for tbot,
  run `prism tbot label` once** to label its existing bot. It changes
  nothing else about the bot, tbot carries on, and it needs a tsh login
  with rights to update bots, as `prism tbot reset` does. `prism doctor`
  suggests it until it's done. A bot already labelled, by a reset with
  this version, say, is just recorded; `prism tbot label --mark-done`
  records it without asking the cluster.
- **Setting `quota_limits` no longer hides the input limit.** The setting
  replaces the output limit, but prism also dropped the assumed input
  limit, which is usually the one OpenAI runs into. A daily window at 14M
  input and 0.5M output showed 40% with no setting and 10% after `prism
  config set quota_limits openai=5M`, the same output limit, and `prism
  doctor` stopped warning near the limit. The input limit now stays,
  marked `*` as assumed, since the setting only sets the output one.
- **The quota counts the end of last month east of UTC.** prism keeps
  usage in one file per month, named by the UTC month, but picked the
  files to read by the month in your time zone. Early on the 1st, ahead of
  UTC, it skipped the previous month's file, so a quota reading that had
  gone stale was topped up with almost nothing: 5 tokens shown where this
  machine had sent a million. prism now picks the files by UTC month.
- **`prism usage` counts from your midnight.** "Today" started at midnight
  UTC, which in California is 4 pm the day before, and `--week` covered
  seven days plus part of an eighth. Both now start at midnight in your
  time zone: today, and today plus the six days before it.
- **The status line answers fast when the quota reading is old.** Once the
  last reading was more than 35 minutes old, `prism usage --statusline`
  and `prism status --json` read and decoded every request this month,
  twice: 1.6 seconds with 200,000 requests in the month. They now pass
  over older requests without decoding them and read the month once,
  which took 70 ms on the same data.
- **`prism status --json` always prints `limit_source`.** For a quota
  window with no known limit, the key was left out, though `status --json`
  promises every key on every run. It is now `null`, like `output_limit`
  and `used_percent` beside it.
- **Settings from a newer prism survive an older one.** prism rewrote
  `config.json` with only the keys it knew, so with two versions on one
  machine, `prism config set identity tsh` from the older one removed a
  newer key such as `anthropic_max_effort`. prism now keeps the keys it
  doesn't know when it saves the config, so from this version on an
  older build leaves a newer one's settings alone. The file's keys are
  now in alphabetical order.
- **`prism usage --statusline` prints its error once.** A request it
  couldn't answer, such as one for protocol version 2, printed the same
  error line twice.
## [v1.0.0-beta.7] — 2026-12-02

**A pre-release, not on Homebrew.** `brew upgrade` installs v0.6.0. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from an earlier beta, the next idle
`prism claude` restarts the daemon for you. To go back, run Homebrew's
`prism down && prism up`.

### Changed

- **Everything in [v0.6.0](https://github.com/webvictim/prism/releases/tag/v0.6.0).** Claude runs at the effort
  the client asks for (`anthropic_max_effort` caps it), Kimi and GLM think
  in Pi, Pi lists only the models the cluster serves, and a service
  installed with `prism install` restarts into an upgrade by itself.
  Pi's own Claude models keep sending their session id, so each Pi
  session still gets a beam of its own.
- **The service's restart into an upgrade waits for beams too.** It waits
  until nothing is going through prism, and that now includes a request
  held while its beam starts and a reply streaming back through a beam.

## [v0.6.0] — 2026-12-02

Upgrade with `brew upgrade prism`, then `prism down && prism up` once.
From this version on, a daemon installed with `prism install` restarts
into an upgrade by itself (below). Two changes affect how much quota a
session uses: Claude now runs at the effort the client asks for, and Kimi
and GLM think in Pi; `anthropic_max_effort` caps the first.

### Added

- **Kimi and GLM think in Pi.** Pi's catalog doesn't describe them, so
  prism wrote their entries without thinking and Pi never asked them to
  think. The first time `prism setup pi` or `prism pi` adds such a
  chat/completions-only model, prism now asks the gateway which thinking
  levels work, one short request per level, and offers only those: `high`
  for both on 2026-11-29. Pi's default level (`medium`) then runs them at
  `high`, which is slower and uses more tokens than before; pick `off` to
  turn it off. That run takes about 10 seconds longer for the two of them.
  A normal run doesn't change entries already in `models.json`.
  `prism setup pi --overwrite` asks about the ones with no recorded
  answer, such as Kimi and GLM entries an earlier prism wrote, but it also
  replaces every provider that isn't prism's. To keep those, delete the
  two entries from `prism-openai-chat` and run `prism setup pi` again.
- **The service picks up an upgrade by itself.** A daemon installed with
  `prism install` kept running the old binary until `prism down &&
  prism up` or a reboot, so a fix you had installed didn't apply. It now
  checks every 30 seconds whether the prism binary its service starts has
  been replaced by one with different contents. Once the new file has
  stayed the same for two checks and runs `prism version`, the daemon
  has systemd restart it, or exits for launchd to start it again, about
  a minute after the upgrade. It waits until no request is going through
  prism, so a reply that is still streaming isn't cut off. `prism config
  set auto_restart false` turns it off, for choosing the moment yourself;
  the daemon then logs that the binary changed. A daemon that `prism up`
  started without a service only logs that the binary changed. **The
  upgrade to this version itself still needs `prism down && prism up`**:
  the daemon running now doesn't have the check yet.
- **`anthropic_max_effort` caps the effort Claude runs at.** With the
  thinking level now reaching Claude (below), a user who has set a high
  effort, such as `xhigh` in Claude Code, spends more output tokens,
  which is what a tenant's daily quota limits. `prism config set
  anthropic_max_effort medium` lowers any higher effort to `medium` for
  every client; `low`, `high`, `xhigh` and `max` work too. Unset by
  default, so nothing is capped. Restart the daemon after setting it.

### Changed

- **Pi lists only the models the cluster serves.** `prism setup pi` and
  `prism pi` copy Pi's own `anthropic` and `openai` catalogs into
  `models.json`, pointed at prism, and gave the copy prism's dummy key;
  `prism pi` also put dummy keys in Pi's environment. With a key, Pi
  lists every model in that provider's catalog, 59 across both with Pi
  1.7.0, and the cluster serves a handful of them; the rest fail with
  "requested model ... is not supported". The copy now has no key, and
  neither `prism pi` nor `prism exec pi` gives Pi one, so Pi lists the
  "via prism" models and any providers of your own. In a shell that gives
  Pi a key for a provider, such as OpenAI after `eval "$(prism env)"`,
  that provider's own models show up again and still go through prism.
  To always list them, run `prism config set pi_route_own_models true`.
  The next `prism setup pi` or `prism pi` rewrites the copy without the
  key. Because Pi refreshes these catalogs on its own only when it has a
  key for them, `prism pi` now runs `pi update --models` with prism's
  keys at most once a day, unless Pi runs offline. It runs in the
  background beside Pi, so the launch doesn't wait for it, and its output
  goes to a log in prism's config directory; a refresh that failed is
  reported once, at a later launch, and the next try waits a day. If
  Pi's default model is one of its own Anthropic or OpenAI models, as
  it would be after using prism's earlier routing, Pi now starts on
  another model without saying so, which can be a local model of your
  own; `prism pi` says when that happens, and which "via prism" model
  to pick instead. Naming one of Pi's own models on the command line
  (`--model openai/…`, `--provider`, or a `--models` entry) gives that
  launch prism's key for the provider, in its environment only, so it
  still works. With no catalog yet, `prism setup pi` now says to start
  `prism pi` once, since a plain `pi update --models` fetches nothing
  without a key.
- **The thinking level reaches Claude.** prism stripped `thinking` and
  `output_config` from every `/v1/messages` request, because the gateway
  once rejected them, so Claude always ran at its default: Pi's thinking
  levels and Claude Code's effort setting did nothing, and Pi showed no
  thinking for Claude models. The gateway now accepts both for models
  that take adaptive thinking, and prism passes them on minus the parts
  it still rejects (display `updates`, `output_config.task_budget`) and
  any `thinking` other than adaptive. Things that change:
  - Claude Code's effort setting now applies. Unset, Claude Code asks
    for `medium` on claude-opus-5-5 and `high` on claude-sonnet-5
    (Claude Code 2.1.334), so a default session is unlikely to cost more
    than before. A session where you've chosen `xhigh` or `max`
    (`effortLevel` in Claude Code's settings, `/effort`, or `--effort`)
    now runs at it, taking longer and using more of the tenant's quota;
    `anthropic_max_effort` (above) caps it. A mid-conversation effort
    change in Claude Code still doesn't apply: the gateway rejects
    `output_config` inside a message.
  - A non-streaming request whose `max_tokens` prism caps at 8192 loses
    an effort above `medium`, since thinking shares that cap with the
    answer.
  - Claude models that take a thinking budget (type `enabled`) instead of
    adaptive thinking still run at their default; prism drops that form.
  - `thinking: {"type": "disabled"}` is still dropped, so the model's
    default applies as before: claude-opus-5-5 answers it with a 400.

  To bring the old stripping back if the gateway starts rejecting these,
  add `thinking,output_config` to `anthropic_strip_fields` (`prism config
  set` replaces the list, so include any entries already there) and
  restart the daemon.

### Fixed

- **An app nobody has used since its quota reset no longer vanishes from
  the quota displays.** The cluster keeps reporting such an app's old
  window until something uses it again, and prism dropped any window that
  had ended, so `prism usage`, `prism status --json` and statusline showed
  nothing for it — openai, say, the morning after a day of Claude only. It
  now shows as the current day's or week's window, from zero.
- **`prism pi --agent-dir X` sets Pi up in X.** prism wrote `models.json`
  to `PI_CODING_AGENT_DIR` or `~/.pi/agent` while Pi used X, so Pi
  started without prism's models and the catalog refresh went to the
  other directory. A quoted bare `~`, as the flag or
  in `PI_CODING_AGENT_DIR`, now means the home directory, as it does for
  Pi, instead of a directory named `~` in the current one.
- **A Pi `models.json` that starts with a byte-order mark is read.** Pi
  skips the mark; prism didn't, so `prism pi` and `prism setup pi`
  stopped with a parse error.
- **Forward-proxy mode starts a Claude Code session a round trip
  sooner.** With `claude_forward_proxy_mode` on, Claude Code believes it
  is talking to api.anthropic.com and adds a top-level `data_flow` to its
  first request, which the gateway rejects ("Extra inputs are not
  permitted"). Claude Code retried without it, so every session's first
  reply waited on an extra 400. prism now strips it. The `thread` field
  the same request carries keeps its 400, since that is what turns off
  Claude Code's server-side threads, which the gateway doesn't keep. The
  `tool_addition` content block it carries still gets its 400 too,
  because Claude Code's retry rewrites the conversation rather than
  dropping the block, so stripping it wouldn't send what the retry
  sends. Router mode is unchanged.
- **`openai/gpt-6-luna` is the chat model again in Pi.** Pi 1.7.0's
  catalog lists `gpt-6-luna` twice, as a chat model and as a classifier,
  and `prism setup pi` / `prism pi` copied both into `models.json`,
  where the classifier replaced the chat model: Pi showed it with a 922K
  context, no thinking, and an API the gateway doesn't serve. prism now
  copies only chat models from Pi's catalog, and the next `prism setup
  pi` or `prism pi` rewrites the entry.
- **A rate-limited setup no longer files a model under the wrong API.**
  The first time prism sees an OpenAI model it asks the gateway which API
  serves it, and it took a rate limit (429) or a server error as a yes
  for Responses. Setup asked about every new model at once, so it was
  easily rate limited, and a chat/completions-only model such as GLM then
  landed in `prism-openai`, where every request to it fails. prism now
  asks two at a time and retries a rate limit once; a model still without
  an answer is left out with a warning and asked about on the next run. This
  applies to `prism setup opencode` and `prism opencode` too. A model
  already filed wrongly stays where it is: delete its entry from
  `prism-openai` in Pi's `models.json` or OpenCode's config and run the
  setup again.
- **A model the provider doesn't serve yet is left out, not filed under
  Responses.** The cluster can list a model before its provider has it,
  and the probe then gets a 404 ("The model ... does not exist"), which
  prism also took as a yes for Responses. A chat/completions-only model
  listed early would have stayed on the wrong API after it went live.
  prism now leaves it out with a warning and asks again on the next run.

## [v1.0.0-beta.6] — 2026-11-26

**A pre-release, not on Homebrew.** `brew upgrade` stays on v0.5.0. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from beta.3, beta.4 or beta.5, the next
idle `prism claude` restarts the daemon for you. To go back, run Homebrew's
`prism down && prism up`.

### Changed

- **Each Pi session gets a beam of its own on Claude models too.** Pi sends
  no session id on Anthropic requests unless asked, so its sessions in a
  repository shared one beam. `prism setup pi` and `prism pi` now turn on
  `compat.sendSessionAffinityHeaders` for the Anthropic models they route
  through prism, Pi's own and the "via prism" ones, so Pi sends its session
  id and a resumed session goes back to its beam. A model where you set it
  to `false` in `models.json` keeps your choice. Thanks to @ibeckermayer
  (#6). prism reads that header to pick a beam on Anthropic requests only,
  so another client sending it with a value that changes per request
  can't start a beam for every request.

### Fixed

- **An app nobody has used since its quota reset no longer vanishes from
  the quota displays.** The cluster keeps reporting such an app's old
  window until something uses it again, and prism dropped any window that
  had ended, so `prism usage`, `prism status --json` and statusline showed
  nothing for it — openai, say, the morning after a day of Claude only. It
  now shows as the current day's or week's window, from zero.

## [v1.0.0-beta.5] — 2026-11-25

**A pre-release, not on Homebrew.** `brew upgrade` stays on v0.5.0. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from beta.3 or beta.4, the next idle
`prism claude` restarts the daemon for you. To go back, run Homebrew's
`prism down && prism up`.

### Changed

- **statusline separates the Claude and OpenAI limits with a divider.**
  Without colour (a stale reading) they used to run together. Existing
  setups gain it at the next `prism claude`.
- **`prism login expired` appears once, on the account segment**, after
  the beam or cluster name (`fresh-beans • prism login expired`), instead
  of as `(tsh login expired)` on both limits beside their `(stale)`. It
  names `prism login`, the command that fixes it. It shows even with
  `statusline_beam false`, which now blanks the segment rather than
  removing it, so the segment stays in statusline's settings whatever the
  setting says.

### Fixed

- **`prism config set statusline_beam false` takes effect at once.** It
  used to remove statusline's account segment only at the next `prism
  claude`, so sessions already running showed the cluster's name in its
  place until then. Every session now follows within a minute, at its
  next refresh.
- **Pi 1.5.0 sessions each get a beam of their own again.** That Pi spells
  its session header `session_id`, which prism didn't recognise, so all its
  sessions in a repository shared one beam. A session keeps its beam when Pi
  is upgraded to the newer spelling. Thanks to @ibeckermayer (#5).

## [v1.0.0-beta.4] — 2026-11-23

**A pre-release, not on Homebrew.** `brew upgrade` stays on v0.5.0. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). Coming from beta.3, the next idle `prism claude`
restarts the daemon for you. To go back, run Homebrew's `prism down &&
prism up`.

### Added

- **statusline shows the beam recording your session.** If Claude Code's
  status line is [statusline](https://github.com/ryanclark/statusline),
  `prism claude` now adds the session's beam beside the tenant's quota:
  `beam: quiet-otter`, `beam: starting…` while it comes up, or `beam: none
  yet` before the first request. A session that isn't recorded says so,
  as `unrecorded`, or `unrecorded (--no-beam)` for a `prism --no-beam`
  launch, so it's hard to miss. It is the session's own beam, including
  one it shares when `beam_max` is reached, and it catches up within a
  minute when a beam starts or is replaced. It appears in statusline's
  `account` segment, which the first `prism claude` adds in front of the
  quota segments.
- **`statusline_beam`** chooses what that segment shows: `true` (the
  default) the beam, `cluster` the cluster's name as before, `false`
  nothing, with the segment taken out of statusline's settings and kept
  out.

## [v1.0.0-beta.3] — 2026-11-23

**A pre-release, not on Homebrew.** `brew upgrade` stays on v0.5.0. To try
it, download your platform's binary from this release with `curl -L`, make
it executable, and run that copy's `prism down && prism up` (it takes over
the background service). To go back, run Homebrew's `prism down && prism
up`.

**prism now records every agent session in Teleport Beams, and sends
inference only that way.** Policy asks for every pull
request with AI-generated code to link to a session recorded in Beams;
with this release you get one without working in a beam. How to upgrade:

- **If prism uses your `tsh login`** (the default): after `brew upgrade
  prism`, run `prism down && prism up` once. That's all: from then on,
  upgrades restart the daemon themselves when it's idle, and the launchers
  install the agent skill.
- **If prism uses tbot**: nothing changes until you switch, and prism
  reminds you each time you run it. Switch with `prism setup beams` (the
  same command works on any machine). It adds your own Teleport login
  alongside tbot, checks you can use Beams, and turns recording on, without
  a restart.

### Added

- **Every agent session's inference goes out through a Teleport beam**, so
  the session is recorded, summarised and classified in Beams as if it
  had run there. Your agent, code and tools stay on this machine; only the
  LLM traffic passes through the beam.
  - Each session gets a beam of its own: three Claude Code tabs make three
    recordings. A subagent shares its parent's beam.
  - The beam starts with the session's first request (about 15 seconds).
    `prism claude` and the other launchers start it before the agent
    opens, so you don't wait.
  - A beam is ended, and summarised, after two hours unused. Work running
    past a beam's 11-hour life moves to a successor without a pause.
  - At most 10 beams run at once (`beam_max`). At that limit, a session
    shares a beam with another session from the same repository.
- **No beam, no inference.** When a beam can't be started, usually because
  your Teleport login has run out, prism refuses the request instead of
  sending it unrecorded. Your agent shows why, with a link that logs you
  back in, and the next request carries on. The link works from a VM too:
  Lima forwards it to your Mac's browser.
- **`prism login`**: `tsh login` to prism's cluster, for as long as your
  roles allow. The launchers run it for you when your login has lapsed.
- **`prism beam link --pr`** prints a section for the PR description,
  listing the beams that carried this repository's work. The `prism-beams`
  skill teaches Claude Code, Codex, OpenCode and Pi to add it when they
  open a pull request. The launchers keep it installed and current; `prism
  setup skill --remove` removes it for good.
- **Upgrades apply themselves.** A launcher that finds the daemon older
  than itself and carrying no requests restarts it, on the same port, so
  `brew upgrade` is the whole upgrade. (Not the first time: a daemon from
  v0.5 or earlier can't say whether it's busy, so that one still needs
  `prism down && prism up`.)
- **`prism beam status`, `prism beam end` and `prism beam test`**:
  - `status` lists the beams running and your login;
  - `end` ends this repository's beams now, so their summaries come
    sooner;
  - `test` starts a beam of its own, proves inference works through it,
    and removes it.
- **`prism status` and `prism doctor` report recording**, and say how to
  fix it when it isn't happening.
- **Desktop notifications** when inference pauses for a login, or about to:
  shortly before your login runs out ahead of a beam's replacement.
- **Settings for power users**, all applied without a restart:
  - `beam_scope repo`: one beam per repository instead of per session;
  - `beam_max`: how many beams may run at once;
  - `beam_roles`: delegate only these roles to each beam (`beam-user` is
    enough for inference);
  - `beam_auto_login`: for an identity provider that signs you in without
    a prompt. The daemon logs you in itself and holds the request
    meanwhile;
  - `beam_mode off`: inference that needn't be recorded.

### Fixed

- **Claude Code's startup check no longer goes to the gateway.** Its
  `HEAD /api/hello` is answered by prism, exactly as the gateway would
  answer it. Sent through a beam, it marked every recording "Recording
  incomplete".

## [v0.5.0] — 2026-11-23

### Added

- **Works with [statusline](https://github.com/ryanclark/statusline)**
  (`brew install ryanclark/tap/statusline`). If Claude Code's status line
  is statusline, as its `statusLine` command or its plugin, `prism claude`
  now shows the tenant's token quota there with no setup:
  `Claude 3% 2h41m  OpenAI 3% 2h41m`. Only sessions started with
  `prism claude` get it, so your other Claude Code sessions keep their
  claude.ai usage. The first launch adds two segments to
  `~/.statusline/settings.json` (backed up to `.bak`). They stay blank in
  other sessions. `prism setup statusline` makes prism the usage source
  in every session instead.

  **If it says `(tsh login expired)` and `(stale)`, run `tsh login`
  again.** The quota is read with your login, and without it statusline
  shows prism's last reading plus this machine's usage since, marked `≈`.

  **To undo it**, run `prism setup statusline --remove`. That takes
  prism's segments (and its usage source, if `prism setup statusline`
  added one) back out of `~/.statusline/settings.json`, and turns off
  `statusline_auto` so the next `prism claude` doesn't put them back.
  To keep the segments but stop `prism claude` from touching statusline,
  run `prism config set statusline_auto false` instead.
- **The tenant's token quota in `prism usage`, `prism status`,
  `prism status --json` and `prism doctor`.** Beams tenants cap tokens
  per LLM app, daily or for the tenant's lifetime, and refuse requests
  once a cap is reached. Nothing showed how close you were. prism now
  reads the counters with your tsh login (never starting a sign-in) and
  shows usage against the limit, with a percentage, the reset time and
  this machine's share. Where the counters can't be read (an expired
  login, say), it estimates, marked `≈`: the last reading plus this
  machine's usage since, or this machine's alone once that window resets.
  `prism usage --refresh` reads them now.
  `prism config set quota_limits anthropic=5M,openai=5M` overrides the
  assumed limits. A request refused for quota is logged with
  `quota=exhausted`.

  This works on tbot machines too. prism's tbot identity can't read the
  counters, so the daemon reads them with your tsh login when you have a
  live one, and otherwise `prism usage` says why it can't.

### Fixed

- **Usage records name the configured cluster.** A shell still exporting
  another cluster's `TELEPORT_PROXY` when the daemon started labelled every
  usage record with that cluster. The configured `proxy` now wins.

## [v0.4.1] — 2026-11-15

### Fixed

- **An empty model list now says why.** With Teleport's managed
  client-tools updates on, an installed tsh can run an older version —
  the one recorded at your last `tsh login` — and a tsh before 18.8.3
  lists the cluster's apps without their models. `prism models` used to
  answer "No LLM apps visible"; it now names the tsh that ran, the one
  you installed, and the fix (usually `tsh login` again). `prism doctor`
  has a `tsh version` line that checks the same thing, which until now it
  passed over silently while model discovery found nothing.
- **`prism claude -p` from a script shows Claude Code's own errors.** On
  a machine whose managed settings pin Anthropic sign-ins, prism printed
  a note about running Claude Code as a platform client ahead of
  everything else on stderr, so a caller that keeps the first line of a
  failure saw the note and not the error. The note is now printed only
  when stderr is a terminal, by `prism claude` and `prism env` alike.

## [v0.4.0] — 2026-11-06

### Added

- **`prism setup opencode` and `prism setup pi` add every model your
  cluster serves**, as entries named "<model> via prism" — the same list
  `prism models` shows, under providers of prism's own (`prism-anthropic`,
  `prism-openai`, `prism-openai-chat`), so the tools' built-in providers
  are left alone. Running it again only adds new models and keeps the
  base URL in step with the router port; entries you've edited stay as
  you left them. `--overwrite` replaces every provider in the file with
  prism's only, after saving a `.bak` copy. `prism opencode` and
  `prism pi` add any new models each time they start.

### Changed

- **`prism pi config` is now `prism setup pi`.** The old name hid Pi's
  own `pi config` command, and anything after `prism pi` should be Pi's.
  `prism pi config` still works for now, with a notice; in a future
  release it will open Pi's own command instead. Until then that is
  `prism exec pi config`.

### Fixed

- **OpenCode works through prism again.** OpenCode 2 ignores
  `ANTHROPIC_BASE_URL` and `OPENAI_BASE_URL`, so `prism opencode` sent
  requests straight to Anthropic and OpenAI with prism's placeholder key
  and failed with `invalid x-api-key` or `Incorrect API key provided:
  teleport`. prism now writes its models into OpenCode's config file,
  editing it in place so your comments and other settings are kept.

- **Kimi and GLM work in agents.** Tool calls to a model served only on
  `/v1/chat/completions` used to be refused by prism's chat/completions
  shim. They are now sent on as they are, so those models can run tools
  in OpenCode and Pi.

- **Pi's GPT models work through prism.** Pi sent the thinking level in a
  form the gateway rejects ("The 'configuration_update' item type is not
  supported with this model"). prism's Pi entries now have Pi send it
  the ordinary way, so the level you pick still applies.

## [v0.3.0] — 2026-11-04

### Added

- **`prism models` shows which models your cluster serves**, for both
  apps, along with the model `prism test` would send to each and why it
  picked that one. `--json` is for scripts, and `--cached` shows the
  daemon's copy of the list and how old it is, without asking the
  cluster. Reading the list needs tsh 18.8.3 or newer.

- **`prism codex` offers only models the cluster serves.** Codex's
  `/model` picker used to list models the gateway refuses with a 400.
  prism now gives Codex the part of its own model list the `openai` app
  actually serves. If that can't be worked out (no model list yet, an
  older tsh, Codex not answering), prism prints one line and Codex
  starts with its usual list, so this never stops a launch.
  `prism config set model_discovery false` turns it off. Thanks to Tener
  for the original feature (#3).

- **The daemon keeps a copy of the cluster's model list**, so nothing
  waits on the cluster when a tool starts. It is refreshed shortly
  after the daemon starts and then hourly, and a laptop waking from
  sleep catches up straight away rather than an hour later. On a tbot
  machine the list is read with tbot's own identity, so no `tsh login`
  is needed. That identity is a separate file in the tbot directory,
  valid for 20 minutes at a time, so a copied file stops working almost
  at once. `prism down && prism up` after upgrading starts it.

- **`PRISM_QUIET=1` keeps prism off stdout**, for programs that parse a
  tool's stdout, such as one driving
  `claude -p --output-format stream-json`. `prism up` skips its `export`
  lines, and the `tsh app login` and `pi update --models` that prism
  runs before a launch don't read stdin and write to stderr instead.

- **`prism status --json`** prints one JSON object saying whether prism
  is ready and, if not, why and what to run. It always exits 0 and is
  cheap enough to run before every job.

- **`PRISM_CLAUDE_BIN`, `PRISM_CODEX_BIN`, `PRISM_OPENCODE_BIN` and
  `PRISM_PI_BIN`** run a tool from an absolute path instead of the one
  on `PATH`, with the same setup. `prism env` checks the same `claude`
  when deciding Claude Code's credential. A bad path stops the launch
  with an error instead of falling back to `PATH`.

  Thanks to Ryan Clark for these three (#4).

### Changed

- **`prism claude` and `prism env` no longer print a model-swap warning
  at startup.** Since `prism env` runs in every new shell, the same
  swaps were repeated in every terminal for a day. The request log's
  `[!]` marker and the "Substituted by gateway" section of `prism usage`
  still show them.

- **Test requests take their model from the cluster's list.** With no
  flag or config key set, `prism test`, `prism doctor` and
  `prism tbot reset` use a model the cluster says it serves, preferring
  the built-in defaults when they're on the list. This supersedes
  v0.2.2's note that the OpenAI test requests send no model: they now
  default to `gpt-6-luna`.

- **tbot is restarted only when one of the two tunnels is down.**
  prism used to watch tbot's overall health, which also counts the new
  model-list identity, so a problem with that alone would have dropped
  both tunnels.

### Fixed

- **`prism test` passes on a gateway with no default model.** The
  OpenAI test requests sent no model, which such a gateway refuses with
  `requested model "" is not supported`, so `prism test` failed out of
  the box on a working setup.

## [v0.2.2] — 2026-11-03

### Added

- **`prism tbot reset` now fixes a locked bot.** When Teleport sees a
  bound-keypair identity renewed out of order, it assumes a stolen
  certificate and locks the bot's join token:

  ```
  Bot joins via the token "prism-bot-token-<host>" have been locked due to
  a certificate generation mismatch …, possibly indicating a stolen certificate.
  ```

  That lock targets the token's *name*, and a reset recreates the token
  under the same name, so until now a reset couldn't get past it and
  failed at its last step. Reset now removes that lock as part of the
  rebuild, and the plan it prints says so. A lock someone placed by
  hand is never removed: the reset stops before changing anything and
  names it.

  Nothing has to have been copied for this to happen. A renewal whose
  reply is lost while a laptop sleeps is enough, as is a second tbot left
  running on the same identity (see Fixed).

- **`prism doctor` reports your tbot's version against the cluster's.**
  A new `tbot version` line fails when tbot is older than the cluster
  accepts, and warns when it's a newer major version than the cluster,
  or when the tbot actually running differs from the one installed —
  `brew upgrade teleport` doesn't touch a tbot that's already running.

- **Kimi K2.5, GLM 5 and the GPT models all work from
  `/v1/chat/completions` at once.** Some models exist only on the Chat
  Completions API and others only on the Responses API, so no setting of
  `openai_chat_completions_shim` could reach both. prism now learns from
  the gateway's own error which API each model is served on, remembers
  it, and sends the model there. The setting still chooses where a model
  is tried first.

- **`prism config set anthropic_test_model <id>` and
  `openai_test_model <id>`** choose the model `prism test`,
  `prism doctor` and `prism tbot reset` use for their test requests, so
  a gateway that stops serving the default needs a config change rather
  than a new prism. `prism test` also takes `--anthropic-model` and
  `--openai-model`, and `prism doctor` takes `--model`.

### Changed

- **The test requests name `claude-sonnet-5` by default**, instead of
  sending no model and letting the gateway pick. Gateways without a
  default model refuse that outright, and Claude Sonnet 5 is served both
  before and after the latest Beams model update. The OpenAI test
  requests still send no model unless `openai_test_model` names one.

- **A model the gateway won't serve is a warning in `prism doctor`, not
  a failure**, and no longer fails the last step of `prism tbot reset`.
  Either way the request reached the gateway, so nothing on your machine
  is broken. Both say which config key to set. Other errors, like the
  provider refusing access, still fail.

### Fixed

- **A tbot left behind by a crashed daemon can no longer get your bot
  locked.** On macOS and Linux, a daemon that died uncleanly left its
  tbot running, and that tbot kept renewing alongside the next daemon's
  until Teleport locked the token. prism now stops any tbot still running
  on its own config before starting a new one, giving it time to finish
  a renewal first. If that tbot belongs to a prism daemon that's still
  running, the new daemon refuses to start instead. This replaces the
  old advice to `pkill -x tbot`.

- **`prism test`, `prism doctor` and `prism tbot reset` work on a
  gateway with no default model.** All three used to fail with
  `requested model "" is not supported`: doctor reported a failure and
  exited non-zero on a machine with nothing wrong, and reset waited 90
  seconds on an answer that could never change, then reported a
  successful reset as failed.

- **No more false "Substituted by gateway [!]" for OpenAI models.** The
  gateway answers `gpt-6-luna` as `openai.gpt-6-luna` (and `glm-5` as
  `zai.glm-5`), which prism counted as a model swap in the request log,
  `prism usage` and the `prism claude` warning. A vendor prefix is no
  longer a swap, and records already in your usage log stop counting.

## [v0.2.1] — 2026-11-03

### Changed

- **prism now tells Teleport which cluster it means, every time.** `tsh`
  and `tctl` act on whichever profile your shell last logged into, which
  is not necessarily the cluster prism is configured for. prism passes
  `--proxy` to tsh and `--auth-server` to tctl on every call, so nothing
  depends on your current login context and you never have to change it
  to run a prism command.

  This mattered most in `prism tbot reset`: logged into another cluster,
  it would have created this machine's bot, role and token there, and
  the only symptom would have been tbot failing to join at the last step
  — after leaving three resources behind on a cluster nobody asked
  about. It now acts on prism's own cluster and says which one, and its
  preflight check asks whether you have a live login *to that cluster*,
  naming the exact `tsh login --proxy=…` to run if not.

- **prism's configured proxy is the authority for which cluster a
  machine belongs to.** `prism tbot bootstrap` and `prism tbot reset`
  resolve the cluster from `--proxy`, then `prism config`, then the
  machine's current tbot config, and only consult your tsh login when
  nothing is configured at all. So a machine set up for one cluster
  never quietly follows a `tsh login` somewhere else, and **moving to a
  different cluster means `prism config set proxy <host:port>` first**,
  then `prism tbot reset`. Reset's plan says when it is moving a machine
  between clusters rather than repairing one, and leaves the old
  cluster's resources alone.

### Fixed

- **"Not logged in" no longer reads as "expired at 0001-01-01".** An
  expired or missing Teleport login now produces a plain sentence naming
  the cluster and the command to fix it, in `prism doctor`,
  `prism status` and `prism tbot reset`, instead of tsh's raw error text
  (complete with terminal colour codes) or a zero timestamp.

## [v0.2.0] — 2026-11-03

### Added

- **`prism doctor` checks everything and tells you what is wrong.** One
  read-only report covering the service definition, the daemon and its
  router, the identity (tsh login, or the whole tbot chain: directory,
  machine binding, bot name, join secret, proxy reachability, tbot's own
  live/ready state, stray tbot processes) and finally a real request
  through the router to see whether inference actually works. Every line
  carries its own fix, the last line is the verdict, and the exit code is
  non-zero when something failed, so it can be scripted.

  When a tbot health check fails it also quotes the last error tbot
  wrote to the log, which is the only place the actual reason lives —
  tbot's own status endpoint just says "initializing" — so a report
  says "could not lookup signer for public key …" rather than leaving
  you to guess.

  It is written to be pasted to whoever is helping you: it names the
  version, platform, cluster and failure, and never prints your
  registration secret or anything from a request. `--no-request` skips
  the live request.

  `prism status` now ends with a pointer to it whenever something it
  shows isn't healthy.

- **`prism tbot reset` rebuilds a machine's Machine ID identity from
  scratch.** For when tbot is broken and the answer is "start again":
  stop prism, delete this machine's bot, role and token from the
  cluster, clear the local tbot state, create all of it again, restart
  prism, and send one request through it to prove the result works —
  eight steps, each reported as it happens.

  Everything is scoped to this machine's hostname and derived from it,
  never from whatever the local config happens to name, so it cannot
  touch another machine's bot. It prints the plan and asks before
  changing anything (`--dry-run` to see the plan, `--yes` to skip the
  prompt), checks up front that `tctl`, `tbot` and a live `tsh login`
  are there rather than failing halfway, and leaves per-session MFA
  prompts answerable. It brings prism back up on the port it was using,
  and waits for the tunnel before declaring success — tbot joins a few
  seconds after the router starts listening.

- **prism notices when its tbot identity was copied from another
  machine.** A Mac cloned with Migration Assistant inherits prism's tbot
  directory — a Teleport bound keypair issued to the original machine —
  and a LaunchAgent that starts prism at login. Two machines renewing one
  bound keypair can lock the bot and break prism on the original machine,
  and nothing used to notice. prism now records which machine an identity
  was issued to and refuses to start tbot on another one, pointing at
  `prism tbot reset`.

  The binding is recorded the first time a machine runs this version, so
  a clone is only recognised if the machine it was cloned *from* had run
  it at least once. On Linux the check is weaker than on macOS: it reads
  `/etc/machine-id`, which a disk-image clone copies verbatim.

### Fixed

- **`--help` no longer acts on the commands that change things.**
  `prism down --help` stopped the daemon, and `prism uninstall --help`
  removed the system service and told you afterwards. Both now print
  help, as does `prism install --help`.

- **`prism tbot bootstrap` no longer tells a cloned machine to delete the
  original's cluster resources.** It printed `tctl rm` for the old token,
  role and bot whenever the local names didn't match the hostname — right
  after a rename, wrong after a clone, where the other machine is still
  alive and using them. It now tells the two apart and only suggests
  removal for a machine that was renamed.

- **The system service no longer breaks when prism is upgraded.**
  `prism install` recorded the fully resolved path to the prism binary,
  which under Homebrew means a version-pinned one
  (`…/Cellar/prism/0.1.21/bin/prism`). The next `brew upgrade` deleted
  that directory and left the service pointing into it: systemd retried
  it every five seconds and reported `status=203/EXEC` until it hit the
  start limit, launchd simply never spawned the job. Either way prism
  looked installed and wasn't, with no hint as to why.

  Service definitions now record a path that survives an upgrade —
  Homebrew's `opt` symlink, or whichever bin directory holds prism — and
  prism repairs an installed definition that has gone stale rather than
  waiting to be reinstalled:

  - `prism up` rewrites the unit or plist before starting the service,
    clears the systemd start limit a crash loop leaves behind, and
    reloads the plist launchd was holding.
  - `prism up` also repairs a definition mid-session when the recorded
    path is already gone or names a version an upgrade will remove,
    even if the daemon it describes is running fine, since nothing else
    notices before the next login.
  - `prism status` reports a stale definition before anything else, and
    `prism install` rewrites one on demand.

  Definitions written by earlier versions carry the versioned path and
  are rewritten the first time any of those commands runs — on macOS as
  well as Linux, where the breakage is the same but quieter.

  Upgrading from a broken state needs nothing but `prism up`.

## [v0.1.28] — 2026-10-30

### Added

- **prism now tells you when the cluster gateway served a different model
  than you asked for.** The Teleport LLM app only serves the models its
  cluster is configured for. Ask for anything else and it quietly
  substitutes the cluster's fallback: the request succeeds, nothing in the
  response mentions it, and your client goes on reporting the model it asked
  for — Claude Code also costs the call at that model's list price. Claude
  Code's own default, `claude-opus-5-5`, is absent from some clusters'
  lists, so a stock install can spend all day labelling (and pricing)
  `claude-sonnet-5` replies as Opus 5.5.

  prism is the only place the requested and served names exist side by side,
  so it flags the mismatch in three places:

  - the request log, where a substituted call gains `requested=` and a `[!]`:

    ```
    POST /v1/messages 200 req=747024B resp=2073B requested=claude-opus-5-5 model=claude-sonnet-5 [!] in=2 out=89 cache_read=18807 cache_write=209741 2.721s
    ```

  - `prism usage`, which grows a section counting requests per pair:

    ```
    Substituted by gateway  [!]                        Requests
    ────────────────────────────────────────────────────────────
    claude-opus-5-5 → claude-sonnet-5                      1204
    openai.gpt-6-astra → openai.gpt-5.6-luna                 37
    ```

  - `prism claude` and `prism env`, which print one line at launch when it
    happened in the last 24 hours.

  `model=` still carries the model that actually answered, exactly as before,
  so anything parsing that field is unaffected and an honoured request's log
  line is unchanged. Records in `prism usage --json` gain a
  `requested_model` field, present only when a substitution happened.

  prism deliberately does **not** repoint your client at the served model.
  That would mean prism picking models on your behalf, and replacing a silent
  substitution with a different silent remap is not a fix. To learn what your
  cluster actually serves, ask for a model and read `model` back out of the
  reply — a name that returns unchanged is served, anything else is the
  fallback.

  The `[!]` marker and the `requested=` field come from the daemon, so they
  start appearing after `prism down && prism up`. The `prism usage` section
  and the launch-time line work as soon as the new binary is in place.

## [v0.1.27] — 2026-10-29

### Fixed

- **`prism claude` works on a managed machine that pins Anthropic
  sign-ins, with no login at all.** A machine whose managed settings require
  sign-ins to belong to one organization (`forceLoginOrgUUID`) or use one
  method (`forceLoginMethod`) rejects every Anthropic credential Claude Code
  is given, and the dummy gateway token prism supplies is one of them, so
  Claude Code refused to start:

  ```
  This machine's managed settings require a first-party login: they pin
  Anthropic sign-ins to your organization (forceLoginOrgUUID), and this
  session is configured with a bearer token from ANTHROPIC_AUTH_TOKEN,
  which cannot be checked against that policy (requests go through
  127.0.0.1:7331, per ANTHROPIC_BASE_URL).
  ```

  Simply dropping the token is no better — Claude Code then stops at `Not
  logged in · Please run /login` under the same policy. What a pin polices is
  *first-party* sign-in, so prism now stops being a first-party client there:
  it reads the same managed-settings files Claude Code reads and, on a pinned
  machine, runs Claude Code as a third-party platform client pointed at the
  local router with no Anthropic credential at all — the shape a Teleport beam
  uses against the very same cluster gateway. **No sign-in, nothing to
  configure**; upgrading is the whole fix.

  On the wire nothing changes (`POST /v1/messages`, model in the body), so
  scrubbing, usage capture and the request log behave as before.
  `claude auth status` reports `"authMethod": "third_party"`. Remote Control
  stays unavailable on such a machine, since it needs the first-party session
  the pin forbids.

  Managed settings that say nothing about sign-ins change nothing: the gateway
  token added in v0.1.25 is what lets prism work with no Anthropic account,
  and it stays. New `prism config set claude_auth platform` asks for the
  third-party provider outright, for a pin that reaches Claude Code by a route
  prism doesn't read (a `policyHelper`, or the Windows registry).

## [v0.1.26] — 2026-10-28

### Fixed

- **`prism codex` points Codex at prism again.** Codex doesn't honour
  `OPENAI_BASE_URL`, so every session went to OpenAI directly with the dummy
  key prism hands out. On 0.165 that surfaced as
  `Incorrect API key provided: teleport … url:
  wss://api.openai.com/v1/responses`, retried five times and then repeated
  over HTTPS against the same host; on older versions the same thing happened
  with a quieter error. `prism codex` now registers a provider pointing at the
  local router on Codex's own command line, so there is nothing to configure —
  upgrading is the whole fix. Verified against Codex 0.145, 0.155, 0.164 and
  0.165.

  WebSockets are explicitly disabled on that provider. Codex 0.165's built-in
  `openai` provider opens one to `wss://api.openai.com/v1/responses`, which no
  base URL redirects, and prism's router speaks plain HTTP. Overriding the
  built-in provider isn't possible either: Codex only accepts `base_url`,
  `auth` and `http_headers` there, and `base_url` alone doesn't move the
  WebSocket endpoint.

  prism's overrides are passed before your arguments, and Codex lets the
  last value for a key win, so `prism codex exec -c model_provider=openai`
  still reaches the real API if that's what you want.

  `prism env` can't express a provider definition, so a bare `codex` — or
  `prism exec codex` — needs the same block in `~/.codex/config.toml`. The
  [README](https://github.com/webvictim/prism#daily-use) has it, along with
  a note on the one `prism codex doctor` row that fails harmlessly (Codex
  probes `GET /models`, which the Teleport gateway doesn't serve).

## [v0.1.25] — 2026-10-16

### Fixed

- **`prism claude` no longer demands a Claude subscription.** On a machine
  that had never run Claude Code — or one whose claude.ai login had lapsed,
  been downgraded or cancelled — every session stopped at
  `Not logged in · Please run /login`, even though prism needs no Anthropic
  credential at all: the Teleport LLM app authenticates to the provider
  cluster-side and prism strips whatever the client sends. Claude Code simply
  refuses to send a request until it believes it holds a credential of its
  own. `prism claude` (and `prism env`) now supply a dummy gateway token,
  `ANTHROPIC_AUTH_TOKEN=teleport`, discarded on the way out exactly like
  `OPENAI_API_KEY`. Installing prism and running the setup steps is now the
  whole story; nothing to configure, and upgrading is the entire fix for an
  affected machine.

  A working claude.ai login in forward-proxy mode is left untouched, since
  Remote Control needs a genuinely signed-in session: prism asks
  `claude auth status --json` and only injects the token when the answer is
  "no usable login". That report is Claude Code's cached view, so it can't
  tell a dead account from a live one — if a stale login still looks usable,
  `prism config set claude_auth token` forces the token. `claude_auth login`
  does the opposite and never injects.

  It is deliberately a token and not `ANTHROPIC_API_KEY`: Claude Code treats
  an environment API key as untrusted and raises a *"Detected a custom API
  key … use this API key?"* step whose pre-selected answer is **No**, which
  drops the user into the browser login flow — the very thing this fixes.

### Added

- **`prism config set claude_auth auto|token|login`** — overrides which
  credential `prism claude` hands Claude Code. See
  [Claude Code authentication](README.md#claude-code-authentication-no-subscription-needed).

## [v0.1.24] — 2026-10-01

### Fixed

- **Canceled requests no longer look like gateway outages in the log.** A
  client that drops its own request — Claude Code abandoning a stale or
  speculative call, which it does routinely — was reported as
  `router: anthropic upstream error: ... context canceled` and answered
  with a 502, exactly as if the cluster gateway had failed. This sent
  people hunting for tunnel problems that weren't there; one report
  pinned it on Claude Code's Stop hook, which turned out to have no
  network path to prism at all. Cancels now log a distinct
  `client canceled` line and answer 499, while genuine upstream failures
  (including gateway timeouts) still log as upstream errors and still
  return 502. Thanks to Boris Kurktchiev for finding and fixing the
  router half of this.

  Worth knowing if you grep the daemon log or parse it: these requests
  now carry `499` where they used to carry `502`.

## [v0.1.23] — 2026-09-28

### Fixed

- **Auto mode no longer refuses every command in newer Claude Code builds.**
  Tool calls were being denied with `The server-side auto mode classifier gave
  no verdict for Bash: the request that produced this action did not ask for
  one`. Newer Claude Code asks the API to run auto mode's safety check
  server-side, and the gateway never answers. In forward-proxy mode Claude
  Code believes it's talking to Anthropic directly, so it had nothing to fall
  back on. `prism claude` (and `prism env`) now set
  `CLAUDE_CODE_AUTO_MODE_SERVER=0`, which makes Claude Code run the check
  locally, as older builds did. If you've set that variable yourself, your
  value is kept.

## [v0.1.22] — 2026-09-28

### Fixed

- **Claude Code works again after its latest update.** Every request was
  failing with `API Error: 400 the inference provider rejected the request as
  invalid ... tool type 'advisor_20260301' is not supported for this model`.
  Claude Code now offers an "advisor" server tool that the Bedrock-backed
  gateway doesn't support. prism removes that tool from requests, along with
  any `tool_choice` that selects it. Every other tool is forwarded as before.
  Claude Code's advisor feature isn't available through prism, but it never
  worked through the gateway anyway.

### Added

- **Stopgap config for the next client update that breaks.** When Claude
  Code, Codex or Pi starts sending a field or tool the gateway rejects, you
  can now drop it yourself instead of waiting for a prism release. That
  matters on machines where prism is the only way to reach a model. The
  gateway's 400 message usually names what to add:

  ```bash
  prism config set anthropic_strip_fields some_field,another_field
  prism config set anthropic_strip_tool_types some_tool_
  prism config set openai_strip_fields some_field
  prism config set openai_strip_tool_types some_tool_
  prism down && prism up        # lists are read when the daemon starts
  ```

  Fields are top-level request body keys. Tool types are prefixes, so
  `advisor_` matches every dated version of that tool. Each list adds to
  prism's built-in handling and can't switch any of it off. Use
  `prism config unset <key>` to clear one. The Anthropic lists apply to
  `/v1/messages`, in normal and forward-proxy mode. The OpenAI lists apply to
  `/v1/responses` and `/v1/chat/completions`. They're empty by default, and
  OpenAI requests are forwarded unchanged until you set one.

## [v0.1.21] — 2026-09-18

### Added

- **`prism pi [args...]`** now does the whole Pi setup, like `prism claude`
  and `prism opencode` do for their tools. It starts prism if needed, supplies
  dummy credentials, rewrites Pi's Anthropic and OpenAI model entries for the
  current router port, and then launches Pi with every argument passed through.
  A fresh Pi install is bootstrapped with `pi update --models`, so there is no
  longer a separate `prism pi config && prism exec pi` first-run ritual.
  `prism pi config` keeps its existing setup-only meaning for scripts and
  narrowed model lists; use `prism exec pi config` for Pi's own unrelated
  package-configuration screen.
- **`prism opencode`**, alongside `prism claude` and `prism codex`. OpenCode
  already worked through `prism exec opencode`, but only on machines that had
  already stored an Anthropic credential: OpenCode offers a provider's models
  only when one of the environment variables named in its catalog is set, and
  prism deliberately clears `ANTHROPIC_API_KEY`. The new command sets it to a
  dummy value — the router strips it before forwarding, exactly as it already
  did for `OPENAI_API_KEY` — so the Anthropic models show up on a fresh
  install. `prism exec opencode` gets the same treatment. Note that a
  `provider.anthropic.options.baseURL` in your own OpenCode config still wins
  over the environment, and would bypass prism entirely.

### Fixed

- **Pi's Anthropic models no longer fail with `fallbacks: Extra inputs are not
  permitted`.** Newer Pi catalogs mark refusal-fallback models, which makes Pi
  send Anthropic's server-side `fallbacks` field. The Bedrock-backed gateway
  does not support that beta, so prism now strips the field with the other
  unsupported top-level Messages fields.
- Pi setup now honors `PI_CODING_AGENT_DIR`. Both `prism pi` and
  `prism pi config` write to the same custom agent directory Pi reads, rather
  than always modifying `~/.pi/agent`.
- **`prism pi config` no longer deletes unrelated custom providers.** It used
  to rewrite `models.json` with only the Anthropic and OpenAI entries, so a
  local provider such as llama-swap disappeared and Pi printed `No models
  match pattern` for its configured default. The command now replaces only
  the providers it manages and preserves the rest of the file.
- `prism pi config` is listed in `prism help`. It has worked since v0.1.12 but
  never appeared in the usage text, so the only way to find it was the README.
  The help text and the dispatch table are now checked against each other, in
  both directions, so a command can't ship unlisted and the help can't outlive
  a rename.

## [v0.1.20] — 2026-09-10

### Fixed

- **Clients that omit the `/v1` prefix were half-invisible and, worse,
  unscrubbed.** Prism hands out `ANTHROPIC_BASE_URL` without a `/v1` suffix
  because the official Anthropic SDKs append `/v1/messages` themselves. The
  Vercel AI SDK appends only `/messages`, and the gateway accepts both — so
  those requests worked while silently skipping every behaviour prism gates on
  the `/v1` prefix: path dispatch, request logging, usage accounting and
  Bedrock scrubbing. In practice an OpenCode session through
  `prism exec opencode` proxied fine, logged nothing, contributed nothing to
  `prism usage`, and sent unscrubbed bodies to a Bedrock-backed gateway — so
  `thinking`, `metadata` and oversized non-streaming `max_tokens` reached
  upstream unmodified, which is exactly the class of request that comes back
  as an unexplained "the inference provider rejected the request" 400. Prism
  now canonicalises a version-less API path to its `/v1` spelling before
  anything else looks at it. Requests appear in `prism logs` and `prism usage`
  as `/v1/...`, and are scrubbed like any other. Note that scrubbing strips
  `thinking`, so AI-SDK clients that ask for extended thinking through prism
  no longer get it — the same as every other client.
- **Anything prism proxies is now logged.** The request log was gated on a
  `/v1` allowlist, so a path prism forwarded but did not recognise left no
  trace at all. Only prism's own `/_prism/` endpoints are skipped now, so a
  future client with an unfamiliar path shape can't go dark.
- **Forward-proxy usage records named the wrong model.** In
  `claude_forward_proxy_mode` the MITM path overwrote the model with whatever
  the request asked for, discarding the one the gateway reported — so records
  logged as `usage: ?` and landed in `prism usage` under `(unknown)` whenever a
  client omitted the field, and were attributed to the requested alias rather
  than the served model otherwise. The response is now the authoritative
  source, matching the direct path.
- `prism logs` went silent after midnight. The daemon rotates by creating a
  new dated log file rather than renaming the current one, so the follower
  sat on a handle to a file nothing was writing to any more — and once that
  file was gzipped, to one that no longer existed. It now notices the new
  file, drains the old one, and switches over, printing a
  `==> daemon-YYYY-MM-DD.log <==` marker to stderr. Linux users on systemd
  were unaffected, since `prism logs` shells out to `journalctl -f` there.

### Changed

- **One log line per request.** The request line and its token counts used to
  be printed separately, by two different layers — so under any concurrency
  they interleaved and couldn't reliably be paired. They are now a single
  line, which is also about half the log volume:

  ```
  POST /v1/messages 200 req=747024B resp=2073B model=claude-opus-5 in=2 out=89 cache_read=18807 cache_write=209741 2.721s
  ```

  Cache counts are new to the log — worth having, since `in=2` on a 747KB
  request only makes sense next to them. Every field is always present,
  zeros included, and a model the gateway didn't name shows as `model=?`, so
  the line can be parsed without checking which fields it happens to carry.
  Requests that carry no token usage keep the plain request line.
- Response capture moved into a shared `internal/capture` package used by both
  the router and the forward proxy, alongside the request-direction scrubbing
  they already share. The two copies had drifted, which is what let the
  model-attribution bug above live in one path and not the other.

## [v0.1.19] — 2026-09-08

### Added

- **chat/completions → Responses translation.** Newer gateways serve OpenAI
  models only on `/v1/responses` and reject every model on
  `/v1/chat/completions` with `model ... isn't supported on this route`. Prism
  now translates those requests, streaming included, so OpenAI-compatible
  clients that only speak chat/completions work again — MacWhisper, Teleport
  session summaries, and anything else with an "OpenAI-compatible endpoint"
  box. `/v1/responses` is passed through untouched, so Codex is unaffected.
- **`openai_chat_completions_shim` config flag.** On by default.
  `prism config set openai_chat_completions_shim false` relays
  `/v1/chat/completions` byte-for-byte instead, so a current prism still works
  against an older gateway.
- **`prism test` flags**: `--format anthropic|openai-responses|openai-completions`
  picks the wire format, `--model` picks a model, `--stream` exercises SSE.
  Omitting `--model` sends no model field at all, so the gateway picks its own
  default and prism reports which one it served.
- Translated requests are visible in `prism logs`:
  `POST /v1/chat/completions [-> /v1/responses] 200 ...`. Errors relayed from
  the gateway are logged too, so a transient upstream 5xx is no longer
  indistinguishable from one of prism's own.

### Changed

- **No model names are compiled into prism.** The hardcoded reasoning-model
  list added in v0.1.8 is gone — its prefix matching had silently stopped
  working once model ids gained an `openai.` vendor prefix. Prism now forwards
  what the client sent, reads the rejected parameter's name out of the
  gateway's own error, drops it and retries, remembering the rejection per
  model for the life of the daemon. Deliberately not persisted to disk: a
  stale cache would keep stripping a parameter after the gateway started
  accepting it again.
- **`prism pi config` mirrors Pi's model catalog.** Pi's overrides match by
  model id, so it now reads Pi's own catalog and writes it back with only
  `baseUrl` repointed at prism. Every model Pi knows routes through prism, and
  each entry keeps its cost, context-window and compat metadata.
  `--anthropic-model` / `--openai-model` narrow the rewrite to one id. Re-run
  after `pi update` refreshes the catalog.

### Fixed

- Usage records showed `?` instead of a model whenever the client omitted
  `model` or the gateway aliased it — the request's model was overwriting the
  response's. The served model now wins.
- Direct `/v1/responses` traffic recorded **no** usage at all: the parser only
  understood chat/completions' `prompt_tokens`, not the Responses API's
  `input_tokens`. Codex traffic through prism was invisible to `prism usage`.
- Tool calling isn't translated; a request carrying `tools` now gets a clear
  400 pointing at `/v1/responses` rather than a confusing gateway error.

## [v0.1.18] — 2026-08-20

### Fixed

- Forward-proxy mode served expired leaf certificates after 24 hours or a
  laptop wake — the MITM cert cache had no expiry check. Certs are now
  re-issued on demand with a 5-minute buffer.

## [v0.1.17] — 2026-08-19

### Added

- Forward-proxy mode now does request logging and token-usage tracking, so
  `prism logs` and `prism usage` cover Remote Control traffic the same way
  they cover the router.

### Fixed

- README corrections: Remote Control section rewritten, stale references and
  example hostnames fixed.

## [v0.1.16] — 2026-08-19

### Fixed

- **Headless Remote Control.** The Remote Control bridge client doesn't issue
  `CONNECT` when `HTTPS_PROXY` is set — it sends absolute-form plain-HTTP
  requests straight to the proxy. Prism treated those as ordinary local
  requests and path-dispatched them to the tunnel, where the gateway's 404
  made the CLI report "Remote Control environments are not available for your
  account". Interactive sessions were unaffected because they use `CONNECT`.

### Changed

- Module renamed to `github.com/webvictim/prism`.

## [v0.1.15] — 2026-08-18

### Added

- **Forward-proxy mode for Claude Code Remote Control.** Claude Code
  v2.1.196+ disables Remote Control when `ANTHROPIC_BASE_URL` points at a
  non-Anthropic host. Enable with
  `prism config set claude_forward_proxy_mode true` and prism sets
  `HTTPS_PROXY` instead, MITM'ing only `api.anthropic.com` model calls and
  blind-tunnelling everything else (Remote Control, telemetry, MCP) with
  credentials intact.
- Tests for usage capture and aggregation, state, and config.

### Fixed

- Forward-proxy 400s from the Bedrock gateway, which rejects `cache_control`
  objects carrying the `scope` key that Claude Code adds when it believes it's
  talking directly to `api.anthropic.com`. Scrubbing is now shared between the
  router and the MITM proxy (`internal/scrub`) so requests reach the gateway
  in an identical shape in both modes. Earlier header-stripping attempts had
  been chasing the wrong variable.
- Panic on startup when forward-proxy mode was disabled (nil handler).

## [v0.1.14] — 2026-07-31

### Fixed

- **tbot certificates expired before renewal.** Teleport caps bot certs at 12h
  (`DefaultBotMaxSessionTTL`) but prism requested 24h with a 23h renewal
  interval, so the server silently capped them and every cycle forced a
  rejoin. Now 12h certs with an 8h renewal interval. `prism status` warns
  existing installs still carrying the old interval — run
  `prism down && prism up`.

### Added

- Test suite for the router, log rotation, and path expansion; release builds
  now run tests first.

## [v0.1.13] — 2026-07-29

### Fixed

- `~/` in `tbot.dir` paths is expanded, for both `--dir` flags and
  `prism config set tbot.dir`.
- `prism tbot bootstrap` sets `tbot.dir` in config automatically.

## [v0.1.12] — 2026-07-28

### Added

- **`prism pi config`** writes `~/.pi/agent/models.json` pointing at the local
  router. Pi resolves base URLs from its own registry and ignores
  `ANTHROPIC_BASE_URL` / `OPENAI_BASE_URL`, so it needs this file.
- `/v1/responses` is routed to the OpenAI backend.
- `prism env` exports the full set of environment variables a live beam sets.

### Fixed

- **401s from the gateway.** The router now strips client `Authorization` and
  `X-Api-Key` headers before forwarding; the tunnel authenticates by mTLS, so
  the dummy tokens from those env vars were being rejected.
- Daemon logs moved into `~/.config/prism/logs/` to keep the config directory
  clean.

## [v0.1.11] — 2026-07-16

### Fixed

- A stale macOS LaunchAgent plist (wrong binary path, or missing crash-log
  path) is now detected and reinstalled automatically on `prism up`.
- Panics and early fatal errors — raised before the rotating log writer
  exists — go to `crash.log` instead of being discarded.

## [v0.1.10] — 2026-07-16

### Added

- **Daily log rotation.** The daemon writes dated log files
  (`daemon-YYYY-MM-DD.log`) and gzips older ones in the background. On first
  start after upgrade the legacy `daemon.log` is compressed to
  `daemon-legacy.log.gz`. The daemon now owns its log file rather than relying
  on inherited stdout/stderr.

## [v0.1.9] — 2026-06-30

### Fixed

- tbot startup timeout raised from 10s to 60s; 10s was too aggressive on
  high-latency connections where the initial identity join takes longer.

## [v0.1.8] — 2026-06-15

### Fixed

- Non-default `temperature` was rejected by OpenAI reasoning models, breaking
  clients like MacWhisper that send `temperature=0`. Prism stripped the field
  for a known list of models.

  *Superseded in v0.1.19, which discovers this from the gateway's error
  message instead of a hardcoded list.*

## [v0.1.7] — 2026-06-15

### Changed

- Usage data is partitioned into monthly files
  (`usage/usage-YYYY-MM.jsonl`); legacy `usage.jsonl` is still read. Token
  counts also appear in the daemon log after each request.

## [v0.1.6] — 2026-06-14

### Added

- **Token usage tracking.** The router captures usage from streaming and
  non-streaming responses on both backends, and
  `prism usage [--week|--all|--json]` summarises consumption by model and by
  Teleport proxy.

### Fixed

- `max_tokens` is renamed to `max_completion_tokens` on
  `/v1/chat/completions`, which newer models require and older ones accept.

## [v0.1.5] — 2026-06-11

### Fixed

- `prism tbot bootstrap` used the cluster name as the proxy address. It now
  parses `profile_url` from `tsh status`, which carries the real proxy FQDN.

## [v0.1.4] — 2026-06-08

### Added

- GitHub Actions release workflow building Linux, macOS and Windows binaries.

### Fixed

- `prism claude` / `codex` / `exec` reported the daemon as "not running" when
  it was managed by systemd or launchd, causing a redundant startup.

## [v0.1.3] — 2026-06-06

### Added

- **macOS LaunchAgent support** for `prism install`, matching the systemd
  integration. The plist captures the user's `PATH` so `tsh` and `tbot` are
  found at runtime.

### Fixed

- **Windows**: `tsh.exe` in the current directory no longer trips Go's
  `ErrDot` rejection, and background subprocesses no longer flash or leave
  console windows open.
- launchd integration switched to the modern `bootstrap`/`bootout` API so it
  persists across reboots, with a port-based liveness fallback for SSH
  sessions that can't query launchd's GUI domain.

## [v0.1.2] — 2026-06-06

### Added

- **systemd user service support** via `prism install` / `prism uninstall`. The
  daemon survives logout and restarts on crash; `prism up` and `prism down`
  delegate to `systemctl` once installed. `prism logs` and `prism status` read
  from `journalctl` when systemd-managed.

## [v0.1.1] — 2026-06-04

### Added

- **Health-based tbot restart.** Prism polls both the per-service and rolled-up
  tbot readiness endpoints, reports `degraded` in `prism status` when the
  tunnel is up but infrastructure services are failing, and after ~60s of
  sustained failure restarts the subprocess rather than leaving it wedged.

## [v0.1.0] — 2026-06-01

First release. Routes local AI traffic through cluster-wide Teleport apps
(`anthropic` and `openai`) via `tsh proxy app` or tbot Machine ID, behind a
local HTTP router that dispatches by path and applies Bedrock-compatibility
scrubbing. Includes `prism up`/`down`/`status`/`env`/`logs`/`test`,
`prism claude`/`codex`/`exec`, tbot onboarding, and Homebrew installation.

[v1.2.5]: https://github.com/webvictim/prism/compare/v1.2.4...v1.2.5
[v1.2.4]: https://github.com/webvictim/prism/compare/v1.2.3...v1.2.4
[v1.2.3]: https://github.com/webvictim/prism/compare/v1.2.2...v1.2.3
[v1.2.2]: https://github.com/webvictim/prism/compare/v1.2.1...v1.2.2
[v1.2.1]: https://github.com/webvictim/prism/compare/v1.2.0...v1.2.1
[v1.2.0]: https://github.com/webvictim/prism/compare/v1.1.1...v1.2.0
[v1.1.1]: https://github.com/webvictim/prism/compare/v1.1.0...v1.1.1
[v1.1.0]: https://github.com/webvictim/prism/compare/v1.0.0...v1.1.0
[v1.0.0]: https://github.com/webvictim/prism/compare/v0.6.3...v1.0.0
[v1.0.0-rc.4]: https://github.com/webvictim/prism/compare/v1.0.0-rc.3...v1.0.0-rc.4
[v1.0.0-rc.3]: https://github.com/webvictim/prism/compare/v1.0.0-rc.2...v1.0.0-rc.3
[v1.0.0-rc.2]: https://github.com/webvictim/prism/compare/v1.0.0-rc.1...v1.0.0-rc.2
[v1.0.0-rc.1]: https://github.com/webvictim/prism/compare/v0.6.3...v1.0.0-rc.1
[v0.6.3]: https://github.com/webvictim/prism/compare/v0.6.2...v0.6.3
[v1.0.0-beta.9]: https://github.com/webvictim/prism/compare/v1.0.0-beta.8...v1.0.0-beta.9
[v0.6.2]: https://github.com/webvictim/prism/compare/v0.6.1...v0.6.2
[v1.0.0-beta.8]: https://github.com/webvictim/prism/compare/v1.0.0-beta.7...v1.0.0-beta.8
[v0.6.1]: https://github.com/webvictim/prism/compare/v0.6.0...v0.6.1
[v1.0.0-beta.7]: https://github.com/webvictim/prism/compare/v1.0.0-beta.6...v1.0.0-beta.7
[v0.6.0]: https://github.com/webvictim/prism/compare/v0.5.0...v0.6.0
[v1.0.0-beta.6]: https://github.com/webvictim/prism/compare/v1.0.0-beta.5...v1.0.0-beta.6
[v1.0.0-beta.5]: https://github.com/webvictim/prism/compare/v1.0.0-beta.4...v1.0.0-beta.5
[v1.0.0-beta.4]: https://github.com/webvictim/prism/compare/v1.0.0-beta.3...v1.0.0-beta.4
[v1.0.0-beta.3]: https://github.com/webvictim/prism/compare/v0.5.0...v1.0.0-beta.3
[v0.5.0]: https://github.com/webvictim/prism/compare/v0.4.1...v0.5.0
[v0.4.1]: https://github.com/webvictim/prism/compare/v0.4.0...v0.4.1
[v0.4.0]: https://github.com/webvictim/prism/compare/v0.3.0...v0.4.0
[v0.3.0]: https://github.com/webvictim/prism/compare/v0.2.2...v0.3.0
[v0.2.2]: https://github.com/webvictim/prism/compare/v0.2.1...v0.2.2
[v0.2.1]: https://github.com/webvictim/prism/compare/v0.2.0...v0.2.1
[v0.2.0]: https://github.com/webvictim/prism/compare/v0.1.28...v0.2.0
[v0.1.28]: https://github.com/webvictim/prism/compare/v0.1.27...v0.1.28
[v0.1.27]: https://github.com/webvictim/prism/compare/v0.1.26...v0.1.27
[v0.1.26]: https://github.com/webvictim/prism/compare/v0.1.25...v0.1.26
[v0.1.25]: https://github.com/webvictim/prism/compare/v0.1.24...v0.1.25
[v0.1.24]: https://github.com/webvictim/prism/compare/v0.1.23...v0.1.24
[v0.1.23]: https://github.com/webvictim/prism/compare/v0.1.22...v0.1.23
[v0.1.22]: https://github.com/webvictim/prism/compare/v0.1.21...v0.1.22
[v0.1.21]: https://github.com/webvictim/prism/compare/v0.1.20...v0.1.21
[v0.1.20]: https://github.com/webvictim/prism/compare/v0.1.19...v0.1.20
[v0.1.19]: https://github.com/webvictim/prism/compare/v0.1.18...v0.1.19
[v0.1.18]: https://github.com/webvictim/prism/compare/v0.1.17...v0.1.18
[v0.1.17]: https://github.com/webvictim/prism/compare/v0.1.16...v0.1.17
[v0.1.16]: https://github.com/webvictim/prism/compare/v0.1.15...v0.1.16
[v0.1.15]: https://github.com/webvictim/prism/compare/v0.1.14...v0.1.15
[v0.1.14]: https://github.com/webvictim/prism/compare/v0.1.13...v0.1.14
[v0.1.13]: https://github.com/webvictim/prism/compare/v0.1.12...v0.1.13
[v0.1.12]: https://github.com/webvictim/prism/compare/v0.1.11...v0.1.12
[v0.1.11]: https://github.com/webvictim/prism/compare/v0.1.10...v0.1.11
[v0.1.10]: https://github.com/webvictim/prism/compare/v0.1.9...v0.1.10
[v0.1.9]: https://github.com/webvictim/prism/compare/v0.1.8...v0.1.9
[v0.1.8]: https://github.com/webvictim/prism/compare/v0.1.7...v0.1.8
[v0.1.7]: https://github.com/webvictim/prism/compare/v0.1.6...v0.1.7
[v0.1.6]: https://github.com/webvictim/prism/compare/v0.1.5...v0.1.6
[v0.1.5]: https://github.com/webvictim/prism/compare/v0.1.4...v0.1.5
[v0.1.4]: https://github.com/webvictim/prism/compare/v0.1.3...v0.1.4
[v0.1.3]: https://github.com/webvictim/prism/compare/v0.1.2...v0.1.3
[v0.1.2]: https://github.com/webvictim/prism/compare/v0.1.1...v0.1.2
[v0.1.1]: https://github.com/webvictim/prism/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/webvictim/prism/releases/tag/v0.1.0
