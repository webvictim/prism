# Claude Code specifics

What prism hands Claude Code so it starts and stays on prism's router.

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
exceptions are under [Pi specifics](clients.md#pi-specifics)).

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
