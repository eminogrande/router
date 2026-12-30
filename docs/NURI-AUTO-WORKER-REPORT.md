Created: 2026-12-30
Last edited: 2026-12-30

# Auto worker outcome attribution (#405)

Offline, read-only report that says whether Auto worker tasks finished without
correction and which provider/model the router reported serving each turn. It
joins one synthetic task to its per-turn router headers and PR revisions using
opaque local IDs, and separates the requested alias, the planned primary
route, the reported serving route, fallback and unknown attribution. It never
calls the network, runs inference, writes a score, changes routing or records
prompts, completions, credentials or private identifiers.

## Reproduce

```sh
python3 bench/nuri/auto_worker_report.py --capture bench/nuri/auto_worker_capture_example.json
python3 bench/nuri/auto_worker_report.py --capture bench/nuri/auto_worker_capture_example.json --json
python3 -m unittest bench/nuri/tests/test_auto_worker_report.py -v
```

The example capture is synthetic; its provider and model names are authored
placeholders, not catalog entries. There is no `--md-out` flag, so the report
can never overwrite the capture it reads.

## Evidence source (what is actually verified)

The router already emits the per-turn evidence as response headers
(`docs/ENDPOINTS.md`): `x-router-model` (the model the router dispatched),
`x-router-provider`, `x-router-switch-reason` (`fallback` means a different
model served in place of the original pick) and `x-router-fallback-from`
(which may name a **provider**, so it is used only as a fallback signal,
never as a model). `x-router-decision` is a decision **reason**
(`session_pin`, `route_selection`, `fallback`, ...), not a model.

These headers are the router's own report of what it dispatched, **not
provider attestation**. The report labels this `router_reported_dispatch`.
The planned primary route is not in the headers; it comes only from the
optional `primary_provider`/`primary_model` fields (trusted correlated
metadata), and is `unknown` when absent.

What is never a serving model: a requested alias, a routing model of the
router's own catalog, a legacy alias, a blank or non-label value, or a turn
with a failed HTTP status. The routing models are the names in
`internal/router/routing_model.go` (`weave-auto`, `weave-auto-beta`,
`weave-auto-efficient`, the HMM/Qwen/decision classifiers); the report reads
them from that Go source, so a new routing model is rejected without a second
edit here. A routing model is a routing choice, never the identity that served
a turn. The legacy aliases are `auto`, `router` and `nuri-auto`. Qualified
(`402-router/weave-auto`) and case-folded (`WEAVE-AUTO-BETA`) forms count as
the same alias, and the same list applies to the planned primary route. A turn
needs an **explicit** integer 2xx `status` to count as served; an absent
status is `unknown`, not success, and a bare HTTP 200 with no model/provider
is not evidence of who wrote the turn.

The whole task is `unknown` (with an `unknown_reason`) when any turn failed
or is unknown, any revision has no turns, or a revision's turn indices do
not run `0..n-1` without a gap. In those cases the report still lists the
routes that were verified, but the task earns no single-model credit. The
planned primary route is likewise `unknown` unless both `primary_provider`
and `primary_model` are present and the model is not the requested alias or a
routing model of the router's catalog.

`single_model` means exactly one reported serving identity across the
captured turns. It is **never** proof that the primary route was selected,
and never proof that no fallback occurred: a rescue on the first turn may
carry no `x-router-switch-reason` / `x-router-fallback-from` markers, so it
is indistinguishable from an un-rescued primary turn. The report does not
infer a rescue from a model or provider name mismatching the planned primary
(or from a match with it); only an explicit fallback marker on a turn moves
attribution off `single_model`.

## Capturing turns from a consenting Pi pilot

