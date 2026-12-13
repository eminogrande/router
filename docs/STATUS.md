# 402 Router status board

Updated 2026-12-13 from the worker reports, the `paymentrequired` history and the fork issue tracker. Every open item
has an issue in [`eminogrande/router`](https://github.com/eminogrande/router/issues); the measured history is in
[`NURI-CHANGELOG.md`](NURI-CHANGELOG.md); orientation is in [`ONBOARDING.md`](ONBOARDING.md).

## Previously reported live

The entries below are historical observations, not a fresh production check. The current serving revision and
sponsored chat recovery are still unverified. A source release does not establish a rollout.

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
| Upstream sync | 51 incoming commits merged manually; no upstream commits missing at the reviewed snapshot | [#53](https://github.com/eminogrande/router/issues/53) |
| Fork releases | Source releases are independent of the serving revision | [Releases](https://github.com/eminogrande/router/releases) |

## Merged, live revision unverified

| What | State | Issue |
| --- | --- | --- |
| Cross-provider failover, provider cooldown, clean 503 | Merged on `paymentrequired` (`nuri/nice-errors`); not deployed | [#2](https://github.com/eminogrande/router/issues/2) |
| Durable error journal, signature grouping, daily digest | Merged on `paymentrequired` (`nuri/error-journal`); not deployed | [#3](https://github.com/eminogrande/router/issues/3) |
| Client timeouts: SSE keepalive and slow-upstream failover | Merged on `paymentrequired` (`nuri/timeouts`); not deployed | [#4](https://github.com/eminogrande/router/issues/4) |
| Exact-payment recovery | Identical concurrent claims handled; earlier incident still needs private reconciliation | [#37](https://github.com/eminogrande/router/issues/37) |
| Dashboard provider accounts, credits, provider attribution | Merged on `paymentrequired` (`nuri/provider-accounts`); not deployed | [#7](https://github.com/eminogrande/router/issues/7) |
| Pi plugin: metadata kept out of Codex requests | Merged; 101 plugin tests pass | — |
| Architecture ratchet | Passed on the combined tree against upstream | [#53](https://github.com/eminogrande/router/issues/53) |

## In progress

| What | State | Issue |
| --- | --- | --- |
| Nightly training fully on the VPS | Corpora and loop still split between Mac and server | [#5](https://github.com/eminogrande/router/issues/5) |
| Promotion gate: labels, base corpus, 225 ms latency | `v0.3.1` rejected, `v0.3.0` stays live | [#6](https://github.com/eminogrande/router/issues/6) |
| Token management UI and payer-account login | Wallet sign-in and verified payer summaries are in source. Token management and live validation remain separate. | [#7](https://github.com/eminogrande/router/issues/7) |
| Real x402 settlement | [Funded chat and identical replay verified December 12](https://github.com/eminogrande/router/issues/37#issuecomment-7655579674); other routes not covered | [#32](https://github.com/eminogrande/router/issues/32) |
| Provider credit exhaustion | Nightly probes stop on HTTP 402; pre-request balance checks and operator alerts remain open | [#42](https://github.com/eminogrande/router/issues/42) |
| Pi session corpus upload, labels, loop wiring | Corpus and label code exist locally; not uploaded or wired | [#16](https://github.com/eminogrande/router/issues/16) |
| Evaluate script fix, baseline and corpus documentation | Worked around, not fixed or documented | [#14](https://github.com/eminogrande/router/issues/14) |
| Rebrand leftovers and log-budget noise | Unused asset, four old-name comments, worktree false positive | [#15](https://github.com/eminogrande/router/issues/15) |

## Blocked

| What | Blocker | Issue |
| --- | --- | --- |
| Credential rotation | Prevention checks passed; replacement must be confirmed privately | [#43](https://github.com/eminogrande/router/issues/43) |
| Sponsored chat | Included-only Auto and queueing are in source. The serving revision and recovery still need operator verification. | [#54](https://github.com/eminogrande/router/issues/54) |
| Nine upstream pull requests | Only maintainers can re-run stale reviews or restore dismissed approvals | [#12](https://github.com/eminogrande/router/issues/12) |
| Subscription routing on production | Container recreated without the subscription env; the actor is unknown | [#9](https://github.com/eminogrande/router/issues/9) |
| External router test in CI | Repository secret `NURI_OPERATOR_TOKEN` must be added by an admin | [#13](https://github.com/eminogrande/router/issues/13) |
| A/B benchmark rounds against hosted Weave | Workers keep hitting 502s and connect timeouts; no round report written | [#17](https://github.com/eminogrande/router/issues/17) |
| Subscription exception path | Overlapping branches need reconciliation; live verification also depends on the subscription environment | [#10](https://github.com/eminogrande/router/issues/10) |

## Next

1. Confirm credential replacement privately: [#43](https://github.com/eminogrande/router/issues/43).
2. Identify the serving build and check sponsor eligibility without reserving funds: [#54](https://github.com/eminogrande/router/issues/54).
3. Preserve the subscription configuration and verify the serving revision in a separate rollout: [#9](https://github.com/eminogrande/router/issues/9).
4. Verify provider failover and credit handling: [#2](https://github.com/eminogrande/router/issues/2), [#42](https://github.com/eminogrande/router/issues/42).
5. Review the remaining drafts separately before any account or subscription changes: [#7](https://github.com/eminogrande/router/issues/7), [#8](https://github.com/eminogrande/router/issues/8), [#10](https://github.com/eminogrande/router/issues/10).
6. Verify candidate latency and the incumbent model before any further promotion: [#38](https://github.com/eminogrande/router/issues/38).
