# Nuri paired Auto evidence report (#436)

Created: 2026-12-30
Last edited: 2026-12-30

Offline, read-only paired comparison of the candidate Auto policy, the incumbent
Auto policy and one preselected strong fixed open baseline on identical held-out
tasks. It answers the weekly question "would the same tasks have finished with
fewer corrections or less expense under a different policy?" with evidence and a
recommendation. It never activates routing, deploys, schedules, retrains or makes
network calls; the only writes are its two report files.

## Input provenance (what this tool actually reads)

The #385 pilot (`bench/nuri/repo_tasks.py`, merged as PR #445) consumes strict
submission JSON and emits aggregate reports (`first_pass_success`,
`correction_rounds`, `wall_time_seconds`, `cost_usd`, `served_model`). **It does
not emit trial JSONL.** The trial JSONL below is an operator-assembled format
defined by this tool: operators map their own offline harness runs (one row per
task, policy and trial) into it before running the report. All example data is
synthetic and authored for this repository.

### Trial JSONL fields (required unless marked optional)

| Field | Meaning |
| --- | --- |
| `task_id`, `policy`, `trial` | identity; `trial` is an integer >= 0, unique per (task, policy, trial, panel) |
| `panel` | optional, defaults to `primary`; `weave_replay` marks a matched replay trial of the same task |
| `evidence_source` | optional; `live` or `synthetic`. Missing means unattributed. Only `live` rows count toward evidence support |
| `prompt_sha256` | optional; when a comparison plan freezes a prompt hash for the task, the row hash must match it |
| `status` | `success`, `failed`, `timeout`, `unserved`, `unfinished` |
| `first_pass` | boolean; true only with `status=success` and zero corrections |
| `failure_kind` | required when `status=failed`: `provider`, `quota`, `wrong_answer`, `measurement`; rejected on `success` rows |
| `elapsed_ms`, `cost_usd` | `elapsed_ms` is a finite number >= 0; `cost_usd` is a finite number >= 0 or `null` when cost is unknown (never imputed to 0) |
| `corrections` | integer >= 0 |
| `served_model` | nonempty string; the baseline arm must serve the preselected `baseline_model`. The literal `"unknown"` and placeholder variants (`unknown-model`, `n/a`, `none`, `null`, `unspecified`, ...) preserve an unverified served identity on Auto arms and fail closed as inconclusive |
| `issue_id`, `task_class`, `domain` | clustering and stratification; `task_class` is `simple` or `difficult`; identical for a task across all arms |
| `window_id`, `judge_version`, `harness_version` | must equal the frozen plan values on every row |

Timeouts, unserved and unfinished trials count as end-to-end failures. A trial
is *unanswered* when it timed out, went unserved, or failed with a `provider`
or `quota` refusal; wrong answers are answered and never count as unanswered.
Endpoint failures are reported separately from wrong answers and measurement
failures. Unknown costs stay unknown: `cost_usd: null` keeps the arm's
`unknown_cost_trials` count, `cost_usd_total` and `cost_per_success` null, and
the decision fails closed on unverified billing for every gating arm, baseline
included. A placeholder served model identity (`served_model` `"unknown"`,
`"unknown-model"`, `"n/a"`, `"none"`, `"null"`, `"unspecified"`, ...) is preserved
and fails closed as inconclusive; it is never treated as a known model. Unknown
costs and unknown identities are never imputed.

### Predeclared plan JSON

`schema: nuri_paired_plan_v1`, written and frozen before any outcome is viewed:
`window_id`, `judge_version`, `harness_version`, `baseline_model`,
`stopping_rule`, `primary_comparison` (`candidate_vs_incumbent` or
`candidate_vs_baseline`), distinct `arms` (`candidate`, `incumbent`, `baseline`,
optional descriptive `upstream`), a nonempty `freeze` object recording provider
availability, model build, pricing mode, policy and harness for the window,
`reliability_margin` and `quality_margin` in [0, 1], `min_pairs` >= 2,
`min_pairs_per_class` >= 1, `bootstrap_replicates` in [200, 10000], integer `seed`.
Any defect fails closed with exit 1.

## Pairing and comparability

- A task is paired only when both arms ran the **identical trial index set** for
  it, even when trials are unsuccessful: a failed trial still occupies its
  index. One-sided tasks and tasks with mismatched trial sets are missing
  pairs, listed in the report, and never enter the statistics.
- Per-task metadata (`issue_id`, `task_class`, `domain`) must agree across arms;
  every row must match the frozen window, judge and harness.
- The 95% interval is a percentile cluster bootstrap resampling whole issues, so
  repeated runs of one task family never count as independent evidence.
- Missing pairs trigger a worst-case sensitivity check (all losses / all wins);
  if they could change the verdict, the comparison fails closed.
- `route_changes` lists paired tasks whose served models differ between
  candidate and incumbent, with the success delta. The *why* behind a route
  change needs routing decision traces, which this offline input does not carry.

## Decision rule (fail closed)

Reliability first, then quality, then price/speed. **Every** comparison gates the
decision, not only the primary one, and every task class with paired evidence
must be sufficient (>= `min_pairs_per_class` pairs across >= 2 issue clusters)
and free of reliability regressions:

