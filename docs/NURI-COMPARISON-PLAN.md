# Nuri comparison plan for Auto vs pinned open (#387)

Created: 2026-12-30
Last edited: 2026-12-30

Offline planning for one controlled comparison of Auto (candidate and incumbent)
against a pinned included open model, with a matched Weave replay. The planner
freezes the task panel, allocation, budgets, pairing and evidence rules before
any outcome is viewed and emits a plan that `bench/nuri/paired_report.py`
consumes unchanged. It answers "what exactly will be compared, on which tasks,
with which budgets, and what would stop a conclusion?" without running
anything live.

It never makes a network call, runs no inference, installs no client, deploys
nothing, changes no serving default and spends nothing. It reads the frozen
synthetic holdout and writes only its requested plan files.

## Reused pieces

- `bench/nuri/paired_report.py` — the emitted plan keeps the
  `nuri_paired_plan_v1` schema (arms, freeze, margins, floors, seed) so a later
  operator-assembled trial JSONL passes to `paired_report.py` with no adapter.
  The decision rules, cluster bootstrap, missing-pair fail-closed check and
  route-change report stay in `paired_report.py`; the planner only adds the
  `comparison_plan` block. `paired_report.validate_plan` checks the plan before
  it is written.
- `bench/nuri/holdout/prompts.jsonl` — the existing frozen synthetic task
  inventory (300 rows, `synthetic-nuri-v1`). Only metadata (`id`, `category`,
  `target_difficulty`) and a canonical SHA-256 of `messages` enter the plan;
  prompt text is never copied into the plan or fixtures.
- `bench/nuri/holdout/manifest.json` — the independent integrity check: the
  tasks file's SHA-256, row count, `frozen: true` and provenance must match or
  the planner exits 1 and writes nothing.
- `bench/nuri/public_scores.py` — the compatibility criteria constants
  (`SETTING_FIELDS`, `EVIDENCE_KINDS`, `CONFIDENCE`, `IDENTITY_REVIEW_FLAGS`,
  `EXCLUDED_FROM_STATS`) are imported, not re-typed.
- `bench/nuri/eval_model.py` / `scripts/nuri_model_lifecycle.py` — the #437
  easy/mid/hard band boundaries and category-to-domain map are mirrored and
  pinned by a parity test.

## Command

Standard library only, system Python 3, no network:

```sh
python3 bench/nuri/comparison_plan.py \
    --baseline-model <preselected-pinned-open-model> \
    --window-id 2026-w50 --judge-version judge-v1 --harness-version harness-v1 \
    --policy-revision <frozen-revision> --model-build <frozen-build> \
    --json-out /tmp/comparison_plan.json --markdown-out /tmp/comparison_plan.md
python3 -m unittest bench.nuri.tests.test_comparison_plan -v
```

On the frozen holdout with defaults (`--panel-size 30 --trials 2 --seed 387`)
the plan selects 10 easy / 10 medium / 10 hard tasks, assigns 27 Auto / 3 pinned
included open live traffic, replays 3 matched tasks (one per band) and is
promotable (exit 0).

## What the plan freezes

- **Allocation** — `allocation.auto` 0.9 and `allocation.pinned_included_open`
  0.1 (must sum to 1). The live assignment is a deterministic seeded,
  band-balanced 90/10 split recorded per task in `primary.tasks[].live_arm`;
  every primary task still runs paired across every arm offline so the
  comparison has matched controls.
