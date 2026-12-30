# Nuri model discovery coverage report

Offline, read-only report that accounts for every advertised model offer in a discovery snapshot (#375). It reconciles the findings snapshot, catalog, pool and lifecycle plan before anyone binds, enables or retires a model. It never writes the catalog or pool and never makes a network call.

## Incremental domain review

The daily lifecycle job and the post-release check summarize refresh candidates from two listings. The summary uses the first listing as its scope. It cannot detect a provider absent from both snapshots. Compare against an independently maintained endpoint list for release review. The summary has no evaluation reports, so its counts include previously tested models awaiting fresh evidence. It does not send inference requests. The existing scheduled measurement step has separate credentials and can spend.

Each week and on changes, run the command below with the current catalog, findings, independent endpoint list and one `--evaluation-report` per disjoint panel. Use a single frozen inventory and prompt revision. Keep local evidence private. Inspect the JSON with, for example,

```sh
jq '[.offers[] | select(.listed and .domain_evidence) | {canonical_id, domain_evidence}] | unique' /tmp/coverage.json
```

A measured offer can carry `domain_evidence` with a count and mean for each complete domain. Each domain needs at least three distinct graded prompts in one report. A failed row in that domain, duplicate prompt, mismatched model, non-median grade, explicit truncation, self-judging by ID or overlapping reports for that domain withhold the mean. Older reports can lack finish metadata. Verify termination, the expected prompt set, independent judges and the actual binding against source evidence before using a mean. A report alone never authorizes promotion. Preserve disabled and refusal-only entries, missing domains, overall capability, difficulty and speed. Repeat matched replay and review funding and last-route coverage before release.

### 2026-12-30 pool change

The bounded sample covered 16 open models. Of 192 cases, 111 had three grades. Only the complete general and coding groups on ordinary routes were used, 17 groups with three distinct prompts each. One coding group lacked enough answers. Seven refusal-only profiles stayed unchanged. The three newly listed profiles retain the existing scorer cold-start values for their catalog tier. Four price pairs were aligned with their catalog bindings.

For this first small update each complete group contributed half the estimate. The other half came from the pre-run domain skill or, if absent, its capability prior. The calculation was `round((prior + round(mean, 6)) / 2, 6)`. Reproduce from the pre-run pool and the same reports. Never apply the same evidence twice. The small sample supports only provisional estimates. It cannot establish hard-task strength, model identity across endpoints, or an overall improvement. Keep public rankings separate when prioritizing the next matched tests. To roll back, revert the pool diff and publish through the signed release process.

## Command

```sh
python3 scripts/nuri_model_coverage.py \
  --findings scripts/fixtures/nuri_model_coverage/findings.json \
  --catalog scripts/fixtures/nuri_model_coverage/catalog.json \
  --root scripts/fixtures/nuri_model_coverage/testdata/root \
  --json-out /tmp/coverage.json
```

- Omit `--markdown-out` to print the Markdown summary on stdout, or pass `--markdown-out FILE`.
- `--confirmation FILE` requires a second findings snapshot with a later `generated_at` so a drop counts as `unavailable` only when both listings dropped it.
- `--expected-endpoints FILE` supplies the offline operator's independent list of configured endpoints. Accepts a JSON array of endpoint keys or one key per line (`#` comment lines are ignored). It scopes deployment completeness without removing evidence: expected endpoints plus discovered endpoints are checked, unexpected discovered endpoints are flagged for review, and catalog or pool endpoints outside that scope are reported separately under `global_only`. Empty, duplicate or malformed lists exit `1`.
- Without `--expected-endpoints` the strict default is unchanged: every catalog, pool and discovered endpoint is in scope and an absent endpoint fails completeness.
- `--evaluation-report FILE` (repeatable) supplies explicit offline `bench/nuri/eval_model.py` JSON reports as measurement evidence. A report proves a model only when `dry_run` is explicitly false, the report does not carry an explicit incomplete or failed status/flag, `judge_models` lists exactly three distinct nonempty judge IDs, per-prompt `results` exist, every result row names a nonempty model string (a null, non-object or unattributed row rejects the whole report), and at least three unique prompts were graded for that exact model ID within that single report: `model` and `selected_model` equal the ID, no error, a valid graded `quality` in `[0, 1]`, and three valid judge scores per prompt. Prompts are never pooled across unlike reports or runs, aggregate `models` summaries alone are score-only claims and never count, and NaN, infinite or oversized numeric values simply fail validation without crashing. Dry-run, alias-only, duplicate-prompt, incomplete or malformed reports leave the model provisional or unknown. A report with three valid graded prompts plus some failed or ungraded rows still proves `measured` for that revision, but the remaining failed/ungraded rows are counted and kept for review in the plan instead of implying complete coverage. Report hashes are recorded under `inputs.evaluation_reports_sha256`.
- `--endpoint-names` adds the provider key beside the opaque `endpoint-NN` label for local operator use. Default output uses labels only, including the scope summary and global-only section.
- Exit code `0` complete, `2` completeness check failed (reports still written), `1` input error.
- On the real checkout, drop `--root`: it defaults to the repository root and reads `config/nuri-models.yaml`, `internal/router/catalog/catalog_discovered.go`, `internal/providers/*.go` and `config/nuri-lifecycle.json`.

To repeat the check next week: save the fresh `cmd/model-discovery --json` and `--catalog-json` output, write the deployment endpoint list to a file, then run:

```sh
python3 scripts/nuri_model_coverage.py \
  --findings /tmp/findings.json \
  --catalog /tmp/catalog.json \
  --expected-endpoints /tmp/deployment-endpoints.txt \
  --json-out /tmp/coverage.json
```

## Report contract

JSON schema `nuri-model-coverage-v1`, deterministic: sorted offers, sorted endpoints, sorted `evaluation_plan`, no timestamps, and input SHA-256 hashes under `inputs`. Same inputs produce the same bytes.

The Markdown tables separate IDs advertised in a successful listing from unconfirmed rows, including missing IDs and failed listings. JSON `counts` includes both columns. Filter `offers` by `listed: true` to count current advertisements. An inventory can account for a failed listing while availability remains unknown.

Each distinct `(endpoint, upstream_id)` offer appears once with one primary `outcome`:

| Outcome | Meaning |
| --- | --- |
| `measured` | An explicit offline evaluation report proves the exact canonical ID with at least 3 unique successfully graded prompts, 3 valid judge scores per prompt, `selected_model` equal to that ID, no dry run and no score-only summary claim |
| `provisional` | Bound or planned, with numeric skill scores in the pool but no verified evaluation report; copied estimates stay provisional |
| `unknown` | Bound or planned, with no skill scores and no verified evaluation report |
| `verified_fold` | Same-model advertised id folded into an existing binding |
| `unpriced` | No published price and no same-provider price to inherit |
| `needs_review` | Ambiguous id, unconfirmed drop, conflicting rows or no decision |
| `disabled` | Model disabled in the scorer pool or endpoint listed under `skip_providers` in `config/nuri-lifecycle.json` |
| `policy_skipped` | Curated endpoint or no Go provider constant |
| `unavailable` | Endpoint dropped the id and a second listing confirmed it |
| `unknown_listing` | Listing failed or endpoint absent from the snapshot: unknown, never deletion |

Each offer includes its `canonical_id`, `binding`, `reason` and `price_source` (`published`, `estimated`, `catalog` or `none`). Use `planned` to distinguish a proposed binding from a current one. A measured canonical model can still have a new, untested binding.

### Evidence labels and the incremental evaluation plan

`measured` means a supplied offline evaluation report graded the exact canonical model ID; `provisional` means the pool carries numeric skill scores without that proof; `unknown` means there are no skill scores and no proof. A copied numeric score is never promoted to `measured` by the pool row alone.

JSON `evaluation_plan` lists the gaps: one entry per deduplicated, actual, listed, bound, enabled canonical model whose evidence is `provisional` or `unknown`, plus any measured model that still has failed or ungraded evaluation rows marked with a `review` note. Each entry has `model_id`, `evidence`, `refusal_only`, `binding_planned` and the sorted `upstream_ids` of the offers folded into that canonical model. Aliases folded by the lifecycle plan appear once under their canonical ID with all contributing upstream IDs; distinct builds such as `vendorx/quix-1017` and `vendorx/quix-1214` keep separate rows; static catalog models with no pool row are included as `unknown`. A planned-only unbound model keeps `binding_planned: true` so it is distinguished from an active bound target (`binding_planned: false`). Models already proved `measured` with no remaining failures are omitted. The Markdown report prints the same plan as a table with Binding and Review columns. It does not claim every active model is verified when no eligible offers exist or when coverage completeness is false.

How to consume the plan offline:

1. Regenerate the plan locally with `--endpoint-names` before you pick a target. The default report redacts provider prefixes in canonical IDs, so a default `model_id` can read `endpoint-01/...` and is not usable as an evaluation target. Keep the default redacted report for sharing and never publish the named plan: it contains provider keys and upstream IDs.
2. Pick one `model_id` row from the named plan. `refusal_only: true` marks an abliterated/uncensored pool row; keep its refusal-only serving gate unchanged. Rows with `binding_planned: true` are proposed bindings, not active serving targets; review `review` rows for remaining failed or ungraded results before treating a model as complete.
3. Prepare the evaluation input for that exact ID. `bench/nuri/eval_model.py` evaluates a model that exists in the config it is given, so a catalog-only target (in the catalog, no row in the live pool) needs its own evaluation-only config: a separate file that lists the exact ID under `models` with the same provider and tier metadata as the catalog binding plus that binding's `input_usd`/`output_usd` prices, so the report's cost accounting matches the real route. Pass it with `--config /path/to/eval-only.yaml`. Never add, enable or edit the target in the live pool (`config/nuri-models.yaml`) for an evaluation; the evaluation-only file stays a local, throwaway artifact.
4. Run the evaluation and save its JSON report. `--dry-run` is the deterministic offline mock: it makes no network call and produces no evidence (a dry-run report is rejected), so use it only to check the command line. A live run adds the `weave-auto` route plus the three judge models on top of the target itself, so it costs more than the target alone and needs its own separately bounded budget and approval. Coverage never runs that command, makes no network call and spends nothing; running an evaluation is an operator action under the existing spend rules, never something this report triggers.
5. Re-run coverage with `--evaluation-report report.json`. The model moves to `measured` and leaves the plan only when a single report passes every proof check above (at least 3 unique graded prompts and a valid three-judge panel) and no failed or ungraded rows remain flagged for review.

A grade is not endpoint proof. An evaluation report proves that the model revision with the exact ID was graded (`selected_model` matches); it does not prove which binding or endpoint actually served the request. `verified_served` stays `null` in coverage; binding proof still requires `scripts/nuri_binding_probe.py --samples` (`docs/NURI-BINDING-PROBE.md`). The coverage schema and offer fields consumed by the probe and `scripts/nuri_refresh_checklist.py` are unchanged; the checklist reports `measured`, `provisional`, `unknown` and `verified_fold` counts as inventory, never as health, and legacy `awaiting_measurement` coverage outcomes remain accepted as inventory.

- `listed` means discovery actually saw this ID on this endpoint. Check the endpoint status before interpreting a false value.
- `eligible` is false for a disabled model or confirmed removal. Otherwise it is null because eligibility depends on the request, credentials and live router. Skipping an endpoint during discovery does not disable serving.
- `verified_served` is null throughout this offline report. Only a separate routing probe can establish which binding actually answered.

Completeness fails for missing decisions, conflicting rows, inconsistent confirmation, an expected or configured endpoint missing from the snapshot or a listed endpoint that omits a catalog binding from both known and dropped IDs. A failed listing stays visible in `endpoints` with its error class and leaves its offers `unknown_listing`, never `unavailable` and never proof of a healthy endpoint; the last good catalog stays untouched (#162). A pass means every offer was accounted for. It does not certify availability.

With `--expected-endpoints`, the top-level `scope` object lists the expected, unexpected and global-only endpoints (opaque labels by default, provider keys added by `--endpoint-names`). Deployment `offers`, `endpoints`, `counts` and `problems` cover the expected endpoints plus any endpoint discovered in the snapshot. An unexpected discovered endpoint keeps all its offers and is marked `expected: false` with a review note; it does not fail completeness by itself. A missing expected endpoint fails completeness. Global-only catalog or pool providers, their offers and their mapping conflicts stay visible in a separate `global_only` object with its own `endpoints`, `offers`, `counts` and `problems`; they do not fail deployment completeness. Global catalog identity evidence is still passed unchanged to lifecycle matching, so a deployment offer can fold onto a model known only from the global catalog. The strict report without an explicit scope keeps the original shape (no `scope` or `global_only`).

## Fixture example

The lifecycle plan can summarize a group of unpriced aliases in one skipped row. The coverage report lists both `mumble-x` and `syn:mumble-x` as `unpriced`. It also retains the catalog binding on the failed endpoint as `unknown_listing`.

## Upstream reuse

Identity, folding and price rules stay in their owner: the report imports `scripts/nuri_model_lifecycle.py` and reuses `load_findings`, `load_catalog`, `load_policy`, `provider_constants`, `parse_generated`, `Pool`, `catalog_knowledge`, `Identities` and `plan` on an in-memory copy of the checkout state. `scripts/nuri_model_lifecycle.py` and its tests are not edited here (#376 owns them). Endpoint diffing is #394.

## Tests

```sh
python3 -m unittest scripts.test_nuri_model_coverage -v
```

Offline only. Covers deterministic reruns, reordered providers/rows/scope lines and repeated pages, missing and conflicting outcomes, active versus global-only conflicts, endpoint absent from snapshot, missing expected endpoints, unexpected discovered endpoints, malformed and empty scopes, failed and partial listings, an unavailable listing, confirmed versus unconfirmed drops, aliases and two unpriced aliases in one group, distinct builds, mixed pricing, disabled and curated endpoints, global identity matching, opaque labels, provisional copied skills versus unknown missing skills, verified reports versus dry-run, score-only, alias, duplicate-prompt, invalid-score, duplicate/missing judge-ID, explicit incomplete/failed status, NaN/oversized numeric and cross-report pooling failures, partial report review flags, malformed and unattributable result rows rejecting the whole report, per-model review for attributable failures, no-eligible and incomplete-report Markdown wording, the deduplicated evaluation plan with folded aliases, separate builds, planned-only bindings, static catalog models without a pool row and `refusal_only`, legacy checklist inventory acceptance, and read-only behaviour.

## Difficulty centre evidence (#437)

`scripts/nuri_model_lifecycle.py` derives a pool row's `difficulty_center` from the holdout grades. Before #437 the value was one quality-weighted mean over whatever prompts the run graded, so perfect grades on three easy prompts gave 0.15, three easy plus three hard gave 0.55, and nine easy plus three hard gave 0.35. The scorer's hard-turn term is 65% centre, so a copied or skewed low centre kept outranking a later skill gain.

Now each difficulty band (`easy` < 0.45, `mid` 0.45 to 0.70, `hard` >= 0.70, on the holdout `target_difficulty`) contributes its own quality-weighted mean over its graded prompts, and the centre is the ratio of weighted sums of those within-band means, `sum(w_b * mean(q_i * d_i)_b) / sum(w_b * mean(q_i)_b)`, with equal reference weights `w_b`. Because the band means divide by the graded-row count, a band weighs in proportion to its quality: a model graded low on hard prompts pulls the centre toward easy, which the earlier mean of the three bands cancelled. The observed mix cannot shift it. A band counts as supported only with at least two graded prompts. A judge-graded zero is data: it supports the band and weighs nothing. A row counts as missing, never as support, when it carries an `error`, a truncation (`finish_reason: "length"`), no `quality`, a `status` that is an explicit non-2xx code (a refusal or a throttle, whatever quality the row still shows), not an integer code (a string, a bool, a float, a list) or an explicit `null` (`bench/nuri/eval_model.py` writes `null` when the request never completed, whatever quality the row still shows), or a present `selected_model` that is not a nonempty string equal to `model` (another string: the router served a fallback or a reroute, so the grade belongs to another model; `null`: eval_model.py leaves it when nothing was attributed; an empty string names nothing). Only an absent `status` or `selected_model` is read as making no claim and leaves the row to the other checks: older hand-written replays never carried those keys, and that omission is the one compatibility assumption. An omitted field cannot prove identity; it only withholds nothing. A report whose `dry_run` is truthy is the deterministic offline mock and is refused whole, before the pool is read, because every mock row is a served-looking 2xx row with an invented quality. A report that is not an object holding a list of row objects is rejected the same way.

The pool comment and the pull request table record provenance next to the #425/#392 values: `verified` (every band supported), `provisional-previous` (incomplete; the row keeps its existing centre) or `provisional-fallback` (incomplete and no previous centre; the row keeps 0.55). The route stays `enabled: true` in every case; the rescue walk and funding are untouched. A new model graduates from a stale prior on the first run that supports every band.

### Measurement sample (#384)

A band needs two graded prompts, so a sample that plans no mid prompt can never produce a verified centre. Before #384 the lifecycle measured with `bench/nuri/eval_model.py`'s tier round-robin (`--sample balanced`), which at its `--limit 12` default planned 8 easy, 0 mid and 4 hard prompts and not one tools-domain prompt: every newly measured model kept a provisional centre forever. `measure()` now passes `--sample coverage`, which plans the sample from the holdout labels instead of `expected_tier`:

- the budget stays `--limit` (lifecycle default 12) and is split evenly over the four domains (`coding`, `reasoning`, `tools`, `general`), the remainder to the domains in that order; the band requirement is always `MIN_BAND_SAMPLES` = 2 per band and is never lowered to fit a small limit;
- each pick goes first to a domain nothing has covered yet (so all four domains are covered from limit 4 when the fixture allows), then to a band below its 2-prompt requirement, then to the largest remaining domain shortfall; band coverage outranks the per-domain remainder target, because the difficulty centre needs every band;
- each band x domain cell then takes its prompts at evenly spaced positions across that cell's difficulty range, so an equally graded sample is not biased toward the easiest prompts of a band; selection depends on ids and labels only, never on input order, and never repeats a prompt id, so a plan repeats exactly;
- a prompt whose `target_difficulty` is not a number in [0, 1] is unlabelled: the bounds are compared before any float conversion, so a huge int is unlabelled rather than an overflow; an unlabelled row never stands for a band and is spent only after every labelled row, in every domain.

On the frozen 300-prompt holdout at limit 12 the plan is 3 prompts each of coding, reasoning, tools and general, banded easy 4 / mid 2 / hard 6 (before: easy 8 / mid 0 / hard 4, and coding 6, reasoning 4, general 2, tools 0). At limit 6 it is easy 2 / mid 2 / hard 2 across all four domains; at limit 4 it covers all four domains with easy 1 / mid 1 / hard 2 and reports the band shortfalls it cannot meet. Every eval report carries `sampling`: `mode`, `limit`, `selected_ids` and, in coverage mode, `planned.bands` / `planned.domains` counts, `shortfalls` and `complete`. These are **planned** counts from labels before any answer, never graded support; graded support stays in `results` and in the pool comment. The pull request body lists the plan and its ids under "Planned sample, not graded". A tiny or partial fixture, or a limit below 6, reports its shortfalls (`band mid: planned 0 of minimum 2`, `domain tools: planned 0 of target 1`) instead of implying coverage; a shortfall does not fail the run and does not change the exclusion or score gates.

The general evaluation and the latency baselines are unchanged: `--sample` defaults to `balanced`, `latency.balanced_sample` and `baseline.py` are untouched, and no prompt id, provider or model name is hardcoded in the sampler. Offline plan, no network and no spend:

```sh
python3 bench/nuri/eval_model.py --model <pool-model-id> --dry-run --sample coverage --limit 12 \
  --output /tmp/plan.json
python3 -c "import json;print(json.load(open('/tmp/plan.json'))['sampling'])"
python3 -m unittest scripts.test_nuri_model_lifecycle.MeasurementTests -v
(cd bench/nuri && python3 -m unittest tests.test_eval_model -v)
```

Paired replay: pass `--replay-report PATH` (and optionally `--replay-cases CASES.json`) to score four synthetic held-out cases, hard, easy, tools and escalation, through the real `sidecars/nuri-scorer` `score_candidates` with the pool before and after the run. The replay reports which model the scorer ranked first and its quality term. It has no answers to grade, so it cannot show a better choice; a weight or policy change needs a graded matched replay first. The replay runs on stdlib and `pyyaml` only.

Advisory calibration: `--calibrate REPORT.json` scores an existing `bench/nuri/eval_model.py` report against the active pool and prints `candidate`/`adopted: false` rows to stdout. `--calibrate-out PATH` writes them to a file it creates exclusively, so an existing path (the pool, the input report, a directory, a symlink or a hard link to any of these) is refused with one error and nothing behind it changes.

```sh
python3 scripts/nuri_model_lifecycle.py --root . --findings findings.json --providers synthetic \
  --measure --replay-report /tmp/replay.json --report /tmp/body.md
python3 -m unittest scripts.test_nuri_model_lifecycle.MeasurementTests -v
```

Rollback: revert the pull request that changed the pool row; the previous centre is in the diff. False positives: a model genuinely strong only on easy prompts keeps a provisional centre until hard evidence exists, which is the intended withholding, not a fault. A holdout whose prompts lack `target_difficulty` (or rows without a `domain`) are counted under `unlabelled` and do not support any band.

## Limits and operator action

- The report reads the snapshot it is given; it cannot tell a provider-side removal from a partial listing. Treat `unknown_listing` as unknown and re-run discovery.
- The report preserves distinct advertised IDs and follows the lifecycle rules for folding. The findings schema lacks capability evidence. Verify image and tool support with separate probes.
- `plan` mirrors the lifecycle actor: providers without a Go constant are `policy_skipped`, so a new provider needs its constant before offers can be planned.
- By default, provider prefixes in canonical IDs use opaque labels, so plan `model_id` values need a local `--endpoint-names` run before they can be used as evaluation targets. Upstream IDs and binding strings remain literal for reconciliation. Treat reports as local operator data and do not publish a named plan.
- Prices marked `estimated` are inherited from the same provider only; re-check when the provider publishes a price.
- Numeric pool skills without a passing `--evaluation-report` are only `provisional`, never `measured`. The report proves a graded model revision, not a live endpoint; the incremental evaluation plan is offline advice, not a scheduler or spending authorization.
- The coverage sample plans coverage, it cannot create it: a holdout missing a band or a domain reports a shortfall, and a refused or rerouted answer still leaves the band unsupported. A budget below 6 cannot meet the 2-per-band requirement and reports that instead of lowering it; band coverage wins over the per-domain remainder, so a small limit can report a domain shortfall next to complete bands. Raising `--limit` raises the measurement budget one prompt per unit; it does not authorize extra spend beyond the standing #279 authorization.
- Operator action on `FAIL`: fix the conflicting or missing rows in the snapshot or catalog, or correct the expected endpoint list if it is wrong, then rerun before any lifecycle edit. Operator action on `needs_review`, unexpected endpoints or global-only conflicts: decide by hand; the report neither binds nor enables anything.
