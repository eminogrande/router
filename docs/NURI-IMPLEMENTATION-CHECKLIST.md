# Nuri implementation checklist

Fork: `eminogrande/router` (origin `weave-os/router`). Every path below is a real path in this repo.

## Locked spec

Keep: Go proxy core (OpenAI / Anthropic / Gemini adapters, streaming, tools, vision, BYOK, Postgres, dashboard, OpenTelemetry, `POST /v1/route`, `policy_router_v4` HTTP sidecar contract).

Replace: frozen HMM sidecar and its Google embedding dependency; per-action switching becomes turn-1 session pinning; mid-session escalation only on repeated tool errors or explicit user override.

ML stack (Apache-2.0 only): EmbeddingGemma 2 270M, text-only (`vision_config=None`, `audio_config=None`), quantized ONNX on CPU, Matryoshka truncated to 512 dims. Input window = latest user message + compact summary of recent turns, hard cap 512 tokens. Router overhead budget: p95 < 50 ms.

Stage 1 (0 ms): token count, tool-schema presence, consecutive tool-error count, turn depth, session-pin check.
Stage 2 is factored in two parts:
- Part 1 (offline, benchmark data only): EmbeddingGemma 2 (512d) + an XGBoost **regressor** trained on LLMRouterBench to predict a **model-agnostic prompt difficulty score** derived from the empirical pass rates of the 33 benchmark models. Never trained on the live router.
- Part 2 (live mapping): predicted difficulty + Stage 1 rules are mapped onto our live pool (MiniMax-M4, Kimi k3.1-pro, GLM-5.4) through a small refreshable capability/price table, calibrated on the 300-prompt golden holdout with the repo's `data_collector` CLI.
Why two parts: the LLMRouterBench flagship pool is older models (GLM-4.6, Kimi-K2, Claude 4, GPT-5) and contains **none** of our live models, so a difficulty score learned there transfers, a per-model choice does not.
Cold start: deterministic Stage 1 + session pinning ships first; Stage 2 trains offline.
Data: LLMRouterBench + 300-prompt golden holdout (real/synthetic coding and multi-turn tool sessions); new batches labeled offline by a 3-model median judge.
Online learning: strictly off per request. Retrain offline into versioned immutable artifacts matching Weave's pinned package contract; promote only if it beats both the current policy and Weave's default cluster scorer on the 300-prompt holdout.
Fail-safe: fall back to MiniMax-M4 when the sidecar errors or exceeds 50 ms; fail closed only when the request carries an explicit policy pin header.
Anti-gaming: per-token billing, 512-token classifier cap, length normalization.

---

## Step 1 — Fork and benchmark baseline

Add:

- `bench/nuri/holdout/prompts.jsonl` — 300 golden prompts (coding + multi-turn tool sessions).
- `bench/nuri/holdout/manifest.json` — sha256, provenance, license per prompt.
- `bench/nuri/holdout/README.md` — holdout construction and freeze rules.
- `bench/nuri/baseline.py` — replays the holdout through the current policy and through Weave's default cluster scorer; writes `bench/nuri/out/baseline.json`.

Modify:

- `bench/weave_bench/arms.py` — `ArmSpec`, `DEFAULT_ARMS`, `parse_arms`: add MiniMax-M4, Kimi k3.1-pro, GLM-5.4 arms.
- `bench/weave_bench/probe.py` — `HMM_ROSTER_PATH` removed in step 2.
- `docs/README.md` — index row for this file (`scripts/check_docs.py` enforces the index).

## Step 2 — Remove the HMM sidecar

Delete:

- `sidecars/hmm/` (whole tree): `Dockerfile`, `pyproject.toml`, `uv.lock`, `docker-compose.yml`, `README.md`, `scripts/verify_artifact.py`, `tests/`, and `hmm_sidecar/` including `embeddings.py` (`GoogleEmbedder`, `OpenAICompatibleEmbedder`, `build_embedder`, `CachedEmbedder`, `validate_vectors`), `classifier_package/gemini_embeddings.py`, `classifier_package/gemini_tokens.py`, `classifier_package/bayes_hmm.py`, `classifier_package/weave_model.py`, `classifier_package/route_selector.py`, `classifier_package/complexity_classifier.py`, `classifier_package/embedding_singleflight.py`, `api.py`, `classifier_api.py`, `policy.py`, `features.py`, `schemas.py`, `inference_deadline.py`, `classifier_release.py`.
- `internal/router/hmm/` (whole package): `hmm.go` (`Router`, `NewForStrategy`, `reasonFor`, `isToolExecutionResult`), `cost_gate.go` (`CostGate`, `Decide`, `Serve`, `StayPin`, `NormalizeStayPin`, `IsPinReason`, `DecisionConfidence`), `authoritative_guards.go`, `authoritative_upgrade.go`, `pin_state.go`, `switch_history.go`, `sliding_threshold.go`, `effort_hysteresis.go`, `candidate_score.go`, `mapping.go`, `owns.go`, `roster.go`, `serving_ports.go`, `telemetry.go`, `validate.go`, `config.go`, plus `selection/`, `policycompiler/`, `pinstate/`, `recipeshadow/`.
- `cmd/router/hmm_config.go`, `cmd/router/hmm_policy_runtime.go`, `cmd/router/hmm_roster_source.go` and their `_test.go` files.
- `internal/api/admin/hmm_roster.go` and `internal/api/admin/hmm_roster_test.go`.
- `smoke/hmmstub/` (`hmmstub.go`, `serving.go`, `cmd/hmm-stub/main.go`).
- `docs/HMM_GO_SELECTION.md`.

