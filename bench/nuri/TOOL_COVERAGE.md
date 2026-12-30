# Nuri tool-skill coverage (#397)

Offline, read-only check that separates "the pool records nothing about the `tools` domain" from "the models fail tools". It reads the frozen holdout, one or more pool snapshots (checkout, mounted, proposed profile) and optional offline evaluation reports, and it writes nothing but its own JSON and Markdown reports. It makes no network call, runs no inference, and never writes a skill, score or pool.

A `tools` label is never execution evidence. Declared tool schemas are not tool calls. Three prose grades are not a verified execution. A numeric pool skill without a verified report stays `provisional`. Missing coverage is an explicit gap with a deferred reason, never a fabricated 0% success rate.

## Command

```sh
python3 bench/nuri/tool_coverage.py --json-out /tmp/tool-coverage.json
python3 bench/nuri/tool_coverage.py --full --submission bench/nuri/repo_tasks/submissions/known_good.json --markdown-out /tmp/tool-coverage.md
python3 bench/nuri/tool_coverage.py --full \
  --pool checkout=config/nuri-models.yaml \
  --pool mounted=/path/mounted.yaml \
  --pool proposed=/path/proposed.yaml \
  --evaluation-report /tmp/report.json \
  --json-out /tmp/tool-coverage.json
```

- `--pool LABEL=PATH` is repeatable; the first entry is the baseline the differences compare. Labels must be unique. The first pool is never written.
- `--evaluation-report PATH` is repeatable. A report proves a `tools` grade only when it is not a dry run, lists three distinct judges, grades at least three distinct prompts for the exact model ID and carries no score-only summary claim.
- The default sample is the lifecycle's own `eval_model.coverage_sample` at the lifecycle default limit of 12 (this check's default too): three prompts per domain, three of them tools, and a plan that never reports complete while a domain or band is short. `--limit N` overrides the budget and `--full` uses the whole holdout. `eval_model.py`'s own CLI default is `--limit 30`, which plans 7 tool prompts; pass `eval_model.py` the same `--limit` as the plan so the budget and the grades describe the same sample. `--sample balanced` swaps in the tier round-robin as the primary sample, and the other mode is always reported as the explicit comparison. Both modes use the same holdout and pool files, so the two plans are directly comparable.
- `--tasks` defaults to the frozen task manifest; `--submission` is an `repo_tasks` submission JSON. No submission means no execution evidence is claimed.
- Exit codes: `0` coverage complete, `2` gaps remain (reports still written), `1` input or usage error.

## What it counts

| Section | Meaning |
| --- | --- |
| `sample` | The selected prompts, the coverage plan and shortfalls, tool-labelled, tool-declared and tool-executable counts, and the non-tool control count. `comparison` carries the other mode for explicit comparison |
| `snapshots` | Per revision: models, enabled, refusal-only, tools skill present/missing, measured, provisional, unmeasured |
| `snapshot_differences` | Revision match, sample match, added/removed models, per-model evidence changes and per-domain skill changes versus the baseline |
| `pilot` | Executable tool tasks and the control, oracle-verified executions, successful tool calls, execution versus binding attestation, claimed served model |
| `calibration_plan` | Targets, request budget per answer, tokens, unknown costs and acceptance criteria. Authorizes nothing |
| `missing_coverage` | Explicit gaps for the weekly report, each with a reason |

"Tool-executable" means a sampled prompt carries observed tool activity, which the scorer's own stage1 feature extractor reports as tool calls or trailing failed tool results. The frozen holdout is authored as simulated tool results inside user prose, so every run reports tool-labelled prompts and 0 executable tasks. That is the finding, not a defect.

Each entry in `snapshots[].entries` carries `serving` (`enabled` / `disabled`), the `refusal_only` flag, `tools_skill` (null when absent), `domain_skills`, `tools_evidence` (`measured` / `provisional` / `unmeasured`), `tools_rows_seen`, `tools_credited`, `tools_rejected`, `verified_tools_grades`, `execution_verified`, `binding_attested` and a deferred reason when the entry is not measured.

Missing grades and no prompt are two different gaps. A prompt in the sample but no verified grade is `missing_grade_evidence`. A sample with no tool-domain prompt is `no_tool_prompt_in_sample`.