| Decision | Meaning | Exit |
| --- | --- | --- |
| `promote_candidate` | reliability holds everywhere, primary quality gain excludes zero, cheaper/faster simple-task claims pass the quality-margin gate | 0 |
| `no_change` | no positive quality gain, or a cheaper/faster claim without demonstrably within-margin simple-task quality | 0 |
| `insufficient_evidence` | too few pairs, one issue cluster, or missing pairs could change the decision | 2 |
| `inconclusive` | reliability interval crosses the margin on any comparison or class, a class lacks support, or billing is unverified (unknown cost per success for candidate, incumbent or baseline); current routing retained | 2 |
| `reject_regression` | reliability regression beyond the predeclared margin on any comparison or class | 2 |

A cheaper route is claimed only when both costs are known; an unknown incumbent
cost is never treated as more expensive. The upstream arm is descriptive only.

Three paired gates run on every comparison and class: success reliability
(`reliability_margin`), first-pass quality (`quality_margin`) and availability
(`reliability_margin`). Availability is the paired unanswered rate, gated
separately from correctness so a success-rate gain never hides new endpoint
failures. An absent class or a measurement failure fails closed: no promotion.

## Comparison-plan evidence validation (#387)

When the plan carries a `comparison_plan` block (from
`bench/nuri/comparison_plan.py`, `docs/NURI-COMPARISON-PLAN.md`), the report also
validates actual evidence against every predeclared floor and records it in the
report's `evidence` block and Markdown "Evidence support" section. Legacy plans
without a `comparison_plan` block behave exactly as before (`evidence` is null).

- Counts are **distinct matched tasks per comparison** whose two arms ran the
  identical trial index set; repeated trials and plan metadata never satisfy a
  floor.
- The plan must be ready to run, and **every planned task must be matched** in
  the actual rows: a smaller executed batch, missing bands/classes or unplanned
  matched tasks never support a conclusion.
- Both panels are gated separately: `primary` and matched `weave_replay` (replay
  rows use `panel: weave_replay` with the same task id and trial indices).
- Only tasks whose rows are attributed `evidence_source: live` count; synthetic
  or unattributed evidence is preserved but fails closed, as does missing Weave
  replay evidence or a band below `max(min_pairs_per_band, min_replay_per_band)`.
- Any unknown cost or placeholder serving identity in either panel, and any
  measurement failure, fails closed. Unsupported evidence yields
  `insufficient_evidence` (exit 2) before any promotion decision.

## Offline rerun

Standard library only, system Python 3, no network:

```sh
python3 bench/nuri/paired_report.py \
    --trials bench/nuri/paired_example_trials.jsonl \
    --plan bench/nuri/paired_example_plan.json \
    --json-out /tmp/paired_report.json --markdown-out /tmp/paired_report.md
python3 -m unittest bench.nuri.tests.test_paired_report -v
```

The committed example is four synthetic tasks tied across all arms: the report
recommends `no_change` and exits 0. The unittest suite covers known-outcome
bootstrap math, promotion, inconclusive non-primary comparisons, class
regressions and insufficient classes, unknown costs, mismatched trial sets,
missing-pair sensitivity, metadata/plan validation and CLI exit codes.

Output paths must not alias the input files or each other (same path, symlink
or hard link); an aliased output path is rejected, never silently remapped, so
a rerun cannot overwrite its own evidence.

## Operator steps and rollback

1. Freeze the plan (window, judge, harness, baseline model, margins, stopping
   rule) before running anything; preselect the baseline from the eligible open
   roster without viewing outcomes.
2. Assemble trial rows from offline harness runs on identical held-out tasks,
   clean workspaces, equal tools and budgets, randomized execution order. Keep a
   small set of recurring anchors and rotate the held-out tests each window.
3. Run the report; read the recommendation, missing pairs, route changes and
   per-class uncertainty. Exit 2 means no conclusion: retain current routing.
   Defer conclusions on insufficient support, regressions, missing capabilities
   or unverified billing (#432, #433); the frozen `judge_version` keeps
   historical evidence comparable across judge changes (#435).
4. A `promote_candidate` recommendation is **not** a promotion. It still requires
   the weekly review, candidate-specific holdout checks (#88), a bounded rollout
   plan and a rollback criterion before any routing change is made by a human.
5. Rollback: this tool changes nothing, so rollback is "discard the report".
   Any later routing change made through the normal review path keeps its own
   rollback (revert the policy/catalog change and re-run the frozen window).

## Limitations

- Offline paired evidence only; a replay of selection shows coverage and routing
  choices, not the quality of unseen answers.
- Trial rows are operator-assembled; the #385 pilot does not emit them, and the
  six-task pilot is not a calibrated benchmark. #387's offline planner
  (`bench/nuri/comparison_plan.py`, `docs/NURI-COMPARISON-PLAN.md`) emits a
  compatible plan (90% Auto / 10% pinned open plus matched Weave replay) without
  running anything live.
- Synthetic fixtures only here; no production data, live calls or billing
  verification happens in this tool. Unverified billing defers the conclusion.
- Comparison-plan evidence counts only distinct, live, matched tasks with every
  planned task present in both panels; underpowered batches and plans that are
  not ready to run fail closed and never promote.
- Public scores may prioritize exact revisions for testing but never replace
  paired held-out evidence.
