# Endpoint reference

| Endpoint                       | Format                                   |
| ------------------------------ | ---------------------------------------- |
| `POST /v1/messages`            | Anthropic Messages, routed               |
| `POST /v1/chat/completions`    | OpenAI Chat Completions, routed          |
| `POST /v1/responses`           | OpenAI Responses, routed ([request compatibility](#openai-responses-inference)) |
| `POST /v1beta/models/:action`  | Gemini `generateContent`, routed         |
| `POST /v1/route`               | Returns the decision (model, effort, provider, reason), no upstream call (full decisions are preview-only, see note below); `route_decision_format=compact` returns the upstream gateway contract (model, effort, thinking) ([docs](UPSTREAM_GATEWAY_SERVICE.md)) |
| `POST /v1/route/chat/completions` | `/v1/route` for an OpenAI Chat Completions body ([docs](UPSTREAM_GATEWAY_SERVICE.md#request-handling)) |
| `POST /v1/route/responses`     | `/v1/route` for an OpenAI Responses body ([docs](UPSTREAM_GATEWAY_SERVICE.md#request-handling)) |
| `POST /v1/route/usage`         | Reports a compact route turn's served model and Anthropic or OpenAI `usage` with the `x-weave-route-token` header returned by the compact route-decision endpoint; updates session switch history only, `202 {"applied": bool}` ([docs](UPSTREAM_GATEWAY_SERVICE.md#request-handling)) |
| `GET /v1/models` &nbsp;·&nbsp; `POST /v1/messages/count_tokens` | Anthropic passthrough. A routing key (`rk_…`) is not an Anthropic credential, so `GET /v1/models` answers it from the router's own catalog in the OpenAI list shape, with the auto model first (#349). The list names only the models that key's installation can route to (#359) |
| `GET /livez` &nbsp;·&nbsp; `GET /startupz` | process responsive check + completed initialization |
| `GET /health` &nbsp;·&nbsp; `GET /readyz` &nbsp;·&nbsp; `GET /validate` | responsive-check alias + dependency diagnostics + key check |
| `POST /v1/client-events`       | Harness CLI's `off`/`on`/`uninstall` report, or the Claude Desktop proxy's one-time `connected` report (`harness` = `claude_code`/`codex`/`opencode`/`pi`/`copilot`/`claude_desktop`); logged + exported as `router.harness_lifecycle` (`connected` as `router.harness_connected`), nothing stored |
| `GET /v1/sessions/:session_id/cost` | One session's committed cost + savings, scoped to your key's installation; `rk_` or `ra_` key ([docs](SESSION_COST.md)) |
| `GET /v1/analytics/routing-decisions` | **Deprecated.** Raw routing decisions as cursor-paginated NDJSON ([docs](ANALYTICS_EXPORT.md)) |
| `GET /v1/analytics/schema` &nbsp;·&nbsp; `GET /v1/analytics/models` | **Deprecated.** Export field dictionary + price book |

`POST /v1/route` and its `/v1/route/chat/completions` and
`/v1/route/responses` variants return a preview decision and serve nothing.
A `full` decision does not read or write session pins, and serving the turn
re-runs routing, including arm selection for that turn, so the served model
can differ from the previewed one. Check the served turn's `x-router-model`
header when the model matters. `route_decision_format=compact` is the
exception: it runs the same session-pin lookup as a served turn
([docs](UPSTREAM_GATEWAY_SERVICE.md#request-handling)).

Use `/startupz` for Cloud Run startup and `/livez` for its process responsive
check. The listener starts after artifact/client initialization and bounded
connection preparation. `/startupz` also pings PostgreSQL with a two-second
budget: failure returns 503, so Cloud Run withholds traffic and retries while
the process stays running. Provider preparation failures only log warnings.
`/livez` does not contact the database. Startup sends no prompts and performs no
embedding or HMM inference; it cannot guarantee the latency of first inference.
`/readyz` retains dependency diagnostics.

`POST /v1/messages/count_tokens` is a pre-flight the Anthropic SDK issues
before `/v1/messages`; a hard failure here blocks the call behind it.
A routing model ID, an upstream-gateway request, an installation holding a BYOK
gateway key, an installation or deployment that excludes `anthropic`, or a
request with no reachable Anthropic credential gets a local byte-length
estimate without an upstream call. Otherwise the upstream answer is
authoritative and gets five seconds, well inside the route timeout.
A transport error, that deadline, or a 408, 429 or 5xx (including 529) is
answered with the local estimate; client-fault statuses such as 400, 401 or
404 are replayed verbatim, and a deployment fault (provider not configured or
not implemented) stays an error.

Routed non-stream responses include `x-router-cost-usd`,
`x-router-cost-input-usd`, `x-router-cost-output-usd`,
`x-router-cache-read-tokens`, and `x-router-cache-creation-tokens`. Streaming
responses cannot carry the final cost in HTTP headers because headers flush
before usage is known; stream clients should read the `weave_cost` object on
the final Anthropic `message_delta` usage event.

## Capacity signal

When every authorized route has refused, `/v1/messages`, `/v1/chat/completions`
and `/v1/responses` answer `503`. The error object carries a `code` that tells
an agent whether waiting can help (#572).

The router waits inside its own bounded retry window only for an eligible
**Auto** turn (automatic model, not hard-pinned, not caller-passthrough, not
subscription-only). An explicit-model turn is never held in that window, so it
can return `capacity_exhausted` immediately after the walk refuses — the code
says capacity is the reason, not that the router already waited.

| `error.code`              | When | Client hint |
| ------------------------- | ---- | ----------- |
| `capacity_exhausted`      | Every route refused in a way that proves nothing was accepted: a status the upstream answered with (5xx, or a 429 that is not a plan or usage limit), or a connection that was never established (dial refused, DNS failure). Nothing was charged; a retry repeats no upstream work. | `Retry-After: 10`, the rescue walk's backoff ceiling. Wait and retry; never poll faster. |
| `upstream_outcome_unknown`| Some attempt died in a way that does not prove refusal: a response-header timeout, EOF, connection reset, idle/output-stall/slow-throughput watchdog, an empty or cut stream, an empty completion, or a failure after answer bytes were committed — including an attempt on a managed account that rotated away before a later route refused definitively. The upstream may have accepted the work. | No `Retry-After` and no retry-inviting prose; `x-should-retry: false` where headers can still be set. Reconcile before retrying. |
| _(no capacity code)_      | Every route refused permanently (400, 401, 403, 404), or every refusal was a plan or usage limit (`rate_limit_error`, `rate_limit_exceeded`, `usage_limit_reached`, `model_usage_limit_reached`, `insufficient_quota`) with its own reset window. | Unchanged, and the router adds no `Retry-After` to permanent exhaustion: do not wait on capacity. |

A client that disconnects mid-stream is not an ambiguous upstream outcome: a
caller cancellation keeps its existing frame and never produces this code.

Evidence is aggregated across the whole turn and is order-independent: one
ambiguous attempt makes the turn `upstream_outcome_unknown` even when a later
route refused definitively, and one definitive capacity refusal makes the turn
`capacity_exhausted` even when a later route returned a plan limit.

The HTTP status stays `503` in every case. Unrelated errors are outside this
contract and may set their own `Retry-After` — for example a routing-assignment
failure answers `503` with `Retry-After: 1` and no capacity code, and
classifier or policy unavailability classes keep theirs. Auth, policy,
entitlement and request failures keep their own refusal codes and statuses.

### Where the code travels

| Surface | Shape | Notes |
| ------- | ----- | ----- |
| `/v1/chat/completions` | data-only frame: `data: {"error":{"code":…,"message":…,"type":…}}` | No `event:` name. A client that listens only for `event: error` will miss it; inspect the `data` payload. |
| `/v1/messages` | named frame: `event: error` then `data: {"type":"error","error":{"code":…,"message":…}}` | |
| `/v1/responses` | terminal event: `event: response.failed` with `response.error.code` | |

On a primed stream the HTTP status and headers are already sent, so the hint
cannot travel in a header: the first error frame carries the classified `code`
and message, and `retry_after: 10` sits beside `capacity_exhausted` in the
frame and in the Responses terminal error. `upstream_outcome_unknown` carries
neither a hint nor a retry invitation. On a primed stream there is no header to
carry `x-should-retry`, so read the `code`.

Classification: `dispatch.ExhaustionOutcomeOf`, `dispatch.UpstreamOutcomeUnknown`,
`dispatch.PlanBoundRefusal`; rendering: `ingress.OpenAIErrorCode`,
`ingress.RetryAfterHeader`.

**Client behaviour is not implied by the code.** Anthropic-compatible SDKs,
including the one Pi uses, ignore `error.code` and retry `503` on their own
schedule; the OpenAI/JS SDK throws on the first error event, which is why the
first frame carries the outcome. The signal is information for a caller that
reads it; bounded waiting, cancellation and reconciliation belong to the client
(#572 slice 2), not to the SDK's default retry.

Reconciliation is required exactly where the router cannot know the outcome:
the turn may have been accepted upstream, and a tool call the caller saw may
have run. The router's part of that duty is to never re-send a committed turn
and to name the verdict; the client's part is to check what actually happened
before it sends the turn again. The boundaries and both duties are in
[FAILOVER.md](FAILOVER.md#model-switch-at-the-output-boundaries).

## Model switches

On successful main-loop and tool-result responses, compare `x-router-model`
with the session's previous served model. When the router knows the previous
model and the base model changes, it adds `x-router-switch-reason` even with
terminal markers disabled. For example, a headless Messages client might see

```http
x-router-switch-reason: no_pin
x-router-switch-context: compact_continuation
```

The reason reports the planner's switch code (`no_pin`, `ev_positive`,
`tier_upgrade`, `pin_model_missing`, `hmm_confident_upgrade`, `hmm_phase_change`,
or `rescue_recovery`) when the fresh pick wins. `no_pin`
means the planner had no active model pin. `rescue_recovery` means a rescue-born
pin was released because the scorer picks a different route — another model, or
the same model on another provider; it is released the same way as any soft
planner switch. Other values are `session_pin`
(including returning to a pin after rescue), `force_model`, `forced_pin_dropped`,
`route_selection` (other selections), and `fallback` (a different model served
in place of the original pick). `x-router-decision` retains the original decision.

The optional context reports the Claude continuation prefix in Messages user
history (`compact_continuation`), which may persist across turns, or an observed
history reduction (`history_trimmed`). Neither signal establishes cache loss
or why the pin was absent.

First turns, effort-only changes, suggestion mode and side requests omit these
headers. A stream that sends its HTTP headers before the first attempt also
omits them, since a subsequent retry could change the serving model.

A switch caused by a failure is not signalled this way: the failed route's
turn ends with the classified error frame instead, and whether the walk moved
to another route depends on how much the caller could already see. The three
boundaries — before the first output byte, after text, during a tool call —
and the client duties at each are in
[FAILOVER.md](FAILOVER.md#model-switch-at-the-output-boundaries).

## OpenAI Responses inference

`POST /v1/responses` performs routed inference. Use `POST /v1/route/responses`
to request the routing decision alone.

When the router translates a Responses request to Chat Completions, it omits
`truncation` and `include`, including `include: ["reasoning.encrypted_content"]`.
For requests that need to work across providers, send content directly as
message items where possible. An `item_reference` may require a native Responses
route. See [Responses API translation](RESPONSES_TRANSLATION.md) for supported
input and tool shapes.