Modify:

- `cmd/router/main.go` — drop the hmm import, `hmmConfigFromEnv`, `hmmRouter`, `hmmEmbeddingRouter`, `hmmBetaRouter`, `hmmQwenRouter`, `hmmCapabilities`, `hmmRosterSources`, `hmmReadinessChecker`, `newHMMRosterSource`, and every `ROUTER_HMM_SIDECAR_*` read.
- `cmd/router/serving_runtime.go` — `managedServingStrategies`, `managedServingEnvVars`, `buildManagedServingRuntime`, `validateManagedServingBoot`, `validateManagedServingDefaultStrategy`.
- `cmd/router/admin_strategy_ports.go`, `cmd/router/policy_sidecars.go`, `cmd/router/atomic_classifier.go`, `cmd/router/readiness.go`, `cmd/router/recipe_shadow.go`, `cmd/validate-roster/main.go`.
- `internal/router/strategy.go` — `StrategyHMM`, `StrategyHMMEmbedding`, `StrategyHMMBeta`, `StrategyHMMQwen`, `IsHMMStrategy`, `IsStableHMMStrategy`, `HMMRosterLane`, `IsBetaStrategy`, `IsInternalOnlyStrategy`.
- `internal/routingpolicy/pin_strategy.go` (`StrategyForTurnRoute`), `internal/routingpolicy/session_route.go` (`UnscorableHMMStickyReason`, `unscorableSticky`), `internal/routingpolicy/turn_route.go` (`IsAuthoritativeHMMDecision`), `internal/routingpolicy/pin_cache.go` (`HMMEffectiveInputUSDPer1M`).
- `internal/server/server.go` — remove the `/v1/router/hmm-roster` route; `internal/server/middleware/direct_admission.go` — drop the same path from the bypass list.
- `internal/architecture/testdata/atomization/` — fixtures `proxy_hmm`, `proxy_hmm_history`, `serving_strategy`, `serving_strategy_names`, `upgrade_confidence`.
- `docker-compose.yml`, `deploy/selfhosted/docker-compose.yml`, `deploy/selfhosted/.env.example` (`HMM_*`, `ROUTER_HMM_SIDECAR_*`, `ROUTER_DEFAULT_STRATEGY`), `Makefile` (`up`, `up-hmm`, `down`, `down-hmm`), `.github/workflows/test.yml` (hmm path filter and `test-hmm-sidecar` job), `.github/workflows/smoke.yml`.
- Docs: `docs/POLICY_ROUTER_HARNESS.md`, `docs/LLM_CLASSIFIER_CONTEXT.md`, `docs/TURN_SIGNALS.md`, `docs/ROUTER_ARCHITECTURE.md`, `docs/CONFIGURATION.md`, `docs/SERVING_CONTROL.md`, `docs/SELF_HOSTED.md`, `docs/FAILOVER.md`, `docs/PROXY_TURN_LOOP.md`, `docs/CI.md`, `docs/ENDPOINTS.md`, `docs/README.md`.

## Step 3 — Turn-1 session pinning

Add:

- `internal/routingpolicy/session_pin_escalation.go` — `ToolErrorEscalation`, `EscalationDecision`, `ShouldEscalatePin`: escalate only on repeated tool errors or explicit user override.
- `internal/routingpolicy/session_pin_escalation_test.go`.

Modify:

