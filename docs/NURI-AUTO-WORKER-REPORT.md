# Auto worker outcome attribution (#405)

Created: 2026-12-30
Last edited: 2026-12-30

Offline, read-only report that says whether Auto worker tasks finished without
correction and which provider/model actually served each turn. It joins one
synthetic task to its per-turn router headers and PR revisions using opaque
local IDs, and separates the requested alias, the initial selection, the
verified serving route, fallback and unknown attribution. It never calls the
network, runs inference, writes a score, changes routing or records prompts,
completions, credentials or private identifiers.

## Reproduce

```sh
python3 bench/nuri/auto_worker_report.py --capture bench/nuri/auto_worker_capture_example.json
python3 bench/nuri/auto_worker_report.py --capture bench/nuri/auto_worker_capture_example.json --json
python3 -m unittest bench/nuri/tests/test_auto_worker_report.py -v
```

The example capture is synthetic; its provider and model names are authored
placeholders, not catalog entries.

## Evidence source (what is actually verified)

The router already emits the per-turn evidence as response headers
(`docs/ENDPOINTS.md`): `x-router-decision` (the original pick),
`x-router-model` (the model that served the turn), `x-router-provider`,
`x-router-switch-reason` (`fallback` means a different model served in place
of the original pick) and `x-router-fallback-from`. This tool consumes exactly
those captured values and nothing else.

What it cannot verify: the headers are the router's own report of what it
dispatched, not provider attestation. A **requested alias is never a serving
model** (a turn whose `x-router-model` is missing, equal to the requested
alias, or an Auto alias has unknown attribution), and a bare HTTP 200 is not
evidence of who wrote the turn. Where evidence is missing or ambiguous the
attribution stays `unknown`.

## Operator checklist

1. For each synthetic task, record an opaque `task_id`, the `requested` alias
   (normally `auto`), `submission_revision`, `elapsed_ms`, `cost_usd`,
   `input_tokens` and `output_tokens` when known (else null).
2. Record the checks at the revision: `suite` (`local` or `independent`),
   `kind` (`test`, `ci_infrastructure`, `tool_failure`) and `result`.
3. Record each fix round with its `revision` and who made it: `fresh_worker`
   or `reviewer`.
4. For every turn, capture `x-router-decision`, `x-router-model`,
   `x-router-provider`, and `x-router-switch-reason` /
   `x-router-fallback-from` when present. Leave a field out rather than guess.
5. Run the command above. Replaying the same capture counts each
   `(task_id, submission_revision)` once.

## Report fields

Per task: requested alias, initial selection, verified serving provider/model
set, attribution (`single_model`, `switched_models`, `fallback`, `unknown`),
outcome (`passed_uncorrected`, `corrected_by_fresh_worker`,
`corrected_by_reviewer`, `incorrect`, `ci_or_tool_failure`, `unknown`),
independent checks at the submission revision, fix rounds by role, elapsed
time, token counts and known cost. Unknown cost stays `unknown`.

Outcome and attribution are separate axes: a task can have a passing
independent check and still be `unknown` attribution when no turn reported a
serving model.

## Limits

- No ranking: groups are reported side by side, never ranked per model.
- Mixed-model tasks (switched or fallback) are reported apart from single-model
  tasks and never compared against them per model.
- A local pass alone is not an independent check and is reported as `unknown`
  outcome.
- CI infrastructure and tool failures are separated from incorrect results.
- Cost is included only when the operator recorded it; the tool does not
  estimate it.
- There is no live capture path here; assembling the capture is the operator's
  step.
