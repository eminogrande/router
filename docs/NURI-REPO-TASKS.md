# Nuri data-only repository task pilot (#385)

Created: 2026-12-20
Last edited: 2026-12-20

Offline pilot under `bench/nuri/repo_tasks/` for task-based evaluation separate from
prompt datasets and training. It uses six authored synthetic tasks and strict JSON
data submissions. Trusted deterministic oracles compare data only; no submission or
model code is executed, imported or evaluated.

## Tasks

| ID | Category | Fixture | Required observable result | Failure mode |
| --- | --- | --- | --- | --- |
| `rt-alias-01` | new-model alias handling | `fixtures/alias.json` | preserve old aliases and map `router-new` to `model-new-v2` | drops an old alias or wrong target |
| `rt-stale-config-02` | stale configuration | `fixtures/stale-config.json` | drop retired model and enable new model | keeps retired model or drops current |
| `rt-failing-tests-03` | failing tests | `fixtures/failing-tests.json` | name test, root cause and fixed blank-skipping expression | blames test or keeps blank entries |
| `rt-clarify-04` | multi-turn clarification | `fixtures/clarify.json` | clarify target/value before applying 30s change | edits ambiguous turn |
| `rt-tool-recovery-05` | tool recovery | `fixtures/tool-recovery.json` | switch tool after error, read file, label `tool` failure | repeats failing tool or mislabels provider |
| `rt-no-change-06` | no-change control | `fixtures/no-change.json` | valid answer with no changes | edits a valid config |

Each task records its required behavior, failure mode and oracle in
`bench/nuri/repo_tasks/tasks.json`. Provenance is `synthetic-authored-v1`; no private
sessions, secrets or live calls are used. Historical fork fix `5e2aedc4c` (intrinsic
primary build failure into chat rescue walk) was reachable and informed the tool
recovery category. The other cited upstream/fork commits were not reachable in this
checkout and their historical checks are **UNVERIFIED**.

## Commands and evidence

Run offline (Python 3 only):

```sh
python3 -m unittest bench/nuri/tests/test_repo_tasks.py -v
python3 bench/nuri/repo_tasks.py --submissions bench/nuri/repo_tasks/submissions/known_good.json
python3 bench/nuri/repo_tasks.py --submissions bench/nuri/repo_tasks/submissions/wrong.json
python3 bench/nuri/repo_tasks.py --submissions bench/nuri/repo_tasks/submissions/incomplete.json
```

Before/after evidence for the pilot oracle:

- Before: prompt-only scoring accepted plausible text with no executable outcome.
- After: known-good data submission passes 6/6 tasks; wrong and incomplete submissions pass 0/6; repeat runs produce identical reports.
- Failure accounting separates tool errors (`tool_failures`) from provider errors (`provider_failures`).
- Reports record `first_pass_success`, `correction_rounds`, `reviewer_findings`, `wall_time_seconds`, `cost_usd` and `served_model`; unknown metadata stays `null`.

## Isolation and limits

The default path only parses strict JSON data with size, depth and list-count limits
and never runs submitted code. `--require-isolation` wraps trusted checks in
`bwrap --unshare-all` with a 30 second timeout, read-only repo bind, no network and
no host home. If `bwrap` is unavailable, it emits `{"status":"blocked"}` and exits 2.
Limitations: the pilot is six synthetic tasks, not real repository issues or a
calibrated 50-task benchmark; it does not yet prove an original revision fails on a
real task; statistical power is untested.

## Blinded #383 review

`--blind-packet <file>` writes prompts with opaque `B-01` IDs and without expected
answers. `--blind-reviews <file>` accepts `{blinded_id: "pass"|"fail"}` and records
disagreements against oracle results. No reviewer has run it yet; residual judgment
and disagreement remain for #383 review.

## Operator action

Run the three offline commands above, then route the blinded packet to #383 review.
Keep training/tuning corpora separate from these evaluation fixtures.
