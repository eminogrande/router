# Independent pre-merge review and judge calibration

Offline verification of independent pre-merge review evidence and judge
calibration for benchmark judges and candidate changes (#435). Standard
library only. It reads structured JSON that an operator imports by hand from
independent external sessions, such as Codex and Antigravity, and writes only
the two report files given on the command line. It makes no network call, sends
no session data or patches, changes no scores and never merges anything.

The helper is `bench/nuri/pre_merge_review.py`. Reviews are imported manually:
the operator copies only the structured review record from an independent
session. Keep reviewers outside Auto, including rescue sessions: `served_by`
must be a non-empty string, and any value whose tokens (split on
non-alphanumeric characters, case-insensitive) include `auto` — `auto`,
`weave-auto`, `402-router/auto`, `auto-rescue`, `weave-auto-rescue`,
`auto/anything` and similar — is rejected as fallback. A missing or non-string
`served_by` is rejected the same way.

## Review bundle

```json
{
  "schema": "nuri_pre_merge_review_v1",
  "target": {
    "revision": "<exact commit id>",
    "task_id": "rt-alias-01",
    "task_version": "task-v1",
    "rubric_version": "rubric-v1"
  },
  "author": {"identity": "author-pi", "family": "pi"},
  "expected_reviewers": ["reviewer-codex", "reviewer-antigravity"],
  "reviews": [
    {
      "reviewer_id": "reviewer-codex",
      "reviewer_family": "codex",
      "independent": true,
      "served_by": "codex",
      "revision": "<exact commit id>",
      "task_version": "task-v1",
      "rubric_version": "rubric-v1",
      "decision": "approve",
      "evidence": "read the diff and reproduced the fixture",
      "findings": []
    }
  ]
}
```

A `reviews` entry records reviewer identity, independence, the exact revision,
task and rubric versions, the decision (`approve`, `request_changes`, `reject`
or `abstain`) and evidence. Revisions must be an exact 40-character hexadecimal
commit id (`^[0-9a-fA-F]{40}$`); anything else is an input error. Uppercase hex
is accepted and lowercased before comparison. Identity, family, duplicate and
expected-reviewer matching is case-insensitive. An optional review-level
`findings` list carries `defect_category`, `evidence`, `infrastructure_failure`,
`regression_ref`, `fix_ref`, `finding_id` and `status` (`open` or `withdrawn`,
with an optional `withdraws` finding id). A finding without a defect category
or evidence is dropped and listed under `rejected_findings`.

Rejected evidence stays visible:

- `self_review` — the reviewer identity is the author identity
  (case-insensitive), or `served_by` matches the author identity.
- `not_independent` — `independent` is not `true`, the reviewer family is the
  author family (case-insensitive), or `served_by` matches the author family.
- `auto_fallback` — the reviewer was served through Auto (including rescue
  aliases such as `weave-auto`), or `served_by` is missing or not a non-empty
  string.
- `stale_revision` — the review applies to a different revision.
- `version_mismatch` — the task or rubric version differs from the target.
- `duplicate` — the same reviewer (case-insensitive) already reviewed that
  revision.
- `missing_metadata` / `missing_evidence` — required fields are missing.

An expected reviewer with no record abstains (`missing_reviewer`) and stays
visible in `visible_abstains`. An expected reviewer whose record was rejected,
or who abstains, also counts as missing expected evidence: the gate abstains
and never clears on absent or refused evidence. An accepted reviewer that
abstains stays visible.

The bundle may also carry the privacy policy fields `opt_out` (boolean),
`retention_days` (non-negative integer) and `deletion`
(`{"policy": "<text>", "requested": ["finding:<id>"]}`). They are validated and
recorded in the report. When `opt_out` is set, no finding is attached; findings
listed in `deletion.requested` are removed from the attached set and counted
under `deleted`.

## Judge calibration

```json
{
  "schema": "nuri_judge_calibration_v1",
  "rubric_version": "rubric-v1",
  "judges": ["judge-a", "judge-b"],
  "cases": [
    {
      "case_id": "case-1",
      "domain": "coding",
      "kind": "executable_ground_truth",
      "ground_truth": "fail",
      "test_ref": "bench/nuri/repo_tasks/tasks.json::rt-alias-01",
      "judge_verdicts": {"judge-a": "pass", "judge-b": "fail"}
    }
  ],
  "adjudications": [
    {"case_id": "case-1", "adjudicator_id": "operator-1", "decision": "fail", "rationale": "test fails"}
  ]
}
```

Case kinds are `executable_ground_truth`, `plausible_incorrect` and
`strict_format_failure`. `executable_ground_truth` and `plausible_incorrect`
require a non-empty `test_ref` so the ground truth is reproducible; a missing
test reference is an input error. `plausible_incorrect` is a plausible but
wrong answer that a judge must fail. `strict_format_failure` marks a judge
reply that does not parse as `pass`, `fail` or `abstain`.

The case ground truth always wins: `effective_decision` is the reproducible
test result, never a majority vote or a conflicting adjudication. The report
gives per-judge and per-domain sample counts, agreement rates, false passes,
false failures, strict-format failures and disagreements. Judge disagreement
requires an operator adjudication; unadjudicated disagreements stay in
`adjudication_required`, and an adjudication that contradicts the ground truth
is listed in `adjudication_conflicts`. A declared judge with no graded verdict
is listed in `uncalibrated_judges`.

Adjudications are validated strictly: `rubric_version` is required and must be
a non-empty string; every adjudication needs a non-empty `rationale`; a
duplicate adjudication for the same case or an adjudication for an unknown case
is an input error; and the adjudicator must not match the review author or any
reviewer identity (case-insensitive).

## Gate

`build_report` combines the review bundle and the optional calibration into one
report whose decision is `cleared`, `blocked` or `abstain`:

- `abstain` — no accepted review, or a missing expected reviewer.
- `blocked` — a review requested changes, an open product defect finding
  remains, the calibration rubric version is stale, a declared judge is
  uncalibrated, or a judge disagreement is unadjudicated or conflicts with a
  reproducible test.
- `cleared` — independent accepted reviews approve with no blocking reason.

Infrastructure failures are counted separately from product defects and stay
visible without being counted as product defects. Repeated comments with the
same defect category, evidence and regression reference collapse into one
finding with `repeats` and `repeats_collapsed`, so a repeated comment is never
counted as a separate defect. When a product defect and an infrastructure
failure collapse together, the product defect wins regardless of order. A
finding only becomes withdrawn when its own `status` is `withdrawn` or another
finding withdraws it by id; an open finding that carries a `withdraws` target
keeps its open status and still withdraws the referenced finding. A withdrawn
finding leaves `open` and appears under `withdrawn`.

## Operator steps

```sh
python3 bench/nuri/pre_merge_review.py \
  --review-bundle /tmp/review-bundle.json \
  --calibration /tmp/judge-calibration.json \
  --json-out /tmp/pre_merge_report.json \
  --markdown-out /tmp/pre_merge_report.md
```

Exit codes: `0` cleared, `2` blocked or abstain (fail-closed), `1` input
error. Without `--json-out` the report prints to standard output. The report is
deterministic for identical input. All input and output paths are resolved
(including symlink and hardlink equivalence) before anything is written: if
`--json-out` or `--markdown-out` collides with `--review-bundle`,
`--calibration` or each other, the run exits `1` without writing anything.

Offline tests:

```sh
python3 -m unittest bench.nuri.tests.test_pre_merge_review -v
```

## Rollback

The helper has no runtime, routing, score or automated merge effect. To roll it
back, revert the commit that added `bench/nuri/pre_merge_review.py`, its tests
and this page. Nothing is deployed, scheduled or retained outside the report
files the operator writes.

## Limits

- Reviews are imported by hand; there is no live integration and no automatic
  upload of session content.
- The calibration set is small and synthetic; false-pass and false-failure
  counts describe only the supplied cases and are not a claim about production
  traffic.
- Retention and deletion are recorded, not enforced by a background job; the
  operator deletes the report files and bundle themselves.