- `internal/routingpolicy/session_route.go` — `Route`, `reusePin`, `score`, `serveCostGate`: pin at turn 1, reuse afterwards.
- `internal/routingpolicy/session_pins.go` — `WriteNew`, `WriteRepin`, `Refresh`, `RefreshVotes`, `PinExpiry`, `PinSessionTTL`, `IsUserForcedReason`.
- `internal/routingpolicy/authoritative_turn.go` — `Serve`, `holdPin`, `guards`.
- `internal/routingpolicy/session_escalation.go` — `RouteEscalated`.
- `internal/routingpolicy/switch.go` (`DecideSwitch`, `SwitchInput`, `SwitchVerdict`) and `internal/routingpolicy/switch_eviction.go` — per-action switching off; pin reuse only.
- `internal/routingpolicy/pin_cache.go` — `CacheWarm`, `PinCacheCold`, `CacheablePrefixTokens`: keep provider prompt caches warm.
- `internal/routingpolicy/turn_route.go` — `ModelSwitched`, `ServeForceModelPin`.
- `internal/router/sessionpin/store.go` — `Pin` fields `ConsecutiveUpstreamErrors`, `ConsecutiveUpgradeVotes`, `ConsecutiveDowngradeVotes`, `HasEverSwitched`, `LastServedModel`; `internal/router/sessionpin/decision.go`.
- `internal/router/continuity/strategy_ports.go`, `internal/router/continuity/switch_history.go`.
- `internal/proxy/turnloop.go`, `internal/proxy/authoritative_turn.go`.

## Step 4 — Stage 1 rules (0 ms)

Add:

- `internal/routingpolicy/stage1.go` — `Stage1Features`, `Stage1Verdict`, `EvaluateStage1`: token count, tool-schema presence, consecutive tool-error count, turn depth, session-pin check.
- `internal/routingpolicy/stage1_test.go` — deterministic, no I/O, no clock.

Modify:

- `internal/proxy/pre_route_request.go` — `preRouteRequest`, `prefilterTurn`: run Stage 1 before any sidecar call.
- `internal/routingpolicy/classifier_context.go` — `ClassifierContextForCall`; `internal/router/classifier_context.go`.
- `internal/router/policy/contract.go` — `Query` gains the Stage 1 feature fields.

## Step 5 — Embedder service

Add:

- `sidecars/nuri-embedder/app.py` — `create_app`, `EmbedRequest`, `EmbedResponse`, `/embed`, `/livez`, `/readyz`.
- `sidecars/nuri-embedder/embedder.py` — `EmbeddingGemmaEmbedder`, `load_onnx`, `truncate_matryoshka` (512 dims, text-only, `vision_config=None`, `audio_config=None`, quantized CPU).
- `sidecars/nuri-embedder/window.py` — `build_window`, `MAX_WINDOW_TOKENS = 512`, compact recent-turn summary, length normalization.
- `sidecars/nuri-embedder/contract.py` — `verify_release` (pinned sha256).
- `sidecars/nuri-embedder/Dockerfile`, `sidecars/nuri-embedder/pyproject.toml`, `sidecars/nuri-embedder/uv.lock`, `sidecars/nuri-embedder/README.md`, `sidecars/nuri-embedder/tests/`.
- `internal/policyclient/embedder.go` — `Embedder`, `NewEmbedder`, `Embed` with a hard 50 ms budget.

Modify:

- `docker-compose.yml`, `deploy/selfhosted/docker-compose.yml`, `deploy/selfhosted/.env.example`, `.github/workflows/test.yml` (new sidecar job).

## Step 6 — XGBoost scorer

Part 1 trains a model-agnostic difficulty regressor; Part 2 maps difficulty onto the live pool. The scorer sidecar is the runtime for Part 2 only.

Add:

- `sidecars/nuri-scorer/app.py` — `create_app`, `/route`, `/capabilities`, `/livez`, `/readyz`, `/outcome`, `/feedback`: the unchanged `policy_router_v4` wire contract.
- `sidecars/nuri-scorer/scorer.py` — `XGBoostScorer` (Part 1 regressor, difficulty output), `score_candidates` (Part 2: difficulty + Stage 1 rules + capability/price table → quality-vs-cost over MiniMax-M4, Kimi k3.1-pro, GLM-5.4).
- `sidecars/nuri-scorer/capability_table.py` — small refreshable capability/price table for the live pool, calibrated against the 300-prompt golden holdout.
- `sidecars/nuri-scorer/stage1.py` — server-side mirror of the Stage 1 features.
- `sidecars/nuri-scorer/artifacts.py` — immutable versioned artifact loader with sha256 verification.
- `sidecars/nuri-scorer/schemas.py` — v4 request/response types mirroring `routeRequest` and `classifierRequestV4`.
- `sidecars/nuri-scorer/Dockerfile`, `sidecars/nuri-scorer/pyproject.toml`, `sidecars/nuri-scorer/uv.lock`, `sidecars/nuri-scorer/README.md`, `sidecars/nuri-scorer/tests/`.