Turn rows can be produced by the opt-in, measurement-only Pi extension in
`bench/nuri/pi_route_evidence` (issue #434). It is loaded explicitly for one
pilot worker process (`pi -e ./bench/nuri/pi_route_evidence/extension.mjs`),
is inert unless its `NURI_ROUTE_EVIDENCE_*` env is set, reads only Pi's
`after_provider_response` / `turn_end` events, and writes one content-free
`turns[]` row per assistant turn to a caller-owned channel. It never reads
prompts, answers or session files, never appends to a Pi session, and never
changes Pi, the default 402 Router plugin or any other client.
`bench/nuri/pi_route_evidence/assemble_capture.py` joins those rows with
operator-authored task rows into a `nuri_auto_capture_v1` capture and refuses
any evidence row carrying a non-allowlisted key. The capture it writes is the
report's own normalized shape, so an extra key inside a task row's
`checks[]`/`fixes[]` is dropped and never reaches the file. The extension
fails closed for a child process (`PI_SUBAGENT_CHILD`) and inside a threaded
orchestrator (`T3CODE_THREAD_ID`, unless `NURI_ROUTE_EVIDENCE_SINGLE_PROCESS=1`
is set explicitly), so an inherited opt-in cannot produce colliding turn rows.
It does not relax anything
above: a 2xx is never proof that a turn completed or that no fallback
happened, a retry inside one turn leaves the turn `unknown`, and outcomes
still come only from the operator's checks.

## Operator checklist

1. For each synthetic task, record an opaque `task_id`, the `requested` alias
   (normally `auto`), one row per `submission_revision` **oldest first** (the
   first row is the original revision, the last the final one), `elapsed_ms`
   and `cost_usd` when known (else null). `primary_provider`/`primary_model`
   are optional.
2. Record the checks at each revision: `suite` (`local` or `independent`),
   `kind` (`test`, `ci_infrastructure`, `tool_failure`, `quota`) and `result`
   (`pass` or `fail`). The rows of a task are the **submission order** (oldest
   first); the report never sorts revisions lexically, so `r10` is the last
   revision when it is the last row.
3. Record each fix round with its `revision` and who made it: `fresh_worker`
   or `reviewer`.
4. For every turn, capture `x-router-decision`, `x-router-model`,
   `x-router-provider`, `x-router-switch-reason` /
   `x-router-fallback-from` when present, and the HTTP `status` as an
   integer. Leave a field out rather than guess; a turn without a status
   makes the task `unknown`. Number turns `0, 1, 2, ...` per revision and
   record at least one turn for every revision.
5. Run the command above. Identical `(task_id, revision)` task rows and
   `(task_id, revision, turn)` turn rows are counted once; conflicting rows,
   unknown revisions and a repeated `task_id` with a different `requested`
   or primary route are rejected. `status` must be null or an integer HTTP
   status, token counts null or non-negative integers, and every other
   label must start and end with a letter or digit and contain only
   letters, digits and `. _ / : + @ -` so no markdown or HTML can reach the
   report.

## Report fields

Per task: requested alias, planned primary route (or unknown), decision
reason, original and final revision, reported serving provider/model set,
per-turn facts keyed by revision and turn (`turn_facts`), attribution
(`single_model`, `switched_models`, `fallback`, `unknown`), the
`unknown_reason` (`failed_turn`, `unknown_turn`, `revision_without_turns`,
`turn_index_gap`; null when attributed), outcome
(`passed_uncorrected`, `corrected_by_fresh_worker`,
`corrected_by_reviewer`, `incorrect`, `ci_or_tool_failure`, `unknown`),
every validated check (`revision`, `suite`, `kind`, `result`) and fix
(`revision`, `by`) in submission order, fix rounds by role, elapsed time,
token counts and known cost. A known cost of `0` stays `0`; unknown cost
stays `unknown`. The check and fix records keep the infrastructure facts
visible next to the verdict: a task that is `incorrect` because its final
independent test failed still shows the CI/tool failure recorded beside it.

Outcome and attribution are separate axes: a task can have a passing
independent check and still be `unknown` attribution when a turn reported no
serving model.

## Limits

- No ranking: groups are reported side by side, never ranked per model.
- Single-model credit needs every turn of every revision to report an
  explicit 2xx status with a concrete provider and model, with turn indices
  `0..n-1` per revision. A failed turn, a turn without a status, partial
  coverage, aliases and gaps earn none.
- Credit (`passed_uncorrected`, `corrected_by_*`) requires an independent
  test **pass at the final revision**. A failed final independent test is
  `incorrect`, even when a CI/tool/quota failure is recorded as well: a wrong
  result is never hidden behind an infrastructure failure. A missing final
  independent test yields `unknown`. A local pass alone is never independent
  evidence.
- A correction needs a fix **after** the last failed revision in submission
  order. A fix that came before the failure (or at the failing revision)
  corrects nothing, so the task stays `incorrect`: `r1` fix, `r2` independent
  fail, `r3` independent pass is not a correction.
- CI infrastructure, tool and quota failures are separated from incorrect
  results; submission results are preserved as recorded. Only a check with
  kind `ci_infrastructure`, `tool_failure` or `quota` **and** `result: fail`
  makes an outcome `ci_or_tool_failure` — a pass with one of those kinds is
  not a failure.
- Fix rounds are counted once per distinct `(revision, by)`; a cumulative
  capture that repeats a later fix in an earlier row counts it once.
- Cost is included only when the operator recorded it for every revision of
  the task; the tool does not estimate it.
- There is no live capture path here; assembling the capture is the operator's
  step.
