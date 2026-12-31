# Nuri plan-mix spend comparison (#337)

Created: 2026-12-30
Last edited: 2026-12-30

Offline, read-only analysis under `bench/nuri/plan_mix_compare.py`: given the turns the
router actually served in a window, which published subscription plans or pay-as-you-go
APIs would have cost least for that same traffic, and why the winner wins. Nothing is
purchased, no credential is read, and no production query, deploy or routing change is
made.

## Inputs

| Input | Source | Notes |
| --- | --- | --- |
| Usage window | A router analytics export (`/v1/analytics/routing-decisions`, NDJSON) | One row per upstream action, with `decision_model`, `decision_provider`, token fields and `actual_*_cost_usd`. Pull it yourself; the script never fetches. |
| Plan data | `bench/nuri/plan_data/{plans,models,assumptions}.json` | Vendored from the public pricing calculator at the pinned commit below. |

The vendored plan data is from `peterwwillis/calculate-ai-cost` at commit
`29697aff2bdcf9bb3f264d653845954975ea2e52` (MIT licensed; `data/plans.json`,
`data/models.json`, `data/assumptions.json`, retrieved 2026-12-25). Refresh it by
copying those three files at a new pinned commit and updating this line; the script
reads them as data and never reaches the network.

## Method, and the unit everything is compared in

Plans publish their allowance in many units — dollar budgets, credits, request windows,
token allowances, energy — and a raw number from one provider is not comparable with a
raw number from another. This script takes the calculator's own answer to that problem:
express every allowance as **dollars of usage at the reference model's list prices**
(`assumptions.benchmark_model`), and price the logged demand in those same reference
dollars. Both sides of the comparison are then one unit, and a plan's allowance is a
figure the calculator already derived rather than a number invented here.

Consequences that follow from that choice:

- Only plans that publish an **included credit allowance in benchmark dollars**
  (`benchmark_value_usd`) are ranked. A plan that publishes credits, request windows or
  token allowances in a provider-specific unit needs that provider's conversion routine;
  the script lists it as not comparable rather than guessing. A metered usage cap or
  budget (`usage_limit_monthly_usd`, `usage_budget_usd`) is a ceiling on what the plan
  may charge at its own per-token rates, not dollars included in the price, so it is
  not credited either. On the pinned data 6 of 65 plans publish a benchmark dollar
  allowance, and 3 of those also publish a lineup, so 3 are rankable (the other 3
  publish no models and could only add their price).
- Each plan's allowance is spent only on demand its **own published lineup** covers. An
  allowance is not a dollar pool shared across plans: a plan entitles you to its own
  models. Within a mix the most restricted demand is served first — a model only one
  plan covers before a model several cover — so a broad plan's allowance is not drained
  by demand a dedicated plan could have served. For one or two plans this is the exact
  minimum-spill allocation (checked by brute force against the min-cut bound on
  thousands of random instances); for `--max-plans` above 2 it is an upper bound.
- A plan with no published lineup absorbs nothing, so it can only add its own price.
- Coverage is the share of reference-priced demand the mix's allowances absorb; the
  remainder is itemised as spill at the reference rates.

## What the report says

`--markdown-out` writes a short report and `--csv-out` the ranking table.

- **Pay-as-you-go baseline** — the same demand bought at the reference rates with no
  subscription. This is the number every mix's saving is measured against, because both
  sides are reference-priced. When no mix beats it (including an empty window), the
  headline says **no plan beats pay-as-you-go** and names the cheapest mix for reference
  instead of crowning a plan with a negative saving.
- **Billed for this window** — the export's own `actual_*_cost_usd` sum. It is reported
  because it is the real charge, but it is **not** subtracted from a reference-priced
  mix: the two are different units, and mixing them produced meaningless savings before
  this was separated (see `test_billed_spend_never_leaks_into_the_reference_priced_ranking`).
- **Ranking** — plan combinations of size 1..`--max-plans` by subscription plus spill.
- **Where the money goes** — per model: turns, billed, reference-priced demand, how much
  the best mix absorbs and how much spills.
- **Coverage gaps** — models with no entry in the plan data, so no plan can be credited
  for them. They are reported, never silently dropped.

## Commands and evidence

Run offline (Python 3 standard library only):

```sh
python3 -m unittest discover -s bench/nuri/tests -p 'test_plan_mix_compare.py' -v
python3 bench/nuri/plan_mix_compare.py \
  --usage usage.ndjson --plan-data bench/nuri/plan_data \
  --csv-out /tmp/plan_mix.csv --markdown-out /tmp/plan_mix.md
```

The test suite runs entirely on the synthetic fixtures in
`bench/nuri/tests/fixtures/plan_mix` — a hand-authored usage export and a hand-authored
copy of the calculator's data shapes — and pins the known-cheapest mix: a pair of
single-family plans beats every single plan, and the two models no plan publishes are
reported as uncovered. It also pins three rules a review found the fixtures did not
cover: a metered usage cap is not an allowance, overlapping lineups spend the dedicated
plan's allowance before the broad one's, and no plan is crowned when nothing beats
pay-as-you-go. The fixtures are synthetic; no real pricing, customer traffic or
private identifier is committed.

## Limits

- The comparison assumes the same traffic could have been served under the plan's
  lineup. It does not model provider rate limits, quality differences, or whether a
  plan's models can actually replace the ones the router chose.
- With `--max-plans` above 2 the per-mix allowance allocation is a greedy upper bound on
  spill, not a proven optimum; at the default of 2 it is exact.
- Reference list prices are the calculator's, not the router's billing. The router's own
  per-model costs live in `internal/router/catalog`; reconciling the two is out of scope.
- A window is whatever export you pass. The script does no date filtering, so pass a
  single month's rows if you want a monthly figure to compare against a monthly price.
