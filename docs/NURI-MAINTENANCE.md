# Maintaining open-model routing quality

Start with one question. **On the same tasks, does Auto finish more work correctly than a strong pinned open model?**
Track the previous fork release and upstream separately. A healthy endpoint, a lower difficulty prediction error
and a faster response each answer a different question.

## Start here

From the repository root, use Python 3.12 with the scorer runtime dependencies
(`PyYAML`, `numpy`, `xgboost`, `httpx` in [sidecars/nuri-scorer/pyproject.toml](../sidecars/nuri-scorer/pyproject.toml)) installed.

```sh
python3 bench/nuri/maintenance.py
```

This runs the offline benchmark tests, verifies the [frozen prompts](../bench/nuri/holdout/README.md)
and prints a checklist. It needs no credentials. The table shows how many enabled entries have each
skill recorded and how many prompts actually test that domain at each sample size. A recorded value
can be stale. Missing skills fall back to general capability. A zero is a recorded value.

Open **Actions → Nuri measurement checklist → Summary** for the [weekly report](../.github/workflows/nuri-measurement.yml).
It also runs on relevant pull requests and on demand. A green check means the measurement code passed
its offline tests. Read the coverage gaps and panel overlap even on a green run.

## What changes when a provider adds a model?

Follow the dependencies in order. Only the first two steps normally need work for a new model.

