Created: 2027-01-02
Last edited: 2027-01-02

# Auto failure logbook

A durable, per-turn record of live 402 Auto decisions and failures, so a later change can be compared with today.
This is the logbook the operator reads to see stale sessions, wrong model choice, refusals, image misses, timeouts
and rescue walks without replaying logs by hand.

## What it records

Per turn: time, requested surface, chosen model and provider, rescue attempts, refusal or image handling,
completion or failure class, and latency. Nothing else: no prompt, no message, no upstream body, no raw API key,
no bearer token, no key hash, no credential material, no user email, no customer name.

## What it reads today

The logbook is not a new store. It is the read-only call inspector, `GET /admin/v1/debug/calls` (admin-only,
200-row / 168 h bounded window), over `router.model_router_request_telemetry` and
`router.model_router_inference_attempts`. The Health tab (`/admin/v1/health`) complements it with release,
readiness, recorded outcomes and the checklist; the error journal (`router.nuri_error_events`, with a JSONL
fallback at `NURI_ERROR_JOURNAL_DIR`) records failures only, is error-only, and is not a per-turn logbook.

| Required field | Source | Status |
|---|---|---|
| Time | `model_router_request_telemetry.timestamp` | covered |
| Requested surface | `client_app` (`surface`) | covered |
| Chosen model and provider | `decision_model`/`decision_provider`, plus the served attempt when one exists | covered |
| Rescue attempts | per-attempt rows in `model_router_inference_attempts`, exposed as `attempts[]` (index, model, provider, outcome, error class, failure reason, status, latency) alongside the summary `attempt_count` and `rescued` flag | covered (this PR) |
| Refusal handling | `error_class`, `failure_owner`, `refusal_class` (`none` / `model` / `router` / `other`), `stop_reason`, `upstream_finish_reason`, and pre-dispatch refusals now write a `router.upstream` row with `routing_refused` / `funding_refused` | covered (this PR) |
| Image handling | refusals caused by image limits carry `decision_reason = "image_limit_exceeded"`; image-generation turns are recorded with their failure class when refused | partial — no durable image count (see Remaining gap) |
| Completion or failure class | `error_class` + `stop_reason` + `upstream_finish_reason` | covered |
| Latency | `total_latency_ms` (`latency_ms`) | covered |

## What was missing and is fixed here

Before this change, a turn refused before dispatch (no eligible provider, policy router unavailable, policy-pin
unservable, image-limit refusal) wrote **no** `router.upstream` telemetry row — except the policy-pin path, which
wrote a row only when a pin was honoured. Those turns were invisible in the inspector: the #615 session audit found
most errors carried no route attribution, because the refused turn wrote no telemetry row at all.

- Every routing refusal now writes a `router.upstream` row (`internal/proxy/routing_failure_telemetry.go`), with
  `error_class` (`routing_refused`, or `funding_refused` when the funding gate refused), `failure_owner`,
  `upstream_status_code`, `client_app`, `session_id`, `requested_model`, `turn_type`, `strategy`, `decision_reason` and
  `total_latency_ms`. The turn that was refused is no longer silent.
- Image-generation turns (`/v1/images/generations`, `/v1/images/edits`) now record `error_class` and
  `failure_owner` on a failed attempt instead of recording a row with only a status code.
- The inspector now exposes the per-attempt rescue detail, the completion class and the derived refusal class.

## Remaining gap

A **served** image turn is not durably marked. The number of image parts in the inbound request is known only to the
request context (`requestcontext.RequestImageCountFromContext`) and `translate.RoutingFeatures.ImageCount`; nothing
records it. Adding a `image_count` column to `router.model_router_request_telemetry` would fill this, but that
table is upstream-owned (`db/` is "take upstream"), the Weave contract golden requires a paired `weave-os/weave`
change before adding a column, and a fork-only column would need to be reapplied on every upstream sync.
Instead:

- image-driven refusals carry the machine-readable `decision_reason = "image_limit_exceeded"`;
- a refusal of an image turn for another reason is a `routing_refused` / `funding_refused` row like any other and
  cannot be told apart from a text refusal;
- a served image turn is indistinguishable from a served text turn today.

Closing this gap means a schema change to the upstream-owned telemetry table with a paired Weave change, and is
deliberately left to a later, individually owned change.

## Privacy invariants

- The inspector is a read on the existing telemetry tables and projects only machine-safe columns: never prompt,
  never message body, never API key, never credential prefix/suffix, never key hash, never user email, never
  router_user_id, never credential material.
- The handler collapses any machine token that is not a bounded machine code (whitespace, quotes, braces, …) to
  `"other"`, including attempt-level `error_class` and `failure_reason`, and the attempts array is serialized
  only from the backend's explicit allow-list.
- Reader errors return a generic `500`; a nil reader returns `503`. No error text is echoed.
- `session_id` is the client-supplied non-secret correlation id already used by the session-cost endpoint.

## How to read it

```sh
curl -H "Cookie: router_admin_session=<session>" '/admin/v1/debug/calls?since_hours=24&limit=50&status=failed'
```

- `summary` describes the whole filtered window (provider/model), independent of `limit`; `status` narrows the call list.
  `model_distribution` counts turns that chose a model; a refused turn has no served model and is counted only in
  `total_calls` / `failed_unanswered`, never as an empty model.
- `calls[]` lists each turn newest first: `outcome` (`answered` / `failed`), `refusal_class`, `error_class`,
  `failure_owner`, `stop_reason`, `upstream_finish_reason`, `attempts[]`, `rescued`, `answered`, `attempt_count`,
  `status_code`, `latency_ms`, `input_tokens`/`output_tokens`, `requested_model`, `served_model`/`served_provider`,
  `planned_model`/`planned_provider`, `surface`, `endpoint`, `turn_type`, `strategy`, `decision_reason`,
  `predicted_label`, `pin_tier`, `timestamp`, `request_id`, `session_id`.
- A refused turn is a `failed` call with `refusal_class = "router"` and no served model, and an `attempts[]` that is
  empty or holds the pre-dispatch attempts.
- `attempts[]` is the rescue walk, in order, with the model, provider, outcome, error class, failure reason,
  status and latency of every attempt — the evidence for "how far the walk went".

## Boundaries

- Read-only. No daemon, no live provider call, no new table, no writes from the inspector.
- No deployment, no production mutation, no production SQL. The telemetry rows are written by the serving path
  as today; this logbook only reads and reports them.
- Known limitation: the 24 h / 168 h window and the 200-call cap are the inspector's own bounds, not a completeness
  guarantee. `attempts[]` reflects the attempts recorded in `model_router_inference_attempts` for the call in the
  window; a turn whose attempts were written outside the window reports the summary row only.
- A `routing_refused` row has no served model, no tokens and no costs; it is a refusal event, not a served turn.
