# Nuri upstream comparison runner (#432, #387)

Created: 2026-12-30
Last edited: 2027-01-01

A tightly scoped, resumable **upstream arm** for #387: it sends the checked-in
synthetic repository tasks to the official hosted router and grades the replies
offline. It is a separate file from the offline planner in #472:

- `bench/nuri/upstream_runner.py` — the runner (`plan` and `run` subcommands).
- `bench/nuri/tests/test_upstream_runner.py` — 62 offline unit tests, fake
  transport only, no key and no network.

No live run is performed by this change, no production setting changes, and no
spending authority is granted. Nothing here is a quality claim about any model.

## Scope and pinned target

| Item | Value | Pinned in |
| --- | --- | --- |
| Endpoint | `https://router.weaveos.com/v1/chat/completions` only | `HOSTED_BASE_URL` in `install/install.sh` |
| Routing model | `weave-auto` | `ModelAutomatic` in `internal/router/routing_model.go` |
| Auth header | `X-Weave-Router-Key` from an operator local file | `RouterKeyHeader` in `internal/auth/request_token.go` |
| Redirects | refused, never followed | `NoRedirectHandler` in the runner |
| Tasks | 6 synthetic tasks in `bench/nuri/repo_tasks/tasks.json` | merged #385 pilot |
| Oracles | data-only exact checks in `repo_tasks.py` | merged #385 pilot |

The runner sends `stream: false`, `temperature: 0`, `max_tokens: 1024`, one
message, no tools, no judges, no retries and no fallback. Tasks are ordered by a
seeded hash (`syn-<seed>-<task_id>-t<trial>`); the same seed and manifest give a
byte-identical `plan_sha256`.

## Commands

Offline plan (no key, no network, no spend):

```sh
python3 bench/nuri/upstream_runner.py plan --request-ceiling-usd 0.05
```

Bounded and resumable run (written to an operator path outside the repository):

```sh
python3 bench/nuri/upstream_runner.py run \
  --key-file ~/.config/nuri/upstream-runner.key \
  --ledger ~/nuri-upstream-ledger.json \
  --report-out ~/nuri-upstream-report.json \
  --allow-requests 6 --allow-cost-usd 0.30 --request-ceiling-usd 0.05 \
  --timeout-seconds 60 --deadline-seconds 600 \
  --attest-credits-only
```

The key file must be a regular file outside the repository, mode `0600`, one
printable token. The runner never prints it and never writes it to the ledger or
report. Re-running the same command with the same ledger is a resume: completed
attempts are not re-sent.

`--ledger` and `--report-out` must also stay outside the repository, and none of
`--report-out`, `--ledger` and `--key-file` may alias another through the same
path, a symlink or a hardlink; the run refuses with `status: error` before the
key is read. An existing ledger is loaded and validated before the preflight GET
sends the key anywhere, so a corrupt or mismatched ledger refuses the run with
zero requests of any kind.

## `--allow-cost-usd` is an estimate gate, not a hard cap

`--allow-cost-usd` gates **dispatch** on per-request ceiling estimates. Before
each attempt the runner checks `charged_usd + in-flight reservations +
request-ceiling-usd <= allow-cost-usd`; it cannot see the real price of an
attempt until the reply arrives. So **a single reconciled attempt can overshoot
the allowance**: with `--allow-cost-usd 1.00 --request-ceiling-usd 0.05`, a reply
whose `x-router-cost-usd` is `5.00` is charged `5.00` and the run then aborts
with `cost_ceiling_exceeded`. The ceiling check runs before any other reply
handling (including a 200 `error` envelope), so the overshoot is bounded to that
one attempt, and the ledger records the reconciled value as-is rather than
clamping it. **The console spend cap on the key is the only hard bound**; set it
to the same `--allow-cost-usd` before running.

## Spending guards (what #432 asked for)

1. **Default zero spend.** Without `--allow-requests` and `--allow-cost-usd` (both
   default `0`) the run reports `budget_exhausted` with `no_run_allowance` and
   makes no request at all, not even the preflight GET.
2. **Explicit run-specific allowance.** `--attest-credits-only` is required; the
   allowance is per run, never inferred from an issue or a past pilot.
3. **Worst-case bound before dispatch.** `requests × request-ceiling-usd` must fit
   inside `--allow-cost-usd`, else the run refuses with
   `allowance_below_worst_case` before creating a ledger. This is an estimate
   gate: see "`--allow-cost-usd` is an estimate gate, not a hard cap" above for
   the single-attempt overshoot it cannot prevent.
