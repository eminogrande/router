# Nuri changes vs upstream

Snapshot of the maintained fork against `weave-os/router` `main` at
`f2b3fff89` ("chore(smoke): nightly cassette refresh (#3430)"). That upstream
revision is already integrated: it is the merge base of this branch, which is
**433 commits ahead and 0 behind** it.

Against that base the fork differs on **1132 paths** — 479 added, 647 modified,
6 deleted. Reproduce the scope with:

```sh
git merge-base f2b3fff89 HEAD          # f2b3fff89
git rev-list --count f2b3fff89..HEAD   # 433
git diff --name-status f2b3fff89 HEAD # 1132 paths
```

This describes source only. It says nothing about the revision running on a
server, and it is not a deployment record.

## How to read the table

- One numbered row per differing path group, grouped by area: routing,
  providers, dispatch, translate, proxy, billing, dashboard, docs, tooling.
- **Original router** — what upstream `f2b3fff89` does today, in one line.
- **Our change** — what the fork does instead, in one line.
- **Why we did it** — one short sentence.
- **Issue** — the fork issue that made the change. Every row carries one.
- **Keep or remove** — deliberately empty. Per #76 this verdict is filled by
  the person reviewing, not by the agent that produced the table. The rationale
  for each row is in **Why we did it**; use it to fill the verdict.
