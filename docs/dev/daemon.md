# The daemon

Lifecycle, service managers, self-restart on upgrade, and log rotation.

## Daemon lifecycle

`prism up` resolves identity, picks ports, writes state.json, then
launches the daemon. On Linux with systemd installed (`prism install`),
it delegates to `systemctl --user start prism.service`. Otherwise it
fork-execs with `Setsid: true` (Unix) so it survives the parent terminal.

The daemon owns the tbot/tsh subprocess(es) and exits cleanly on SIGTERM
(sent by `prism down`). On Unix, if the daemon dies uncleanly, the tbot
subprocess gets reparented to PID 1 and keeps running — holding its port
and, worse, **renewing**. Two tbots on one bound keypair get its join
token locked (see [Generation-mismatch locks](tbot.md#generation-mismatch-locks)),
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

### tsh mode tunnels

**A restart alone doesn't renew the app certificate.** `tsh proxy
app` presents the certificate `tsh app login` left on disk, which
names an app session on the cluster. Once that session has ended,
Teleport refuses every request with a plain-text 403 `invalid session`
(`lib/web/app/handler.go`) while the login looks fine, and a restarted
`tsh proxy app` picks up the same certificate. Seen on a 0.6.1 machine
(2026-12-07) after a re-login: every request refused until a `tsh
logout`, with doctor reporting the login ok. So the tsh runtime runs
`tsh app login` again (`AppLoginQuiet`: no stdin, 30s) before a start
marked stale: after waiting for a login (Prepare marks it), on the
identity watcher's recovery, and when
`tunnel.SessionWatch`, under the egress Switch, sees that 403 from a
tunnel (`RefreshCredentials`, at most once a minute). A failed app
login starts the tunnel with the old certificate. The app logins run
one at a time (`appLoginMu`): a new login marks both tunnels stale at
once, and two tsh processes rewriting one profile together asked for
a browser login on apollo. `prism doctor` names the refusal and the
fix. faketsh's gateway reproduces it (`endedAppSessions`, cleared by
`app login`).

**No tsh runs without a live login.** `tsh proxy app` and `tsh app
login` both start an SSO login in the user's browser when the login has
lapsed, with nobody having asked. Seen on apollo (2026-12-16), twice in
ten seconds: once from a tunnel still running past the login's expiry,
once from a restart. So:

- `tshRuntime.Prepare` refuses a start with `errNoLiveLogin`, stale or
  not, and the supervisor waits for the login (`waitForLogin`: woken
  by the identity watcher's recovery, or every 5s by itself).
- The identity watcher's expiry kills the subprocess rather than
  leaving it to the next request, and it polls again just past the
  login's `valid_until` (`nextPoll`), not a whole 30s later. Beams'
  forwards run under the same supervisor and aren't watched: they can't
  open a login, and [keep working](beams.md#beam-egress-recording-sessions-in-beams).
- Its recovery kills nothing (`loginRestored`): with nothing running
  through an expiry, a tunnel running by then was started after the
  login came back and may carry a request. A recovery restart cut off a
  stream on apollo.
- While a tunnel waits, `SessionWatch.OnStopped` answers its requests
  itself with a 403 whose JSON `error.message` says how to log in
  (`LoginNeededWith`). Claude Code shows that text; a 5xx it would
  retry four times and then call temporary. tbot mode never waits: it
  has no login for the user to renew.
- **A request starts the login, once**, the way a beam's would
  (`Manager.LoginForRequest`). By default it's the beam manager's link
  login (`tsh login --browser=none`; see
  [the login link](beams.md#beam-egress-recording-sessions-in-beams)),
  and the 403 carries its link. It is shared, so every request until it's
  used or tsh gives up (180s) gets the same link, whichever mode or tunnel
  asked, and no browser opens on its own. With no link in time, the
  reply names `prism login` alone (`ErrLoginNeeded`). Finishing it
  brings the tunnels back without a restart under a request.
- **`auto_login`** (was `beam_auto_login`, still read and still taken
  by `prism config`) opens the browser instead and holds the request:
  through the login (`ensureLogin`, at most one every 5 min), then up to
  `tunnelStartWait` for the tunnel (`AwaitStart`), and then sends it on.
  For an identity provider that signs in without a prompt, where the
  popup costs nothing.
- `beam_mode required` comes first: the Switch asks the beam manager
  before any tunnel, so its 400 carrying the same login link is what
  the agent shows (`TestBeamRefusalComesFirst`). The 403 is for `off`,
  and for `preferred` going without a beam.

**The supervisor waits for the subprocess alongside its port**, so
one killed before it listens restarts at once.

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
[Generation-mismatch locks](tbot.md#generation-mismatch-locks): every automatic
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

## Log rotation

The daemon writes to dated log files (`~/.config/prism/logs/daemon-YYYY-MM-DD.log`)
via `internal/logfile`. On date rollover, older `.log` files are gzip'd
in the background. On first startup after upgrade from the old single-file
layout, `~/.config/prism/daemon.log` is compressed to
`~/.config/prism/logs/daemon-legacy.log.gz`.

Panics and early fatal errors (before the rotating writer initializes)
go to `~/.config/prism/logs/crash.log` (set via launchd plist or
fork-exec stderr redirect).