- **Bands** — easy `[0.0, 0.45)`, medium `[0.45, 0.70)` (the lifecycle's `mid`),
  hard `[0.70, 1.0]`. The primary panel balances quotas over the bands (counts
  differ by at most one, subject to availability) using the seed; the 90% / 10%
  live split is balanced over bands too.
- **Deterministic pairing** — selection, final task order, live assignment,
  replay selection and per-trial arm order all derive from
  `sha256(seed:tag:task_id)`: the same seed and inputs reproduce the same plan
  byte-for-byte. Each task records `trial_indices` `[0..trials-1]` and
  `arm_order` per trial (a seeded permutation of the arms). Every arm runs the
  identical prompts (`prompt_sha256`), trial indices and budgets.
- **Matched Weave replay** — `weave_replay` is 10% of the selected panel
  (`round(replay_share * selected)`), stratified by band and deterministic by
  seed; each replay entry is a copy of its primary task (same prompt hash,
  trial indices, arm order), run matched across all arms.
- **Budgets** — `max_output_tokens`, `max_tool_calls`, `timeout_ms`,
  `retry_limit` and `stopping_rule`, flagged `equal_across_arms` and
  `equal_prompts`.
- **Task metadata** — `task_class` is `simple` for easy/medium and `difficult`
  for hard; `domain` uses the existing category map; `issue_id` groups a
  category family for the cluster bootstrap.

## Evidence the later run must preserve

The `comparison_plan.evidence` block requires the full `paired_report` trial
fields and states the fidelity rules:

- **Failures** — `status` (`success`, `failed`, `timeout`, `unserved`,
  `unfinished`) and `failure_kind` (`provider`, `quota`, `wrong_answer`,
  `measurement`) are kept verbatim; terminal failures never become successes.
- **Unknown serving identity** — `served_model` is recorded verbatim; the
  literal `"unknown"` is preserved and fails the report closed as inconclusive
  (no promotion). The pinned baseline arm must still serve `baseline_model`.
- **Costs** — `cost_usd` is per trial; `null` means unknown, is never imputed
  to 0 and is never treated as cheaper. The report preserves null costs and
  fails closed on unverified billing.
- **Retries / latency** — `corrections` is the per-trial correction/retry round
  count (`first_pass` requires zero corrections) and `elapsed_ms` is
  end-to-end trial latency including retries, excluding judge time.

## Uncertainty and fail-closed rules

Predeclared floors: `min_pairs` 4, `min_pairs_per_class` 2,
`min_pairs_per_band` 2, `min_replay_per_band` 1. Smaller values are an input
error. The planner still writes the plan on uncertainty but sets
`comparison_plan.promotion.allowed` to false, lists each reason in
`comparison_plan.promotion.uncertainty` and exits 2 (same convention as
`paired_report.py`; input errors exit 1):

| Situation | Flag |
| --- | --- |
| Inventory manifest missing or not verified | `inventory_manifest_unverified` |
| More nonblank inventory rows than `MAX_INVENTORY_ROWS` (5000) | `inventory_rows_truncated` |
| Requested panel exceeds availability or `MAX_PANEL` (200) | `panel_truncated` |
| Inventory rows excluded for missing id/category/difficulty/prompt | `missing_inventory_evidence` (reasons listed) |
| Fewer selected tasks than `min_pairs` | `too_few_pairs` |
| Band below `min_pairs_per_band` | `band_unsupported:<band>` |
| Simple/difficult class below `min_pairs_per_class` | `class_unsupported:<class>` |
| Replay selected no tasks | `replay_missing` |
| Replay misses a present band | `replay_band_shortfall:<band>` |
| 10% split rounded to zero pinned tasks | `pinned_assignment_shortfall` |

Because the generated plan keeps the predeclared `min_pairs` /
`min_pairs_per_class` floors, `paired_report.py` also fails closed on a batch
that does not meet them. Inventory rows carrying credential or transcript
fields (`session_id`, `api_key`, `authorization`, ...) are rejected without
echoing their values.

## Public benchmark compatibility criteria

`comparison_plan.public_benchmark_compatibility` reuses `public_scores.py`:

- Comparable observations require the same `harness`, `reasoning_effort` and
  `budget`.
- Evidence kinds are `independent` (medium confidence), `estimate` and
  `vendor_report` (low confidence); vendor reports and estimates are leads,
  never proof.
- A build carrying any identity-review flag (`ambiguous_alias`,
  `generic_alias`, `variant_mismatch`, `dated_variant`,
  `incompatible_settings`, `name_match`, `revision_mismatch`), or any
  excluded-from-stats flag (`stale_evidence`, `conflict`, `settings_unknown`,
  `invalid_score`, ...) never ranks, seeds or justifies the baseline choice.
- A public score may prioritize which pinned open model to test; it never
  replaces paired held-out evidence.

## Later controlled live run (approval and budget)

This plan is the smallest predeclared artifact a later live run needs; it is
not approval to run one.

1. **Approval** — a human approves the pinned baseline model, the window
   (`window_id`, judge/harness/policy/build/availability/pricing freeze),
   margins, panel size and replay share. Preselect the baseline before viewing
   outcomes.
2. **Budget** — an explicit spend cap covering every arm × trial (primary and
   replay) on the equal per-trial budget plus judge cost; no spend occurs here.
3. **Run** — the operator's offline harness executes every primary task under
   every arm with clean workspaces, identical prompts, tools and budgets and
   seed-randomized arm order, then assembles the `paired_report` trial JSONL
   preserving the evidence fields above. The matched Weave replay runs the same
   prompts matched across arms.
4. **Report** — `python3 bench/nuri/paired_report.py --trials ... --plan
   /tmp/comparison_plan.json ...`; read the recommendation, missing pairs,
   route changes and per-class uncertainty. Exit 2 retains current routing.
5. **Rollback** — nothing is changed by planning or reporting; discard the
   plan/report. Any later routing change keeps its own review and rollback.

## Limitations

- Offline planning only: no live calls, spend, deploy, client install or
  serving change; no production, private sessions or secrets are read.
- The panel is the synthetic holdout; it prioritizes coverage of bands and
  domains, not the quality of unseen production answers.
- The planner recommends nothing about routing; `paired_report.py` decides
  whether a future trial set is sufficient and `promotion.allowed` only says
  whether this batch can support a conclusion at all.
- A single pinned baseline is compared per frozen plan; different rosters need
  separate plans.
- Public scores never replace paired held-out evidence.