4. **Reservation before the call.** `_claim_entry` writes `state: in_flight` and
   `reserved_usd` to the ledger under `flock` and fsyncs it **before** the HTTP
   call. The next claim counts settled `charged_usd` plus every `in_flight`
   `reserved_usd` plus its own ceiling against the allowance.
5. **Unknown attempts stay charged.** A failed, malformed, timed-out, redirected
   or crash-interrupted attempt is charged at its reservation ceiling with
   `cost_status: unknown`. A reconciled `x-router-cost-usd` header charges the
   actual value instead; `reserved_usd` and `charged_usd` are separate fields.
6. **Fail closed on funding signals.** HTTP 402, 401/403, 429 and any other
   non-200 abort the run after the first failing attempt; a 200 whose reconciled
   cost exceeds `request-ceiling-usd` aborts with `cost_ceiling_exceeded`, and
   that check runs before the `error`-envelope branch so a priced failure cannot
   bypass it. A 429 stores a bounded numeric `Retry-After`; nothing is retried
   automatically.
7. **Preflight fails closed.** The run dispatches only when
   `funding_guard.subscription_pool_empty is true`. A transport error, timeout,
   404, 500 or unparseable pool leaves it unset and aborts with
   `subscription_pool_unverified` (401/403 with `auth`, a non-empty pool with
   `subscription_pool_not_empty`) after exactly one GET and zero POSTs.
7. **Bounded time.** `--timeout-seconds` (1–120) is the per-request socket
   timeout; `--deadline-seconds` (1–3600) stops the loop before the next dispatch.
8. **One run per ledger.** A whole-run lock refuses a second concurrent run on
   the same ledger (`ledger is in use by another run`), so crash recovery cannot
   mark another live process's attempt interrupted. A crash-interrupted attempt is
   `interrupted`, keeps its charge, and is only retried with `--retry-interrupted`.
9. **Budget exhaustion is separate from quality.** `status: budget_exhausted`
   plus `budget.budget_exhausted: true` and `abort_reason`; `quality` still reports
   any completed trials and their pass rate.
10. **`complete` means every entry completed.** Terminal status is derived from
    the ledger entries, not from the loop finishing: `complete` (exit 0) only
    when every entry is `completed`; any `failed` entry gives `status: failed`
    with `abort_reason: entries_failed`, any interrupted entry `interrupted`, and
    any unattempted entry `incomplete` — all exit 2. A completed reply that
    fails its grade is still `completed`; grading is reported under `quality`.
11. **No raw replies, no secrets.** The ledger and report store fixed-shape
    metadata only: `finish_reason`, token `usage`, `latency_ms`, attribution
    (`requested`, `served_model`, `provider`, `fallback_from`), a grade with check
    names and failures, and cost. Reply content never reaches either file, and a
    reply is only parsed as JSON data — outputs are never executed. Any
    upstream-supplied token (`x-router-model`, `x-router-provider`,
    `x-router-fallback-from`, the envelope `model`, `finish_reason`, grade check
    names) that contains the run key, in whole or inside a longer value and
    regardless of case, is dropped to `null` before it reaches the ledger, the
    report or stdout.

## Funding guard: evidence and limitations

Weave credits are spent at the hosted router; the run key is a routing key, so
the client cannot pin the funding source. Measured evidence in this repository:

- `GET /v1/subscriptions/pool` (preflight, one read-only GET with the run key)
  lists the key owner's subscription candidates (`internal/api/subscriptions/accounts.go`).
  Only a 200 with an empty list lets the run dispatch. A non-empty pool aborts
  the run with `subscription_pool_not_empty` because included subscription quota
  could fund attempts before credits; 401/403 abort with `auth`; a transport
  error, timeout, any other status or an unparseable body aborts with
  `subscription_pool_unverified`.
- The balance gate in `internal/server/middleware/balance_check.go` refuses when
  prepaid credits are depleted, and `admittedWithoutCredits` can bypass the
  credit path only through installation settings the caller cannot read.
- Funding choice is server-side per attempt (`AuthorizeFunding` in
  `internal/credentials/funding_authorizer.go`); no client header requests
  credits only.
- Funding labels (for example `funded by ...`) arrive after spend and are not
  delivered for non-streaming `/v1/chat/completions`.

Limitations and blockers, repeated in every report under `limitations`:

