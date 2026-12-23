# Testing prism

CI, the integration suite against a fake cluster, and the live suite against a real one.

## CI

There is no linter wired up beyond `go vet`. CI
(`.github/workflows/ci.yml`) runs on every pull request and every push to
`main`: gofmt, vet for linux/darwin/windows, a build of
every release target, `go test -race ./...` on Linux, `go test ./...` on
macOS (an Intel runner: GitHub's Apple silicon ones are often short of
capacity, and a job that never gets one is marked failed), and the release tooling's tests (`tools/unwrap_md_test.py`,
`tools/release_pr_comments_test.py`). `pi-compat.yml` runs nightly (and
on pull requests touching prism's Pi code): it builds prism, fetches Pi's
live catalog with the latest Pi and 1.7.0, runs `prism setup pi` in a
scratch home and fails if Pi refuses the models.json
(`tools/pi-compat.sh`, no cluster or tokens), warning when prism had to
leave catalog values out. Pi's catalog changes without a release (#39),
so nothing else would notice first. Keep it passing locally first: the
build and test block in CLAUDE.md, plus `gofmt -l .`, `GOOS=darwin GOARCH=arm64 go vet ./...`,
the darwin builds (`GOOS=darwin GOARCH=arm64 go build -o /dev/null
./cmd/prism`, and amd64), `go test -race ./...`, `python3
tools/unwrap_md_test.py` and `python3 tools/release_pr_comments_test.py`.

## Branch rules

`main` has two rulesets: no force pushes (nobody bypasses it), and the
`linux` and `macos` jobs must pass
and a pull request needs one approving review (re-approved after any
later push) before a merge. Repository admins bypass the second, so
release-notes commits can still go straight to `main`; collaborators
can't, since on a personal repo a collaborator always has write access.

## Integration tests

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
  real gateway is: every refusal the docs record (the extra fields,
  `thread`, `cache_control.scope`, `advisor_` tools, the 8192
  non-streaming cap, the two wrong-route errors, the refused parameter,
  Teleport's model refusal and quota 429, the 404 `unsupported
  endpoint`, a client credential) gets the real error. **When a new
  gateway quirk is found, add it there** with a test, as well as
  documenting it in [gateway.md](gateway.md).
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

## Claude Code compatibility

A new Claude Code can break prism with no change here. 2.1.352 began
sending a field the gateway refuses, and each refusal was charged its
whole `max_tokens`. Two nightly checks run npm's `stable` and `latest`
Claude Code, in router, forward-proxy and platform mode, with a prompt
that makes it read a file, so that a second turn is covered:

- **`claude-code-compat.yml`**, against the fake cluster
  (`TestClaudeCode`, `integration/`): no tokens. It fails on an
  `anthropic-beta` value or a body field that isn't in `knownBetas` or
  `knownFields`, which says a release sends something new, not whether
  the gateway takes it.
- **`live.yml`**, against the real gateway (`TestLiveClaudeCode`,
  `live/`): it fails on any refused request, which says something is
  broken, now. It also runs with no model chosen, since a release can
  default to one the cluster doesn't have (2.1.356 did). A refused
  request is charged up to 128k, so each run's breaker is set to 200k.

Both see fields as they leave prism, after scrubbing. **Neither sees what
a short `claude -p` doesn't use**: subagents, compaction, auto mode, an
interactive session, a claude.ai login's extras.

When the first fails, look at the second. If the live run passes with that
release, the gateway takes the new field: add the name to the list. If the
live run was refused, strip the field in `internal/scrub` when Claude
Code's own retry only drops it, teach the fake gateway to refuse it, and
then add the name (see [gateway.md](gateway.md) for what must not be
stripped). A new beta with no new field may add one in a flow these
prompts don't reach, so look up what it does before adding it.

By hand, with any installed release:

```bash
PRISM_TEST_CLAUDE_CODE="$(which claude)" go test -count=1 -v -run '^TestClaudeCode$' ./integration/
```

Run several releases as one command (colon-separated), not one command
each: two test processes can pick the same ports.

## Live tests

`live/` (build tag `live`, so `go test ./...` never runs it) runs the
real prism and the real tsh against a real cluster: `prism up` in tsh
mode, waiting for both tunnels, then `prism test`, one request each to
Messages, chat/completions and Responses; the same for a model that
doesn't exist, to check that prism still recognises Teleport's wording
for it (free: nothing is reserved); `prism beam test`; and a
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
  the user's login (see [beams.md](beams.md)).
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