A credited answer came back without an error, with an explicit 2xx or no status, an exact or unclaimed identity, and a completed finish reason: `finish_reason` must be present and `stop` or `end_turn`. A reroute (`selected_model` different from `model`), an unknown identity (`selected_model` present but null, empty or non-string) and any missing, null or non-completed `finish_reason` (for example `length` or `content_filter`) are all refused. Absent status or `selected_model` make no claim and are accepted; absent `finish_reason` is refused. Credited answers are reported apart from verified grades, which follow the coverage owner's whole-group rule: one report, three distinct judges, a median grade, the exact `selected_model`, no dry run and at least three distinct prompts, and every row in that group must pass. One failed or ungraded row withholds the group, so `tools_credited` can be positive while `verified_tools_grades` stays zero.

Disabled entries are excluded from the enabled counts and reported under `disabled_in_pool`. Refusal-only entries stay enabled, are deferred as `refusal_gated` and are never calibration targets.

Execution proof is separate from serving proof. The pilot proves the oracle passed on every executable tool task and the control passed; it never proves which binding answered. `binding_attested` is always false here and `binding_attestation` stays `unknown`. A `served_model` claim in the submission is operator metadata (`serving_attribution`), never router attestation and never enough to promote a skill or remove a target.

## Calibration (dry run, not authorized)

The plan lists every enabled, non-refusal-only entry as a target, keeps each with its evidence and counts of prose grades and execution, and sizes the budget from the actual selected sample: tool prompts per target, the auto route, and three judges per answer, with prompt and output token estimates and an upper bound for the target routes only. The budget records the `sample_limit` and `sample_mode` it was sized for, and `operator_action` names the matching `--sample` and `--limit`: at limit 12 the plan budgets 3 tool prompts per model, while at limit 30 (the `eval_model.py` CLI default) it budgets 7. Judge and auto costs are unknown and the evaluator has no retry path, so retry amplification and backoff are unknown too. `authorized: false` and `spend_usd: 0.0` are deliberate. Prose grades never remove a target: an entry stays in the plan until an oracle-verified execution is linked to it, and even then only `execution_verified` moves; binding proof stays with the probe.

Acceptance criteria before any skill write:

1. One report grades at least three distinct `tools` prompts for the exact model ID, with three distinct judges and the median grade.
2. `selected_model` equals the requested ID, no dry run, no error, no reroute, no unknown identity and a completed `stop` or `end_turn` finish reason on every credited row.
3. One oracle-verified tool execution and a passing non-tool control, plus a binding attestation from the binding probe.
4. Never overwrite a prior skill on insufficient evidence (#392).

## How to repeat the check (offline, reproducible) and the remaining weekly gap

Weekly, alongside the coverage step of the weekly calibration plan (#384):

1. Run this check against the current checkout snapshot:
   `python3 bench/nuri/tool_coverage.py --json-out /tmp/tool-coverage.json --markdown-out /tmp/tool-coverage.md`.
2. Keep the command in the same directory and pass the same frozen holdout and pool path every week, so reruns differ only in evidence.
3. Paste the `missing_coverage` section into the weekly report. Each gap is an operator decision: pick a target from the named plan or record a deferred reason.
4. After a separately authorized calibration, re-run with `--evaluation-report`. The entry moves to `measured` and the plan still keeps it until an execution is linked to it; binding proof stays with the probe.
5. Record the weekly gap in the report: this check cannot change serving, write skills or attest a binding. The remaining manual step is wiring the `missing_coverage` section into the refresh checklist report, whose script and tests belong to another owner and are deliberately untouched here.

## Known limits

- The holdout replays simulated tool results as prose, so no prompt is executable today; verified executions come from the `repo_tasks` pilot, not the holdout.
- `claimed_served_model` is operator metadata and never proves the binding. Binding proof stays with `scripts/nuri_binding_probe.py`.
- The coverage plan plans the sample; it does not grade anything. `sample.planned` marks the intended sample, never the graded outcome.
- The report reads the snapshots it is given. It cannot tell a provider-side removal from a partial listing.
- The tool check is offline and deterministic: identical inputs produce identical bytes.

## Tests

```sh
python3 -m unittest bench/nuri/tests/test_tool_coverage.py -v
```

Offline. Covers the default coverage plan and the explicit balanced comparison, short and full samples, label-versus-execution, declared schemas, verified versus provisional versus unmeasured entries, dry-run rejection, missing grades versus no prompt, reroutes, unknown identity and missing, null or non-completed finish reasons in credited answers, refusal-only and disabled entries, snapshot comparison, the pilot without and with a submission, claim acceptance and rejection, prose grades that cannot remove a target, the budget across targets, Auto and judges and across sample limits 12 and 30, determinism, read-only behaviour, exit codes and the real frozen holdout and pool.
