# Offline task-domain audit and frozen candidate

This is an offline evaluation only. It adds no runtime routing behavior, no
prompt-ID exceptions, no model-specific rules, no production data and no paid
calls. The frozen holdout is unchanged.

## Fixtures and versions

- Holdout: `bench/nuri/holdout/prompts.jsonl`, manifest provenance
  `synthetic-nuri-v1`, 300 prompts, manifest SHA-256
  `f831ec563a2a873b2c35c066eca4f0764809d22f91ec8d7355b617b668c452a9`.
  `latency.load_prompts` verifies the manifest on every run.
- Separate extra Go tasks: `bench/nuri/go_tasks/prompts.jsonl`, 8 prompts,
  reported separately from the 300-prompt holdout.
- Candidate: `bench/nuri/domain_candidate.py`, frozen as authored as
  `domain-candidate-v1` with file SHA-256
  `cb2f526eb6b528b148b4104c03042785fae7eaad4ce3961d02116fa0d6992b6f`.
  It is not wired into the sidecar or router.

## Baseline reproduction

Command (from the repository root):

```sh
python3 bench/nuri/domain_audit.py baseline \
  --out bench/nuri/out/domain_baseline.json
```

This uses the manifest-verified holdout, the existing
`bench/nuri/pref_ab.py::sidecar_request` builder,
`bench/nuri/eval_model.py::prompt_domain` for evaluation labels, and
`sidecars/nuri-scorer/scorer.py::classify_task_domain` with
`stage1.extract_stage1`. Evaluation labels are excluded from the scorer
request; the test suite asserts that `category`, `expected_tier` and
`target_difficulty` never enter it.

On the frozen 300 holdout prompts: evaluator labels are 160 coding, 65
general, 50 reasoning, 25 tools. Baseline classifier predictions are 94
coding, 157 general, 24 reasoning, 25 tools. Of the 160 evaluator-coding
prompts, the classifier marks 79 coding, 79 general and 2 reasoning.
Macro F1 is 0.6961, accuracy 0.6300. Per-domain precision / recall:

| domain | precision | recall | support |
| --- | ---: | ---: | ---: |
| coding | 0.8404 | 0.4938 | 160 |
| reasoning | 0.9167 | 0.4400 | 50 |
| tools | 1.0000 | 1.0000 | 25 |
| general | 0.4013 | 0.9692 | 65 |

All prompt-level disagreements, confusion matrix and per-domain metrics are in
`bench/nuri/evidence/domain_baseline.json`. The 8 Go tasks are in the separate
`go_tasks` section of that report (baseline macro F1 0.5000; evaluator labels are 6 coding, 1 reasoning,
1 tools, while baseline predicts 6 coding and 2 tools).

## Rubric and stratified audit

Rubric in `bench/nuri/evidence/domain_rubric_audit.json`:

- `coding`: write/modify/fix/debug/refactor/test concrete code, SQL, schema,
  config or markup, including short code edits and concrete code-defect fixes.
- `reasoning`: design/audit/analyze/evaluate architecture, security,
  distributed-systems or tradeoffs without a primary concrete code edit task.
- `tools`: deciding context is actual observed tool activity (tool calls,
  results or error history), not merely declared tool schemas.
- `general`: conceptual questions/explanations, simple Q&A, data formatting,
  and non-code uses of programming terms.
- Decision rule: classify the requested work, not declared tools or incidental
  technical vocabulary. A concrete code/query repair or implementation
  outranks explanatory prose in mixed requests.

The deterministic stratified sample is 36 prompts covering SQL (6), debugging
(6), short edits (6), non-coding uses of programming terms (6), tool history
(6) and mixed/API refactor tasks (6), plus 4 supplemental edge cases from the
full disagreement list. The adjudication is an author audit, **not** an
independent label set. Summary: 16 agreements, 17 classifier mistakes, 5
evaluator mistakes (conceptual questions matched by the evaluator's fallback
regex, such as "status code", "Python", "SQL" or "hex code") and 2 ambiguous
mixed/markup edits. The candidate was correct on 34/40 under the provisional
rubric adjudication; baseline was correct on 19/40.

## Go request shape and negative controls

`internal/translate/envelope.go::HasTools` is true whenever the structural
request has a nonempty `tools` schema array. That is an eligibility/capability
signal, not evidence that a tool was called. The replay request carries
`has_tools`, `tools`/`available_tools` and conversation messages, and
`stage1.extract_stage1` sets `has_tools` from declared availability.

The baseline `classify_task_domain` returns `tools` as soon as
`stage1.has_tools` is true, so schema-only requests become tools tasks. The
candidate leaves tool eligibility untouched and separates domain: it only
returns `tools` for actual tool activity (`tool_call_count`,
`consecutive_tool_errors`, or tool/tool_result messages/tool calls in
conversation history), then classifies content otherwise.

