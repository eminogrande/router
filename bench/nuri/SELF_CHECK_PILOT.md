# Single self-check feasibility pilot (#462)

Created: 2026-12-30
Last edited: 2026-12-30

Offline first step for #462: does one short self-check instruction improve
independently verified first-pass completion on Auto coding jobs at the same
budget? This pilot only freezes the experiment and reports on recorded results.
It runs nothing, calls no model or API, executes no candidate code and changes
no serving default, guidance or score.

## What exists

| File | Purpose |
| --- | --- |
| `bench/nuri/self_check_plan.py` | plan generator, results adapter, report and offline demo |
| `bench/nuri/self_check_tasks.json` | 12 synthetic tasks (6 task families x variants A/B) in the #385 manifest schema |
| `bench/nuri/self_check_fixtures/*.json` | one synthetic fixture per task: prompt body, requested output format, input |
| `bench/nuri/self_check_plan.json` | the committed frozen plan (seed 462) |
| `bench/nuri/tests/test_self_check_plan.py` | offline unit tests |

New code was avoided where the repository already has it:

- **Acceptance checks** come from `repo_tasks.py` (#385). The pilot manifest is a
  `repo_tasks` manifest, both arms run every task, and every response is graded
  by the same authored oracle through `repo_tasks.evaluate_response`. The plan
  records each task's check names as read back from that oracle.
- **Paired statistics and fail-closed decision rules** come from
  `paired_report.py` (#436): the report builds paired arm rows and calls
  `summarize_arm`, `compare`, `decide` and `cluster_bootstrap_ci`. Unknown costs,
  missing pairs and unpaired classes fail closed exactly as they do there.

## The frozen plan

`plan` builds the plan from the manifest and a fixed seed. It is deterministic:
`bench/nuri/self_check_plan.json` is reproducible byte for byte.

- **Arms.** `control-no-self-check` and `single-brief-self-check`. The treatment
  brief is the control brief plus exactly one appended sentence
  (`self_check_instruction` in the plan). The plan records
  `brief_diff_is_self_check_only` for every task.
- **Identical requested output format.** Each fixture carries its requested
  output format separately; the plan freezes one digest over all of them and the
  treatment sentence explicitly says to keep that format. The control and
  treatment briefs therefore request the same format.
- **Sanitized input in every brief.** Each brief carries the fixture input (as a
  sorted JSON block), sanitized so nothing that would leak the answer, the
  difficulty label, the variant, the family, the task id or the acceptance checks
  can reach the worker. `brief_completeness` in the plan refuses a brief that does
  not carry what the oracle needs (every expected value for exact/no-change
  checks, every clarification field and topic, and every tool recovery detail).
- **Shared acceptance checks.** Both arms run every variant with the same
  executable oracle, so variant difficulty cancels out. The manifest has two
  variants per family (`A`, `B`) and both arms receive both.
- **Difficulty labels.** Every task carries an authored `easy`, `medium` or
  `hard` label. The plan freezes the label map (`freeze.difficulty_labels`)
  before any assignment or outcome.
- **Balanced order.** Every task runs in both arms; the arm that runs first
  alternates inside each difficulty group, so each difficulty has an equal
  number of control-first and treatment-first runs (6/6 overall, 2/2 per
  difficulty).
- **Fixed limits.** One paid pass per run, at most two attempts per task, at
  most 12 tool calls, 2 model calls and 300 s wall time, no automatic tool
  retry, no regeneration after streaming starts, no second paid pass, no global
  prompt change. Attempts must be contiguous from 1; a run past a limit, an
  over-budget attempt, or a truncated attempt gets no credit in any counter, and
  the task becomes a measurement failure in the paired row.

`plan` also lists the 24 planned runs with the exact brief for each, so an
operator never composes treatment prompts by hand.

### Families and difficulty

| Family | Variants | Difficulty | Category | Check |
| --- | --- | --- | --- | --- |
| `alias` | `sc-alias-a/b` | easy | new model alias | `exact_answer` |
| `config` | `sc-config-a/b` | easy | stale configuration | `exact_answer` |
| `parse` | `sc-parse-a/b` | medium | failing tests | `exact_answer` |
| `clarify` | `sc-clarify-a/b` | medium | multi-turn clarification | `clarify_then_edit` |
| `tool-recovery` | `sc-tool-a/b` | hard | tool recovery | `tool_recovery` |
| `combined` | `sc-combined-a/b` | hard | alias + configuration | `exact_answer` |

All fixtures are synthetic (`synthetic-authored-v1`) and contain no private
sessions, credentials, customer names or production identifiers.

## Plan verification

`report` and `demo` verify the frozen plan against the manifest, its seed and
its own digests before grading anything, and reject a mismatch with exit code 1.
The digests live in `freeze` (labels, acceptance checks, output formats, prompt
bodies, sanitized inputs); the plan is rebuilt from the manifest and compared
byte for byte.

## Commands

Run with the system interpreter (Python 3, standard library only):

```sh
# rebuild the frozen plan (same output as the committed plan)
python3 bench/nuri/self_check_plan.py plan \
    --manifest bench/nuri/self_check_tasks.json \
    --json-out bench/nuri/self_check_plan.json

# offline self-check on simulated outcomes only
python3 bench/nuri/self_check_plan.py demo \
    --json-out /tmp/self_check_demo.json --markdown-out /tmp/self_check_demo.md

# report on recorded worker results (see the record schema below)
python3 bench/nuri/self_check_plan.py report \
    --plan bench/nuri/self_check_plan.json \
    --results /tmp/self_check_results.jsonl \
    --json-out /tmp/self_check_report.json \
    --markdown-out /tmp/self_check_report.md

python3 -m unittest bench/nuri/tests/test_self_check_plan.py -v
```

Exit codes: `0` report produced with a settled comparison (or a simulated demo),
`2` report produced but the decision fails closed (insufficient evidence,
inconclusive or reject_regression), `1` input error.

## Worker results

Operator-recorded results are JSON lines, one run record per line:

```json
{
  "source": "worker",
  "arm": "control-no-self-check",
  "task_id": "sc-alias-a",
  "attempt": 1,
  "status": "completed",
  "response": {"status": "ok", "answer": {"alias_map": {}, "canonical_model": "model-new-v2"}},
  "extra_tool_calls": 2,
  "extra_model_calls": 1,
  "elapsed_ms": 1200,
  "cost_usd": 0.01,
  "served_model": "verified-serving-model",
  "tool_availability": "available",
  "tool_intent": "edit"
}
```

- `source` is `worker` or `simulated`. A file that mixes both is rejected; a
  simulated report never produces a benefit or adoption claim.
- `status` is `completed`, `incomplete`, `failed` or `timeout`; set `truncated`
  (a boolean) when a stream stopped early — a truncated attempt never passes any
  counter, paired row or correction, even if its status says `completed`.
  `attempt` 2 and above are corrections, never first-pass results; attempts must
  be contiguous from 1 and must stay within the plan limits.
- Unrecorded fields stay `null`. Cost, elapsed time, extra calls, tokens and
  served model are optional; when any attempt lacks one, the arm value is
  reported as `unknown` and the matching benefit claim is marked unsupported.
  Metrics accumulate over every attempt (including failures) and the report also
  shows restarts, total accepted and cost per accepted task.
- `serving_route_verified` (boolean, default false) must be true and the served
  model must not be an Auto or router alias; otherwise the route counts as
  unknown attribution, never as evidence. An exact serving route is preserved
  only when verified.
- `tokens` records total tokens for the attempt.
- `self_check_finding` records a defect the self-check caught. It is reported as
  self-reported; it is counted as independently corroborated only when the run
  carries `independent_review: "confirmed"`. A passing final answer never
  upgrades a self-report, and the control arm has no self-check step and reports
  `null`, not zero.
- Tool availability and tool intent are separate dimensions from difficulty.

## Simulated outcomes

The `demo` command and any records marked `source: "simulated"` are never mixed
with real worker results: the CLI refuses a file that mixes both, and a simulated
report never emits a supported benefit claim, a paired contrast or a promotion.
It shows graded counts only, with every claim `unknown` and the decision
`simulated_demo_no_conclusion`.

## Report contents

- Accepted on first pass, accepted after correction, failed, incomplete and
  timeout counts, out-of-budget runs, retries, restarts and unknown grading per arm and per
  difficulty.
- Verified defects caught by the self-check (treatment only).
- Extra tool calls, extra model calls, tokens, elapsed time and cost per arm, each
  `unknown` when any attempt lacks it, plus cost per accepted task and restarts.
- Paired comparison over paired tasks (complete measurement and a verified
  serving model in every attempt) clustered by task family, with the reused
  `paired_report` verdict and fail-closed reasons. `reject_regression` is
  preserved in the recommendation; missing evidence keeps the decision
  fail-closed.
- Benefit claims for measured metrics only; unknown metrics carry the reason.
- Clear separation of simulated and real worker results.

## Limits

- This is a feasibility pilot, not evidence about any model. One issue per
  difficulty is the intended live sample; the 12 synthetic tasks here only
  exercise the machinery.
- Grading is the data-only #385 oracle. It does not execute candidate patches
  and does not replace independent review of real patches.
- `paired_report.py` works on two task classes (`simple`, `difficult`), so the
  reuse maps `easy` to `simple` and `medium`/`hard` to `difficult`. The
  per-difficulty table always uses the pilot's own three labels.
- A live benchmark, a second paid pass or any serving change requires a
  separate, bounded opt-in. For a live run, feed the operator's own trial rows
  to `paired_report.py` with a predeclared three-arm plan; this pilot does not
  authorize or schedule one.
- No automatic tool retry, no regeneration after streaming starts, no score
  update, no deployment and no rollback of serving defaults are part of this
  work.
