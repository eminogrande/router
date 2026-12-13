# 402 Router status board

Updated 2026-12-13 from the worker reports, the `paymentrequired` history and the fork issue tracker. Every open item
has an issue in [`eminogrande/router`](https://github.com/eminogrande/router/issues); the measured history is in
[`NURI-CHANGELOG.md`](NURI-CHANGELOG.md); orientation is in [`ONBOARDING.md`](ONBOARDING.md).

## Live now

| What | State | Where |
| --- | --- | --- |
| Open-model auto router with scorer `v0.3.0` | Serving on `auto.paymentrequired.com`; 28,403-row training set | [Changelog round 3](NURI-CHANGELOG.md), [architecture](NURI-ARCHITECTURE.md) |
| Payment edge: `nuri_sk_*` tokens, x402 v2, Lightning L402/MPP | Serving; no-key request returns 402 | [Operator runbook](../deploy/nuri/README.md), [payments guide](../README.md#payments-x402-l402mpp-and-access-tokens) |
| Image-capable routing | Live; image turns go only to image-capable models, text turns unchanged | [Changelog round 5](NURI-CHANGELOG.md) |
| Codex subscription seat enrolled | Account active; real completion returned HTTP 200 in 0.99 s before a redeploy dropped the env | [#9](https://github.com/eminogrande/router/issues/9) |
| Dashboard: self-hosted flags route and Connect ChatGPT panel | Live; login, `/auth/me`, subscription-pool and provider-keys calls return 200 | [Operator runbook](../deploy/nuri/README.md) |
| CodeFast unlimited pool (Kimi, DeepSeek, GLM, Qwen4 Max) | All four enabled with measured profiles; 20/20 routes, no collapse warning | [#21](https://github.com/eminogrande/router/issues/21) |
| Refusal-only gate for abliterated models | Shipped, 80/80 scorer tests green; priors still uncalibrated | [#11](https://github.com/eminogrande/router/issues/11) |
| Daily measure / retrain / promote loop and server-side external test | Running at 04:00 UTC and 06:00 UTC; last test passed 4/4 models, p95 91 ms | [#13](https://github.com/eminogrande/router/issues/13) |
| Fail-closed daily upstream sync | Workflow and read-only server cron installed; ratchet now green, next run confirms the merge | [#1](https://github.com/eminogrande/router/issues/1) |
| 402 Router rebrand, branch README, onboarding guide, issue templates, fork release `402-v0.1.0` | Pushed; default branch is `paymentrequired`; no Go identifier changed | [Releases](https://github.com/eminogrande/router/releases/tag/402-v0.1.0) |

## Merged, awaiting deploy

| What | State | Issue |
| --- | --- | --- |
| Cross-provider failover, provider cooldown, clean 503 | Merged on `paymentrequired` (`nuri/nice-errors`); not deployed | [#2](https://github.com/eminogrande/router/issues/2) |
| Durable error journal, signature grouping, daily digest | Merged on `paymentrequired` (`nuri/error-journal`); not deployed | [#3](https://github.com/eminogrande/router/issues/3) |
| Client timeouts: SSE keepalive and slow-upstream failover | Merged on `paymentrequired` (`nuri/timeouts`); not deployed | [#4](https://github.com/eminogrande/router/issues/4) |
| Exact-payment recovery and metered starter chat | Merged from the fork; journal recovery tests green; not deployed | [#32](https://github.com/eminogrande/router/issues/32) |
| Dashboard provider accounts, credits, provider attribution | Merged on `paymentrequired` (`nuri/provider-accounts`); not deployed | [#7](https://github.com/eminogrande/router/issues/7) |
| Pi plugin: metadata kept out of Codex requests | Merged; 101 plugin tests pass | — |
| Architecture ratchet | Green against the upstream merge base after the recovery-path split | [#1](https://github.com/eminogrande/router/issues/1) |

## In progress

| What | State | Issue |
| --- | --- | --- |
| Nightly training fully on the VPS | Corpora and loop still split between Mac and server | [#5](https://github.com/eminogrande/router/issues/5) |
| Promotion gate: labels, base corpus, 225 ms latency | `v0.3.1` rejected, `v0.3.0` stays live | [#6](https://github.com/eminogrande/router/issues/6) |
| Token management UI and payer-account login | Provider-accounts half merged; payer-account login still uncommitted in its worktree | [#7](https://github.com/eminogrande/router/issues/7) |
| Real x402 settlement end to end | Not proven; no funded wallet has paid a request, so the live facilitator path is untested | [#32](https://github.com/eminogrande/router/issues/32) |
| Pi session corpus upload, labels, loop wiring | Corpus and label code exist locally; not uploaded or wired | [#16](https://github.com/eminogrande/router/issues/16) |
| Evaluate script fix, baseline and corpus documentation | Worked around, not fixed or documented | [#14](https://github.com/eminogrande/router/issues/14) |
| Rebrand leftovers and log-budget noise | Unused asset, four old-name comments, worktree false positive | [#15](https://github.com/eminogrande/router/issues/15) |

## Blocked

| What | Blocker | Issue |
| --- | --- | --- |
| Daily upstream auto-merge | Ratchet is green on `paymentrequired`; the workflow's next run must confirm the merge | [#1](https://github.com/eminogrande/router/issues/1) |
| Nine upstream pull requests | Only maintainers can re-run stale reviews or restore dismissed approvals | [#12](https://github.com/eminogrande/router/issues/12) |
| Subscription routing on production | Container recreated without the subscription env; the actor is unknown | [#9](https://github.com/eminogrande/router/issues/9) |
| External router test in CI | Repository secret `NURI_OPERATOR_TOKEN` must be added by an admin | [#13](https://github.com/eminogrande/router/issues/13) |
| A/B benchmark rounds against hosted Weave | Workers keep hitting 502s and connect timeouts; no round report written | [#17](https://github.com/eminogrande/router/issues/17) |
| Codex exception path and `gpt-6.3-astra` merge | Branches ready and green; live verification depends on the subscription env | [#10](https://github.com/eminogrande/router/issues/10) |

## Next

1. Redeploy with the production env file and add a subscription smoke check: [#9](https://github.com/eminogrande/router/issues/9).
2. Prove the merged failover and cooldown path with a forced 429 after deploy: [#2](https://github.com/eminogrande/router/issues/2).
3. Reconcile the two parked stashes before they rot: [#8](https://github.com/eminogrande/router/issues/8).
4. Merge the Codex branches, then calibrate the refusal-only priors: [#10](https://github.com/eminogrande/router/issues/10), [#11](https://github.com/eminogrande/router/issues/11).
5. Finish the server-side training cycle and the Pi corpus: [#5](https://github.com/eminogrande/router/issues/5), [#16](https://github.com/eminogrande/router/issues/16).
6. Review and send the upstream application: [#18](https://github.com/eminogrande/router/issues/18).