Modify:

- `internal/policyclient/client.go` — keep the v4 payload shape; new budget constants replace `DefaultTimeout`, `DeriveAttemptTimeout`, `defaultRouteAttempts`, `routeRetryBackoff`.
- `internal/policyclient/route_response.go` — `decodeRouteResponse`, `checkPolicyResponsePin`, `WithExpectedPolicySHA256`.
- `internal/router/policy/sidecar_router.go`, `cmd/router/policy_sidecars.go` (`buildConfiguredPolicySidecars`, `parsePolicySidecarEndpoints`).

## Step 7 — Offline training pipeline

Add:

Part 1 — offline difficulty model (benchmark data only, never the live router):

- `sidecars/nuri-scorer/training/build_dataset.py` — LLMRouterBench (`github.com/ynulihao/LLMRouterBench`, HF dataset `NPULH/LLMRouterBench`): embeddings + model-agnostic difficulty target, per-token billing and length normalization.
- `sidecars/nuri-scorer/training/train_xgboost.py` — EmbeddingGemma 2 (512d) + XGBoost **regressor** predicting difficulty; offline only, no per-request learning.
- `sidecars/nuri-scorer/training/evaluate.py`, `sidecars/nuri-scorer/training/promote.py` — immutable versioned artifact plus manifest.

Part 2 — live-pool calibration:

- `sidecars/nuri-scorer/training/calibrate_live_pool.py` — fits the capability/price table for MiniMax-M4, Kimi k3.1-pro, GLM-5.4 against the 300-prompt golden holdout, using the repo's `data_collector` CLI.
- `sidecars/nuri-scorer/training/judge_label.py` — 3-model median judge for new holdout batches.
- `sidecars/nuri-scorer/training/README.md`.

Why the split: the LLMRouterBench flagship pool is older models (GLM-4.6, Kimi-K2, Claude 4, GPT-5) and contains none of our live models, so difficulty transfers but per-model labels do not.

Verified dataset facts:

- Licence: MIT.
- Distribution: a single 1.28 GB tarball, `bench-release.tar.gz`.
- No per-record latency: only run-level `time_taken` exists, so latency features cannot be built per record.
- `score` can be `None` for judge-only sets; skip those records when aggregating.
- The two model pools are disjoint, so no prompt has all 33 models; aggregate over whatever models are available.
- Join records on `(dataset_id, split, record_index)` and normalise the index base: raw JSON is 1-based, `BaselineRecord` is 0-based.
- Difficulty = `1 - mean(score)` over the available models for that prompt.

Modify:

- `internal/policyregistry/serving_contract_v4.go` — `ClassifierReleaseManifestV1`, `ClassifierModelArtifactRole`, `ClassifierVariantManifest` carry the scorer artifact.
- `internal/policyregistry/serving_validator.go`, `internal/policyregistry/serving_routing_model.go`.
- `docs/SERVING_CONTROL.md`, `docs/POLICY_ROUTER_HARNESS.md`.

## Step 8 — Fail-safe

Modify:

- `internal/policyclient/client.go` — no retries beyond the 50 ms budget; sidecar error or timeout returns a fallback signal.
- `internal/proxy/policy_deadline_fallback.go` — `servePolicyDeadlineFallback` serves MiniMax-M4.
- `internal/proxy/policy_route_failure.go` — `recordPolicyPinRouteFailure`: fail closed only when the request carries an explicit policy pin header.
- `internal/router/policy_pin.go` — `PolicyPin`, `ParsePolicyPin`, `HonouredPolicyPin`.
- `internal/routingpolicy/overrides/hard_pin.go`.
- `internal/proxy/route_deadline_fallback_test.go`, `internal/proxy/policy_deadline_fallback_internal_test.go`.

Add:

- `sidecars/nuri-scorer/tests/test_deadline.py` — budget enforcement.

## Step 9 — Eval gates

Add:

- `bench/nuri/gates.py` — `promotion_gate`: candidate must beat both the current policy and Weave's default cluster scorer on the 300-prompt holdout.
- `bench/nuri/latency.py` — p95 router overhead < 50 ms.
- `scripts/nuri_promotion_check/` — CI entry point.
- `.github/workflows/nuri-gates.yml`.

Modify:

- `internal/policyregistry/serving_admission.go`, `cmd/policyctl/serving_release.go`, `docs/SERVING_CONTROL.md`, `docs/CI.md`.
