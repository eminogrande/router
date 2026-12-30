# Nuri tool-skill coverage (#397)

Offline, read-only check that separates "the pool records nothing about the `tools` domain" from "the models fail tools". It reads the frozen holdout, one or more pool snapshots (checkout, mounted, proposed profile) and optional offline evaluation reports, and it writes nothing but its own JSON and Markdown reports. It makes no network call, runs no inference, and never writes a skill, score or pool.

A `tools` label is never execution evidence. Declared tool schemas are not tool calls. A numeric pool skill without a verified report stays `provisional`. Missing coverage is an explicit gap with a deferred reason, never a fabricated 0% success rate.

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
- `--limit 30` is the evaluator's own short sample (the default). `--full` uses all 300 frozen prompts. Both use `latency.balanced_sample`, so a short run here is the same short run `bench/nuri/eval_model.py` makes.
- `--tasks` defaults to the frozen task manifest; `--submission` is an `repo_tasks` submission JSON. No submission means no execution evidence is claimed.
- Exit codes: `0` coverage complete, `2` gaps remain (reports still written), `1` input or usage error.

## What it counts

| Section | Meaning |
| --- | --- |
| `sample` | Prompts, domain split, tool-labelled, tool-declared and tool-executable counts, and the non-tool control count |
| `snapshots` | Per revision: models, enabled, refusal-only, tools skill present/missing, measured, provisional, unmeasured |
| `snapshot_differences` | Revision match, sample match, added/removed models, per-model tools evidence changes and per-domain skill changes versus the baseline |
| `pilot` | Executable tool tasks and the non-tool control, oracle-verified executions, successful tool calls, claimed served model |
| `calibration_plan` | Dry-run targets, request budget and acceptance criteria. Authorizes nothing |
| `missing_coverage` | Explicit gaps for the weekly report, each with a reason |

"Tool-executable" means a sampled prompt carries observed tool activity, which the scorer's own stage1 feature extractor reports as tool calls or trailing failed tool results. The frozen holdout is authored as simulated tool results inside user prose, so every bundle reports 25 tool-labelled prompts and 0 executable tasks. That is the finding, not a defect.

Each entry in `snapshots[].entries` also carries `serving` (`enabled` / `disabled`), the `refusal_only` flag, `tools_skill` (null when absent), `tools_evidence` (`measured` / `provisional` / `unmeasured`), `tools_rows_seen`, `tools_answered`, `verified_tools_grades` and a deferred reason when the entry is not measured.

A successful answer is a row that came back without an error and an explicit 2xx status. A verified grade follows the coverage owner's whole-group rule: one report, three distinct judges, a median grade, the exact `selected_model`, no dry run and at least three distinct prompts, and every row in that group must pass. One failed or ungraded row withholds the group, so `tools_answered` can be positive while `verified_tools_grades` stays zero.

Disabled entries are excluded from the enabled counts and reported under `disabled_in_pool`. Refusal-only entries stay enabled, are deferred as `refusal_gated` and are never calibration targets: the pool drops them from every request that carries no refusal signal, and a tool task carries none.

A tool task wins only when its oracle passes, the non-tool control passes, the submission claims a served model that is enabled in the baseline snapshot and that model is not refusal-only. A `served_model` claim is operator metadata, not router attestation (`serving_attribution`), so it never promotes a skill and never names a verified binding.

## Calibration (dry run, not authorized)

The plan lists the enabled, unmeasured models as targets, 25 tool prompts each, the request budget (targets, judges and the auto route) and a target-route upper-bound cost. Judge and auto routes are priced separately. `authorized: false` and `spend_usd: 0.0` are deliberate. Authorization, the spend and the actual run belong to a separately authorized calibration, never to this check.

Acceptance criteria before any skill write:

1. One report grades at least three distinct `tools` prompts for the exact model ID, with three distinct judges and the median grade.
2. `selected_model` equals the requested ID, no dry run, no error, explicit 2xx and a stop finish on every counted row.
3. At least one oracle-verified tool execution and a passing non-tool control.
4. Never overwrite a prior skill on insufficient evidence (#392).

## How to repeat with the weekly calibration (#384)

Each week, alongside the coverage step of the weekly calibration plan:

1. Run the discovery and coverage commands for the week and regenerate the pool.
2. Run this check with the same frozen holdout and the current pool, plus every offline evaluation report the week produced.
3. Paste the `missing_coverage` section into the weekly report. Each gap is an operator decision: pick a target from the named plan or record a deferred reason.
4. Run `bench/nuri/eval_model.py` on the full holdout `tools` subset for the chosen target after separate authorization. Re-run this check with the new report; the entry moves to `measured` and leaves the plan only when nothing remains flagged.
5. Do not copy numeric pool skills into the report or publish a per-model mean; the report never writes skills.

## Known limits

- The holdout replays simulated tool results as prose, so no prompt is executable today. Verified executions come from the `repo_tasks` pilot, not the holdout.
- `claimed_served_model` is operator metadata and never proves the binding. Binding proof stays with `scripts/nuri_binding_probe.py`.
- The tool check shares `latency.balanced_sample`, so short samples contain no tool prompts by construction; the full holdout is the only mode that sees them.
- The report reads the snapshots it is given. It cannot tell a provider-side removal from a partial listing.

## Tests

```sh
python3 -m unittest bench/nuri/tests/test_tool_coverage.py -v
```

Offline. Covers short and full samples, the evaluator's sampler, label-versus-execution, declared schemas, verified versus provisional versus unmeasured entries, dry-run rejection, refusal-only and disabled entries, snapshot comparison, the pilot without and with a submission, claim acceptance and rejection, the calibration plan, determinism, read-only behaviour, exit codes and the real frozen holdout and pool.
