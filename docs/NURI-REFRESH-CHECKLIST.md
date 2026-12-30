# Model refresh checklist

One offline command that composes the evidence the existing refresh tools already wrote and answers "is the catalog refresh done, and what is left?" It is the automation of the [model-catalog-sync skill](../.agents/skills/model-catalog-sync/SKILL.md) (#388), building on the discovery findings (#375), the coverage report and the per-binding probe (#382). It runs no discovery, probe, benchmark, scoring or release itself, makes no network call and writes nothing but its two reports.

## Command

```sh
python3 scripts/nuri_refresh_checklist.py \
  --as-of 2026-12-30T06:00:00Z \
  --discover  /artifacts/findings.json \
  --normalize /artifacts/coverage.json \
  --reconcile /artifacts/lifecycle.json \
  --probe     /artifacts/probes.json \
  --benchmark /artifacts/evaluation.json \
  --simulate  /artifacts/simulation.json \
  --compare   /artifacts/metrics.json \
  --publish   /artifacts/release.json \
  --json-out  /artifacts/refresh-checklist.json \
  --markdown-out /artifacts/refresh-checklist.md
python3 -m unittest scripts.test_nuri_refresh_checklist
```

Every step file is optional. An omitted or absent file is `missing`, never `pass`; an explicitly supplied path that does not exist is also `missing` with reason `file not found`, and the report is still written. Omit `--as-of` to use the current time; pass it to replay a report byte for byte. `--max-age-hours` (default 24) must be a finite positive number and decides staleness: older or future evidence is `stale`. Undated evidence cannot pass. All timestamps are compared in UTC, so an offset such as `+02:00` is converted, not ignored.

Exit code `0` only when every step passed, `3` when any step is review, failed, missing or stale, `2` on a usage or input error.

## Steps and their producers

| Step | Producer | Pass means |
| --- | --- | --- |
| discover | `go run ./cmd/model-discovery --json findings.json` | Every listed provider has a provider id and status `listed`; the snapshot is fresh. |
| normalize | `python3 scripts/nuri_model_coverage.py --json-out coverage.json` (#403) | Complete, with unique endpoint/model pairs, totals matching individual offers and a link to the supplied discovery snapshot (`inputs.findings_sha256`), no `needs_review`, `unpriced` or `unknown_listing` offers, no unexpected or non-listed endpoints. |
| reconcile | `python3 scripts/nuri_model_lifecycle.py` JSON summary, plus an operator-supplied `pull_request` block from `gh pr view` | The summary has a fresh `generated_at`, no outstanding decisions, all counts are non-negative integers (`retired` and `pool_rows_removed` included: a present-but-malformed value such as `"2"` or `null` is `failed`, never silently ignored), and the lifecycle pull request is not blocked: `state` is `merged`, or `open` with `draft: false` explicitly, `mergeable: mergeable`, `checks: passing` and `review_required: false`. A summary that reports activity (`bound`/`folded`/`offered`/`retired`/`pool_rows_removed`) without a `pull_request` block is `review`. A zero-activity summary expects no pull request. |
| probe | Per-binding evidence from `scripts/nuri_binding_probe.py --samples` (#382) | Both input hashes match the inventory. Every deployment binding has exactly one fresh `served` row whose `verified_served` matches the request. The step also reports `selected_vs_served` (`matched`, up to five `mismatched` `{binding, selected, served, result}` entries and the unbounded `mismatched_total`), built from the producer's `requested` and `observed` identities: a row is matched only when the observed identity equals the request or a served row's producer-shaped `alias_evidence` attestation (`build_id` token and 64-hex `settings_sha256`) covers the difference, so a spoofed `observed` or malformed `alias_evidence` never passes; rows that never served (`unavailable`) or are `stale` are not mismatches; a mismatch never passes. |
| benchmark | `python3 bench/nuri/eval_model.py --output evaluation.json` | Three distinct judge IDs, three scores per answer, no errors, `promotion_proof.promotion_passed` and `anti_collapse_passed`, fresh. |
| simulate | `python3 bench/nuri/baseline.py` (`nuri-baseline-v1`) | A fresh router replay includes one successful model result per request. A scorer-only run needs review. |
| compare | JSON with `generated_at`, `current`, `baseline` and `candidate` metrics (input shape of `bench/nuri/gates.promotion_gate`), plus comparability evidence | `bench/nuri/gates.promotion_gate` keeps the candidate (fails closed on missing, NaN or infinite values). The three sides must be comparable: `holdout_sha256` resolves per side (the side's own value, else the top-level one) and all three sides must resolve to the same digest, and `tasks` and `judge_models`, when present, must agree. `tasks` must be a non-negative integer and every `judge_models` entry a non-empty string; a present-but-malformed value (a string where an integer or a list belongs, a negative count or a non-string judge entry) is flagged, never dropped. `changes` reports candidate/baseline/current and the `vs_baseline`/`vs_current` deltas for `quality_cost_score` and `p95_ms`. |
| publish | Release record | `dry_run: false`, a released `version`/`tag`, `status: released`, and a fresh date. |

The checklist reads these files; it does not own a catalog, a scorer or a scheduler. A missing input stays visible even when its producer is still under development. The judge IDs reflect the requested panel. They cannot prove which upstream models answered.

### Lifecycle pull request blockage

The lifecycle actor opens one pull request per changed run and its stdout summary carries no PR state. Record that state offline and add it to the reconcile JSON under `pull_request`; the checklist makes no API call:

```sh
# operator-run, once per lifecycle PR; saved next to the actor summary
gh pr view <number> --json number,state,isDraft,mergeable,statusCheckRollup,reviewDecision \
  > /artifacts/lifecycle-pr.json
```

Normalise it into the reconcile document as `{"number": 414, "state": "open", "draft": false, "mergeable": "mergeable", "checks": "passing", "review_required": false}` (`state` is `open`, `merged` or `closed`; `checks` is `passing`, `failing`, `pending`, `none` or `unknown`; `mergeable` is `mergeable`, `conflicting` or `unknown`). Only `merged`, or an `open` PR with `draft` explicitly `false`, is `mergeable`, has `checks: passing` and `review_required: false`, is clear. An absent, `null` or non-boolean `draft` (a `"true"` string, `1`) is not a clear draft state and stays `review`. Anything else is `review` with the blockage as the reason. A lifecycle run with activity but no `pull_request` block is `review` (`lifecycle PR state not supplied; blockage unknown`), never `pass`; a run with no activity expects no pull request and can pass the PR check. The workflow notes that a PR opened with the job's own token starts no check run, so a fresh `open` PR normally reports `checks` `pending` or `none` until checks are re-run — that is a blockage to clear, not a pass.

### Comparable baseline

A comparison passes only when the three sides were measured on the same basis. Carry `holdout_sha256` and, when known, matching `tasks` and `judge_models`. The holdout resolves per side (the side's own value, else the shared top-level one) and all three sides must resolve to the same digest: an unresolved side is missing holdout evidence, never assumed comparable. Missing holdout evidence is `review` (`comparison not comparable: no holdout evidence`); differing holdout, task count or judge panel each name the difference. A present-but-malformed `tasks` or `judge_models` value (a string where an integer or a list belongs) is flagged as malformed instead of being dropped, so it stays `review`. Old compare inputs without this evidence are still read, but stay `review`, never `pass`.

A step never passes on a dry run, a skipped row, an unknown schema, a stale or undated report, or on inventory alone: `counts.measured`, `counts.provisional`, `counts.unknown` and `counts.verified_fold` (plus legacy `awaiting_measurement`) are reported as `inventory` in the step detail and are not health. Legacy `awaiting_measurement` outcomes from older coverage reports remain accepted as inventory. Coverage's `evaluation_plan` is offline advice for the benchmark step; it never proves service or replaces a fresh `--benchmark` report, planned-only or review rows stay visible, and `provisional` copied skills are never treated as measured.

## States

| State | Meaning | Next action |
| --- | --- | --- |
| `pass` | Fresh evidence meets the step's contract. | None. |
| `review` | A person decides: an unconfirmed drop, an unpriced offer, a lost comparison, an incomparable comparison, an unattributed answer, a blocked lifecycle PR, an unlinked or undated report. | Read the linked evidence; the checklist never binds, enables or promotes. |
| `failed` | The evidence exists and contradicts the step, is dry-run, malformed or has no rows. | Fix the input, rerun the producer, rerun the checklist. |
| `missing` | No file was supplied, or the supplied path does not exist. | Run the producer in the table above. |
| `stale` | Older than `--max-age-hours`, dated in the future, or missing a required timestamp. | Regenerate the evidence; an old report never proves readiness. |

The report's `verified_served` is always `null` and `release_ready` is always `false`: this offline report cannot establish which binding answered a live request and cannot certify a release. `overall` is `pass` only when all eight steps passed, `review` when the rest are review, otherwise `failed` (or `missing` with no inputs at all).

## Triggers

- Daily, after the 05:30 UTC lifecycle run: discover, normalize, reconcile. Review `needs_review` and `unpriced` by hand.
- Weekly: add benchmark, simulate and compare. Investigate any changed winner before editing the pool.
- On change: after a provider change, an upstream merge or a failed maintenance run, run all eight. After a release, add publish.
- After any trigger: regenerate evidence first. The checklist never reuses yesterday's file as today's proof.

## Safe rerun and rollback

The checklist is read-only: it writes only `--json-out` and `--markdown-out` and refuses a path that is also an input. Rerun with the same files and the same `--as-of` and the JSON is byte-identical (sorted steps, sorted keys, SHA-256 per input). There is nothing to roll back; to undo a refresh, revert the pull request the lifecycle actor opened, as before.

## Tests

`scripts/test_nuri_refresh_checklist.py` is offline and stdlib only. It covers the clean pass, a missing step, an explicitly supplied nonexistent path, missing inputs, stale and future-dated evidence, UTC offset handling, rejected NaN/Inf age limits, dry-run benchmark, simulate and publish, failed listings, discovery rows without a provider id, coverage schema without `complete`/`counts`, coverage not linked to discovery, coverage linked to a stale snapshot, incomplete and attention coverage outcomes, unexpected and non-listed endpoints, inventory counts, unattributed and all-unavailable probe rows, selected versus served bindings (matched and mismatched identities, including observed-provider substitution, a spoofed `observed` identity that never matches, a trusted alias attestation that does, `unavailable`/`stale` rows excluded from mismatches and the unbounded `mismatched_total`), empty benchmark results and the real promotion proof fields, an old reconciliation, lifecycle pull-request blockage (draft, conflicting, failing/pending/none checks, review required, closed, unknown state, unreadable block) and a healthy open/merged PR, a missing PR block for activity versus no activity, malformed or null `retired`/`pool_rows_removed` counters, preference-only and stale simulation, a failed release record, a changed winner and non-finite compare metrics, changes from baseline and incomparable sides (missing holdout, holdout resolved per side, differing holdout/tasks/judges, malformed tasks/judges), deterministic replay and the exit codes.

## Limits and remaining work

- The offline verifier (#382) needs samples from a separate collector. Its dry-run plan cannot pass. Bare rows can diagnose errors but cannot establish full coverage. Folded aliases share a binding, and `global_only` entries stay outside the deployment plan.
- Coverage (#403) writes no timestamp. The normalize step takes its freshness from the discovery snapshot only while `inputs.findings_sha256` matches the supplied `--discover` file; without that link it is `review`, never green on its own.
- The lifecycle summary and comparison need a producer-supplied `generated_at` to pass. An undated summary stays in `review` even if all decisions are resolved or the candidate wins. Regenerate the evidence when the producer supports timestamps.
- The lifecycle PR block and the compare comparability fields have no producer yet: the operator records the PR with `gh pr view` and composes the compare document from `eval_model` / `baseline` output (both carry `holdout_sha256`). Until they are supplied, reconcile and compare stay in `review` when they otherwise would pass; no code path invents that evidence.
- No producer writes the dated release record the publish step expects (`deploy/nuri/release.py` writes `current.json` with `tag`/`sha`/`image`/`stack` and no date or `dry_run`), so publish stays `failed` or `review` until one does.
- No step writes to the catalog, pool, serving defaults or credentials. No deployment, paid probe or merge is triggered.