1. No routing-key `/v1` endpoint exposes the prepaid balance, the key spend cap,
   `weave_credit_inference_enabled`, BYOK key state or an override; `/admin/v1`
   needs admin authentication. A non-empty pool and a 402 are refusals, not a
   proof that earlier spend came only from credits.
2. The per-request USD ceiling is an operator-supplied conservative bound; the
   upstream price list is not exposed on `/v1`, so the runner cannot derive it.
   `--allow-cost-usd` gates dispatch on that estimate and a single reconciled
   attempt can overshoot it by up to the full served cost.
3. **Operator prerequisite:** set the key's spend cap in the console to the same
   `--allow-cost-usd`, leave BYOK off for this key, and confirm no top-up is
   queued. The runner cannot read or enforce the cap at the paying route; the
   console spend cap is the only hard bound on spend.
4. Treat a run as valid only when the pool was empty, the report shows
   `charged_usd <= allow_cost_usd`, and every completed entry is `reconciled` or
   explicitly `unknown`.
5. The router's funding dry run, `GET /validate/funding/{messages,responses,chat}`
   with the run key, proves admission only: it returns exactly `{"servable": true}`
   when the balance and funding gates would let that surface's request through,
   and a 402 refusal otherwise (`internal/api/admin/validate.go`, registered in
   `internal/server/server.go`). It carries no `overage_enabled`,
   `max_turn_cost_usd` or `funding_source` because the router has no server-side
   fact for any of them: no overage setting is recorded, no per-turn cost ceiling
   is enforced after admission (`internal/billing/README.md`, "No per-turn cost
   ceiling"), and the paying credential is chosen per attempt during dispatch.
   A runner that requires those four fields must fail closed on the servable-only
   body; the dry run existing for `chat` does not unblock a live matched
   comparison. `internal/api/admin/validate_funding_dry_run_test.go` pins the body
   so none of those fields can be added without a failing test.

## Report and #472 compatibility

The report is `nuri_upstream_report_v1`: `status`, `abort_reason`, `plan_sha256`,
`funding_guard`, `budget` (`allow_requests`, `allow_cost_usd`,
`request_ceiling_usd`, `worst_case_usd`, `reserved_usd`, `charged_usd`,
`reconciled_usd`, `unknown_usd`, `budget_exhausted`), `quality` (`completed`,
`failed`, `interrupted`, `unattempted`, `passed`, `pass_rate`,
`missing_served_model`, `missing_usage`, `by_task`) and `entries`.

#472 (`bench/nuri/comparison_plan.py`, `nuri_paired_plan_v1`) owns the paired
Auto vs pinned-open plan and shares no file with this runner. Its trial rows read
`cost_usd` (nullable, never imputed to 0) and `served_model` (literal `unknown`
fails closed); this runner's entries expose `task_id`, `trial`, `cost_usd` and
`attribution.served_model` with null for unknown, so a later adapter maps
`served_model or "unknown"` and leaves an unreconciled cost null.

## Tests

```sh
python3 -m unittest bench.nuri.tests.test_upstream_runner
```

Covers: offline deterministic plan and seeded order, zero-spend default,
attestation and key-file guards, worst-case allowance refusal, non-empty or
unauthenticated subscription pool, pre-dispatch reservation and persistent
ledger, resume without resending, payment/auth/quota/redirect/timeout/cost
ceiling aborts, deadline and whole-run lock, interrupted charge retention,
corrupt ledger refusal, and proof that the key and raw reply never reach the
report or ledger and that reply content is never executed.

The `ReviewDefectTests` class pins the independent review's findings with
synthetic reproductions: the ceiling check on 200 `error` envelopes, the
fail-closed preflight (timeout, network error, 404, 500, unparseable body, each
with zero POSTs), the documented single-attempt overshoot, `complete` only when
every entry completed, key redaction from attribution headers, the envelope
model and `finish_reason`, same-path/symlink/hardlink aliasing across
`--report-out`, `--ledger` and `--key-file`, outside-repository enforcement for
ledger and report, ledger validation before the preflight GET, and persisted
grown allowances on resume.

## Remaining risks

- The credits-only guarantee rests partly on operator attestation and the console
  spend cap; until the router exposes a key-readable balance and funding
  provenance, an accusation of mixed funding can only be bounded, not eliminated.
- A platform `timeout` is charged at the ceiling; if the router bills less, the
  ledger overstates spend (never understates).
- 30 planned requests is a hard cap; a larger comparison needs a separate seeded
  plan and ledger.
