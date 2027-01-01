# Router documentation

Start with the task you need to complete:

| Task | Documentation |
|---|---|
| Connect a coding tool to the hosted router | [Hosted setup](../install/README.md#hosted-weave-router) and [installer flags](../install/npm/README.md) |
| Run the router and database yourself | [Self-hosted setup](../README.md#run-it) |
| Run the managed router and classifier on your own host | [Self-hosted production router](SELF_HOSTED.md) |
| Configure a client, choose models, or switch routing off | [Installation guide](../install/README.md) |
| Find API endpoints | [Payment challenge](../README.md#the-402-challenge) and [endpoint reference](ENDPOINTS.md) |
| Understand per-action routing | [Canonical semantics](SEMANTICS.md) |
| Configure providers, credentials, or telemetry | [Configuration reference](CONFIGURATION.md) |
| Read session costs and routing decisions | [Session cost](SESSION_COST.md) and [analytics export](ANALYTICS_EXPORT.md) |
| See whether the release answers requests and the catalog is ready | [Health tab](HEALTH_TAB.md) |
| Keep Auto current as an operator: the moving parts and the regular checks | [Operator list](../README.md#for-operators-keeping-auto-current) |
| Inspect cross-format behavior | [Translation compatibility](TRANSLATION_COMPATIBILITY.md) |

Use the instructions for your deployment: the hosted quickstart and self-hosted stack have different setup and credential requirements.

## Engineering reference

Index of Markdown documentation in the `router/` repo.

| Doc | What it covers |
|---|---|
| [SEMANTICS.md](SEMANTICS.md) | **Canonical terminology** for sessions, rounds, turns, actions, and steps. Read this first before other docs. |
| [ROUTER_ARCHITECTURE.md](ROUTER_ARCHITECTURE.md) | Serving and router layers, atoms with their owner packages, the strategy contract and the check that enforces each rule. |
| [ENDPOINTS.md](ENDPOINTS.md) | API endpoints, health checks, and cost response fields. |
| [CONFIGURATION.md](CONFIGURATION.md) | Environment variables, provider keys (gateways, model aliases, key-pair auth), BYOK encryption, OTel knobs. |
| [PROFILING.md](PROFILING.md) | Opt-in CPU and allocation profiling: settings, object layout, units, privacy, limits and failure behavior. |
| [PROVIDER_ACCESS_AUDIT.md](PROVIDER_ACCESS_AUDIT.md) | Offline read-only before/after audit of configured provider endpoints, model access, plan and price provenance. |
| [INFERENCE_BOUNDARY.md](INFERENCE_BOUNDARY.md) | Inference operation inventory, policy-boundary exceptions, and staged migration enforcement. |
| [POLICY_INFERENCE.md](POLICY_INFERENCE.md) | Generated static registry of inference purposes, selection policy, constraints, fallback, and migration status. |
| [ANALYTICS_EXPORT.md](ANALYTICS_EXPORT.md) | Deprecated `/v1/analytics/*` raw routing-decision export: read-only keys, cursor paging, row grain, field reference. |
| [ROUTING_OBSERVATION_SMOKE.md](ROUTING_OBSERVATION_SMOKE.md) | Staging smoke test and historical routing observation report. |
| [NURI-BINDING-PROBE.md](NURI-BINDING-PROBE.md) | Plan offline probes for each provider and model. Check which route answered so fallback cannot mask a failed probe. |
| [SUBSCRIPTION_ROUTING.md](SUBSCRIPTION_ROUTING.md) | Personal and shared subscription candidate admission, alternatives, native OAuth dispatch with quota checks, and API fallback. |
| [DELEGATED_SESSION_TOKENS.md](DELEGATED_SESSION_TOKENS.md) | Experimental `rs_` session JWTs signed by a registered Ed25519 issuer: token claims, issuer registration and revocation. |
| [UPSTREAM_GATEWAY_SERVICE.md](UPSTREAM_GATEWAY_SERVICE.md) | Server-to-server mode for an upstream AI gateway: OIDC/JWKS inbound auth, decision-only `/v1/route` (model and effort), credential isolation and correlation headers. |
| [TURN_SIGNALS.md](TURN_SIGNALS.md) | Turn signals, stuck-session detectors, telemetry row NULL conventions, cross-tokenizer usage reporting and the feedback footer. |
| [SESSION_COST.md](SESSION_COST.md) | `GET /v1/sessions/:session_id/cost`: `rk_`/`ra_` auth, installation scope, response fields, errors, rate limit. |
| [POLICY_ROUTER_HARNESS.md](POLICY_ROUTER_HARNESS.md) | Contract for out-of-process policy sidecars. |
| [LLM_CLASSIFIER_CONTEXT.md](LLM_CLASSIFIER_CONTEXT.md) | Staged atomic-response classifier input contract and unresolved admission/recovery requirements; not serving-enabled. |
| [SELF_HOSTED.md](SELF_HOSTED.md) | Production self-hosted compose: exported prod/stable serving graph, standalone and Weave-linked modes, verification, upgrade and rollback. |
| [SERVING_CONTROL.md](SERVING_CONTROL.md) | Immutable managed releases, gateway admission, activation, rollback, and deployment prerequisites. |
| [HMM_GO_SELECTION.md](HMM_GO_SELECTION.md) | Architecture, classifier-facts (`policy_router_v5`) split, and rollback story for Go-owned HMM roster ownership and deterministic arm selection. |
| [FAILOVER.md](FAILOVER.md) | Proxy rescue chain, strikes and cooldowns, overload circuit, context overflow and dispatch error classification. |
| [IMAGE_ROUTING_RESCUE.md](IMAGE_ROUTING_RESCUE.md) | How image turns keep their image parts, which catalog facts exclude text-only or capped routes, the rescue walk for a capable route, and the client capability every model entry has to advertise before a turn can be a media turn. |
| [ISSUE_379_DIAGNOSTICS.md](ISSUE_379_DIAGNOSTICS.md) | Offline replay of outage, listing failure and credit/quota recovery across consecutive Auto turns, with observed gaps and owning issues. |
| [ISSUE_410_DIAGNOSTICS.md](ISSUE_410_DIAGNOSTICS.md) | Offline replay of the nightly probe across bindings, plans and capabilities: when a model-wide fail streak disables a route, and what that hides. |
| [REQUEST_ENVELOPE.md](REQUEST_ENVELOPE.md) | Request envelope, emit overrides, model id normalization, in-band commands and history repair in `internal/translate`. |
| [REPLY_GUIDANCE.md](REPLY_GUIDANCE.md) | Operator-opt-in reply guidance fragments for Auto requests: flags, exact text, append locations, skip rules and rollback. |
| [WORKER_INCLUDED_FUNDING.md](WORKER_INCLUDED_FUNDING.md) | Per-installation opt-in strict Auto worker funding guard: open models on verified included subscription endpoints only, protected surfaces, authorized-route rescue limit, limitations, rollback and remaining #433 gaps. |
| [JSON_PATHS.md](JSON_PATHS.md) | Reading and editing JSON by path in `internal/jsonpath`: supported syntax, gjson parity, memory rules, and Go or sonic upgrades. |
| [TRANSLATION_COMPATIBILITY.md](TRANSLATION_COMPATIBILITY.md) | Cross-format translation requirements and rollout modes. |
| [TRANSLATION_REWRITES.md](TRANSLATION_REWRITES.md) | Why translation rewrites requests and responses: markers, footers, directives, reasoning, cache control, tool history. |
| [RESPONSES_TRANSLATION.md](RESPONSES_TRANSLATION.md) | Responses API ingress, Codex portable projection, passthrough, and Responses-upstream translation for Anthropic and Chat clients. |
| [ROUTER_NOTICES.md](ROUTER_NOTICES.md) | Typed router notices, client-protocol sinks, capabilities, and retry lifecycle. |
| [SMOKE.md](SMOKE.md) | Pre-merge record/replay smoke-suite scenarios, cassettes, and local workflow. |
| [CI.md](CI.md) | CI timing baseline, completed improvements, and the remaining optimization backlog. |
| [REQUEST_CRITICAL_PATH.md](REQUEST_CRITICAL_PATH.md) | Per-request wall-clock attribution on the HTTP server span: attributes, stages, coverage and missing data. |
| [PROXY_TURN_LOOP.md](PROXY_TURN_LOOP.md) | Turn-loop precedence, session-key derivation, force-model resolution and the handover credential boundary. |
| [NURI-IMPLEMENTATION-CHECKLIST.md](NURI-IMPLEMENTATION-CHECKLIST.md) | Step-by-step plan for replacing the HMM sidecar with the Nuri stack: session pinning, Stage 1 rules, EmbeddingGemma 2 embedder, XGBoost scorer, offline training, fail-safe and eval gates. |
| [NURI-REFRESH-CHECKLIST.md](NURI-REFRESH-CHECKLIST.md) | One offline command that composes the eight model refresh evidence files into pass/review/failed/missing/stale, with triggers and safe rerun. |
| [NURI-CHANGELOG.md](NURI-CHANGELOG.md) | Round-by-round Nuri history, measured results, unfinished-work status, and the rule for recording future rounds. |
| [CHANGELOG-DECISIONS.md](CHANGELOG-DECISIONS.md) | Append-only decision log: what was built, what was refused, what was reversed and what is still open, each row linked to its issue, evidence and release. |
| [ONBOARDING.md](ONBOARDING.md) | Ten-minute orientation: four pillars, fork vs upstream layout, local and server addresses, model pool, tokens, daily loop, upstream sync, upstream PRs, training data, standing rules, first 30 minutes. |
| [HEALTH_TAB.md](HEALTH_TAB.md) | Admin-only read-only dashboard Health page: release, readiness, recorded operation outcomes, status cards, the Auto distribution and single-model collapse gauge, catalog folding counts, reliability anomalies, and the eight checklist steps (commands not rendered). |
| [CHORES.md](CHORES.md) | Complete list of recurring non-router work: scheduled agent chores, round chores (changelog, status, release, deploy), prompts, schedule and hosted-Weave delegation. |
| [MAINTENANCE-PREFLIGHT.md](MAINTENANCE-PREFLIGHT.md) | Offline read-only preflight for maintenance credentials and report freshness, split vs legacy jobs, and operator recovery. |
| [AUTO_WEEKLY_CHECKLIST.md](AUTO_WEEKLY_CHECKLIST.md) | Single weekly checklist of core 402 Auto checks that still need a person: discovery/lifecycle review, catalog/scoring evidence refresh, incremental release/live verification, with automated targets, exact manual inspections and the drop rule (#584). |
| [AUTO_BATTERY.md](AUTO_BATTERY.md) | Standing 402 Auto test battery across very easy to very hard, refusal-then-reroute, images and very long context: offline replay self-test, live command, per-band regression rule and its UNVERIFIED live status (#637). |
| [STATUS.md](STATUS.md) | Status board: what is live, in progress, blocked and next, each linked to its issue or doc. |
| [NURI-BINDING-COLLECT.md](NURI-BINDING-COLLECT.md) | Opt-in, bounded collector for per-binding probe evidence: offline preview, enforceable limits, exact provider and model attribution. |
| [NURI-ARCHITECTURE.md](NURI-ARCHITECTURE.md) | How the fork selects, pins, escalates, falls back and charges for a turn, and the order of the payment edge. |
| [NURI-MAINTENANCE.md](NURI-MAINTENANCE.md) | Recurring measurement checklist, judge selection, calibration and paired task comparisons with upstream. |
| [NURI-UPSTREAM-SYNC.md](NURI-UPSTREAM-SYNC.md) | Daily merge procedure from upstream `main`, fork-owned paths, shared files, conflict rules and fork releases. |
| [NURI-CHANGES-vs-UPSTREAM.md](NURI-CHANGES-vs-UPSTREAM.md) | Inventory of fork changes against upstream, used during conflict review. |
| [NURI-MODEL-COVERAGE.md](NURI-MODEL-COVERAGE.md) | Offline read-only discovery coverage report: command, report contract, outcomes, limits and upstream reuse (#375). |
| [NURI-REPO-TASKS.md](NURI-REPO-TASKS.md) | Offline data-only repository task pilot with fixtures, deterministic oracles, blocked isolation result and blinded review (#385). |
| [NURI-AUTO-WORKER-REPORT.md](NURI-AUTO-WORKER-REPORT.md) | Offline Auto worker outcome attribution: joins synthetic tasks to per-turn router headers and PR revisions, separates requested alias, initial selection, verified serving, fallback and unknown, no ranking (#405). |
| [NURI-PAIRED-REPORT.md](NURI-PAIRED-REPORT.md) | Offline paired Auto vs fixed-baseline evidence report: operator-assembled trial JSONL, predeclared plan, fail-closed decision rule, offline rerun and rollback (#436). |
| [NURI-UPSTREAM-RUNNER.md](NURI-UPSTREAM-RUNNER.md) | Bounded, resumable upstream-only comparison runner: pinned endpoint and model, reservation ledger, abort guards, funding evidence and limits (#432, #387). |
| [NURI-COMPARISON-PLAN.md](NURI-COMPARISON-PLAN.md) | Offline comparison plan for Auto vs a pinned included open model: 90/10 live allocation, matched Weave replay, frozen panel and fail-closed evidence validation (#387). |
| [NURI-PRE-MERGE-REVIEW.md](NURI-PRE-MERGE-REVIEW.md) | Offline independent pre-merge review and judge calibration verification: manual structured imports, rejection of self-review, stale, duplicate and Auto-fallback evidence, blinded calibration adjudication and finding attachment (#435). |
| [NURI-AUTO-FAILURE-LOGBOOK.md](NURI-AUTO-FAILURE-LOGBOOK.md) | Required per-turn fields of 402 Auto decisions and failures, what is and is not recorded, the gaps this closes and the one it leaves open. |
| [NURI-PLAN-MIX.md](NURI-PLAN-MIX.md) | Offline, read-only spend analysis: joins a router analytics export to a pinned copy of the pricing calculator's plan data and ranks plan combinations by monthly cost for the real traffic, with the comparison unit, coverage and limits stated (#337). |
| [bench/nuri/TOOL_COVERAGE.md](../bench/nuri/TOOL_COVERAGE.md) | Offline read-only tool-skill coverage check: sample tool prompts, credited answers versus verified grades, pool evidence, pilot execution proof and a non-authorizing calibration budget (#397). |
| [decisions.md](decisions.md) | Decisions about provider failover, model selection and spending limits. |
| [CODEFAST-PI.md](CODEFAST-PI.md) | Verified Pi setup: per-API base URLs, package vs metered billing, live model discovery, and the proposed Auto routing. |
| [NEW_MODEL_AUTO_EVIDENCE.md](NEW_MODEL_AUTO_EVIDENCE.md) | Cross-layer offline proof that a newly discovered model can win Auto and reach its own binding: identity, rescue and billing assertions, their limits, and the discovery-report handoff (#375). |
| [agent-blueprint/README.md](agent-blueprint/README.md) | How this project is worked on: the answer style, the skills, the dispatch and review rules, and how to install the same setup on a new machine. |

## Field notes

Dated, short notes on what a measurement showed, how it was tested and what was decided. Each ends with an offline check.

| Note | What it covers |
|---|---|
| [field-notes/README.md](field-notes/README.md) | Field-note index and the rules a note follows. |
| [Public score versus Auto picks](field-notes/2026-12-30-public-score-versus-auto-picks.md) | Why a top public coding score among five candidates gave zero coding picks in one offline replay, and the role of the 0.620 default for an unprofiled binding. |
| [Tools, labels and difficulty](field-notes/2026-12-30-tools-label-and-difficulty.md) | How a declared tool schema re-labelled the domain in a controlled replay, left difficulty estimates unchanged, and why difficulty centres are withheld. |
| [Harness, compression and reply guidance](field-notes/2026-12-30-harness-compression-and-reply-guidance.md) | Harness byte shape on a clean recovery, reversible repeat-line compression, and the opt-in reply-guidance measurement. |

For engineering conventions (layer model, package layout, recipes), see the
root [`CLAUDE.md`](../CLAUDE.md) (and its mirror [`AGENTS.md`](../AGENTS.md)).