| Step | Trigger | What to update |
| --- | --- | --- |
| 0. Provider inventory | Daily and after a release | [Discovery and lifecycle](CHORES.md#model-lifecycle-actor) compare two listings from followed providers. Fold aliases into one catalog model, retain each provider route and price, and keep dated builds separate. Review the proposed catalog diff, release new bindings and verify the actual served IDs. |
| 1. Nuri model bench | On a new binding or changed build, then weekly review | Screen reachable additions. Compare each pinned model with Auto on the same prompts. Use the 300 prompts and three verified judges for full calibration before adopting new skill scores. Keep a separate set of unseen tasks for comparison with upstream. |
| 2. EmbeddingGemma 2 | Check after releases or a change in session mix | Check availability, latency and whether short follow-ups lose context. Keep the encoder fixed when the pool changes. Re-embed the training data if its representation changes. |
| 3. XGBoost | Weekly when fresh labelled data exists | Use embeddings plus request signals to predict difficulty. Train a candidate and compare its held-out error and route latency with the current artifact and baseline. A new provider alone needs no retraining. |
| 4. Speed bonus | Refresh timings daily, review weight after pool changes | Benchmark answer latency for each route. Test the ranking bonus separately on easy turns and check task completion before adopting a weight. |
| 5. Anti-collapse | Monitor share daily, review after pool changes | Compare rolling selection share and task success with and without the penalty. Keep the cap only if real tasks support it. An even split is not a quality metric. |

The catalog lists model identities and provider bindings. The [pool](../config/nuri-models.yaml) stores
ranking profiles. Actual availability also requires a working provider route and the caller's entitlement.
Record which provider answered each probe separately. A model-level grade cannot verify every route.

## Who does what and when

Times are UTC. These are intended schedules. Check workflow conclusions and report dates before
assuming a job completed. Scheduled live jobs consume provider quota.

| When | Existing or scheduled work | Operator decision |
| --- | --- | --- |
| Daily 02:15 | [Pool measurement](CHORES.md#pool-measurement) probes routes and refreshes speed and measurement metadata. | Check today's pool report, sample counts and disabled routes. The split job leaves domain skills unchanged. |
| Sunday 03:20 | [Retraining](CHORES.md#retraining) evaluates a candidate when fresh labels are available. | Check the gate report, active artifact and any rollback. |
| Daily 05:00 and every manual upstream merge | [Sync](NURI-UPSTREAM-SYNC.md) checks the merged source, including the offline measurement suite. | Resolve conflicts deliberately. Preserve the fork README, pool, scorer, benchmark and runbook. Recheck live comparisons if selection, session handling, prices or providers changed. |
| Daily 05:30 and after successful releases | [Lifecycle](../.github/workflows/nuri-model-lifecycle.yml) compares provider listings, proposes bindings and retirements, and measures reachable additions. | Review the PR for model identity, open-weight status, authorized bindings, context, price and measured skills. A listing alone cannot establish availability. |
| Daily 06:00 | [Router test](../.github/workflows/daily-router-test.yml) probes the public service. | Triage failures as availability incidents. Passing probes give no evidence of coding correctness. |
| Monday 07:17 | Offline checklist reports the current sample mix, missing skills, judge overlap and call budget. | Review the panel, then run a paired live comparison when funded. Recheck new or changed models before relying on them. |
| First Monday and before routing releases | The first weekly report of the month adds review reminders. | Run separate held-out agent tasks, compare with upstream, and decide whether to retain or revert each change. |

The split [host chores](CHORES.md#the-list) and the older combined [04:00 script](../deploy/nuri/auto-improve.sh)
are alternative setups. Check which is installed. Both default to **four prompts per model** for the
daily sample. That sample cannot establish a quality win. The full 300-prompt calibration is a separate
operator run.

If reports are stale, check the job credential source, the operator token available to the daily test,
and whether the scorer mounts the same config directory that measurement updates. If lifecycle stops
at publication because the previous PR is still open, review that PR before rerunning discovery.
Do not infer a live update from a successful discovery step.

The weekly workflow adds no paid calls, subscriptions, config writes or deployments.

## Weekly comparison checklist

- [ ] **Choose the panel before seeing answers.** Start with two strong open models from different
  families and one independently served judge outside the candidate pool. Shortlist using recent
  independent coding results for the exact versions. Check grading accuracy on examples with known
  test outcomes and deliberately broken answers. Prefer judges that catch real failures. Check family
  aliases and replace a judge that would grade its own answer. If the panel changes, rerun the baseline.
- [ ] **Verify access.** Use explicit IDs on the same authorized router endpoint. A Codex-backed model
  can occupy the outside slot only if the endpoint can actually serve that exact ID. This CLI cannot
  invoke an interactive chat or enroll a subscription. Keep the outside judge out of the open-model
  serving pool. The defaults are fixed and can overlap with the pool. Selection remains manual.
- [ ] **Start small.** Use the same config, task IDs, limits and panel for every arm. One pinned model
  automatically includes Auto. A 30-prompt comparison plans 240 calls before retries
  (two arms × 30 prompts × one answer and three grades). First try one prompt to verify access.
  Raise the limit to 30 for screening and 300 for full calibration only when budget permits.

Set `WEAVE_ROUTER_KEY` through the local secret environment. Supply the complete chat completions URL,
an enabled model ID and three explicit judge IDs through the variables below. This example spends quota.

```sh
python3 bench/nuri/eval_model.py --url "${CHAT_URL:?}" --model "${PINNED_MODEL:?}" \
  --judge-models "${OPEN_JUDGE_A:?}" "${OPEN_JUDGE_B:?}" "${OUTSIDE_JUDGE:?}" \
  --limit 1 --concurrency 1 --output bench/nuri/out/pilot.json
```

- [ ] **Validate the report before using the scores.** Check the exit status, per-model successes,
  selected IDs, judge overlap, sample domains, config and prompt hashes. Archive each run separately
  with the serving revisions and panel. A forced request uses strict passthrough. The evaluator checks
  the router model header first, falling back to the response identity. This verifies what the endpoint
  reports. It cannot prove which weights a gateway loaded.
- [ ] **Separate failures from weak answers.** Judges grade correctness, completeness and instruction
  following from 0 to 1. The grade is the median of the valid scores once a majority of the panel
  scored (two of three by default). `--min-valid-judges 2` or `judge_min_valid: 2` sets that minimum
  explicitly, up to all three; the CLI overrides the pool setting. Check `judge_failures` and the
  `graded` count. A 2-of-3 graded report is preserved evaluation evidence, but it does not
  auto-pass a refresh review: `scripts/nuri_refresh_checklist.py` still requires a valid
  `judge_scores` entry from all three judges on every measured row and otherwise fails closed
  with an input error. Below the minimum, an answered request stays in `succeeded` with `quality: null`.
  It contributes no grade to the mean or skills. Only inference failures reduce the mean as failed
  attempts. A substituted or unidentified judge invalidates the panel even if two other judges
  answered. This counts in report `errors`, separately from `inference_errors`. Any error or ungraded
  answer blocks promotion. Review coverage before updating profiles and rerun incomplete samples.
- [ ] **Compare by domain.** The `paired_quality` report matches prompt IDs and counts Auto wins, ties,
  losses and ungraded pairs per pinned model. Positive mean differences favor Auto. The counts include
  pairs where either answer came from a judge, flagged as `judge_overlap_pairs`. Review tool recovery
  and coding failures first. The evaluator default keeps the legacy tier round-robin; `--sample coverage`
  plans every domain and difficulty band before grading. The offline checklist's short samples interleave
  categories within tiers, and the 300-prompt replay keeps its previous order. Rerun old short baselines
  because the latency timing changed. Answer latency excludes client semaphore waits and grading. Estimate
  judge spend separately from answer cost.

For the whole pool, replace `--model "${PINNED_MODEL:?}"` with `--all-enabled`. Check the call count
and overlap first. To propose skills, copy the pool file to an ignored working path and use
`--update-config` on that copy only. Review the diff against the input. Only pinned results calibrate
individual models. Never apply dry-run grades. Keep raw reports private.

## How to decide whether the fork improved

Use a separate, versioned set of unseen tasks with executable tests, including multi-turn failures and
recovery. The [300 synthetic prompts](../bench/nuri/holdout/README.md) include simulated tool transcripts.
Grading an explanation of a repair does not demonstrate that the repair works.

Run candidate Auto, the previous release, a strong pinned open model and a fixed upstream revision on
the same tasks. Hold the model pool, provider access, agent, tools, retry policy and budgets constant
to isolate routing. Record actual served IDs, including fallback. Disclose any closed-model answer
or different pool separately. A hosted comparison with different providers measures the whole product.

Use [agent trial statistics](../bench/weave_bench/stats.py) where applicable. Record task count, paired
pass-rate change with uncertainty, regressions, retries, cost per success and p95 completion time.
Treat inconclusive differences as inconclusive. Claim a quality win only when the paired improvement
is credible and critical tool or coding regressions are resolved. Report speed and cost wins separately.

| Symptom | First action |
| --- | --- |
| A model changed or lacks a skill | Recalibrate that model. Verify the serving version and price. |
| Hard tasks repeatedly look easy | Inspect session context and embedding failures. Evaluate a new XGBoost artifact on fresh labelled examples. Keep evaluation tasks out of training. |
| Embedding model or input format changes | Rebuild training embeddings and validate the regressor with the new representation. |
| Faster or less-used routes displace good answers | Test speed bonus, near-tie pricing and anti-collapse one at a time. [Offline replay](../bench/nuri/pref_ab.py) uses proxy scores. Confirm changes with real task outcomes. |

Keep the existing [artifact gates](../sidecars/nuri-scorer/training/README.md) and rollback path.
A difficulty gate or a quality-cost score alone cannot establish a win over upstream.
