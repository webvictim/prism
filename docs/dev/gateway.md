# The gateway: scrubbing and compatibility

What prism changes in requests so the cluster's LLM gateway accepts them, and why.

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
  message, a `role: "system"` one carrying the effort (a
  mid-conversation effort change), which the gateway rejects with
  "messages.1.output_config: Extra inputs are not permitted". **prism
  drops it from every message** (`stripMessageOutputConfig`) and keeps
  the message. It used to leave messages alone, since Claude Code's
  retry drops the field, but Claude Code 2.1.352 sends it on every
  request, beside the same top-level effort, and the gateway charges each
  failed request its whole `max_tokens` against the tenant's output quota
  ([quota.md](quota.md#tenant-token-quotas)). On 2026-12-18 that was one
  16k charge per summary call on apollo, 4.3M of a 5M daily quota in ten
  minutes; in the Beams recordings 259 of the 271 rejected requests,
  without the field, were byte for byte the retry that then succeeded.
  For the same reason `piForGateway` turns
  off `supportsMidConvoEffort` on every entry prism writes, Claude ones
  included: with it, Pi sends the level inside `role: "system"` messages.
- **Caps the effort at `anthropic_max_effort`** when it's set (empty by
  default): an `output_config.effort` above it, in the API's order `low`
  < `medium` < `high` < `xhigh` < `max` (`scrub.EffortLevels`), is
  lowered to it. A value outside that list passes untouched. Output
  tokens bind the tenant's daily quota (see
  [Tenant token quotas](quota.md#tenant-token-quotas)) and a user's own effort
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