- Every path in the diff is assigned to exactly one row. The
  [path coverage appendix](#path-coverage) lists the paths per row, and the
  counts sum to 1132.

## Areas

| Area | Rows |
|---|---|
| Routing | 1–7 |
| Providers | 8–13 |
| Dispatch | 14–16 |
| Translate | 17–19 |
| Proxy | 20–24 |
| Billing | 25–27 |
| Dashboard | 28–33 |
| Docs | 34–36 |
| Tooling | 37–47 |

## Numbered comparison

| # | Original router | Our change | Why we did it | Issue | Keep or remove |
|---|---|---|---|---|---|
| 1 | Session pins are re-scored by the HMM and decision-model atoms only. | `internal/routingpolicy/stage1.go` + `session_pin_escalation.go` add a rule verdict (tokens, tool schemas, consecutive tool errors, turn depth) that escalates a pin after 2 tool errors or an explicit override. | Stop re-serving a pinned model that keeps failing the same tool call. | [#46](https://github.com/eminogrande/router/issues/46), [#47](https://github.com/eminogrande/router/issues/47) | |
| 2 | The policy sidecar contract carries a model choice; effort and endpoint-window eligibility are not part of it. | `internal/router/policy/**` adds `effort.go`, `hard_filter.go`, `endpoint_models.go`, `resolver_bindings.go`, `empty_candidate_error.go` and effort fields on the sidecar route. | Let the sidecar pick thinking effort and let Go keep window/endpoint eligibility and the no-candidate error. | [#165](https://github.com/eminogrande/router/issues/165), [#166](https://github.com/eminogrande/router/issues/166), [#183](https://github.com/eminogrande/router/issues/183), [#329](https://github.com/eminogrande/router/issues/329) | |
| 3 | Candidate prefilter, pins, band swap and subscription alternatives come from upstream atoms. | `internal/router/candidates/**` and `candidate_fallback.go` add agentic-context prefilter coverage, pin guards and a deadline-safe fallback ordering. | Keep a ready backup eligible inside the routing deadline instead of returning an exhausted-pool error. | [#107](https://github.com/eminogrande/router/issues/107), [#195](https://github.com/eminogrande/router/issues/195), [#218](https://github.com/eminogrande/router/issues/218) | |
| 4 | The catalog is a fixed built-in table of providers, models and prices. | `internal/router/catalog/**` adds CodeFast, AllModels, Synthetic and MiniMax rows, open-source rows, `endpoints.go` for multi-endpoint bindings, and the generated `catalog_discovered.go` with its `discovered.go` helpers. | Serve open models and operator-discovered models without editing Go for every model. | [#85](https://github.com/eminogrande/router/issues/85), [#89](https://github.com/eminogrande/router/issues/89), [#119](https://github.com/eminogrande/router/issues/119), [#144](https://github.com/eminogrande/router/issues/144), [#276](https://github.com/eminogrande/router/issues/276), [#304](https://github.com/eminogrande/router/issues/304) | |
| 5 | Handover summarizes with one pinned model and a fixed attempt budget. | `internal/router/handover/reduce.go` + `outcome.go`, `turntype/detect.go` and `internal/conversation/model_switch_summary*.go` reduce history until an authorized model fits and detect third-party handoff summaries. | A total-overflow handover must still reach a model that is allowed to answer. | [#141](https://github.com/eminogrande/router/issues/141), [#142](https://github.com/eminogrande/router/issues/142), [#327](https://github.com/eminogrande/router/issues/327) | |
| 6 | Router core, continuity, decision model, HMM cost gate and session-pin store are upstream code. | Small edits only in `internal/router/{router.go,model.go,README.md}`, `continuity/turn_outcome.go`, `decisionmodel/router.go`, `hmm/cost_gate.go`, `hmm/selection/distribution_test.go`, `sessionpin/store.go`. | Carry the fork's endpoint and effort fields through the existing atoms without changing their decisions. | [#144](https://github.com/eminogrande/router/issues/144), [#219](https://github.com/eminogrande/router/issues/219), [#254](https://github.com/eminogrande/router/issues/254) | |
| 7 | The policy client sends the upstream request and reads the upstream route response. | `internal/policyclient/{client.go,policy_request.go,route_response.go}` add the fork's request fields and effort in the response, with `route_response_effort_test.go`. | Pass effort and endpoint facts to the sidecar and back without a second client. | [#183](https://github.com/eminogrande/router/issues/183), [#200](https://github.com/eminogrande/router/issues/200) | |
| 8 | Upstream registers its own provider set; there is no CodeFast, AllModels or generic custom endpoint adapter. | `internal/providers/{codefast.go,allmodels.go,custom.go,custom/client.go}` add those adapters plus `billing_patterns.go`. | Reach the open-model pool and any operator-named OpenAI-compatible endpoint. | [#62](https://github.com/eminogrande/router/issues/62), [#89](https://github.com/eminogrande/router/issues/89), [#117](https://github.com/eminogrande/router/issues/117), [#144](https://github.com/eminogrande/router/issues/144) | |
| 9 | The OpenAI-compatible client returns the upstream body and error as-is. | `internal/providers/openaicompat/**` adds `credit_error.go`, sponsored-chat handling, error/timeout tests and client changes for HTTP-200 error bodies. | A credit or error body inside HTTP 200 must fail over instead of reaching the agent as an answer. | [#42](https://github.com/eminogrande/router/issues/42), [#103](https://github.com/eminogrande/router/issues/103), [#109](https://github.com/eminogrande/router/issues/109), [#151](https://github.com/eminogrande/router/issues/151) | |
| 10 | `model_lister.go` exposes `ListModels` and `model_list_parse.go` parses IDs only. | The fork extends the same files with `ModelListEntry`, `ModelEntryLister` and `ParseModelEntries` (price per million), and adapts the Anthropic/OpenAI listers. | Reuse upstream discovery and add prices rather than duplicate a second lister (#398). | [#375](https://github.com/eminogrande/router/issues/375), [#398](https://github.com/eminogrande/router/issues/398) | |
| 11 | The Anthropic client streams its prelude and headers per upstream behavior. | `internal/providers/anthropic/sse_prelude.go` scans every prelude event (`ping`, `message_start`, `content_block_start`, `error`) so a keepalive frame no longer hides an upstream error, and `client.go` adds `NewCustomClient` for a fixed custom endpoint. | A keepalive frame before the real error must not turn a failed turn into a silent success. | [#4](https://github.com/eminogrande/router/issues/4), [#106](https://github.com/eminogrande/router/issues/106), [#117](https://github.com/eminogrande/router/issues/117) | |
| 12 | Shared provider helpers, contracts and inbound credential mapping are upstream code. | Small edits in `internal/providers/{provider.go,provider_contracts_test.go,inbound_credentials.go,httputil/**}`. | Register Synthetic, CodeFast and custom protocols, and keep a plain 403 out of the credit-exhaustion path. | [#42](https://github.com/eminogrande/router/issues/42), [#62](https://github.com/eminogrande/router/issues/62), [#89](https://github.com/eminogrande/router/issues/89), [#151](https://github.com/eminogrande/router/issues/151) | |
| 13 | Upstream has no discovery CLI, coverage report or lifecycle actor. | `cmd/model-discovery/**`, `internal/modeldiscovery/**`, `scripts/nuri-model-discovery.sh`, `nuri_model_coverage.py`, `nuri_model_lifecycle.py`, `nuri_refresh_checklist.py`, `nuri_binding_probe.py` and their tests/fixtures. | Bind, measure and retire models the providers changed, and prove served identity per binding before scoring. | [#276](https://github.com/eminogrande/router/issues/276), [#304](https://github.com/eminogrande/router/issues/304), [#305](https://github.com/eminogrande/router/issues/305), [#375](https://github.com/eminogrande/router/issues/375), [#382](https://github.com/eminogrande/router/issues/382), [#388](https://github.com/eminogrande/router/issues/388), [#425](https://github.com/eminogrande/router/issues/425) | |
| 14 | The executor walks the rescue chain with upstream retry and fallback rules. | `internal/dispatch/{rescue_chain*.go,rescue_ports.go,rescue_turn.go,rescue_time.go,fallback.go,executor.go,bindings_for_dispatch*.go,clients.go,upstream.go,attempt_trace.go,failover_inputs.go,inference_admin.go,README.md}` add a rescue reserve, Auto re-gating and per-attempt traces. | Leave time for another route when a provider goes silent, and keep every callable route in the walk. | [#266](https://github.com/eminogrande/router/pull/266), [#268](https://github.com/eminogrande/router/pull/268), [#270](https://github.com/eminogrande/router/pull/270), [#271](https://github.com/eminogrande/router/pull/271), [#287](https://github.com/eminogrande/router/pull/287), [#292](https://github.com/eminogrande/router/pull/292), [#293](https://github.com/eminogrande/router/pull/293) | |
| 15 | An exhausted candidate list returns the upstream error; a blank or error-shaped Chat body is passed through. | `internal/dispatch/{exhausted.go,blank_chat.go,auto_recovery.go,auto_upstream.go,stream_chat.go}` add one generic exhaustion message, blank/error-body detection and Auto route recovery. | Retry a blank or broken reply before the agent sees it, and never surface a raw upstream error. | [#104](https://github.com/eminogrande/router/issues/104), [#105](https://github.com/eminogrande/router/issues/105), [#174](https://github.com/eminogrande/router/issues/174), [#175](https://github.com/eminogrande/router/issues/175), [#176](https://github.com/eminogrande/router/issues/176), [#194](https://github.com/eminogrande/router/issues/194), [#272](https://github.com/eminogrande/router/issues/272), [#273](https://github.com/eminogrande/router/issues/273) | |
| 16 | Upstream streams the first upstream byte immediately and treats a missing terminal as a cut stream. | `internal/sse/prime.go` (new), `internal/dispatch/stream_terminal_observer.go` (+312/-30) and `prelude_commit.go` (+18/-5) withhold output until usable content, prime an early keepalive, and add non-stream protocols; `internal/proxy/stream_prime.go` wires it. | Keep the client connection alive and replace a failed reply before any answer byte is committed (#92). | [#4](https://github.com/eminogrande/router/issues/4), [#92](https://github.com/eminogrande/router/issues/92), [#106](https://github.com/eminogrande/router/issues/106), [#130](https://github.com/eminogrande/router/issues/130), [#196](https://github.com/eminogrande/router/issues/196) | |
| 17 | Upstream forwards the caller's system prompt unchanged. | `internal/translate/reply_guidance.go` + `internal/proxy/reply_guidance.go` and `docs/REPLY_GUIDANCE.md` add operator-opt-in terse/action-first fragments, deduped against Responses system input. | Measure whether concise, action-first replies reduce work across coding clients. | [#456](https://github.com/eminogrande/router/issues/456) | |
| 18 | Context estimation and the output reserve follow the client's `max_tokens` and raw JSON bytes. | `internal/translate/{context_estimate.go,envelope_max_tokens.go,history_reduce.go,overflow_history.go}` estimate tokens from content and use the served model's real output limit. | Stop the 34x token disagreement and the 400 overflow on requests that actually fit. | [#63](https://github.com/eminogrande/router/issues/63), [#68](https://github.com/eminogrande/router/issues/68), [#69](https://github.com/eminogrande/router/issues/69), [#327](https://github.com/eminogrande/router/issues/327) | |
| 19 | Emitters, features, notices and message stripping are upstream code. | Edits in `internal/translate/{emit_*.go,features*.go,envelope.go,responses.go,notice*.go,message_strip.go,openai_chat_reasoning_params.go,responses_failure_detail.go,output_cap_invariant_internal_test.go,session_affinity_coverage_test.go,codefast_reasoning_test.go}`; `message_strip.go` now calls the shared `appendJSONStringNoHTMLEscape`. | Carry reasoning/effort and failure detail for the new providers and drop a duplicated JSON escaper. | [#62](https://github.com/eminogrande/router/issues/62), [#149](https://github.com/eminogrande/router/issues/149), [#150](https://github.com/eminogrande/router/issues/150), [#398](https://github.com/eminogrande/router/issues/398) | |
| 20 | The turn loop dispatches the decision and renders upstream failures. | `internal/proxy/{auto_endpoint_rescue.go,auto_history.go,auto_remaining.go,credit_rescue.go,endpoint_models.go,reduced_reroute.go}` add endpoint-level rescue, credit readmission and reduced-history reroute. | Reach the last callable route after a credit, endpoint or window refusal. | [#98](https://github.com/eminogrande/router/issues/98), [#167](https://github.com/eminogrande/router/issues/167), [#193](https://github.com/eminogrande/router/issues/193), [#195](https://github.com/eminogrande/router/issues/195), [#232](https://github.com/eminogrande/router/issues/232), [#327](https://github.com/eminogrande/router/issues/327) | |
| 21 | Upstream has no durable error journal. | `internal/errorjournal/**`, `internal/proxy/error_journal.go`, `cmd/router/error_journal.go`, `cmd/nuri-error-digest/**`, `internal/githubissues/**`, `scripts/nuri-error-digest.sh` group redacted failure signatures and file a daily digest. | See repeated provider failures as one grouped issue instead of raw log lines. | [#3](https://github.com/eminogrande/router/issues/3), [#252](https://github.com/eminogrande/router/issues/252) | |
| 22 | Funding, settlement and credential eligibility are upstream code. | Edits in `internal/proxy/{abandoned_turn_billing.go,settlement.go,picked_model_funding.go,subscription_accounts.go,credential_eligibility.go}`, `internal/credentials/{bindings.go,credential_map.go}`, `internal/requestcontext/{credentials.go,identity.go}`. | Account each attempt against the binding that served it while adding sponsor and custom-endpoint bindings. | [#117](https://github.com/eminogrande/router/issues/117), [#136](https://github.com/eminogrande/router/issues/136), [#188](https://github.com/eminogrande/router/issues/188), [#254](https://github.com/eminogrande/router/issues/254), [#292](https://github.com/eminogrande/router/pull/292), [#304](https://github.com/eminogrande/router/issues/304) | |
| 23 | Golden decision traces pin upstream routing, dispatch and billing decisions. | 350 `internal/proxy/testdata/**` traces are regenerated or added for the fork's rescue, prime, effort and marker behavior. | Keep the fork's decisions pinned by the same golden mechanism upstream uses. | [#76](https://github.com/eminogrande/router/issues/76), [#275](https://github.com/eminogrande/router/issues/275), [#379](https://github.com/eminogrande/router/issues/379) | |
| 24 | The service, turn loop, entrypoints and per-turn telemetry are upstream code. | Edits across the rest of `internal/proxy/**`: entrypoints, turn loop, dispatch-error rendering, context overflow, handover, sibling failover, rate-limit cooldown and the fork's rescue wiring. | Wire the fork's rescue, prime, guidance and journal ports into the existing loop and log every attempt. | [#63](https://github.com/eminogrande/router/issues/63), [#65](https://github.com/eminogrande/router/issues/65), [#253](https://github.com/eminogrande/router/issues/253), [#266](https://github.com/eminogrande/router/pull/266), [#271](https://github.com/eminogrande/router/pull/271), [#274](https://github.com/eminogrande/router/issues/274), [#292](https://github.com/eminogrande/router/pull/292), [#426](https://github.com/eminogrande/router/issues/426) | |
| 25 | Upstream bills through its own billing context; there is no x402/L402 rail. | `internal/paymentedge/**` (23 files), `internal/basewallet/**`, `cmd/nuri-token/**`, `cmd/sponsor-preflight/**`, `cmd/sponsorconfig/gateway.go`, `cmd/router/payment_edge*.go`, `internal/requestcontext/sponsored_chat.go`, `deploy/nuri/sponsor.sql`, `scripts/nuri-pay-test*`. | Let a wallet pay per request and recover an exact payment once, with durable `nuri_sk_*` tokens. | [#26](https://github.com/eminogrande/router/issues/26), [#32](https://github.com/eminogrande/router/issues/32), [#37](https://github.com/eminogrande/router/issues/37), [#54](https://github.com/eminogrande/router/issues/54), [#428](https://github.com/eminogrande/router/issues/428) | |
| 26 | Provider keys are deployment configuration, not a per-installation dashboard record. | `internal/provideraccounts/**`, `internal/api/admin/provider_accounts*.go`, `internal/postgres/provider_accounts.go`, `internal/sqlc/provider_accounts.sql.go`, `db/queries/provider_accounts.sql`, `cmd/router/provider_accounts.go`, `frontend/src/components/ProviderAccounts/**`. | Let an operator save and rotate BYOK keys per installation without a migration or rebuild. | [#121](https://github.com/eminogrande/router/issues/121), [#122](https://github.com/eminogrande/router/issues/122), [#153](https://github.com/eminogrande/router/issues/153), [#171](https://github.com/eminogrande/router/issues/171), [#172](https://github.com/eminogrande/router/issues/172) | |
| 27 | Endpoints come from the built-in catalog; there is no custom-endpoint record. | `internal/auth/custom_endpoint.go`, `internal/router/catalog/endpoints.go` (row 4), `db/migrations/0183_custom-endpoints.*`, `internal/api/admin/custom_endpoints_test.go`, `internal/postgres/custom_endpoint_test.go`, `frontend/src/components/settings/{CustomEndpointForm.tsx,ProviderKeysPanel*}`, `cmd/router/custom_providers*.go`. | Add and remove two independent compatible endpoints from the dashboard without a redeploy. | [#117](https://github.com/eminogrande/router/issues/117), [#118](https://github.com/eminogrande/router/issues/118), [#152](https://github.com/eminogrande/router/issues/152) | |
| 28 | The admin dashboard has no release/readiness/coverage view. | `internal/api/admin/health_overview*.go`, `internal/postgres/serving_outcomes.go`, `internal/telemetry/turnrecord/serving_outcomes.go`, `internal/sqlc/serving_outcomes_queries_test.go`, `frontend/src/components/{HealthOverview*,healthDisplay*}`, `frontend/src/app/(app)/health/page.tsx`, `internal/server/health_route_test.go`, `docs/HEALTH_TAB.md`. | Show actual routing health and catalog coverage, admin-only and evidence-honest. | [#412](https://github.com/eminogrande/router/issues/412), [#424](https://github.com/eminogrande/router/issues/424) | |
| 29 | There is no payer wallet identity or wallet account page. | `internal/api/admin/paid_wallets.go`, `internal/server/paid_wallets_test.go`, `frontend/src/components/{PaidWallets*,WalletAccount*}`, `frontend/src/app/{(app)/wallets/page.tsx,account/page.tsx}`. | Make the wallet the identity for an x402 payer and let an operator name a router user. | [#26](https://github.com/eminogrande/router/issues/26), [#27](https://github.com/eminogrande/router/issues/27), [#366](https://github.com/eminogrande/router/issues/366), [#367](https://github.com/eminogrande/router/issues/367) | |
| 30 | Dashboard telemetry aggregations run inside the admin request timeout. | `internal/postgres/{telemetry.go,telemetry_dashboard*.go}`, `internal/api/admin/dashboard_*.go`, `internal/telemetry/turnrecord/{queries.go,repository.go}`, `internal/sqlc/model_router_inference_attempts.sql.go`, `db/queries/model_router_inference_attempts.sql`. | Stop intermittent 500s on Activity/Spend by giving aggregations their own file and budget. | [#343](https://github.com/eminogrande/router/issues/343), [#346](https://github.com/eminogrande/router/issues/346), [#348](https://github.com/eminogrande/router/issues/348) | |
| 31 | `GET /v1/models` and the passthrough routes answer from the upstream catalog for any key. | `internal/api/openai/{models.go,models_test.go,completions.go,responses.go}`, `internal/server/{client_passthrough_routes.go,models_list_route_test.go,middleware/routing_model*.go}`, `internal/api/{anthropic/messages*.go,gemini/generate_content.go}`. | Answer a routing key's model list from the router catalog so OpenAI-compatible clients work. | [#84](https://github.com/eminogrande/router/issues/84), [#349](https://github.com/eminogrande/router/issues/349), [#359](https://github.com/eminogrande/router/issues/359) | |
| 32 | Admin keys, auth and installation lookup are upstream code. | `internal/auth/{admin.go,external_api_key.go,routing_policy.go,service.go,find_admin_installation_test.go}`, `internal/postgres/{external_api_key_repo.go,session_pin_repo.go}`, `internal/sqlc/session_pins.sql.go`, `db/queries/session_pins.sql`, `internal/api/admin/{keys.go,config*.go,upstream_models*.go,catalog_test.go,excluded_providers_test.go,internal_inference_policies_test.go,model_discovery.go}`, `internal/server/model_discovery_routes_test.go`. | Let access tokens list models and use Responses, and expose discovery and provider config in the admin API. | [#84](https://github.com/eminogrande/router/issues/84), [#161](https://github.com/eminogrande/router/issues/161), [#254](https://github.com/eminogrande/router/issues/254), [#305](https://github.com/eminogrande/router/issues/305), [#349](https://github.com/eminogrande/router/issues/349) | |
| 33 | The dashboard and installer carry upstream Weave branding. | `frontend/public/**` (6 upstream marks deleted, 4 fork marks added), `frontend/src/{app/layout.tsx,app/tabIcon*,components/Logo.tsx,components/RouterOnboarding.tsx,lib/api.ts,shared/**}`, `internal/api/feedback/{rate_page.go,feedback_test.go,static/weave.svg}`, `docs/assets/402-router-logo.svg`, `install/{install.sh,cc-statusline.sh}`. | Present the fork as 402 Router rather than Weave. | [#15](https://github.com/eminogrande/router/issues/15), [#91](https://github.com/eminogrande/router/issues/91) | |
| 34 | Upstream ships its own README and serving docs only. | `docs/NURI-*.md`, `docs/{CHORES.md,ONBOARDING.md,STATUS.md,CODEFAST-PI.md,ISSUE_379_DIAGNOSTICS.md,decisions.md}`, `docs/plans/**`, `docs/agent-blueprint/**` document the fork's architecture, releases, probes, benchmarks and session rules. | Record why each fork change exists so drift can be reviewed and removed. | [#20](https://github.com/eminogrande/router/issues/20), [#76](https://github.com/eminogrande/router/issues/76), [#92](https://github.com/eminogrande/router/issues/92), [#398](https://github.com/eminogrande/router/issues/398) | |
| 35 | Shared serving docs describe upstream behavior. | Edits to `README.md`, `docs/{README.md,CONFIGURATION.md,ENDPOINTS.md,FAILOVER.md,PROXY_TURN_LOOP.md,REQUEST_ENVELOPE.md,ROUTER_ARCHITECTURE.md,POLICY_INFERENCE.md,POLICY_INFERENCE.json}`, `internal/router/README.md`, `sidecars/hmm/README.md`. | Keep the shared docs truthful about the fork's rescue, funding and pool behavior. | [#76](https://github.com/eminogrande/router/issues/76), [#275](https://github.com/eminogrande/router/issues/275), [#398](https://github.com/eminogrande/router/issues/398) | |
| 36 | Upstream has no fork agent guides or dispatch skills. | `AGENTS.md`, `CLAUDE.md`, `CHANGELOG.md`, `.agents/skills/{model-catalog-sync,session-hygiene}/SKILL.md`, `scripts/dispatch_*.sh`, `scripts/session_status.sh`. | Give each worker one issue, one branch and one worktree, with the catalog-sync runbook. | [#20](https://github.com/eminogrande/router/issues/20), [#275](https://github.com/eminogrande/router/issues/275), [#388](https://github.com/eminogrande/router/issues/388) | |
| 37 | Upstream has one HMM sidecar and no difficulty scorer or embedder. | `sidecars/nuri-scorer/**` (39 files, XGBoost scorer, Stage 1, training, v0.1.0-v0.3.0 artifacts) and `sidecars/nuri-embedder/**` (10 files, EmbeddingGemma 2 ONNX). | Predict task difficulty and skill offline so Auto can pick a model without a frontier call. | [#41](https://github.com/eminogrande/router/issues/41), [#185](https://github.com/eminogrande/router/issues/185), [#190](https://github.com/eminogrande/router/issues/190), [#276](https://github.com/eminogrande/router/issues/276) | |
| 38 | Upstream benchmarks its own router with `bench/weave_bench`. | `bench/nuri/**` (62 files: holdout, eval, judges, calibration, promotion gates, paired/public-score/domain/selection reports, RTK tool-output bench) and `bench/codefast-unlimited/**` (9 files). | Prove with offline evidence whether Auto beats a fixed open model at the same budget. | [#39](https://github.com/eminogrande/router/issues/39), [#385](https://github.com/eminogrande/router/issues/385), [#436](https://github.com/eminogrande/router/issues/436), [#442](https://github.com/eminogrande/router/issues/442), [#444](https://github.com/eminogrande/router/issues/444), [#457](https://github.com/eminogrande/router/issues/457) | |
| 39 | Upstream has no Pi client extension. | `clients/x402-pi-router/**` (35 files: provider, dispatch, compaction, safety, LSP broker, skills, tests). | Let a Pi agent pay and route through the fork without custom glue. | [#50](https://github.com/eminogrande/router/issues/50), [#342](https://github.com/eminogrande/router/issues/342) | |
| 40 | Upstream deploys with its own Compose and release process. | `deploy/nuri/**` (14 files), `docker-compose.nuri.yml`, `Dockerfile`, `config/nuri-models.yaml`, `scripts/nuri-release.sh`, `scripts/nuri_auto_release.py`, `scripts/test_nuri_release.py`, `scripts/test_nuri_auto_release.py`, `.github/workflows/nuri-release.yml`. | Run the fork's pool, scorer and payment edge, and cut a checked `402-v*` release without a deploy. | [#19](https://github.com/eminogrande/router/issues/19), [#93](https://github.com/eminogrande/router/issues/93), [#235](https://github.com/eminogrande/router/issues/235), [#297](https://github.com/eminogrande/router/issues/297), [#319](https://github.com/eminogrande/router/issues/319) | |
| 41 | Upstream has no fork sync procedure. | `scripts/nuri-sync-upstream.sh`, `scripts/test_nuri_upstream_sync.py`, `.github/workflows/{sync-upstream.yml,nuri-daily-upstream-sync.yml}`, `docs/NURI-UPSTREAM-SYNC.md` (row 33). | Merge upstream daily with a fail-closed report so conflicts reach a human instead of the branch. | [#257](https://github.com/eminogrande/router/issues/257), [#338](https://github.com/eminogrande/router/issues/338), [#398](https://github.com/eminogrande/router/issues/398) | |
| 42 | Upstream has no secret scanner in the fork's release path. | `scripts/scan_secrets.py`, `scripts/test_scan_secrets.py`, `scripts/pre-commit`, `.github/workflows/secret_scan.yml`. | Fail a commit or release that contains a credential. | [#43](https://github.com/eminogrande/router/issues/43) | |
| 43 | Upstream CI runs its own checks. | `.github/workflows/{daily-router-test.yml,nuri-ci.yml}`, `scripts/test_nuri_workflow.py`, `scripts/test_nuri_probe.py`, `scripts/test_nuri_auto_improve.py`, `scripts/test_nuri_activation_client.py`, `scripts/test_chores_doc.py`, `scripts/nuri-session-forensics.sh`. | Run the fork's offline checks and a daily external router test on every merge. | [#13](https://github.com/eminogrande/router/issues/13), [#79](https://github.com/eminogrande/router/issues/79), [#299](https://github.com/eminogrande/router/issues/299), [#435](https://github.com/eminogrande/router/issues/435) | |
| 44 | Upstream has its own issue templates. | `.github/ISSUE_TEMPLATE/{bug_report,model_pool_change,training_improvement,upstream_sync_problem}.md`. | Route fork reports to the right owner with the evidence the fix needs. | [#20](https://github.com/eminogrande/router/issues/20) | |
| 45 | Flags, ingress formats and server wiring expose upstream options only. | `internal/flags/**`, `internal/ingress/**`, `internal/config/config.go`, `internal/server/{server.go,services.go,server_test.go,timeouts_internal_test.go}`, `cmd/router/{main.go,ingress_formats*.go,policy_sidecars.go,provider_registration.go,repository_queries.go,server_config.go,server_services.go,upstream_http_config*.go,handover_summarizer*.go,allmodels_provider_test.go,codefast_provider_test.go}`. | Wire the new adapters, prime delay and sidecars in `cmd/router` only, keeping the inner ring free of adapters. | [#119](https://github.com/eminogrande/router/issues/119), [#159](https://github.com/eminogrande/router/issues/159), [#220](https://github.com/eminogrande/router/issues/220), [#398](https://github.com/eminogrande/router/issues/398) | |
| 46 | Generated catalog, price and policy artifacts reflect upstream's pool. | `export/model_catalog.json`, `install/pi-router/src/pricing.generated.ts`, `bench/weave_bench/prices.generated.json`, `internal/architecture/ratchet_exceptions.json`, `Makefile`, `.golangci.yml`. | Regenerate prices and the catalog for the fork pool and keep the upstream ratchet passing. | [#257](https://github.com/eminogrande/router/issues/257), [#304](https://github.com/eminogrande/router/issues/304), [#338](https://github.com/eminogrande/router/issues/338) | |
| 47 | Upstream's module graph has no wallet cryptography. | `go.mod`/`go.sum` add `decred/dcrd/dcrec/secp256k1/v4` and promote `golang.org/x/crypto` to a direct requirement. | Verify x402/L402 wallet signatures in the payment edge. | [#32](https://github.com/eminogrande/router/issues/32), [#37](https://github.com/eminogrande/router/issues/37) | |

## The streaming path (issue #92)

[#92](https://github.com/eminogrande/router/issues/92) asks why the fork moved
the streaming path away from upstream, what breaks without each change, and
whether the change is an improvement or a necessity. Row 16 covers the three
paths it names, plus the two files that wire them.

**`internal/sse/prime.go`** (+228 lines, new). It adds `PrimeWriter`, a
response writer that emits a keepalive frame after a delay and then repeats it,
before any upstream byte has arrived. Upstream's `internal/sse/keepalive.go` is
byte-identical to `f2b3fff89` and can only ping *between* upstream chunks, so a
slow upstream that has not produced its first chunk leaves the client with an
empty body. Without the prime writer the client times out while the rescue
walk is still working; with it the connection stays open until a real answer or
a terminal error. It is an improvement, not a substitute for upstream's
keepalive: it is configured separately through `ROUTER_SSE_PRIME_DELAY_MS`
(default 2000 ms, `0` disables it) and `internal/proxy/stream_prime.go`
(+28) is the only caller.

**`internal/dispatch/stream_terminal_observer.go`** (+312/-30). It withholds
upstream bytes until the body is known to be usable, adds non-stream Anthropic
and OpenAI protocols, detects an empty completion
(`providers.ErrUpstreamEmptyCompletion`) and keeps a single terminal error
after a cut stream. Upstream passes the first upstream byte to the caller and
treats a missing terminal as a cut. Without the fork's observer a blank or
error-shaped Chat body reaches the agent as if it were the answer, and no
route can be retried because bytes are already committed. It is a necessity for
the rescue invariant in [AGENTS.md](../AGENTS.md): an upstream error must move
the walk to the next route, which is only possible while the answer is still
withheld.

**`internal/dispatch/prelude_commit.go`** (+18/-5). It teaches the prelude
buffer about the prime: `Primed`, `HoldUntilSeal` and `NoticesSent()`, so a
primed stream does not write a second status line or lose the buffered
headers. Without it the early keepalive and the upstream status header
collide. It is a necessity that follows from the other two.

Unchanged, and worth stating precisely because #92 asks for it:
`internal/dispatch/stream_cut.go`, `internal/telemetry/usage_extractor.go`,
`internal/sse/keepalive.go` and `internal/sse/sse.go` are byte-identical to
`f2b3fff89`. The fork did not change cut-stream detection or usage
extraction. The fork-only provider cooldown was deleted inside this range
([#72](https://github.com/eminogrande/router/issues/72)), so it contributes no
path to this diff.

## What upstream already provides (issue #398)

[#398](https://github.com/eminogrande/router/issues/398) asks the sync to
record what upstream already provides, so the fork extends it instead of
duplicating it.

| Concern | Upstream provides | What the fork adds | Why it is fork-specific |
|---|---|---|---|
| Model discovery | `internal/providers/model_lister.go` (`ModelLister`), `internal/providers/model_list_parse.go` (`ParseModelIDs`) | `ModelListEntry`, `ModelEntryLister`, `ParseModelEntries` with the advertised price per million (row 10) | Upstream parses IDs; the fork's lifecycle needs the advertised price to score and price a model. |
| Provider alias maps | `internal/providers/provider.go` family and alias maps, `internal/router/catalog/provider_binding.go` | Synthetic, CodeFast, AllModels and custom-protocol entries (rows 8, 12) | The fork adds providers upstream does not ship. |
| Model choices | `internal/router/catalog/catalog.go` built-in table | Generated discovered-model rows, open-model rows, endpoint bindings (row 4) | The fork's pool changes daily from provider listings; upstream's table is compiled in. |
| Credentials | `internal/credentials/**`, `internal/requestcontext/credentials.go`, `internal/auth/**` | Per-installation provider accounts and custom endpoints (rows 26, 27) | Upstream keys are deployment configuration; the fork manages BYOK keys per installation. |
| Dispatch | `internal/dispatch/**` executor, bindings and rescue chain | Rescue reserve, Auto re-gating, exhaustion error, attempt traces (rows 14, 15) | The fork's walk must visit every callable route; upstream stops earlier. |

The multi-provider reconciliation (`cmd/model-discovery`, `internal/modeldiscovery`,
`scripts/nuri_model_lifecycle.py`) and the Nuri measurement stack
(`sidecars/nuri-scorer`, `sidecars/nuri-embedder`, `bench/nuri`) are
fork-specific because upstream has no difficulty scorer, no embedder and no
pool lifecycle. Everything else in this table extends an upstream seam rather
than replacing it.

## Unchanged areas

These packages are byte-identical to `f2b3fff89`, so the fork's difference is
not spread across the serving layer:

`internal/billing` (20 files), `internal/subscriptions` (53),
`internal/policyregistry` (67), `internal/observability` (44),
`internal/jsonpath` (18), `internal/analytics` (13), `internal/subscriptionlane` (13),
`internal/inference` (5), `internal/refusal` (3), `internal/ratelimit` (2),
`internal/timing` (7), `internal/usage` (3), `internal/version` (2),
`internal/websearch` (7), `internal/trafficcapture` (8), `internal/profiling` (6),
`internal/profilestore` (7), `internal/pubsub` (7), `internal/gcsregistry` (4),
`internal/entra` (2), `internal/oidcjwks` (2), `internal/httpbody` (2),
`internal/feedback` (5), `internal/escalationjudge` (2),
`internal/escalationmodal` (2), `internal/servingvalidate` (2),
`internal/wif` (3).

## Path coverage

Every path reported by `git diff --name-only f2b3fff89 HEAD` appears exactly
once below, in the row that owns it. The counts sum to 1132.

- **Row 1** — 8 path(s) [added 4, modified 4, deleted 0]: `internal/routingpolicy/` (8)
- **Row 2** — 16 path(s) [added 7, modified 9, deleted 0]: `internal/router/policy/` (16)
- **Row 3** — 9 path(s) [added 1, modified 8, deleted 0]: `internal/router/candidate_fallback.go`; `internal/router/candidates/` (8)
- **Row 4** — 23 path(s) [added 13, modified 10, deleted 0]: `internal/router/catalog/` (23)
- **Row 5** — 8 path(s) [added 3, modified 5, deleted 0]: `internal/conversation/model_switch_summary.go`, `internal/conversation/model_switch_summary_test.go`; `internal/router/handover/` (4); `internal/router/turntype/detect.go`, `internal/router/turntype/handoff_summary_test.go`
- **Row 6** — 8 path(s) [added 0, modified 8, deleted 0]: `internal/router/` (3); `internal/router/continuity/turn_outcome.go`; `internal/router/decisionmodel/router.go`; `internal/router/hmm/cost_gate.go`; `internal/router/hmm/selection/distribution_test.go`; `internal/router/sessionpin/store.go`
- **Row 7** — 4 path(s) [added 1, modified 3, deleted 0]: `internal/policyclient/` (4)
- **Row 8** — 6 path(s) [added 6, modified 0, deleted 0]: `internal/providers/` (5); `internal/providers/custom/client.go`
- **Row 9** — 7 path(s) [added 4, modified 3, deleted 0]: `internal/providers/openaicompat/` (7)
- **Row 10** — 4 path(s) [added 0, modified 4, deleted 0]: `internal/providers/` (3); `internal/providers/anthropic/list_models.go`
- **Row 11** — 4 path(s) [added 0, modified 4, deleted 0]: `internal/providers/anthropic/` (4)
- **Row 12** — 5 path(s) [added 0, modified 5, deleted 0]: `internal/providers/` (3); `internal/providers/httputil/httputil.go`, `internal/providers/httputil/httputil_test.go`
- **Row 13** — 27 path(s) [added 27, modified 0, deleted 0]: `.github/workflows/nuri-model-lifecycle.yml`; `cmd/model-discovery/` (6); `config/nuri-lifecycle.json`; `internal/modeldiscovery/compare.go`, `internal/modeldiscovery/compare_test.go`; `scripts/` (9); `scripts/fixtures/nuri_binding_probe/coverage.json`; `scripts/fixtures/nuri_model_coverage/` (3); `scripts/fixtures/nuri_model_coverage/testdata/root/config/nuri-lifecycle.json`, `scripts/fixtures/nuri_model_coverage/testdata/root/config/nuri-models.yaml`; `scripts/fixtures/nuri_model_coverage/testdata/root/internal/providers/providers.go`; `scripts/fixtures/nuri_model_coverage/testdata/root/internal/router/catalog/catalog_discovered.go`
- **Row 14** — 22 path(s) [added 4, modified 18, deleted 0]: `internal/dispatch/` (22)
- **Row 15** — 7 path(s) [added 7, modified 0, deleted 0]: `internal/dispatch/` (7)
- **Row 16** — 9 path(s) [added 4, modified 5, deleted 0]: `internal/dispatch/` (4); `internal/proxy/sse_prime_integration_test.go`, `internal/proxy/stream_prime.go`; `internal/sse/` (3)
- **Row 17** — 4 path(s) [added 4, modified 0, deleted 0]: `docs/REPLY_GUIDANCE.md`; `internal/proxy/reply_guidance.go`; `internal/translate/reply_guidance.go`, `internal/translate/reply_guidance_test.go`
- **Row 18** — 6 path(s) [added 6, modified 0, deleted 0]: `internal/translate/` (6)
- **Row 19** — 18 path(s) [added 2, modified 16, deleted 0]: `internal/translate/` (18)
- **Row 20** — 6 path(s) [added 6, modified 0, deleted 0]: `internal/proxy/` (6)
- **Row 21** — 16 path(s) [added 16, modified 0, deleted 0]: `cmd/nuri-error-digest/main.go`, `cmd/nuri-error-digest/main_test.go`; `cmd/router/error_journal.go`; `internal/errorjournal/` (9); `internal/githubissues/client.go`, `internal/githubissues/client_test.go`; `internal/proxy/error_journal.go`; `scripts/nuri-error-digest.sh`
- **Row 22** — 9 path(s) [added 0, modified 9, deleted 0]: `internal/credentials/bindings.go`, `internal/credentials/credential_map.go`; `internal/proxy/` (5); `internal/requestcontext/credentials.go`, `internal/requestcontext/identity.go`
- **Row 23** — 350 path(s) [added 0, modified 350, deleted 0]: `internal/proxy/testdata/golden/` (350)
- **Row 24** — 125 path(s) [added 41, modified 84, deleted 0]: `internal/proxy/` (125)
- **Row 25** — 37 path(s) [added 37, modified 0, deleted 0]: `cmd/nuri-token/main.go`, `cmd/nuri-token/main_test.go`; `cmd/router/` (3); `cmd/sponsor-preflight/main.go`, `cmd/sponsor-preflight/main_test.go`; `cmd/sponsorconfig/gateway.go`; `deploy/nuri/sponsor.sql`; `internal/basewallet/contract.go`, `internal/basewallet/contract_test.go`; `internal/paymentedge/` (23); `internal/requestcontext/sponsored_chat.go`; `scripts/nuri-pay-test.mjs`, `scripts/nuri-pay-test.test.mjs`
- **Row 26** — 11 path(s) [added 11, modified 0, deleted 0]: `cmd/router/provider_accounts.go`; `db/queries/provider_accounts.sql`; `frontend/src/components/ProviderAccounts/` (4); `internal/api/admin/provider_accounts.go`, `internal/api/admin/provider_accounts_test.go`; `internal/postgres/provider_accounts.go`; `internal/provideraccounts/service.go`; `internal/sqlc/provider_accounts.sql.go`
- **Row 27** — 10 path(s) [added 9, modified 1, deleted 0]: `cmd/router/custom_providers.go`, `cmd/router/custom_providers_test.go`; `db/migrations/0183_custom-endpoints.down.sql`, `db/migrations/0183_custom-endpoints.up.sql`; `frontend/src/components/settings/` (3); `internal/api/admin/custom_endpoints_test.go`; `internal/auth/custom_endpoint.go`; `internal/postgres/custom_endpoint_test.go`
- **Row 28** — 12 path(s) [added 12, modified 0, deleted 0]: `docs/HEALTH_TAB.md`; `frontend/src/app/(app)/health/page.tsx`; `frontend/src/components/` (4); `internal/api/admin/health_overview.go`, `internal/api/admin/health_overview_test.go`; `internal/postgres/serving_outcomes.go`; `internal/server/health_route_test.go`; `internal/sqlc/serving_outcomes_queries_test.go`; `internal/telemetry/turnrecord/serving_outcomes.go`
- **Row 29** — 8 path(s) [added 8, modified 0, deleted 0]: `frontend/src/app/(app)/wallets/page.tsx`; `frontend/src/app/account/page.tsx`; `frontend/src/components/` (4); `internal/api/admin/paid_wallets.go`; `internal/server/paid_wallets_test.go`
- **Row 30** — 11 path(s) [added 3, modified 8, deleted 0]: `db/queries/model_router_inference_attempts.sql`; `internal/api/admin/` (3); `internal/postgres/` (4); `internal/sqlc/model_router_inference_attempts.sql.go`; `internal/telemetry/turnrecord/queries.go`, `internal/telemetry/turnrecord/repository.go`
- **Row 31** — 11 path(s) [added 1, modified 10, deleted 0]: `internal/api/anthropic/messages.go`, `internal/api/anthropic/messages_test.go`; `internal/api/gemini/generate_content.go`; `internal/api/openai/` (4); `internal/server/client_passthrough_routes.go`, `internal/server/models_list_route_test.go`; `internal/server/middleware/routing_model.go`, `internal/server/middleware/routing_model_test.go`
- **Row 32** — 19 path(s) [added 3, modified 16, deleted 0]: `db/queries/session_pins.sql`; `internal/api/admin/` (9); `internal/auth/` (5); `internal/postgres/external_api_key_repo.go`, `internal/postgres/session_pin_repo.go`; `internal/server/model_discovery_routes_test.go`; `internal/sqlc/session_pins.sql.go`
- **Row 33** — 35 path(s) [added 8, modified 21, deleted 6]: `docs/assets/402-router-logo.svg`; `frontend/public/` (9); `frontend/src/app/` (4); `frontend/src/app/(app)/layout.tsx`; `frontend/src/app/(app)/providers/page.tsx`; `frontend/src/app/(auth)/login/page.tsx`; `frontend/src/components/Logo.tsx`, `frontend/src/components/RouterOnboarding.tsx`; `frontend/src/lib/api.ts`; `frontend/src/shared/components/RouterActivity/RouterDailyRequestsHeatmap.tsx`, `frontend/src/shared/components/RouterActivity/RouterRequestsPerActiveUserChart.tsx`; `frontend/src/shared/components/RouterCharts/routerSourceMark.tsx`; `frontend/src/shared/components/RouterConnectEmptyState/RouterConnectEmptyState.tsx`; `frontend/src/shared/components/RouterIndividualsPage/constants.ts`; `frontend/src/shared/components/RouterModels/RouterModelCharts.tsx`; `frontend/src/shared/components/RouterSpend/RouterSpendCharts.tsx`; `frontend/src/shared/components/atoms/ExternalIcon/ExternalIcon.tsx`, `frontend/src/shared/components/atoms/ExternalIcon/routerMarkImages.ts`; `frontend/src/shared/data/types.ts`; `install/cc-statusline.sh`, `install/install.sh`; `internal/api/feedback/feedback_test.go`, `internal/api/feedback/rate_page.go`; `internal/api/feedback/static/weave.svg`
- **Row 34** — 25 path(s) [added 25, modified 0, deleted 0]: `docs/` (17); `docs/agent-blueprint/` (3); `docs/agent-blueprint/skills/file-micro-issues-immediately/SKILL.md`; `docs/agent-blueprint/skills/github-issue-one-at-a-time/SKILL.md`; `docs/agent-blueprint/skills/human-triage-numbered-decisions/SKILL.md`; `docs/agent-blueprint/skills/parallel-plan-for-humans/SKILL.md`; `docs/plans/2026-12-17-provider-failover-round.md`
- **Row 35** — 11 path(s) [added 0, modified 11, deleted 0]: `README.md`; `docs/` (9); `sidecars/hmm/README.md`
- **Row 36** — 9 path(s) [added 7, modified 2, deleted 0]: `./` (3); `.agents/skills/model-catalog-sync/SKILL.md`; `.agents/skills/session-hygiene/SKILL.md`; `scripts/` (4)
- **Row 37** — 49 path(s) [added 49, modified 0, deleted 0]: `sidecars/nuri-embedder/` (9); `sidecars/nuri-embedder/tests/test_embedder.py`; `sidecars/nuri-scorer/` (8); `sidecars/nuri-scorer/artifacts/v0.1.0/difficulty_xgb.json`, `sidecars/nuri-scorer/artifacts/v0.1.0/manifest.json`; `sidecars/nuri-scorer/artifacts/v0.2.0/difficulty_xgb.json`, `sidecars/nuri-scorer/artifacts/v0.2.0/manifest.json`; `sidecars/nuri-scorer/artifacts/v0.3.0/difficulty_xgb.json`, `sidecars/nuri-scorer/artifacts/v0.3.0/manifest.json`; `sidecars/nuri-scorer/tests/` (9); `sidecars/nuri-scorer/training/` (16)
- **Row 38** — 71 path(s) [added 71, modified 0, deleted 0]: `bench/codefast-unlimited/` (9); `bench/nuri/` (20); `bench/nuri/evidence/` (5); `bench/nuri/go_tasks/prompts.jsonl`; `bench/nuri/holdout/` (3); `bench/nuri/leaderboards/README.md`, `bench/nuri/leaderboards/catalog_frozen.json`; `bench/nuri/leaderboards/fixtures/` (6); `bench/nuri/repo_tasks/tasks.json`; `bench/nuri/repo_tasks/fixtures/` (6); `bench/nuri/repo_tasks/submissions/` (3); `bench/nuri/tests/` (9); `bench/nuri/tool_output_compress/` (3); `bench/nuri/tool_output_compress/evidence/RESULTS.md`, `bench/nuri/tool_output_compress/evidence/results.json`; `bench/nuri/tool_output_compress/tests/test_tool_output_compress.py`
- **Row 39** — 35 path(s) [added 35, modified 0, deleted 0]: `clients/x402-pi-router/` (6); `clients/x402-pi-router/skills/install-lsps/SKILL.md`; `clients/x402-pi-router/skills/lsp-guide/SKILL.md`; `clients/x402-pi-router/src/` (18); `clients/x402-pi-router/test/` (9)
- **Row 40** — 22 path(s) [added 21, modified 1, deleted 0]: `Dockerfile`, `docker-compose.nuri.yml`; `.github/workflows/nuri-release.yml`; `config/nuri-models.yaml`; `deploy/nuri/` (14); `scripts/` (4)
- **Row 41** — 4 path(s) [added 4, modified 0, deleted 0]: `.github/workflows/nuri-daily-upstream-sync.yml`, `.github/workflows/sync-upstream.yml`; `scripts/nuri-sync-upstream.sh`, `scripts/test_nuri_upstream_sync.py`
- **Row 42** — 4 path(s) [added 3, modified 1, deleted 0]: `.github/workflows/secret_scan.yml`; `scripts/` (3)
- **Row 43** — 8 path(s) [added 8, modified 0, deleted 0]: `.github/workflows/daily-router-test.yml`, `.github/workflows/nuri-ci.yml`; `scripts/` (6)
- **Row 44** — 4 path(s) [added 4, modified 0, deleted 0]: `.github/ISSUE_TEMPLATE/` (4)
- **Row 45** — 27 path(s) [added 4, modified 23, deleted 0]: `cmd/router/` (14); `internal/config/config.go`; `internal/flags/` (3); `internal/ingress/` (5); `internal/server/` (4)
- **Row 46** — 6 path(s) [added 0, modified 6, deleted 0]: `.golangci.yml`, `Makefile`; `bench/weave_bench/prices.generated.json`; `export/model_catalog.json`; `install/pi-router/src/pricing.generated.ts`; `internal/architecture/ratchet_exceptions.json`
- **Row 47** — 2 path(s) [added 0, modified 2, deleted 0]: `go.mod`, `go.sum`

## Limits

- The **Keep or remove** column is empty on purpose (#76): the verdict belongs
  to the reviewer.
- The table compares source at `f2b3fff89`. It is not evidence about a running
  revision, a deploy or a production incident.
- Every row's issue link points at the fork issue or pull request that made
  the change. Some rows cover several, and the rule "a change without a reason
  has to be justified or removed" applies to the group, not to each hunk.
- Reproduce with the commands at the top of this file; the path coverage
  section is generated from the same diff.
