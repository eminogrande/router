# Reply guidance five-arm plan and report (#456)

Created: 2027-01-01
Last edited: 2027-01-01

Offline half of the reply-guidance measurement in
[REPLY_GUIDANCE.md](../../docs/REPLY_GUIDANCE.md): compare `off`,
`action_first`, `terse`, `minimal_changes` and `combined` on the same synthetic
tasks, budgets and models, and report correction rounds, successful tool use,
strict-format parity, total tokens (including the added guidance input),
elapsed time, compliance and remaining uncertainty. It freezes the plan and
grades operator-recorded results; it runs no model, opens no network
connection, executes no candidate code and authorizes no live run or serving
change.

## What exists

| File | Purpose |
| --- | --- |
| `bench/nuri/reply_guidance_plan.py` | plan generator, fail-closed record validator, report and offline demo |
| `bench/nuri/reply_guidance_tasks.json` | 10 synthetic tasks (5 families x variants A/B) derived from `self_check_tasks.json`, adding `output_mode` and `scenario` |
| `bench/nuri/reply_guidance_plan.json` | the committed frozen plan (seed 456) |
| `bench/nuri/tests/test_reply_guidance_plan.py` | offline unit tests |

New code was avoided where the repository already has it:

- **Acceptance checks** come from `repo_tasks.py` (#385). The manifest is a
  `repo_tasks` manifest; every response is graded by the same authored oracle
  through `repo_tasks.evaluate_response`, and every arm gets the identical
  executable check for a task.
- **Paired statistics and fail-closed decisions** come from `paired_report.py`
  (#436): the report builds paired arm rows and calls `summarize_arm`,
  `compare`, `decide` and `cluster_bootstrap_ci` for each guided arm against
  `off` (`min_pairs` 4, `min_pairs_per_class` 2, 500 bootstrap replicates,
  seed 456, zero margins).
- **Correction and attribution vocabulary** comes from `auto_worker_report.py`
  (#405): `classify_turn` facts, `single_model` / `fallback` / `switched_models`
  / `unknown` attribution and the `fresh_worker` / `reviewer` fix-round keys.
- **The turn classifier** for refusal/retry attribution is the same `_label`
  helper, so the report speaks the same #405 language.

## The frozen plan

`plan` builds the plan from the manifest and a fixed seed and is deterministic:
`bench/nuri/reply_guidance_plan.json` is reproducible byte for byte.

- **Arms.** `off`, `action_first`, `terse`, `minimal_changes`, `combined`. The
  only difference between arms is the router reply-guidance flags; the user
  brief, model and budget are identical (`user_brief_identical_across_arms`).
  `combined` enables all three fragments in the order action-first, terse,
  minimal changes, matching `translate.AppendReplyGuidance`.
- **Fragments pinned to the Go source.** `fragments` in the plan repeats the
  exact `translate.ReplyGuidance*` text from
  `internal/translate/reply_guidance.go` (including the shared preservation
  sentence). The unit tests parse the Go file and fail on any drift, and fail if
  a fragment loses the requested-language, complete-answer, explicit-requirement,
  tool-call or safety guardrail.
- **Tasks.** 10 synthetic tasks in the `repo_tasks` manifest schema, with no
  private data, model identifiers or credentials: five families (`alias`,
  `config`, `parse`, `tool-recovery`, `combined`) x variants A/B. Each task
  carries an authored difficulty and a `category` matching the self-check pilot.
- **Output mode.**
  - `output_mode: "text"` (7 tasks) receives the arm's fragment on Auto requests.
  - `output_mode: "strict"` (3 tasks) declares strict structured output, where
    the router suppresses guidance; the plan expects guidance suppressed in every
    arm and byte-identical request bytes across arms (`request_strict`).
- **Scenario.** Every task carries one `scenario`:
  - `plain` (5 tasks): exactly one 2xx upstream attempt.
  - `upstream_failure` (2 tasks: `rg-config-a`, `rg-parse-b`): the first attempt
    is refused and a retry succeeds.
  - `model_switch` (3 tasks: `rg-config-b`, `rg-tool-b`, `rg-combined-a`): the
    turn starts on a refused attempt and ends on a 2xx served by a different
    model, read back through the served-model identity.
- **Balanced order.** Every task runs in all five arms (`tasks_per_arm` 10 each,
  50 runs). A seeded shuffle fixes task order and rotates the arm order so each
  arm takes the first slot equally often (2/2/2/2/2 overall).
- **Fixed limits.** One paid pass, at most 2 attempts, 8 tool calls, 2 model
  calls, 240 s wall time, no automatic tool retry, no regeneration once streaming
  starts, no second paid pass, no global prompt change. Attempts must be
  contiguous from 1; a truncated or over-budget attempt gets no credit.

## Plan verification and fail-closed validation

`report` and `demo` verify the frozen plan against the manifest, its seed and
its own digests before grading anything. A mismatch is an input error (exit 1).
Input shape errors are caught at parse time:

- unknown plan schema, plan fields or freeze digest mismatch;
- unknown record fields, missing required fields, non-contiguous or duplicate
  attempts, unknown arm/task, mixing `simulated` and `worker` sources;
- invalid compliance keys (only a fragment enabled for that arm), verdicts or
  boolean flags; tool `ok` calls exceeding total calls; negative or non-integer
  token/elapsed/cost values; invalid upstream attempt statuses; failed records
  with no failed upstream attempt or failed records carrying a `failure_kind`
  only valid on completions.

Contradictions between a record and the frozen plan are **measurement failures**,
not input errors: the task is withheld from grading (unknown), the arm's
comparison fails closed and the report exits 2. These include:

- guidance applied on a strict task, or guidance suppressed on a text task of a
  guided arm;
- a guidance digest differing from the frozen fragment text (drift), or guidance
  text present on the `off` arm;
- a compliance verdict of `compliant`/`violated` for guidance that was not
  applied;
- strict-format request bytes differing across arms;
- a refused attempt that was billed (positive `cost_usd` on a failed record);
- a scenario that did not happen (a `model_switch` task with one attempt or no
  model switch; a `plain` task with a non-2xx or extra attempt; a retry that did
  not end on a 2xx);
- a served model identity that is missing, unverified or an alias, or a
  `served_model` that disagrees with the last served upstream attempt.

Each guided arm has its own comparison against `off` and its own decision; the
report fails closed if **any** arm is unsettled (`insufficient_evidence`,
`inconclusive` or `reject_regression`). `simulated` records never mix with
`worker` records, never reach `decide()`, and always report
`simulated_not_evaluated` with no benefit claim.

## What the report measures

Per arm: correction rounds (retries per task), accepted first pass / after
correction, total accepted, failures by kind, timeouts, unknown grading, unknown
model attribution, tool use (tasks, calls, ok rate, accepted), compliance
(compliant / violated / unknown, rate over judged tasks), fix rounds, token and
cost totals, elapsed time, and attribution counts.

- **Total tokens include the added guidance input.** Each arm reports
  `total_tokens` = measured prompt + completion tokens, `guidance_input_tokens`
  (the fragment overhead), and `tokens_without_guidance_overhead` so matched
  briefs compare on equal footing. A token value missing on any attempt makes
  the metric `known: false` and every benefit claim that needs it unsupported
  (not estimated).
- **Successful tool use** is the accepted tool-recovery tasks whose tool calls
  all succeeded; `tool_recovery` is the only oracle that calls tools.
- **Strict-format parity** compares the `request_sha256` across all five arms for
  every strict task; any difference is a violation and fails the report closed.
- **Scenario rows** report the synthetic `upstream_failure` and `model_switch`
  tasks separately: attempts, model switch, served model and grade per arm.
- **Compliance** is an operator judgement on the recorded reply against the
  arm's enabled fragments; unknown judgements are reported and never counted as
  compliant. `off` has no compliance rate (no guidance to obey).
- **Remaining uncertainty** lists every shortfall by name: `simulated_only`,
  `off_router_requests`, `missing_pairs[arm]`, unknown metrics, unknown
  compliance, `fix_rounds_unknown`, `unknown_serving_attribution`,
  `single_run_per_arm`, `strict_format_parity_violation` and
  `instruction_is_best_effort`.
- **Benefit claims** are only emitted per arm and metric against `off`, and only
  when both arm and off are known, every task paired and evidence supported; a
  simulated or partial report claims nothing.

## Commands

Run with the system interpreter (Python 3, standard library only):

```sh
# rebuild the frozen plan (same bytes as the committed plan)
python3 bench/nuri/reply_guidance_plan.py plan \
    --manifest bench/nuri/reply_guidance_tasks.json \
    --json-out bench/nuri/reply_guidance_plan.json

# offline demo on simulated outcomes only (never evidence)
python3 bench/nuri/reply_guidance_plan.py demo \
    --plan bench/nuri/reply_guidance_plan.json \
    --json-out /tmp/reply_guidance_demo.json \
    --markdown-out /tmp/reply_guidance_demo.md

# report on operator-recorded worker results
python3 bench/nuri/reply_guidance_plan.py report \
    --plan bench/nuri/reply_guidance_plan.json \
    --manifest bench/nuri/reply_guidance_tasks.json \
    --results /tmp/reply_guidance_results.jsonl \
    --json-out /tmp/reply_guidance_report.json \
    --markdown-out /tmp/reply_guidance_report.md

python3 -m unittest bench/nuri/tests/test_reply_guidance_plan.py -v
```

Exit codes: `0` settled report (or simulated demo), `2` report produced but the
decision fails closed, `1` input error.

## Worker results

Operator-recorded results are JSON lines, one run record per line. Records carry
the plan's `task_id` and `arm`, and must not embed a model identifier in any
brief.

```json
{
  "source": "worker",
  "arm": "terse",
  "task_id": "rg-parse-a",
  "attempt": 1,
  "status": "completed",
  "response": {"status": "ok", "answer": {"fixed": true}},
  "guidance_applied": true,
  "guidance_sha256": "<digest of the frozen terse fragment>",
  "request_sha256": "<digest of the exact outbound request for this arm>",
  "upstream_attempts": [
    {"status": 200, "model": "served-model-v1", "provider": "served-provider"}
  ],
  "served_model": "served-model-v1",
  "serving_route_verified": true,
  "measured_on_router": true,
  "compliance": {"terse": "compliant"},
  "tool_calls": 0,
  "tool_calls_ok": 0,
  "input_tokens": 919,
  "output_tokens": 200,
  "guidance_input_tokens": 19,
  "elapsed_ms": 1000.0,
  "cost_usd": 0.01,
  "fix_rounds": {"fresh_worker": 0, "reviewer": 0}
}
```

Required fields: `source`, `arm`, `task_id`, `attempt`, `status`,
`guidance_applied`, `request_sha256`, `upstream_attempts`. `source` is `worker`
for real records; omitted fields are reported as unknown, never estimated.
Guidance in a strict task is never applied, so its records set
`guidance_applied: false` and omit `guidance_sha256`; the `off` arm does the
same.

## Tests

`bench/nuri/tests/test_reply_guidance_plan.py` covers, with zero live calls and
the socket blocked:

- the committed plan rebuilds byte for byte and verifies;
- every arm runs every task with the identical brief; fragments equal the Go
  source and carry every preservation guardrail;
- strict tasks suppress guidance and share request bytes;
- fail-closed plan and record validation (digests, sources, shapes, attempts,
  compliance keys);
- semantic contradictions become measurement failures and fail the decision
  closed (guidance on strict, digest drift, missing guidance, billed refusal,
  scenario mismatch, parity violation, off-router records);
- report fields, token overhead accounting, compliance rate, tool use,
  correction/fix rounds, attribution, scenario rows and uncertainty names;
- simulated demos never claim a benefit; CLI exit codes and output files.

## Not in scope

No live benchmark, no primary-model call, no serving or flag default change, no
score or catalog update, no routing change, no production activation. Any live
five-arm run is a separate, bounded, operator-approved step outside this plan.
