# 402 Router changelog

This file is the single source of release notes for the `paymentrequired` fork. Release sections are newest first; development rounds remain in build order below. Dates come from the branch's Git history. Measurements describe only the named run; they are not guarantees. Work that was still on an integration branch or in a worktree is marked as not merged.

## 402-v0.1.0 — 2026-12-12: First fork release

- Built an open-model auto router with deterministic first-stage rules, learned difficulty and skill ranking, session pinning, escalation, deadline-safe fallbacks, and media-capability filtering.
- Added the payments edge for x402/L402 requests and durable `nuri_sk_*` access tokens, with deployment and operator tooling.
- Expanded the live model pool across CodeFast, MiniMax, OpenRouter, and AllModels, then added measured skill, speed, cost, near-tie, refusal, and anti-collapse controls.
- Trained scorer v0.1.0 as a serving bootstrap, v0.2.0 on 27,203 real prompts, and v0.3.0 on 28,403 prompts including casual chat.
- Enabled the token-aware dashboard and automatic thinking effort.
- Added the 402 Router Pi plugin for daily use.
- Added the daily measurement, retraining, promotion, and external-test loop.
- Added a fail-closed upstream-sync procedure and daily automation while preserving fork-owned behavior.

## Development rounds

Rounds are listed in build order. Each entry says what changed, why we changed it, and what we measured.

## Round 1 — 2026-12-10 to 2026-12-11: A local open-model router

**What changed**

- Set up the local Weave stack with direct provider adapters, an open-model catalog, and `docker-compose.nuri.yml`.
- Added deterministic Stage 1 routing, first-turn session pinning with escalation, and a 50 ms fail-safe to MiniMax.
- Added the local `nuri-embedder` using text-only EmbeddingGemma 2 and the `nuri-scorer` v0.1.0 XGBoost serving path.
- Added a 300-prompt golden holdout and promotion and latency checks.
- Added the `paymentedge` skeleton for paid access.

**Why**

We wanted a router we could run and train locally, without a hosted embedding service or a required closed model. Deterministic rules and a fallback gave the learned scorer a safe serving boundary. The holdout gave later models a fixed promotion target, and the payment edge prepared the stack for pay-per-call access.

**Measured effect**

The v0.1.0 artifact was a 96-row synthetic bootstrap. It proved the serving path, not routing quality. This round established the evaluation gates; it did not claim a quality win.

## Round 2 — 2026-12-11: Real training and model-pool calibration

**What changed**

- Expanded the pool to eight open models and added per-skill ranking.
- Added a 2% near-tie rule so the cheapest candidate can win when estimated quality is effectively equal.
- Added anti-collapse checks and the `eval_model.py` calibration runner. Failed requests count as zero quality in its skill results.
- Trained and promoted scorer v0.2.0 on 27,203 real LLMRouterBench prompts.
- Added the 402 Router Pi plugin.

**Why**

The bootstrap scorer needed real training data, and a difficulty score alone could not choose between new live models. Skill measurements and prices supplied that missing mapping. Near-tie savings targeted unnecessary spend, while anti-collapse checks targeted overuse of one model. The Pi plugin made the router usable from our daily client.

**Measured effect**

- On the v0.2.0 test split, embeddings plus Stage 1 reached Spearman rho **0.6764** and MAE **0.2054**. Stage 1 alone reached rho **0.2183** and MAE **0.2915**. Training used 21,739 rows, validation used 2,679, and testing used 2,785.
- The 12-request, eight-model calibration scored **0.702 mean judged quality** with **10/12 successful requests**. It beat all eight single-model arms on the runner's quality-cost score and reported no collapse warning. This was a small calibration run, not the 300-prompt promotion gate.
- In the recorded eight-task Weave A/B, Nuri passed **8/8 in about 2,460 seconds**; hosted Weave passed **8/8 in 4,538 seconds**. Nuri used about **46% less wall-clock time** with the same task pass count. Eight tasks are too few for a general quality or speed guarantee.

## Round 3 — 2026-12-11 to 2026-12-12: Better everyday routing and operations

**What changed**

- Promoted scorer v0.3.0, trained on **28,403 rows**: the 27,203 LLMRouterBench prompts plus 1,200 casual and short-chat rows.
- Added automatic thinking effort and enabled the `/ui/` dashboard.
- Added all CodeFast unlimited models and AllModels abliterated models to the candidate pool.
- Added refusal-only gates and built exception-only gates for subscription models.
- Restored routing defaults only where measurements supported them, then re-measured provider entries.
- Added the daily measure, retrain, and promote loop, plus a daily external router test.
- Completed the x402/MPP and `nuri_sk_*` payment path and built a Codex subscription enrolment path.

**Why**

The previous training set underrepresented casual chat, which could make simple prompts look too difficult. A wider pool and evidence-based defaults gave the scorer more useful choices without hand-tuned preferences. Refusal-only and exception-only gates kept special models out of ordinary traffic. Daily automation made provider drift and model regressions visible without a manual routing decision each day. Payments and Codex enrolment expanded the ways users could fund and access the router.

**Measured effect**

The v0.3.0 manifest reports test MAE **0.1983** and mean predicted difficulty **0.0501** on the casual test slice. It does not publish a new Spearman score, so the v0.2.0 correlation must not be presented as a v0.3.0 result. A serving check observed roughly **21 ms** route latency; this was not a cold-cache or p95 measurement.

Exception-only routing and Codex subscription enrolment were built on separate integration branches and were not merged into `paymentrequired` when this entry was written. The remaining Round 3 items above were committed to `paymentrequired` during this round.

## Round 4 — 2026-12-12: Upstream sync and payer accounts

**What changed**

- Added the upstream-sync procedure, a current Nuri change inventory, and a fail-closed local sync script.
- Prepared daily upstream-sync automation and a sync report script.
- Continued the token dashboard work, including the token-aware telemetry fix already in branch history.
- Started payer accounts with wallet sign-in, account sessions, prepaid credits, and account routes.

**Why**

Regular upstream merges keep security fixes and shared proxy improvements flowing into the fork. The change inventory makes Nuri-owned behavior easier to protect during conflict resolution. Token and payer-account views are intended to show users their access and spending without exposing credentials.

**Measured effect and status**

There is no routing-quality measurement for this round. The sync documentation and local script are committed. Daily sync automation, the remaining token dashboard work, and payer accounts were still work in progress in separate worktrees when this entry was written; they are not recorded as deployed or merged.

## How to add an entry

**Rule: every future Nuri round must append an entry here as part of that round's changes, before the round is pushed.** Put the new round after the latest round and before this section. Use plain English, include the date and reason for the work, and name the exact measurement and sample size when available. Write "Not measured" rather than inventing a result. Clearly mark unmerged or unfinished work. Do not silently rewrite an old measurement; add a dated correction instead.

Copy this three-line template:

```md
## Round N — YYYY-MM-DD: Short title
**What changed and why:** Describe the work and the problem it solved.
**Measured effect:** Give the metric, sample, and comparison, or write "Not measured" and say why.
```
