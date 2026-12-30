# Auto worker outcome attribution (#405)

Created: 2026-12-30
Last edited: 2026-12-30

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

What is never a serving model: a requested alias, an Auto alias
(`auto`, `router`, `nuri-auto`, `weave-auto`, also qualified like
`402-router/auto`, case-insensitive), a blank or non-label value, or a turn
with a failed HTTP status. A bare HTTP 200 with no model/provider is not
evidence of who wrote the turn. Where evidence is missing or partial the
attribution stays `unknown`, and no single-model credit is earned.

## Operator checklist

1. For each synthetic task, record an opaque `task_id`, the `requested` alias
   (normally `auto`), one row per `submission_revision` **oldest first** (the
   first row is the original revision, the last the final one), `elapsed_ms`
   and `cost_usd` when known (else null). `primary_provider`/`primary_model`
   are optional.
2. Record the checks at each revision: `suite` (`local` or `independent`),
   `kind` (`test`, `ci_infrastructure`, `tool_failure`, `quota`) and `result`
   (`pass` or `fail`).
3. Record each fix round with its `revision` and who made it: `fresh_worker`
   or `reviewer`.
4. For every turn, capture `x-router-decision`, `x-router-model`,
   `x-router-provider`, `x-router-switch-reason` /
   `x-router-fallback-from` when present, plus the HTTP `status`. Leave a
   field out rather than guess.
5. Run the command above. Identical `(task_id, revision)` task rows and
   `(task_id, revision, turn)` turn rows are counted once; conflicting rows,
   unknown revisions and a repeated `task_id` with a different `requested`
   or primary route are rejected.

## Report fields

Per task: requested alias, planned primary route (or unknown), decision
reason, original and final revision, reported serving provider/model set,
per-turn facts keyed by revision and turn (`turn_facts`), attribution
(`single_model`, `switched_models`, `fallback`, `unknown`), outcome
(`passed_uncorrected`, `corrected_by_fresh_worker`,
`corrected_by_reviewer`, `incorrect`, `ci_or_tool_failure`, `unknown`),
independent checks at the final revision, fix rounds by role, elapsed time,
token counts and known cost. A known cost of `0` stays `0`; unknown cost
stays `unknown`.

Outcome and attribution are separate axes: a task can have a passing
independent check and still be `unknown` attribution when a turn reported no
serving model.

## Limits

- No ranking: groups are reported side by side, never ranked per model.
- Single-model credit needs every successful turn to report a concrete
  provider and model; partial coverage, aliases and failed turns earn none.
- Credit (`passed_uncorrected`, `corrected_by_*`) requires an independent
  test **pass at the final revision** and no unaddressed independent failure.
  A failed or missing final independent test yields `incorrect` or `unknown`,
  even when a reviewer fix is recorded. A local pass alone is never
  independent evidence.
- CI infrastructure, tool and quota failures are separated from incorrect
  results; submission results are preserved as recorded.
- Cost is included only when the operator recorded it for every revision of
  the task; the tool does not estimate it.
- There is no live capture path here; assembling the capture is the operator's
  step.
