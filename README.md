# prism

Run local AI tools (Claude Code, Codex, OpenCode, Pi, anything that speaks
the Anthropic or OpenAI API) through your Teleport cluster's LLM gateways,
powered by [Teleport Beams](https://goteleport.com/beams/). No API keys: your
Teleport identity is the credential.

*(The name? A prism redirects beams.)*

```
prism claude        # Claude Code
prism codex         # Codex
prism opencode      # OpenCode
prism pi            # Pi
prism exec <cmd>    # anything else, with prism's environment set
```

## Prerequisites

- A Teleport cluster with Beams enabled, which provides the `anthropic` and
  `openai` apps prism tunnels to.
- `tsh` on `PATH`.
- Go 1.26+, only to build from source.

## Install

```bash
brew install webvictim/tap/prism
```

Or from source: `git clone https://github.com/webvictim/prism.git && cd prism
&& make && sudo make install`.

Release notes are in [CHANGELOG.md](CHANGELOG.md). After an upgrade, run
`prism down && prism up`; a daemon installed as a service (`prism install`)
restarts into the new version by itself once idle.

## Quick start

```bash
tsh login --proxy=<your-cluster>.beams.run:443
prism config set proxy <your-cluster>.beams.run:443
prism claude
```

prism starts a local daemon on `127.0.0.1:7331` and launches the tool pointed
at it. When your `tsh` login expires, run `tsh login` (or `prism login`) again;
the daemon recovers by itself.

## Unattended use: tbot

*NOTE: not available on the central Beams tenant, where users can't create bots.*

For overnight agents, scripts or CI, give prism a Machine ID identity that
renews itself. It needs `tctl` rights to create a bot:

```bash
prism tbot bootstrap                     # writes role, bot and token YAMLs; prints these steps
tctl create -f ~/.config/prism/tbot/role.yaml
tctl create -f ~/.config/prism/tbot/bot.yaml
tctl create -f ~/.config/prism/tbot/token.yaml
prism tbot configure                     # saves the join secret
prism config set identity tbot
prism up
prism install                            # optional: start at login (launchd/systemd)
```

On Linux, `prism install` needs lingering to survive logout: `sudo loginctl
enable-linger $USER`. Check the result with `prism doctor`.

## Daily use

Every launcher starts the daemon if needed and passes its arguments through:

```bash
prism claude --print "what's 2+2?"
prism codex exec "explain this repo"
prism exec python my_script.py
```

For tools started some other way (an IDE plugin, a script):

```bash
eval "$(prism env)"
```

Codex ignores `OPENAI_BASE_URL`, so a bare `codex` needs prism's provider in
`~/.codex/config.toml` (`prism codex` adds it for you):

```toml
model_provider = "prism"

[model_providers.prism]
name = "prism"
base_url = "http://127.0.0.1:7331/v1"
env_key = "OPENAI_API_KEY"
wire_api = "responses"
supports_websockets = false
```

OpenCode and Pi read only their own config. `prism setup opencode` and
`prism setup pi` add a "<model> via prism" entry for every model the cluster
serves, and `prism opencode` / `prism pi` keep them current on each launch.
`--overwrite` replaces the tool's providers with prism's, keeping a `.bak`.

`prism models` lists what the cluster serves. Other useful knobs:

- `PRISM_QUIET=1`: prism writes nothing to stdout, for programs that parse
  the tool's output.
- `PRISM_CLAUDE_BIN`, `PRISM_CODEX_BIN`, `PRISM_OPENCODE_BIN`,
  `PRISM_PI_BIN`: an absolute path to run instead of the binary on `PATH`.

## Recording sessions in Beams

Policy asks for every pull request with AI-generated code to link a session
recorded in Beams. prism does that without you working inside a beam: it
sends your inference out through one, and Beams records, summarises and
classifies it as usual. Recording is off until you turn it on:

```bash
prism setup beams                 # this cluster
prism move <central tenant>       # or move to the central tenant, recording on
```

See [Moving to the central Beams tenant](docs/moving-to-central.md).

Once it's on:

- Each agent session gets its own beam (about 15 seconds to start, warmed up
  before the agent opens). A beam ends after two hours unused, and its
  summary appears about 15 minutes later.
- Inference is never sent unrecorded. Beams need your own `tsh` login, even
  on a tbot machine; when it lapses, your agent shows a login link, or run
  `prism login`.
- The launchers install a `prism-beams` skill that has agents add the
  recording to their pull requests.

```bash
prism beam status      # running beams and your login
prism beam link --pr   # the PR section for this repository
prism beam end         # end this repository's beams now
prism beam test        # check the whole path with a beam of its own
```

| Setting | Default | |
| --- | --- | --- |
| `beam_mode` | `off` | `required` (only through a beam), `preferred` (fall back to unrecorded), `off` |
| `beam_scope` | `session` | `repo`: one beam per repository |
| `beam_max` | `10` | Beams running at once; past it, sessions from one repository share |
| `beam_roles` | your roles | Roles delegated to each beam; `beam-user` is enough |
| `auto_login` | `false` | When a request needs a login, open your browser and hold the request instead of showing a link; for beams, and the tunnels in tsh mode (was `beam_auto_login`) |

In a Lima VM, the login link opens in your Mac's browser and completes the
login in the VM.

## Claude Code

**No Claude subscription is needed.** prism gives Claude Code a dummy token;
the cluster holds the real credentials. On a machine whose managed settings
pin Anthropic sign-ins, prism runs Claude Code as a third-party platform
client instead, which needs no sign-in. `prism config set claude_auth
<auto|token|login|platform>` overrides the choice.

**Remote Control** is disabled when `ANTHROPIC_BASE_URL` is set. Forward-proxy
mode keeps it, and needs a real claude.ai login:

```bash
prism config set claude_forward_proxy_mode true
prism down && prism up
```

**The auto mode warning** ("Auto mode's built-in safety check ends by January
15, 2027") is expected. The cluster's gateway can't pass the server-side check
through yet, so prism uses Claude Code's local one.

## Usage and quota

```bash
prism usage            # today's tokens by model, and the tenant's quota
prism usage --week     # or --all, --json
```

Beams tenants cap tokens per day or lifetime, and an exhausted quota refuses
every request with `tokens quota exceeded`. Reading the tenant's usage needs a
live `tsh` login. To spend less output, `prism config set anthropic_max_effort
medium` caps the effort clients ask for.

The gateway charges a request it refuses (a 400, a 529) its whole `max_tokens`,
so a client whose requests keep failing can spend the day producing nothing.
prism's circuit breaker stops that: once the requests refused within 10 minutes
asked for 500k output tokens between them, prism refuses inference itself and
says why, until `prism breaker reset` (or a daemon restart). `prism config set
circuit_breaker_tokens 1M` moves the limit; `off` turns it off.

If Claude Code's status line is
[statusline](https://github.com/ryanclark/statusline), sessions through prism
(`prism claude`, or a shell that ran `eval "$(prism env)"`) show the quota and
the session's beam there automatically. Your other sessions keep their claude.ai
limits. If your plain `claude` always goes through prism, `prism setup
statusline --all-sessions` shows the quota in every session instead.

The gateway quietly swaps a model it doesn't serve for a fallback. prism marks
those requests with `[!]` in `prism logs` and lists them in `prism usage`.

## Commands

| Command | |
| --- | --- |
| `prism claude\|codex\|opencode\|pi [args]` | Launch the tool through prism |
| `prism exec <cmd> [args]` | Run any command with prism's environment |
| `prism --no-beam\|--beam claude\|codex …` | One launch without a beam, or only through one |
| `prism up` / `down` | Start / stop the daemon |
| `prism status [--json]` | Daemon, identity and quota state |
| `prism env` | `export` lines for your shell |
| `prism logs` | Follow the daemon log |
| `prism test [anthropic\|openai]` | Send a test request to each backend |
| `prism doctor` | Check everything and print the fix for each problem |
| `prism models` | Models the cluster serves |
| `prism usage` | Token usage and quota |
| `prism breaker [reset]` | The circuit breaker that guards the quota |
| `prism login` | `tsh login` to prism's cluster, for up to 30 hours; renews a login that's still valid |
| `prism setup beams\|opencode\|pi\|skill\|statusline` | Configure prism or a tool |
| `prism beam status\|link\|end\|test\|start` | Beam recording |
| `prism move <cluster>` | Move this machine to another cluster |
| `prism tbot bootstrap\|configure\|status\|label\|reset` | Machine ID identity |
| `prism config show\|set\|unset` | Persistent settings |
| `prism install` / `uninstall` | Run as a launchd / systemd service |
| `prism version` | Print the version |

## Troubleshooting

**Start with `prism doctor`.** It changes nothing, prints a fix on each
failing line, contains no secrets, and is meant to be pasted to whoever is
helping you.

| Symptom | Fix |
| --- | --- |
| tbot won't join, or `locked due to a certificate generation mismatch` | `prism tbot reset` rebuilds this machine's identity (`--dry-run` first) |
| `the tbot identity … belongs to a different machine` | The machine was cloned; `prism tbot reset` gives it its own bot |
| `tbot: too many levels of symbolic links` | Move the tbot directory to a path without symlinks: `prism tbot bootstrap --dir ~/prism-tbot` |
| `prism: refused Host "…"` (403) | `prism config set router_allowed_hosts <name>`, then `prism down && prism up` |
| `prism models` shows no models | tsh before 18.8.3, often from managed updates; `prism doctor` names the fix |
| A test model is refused | `prism config set anthropic_test_model <id>` (or `openai_test_model`) |
| `400 The inference provider rejected the request…` | A field the gateway refuses. Run `PRISM_DEBUG=1 prism up` and check `prism logs`, then open an issue |
| Claude Code: `Not logged in` | Upgrade prism; in forward-proxy mode, `prism config set claude_auth token` |
| Claude Code: `managed settings require a first-party login` | Upgrade prism, or `prism config set claude_auth platform` |
| Codex: `Incorrect API key provided: teleport` | Use `prism codex`, or add the provider above to `~/.codex/config.toml` |
| `prism codex doctor`: provider unreachable (404) | Harmless; the gateway doesn't serve `/models` |
| `status=203/EXEC` after upgrading | `prism up` rewrites the service definition |
| `prism status` shows `[DEAD]` | `prism down && prism up` |

Service logs: `prism logs`, or `journalctl --user -u prism -f` on Linux.

## How it works

```
tool ──HTTP──▶ prism router (127.0.0.1:7331) ──▶ tsh/tbot tunnel ──▶ Teleport LLM app ──▶ Anthropic (Bedrock) / OpenAI
                  │                                    or, recording on: a beam
                  └ makes requests gateway-compatible, records token usage
```

The router sends `/v1/messages` to the `anthropic` app and the OpenAI paths to
`openai`, translating `/v1/chat/completions` to the Responses API where the
gateway requires it. Developer documentation is in [CLAUDE.md](CLAUDE.md) and
[docs/dev](docs/dev).

## License

Apache 2.0, see [LICENSE](./LICENSE).
