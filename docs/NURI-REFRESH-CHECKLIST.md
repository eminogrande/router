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

Every step file is optional. An omitted or absent file is `missing`, never `pass`. Omit `--as-of` to use the current time; pass it to replay a report byte for byte. `--max-age-hours` (default 24) decides staleness: older, in the future or undated evidence is `stale`.

Exit code `0` only when every step passed, `3` when any step is review, failed, missing or stale, `2` on a usage or input error.

## Steps and their producers

| Step | Producer | Pass means |
| --- | --- | --- |
| discover | `go run ./cmd/model-discovery --json findings.json` | Every provider listed; the snapshot is fresh. |
| normalize | `python3 scripts/nuri_model_coverage.py --json-out coverage.json` (#403) | The coverage report is complete with no `needs_review`, `unpriced` or `unknown_listing` offers. |
| reconcile | `python3 scripts/nuri_model_lifecycle.py` JSON summary | Nothing was left for a person. |
| probe | Per-binding probe results (#382). **No producer yet**: the step stays `missing` until it lands. | Every binding has a fresh, attributed terminal result. |
| benchmark | `python3 bench/nuri/eval_model.py --output evaluation.json` | A live evaluation with no errors whose promotion proof held. |
| simulate | `python3 bench/nuri/baseline.py` or `pref_ab.py --write-evidence` | Requests ran and none errored. |
| compare | JSON with `current`, `baseline` and `candidate` metrics | `bench/nuri/gates.promotion_gate` keeps the candidate. |
| publish | Release record | A released `version` with `dry_run: false`. |

The checklist reads these files; it does not own a catalog, a scorer or a scheduler. Where a producer is missing, the report says `missing` and the next action names the command to run.

## States

| State | Meaning | Next action |
| --- | --- | --- |
| `pass` | Fresh evidence meets the step's contract. | None. |
| `review` | A person decides: an unconfirmed drop, an unpriced offer, a lost comparison, an unattributed answer. | Read the linked evidence; the checklist never binds, enables or promotes. |
| `failed` | The evidence exists and contradicts the step, or a dry run stands in for a live result. | Fix the input, rerun the producer, rerun the checklist. |
| `missing` | No file was supplied. | Run the producer in the table above. |
| `stale` | Older than `--max-age-hours`, undated, or dated in the future. | Regenerate the evidence; an old report never proves readiness. |

The report's `verified_served` is always `null` and `release_ready` is always `false`: this offline report cannot establish which binding answered a live request and cannot certify a release. `overall` is `pass` only when all eight steps passed, `review` when the rest are review, otherwise `failed` (or `missing` with no inputs at all).

## Triggers

- Daily, after the 05:30 UTC lifecycle run: discover, normalize, reconcile. Review `needs_review` and `unpriced` by hand.
- Weekly: add benchmark, simulate and compare. Investigate any changed winner before editing the pool.
- On change: after a provider change, an upstream merge or a failed maintenance run, run all eight. After a release, add publish.
- After any trigger: regenerate evidence first. The checklist never reuses yesterday's file as today's proof.

## Safe rerun and rollback

The checklist is read-only: it writes only `--json-out` and `--markdown-out` and refuses a path that is also an input. Rerun with the same files and the same `--as-of` and the JSON is byte-identical (sorted steps, sorted keys, SHA-256 per input). There is nothing to roll back; to undo a refresh, revert the pull request the lifecycle actor opened, as before.

## Tests

`scripts/test_nuri_refresh_checklist.py` is offline and stdlib only. It covers the clean pass, a missing step, missing inputs, stale and future-dated evidence, dry-run benchmark and publish, failed listings, incomplete coverage, repeated and reversed probe rows, a changed winner in compare, an unattributed probe, malformed files and the exit codes.

## Limits and remaining work

- The probe producer (#382) does not exist yet. The step accepts a bare list of `{binding, generated_at, verified_served, result}` rows and is `missing` until a real producer lands; tighten the contract then.
- The normalize step reads the `nuri-model-coverage-v1` schema from #403. Until it merges, the step is `missing`.
- No step writes to the catalog, pool, serving defaults or credentials. No deployment, paid probe or merge is triggered.
