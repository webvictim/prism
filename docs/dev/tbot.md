# tbot: doctor, reset and identity safety

Diagnosing and rebuilding a machine's tbot identity, and the rules that keep one machine from breaking another.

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

Eight details worth knowing about:

- **It suggests a reset only for what a reset fixes**, since a reset
  deletes the identity. With nothing on the router's port, tbot's health
  isn't checked: `state.json` keeps its diag port across a reboot, and the
  answer is `prism up`. With the proxy unreachable, a tunnel that isn't
  ready is the network's fault. The closing advice prints only when a
  failed check named a reset.
- **Names chosen by hand are fine.** Reset and bootstrap tell people to
  choose their own when two machines share a hostname, so a bot name that
  isn't the hostname's is `ok`, and every reset doctor suggests there
  spells the names out (`resetCommand`). A bare one would take the
  hostname's names, which may be the other machine's.

- **No live tsh login skips what needs one.** In tsh mode the tunnels
  are stopped without a login, and no mode can start a beam, so those
  checks can't pass: the one `tsh login` FAIL is the report's answer.
  The daemon's 503 becomes an info line (its tunnels are stopped on
  purpose), the beam line says it wasn't checked, and `inference` is
  skipped, in tsh mode or with `beam_mode required`. The probe isn't just
  futile there: the daemon answers a request with no login by starting
  one, and doctor must not start a login.

- **`daemon version`** compares the running daemon with the binary doctor
  runs from. The daemon sends its version as `X-Prism-Version`
  (`router.VersionHeader`) on every `/_prism/health` reply, unhealthy
  ones included, since an expired login is when an old daemon matters.
  `state.json` can't carry it: `prism up` writes that, and a service
  restarting into an upgrade doesn't. A daemon sending no header predates
  1.1.1. It's read from the health endpoint because an unknown `/_prism/`
  path on an old daemon would be forwarded to the gateway.
- **`homebrew`** warns when both `prism` and `prism-rc` are installed
  (`doctor_brew.go`). They conflict, so one isn't linked, but `brew
  upgrade` still builds it: an upgrade of the unlinked one looks applied
  and changes nothing that runs. It reads the Cellar beside the binary's
  resolved path rather than running `brew`, which is slow.

- **`inference`** sends one real request through the router, naming the
  probe model (`--model`, else `anthropic_test_model`, else the built-in;
  see [No hardcoded model names](models.md#no-hardcoded-model-names)), and reports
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
  up`, since the daemon stops leftovers itself (`stopOrphanedTbots`). The
  path has to be a whole argument, since a match gets stopped, so a
  directory is saved as an absolute path. With no `pgrep` (a small Linux
  image) both checks say they couldn't look, rather than finding none.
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
  [Reading the model list without a login](models.md#reading-the-model-list-without-a-login).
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
- **A delete the cluster refuses ends the reset**, before the local state
  is touched. A resource that is already gone is the state we're heading
  for, but one that is still there (no rights to delete it, a refused MFA
  prompt, a role some user still holds) makes `tctl create` fail, and by
  then step 3 had wiped an identity that still worked. `resourceGone`
  tells them apart from tctl's words, else from the cluster's list, and
  counts a list it can't read as "still there". The message says what
  that leaves and gives the command to run again, with any names, proxy
  and directory that were passed.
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
  which on a first reset is all three, so prism says up front that a
  "not found" there is expected.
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

**tbot's own environment is cleared of such overrides** (`commandEnv`,
internal/tbot/tbot.go). tbot puts `TELEPORT_PROXY`,
`TELEPORT_AUTH_SERVER`, `TELEPORT_BOT_TOKEN` and `TBOT_CONFIG` ahead of
the file it is given, so a daemon started from a shell set for another
cluster had tbot take this cluster's token there, while doctor, which
reads the sidecar, saw nothing wrong. The file decides, so the address in
it always has a port.

So **moving clusters means `prism config set proxy <addr>` first**, then
bootstrap or reset, or passing either of them `--proxy`. Both save the
cluster they used, so the config always names the cluster the identity
lives on. Bootstrap on a directory set up for another cluster starts a
new identity, keeping the names: the old join secret and `storage/` mean
nothing there. A machine configured for one cluster never follows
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

**It doesn't wait for the cluster, though `tsh status` does**: with a live
login tsh prints the profile, then connects for the cluster's alerts,
which on a dead network lasts as long as the dial. So `StatusJSON` stops
tsh once a live login has been printed, and gives up after 10s.
(`--client`, which skips the connection, only came in tsh 18.7.) Without a
live login tsh exits before connecting, and its exit is waited for.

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