Synthetic negative controls (`domain_audit.py controls`) include schema-only
SQL, general and reasoning requests with nonempty tool schemas, schema-only
quick edit, no-tools coding, actual tool-error history and an assistant tool
call. Baseline passes 4/8 controls (all schema-only cases become tools);
candidate passes 8/8.

## Candidate development comparison (not independent)

```sh
python3 bench/nuri/domain_audit.py compare --with-go \
  --out bench/nuri/out/domain_candidate_dev.json
```

On the frozen holdout evaluator labels (development only, not independent):
macro F1 0.6961 -> 0.8661, paired bootstrap 95% CI for delta
[0.1179, 0.2281], exact McNemar improved 86 / worsened 28. Candidate per-domain
recall: coding 0.6750, reasoning 1.0000, tools 1.0000, general 0.9846.
Measured offline added latency over 10 rounds x 300 requests: mean -4.17 us,
p95 -2.08 us (candidate was not slower in this run). Full details,
prompt-level disagreement arrays (`baseline_disagreements`,
`candidate_disagreements`), confusion matrices and changed predictions are in
`bench/nuri/evidence/domain_candidate_dev.json`, with the same fields as the
command above. These dev scores were not used to tune the frozen candidate
further.

### External independent audit summary (issue-owner supplied evidence)

The issue owner supplied a separate external audit over 40 independently
authored cases (10 per category), where tool requests count as tools even
without previous tool use. On those cases baseline scored 19/40 correct and
the frozen candidate 21/40; macro F1 was 0.4596 -> 0.5563, paired bootstrap
delta 95% CI [-0.0493, 0.2442], exact McNemar p=0.7744, and tools recall
10/10 -> 5/10. Under matched baseline history, 15 labels changed and 13
winning model choices changed (five included candidates), using the
feature-only v0.3.0 scorer. There was no live inference and this evidence makes
no claim of quality gain. It also does not establish better answers and does
not support a routing change.

## Repeatable commands

Use a Python environment with the sidecar dependencies (`xgboost==3.4.1`,
`httpx`, `numpy`, `PyYAML`, etc.). From the repository root:

```sh
python3 bench/nuri/domain_audit.py baseline \
  --out bench/nuri/out/domain_baseline.json
python3 bench/nuri/domain_audit.py sample \
  --out bench/nuri/out/domain_sample.json
python3 bench/nuri/domain_audit.py controls
python3 bench/nuri/domain_audit.py compare \
  --prompts /path/to/unseen.jsonl --labels /path/to/labels.jsonl \
  --with-go --out bench/nuri/out/independent.json
python3 bench/nuri/domain_audit.py predict \
  --prompts /path/to/unseen.jsonl --classifier candidate \
  --out bench/nuri/out/unseen_predictions.jsonl
python3 -m unittest bench/nuri/tests/test_domain_audit.py -v
```

Labels are JSONL records `{"id": "...", "domain": "coding"}` (one per prompt;
invalid, duplicate or missing IDs are rejected, and all primary prompt IDs must
be covered). A `--labels` file is operator supplied: the harness cannot verify
who authored it or how, so `evaluation_labels_independent: true` only means
the run scored against that file instead of evaluator `prompt_domain` labels.
It is **not** proof of independence. Output paths that alias an input path or
an adjacent input `manifest.json` are rejected. When `--with-go` is used with
operator-supplied labels, the 8 Go tasks are always scored against evaluator
`prompt_domain` labels and explicitly marked
`"label_source": "evaluator_prompt_domain_only"`, because the label file covers
only the primary prompt set. The solver input never receives any labels.

## Dependency note

This authoring environment lacked `xgboost`, `httpx` and `numpy`, so local test
and CLI runs used uncommitted import-only stubs under `/tmp`; no stub is
committed to the repository. The original nine tests also passed in the issue
owner's real-dependency run. The added prompt-ID, label-coverage, bootstrap
and manifest-alias validation tests run without those sidecar imports locally
(12 tests total passed locally). No network, secrets, paid calls or production
changes are used by this module.

## Limitations

- The evaluator's `prompt_domain` fallback regex mislabels some conceptual
  technical questions as coding; the audit separates those from classifier
  errors rather than silently treating evaluator labels as ground truth.
- Holdout development metrics use those evaluator labels and are not
  independent evidence. The independent set is small (40 prompts) and shows
  mixed gains, including missed tool tasks.
- The candidate is a small rule-based baseline, not a trained model; it misses
  some short edits and debugging explanations, and mixed tasks remain
  ambiguous.
- Domain labels do not measure answer quality, and no routing default or
  production claim is changed here.
