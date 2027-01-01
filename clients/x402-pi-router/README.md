# 402 Router for Pi

A [Pi](https://pi.dev) package that routes coding-agent requests through
**402 Router** at `https://auto.paymentrequired.com`. It includes automatic
routing, the Nuri model pool, sticky sessions, isolated parallel
subagents, shared language servers, and a tool-loop compaction safeguard.

## Install

```bash
pi install /path/to/clients/x402-pi-router
```

New sessions use `402-router/auto`. Use Pi's `/model` picker to select a
specific model or another provider. Explicit `--model`, `--provider`,
and `--models` launch options are respected. With router 402-v0.3.7 or newer, a
specific pick requests that model only. If it is unavailable, the request fails
instead of silently switching models. Return to Auto to allow switching again.
The picker does not create or overwrite a server-side session pin.

## Authentication

Set `X402_ROUTER_KEY`, or store the key in
`~/.pi/agent/.auto_router_key`. The extension tightens the key file to mode
`0600` before reading it. When neither is set, the key already in the Pi-written
`402-router` provider block (`~/.pi/agent/models.json`) is reused, so an install
that already has that provider keeps one copy of the credential. Both
`nuri_sk_*` and `rk_*` keys are supported and sent as
`Authorization: Bearer <key>`. The same resolved key is sent as
`X-Weave-Router-Key`, so it overrides a stale value in the Pi-written provider
block and Pi sends one consistent credential. Keys are never printed by this
package.

```bash
export X402_ROUTER_KEY='your-key'
# Or create ~/.pi/agent/.auto_router_key yourself, then:
chmod 600 ~/.pi/agent/.auto_router_key
```

`X402_ROUTER_KEY_FILE` can override the key-file path. `X402_ROUTER_URL`
overrides the default router root URL; a trailing `/v1` is normalized because
Pi's Anthropic transport appends `/v1/messages` itself.

## Included capabilities

- **Persistent route status:** `🧭 402 Router · <routed-model>`, augmented with
  `X-Router-Provider` and `X-Router-Decision` when returned. Attribution comes
  from successful `X-Router-Model` response headers and survives session resume.
- **Sticky sessions:** every main request carries
  `metadata.user_id = "pi:<sessionId>"`; each dispatched child gets an
  independent subagent identity.
- **`dispatch`:** runs up to eight context-isolated Pi subagents concurrently
  through `402-router/auto`, returning only final answers. Children receive
  `read`, `grep`, `find`, and `ls` by default. Write/exec tools require the
  explicit `X402_PI_ALLOW_SUBAGENT_TOOLS=1` opt-in; grandchildren are disabled.
- **`lsp`:** definitions, references, hover, symbols, and diagnostics for Go,
  TypeScript/JavaScript, Python, and Rust. Servers start lazily, idle out, and
  are shared with dispatch children through an authenticated local broker.
  `lsp_enable` installs servers only after user consent. See `/skill:lsp-guide`.
- **Compaction safeguard:** preserves genuine SDK probes, repairs clamped
  tool-result continuations, compacts after long routed tool loops, and resumes
  the loop only when its output was cut off by the token limit. A finished
  answer, a user abort or a failed request stays stopped. It never races Pi's
  own threshold compaction.
- **Safety backstop:** blocks a small set of catastrophic shell commands.
- **Durable capacity waiting (opt-in):** holds the turn while 402 Router reports
  `capacity_exhausted`, and resumes it when capacity returns. See
  [Durable capacity waiting](#durable-capacity-waiting).

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `X402_ROUTER_URL` | `https://auto.paymentrequired.com` | Router root URL |
| `X402_ROUTER_KEY` | unset | Bearer key; takes precedence over the file |
| `X402_ROUTER_KEY_FILE` | `~/.pi/agent/.auto_router_key` | Key-file override |
| `X402_PI_ALLOW_SUBAGENT_TOOLS` | unset | `1` allows subagent write/exec tools |
| `X402_PI_DISPATCH_CONCURRENCY` | `4` | Maximum parallel children |
| `X402_PI_SUBAGENT_TIMEOUT_MS` | `600000` | Per-child timeout |
| `X402_PI_AUTO_COMPACTION` | enabled | `0` disables extension-owned compaction |
| `X402_PI_NO_LSP` | unset | `1` disables LSP and its broker |
| `X402_PI_LSP_IDLE_MS` | `300000` | Language-server idle timeout |
| `X402_PI_LSP_MAX_SERVERS` | `4` | Maximum live language servers |
| `X402_NO_SAFETY` | unset | `1` disables the catastrophic-command gate |
| `X402_CAPACITY_WAIT` | unset | `1` keeps a turn waiting through a capacity outage and resumes it |
| `X402_CAPACITY_WAIT_MIN_DELAY_MS` | `10000` | Floor between attempts; a longer `Retry-After` still wins |
| `X402_CAPACITY_WAIT_MAX_DELAY_MS` | `3600000` | Longest wait between attempts |
| `X402_CAPACITY_WAIT_RETENTION_MS` | `604800000` | Longest total wait (7 days) before the turn ends with an actionable error |

`X402_PI_SUBAGENT`, `X402_PI_SUBAGENT_ID`, `X402_PI_LSP_BROKER`, and
`X402_PI_LSP_BROKER_TOKEN` are internal child-process variables. Additional
LSP timing and result-limit knobs are documented in `src/config.ts`.

## Durable capacity waiting

When every authorized route refuses, the router answers `503` and says whether
waiting can help (`docs/ENDPOINTS.md`, "Capacity signal"). Capacity is
classified from the in-band `capacity_exhausted` code only; response headers
supply the `Retry-After` wait hint, `x-request-id`, and `x-should-retry: false`.
Pi's own retries ignore that signal, so with `X402_CAPACITY_WAIT=1` this
extension takes over the pacing. It is off by default.

| Router outcome | What the session does |
| --- | --- |
| `capacity_exhausted` (`Retry-After`, no `x-should-retry`) | The turn stays open. An internal `x402_capacity_wait` tool waits and retries the same turn: the router hint is the floor, the delay grows exponentially with jitter up to `X402_CAPACITY_WAIT_MAX_DELAY_MS`, and every attempt is recorded. |
| `upstream_outcome_unknown` (`x-should-retry: false`) | Nothing is repeated. The turn ends with the reconciliation message, because the upstream may already have done the work. |
| permanent refusal (no capacity code, even with `Retry-After`) | Nothing is waited on. The turn ends without Pi's fast retries. |

What the user sees:

- **Waiting:** the wait tool appears in the transcript with its attempt number
  and next retry time, the footer status shows the same, and a notification
  announces each wait.
- **Cancel:** stopping the turn (Escape, or a host's stop) aborts the wait at
  once; no further request is sent.
- **Resume:** the next attempt runs in the same turn, so hosts keep one
  provider turn and one run id. Each attempt records the router's
  `x-request-id`.
- **Retention:** a wait longer than `X402_CAPACITY_WAIT_RETENTION_MS` ends the
  turn with an actionable error instead of retrying forever.

Durability:

- Every state change is written to the session as an
  `x402-router-capacity-wait` entry (`waitId`, `state`, `attempt`, timestamps,
  `nextAttemptAt`, `requestId`). A wait therefore survives a Pi restart: a
  standalone session resumes a wait interrupted mid-sleep on its own when it
  reopens, at the saved retry deadline, and an interrupted wait call is
  answered so the next request is valid. A wait interrupted while a retry was
  in flight is never replayed — the request may already have been accepted —
  and the session shows the reconciliation message instead.
- Hosts that drive Pi over RPC (for example T3 Code) own turn dispatch, so the
  extension does not start a turn nobody asked for. It keeps the wait visible
  through the host status and notifications, and a host that wants the pending
  turn back after its own restart reads the wait entry and re-arms the turn.
- Dispatched children never wait: the parent already holds the turn.

## Model pool

`auto` uses the server's currently enabled pool. The picker also exposes
MiniMax M4, Kimi K3.1 Pro, DeepSeek V4.1 Flash, Inkling 2 Small, Ergo 1.0,
GLM-5.4, HY4, Qwen4 35B-A3B, GPT-6.3 Astra (Codex), and Claude Fable 5.2.
No prompt keyword is needed. Availability and eligibility remain server-controlled.
Configure upstream credentials only on the server, never in Pi.

## Development

```bash
npm install
npm run typecheck
npm test
```

Unit tests cover configuration and secret handling, provider bearer auth,
sticky metadata, route headers/status restoration, subagent tool gating,
compaction, LSP protocol/pooling/broker behavior, safety, and capacity-wait
classification, pacing, cancellation, retention and restart restore.
`test/capacity-wait.integration.test.ts` drives the real Pi agent loop against
a loopback fixture that answers like the router: one request per attempt, no
Pi fast retries, the wait tool never declared to the model, immediate
cancellation, and automatic resume of a session interrupted mid-wait.

## License and provenance

Apache-2.0. Adapted from Workweave Inc.'s Apache-2.0 Pi extension, with
modifications by Nuri / PaymentRequired. See `LICENSE` and `NOTICE`.
