---
name: model-catalog-sync
description: Check provider coverage, model identity, Auto routing and measurement evidence after catalog, provider or upstream changes.
context: fork
---

# Model and provider sync

Use this checklist on a provider change, after an upstream merge and before a catalog release.
[Issue #390](https://github.com/eminogrande/router/issues/390) tracks the decisions, missing automation
and review order. Treat its open tasks as planned work. The checks below work from the checkout.

## Decision

**Preserve the last working route.** Reject a change that turns a previously answerable Auto
request into a failure, even if average quality, speed, cost or provider diversity improves.
Apply this rule to provider changes, model folding, scoring, health checks and upstream merges.

Account for every advertised ID. Count a verified model build once for quality, and keep each
provider binding's upstream ID, context, price, authorization and health separate. This keeps
an alias from getting extra votes and an outage from becoming a bad quality label.
A new model needs a path to win a suitable task. It does not need a guaranteed traffic share.

## When to act

| Trigger | Check | Decision |
| --- | --- | --- |
| Daily and on provider changes | Compare listing status, new offers, dropped bindings and the open lifecycle PR. | Investigate unexplained omissions before publishing. |
| During an outage | Check actual attempts, final serving binding, cooldown and recovery. | Preserve last good discovery data and profiles. |
| New build or changed capabilities | Check eligibility, then screen the exact served ID on relevant tasks. | Keep unmeasured entries visible. Review uncertainty before replacing scores. |
| Weekly | Review coverage, panel availability, domain scores, latency and selection share. | Plan full calibration when funded. Consider retraining only with fresh labels and a valid comparison. |
| Upstream merge or routing release | Repeat the checks below on the baseline and proposed revision. | Explain changed winners, missing offers and failures before accepting the change. |

Check timestamps and actual job results against [scheduled chores](../../../docs/CHORES.md).
A scheduled job can fail. The [lifecycle workflow](../../../.github/workflows/nuri-model-lifecycle.yml)
runs daily at 05:30 UTC and after successful releases. It can spend quota and open a PR.

## Refresh checklist

After the steps below have written their evidence files, run
`python3 scripts/nuri_refresh_checklist.py --as-of <iso-time> --<step> <file> ... --json-out checklist.json`
over those files. See [docs/NURI-REFRESH-CHECKLIST.md](../../../docs/NURI-REFRESH-CHECKLIST.md).
It is read-only and offline; exit 0 means every step passed, 3 means something is review, failed, missing or stale.
Run it daily after the lifecycle run, weekly with benchmark, simulate and compare, and on every provider change or upstream merge.
A dry run, a skipped step or an old report is never PASS. Nothing to roll back: it writes only its two reports.

## Before changing shared code

Check which remote points to the upstream repository. From the `paymentrequired` checkout
with the fork as `origin` and the original project as `upstream`, preview the merge with
`bash scripts/nuri-sync-upstream.sh --dry-run --upstream-remote upstream --fork-remote origin`.
Record both revisions and conflict paths. A conflict stops the preview. Keep the dry-run
flag in place during review.

Check the fetched upstream version of `internal/providers/model_lister.go`,
`internal/providers/model_list_parse.go`, `internal/credentials/gateway_model_alias.go`,
`internal/router/catalog/model_choices.go` and `internal/dispatch/executor.go` before
adding another parser, alias map or retry loop. Gateway aliases are scoped to their owner.
Cross-provider identity still needs evidence. Keep reconciliation and measurement separate
from dispatch. Record the upstream test reused and why any remaining fork patch is needed.

## 1. Inventory and folding

1. Record the serving revision, checkout revision, active pool and scorer artifact. Check discovery
   [additions](https://github.com/eminogrande/router/issues/304) and
   [drops](https://github.com/eminogrande/router/issues/305) against the latest successful listings.
   The deployment inventory may omit installation-specific endpoints. Record gaps explicitly.
2. For an authorized refresh, use an existing internal credential in the environment. Store results
   privately. The empty repository argument disables issue filing. Use a fresh directory per run.

   ```sh
   work=$(mktemp -d)
   go run ./cmd/model-discovery --catalog-json "$work/catalog.json"
   go run ./cmd/model-discovery --router-url "${ROUTER_URL:?set the authorized router URL}" \
     --github-repo '' --out "$work/report.md" --json "$work/findings.json"
   ```

   The second command contacts the router and needs `ROUTER_INTERNAL_SERVICE_TOKEN`.
   Inspect failed providers even if other providers succeeded. Only consider retirement after
   two successful listings for the same endpoint confirm the drop.
3. Reconcile each endpoint and upstream ID against the catalog and [pool](../../../config/nuri-models.yaml).
   Give each offer one outcome — active and measured, awaiting measurement, verified alias,
   unavailable, or review required. Record a reason for skipped, disabled, ambiguous and unpriced IDs.
   Check the [lifecycle policy](../../../config/nuri-lifecycle.json) and any provider allowlist.
   An absent price is unknown. Never borrow another provider's price.
4. Verify aliases from public metadata before combining them. Check that route tags such as
   `:nitro` preserve the model, while 1017 and 1214 builds, changed weights and distinct text
   and vision capabilities remain separate. Test both input orders and a second run.
   Include unfamiliar model names. Replay shuffled or repeated rows with the same versioned
   inputs and check for identical decisions. Compare changes against last week's snapshot.
   Leave uncertain pairs separate for review. Keep names and exceptions in data.
5. Check the pending `model-lifecycle` PR against the latest findings. An unmerged branch can
   block publication of later changes. Preserve reviewed edits and record any newer offers.
   The lifecycle actor in `scripts/nuri_model_lifecycle.py` edits the checkout. Run it only
   in an isolated worktree. A new provider may need a Go constant, family, base URL and
   credential configuration in `internal/providers` and wiring in `cmd/router`. Follow [add-model-or-quirk](../add-model-or-quirk/SKILL.md).

## 2. Run offline checks

From the repository root with Go, Python and PyYAML available, run the focused checks
on a clean baseline and the proposed revision. They use local fixtures and a benchmark dry run.

```sh
go test -count=1 ./cmd/model-discovery ./internal/modeldiscovery ./internal/router/catalog
python3 -m unittest scripts.test_nuri_model_lifecycle scripts.test_nuri_auto_improve
python3 -m unittest discover -s bench/nuri/tests
python3 bench/nuri/eval_model.py --all-enabled --dry-run > /dev/null
go test -count=1 ./internal/dispatch ./internal/proxy -run 'TestRun(FailsOver|Tries|DoesNotFailOver|SkipsUnconfigured)|TestDispatchWithFallback_BillingBlocked|TestProxyMessages_(FireworksFailureFallbackToOpenRouter|BothBindingsFail|NoFailoverOnTrailingOpenRouterUsage|TwoConsecutiveOverloadExhaustionsDisableProvider|ResponsesFailureBeforeOutputFallsBackToBaseline)'
```

Expect passing suites and a successful dry run. These checks cover discovery, lifecycle,
maintenance and selected failover paths. They cannot establish live entitlement or quality.
For catalog edits, regenerate prices with `go run ./cmd/genprices` in the issue worktree
and inspect the diff. Follow the [architecture checks](../../../AGENTS.md) and
[upstream sync guide](../../../docs/NURI-UPSTREAM-SYNC.md). Review changed golden results
against the baseline before accepting any updates. For release validation also run
`go build ./...`, `go test ./...` and `go run ./scripts/arch_ratchet -base upstream/main`
with their prerequisites available. Record blocked checks explicitly.

## Reliability check

Run this offline on the baseline and the proposed revision. The tests use fake providers.

```sh
go test -count=1 ./internal/proxy ./internal/dispatch \
  -run '^(TestAutoOneSurvivor|TestAuto(Chat|Messages)ShortRanking|TestRescueDecisions_ExhaustedPoolReadmitsCoolingArms|TestRescueDecisions_ReadmitsOpenCircuitAsLastResort|TestRunTriesEveryRouteWhenPlanBudgetIsSet|TestRunDoesNotFailOverAfterCommit)$'
```

Check the outcomes below for the affected request type. Add a synthetic regression for any
case the existing tests do not exercise. Record the attempted model and endpoint pairs,
which one actually answered, and the number of settlements.

| Scenario | Required outcome |
| --- | --- |
| Only one binding works, even outside the short ranking | Try it. Rotate the survivor across providers and across bindings of one model. Return one usable answer and settle once. |
| The request requires an image or a tool | Preserve the input through rescue. Verify it reached a capable binding. An HTTP 200 alone proves nothing about the answer. |
| A listing fails, the connection drops or an unlimited plan returns 429 | Keep the last good inventory and model scores. A temporary setback on one endpoint must not disable the provider, another plan or another installation. |
| A route is tried later after a failure | Keep it reachable as a last resort within the caller's limits. Recheck after recovery without a restart or manual reactivation. |
| All callable routes refuse before output | Account for every distinct model and endpoint pair, including multiple models on one provider. Return a clear failure with no charge. |
| Output has started or the caller cancels | Never replay committed output or tool calls. Do not start new upstream work for a cancelled request. |

Keep the [funding and stream boundaries](../../../docs/FAILOVER.md) intact. A route needs a
client, a binding and credentials authorized for this turn. Never borrow another installation's
key or silently switch an included plan to PAYG. Treat changes to cooldowns, automatic disabling
or rescue eligibility as separate policy decisions. Show the failure, recovery path and rollback
to the operator for review before changing behavior. [Issue #410](https://github.com/eminogrande/router/issues/410)
tracks partial probe failures.

## 3. Verify what actually served

- The pool's `provider` field is a preference. For an authorized probe, compare the requested, selected and served model and provider.
  A fallback answer proves the surviving route worked. Mark the original route unverified
  unless there is independent evidence. Missing attribution stays unknown.
- For Auto, replay one suitable task for the new model and one incumbent control. Inspect Go
  eligibility, the scorer candidate list, ranking, session pin, binding and actual wire ID.
  Forcing a model bypasses the selection being tested. Record any missing evidence.
- For an outage, use fake providers to exercise healthy, failed, rescued and recovered turns.
  The [executor](../../../internal/dispatch/executor.go) prefers another provider before more
  bindings on the failed provider. Cooldowns and credential rules affect the available choices.
  [Failover](../../../docs/FAILOVER.md) stops once answer bytes reach the client.
  Simulate depleted credit, expired credentials and exhausted quotas. Check recovery after
  refill or reset. Distinguish an included plan, PAYG, explicit zero and unknown prices.
  Verify usage is recorded once for the serving binding and no credential crosses boundaries. Check repeated
  entitlement failures separately in [#358](https://github.com/eminogrande/router/issues/358).
  A listing failure alone cannot establish that inference is down.

## 4. Review quality and hand off

Check host and CI credentials independently. The operator token authenticates a job and
`auto` requests model selection. Compare the mounted pool with the checkout before trusting
coverage. Report the number of tool tasks sampled, executed and graded separately. Missing
tool skills mean unknown performance.

Use the [frozen holdout](../../../bench/nuri/holdout/README.md) only for evaluation.
For the proposed three-judge panel, verify two independent open models and an authorized
external judge, freeze versions and rubric, and flag missing or substituted grades.
Keep answer time separate from grading time. Preserve candidate answers privately for regrading.
Prefer executable task results where possible.

Changing providers alone needs no encoder or XGBoost update. If the embedding representation
changes, regenerate compatible features. Compare any trained candidate against the current
artifact on held-out tasks and its own routing latency. Vary the speed bonus and anti-collapse
penalty separately. A faster answer or a flatter traffic distribution alone cannot justify
a drop in task success. Compare with upstream only after the fork baseline is reproducible.

Record the following in the issue or PR using synthetic examples and aggregate counts.

- Revisions, fixture versions, commands, failed checks before the fix and results afterward.
- Offers by outcome, changed bindings and winners, verified serving evidence and unknowns.
- First-pass result, reviewer findings, correction rounds, elapsed time and cost when available.
- Decision, remaining risk, linked follow-up issue and last good pool and artifact.

File uncovered gaps immediately or link an existing issue in the tracker. Use one issue,
worktree and signed-off PR per worker. Hold publication on unexplained regressions.

## 5. Release verification

For a separately authorized release, keep an independent inference route available and verify
provider configuration before rollout. After rollout check `/readyz`, `/v1/version`, the scorer's
actual configuration mount and active artifact. Refresh discovery and compare served identities
with the reviewed plan. If a released change regresses, follow the authorized rollback process
and verify the mounted pool and artifact again. This checklist does not authorize deployment.
