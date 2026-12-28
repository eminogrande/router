# Nuri changes vs upstream

Snapshot on 2026-12-28, after the sync that merged upstream `main` through
`77b7e3210`. Reproduce it with:

```sh
git diff --stat 77b7e3210...HEAD
```

The fork contains all 33 incoming commits. At this snapshot it is 312 commits
ahead of upstream and 0 behind. This comparison describes source, not the
revision running on a server.

That sync retired Makora (upstream #3360): no Makora registration, bindings or
rescue route remains, and `deepseek/deepseek-v4.1-flash` now prices from
Fireworks instead of Makora. It also unified Amazon Ergo: Synthetic's
`hf:Amazon-FMR/Ergo` serves the `amazon/ergo-1.0` model, and the separate
`synthetic/ergo` row is gone.

## Human summary

### Auto router

- Adds Nuri Stage 1 routing rules, a deadline-safe policy sidecar path, and a
  fail-safe routing budget.
- Adds session-pin escalation, automatic thinking-effort selection, and effort
  fields in policy route responses.
- Connects the Go catalog and sidecar router to the Nuri scorer and embedder.
- Adds regression tests for sidecar deadlines, effort routing, Stage 1, and
  pin escalation.

### Payments edge

- Adds `internal/paymentedge/**`: PayAI x402/L402 verification, payment
  middleware, administrative operations, and durable `nuri_sk_*` API tokens.
- Adds the `cmd/nuri-token` CLI and its tests.
- Extends telemetry SQL and generated query code used by the token-aware
  dashboard; missing credential source is treated as API traffic.

- Adds durable exact-payment recovery, encrypted result replay, a claim-race
  regression, metered sponsored chat and a read-only sponsor preflight.

### Provider failures and streaming

- Adds cross-provider fallback, cooldowns, a retryable exhaustion response,
  stream keepalives and checks for truncated or empty responses.
- Groups redacted failure signatures in a durable journal and a daily digest.
  The nightly probe loop aborts on an HTTP 402 before changing model scores.

### Model pool

- Adds hot-reloadable `config/nuri-models.yaml` and the Nuri Docker Compose
  deployment.
- Adds and tunes CodeFast, MiniMax, Kimi, DeepSeek, OpenRouter, AllModels, and
  open-model catalog entries and provider registration.
- Keeps primary provider identities separate from gateway bindings, supports
  configured OpenRouter sidecar candidates, and adds refusal-only and pool
  anti-collapse controls.

### Training and evaluation

- Adds the EmbeddingGemma 2 ONNX embedder sidecar and the XGBoost difficulty
  scorer sidecar, including versioned v0.1.0, v0.2.0, and v0.3.0 artifacts.
- Adds dataset building, evaluation, judging, calibration, training, promotion,
  and continuous measure/retrain/promote tooling.
- Adds the 300-prompt holdout, Go tasks, latency and preference benchmarks,
  promotion gates, and the daily self-improvement loop.

### Dashboard and client

- Adds the `clients/x402-pi-router/**` Pi extension with routed models,
  dispatch, compaction, safety checks, LSP integration, skills, and tests.
- Enables the `/ui/` dashboard path and adds dashboard telemetry coverage.
- Adds automatic effort behavior used by the router UI and clients.

### Documentation, deployment, and automation

- Keeps the fork's root README, architecture and implementation documentation,
  deployment instructions, production Compose configuration, and Nuri model
  configuration.
- Adds daily external router testing and the existing fork-main upstream sync
  workflow.
- Adds a tracked-secret guard for staged, committed and release content.
- Adds the daily `paymentrequired` sync procedure, fail-closed sync script,
  daily GitHub workflow and read-only server report alongside this generated
  inventory.

## Additional shared files in the real diff

The small-edit list in the sync guide is not the whole diff. The comparison
also contains Nuri additions or edits in `cmd/nuri-token/**`,
`cmd/router/provider_registration.go`, `cmd/router/allmodels_provider_test.go`,
`db/queries/model_router_request_telemetry.sql`,
`internal/sqlc/model_router_request_telemetry.sql.go`,
`internal/postgres/telemetry_dashboard_test.go`, `internal/providers/**`,
`internal/router/catalog/*models*`, `internal/router/policy/**`,
`internal/policyclient/route_response*`, `docs/README.md`, and
`.github/workflows/{daily-router-test,sync-upstream}.yml`. Review these during
conflict resolution as well.

## Full diff stat

```text
 .github/ISSUE_TEMPLATE/bug_report.md               |   42 +
 .github/ISSUE_TEMPLATE/model_pool_change.md        |   47 +
 .github/ISSUE_TEMPLATE/training_improvement.md     |   35 +
 .github/ISSUE_TEMPLATE/upstream_sync_problem.md    |   40 +
 .github/workflows/daily-router-test.yml            |  436 ++++
 .github/workflows/nuri-daily-upstream-sync.yml     |  249 +++
 .github/workflows/secret_scan.yml                  |   31 +
 .github/workflows/sync-upstream.yml                |   53 +
 .golangci.yml                                      |    7 +
 Dockerfile                                         |   16 +
 Makefile                                           |    1 +
 README.md                                          |  418 ++--
 bench/nuri/.gitignore                              |    1 +
 bench/nuri/baseline.py                             |  255 +++
 bench/nuri/eval_model.py                           |  717 +++++++
 bench/nuri/evidence/pref_evidence.json             | 1280 +++++++++++
 bench/nuri/evidence/pref_table.md                  |   32 +
 bench/nuri/gates.py                                |   41 +
 bench/nuri/go_tasks/prompts.jsonl                  |    8 +
 bench/nuri/holdout/README.md                       |   36 +
 bench/nuri/holdout/manifest.json                   |   14 +
 bench/nuri/holdout/prompts.jsonl                   |  300 +++
 bench/nuri/latency.py                              |  403 ++++
 bench/nuri/pref_ab.py                              |  524 +++++
 bench/nuri/promote.py                              |  223 ++
 bench/nuri/tests/test_eval_model.py                |  327 +++
 bench/nuri/tests/test_gates.py                     |  263 +++
 bench/nuri/tests/test_promote.py                   |  243 +++
 bench/weave_bench/prices.generated.json            |   74 +-
 clients/x402-pi-router/LICENSE                     |  202 ++
 clients/x402-pi-router/NOTICE                      |   15 +
 clients/x402-pi-router/README.md                   |   98 +
 clients/x402-pi-router/package-lock.json           | 2231 ++++++++++++++++++++
 clients/x402-pi-router/package.json                |   37 +
 .../x402-pi-router/skills/install-lsps/SKILL.md    |   75 +
 clients/x402-pi-router/skills/lsp-guide/SKILL.md   |   64 +
 clients/x402-pi-router/src/compaction.ts           |  189 ++
 clients/x402-pi-router/src/config.ts               |  147 ++
 clients/x402-pi-router/src/context-window.ts       |   13 +
 clients/x402-pi-router/src/default-model.ts        |   18 +
 clients/x402-pi-router/src/dispatch.ts             |  367 ++++
 clients/x402-pi-router/src/index.ts                |   32 +
 clients/x402-pi-router/src/lsp-broker.ts           |  256 +++
 clients/x402-pi-router/src/lsp-client.ts           |  436 ++++
 clients/x402-pi-router/src/lsp-format.ts           |  231 ++
 clients/x402-pi-router/src/lsp-install.ts          |  216 ++
 clients/x402-pi-router/src/lsp-protocol.ts         |  129 ++
 clients/x402-pi-router/src/lsp-servers.ts          |  362 ++++
 clients/x402-pi-router/src/lsp.ts                  |  536 +++++
 clients/x402-pi-router/src/metadata.ts             |   20 +
 clients/x402-pi-router/src/provider.ts             |   49 +
 clients/x402-pi-router/src/routed-model.ts         |  117 +
 clients/x402-pi-router/src/safety.ts               |   67 +
 clients/x402-pi-router/src/ui.ts                   |   25 +
 clients/x402-pi-router/test/compaction.test.ts     |  274 +++
 clients/x402-pi-router/test/config.test.ts         |  128 ++
 clients/x402-pi-router/test/default-model.test.ts  |   52 +
 clients/x402-pi-router/test/dispatch.test.ts       |   64 +
 clients/x402-pi-router/test/lsp.test.ts            | 1031 +++++++++
 clients/x402-pi-router/test/metadata.test.ts       |   89 +
 clients/x402-pi-router/test/provider.test.ts       |  119 ++
 clients/x402-pi-router/test/routed-model.test.ts   |  157 ++
 clients/x402-pi-router/test/safety.test.ts         |   43 +
 clients/x402-pi-router/tsconfig.json               |   12 +
 cmd/nuri-error-digest/main.go                      |  445 ++++
 cmd/nuri-error-digest/main_test.go                 |   87 +
 cmd/nuri-token/main.go                             |  130 ++
 cmd/nuri-token/main_test.go                        |   79 +
 cmd/router/allmodels_provider_test.go              |   32 +
 cmd/router/error_journal.go                        |   26 +
 cmd/router/ingress_formats.go                      |    7 +
 cmd/router/ingress_formats_test.go                 |   20 +
 cmd/router/main.go                                 |   16 +-
 cmd/router/payment_edge.go                         |   71 +
 cmd/router/payment_edge_test.go                    |   53 +
 cmd/router/policy_sidecars.go                      |    6 +-
 cmd/router/provider_accounts.go                    |   69 +
 cmd/router/provider_cooldown_config.go             |    7 +
 cmd/router/provider_registration.go                |   18 +
 cmd/router/upstream_http_config.go                 |    1 +
 cmd/router/upstream_http_config_test.go            |    5 +-
 cmd/sponsor-preflight/main.go                      |   67 +
 config/nuri-models.yaml                            |  266 +++
 db/queries/provider_accounts.sql                   |   49 +
 deploy/nuri/README.md                              |  246 +++
 deploy/nuri/auto-improve.sh                        | 1042 +++++++++
 deploy/nuri/docker-compose.prod.yml                |  204 ++
 deploy/nuri/sponsor.sql                            |   11 +
 deploy/nuri/test_proxy.py                          |   84 +
 deploy/nuri/upstream-sync-report.sh                |   81 +
 deploy/nuri/upstream-sync.cron                     |    5 +
 docker-compose.nuri.yml                            |  151 ++
 docs/CHORES.md                                     |  865 ++++++++
 docs/CONFIGURATION.md                              |    5 +-
 docs/FAILOVER.md                                   |    3 +
 docs/NURI-ARCHITECTURE.md                          |  542 +++++
 docs/NURI-CHANGELOG.md                             |  149 ++
 docs/NURI-CHANGES-vs-UPSTREAM.md                   |  229 ++
 docs/NURI-IMPLEMENTATION-CHECKLIST.md              |  192 ++
 docs/NURI-UPSTREAM-SYNC.md                         |  223 ++
 docs/ONBOARDING.md                                 |  322 +++
 docs/README.md                                     |   14 +-
 docs/STATUS.md                                     |   64 +
 docs/assets/402-router-logo.svg                    |   16 +
 export/model_catalog.json                          |  186 +-
 frontend/public/402-router-logo.svg                |   16 +
 frontend/public/android-chrome-192x192.png         |  Bin 8929 -> 18688 bytes
 frontend/public/android-chrome-512x512.png         |  Bin 23846 -> 74058 bytes
 frontend/public/favicon-16x16.png                  |  Bin 511 -> 1403 bytes
 frontend/public/favicon-32x32.png                  |  Bin 1066 -> 2355 bytes
 frontend/public/weave.svg                          |    8 -
 frontend/src/app/(app)/layout.tsx                  |    1 +
 frontend/src/app/(app)/providers/page.tsx          |    7 +
 frontend/src/app/(auth)/login/page.tsx             |    6 +-
 frontend/src/app/favicon.ico                       |  Bin 15406 -> 15086 bytes
 frontend/src/app/layout.tsx                        |    5 +-
 frontend/src/components/Logo.tsx                   |   11 +-
 .../RouterProviderAccounts.test.tsx                |  105 +
 .../ProviderAccounts/RouterProviderAccounts.tsx    |  171 ++
 .../providerAccountsDisplay.test.ts                |   42 +
 .../ProviderAccounts/providerAccountsDisplay.ts    |   60 +
 frontend/src/components/RouterOnboarding.tsx       |    2 +-
 frontend/src/lib/api.ts                            |   45 +
 .../RouterActivity/RouterDailyRequestsHeatmap.tsx  |    2 +-
 .../RouterRequestsPerActiveUserChart.tsx           |    2 +-
 .../components/RouterCharts/routerSourceMark.tsx   |    2 +-
 .../RouterConnectEmptyState.tsx                    |    2 +-
 .../components/RouterIndividualsPage/constants.ts  |    4 +-
 .../components/RouterModels/RouterModelCharts.tsx  |    6 +-
 .../components/RouterSpend/RouterSpendCharts.tsx   |    8 +-
 .../components/atoms/ExternalIcon/ExternalIcon.tsx |    2 +-
 .../atoms/ExternalIcon/routerMarkImages.ts         |    7 +-
 install/cc-statusline.sh                           |  750 +++----
 install/install.sh                                 |  750 +++----
 install/pi-router/src/pricing.generated.ts         |   14 +-
 internal/api/admin/provider_accounts.go            |   26 +
 internal/api/admin/provider_accounts_test.go       |  236 +++
 internal/api/anthropic/messages_test.go            |   36 +-
 internal/architecture/ratchet_exceptions.json      |   21 +-
 internal/dispatch/executor.go                      |   77 +-
 internal/dispatch/executor_test.go                 |   53 +
 internal/dispatch/exhausted.go                     |  149 ++
 internal/dispatch/failover_inputs.go               |    1 +
 internal/dispatch/fallback.go                      |   94 +-
 internal/dispatch/fallback_test.go                 |   11 +-
 internal/dispatch/prelude_commit.go                |   20 +-
 internal/dispatch/prelude_commit_test.go           |   74 +
 internal/dispatch/provider_cooldown.go             |   69 +
 internal/dispatch/provider_cooldown_test.go        |   98 +
 internal/dispatch/rescue_chain.go                  |   38 +-
 internal/dispatch/rescue_chain_chat.go             |   11 +-
 internal/dispatch/rescue_chain_messages.go         |   10 +-
 internal/dispatch/stream_terminal_observer.go      |  290 ++-
 .../stream_terminal_observer_internal_test.go      |   31 +-
 internal/dispatch/throttling.go                    |    1 +
 internal/errorjournal/event.go                     |  104 +
 internal/errorjournal/group.go                     |   99 +
 internal/errorjournal/group_test.go                |   71 +
 internal/errorjournal/middleware.go                |  185 ++
 internal/errorjournal/middleware_test.go           |  142 ++
 internal/errorjournal/signature.go                 |  192 ++
 internal/errorjournal/signature_test.go            |  137 ++
 internal/errorjournal/store.go                     |  244 +++
 internal/errorjournal/store_test.go                |  182 ++
 internal/ingress/anthropic.go                      |    2 +
 internal/ingress/ingress.go                        |    1 +
 internal/paymentedge/README.md                     |   52 +
 internal/paymentedge/admin.go                      |   67 +
 internal/paymentedge/concurrent_claim_test.go      |   72 +
 internal/paymentedge/exact.go                      |  359 ++++
 internal/paymentedge/free_chat.go                  |  165 ++
 internal/paymentedge/free_chat_test.go             |  265 +++
 internal/paymentedge/free_sponsor.go               |   73 +
 internal/paymentedge/free_sponsor_test.go          |   87 +
 internal/paymentedge/journal.go                    |  106 +
 internal/paymentedge/middleware.go                 |  293 +++
 internal/paymentedge/middleware_test.go            |  293 +++
 internal/paymentedge/recovery_test.go              |  456 ++++
 internal/paymentedge/sponsor_preflight.go          |  110 +
 internal/paymentedge/tokens.go                     |  323 +++
 internal/paymentedge/tokens_test.go                |  120 ++
 internal/paymentedge/verifier.go                   |  400 ++++
 internal/paymentedge/verifier_test.go              |  232 ++
 internal/policyclient/client.go                    |   35 +-
 internal/policyclient/policy_request.go            |   40 +
 internal/policyclient/route_response.go            |   10 +
 .../policyclient/route_response_effort_test.go     |   67 +
 internal/postgres/provider_accounts.go             |   55 +
 internal/postgres/telemetry_dashboard_test.go      |   37 +
 internal/provideraccounts/service.go               |  392 ++++
 internal/providers/allmodels.go                    |    8 +
 internal/providers/httputil/httputil.go            |    9 +-
 internal/providers/httputil/httputil_test.go       |   12 +-
 internal/providers/openaicompat/client.go          |    2 +
 internal/proxy/abandoned_turn_billing.go           |    2 +-
 internal/proxy/authoritative_turn.go               |    2 +-
 .../proxy/baseline_failover_integration_test.go    |    6 +-
 internal/proxy/blind_experiment.go                 |    2 +-
 internal/proxy/chat_attempt.go                     |   31 +-
 internal/proxy/chat_turn_dispatch.go               |   27 +-
 internal/proxy/compaction_gateway_internal_test.go |    1 +
 internal/proxy/context_overflow.go                 |   11 +
 internal/proxy/credential_eligibility.go           |    3 +
 internal/proxy/deps.go                             |    3 +
 internal/proxy/dispatch_error.go                   |    4 +-
 internal/proxy/dispatch_error_resolution.go        |   16 +
 internal/proxy/dispatch_plan_test.go               |    7 +-
 internal/proxy/error_journal.go                    |   77 +
 internal/proxy/failover_integration_test.go        |   26 +-
 internal/proxy/failure_message.go                  |    8 +
 internal/proxy/failure_owner.go                    |    3 +-
 internal/proxy/fallback.go                         |   36 +-
 internal/proxy/fallback_ports.go                   |   26 +
 internal/proxy/fallback_test.go                    |  180 +-
 internal/proxy/fastmode_internal_test.go           |    2 +-
 internal/proxy/first_routed_prompt.go              |    5 +
 internal/proxy/force_model_internal_test.go        |   20 +-
 .../proxy/gateway_attribution_integration_test.go  |   15 +-
 internal/proxy/gemini_test.go                      |    5 +-
 internal/proxy/messages_turn_dispatch.go           |   16 +-
 internal/proxy/openai_responses_entrypoint.go      |    2 +-
 internal/proxy/pin_reuse_guards.go                 |    2 +-
 internal/proxy/provider_cooldown.go                |   75 +
 internal/proxy/provider_cooldown_internal_test.go  |   76 +
 internal/proxy/rescue_chain_internal_test.go       |   28 +-
 internal/proxy/rescue_error_render_test.go         |    9 +-
 internal/proxy/service.go                          |   40 +-
 internal/proxy/session_pin_writes.go               |    4 +-
 .../proxy/sibling_failover_integration_test.go     |   17 +-
 internal/proxy/sse_prime_integration_test.go       |  256 +++
 internal/proxy/stream_prime.go                     |   28 +
 .../subscription_failover_parity_internal_test.go  |   19 +-
 .../subscription_only_customer_funded_test.go      |    3 +-
 internal/proxy/subscription_only_openai_test.go    |   10 +-
 .../subscription_overload_rescue_internal_test.go  |    7 +-
 .../subscription_sibling_decline_internal_test.go  |   45 +-
 ...ream_anthropic_native_missing_message_stop.json |   10 +
 ...opic_messages_nonstream_bindings_exhausted.json |   23 +-
 ...s_denied_byok_provider_failure_not_rescued.json |   16 +-
 ...thropic_messages_stream_bindings_exhausted.json |   23 +-
 ...ic_messages_stream_cut_after_content_chunk.json |    9 +-
 ...c_messages_stream_native_cut_after_content.json |   17 +-
 ...e_cut_after_content_with_rescue_candidates.json |   34 +-
 ..._messages_stream_overload_breaker_cooldown.json |   18 +-
 ...messages_stream_rescued_overload_keeps_arm.json |   18 +-
 ...over_to_codex_pool_without_reconnect_nudge.json |   14 +-
 ...ni_generate_content_nonstream_rate_limited.json |   13 +-
 ...t_nonstream_server_error_retries_exhausted.json |    7 +-
 ...emini_generate_content_stream_rate_limited.json |   13 +-
 ...tent_stream_server_error_retries_exhausted.json |    7 +-
 ...t_http_stream_anthropic_native_error_event.json |    9 +
 ...ream_anthropic_native_missing_message_stop.json |    9 +
 ...ttp_stream_openai_native_cut_after_content.json |    9 +
 ...http_stream_openai_native_missing_terminal.json |    9 +
 .../openai_chat_nonstream_bindings_exhausted.json  |   14 +-
 .../openai_chat_stream_bindings_exhausted.json     |   14 +-
 ...openai_chat_stream_cut_after_content_chunk.json |   15 +-
 .../openai_chat_stream_cut_after_role_chunk.json   |  148 +-
 ...penai_chat_stream_native_cut_after_content.json |   15 +-
 ...nai_chat_stream_rescued_overload_keeps_arm.json |   21 +-
 ...ver_to_claude_pool_without_reconnect_nudge.json |   14 +-
 ...nai_responses_nonstream_bindings_exhausted.json |    7 +-
 ...openai_responses_stream_bindings_exhausted.json |    7 +-
 ...x_login_rejected_after_subscription_ladder.json |   70 +-
 ...odel_usage_limit_switch_marker_names_limit.json |   14 +-
 ...tream_codex_openai_native_missing_terminal.json |    2 +-
 ...cription_only_retries_codex_next_tool_turn.json |   28 +-
 ...luded_rescue_keeps_model_across_tool_turns.json |   28 +-
 ...lan_usage_limit_skips_sibling_codex_models.json |   14 +-
 ...a_unverified_repeatedly_marker_names_check.json |   14 +-
 ...i_responses_stream_cut_after_content_chunk.json |    2 +-
 ..._responses_stream_native_cut_after_content.json |    2 +-
 ...nses_stream_openai_native_missing_terminal.json |    2 +-
 ...throttled_seats_skips_sibling_codex_models.json |   14 +-
 ...ative_only_continuation_served_on_paid_key.json |   14 +-
 ...a_usage_keeps_claude_seats_for_claude_code.json |   14 +-
 ...ypass_requested_model_outside_allowed_list.json |   14 +-
 ...rce_model_text_only_dropped_for_image_turn.json |   10 +-
 internal/proxy/turn_error_class.go                 |    1 +
 internal/proxy/turn_logs.go                        |    3 +
 internal/proxy/turn_telemetry.go                   |   12 +-
 internal/proxy/turnloop.go                         |    2 +-
 internal/router/README.md                          |    2 +-
 internal/router/candidates/band_swap.go            |    4 +-
 internal/router/candidates/pins.go                 |    4 +-
 internal/router/candidates/pins_test.go            |   17 +
 internal/router/candidates/policy_deadline.go      |    3 +
 internal/router/candidates/policy_deadline_test.go |    4 +
 .../router/candidates/subscription_alternatives.go |    2 +-
 internal/router/catalog/allmodels_models.go        |   34 +
 internal/router/catalog/allmodels_models_test.go   |   35 +
 internal/router/catalog/catalog.go                 |  194 +-
 internal/router/catalog/catalog_force_only.go      |    4 -
 internal/router/catalog/catalog_force_only_test.go |    4 +-
 internal/router/catalog/catalog_open_source.go     |  209 ++
 internal/router/catalog/catalog_test.go            |   77 +
 internal/router/catalog/codefast_models.go         |   18 +
 internal/router/catalog/codefast_models_test.go    |   36 +
 internal/router/catalog/family_test.go             |    4 +-
 internal/router/catalog/lookup.go                  |    4 +
 internal/router/continuity/turn_outcome.go         |    2 +-
 internal/router/decisionmodel/router.go            |    2 +-
 internal/router/hmm/cost_gate.go                   |    2 +-
 internal/router/policy/contract.go                 |    1 +
 internal/router/policy/effort.go                   |    8 +
 internal/router/policy/hard_filter.go              |   16 +
 internal/router/policy/resolver.go                 |    2 +-
 internal/router/policy/resolver_test.go            |   63 +
 internal/router/policy/sidecar_router.go           |    6 +-
 .../router/policy/sidecar_router_effort_test.go    |   59 +
 internal/router/router.go                          |    4 +
 internal/routingpolicy/session_pin_escalation.go   |   35 +
 .../routingpolicy/session_pin_escalation_test.go   |   92 +
 internal/routingpolicy/session_route.go            |   10 +-
 internal/routingpolicy/stage1.go                   |   56 +
 internal/routingpolicy/stage1_test.go              |   60 +
 internal/server/server.go                          |    3 +
 internal/server/server_test.go                     |    1 +
 internal/sqlc/provider_accounts.sql.go             |  186 ++
 internal/sse/keepalive_test.go                     |   12 +
 internal/sse/prime.go                              |  228 ++
 internal/sse/prime_test.go                         |  169 ++
 internal/telemetry/turnrecord/queries.go           |   16 +
 internal/telemetry/turnrecord/repository.go        |   21 +
 .../output_cap_invariant_internal_test.go          |    5 +
 .../translate/session_affinity_coverage_test.go    |    1 +
 scripts/nuri-error-digest.sh                       |   59 +
 scripts/nuri-pay-test.mjs                          |  162 ++
 scripts/nuri-pay-test.test.mjs                     |   34 +
 scripts/nuri-release.sh                            |  121 ++
 scripts/nuri-session-forensics.sh                  |  323 +++
 scripts/nuri-sync-upstream.sh                      |  140 ++
 scripts/pre-commit                                 |    3 +
 scripts/scan_secrets.py                            |  207 ++
 scripts/test_chores_doc.py                         |   65 +
 scripts/test_nuri_probe.py                         |   32 +
 scripts/test_nuri_release.py                       |  312 +++
 scripts/test_nuri_upstream_sync.py                 |  196 ++
 scripts/test_scan_secrets.py                       |  181 ++
 sidecars/hmm/README.md                             |    2 +-
 sidecars/nuri-embedder/.gitignore                  |    4 +
 sidecars/nuri-embedder/Dockerfile                  |   24 +
 sidecars/nuri-embedder/README.md                   |   83 +
 sidecars/nuri-embedder/app.py                      |  104 +
 sidecars/nuri-embedder/benchmark.py                |  106 +
 sidecars/nuri-embedder/contract.py                 |   31 +
 sidecars/nuri-embedder/embedder.py                 |  208 ++
 sidecars/nuri-embedder/pyproject.toml              |   28 +
 sidecars/nuri-embedder/tests/test_embedder.py      |  144 ++
 sidecars/nuri-embedder/window.py                   |  124 ++
 sidecars/nuri-scorer/Dockerfile                    |   24 +
 sidecars/nuri-scorer/README.md                     |   42 +
 sidecars/nuri-scorer/app.py                        |  206 ++
 sidecars/nuri-scorer/artifacts.py                  |   79 +
 .../artifacts/v0.1.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.1.0/manifest.json     |  548 +++++
 .../artifacts/v0.2.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.2.0/manifest.json     |  564 +++++
 .../artifacts/v0.3.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.3.0/manifest.json     |  555 +++++
 sidecars/nuri-scorer/capability_table.py           |  275 +++
 sidecars/nuri-scorer/pyproject.toml                |   28 +
 sidecars/nuri-scorer/scorer.py                     |  786 +++++++
 sidecars/nuri-scorer/stage1.py                     |  157 ++
 sidecars/nuri-scorer/tests/test_continuous.py      |  306 +++
 sidecars/nuri-scorer/tests/test_deadline.py        |  113 +
 sidecars/nuri-scorer/tests/test_media_routing.py   |  131 ++
 sidecars/nuri-scorer/tests/test_refusal_only.py    |  229 ++
 sidecars/nuri-scorer/tests/test_routing_prefs.py   |  276 +++
 sidecars/nuri-scorer/tests/test_scorer.py          |  254 +++
 sidecars/nuri-scorer/tests/test_skill_ranking.py   |  353 ++++
 .../nuri-scorer/tests/test_training_artifact.py    |   32 +
 sidecars/nuri-scorer/training/README.md            |  158 ++
 sidecars/nuri-scorer/training/build_dataset.py     |  278 +++
 .../nuri-scorer/training/calibrate_live_pool.py    |   57 +
 sidecars/nuri-scorer/training/collect_labels.py    |  826 ++++++++
 sidecars/nuri-scorer/training/continuous.py        |  533 +++++
 sidecars/nuri-scorer/training/evaluate.py          |   53 +
 sidecars/nuri-scorer/training/harvest_sessions.py  | 1823 ++++++++++++++++
 sidecars/nuri-scorer/training/judge_label.py       |   43 +
 sidecars/nuri-scorer/training/pi_corpus.py         |  275 +++
 sidecars/nuri-scorer/training/promote.py           |   67 +
 sidecars/nuri-scorer/training/session_labels.py    |  833 ++++++++
 .../nuri-scorer/training/test_collect_labels.py    |   81 +
 .../nuri-scorer/training/test_harvest_sessions.py  |  210 ++
 .../nuri-scorer/training/test_session_labels.py    |   73 +
 sidecars/nuri-scorer/training/train_xgboost.py     |  166 ++
 387 files changed, 44183 insertions(+), 1568 deletions(-)
```
