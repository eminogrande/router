# 402 Router changelog

This file is the single source of release notes for the `paymentrequired` fork. Release sections are newest first; development rounds remain in build order below. Dates come from the branch's Git history. Measurements describe only the named run; they are not guarantees. Work that was still on an integration branch or in a worktree is marked as not merged.

## 402-v0.3.53 — 2026-12-31: Named unconfigured-provider diagnostic on router-key turns, capture-safe permanent-error telemetry, CodeFast sibling-account failover and Health served-by-provider attribution

Range: everything merged into `paymentrequired` since `402-v0.3.52` (`2588f8598`) up to trunk `9d32d7607` is PR #581 (merge `9f64b08cd`), PR #582 (merge `7ddd40f3c`), PR #580 (merge `813ee5235`), PR #586 (merge `af07034a6`), PR #579 (merge `87a4b9201`) and PR #585 (merge `9d32d7607`), plus this notes PR. Router-image-only change (Go binary and bundled UI): no stack file differs (see rollout notes). The open PR #560 is not part of this release. **This candidate has no live evidence**: it is untagged and undeployed, and `402-v0.3.52` is the release verified live.

- **Unconfigured provider named on router-key-authenticated turns (`#550`, `#582`):** a router-key-authenticated, non-forced request never enrolls its surface provider as a passthrough lane (`enrollPassthrough`, `internal/credentials/brokerage.go`), so a request for a model whose provider has no deployment key and no customer BYOK key was rejected at attempt build time as not translation-eligible (`providerAttemptCache.resolve`, `internal/proxy/cross_family_attempt.go`). That rejection is not `ErrAllCandidatesFailed`, so the `402-v0.3.50` `#96` diagnostic (`nameUnconfiguredProvider`) passed it through and the caller got the generic `Upstream call failed.` with `502`. Now `translationEligibilityError` is a typed error carrying the rejected provider (same message text), and `nameUnconfiguredEligibilityProvider` (`internal/proxy/unconfigured_provider.go`), applied only at the two attempt-build early returns (`messages_turn_dispatch.go`, `chat_turn_dispatch.go`), wraps it in the existing `unconfiguredProviderError` when the rejected provider is the decided provider and `unconfiguredProvidersForTurn` shows no configured binding for it (and for the decided model when it differs from the requested one). `TerminalErrorMessage` (`failure_message.go`) renders the named diagnostic for any `unconfiguredProviderError`: `<model> is served by <provider>, which has no credential configured on this router. Add a provider key or choose a model from a configured provider.` Preserved: the eligibility rejection stays the cause, so the error is still not `ErrAllCandidatesFailed`; `ClassifyDispatchError` leaves it unclassified, the handler status stays `502`, `capacityOrBusyClass` is never reached and no `capacity_exhausted` is produced. No provider is enrolled, no credential is widened, and the rescue walk, the translation allowlist and candidate selection are unchanged. A configured provider excluded by installation policy keeps the plain eligibility error and the generic message (`TestProxyMessages_RouterKeyAuthedConfiguredButExcludedProviderKeepsEligibilityError`). Pinned by `TestProxyMessages_RouterKeyAuthedUnconfiguredSurfaceProviderNamesProvider` (stream and non-stream) and `TestProxyChatCompletions_RouterKeyAuthedUnconfiguredSurfaceProviderNamesProvider`, both of which failed on `402-v0.3.52` with `Upstream call failed.` **UNVERIFIED:** a live router-key turn that hits the diagnostic.
- **Permanent-error telemetry follows the content-capture setting (`#507`, `#580`):** the `router.permanent_error` sink wrote the bounded upstream error body (`upstream.error_response`, `upstream.error_response_truncated`) regardless of the capture mode, although the event is emitted from the capture-off branch of `recordCallLog` (`internal/proxy/turn_logs.go`), so provider free text (which can echo customer text or a credential that pattern redaction does not match) reached telemetry with capture off and no redactor configured. The sink now follows the same discipline as the attempt log and the turn-complete logs (`#252`): `upstream.error_type` is emitted read from the body only when it matches `providers.KnownProviderErrorType` (`upstreamErrorTypeFromBody`) — omitted entirely when the body carries no allow-listed type, and `upstream.request_id` is omitted when no safe ID exists —; `upstream.error_response` and `upstream.error_response_truncated` are written only when content capture is enabled, through the configured redactor when one exists. With capture off the event keeps `upstream.error_class`, `request.size_bucket`, `upstream.error_body_format`, `upstream.error_body_bytes`, `upstream.error_body_capped`, `upstream.request_id` and `upstream.error_type` where present, and emits no raw upstream body; body-byte and cap, and type/request-id fields, are omitted when no buffered upstream response exists. Status handling, body recovery, routing, accounting, the error bodies returned to clients and the other log sinks are unchanged. Pinned by `TestPermanentErrorSinkKeepsTheUpstreamBodyOutOfTelemetryWithCaptureOff` (failed before the fix: a benign marker and a credential-shaped token appeared in `upstream.error_response`) and the capture-on controls `TestRecordCallLog_CaptureOffKeepsUpstreamErrorBodyOutOfPermanentErrorEvent`, `TestPermanentErrorDiagnostics_CaptureOnKeepsBoundedRedactedErrorResponse` and `TestPermanentErrorDiagnostics_CaptureOnWithoutRedactorKeepsErrorResponse`. **UNVERIFIED:** a live production excerpt of the event; no production access was performed.
- **Sibling CodeFast Unlimited account tried before the refused account's other protocol (`#568`, `#586`):** a `429` on one CodeFast Unlimited protocol binding (`codefast_unlimited_openai`) was followed within about a second by an attempt on the other protocol binding of the same deployment key (`codefast_unlimited_anthropic`), which draws on the same account rate budget that had just refused, and only then did the walk reach the independently funded second account. Production telemetry on the two-key deployment showed `codefast_unlimited_openai:429 -> codefast_unlimited_anthropic:429 -> codefast_unlimited_openai_2:200`; all six CodeFast `429` pairs in a 29-minute window on the single-key deployment had the same `openai:429 → anthropic:429` shape (12 refusals for 6 turns), and a per-key probe confirmed both protocol paths saturate together. The walk now defers a route on an account that already refused this turn's rate budget behind the first callable route on an account that has not refused (`refusedAccountWalk`, `internal/dispatch/account_budget.go`; the account fact is `providers.CodeFastUnlimitedAccount`, `internal/providers/codefast.go`), so the order becomes `openai:429 -> openai_2:200`. Nothing is dropped: the deferred route stays in the walk and is asked when every earlier route refuses, so an all-down turn still asks `openai, openai_2, anthropic, anthropic_2` in that order, and the refusal evidence, the capacity classification (pinned for a bare `429` and for an upstream typed `rate_limit_error`), the never-stop walk and the exact-once accounting are unchanged. The condition is narrow: an upstream `429` (a refusal the upstream answered, not a transport error), on a CodeFast Unlimited binding funded by the deployment credential; a route a customer or client key funds, a sole account, a sibling without a client or a cooling sibling, a refusal that carried a credential and every other provider, refusal and status keep the order they had. The decision rides a transport hook (`deferRefusedAccount`) that the fallback wires in `dispatchPlanned`, so `Executor.Run` is byte-identical to the base and the walk itself is unchanged; `docs/FAILOVER.md` gains the "Refused account budget (CodeFast Unlimited)" invariant. Each attempt still resolves its own binding and the funding guard still applies; `golden_credentials_test.go` and `export/` are untouched. Pinned by `TestCodeFastUnlimitedAccountRefusalPrefersTheSiblingAccount` (second account answers, the refused account's other protocol is never asked, each route keeps its own credential, one debit), `TestCodeFastUnlimitedAccountRefusalStillTriesTheDeferredProtocol`, `TestCodeFastUnlimitedSoleAccountKeepsTheBindingOrder`, `TestCodeFastUnlimitedUncallableSiblingKeepsTheBindingOrder` (`internal/proxy/codefast_unlimited_account_failover_integration_test.go`), the walk-level scope tests in `internal/dispatch/account_budget_internal_test.go` (`TestRunDefersTheRefusedAccountBehindAnIndependentAccount`, `TestRunKeepsTheBindingOrderWithoutAnIndependentAccount`, `TestRunDoesNotDeferForACustomerFundedAccount`, `TestRunDoesNotDeferAfterACredentialCarriedRefusal`, `TestRunDoesNotDeferForAnotherRefusal`) and `TestCodeFastUnlimitedAccountNamesTheSharedDeploymentKey`. **UNVERIFIED:** the new order in production; the telemetry above is evidence of the fault on `402-v0.3.52`, not of the fix.
- **Health shows which provider actually served user requests (`#412`, `#579`):** `GET /admin/v1/health` gains `outcomes.served_by_provider` (`sample_size`, `providers: [{provider, requests}]`) for the same 24 h `[from, to)` window as the other outcome counts, and the `/ui/health` page renders **Served by provider (24 h)** with the printed window, `sample_size`, per-provider counts and shares, unattributed answered requests, and configured providers with no served request in the window (labelled absence of evidence in this window, not unavailability). The attribution is independent PostgreSQL evidence: the new sqlc query `GetInferenceAttemptServedProviders` (`db/queries/model_router_inference_attempts.sql`, regenerating `internal/sqlc`) reads only the retained, installation-scoped `router.model_router_inference_attempts` store and attributes each answered user-facing request once, keyed by `(installation_id, request_id)`, to the provider of the served attempt with the lowest `attempt_index` across the request's main-inference operations — so a rescue counts against the provider that served it, not the first route tried, the policy-selected plan (`plan_provider`) or a configured provider; retries, several operations of one request and two installations sharing a `request_id` count once; ancillary operations never attribute a request; and the counts sum to `outcomes.user_requests.answered`. `turnrecord.ServedProvider` rides `ServingOutcomes` (`ServingOutcomeReader` is unchanged); the postgres adapter runs the query under the existing `dashboardQueryTimeout` (`8s`) beside the signature query; the page still issues the same two `GET`s. No new endpoint, auth surface, probe, monitoring loop, log line or provider call. Zero served traffic reads `No served user requests in this window`; a missing attribution or older payload reads `Unknown`, a failed outcome read `Evidence unavailable`, never a zero table. Docs: `docs/HEALTH_TAB.md` documents the scope, window and empty/unknown states; `docs/CONFIGURATION.md` corrects that only `/admin/v1/metrics/*` and `GET /admin/v1/subscription-pool` accept a router key and every other `/admin/v1/*` route, including `GET /admin/v1/health`, requires the admin cookie. Pinned by `TestInferenceAttemptServedProviderQueryAttributesEachAnsweredRequestOnce`, `TestInferenceAttemptServedProviderQuerySharesTheOutcomeSignatureWindow` (`internal/sqlc`), `TestServedProviderParamsUsesTheSameDefinitionsAsTheOutcomeSignatures` and `TestServedProvidersFromRows…` (`internal/postgres`), `TestHealthOverviewAttributesAnsweredUserRequestsToTheServingProvider`, `TestHealthOverviewServedByProviderIsEmptyNotUnknownOnZeroServedTraffic`, `TestHealthOverviewServedByProviderStandsOrFallsWithTheOutcomeRead` (`internal/api/admin`) and six `HealthOverview.test.tsx` cases. **UNVERIFIED:** the SQL ran only against the sqlc query tests, not a live PostgreSQL integration run; the deployed rendering and the query latency on the production attempts table (one extra aggregate per Health read, bounded by the 8 s dashboard budget) must be checked after rollout. **`#412` is not closed by this release:** difficulty tiers, per-model latency/error/rescue rates, refresh-report freshness, retrain/promotion outcomes, newly discovered or retired bindings, expandable model rows and a data-driven `anti_collapse_max_share` remain open.
- **Probe guard counts a peer as tool coverage only on an explicit `tools` declaration (`#583`, `#585`; offline guard, tests and docs only):** the #410/#511 guard (`confirmed_classes` in `deploy/nuri/auto-improve.sh`) still let a positive numeric `skills.tools` confirm `tools` on a peer that already carried a valid list, so `capabilities: [text]` + `skills.tools: 0.4` counted as tool coverage and could free the last tools route. Now only a `tools`-family token in `capabilities` confirms `tools`; `_positive_number` and `_measured_tool_skill` are removed, and nothing else in the guard changes: missing, malformed and unrecognized declarations still fail closed (unknown serves every class, confirms nothing as a peer). Before: last route `capabilities: [text, tools]` failing `503` with a text-only peer was `disabled` and `auto_disabled = True`; after: `last_route_classes` is `["tools"]`, `kept_last_route: ["tools"]`, pool file byte-identical through round 4; a peer declaring `[text, tools]` still frees the route. **No shipped catalog change:** `config/nuri-models.yaml` is byte-identical to `402-v0.3.52`, `sidecars/nuri-scorer` is untouched and the scorer keeps reading `skills.tools` (only the guard ignores it); no probe, pool, policy or serving change. Inherited tests were corrected to the intended contract (a `[text, image]` model is last for `["image", "text"]`, not `["image", "text", "tools"]`), and `deploy/nuri/README.md` (#410/#577/#583 subsection) and `docs/ISSUE_410_DIAGNOSTICS.md` state the rule and drop the exception and its reviewer workaround. Pinned by `test_explicit_tools_token_confirms_tools_coverage`, `test_numeric_tool_skill_never_confirms_tools_coverage`, `test_numeric_tool_skill_peer_cannot_stand_in_for_tools_coverage`, `test_text_only_peer_with_tool_score_cannot_free_the_last_tools_route`, `test_explicit_tools_peer_frees_the_last_tools_route` (`scripts/test_nuri_probe.py`; re-injecting the exception fails 8 subtests across 4 tests). Offline only; the nightly guard's behaviour on live pool data is **UNVERIFIED**.
- **Probe guard capability classes pinned (`#577`, `#581`; tests and docs only):** `scripts/test_nuri_probe.py` gains three tests pinning that no shipped pool field declares a probe capability class: `capability`, `tier` and `skills` are quality scores, the Go catalog records only negative facts (`ImageInputUnsupported`, `ToolUseLow`), and with every entry undeclared the nightly guard keeps every failing route (`test_shipped_pool_has_no_class_evidence_and_keeps_every_failing_route`, `test_non_last_image_peer_disables_while_the_last_image_route_stays`, `test_unverified_quality_fields_never_stand_in_for_a_class_declaration`). `deploy/nuri/auto-improve.sh` changes by comment lines only, and `deploy/nuri/README.md` gains "Nightly probe disablement and capability classes (#410, #577)" on the `capabilities` list a reviewed pool PR may add. No probe, policy, pool or serving change. The root `CHANGELOG.md` carries only #580's #507 entry and its cross-reference update; documentation only, no behavior.
- **Operator rollout notes (upgrading from `402-v0.3.52`):** every `core_paths` entry (`db/init`, `db/migrations`, `db/pubsub`, `deploy/nuri/docker-compose.prod.yml`, `sidecars/nuri-scorer`, `sidecars/nuri-embedder`) and `config/nuri-models.yaml` are byte-identical to `402-v0.3.52`: both the stack and the core fingerprint read the same on `402-v0.3.52` (`2588f8598`) and on trunk `9d32d7607` with the `build-release.sh` `git ls-tree` recipe (stack `536397015bc0…`, core `a20e09bc093e…`), and `deploy/nuri/release.py` is unchanged. `db/queries/model_router_inference_attempts.sql` (#579) is sqlc source compiled into the binary, not a stack path or a migration, and `deploy/nuri/auto-improve.sh` (#581, #585) is not a stack path either. The image therefore carries the **same core fingerprint**: `pool_only` holds, so the host timer applies this release on its own without `--accept-stack`, with no updater reinstall, `NEW_SETTINGS`, environment-file edit, migration, scorer rebuild or pool edit. Follow `deploy/nuri/README.md` ("Automatic releases from GitHub", "Failure and rollback"). After apply, `/v1/version` reports the tagged commit, `nuri-router-release:<sha>` is the running image, `current.json` records the new `sha`/`image`/`stack` with the **unchanged** `core`, and `nuri-router-release:rollback` is the `402-v0.3.52` image (`2588f8598`, stack `536397015bc0…`, core `a20e09bc093e…`).
  - **Rollback.** As for `402-v0.3.52`: this release's stack and core fingerprints equal `402-v0.3.52`'s, so after a rollback to `402-v0.3.52` the timer would apply `402-v0.3.53` again on its next run while it is the target. Leave the timer stopped after a rollback until the intended approved release is installed, or `402-v0.3.53` is no longer the target. The `402-v0.3.51` stack-change steps do not apply.
  - **Smoke after apply (read-only, no paid calls).** `/readyz` `200` and `/v1/version` = tagged commit on loopback and public HTTPS; the updater journal shows `Verified 402-v0.3.53 <sha>`. The named unconfigured-provider message is observable only on a router-key request for a model whose provider has no key on this router: do not remove a key to produce it. The telemetry difference is observable only on a permanent upstream error (a `router.permanent_error` event with, where present, `upstream.error_type` and `upstream.request_id` and, with capture off, no `upstream.error_response`): do not provoke one. Note these fields are optional — a body without an allow-listed type or no safe ID omits them, so a missing optional field is not a failed fix. The sibling-account order is observable only when a CodeFast Unlimited binding answers `429` under real load (an eligible, deployment-funded, non-customer/client-funded refusal) and a callable, non-cooling sibling account exists: the attempt log should then show `codefast_unlimited_openai:429` followed by `codefast_unlimited_openai_2` rather than `codefast_unlimited_anthropic:429`, and the router logs `Deferred a route on a refused account behind an independent account` once per deferral with `model`, `deferred_provider` and `preferred_provider`; a sole account, a cooling or clientless sibling, or any other refusal keeps the old order, and a turn with no `429` proves nothing either way, so no fault should be injected to produce one. For Health, read `/ui/health` with the admin cookie: **Served by provider (24 h)** must render with a window, a `sample_size` and per-provider counts whose sum equals `outcomes.user_requests.answered` on `GET /admin/v1/health`, not `Unknown` or `Evidence unavailable` on a serving host, and the page must load in its usual time (the extra attribution aggregate shares the `8s` dashboard budget). `GET /admin/v1/health` needs the admin cookie; a router key is refused by design and is not a fault.

## 402-v0.3.52 — 2026-12-31: Sanitized discovery codes and the wire-level capacity signal

Range: everything merged into `paymentrequired` since `402-v0.3.51` (`2bb6fe80b`) is PR #575 (merge `804b6c6b0`) and PR #573 (merge `04b3e3610`). Router-image-only change: no stack file differs (see rollout notes).

- **Allowlisted upstream code on a failed model listing (`#571`, `#575`):** when a provider's `GET …/models` answers `>= 400`, the lister reads at most `MaxModelListErrorBytes` (8 KiB) of the body, takes `error.code` / `error.type` / `error.details.error_code`, lowercases it and keeps it **only if on a closed allowlist** (`api_key_required`, `invalid_api_key`, `api_key_not_found`, `turnstile_required`, `forbidden`, `permission_error`, `authentication_error`, `not_found_error`, `no_active_package`, `package_not_active`, `insufficient_wallet_balance`, `insufficient_credits`, `insufficient_quota`, `model_not_included`, `model_access_denied`); anything else, including credential- or identifier-shaped values, is dropped and the body never leaves the provider client (`internal/providers/model_list_parse.go`; `openaicompat` and `anthropic` listers). `GET /internal/v1/model-discovery`, `cmd/model-discovery` findings, the report line and `scripts/nuri_model_lifecycle.py` carry `upstream_code` (omitted when empty). A `403` stays `failed` / `upstream_status`, never `unsupported`; a listing failure never enters the entitlement cooldown and never binds, retires or offers anything. PAYG pool isolation, `ForceModelOnly`, eligibility, the rescue walk and pricing are unchanged; `golden_credentials_test.go` is untouched. Pinned by the red-to-green tests listed in #575, including `TestEntitlementCooldown_IgnoresModelListingFailures`. `CHANGELOG.md` and `docs/CODEFAST-PI.md` correct the #527 Part 2 evidence: the `401 API_KEY_REQUIRED` probe proved only that the `/open-source-api/*` and `/claude-vertex-api/*` prefixes are fronted by auth; neither API publishes a `/models` endpoint, and the earlier `listed` result came from the public aggregate catalog. **UNVERIFIED:** the production `403` code for the two PAYG listings. It appears in the next scheduled discovery run's artifact after this release is deployed; until then its cause (package/balance versus a listing method the surface does not serve) is unknown. Reading `GET /internal/v1/model-discovery` by hand is not a passive read: it is authenticated and makes fresh provider list calls, so use the scheduled artifact instead.
- **Machine-readable capacity signal on every-route-refused turns (`#572` first slice, `#573`):** after the `402-v0.3.51` retry window is spent and every route refused, `internal/dispatch/exhaustion_outcome.go` classifies the terminal `ErrAllCandidatesFailed` and the existing `error.code` contract carries it on `/v1/messages`, `/v1/chat/completions` and `/v1/responses`: `capacity_exhausted` (callable routes exhausted before any answer output, at least one temporary-capacity failure, no evidence of possible upstream acceptance; `Retry-After: 10` when headers can still be set, otherwise `retry_after: 10` in the stream error) and `upstream_outcome_unknown` (an attempt may have been accepted upstream, or the stream failed after answer output committed; no retry delay and `x-should-retry: false` when headers can still be set). Permanent refusals (400/401/403/404) and pre-dispatch auth/policy/entitlement/request failures keep their own codes and 4xx; they are never masked. HTTP status is unchanged (`503` for exhausted, `200` then `event: error` for a committed stream) and the exhausted message stays "All models are busy right now — please retry in a moment." No config knob, queue, `proxy.Service` field or context key. Contract and client guidance: `docs/ENDPOINTS.md`, "Capacity signal". **UNVERIFIED:** durable client-side waiting on `capacity_exhausted` is not shipped in any client (Pi, Codex and Claude Code still retry blindly); only the router-side signal is in this release, verified by the #573 tests and a localhost mock-upstream run, not against production.
  - **Client-visible SSE compatibility (measured against the merged goldens and `internal/proxy/fallback.go`, `capacity_signal.go`, `internal/ingress/dispatch_error.go`).** Ambiguous failures change code and copy: the old `upstream_error` code, "upstream stream ended before a terminal event" and provider-specific text such as "Anthropic cut the stream." become `upstream_outcome_unknown` with the generic reconciliation message "An upstream stopped responding after this turn was sent, so its outcome is unknown. Check whether the work completed before sending it again." This includes a missing terminal event after partial output, not only a mid-stream reset. Ambiguous frames carry no retry delay; only the safe capacity class carries the bounded hint (`Retry-After: 10` / `retry_after: 10`). Certain OpenAI Chat error frames change `type` from `server_error` to `api_error`: the frames that previously came from the literal `fallbackBody` (`{"error":{"message":"","type":"server_error","code":"upstream_error"}}`) now go through `openAIErrorFrameBody` / `errorFrameType`, which returns `api_error` for a non-client error (`openai_chat_stream_cut_after_content_chunk`, `openai_chat_stream_native_cut_after_content`, `openai_chat_http_stream_openai_native_cut_after_content`). Clients that branch on `error.type` or `error.code`, or that display `error.message` verbatim, see these three differences; a client that only retries on 5xx and ignores the code is unaffected.
  - **Golden scope.** 25 golden files change between `402-v0.3.51` and this release; the changed keys are only `message`, `code`, `kind`, `type`, `no_client_retry`, `retry_after` and 11 added `Retry-After: 10` headers. `golden_credentials_test.go` and `export/` are untouched, and no debit, pin or telemetry record in the goldens changed. The range also touches `internal/dispatch/rescue_chain.go` and `internal/translate/responses.go`, two files that `402-v0.3.51` (#564) changed.
- **Operator rollout notes (upgrading from `402-v0.3.51`):** every `core_paths` entry (`db/init`, `db/migrations`, `db/pubsub`, `deploy/nuri/docker-compose.prod.yml`, `sidecars/nuri-scorer`, `sidecars/nuri-embedder`) and `config/nuri-models.yaml` are byte-identical to `402-v0.3.51`, so the image carries the **same core fingerprint** (`build-release.sh`) and `deploy/nuri/release.py` is unchanged: no updater reinstall, no `NEW_SETTINGS`, no environment-file edit, no migration, no scorer rebuild and no pool edit. The host timer applies this release on its own without `--accept-stack` (`pool_only` in `release.py`); check the journal for `Verified 402-v0.3.52 <sha>`. For a manual path, pause the timer, run the installed updater read-only, then `--apply` and resume, per `deploy/nuri/README.md` ("Automatic releases from GitHub", "Failure and rollback"). After apply, `/v1/version` reports the tagged commit, `nuri-router-release:<sha>` is the running image, `current.json` records the new `sha`/`image`/`stack` with the **unchanged** `core`, and `nuri-router-release:rollback` is the `402-v0.3.51` image (`2bb6fe80b`, stack `536397015bc0…`, core `a20e09bc093e…`).
  - **Rollback.** Follow `deploy/nuri/README.md` ("Failure and rollback"), the reviewed general procedure; the `402-v0.3.51` stack-change steps do not apply here. This release's full stack and core fingerprints equal `402-v0.3.51`'s, so after rolling back to `402-v0.3.51` the timer would apply `402-v0.3.52` again on its next run while it is the target: leave the timer stopped after a rollback until the intended approved release is installed, or `402-v0.3.52` is no longer the target.
  - **Smoke after apply (read-only, no paid calls).** `/readyz` `200` and `/v1/version` = tagged commit on loopback and public HTTPS. The capacity codes are observable only on an every-route-refused turn; do not inject a fault to produce one. For the PAYG `403`, read the next scheduled discovery artifact; do not hand-call the authenticated endpoint.

## 402-v0.3.51 — 2026-12-31: Short-outage stream keepalives and bounded Auto retry

Range: the only change merged into `paymentrequired` since `402-v0.3.50` (`d575f5558`) is PR #564 (`t3/548-hold-recoverable-turns-keepalive`, approved head `986d4efb8`, merge `ab8376d9d`). PR #573 (machine-readable capacity signal) is gated separately and is not part of this release.

- **Keepalive-held Auto turns wait out short outages (`#548`, `#564`):** a streaming Auto turn on `/v1/chat/completions`, `/v1/messages` or `/v1/responses` whose every route refused transiently (`429`, `5xx`, network, header-timeout, idle-stall and slow-throughput failures) now keeps the client connection open with SSE pings and retries the walk for up to `ROUTER_AUTO_RETRY_BUDGET_SECONDS` (default `300`; `DefaultKeepaliveAutoRetryBudget` in `internal/dispatch/auto_retry_window.go`) instead of answering `503` after the previous fixed `60s`. The long budget applies only while pings are guaranteed or already active: the `PrimeWriter` is armed with `ROUTER_SSE_PRIME_DELAY_MS` and a positive `ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS`, or the `KeepaliveWriter` has already written an SSE record (`Armed`, `Pinging`; `internal/sse/keepalive.go`, `internal/sse/prime.go`, `internal/proxy/rescue_ports.go`). A silent turn — non-streaming, streaming with keepalives disabled, or streaming with neither a prime nor an emitted prelude — keeps the `60s` `DefaultAutoRetryBudget` cap whatever the setting says (`SilentAutoRetryBudget`). Non-positive or invalid values fall back to the default; the setting is read in `cmd/router/main.go` and declared in the release Compose file (`docs/CONFIGURATION.md`).
- **Boundary attempt and subscription throttling:** a backoff sleep that spends the last of the budget still earns its final attempt instead of ending the turn untried (`TestAutoRetryWaitGrantsTheAttemptAtTheBudgetBoundary`), a sleep that does not advance the clock stops the retry, and `credentials.ErrSubscriptionPoolThrottled` is now a transient Auto failure that waits, while other subscription-pool refusals still fail immediately (`recoverableSubscriptionPoolFailure`, `internal/dispatch/auto_recovery.go`; `TestAutoWalkRetriesThrottledSeatsButNoOtherSubscriptionPoolRefusal`). The backoff (`1s` to `10s`), `Retry-After` clamping, zero debits on expiry, the stop on visible answer commit or caller cancellation, and the immediate refusal of permanent errors, explicit models and user-forced requests from `402-v0.3.49` are unchanged.
- **`/v1/responses` streams get the same keepalives as Chat and Messages:** streaming Responses turns install the `KeepaliveWriter` (`OpenAIPingFrame`) and the stream prime like the other two surfaces, and close both when the turn ends (`internal/proxy/chat_responses_prelude.go`, `internal/proxy/chat_turn_dispatch.go`, `internal/proxy/stream_prime.go`). A primed Responses stream that exhausts its budget finalizes exactly once with `response.created` followed by `response.failed` (`FinalizeError`, `internal/translate/responses_failure_finalize.go`; `TestResponsesWriter_FinalizeErrorOnCommittedStreamEmitsCreatedThenFailedOnce`), so a client that already received pings never sees a bare disconnect. Pinned by `TestProxyAutoResponsesMarkerlessMultibindingPrimesKeepaliveBeforeAnswer` and `TestProxyAutoResponsesPrimedExhaustionFinalizesCreatedFailedOnce`; the `#548` integration tests run on fake clocks.
- **Not in this release:** issue `#548` stays open. A request that fails before dispatch (no inference target authorized, policy-sidecar error) still answers `503` before stream priming, and `AuthoritativePerTurn`, `CallerModelPassthrough` and subscription-only routes still do not wait. PR #573 is the separately gated follow-up.
- **Operator rollout notes (upgrading from `402-v0.3.50`):**
  - `deploy/nuri/docker-compose.prod.yml` changed (one new `ROUTER_AUTO_RETRY_BUDGET_SECONDS: ${ROUTER_AUTO_RETRY_BUDGET_SECONDS:-}` line for `server`) and it is a `core_paths` entry in `deploy/nuri/build-release.sh`, so the core fingerprint moves: this is not a pool-only release and the host timer refuses it without operator stack acceptance.
  - `deploy/nuri/release.py` changed (`ROUTER_AUTO_RETRY_BUDGET_SECONDS` added to `NEW_SETTINGS`). The host runs its installed copy of the updater, so install this release's updater first: `git show <sha>:deploy/nuri/release.py > /usr/local/libexec/nuri-router-release.py`, after backing up the installed copy and running it read-only (`python3 -I /usr/local/libexec/nuri-router-release.py`) per `deploy/nuri/README.md`. With the `402-v0.3.50` updater still installed, `check_settings` refuses this release with `unexpected new settings` because the release Compose file declares a setting the running container does not carry.
  - `ROUTER_AUTO_RETRY_BUDGET_SECONDS` is declared with an empty default and the router reads an empty value as the built-in `300`; the live `402-v0.3.50` container lacks the name, which `check_settings` accepts as a new setting, so no environment-file edit and no manual `server` recreate are needed before `--apply` (unlike `CODEFAST_API_KEY_2` in `402-v0.3.50`). To shorten or lengthen the hold, set the value in `NURI_ENV_FILE` before `--apply`; a later change to it requires the key-rotation recreate in `deploy/nuri/README.md`.
  - Apply: pause the timer (`systemctl stop nuri-router-release.timer`, wait for `nuri-router-release.service` to report `inactive`, reconcile any `pending.json`), run `python3 -I /usr/local/libexec/nuri-router-release.py --apply --accept-stack` (replaces only `server`), confirm `Verified 402-v0.3.51 <sha>`, then start the timer. `sidecars/nuri-scorer/`, `sidecars/nuri-embedder/`, `db/migrations/`, `config/nuri-models.yaml` and the payment-edge code are unchanged in this range: no scorer rebuild, no migration and no pool edit.
  - **Image identity to check after `--apply`.** The running container must be `nuri-router-release:<sha>` with `<sha>` equal to the release commit recorded in `/var/lib/nuri-router-release/current.json` and to `/v1/version` on `127.0.0.1:8080` and `https://auto.paymentrequired.com`; `nuri-router-release:rollback` must then be the `402-v0.3.50` image (`d575f5558`). `docker inspect` of the running `server` must show `ROUTER_AUTO_RETRY_BUDGET_SECONDS` present (empty unless set).
  - **Rollback.** The updater restores the previous image only inside a failing `--apply`; after `Verified` nothing persists for a later rollback, so a rollback is by hand. Stop the timer (`systemctl stop nuri-router-release.timer`, wait for `nuri-router-release.service` to report `inactive`) and keep it stopped through every step below; reconcile any `/var/lib/nuri-router-release/pending.json` first. (1) **Environment.** The `402-v0.3.51` stack Compose file renders `ROUTER_AUTO_RETRY_BUDGET_SECONDS` from `NURI_ENV_FILE` whatever image runs, and `check_settings` refuses while a live `server` value differs from the rendered one (`deploy/nuri/release.py`). If it was set to a nonempty value for this release, restore the pre-rollout copy of `NURI_ENV_FILE` or remove that line now; an unset line needs no edit. (2) **Recreate `server` on the rollback image** with the verified stdin override from "Rotate or remove a deployment provider key" in `deploy/nuri/README.md`, pointed at the `402-v0.3.51` stack directory the updater materialized (`-f /var/lib/nuri-router-release/stack/<0.3.51 sha>/deploy/nuri/docker-compose.prod.yml -f -`, `image: nuri-router-release:rollback`, `--no-build --no-deps --pull never --force-recreate server`, never `--build`). (3) **Verify, then rewrite `current.json` atomically in one write with all five fields from the inspected rollback image.** Confirm `/v1/version` reports `d575f5558` on `127.0.0.1:8080` and public HTTPS and `/readyz` answers `200`; then read the running image with `docker inspect` and take `tag`, `sha` from the approved `402-v0.3.50` release and `image`, `stack`, `core` from the image's own `Id`, `io.nuri.router.stack` and `io.nuri.router.stack.core` labels (both labels are emitted by `402-v0.3.50`'s `deploy/nuri/build-release.sh`; confirm them with `docker image inspect nuri-router-release:rollback --format '{{.Id}} {{index .Config.Labels "io.nuri.router.stack"}} {{index .Config.Labels "io.nuri.router.stack.core"}}'`). `sync` reads `previous['stack']` and `previous.get('core')`, so a state with only `tag`, `sha` and `image` is incomplete, and no field may be invented. (4) **Timer stays stopped until the approved target is applied deliberately.** With the `402-v0.3.50` `stack` and `core` in `current.json`, a timer run against the still-latest `402-v0.3.51` is refused with `stack change requires operator review; rerun with --accept-stack`, because the timer passes `--apply` only and the core fingerprints differ (`test_compose_migration_or_sidecar_change_still_needs_acceptance`); the version comparison alone re-applies nothing. When the separately approved target is to go live, verify `current.json` against the running image first, then apply it through the documented manual stack-change path (`--apply --accept-stack` by hand, `deploy/nuri/README.md` "For a planned stack migration"), and start the timer only after `Verified <tag> <sha>`. No database change is undone or needed: there are no migrations in this range.
  - **Post-release evidence (health and stream).** Health: `/readyz` answers `200` and `/v1/version` reports the release commit on loopback and public HTTPS, and the updater journal shows `Verified 402-v0.3.51 <sha>`. Stream: the router logs `Auto route walk exhausted after a transient upstream failure; walking every route again` (`internal/dispatch/auto_recovery.go`) once per retry round with `failed_model`, `failed_provider`, `upstream_status` and `retry_after_seconds` attributes and never a key. The retry window is `60s` for a silent turn and `ROUTER_AUTO_RETRY_BUDGET_SECONDS` (`300` by default) for a keepalive-held stream; a wait that spends the last of the window still earns one final attempt, backoff sleeps are capped at `10s`, and the in-flight provider attempt and total wall time are not bounded by either number. Expected: a streaming Auto client held through a transient outage receives ping frames (`: keepalive`, `event: ping`) before its answer bytes or before a single terminal failure — from the prime, or from a Responses prelude that arms the keepalive writer without priming — and a Responses stream that exhausts its budget ends with one `response.failed` after `response.created`. Silent turns (non-streaming, keepalives disabled, or no prime and no prelude) may also log several retry rounds within `60s`; the fault is a silent turn held for the long budget, that is, a retry window past `60s` plus the final attempt. Live outage recovery was not exercised for this release; the behaviour is verified by the fake-clock tests named above and is **UNVERIFIED** in production until such a turn is observed.

## 402-v0.3.50 — 2026-12-31: Second authorized gateway, CodeFast PAYG bases, entitlement cooldown and upstream sync

- **Second authorized gateway for the same Auto model (`#114`, `#563`):** a second custom gateway serving the same Auto model was filtered out before the rescue walk when the first gateway failed, because `gatewaySiblingAllowed` (`internal/proxy/sibling_failover.go`) only accepted a sibling whose provider was already in `gatewayProvidersForRequest`. It now also accepts a sibling whose provider is a custom binding for the sibling's model (`customBindingsForRequest`). Each attempt still resolves its own key, base URL and wire alias, so no credential is widened across surfaces or installations; deployment credentials and unrelated direct providers stay out, and a sibling without an alias for the model is never called (`internal/proxy/second_authorized_gateway_test.go`). `golden_credentials_test.go` is byte-identical.
- **CodeFast PAYG routes on published per-API bases (`#527` Part 2, `#562`):** `codefast_payg_openai` moves from `https://api.codefast.app/v1` to `https://api.codefast.app/open-source-api/v1` and `codefast_payg_anthropic` from `https://api.codefast.app` to `https://api.codefast.app/claude-vertex-api` (`internal/providers/codefast.go`). The base URL selects the API family, not the billing pool: unauthenticated probes on 2026-12-31 answered `401` (routed) on the two new bases and `200` on `/v1/models` as the aggregate catalog, so the retired URLs were never published per-API endpoints. `ValidateCodeFastBaseURL` keeps its exact-path pin and now rejects both retired URLs (`TestCodeFastPAYGBaseURLsArePublishedPerAPIBases` in `cmd/router/codefast_provider_test.go`). PAYG stays `ForceModelOnly` + `EndpointPlanMetered` on `CODEFAST_API_KEY`; Unlimited routes, the free-chat sponsorship gate, Auto billing, the rescue walk and catalog pricing are unchanged, and `golden_credentials_test.go` and `export/` are byte-untouched (`docs/CODEFAST-PI.md`). **UNVERIFIED:** live authenticated PAYG requests and production entitlement; the probes prove routing only.
- **Both CodeFast Unlimited routes on the second account (`#527` Part 1, `#537` in `402-v0.3.49`; verification and rollback):** `codefast_unlimited_openai_2` (`/core/packages/unlimited/v1`) and `codefast_unlimited_anthropic_2` (`/core/packages/unlimited`) read `CODEFAST_API_KEY_2` and are appended after every pre-existing binding of each included model (`withCodeFastUnlimitedSiblingBindings`, `internal/router/catalog/codefast_models.go`). They are inert and BYOK-only when the variable is unset (`docker compose config` was checked with it unset, empty and set). Live entitlement for the stored second key was confirmed on 2026-12-31 00:19Z by a `POST /core/packages/unlimited/v1/chat/completions` probe answering `200`; that proves the OpenAI-shaped route, while the Anthropic-shaped sibling route has **no recorded live probe** and is verified only by its shared key and pinned URL in the catalog.
- **Per-binding cooldown for entitlement 403 refusals (`#358`, `#546`):** `providers.IsUpstreamEntitlementBlocked` (`internal/providers/entitlement_blocked.go`) classifies package and credit refusals (`PACKAGE_NOT_ACTIVE`, `NO_ACTIVE_PACKAGE`, `INSUFFICIENT_WALLET_BALANCE`, `OUT_OF_CREDITS`, `CREDIT_BALANCE_TOO_LOW`, `insufficient_quota`, `payg_excluded` and their phrases) while excluding `402`/`401`/`429`/`5xx`, `MODEL_NOT_INCLUDED`, `MODEL_ACCESS_DENIED`, `API_KEY_NOT_FOUND`, `invalid_api_key`, OAuth tenant restrictions and generic 403s. `dispatch.EntitlementCooldown` (`DefaultEntitlementCooldown = 5 * time.Minute`, `internal/dispatch/entitlement_cooldown.go`) keys the cooldown by `(provider, source, credHash)` across deployment, BYOK, client, OAuth and managed subscription identities. The never-stop rescue walk is preserved: cooling providers are withheld from primary selection and reordered after uncooled bindings only while uncooled eligible routes remain, and are readmitted immediately on an empty pool or a sole-route scenario (`turnloop.go`, `fallback.go`, `sibling_failover.go`, `credit_rescue.go`, `auto_remaining.go`, `bindings_for_dispatch.go`). Logs name the provider only, never the key or hash. `golden_credentials_test.go` is byte-identical.
- **Included subscription arms kept on exact cost ties (`#535`, `#544`):** Go now ships `EndpointPlanForBinding` as `endpoint_plan` (`included_subscription` / `metered` / `unknown`) on every `policy.Candidate` (`internal/router/policy/resolver.go`) and on the V1 route wire candidate (`internal/policyclient/route_candidate.go`). `sidecars/nuri-scorer/scorer.py` refuses its same-model equal-cost swap when the chosen arm is an included subscription and the configured peer is not, so a CodeFast Unlimited binding at the same price as a metered gateway peer stays selected. Forced and preferred choices are unchanged, and an older Go build without the field keeps the previous behavior.
- **Transient deployment-provider recovery (`#549`, `#555`):** `ROUTER_TRANSIENT_RATE_LIMIT` defaults to `true`, so a rescued upstream 429 cools the model for `ROUTER_RATE_LIMIT_COOLDOWN_SECONDS` (45) instead of the lifetime session strike (`false` restores the legacy behavior). The dispatch engine's gateway negative cache (`GatewayLacksModel`) expires after 5 minutes and is cleared by the next healthy answer (`internal/proxy/gateway_unserved_models.go`), and the overload breaker's recovery base drops from 30 s to 10 s with the 10-minute cap and probe discipline unchanged (`internal/router/breaker/thresholds.go`). Startup-only facts (deployment keys and catalog model maps) are documented in `deploy/nuri/README.md`, "Transient provider availability".
- **Unconfigured provider named instead of all-models-busy (`#96`, `#542`):** a request for a catalog model whose providers have no deployment credential keeps HTTP 503 and the `ErrAllCandidatesFailed` class but now reads `<model> is served by <providers>, which have no credential configured on this router. Add a provider key or choose a model from a configured provider.` (`internal/proxy/unconfigured_provider.go`), using the same `catalog.EnumerateBindingsForTurn` enumeration that decides dispatch so a keyed binding still reads as busy.
- **Model lifecycle publisher veto (`#551`, `#554`; `#557`, `#561`; `#558`, `#566`; `#364`, `#553`):** `scripts/nuri_model_lifecycle.py` now applies the publisher veto to the cross-provider exact-endpoint path, folds only reviewed `PUBLISHER_ALIASES` (`minimax`/`minimaxai`, `z-ai`/`zai-org`, `xiaomi`/`xiaomimimo`) and only where an exact endpoint already proves the offer, and routes the known-binding candidate and the fold branch in `plan()` through the same gate, so an offer whose publisher conflicts with the catalog model is kept separate for review instead of being folded onto the mismatched model while the run notes say otherwise. The lifecycle workflow runs the architecture ratchet before opening a pull request (`.github/workflows/nuri-model-lifecycle.yml`).
- **Daily canary and daily test (`#79`, `#567`; `#87`, `#556`; `#410`, `#559`):** the canary's `NURI_ROUTE_P95_LIMIT_MS` ceiling moves from 300 ms to 2000 ms because it bounded a public-endpoint round trip (observed 377–712 ms on runs whose other gates passed) rather than the 50 ms in-process route budget, and the seven `refusal_only` rows are excluded from the probe set and reported as `skipped_refusal_only` instead of being forced by name. The daily live-router test moves into `scripts/nuri_daily_test.py`: it picks any working operator token, marks `401/402/403/404/502/503/504` and network failures as `skipped_unavailable` while a reachable empty `200` or `400/429/500` stays a failure, and writes `report.json` and `summary.md` even on setup failure. The `auto-improve.sh` probe counts only provider or transport failures (`http 0`, `5xx`, `200` without a usable answer) in `fail_streak`; router-side `400/404` and plan `429` leave both streaks unchanged and are surfaced as `rejected` / `rate_limited`, with the `402` abort, all-failed guard and last-route-per-class guard preserved.
- **Training and test stabilization (`#87`, `#543`; `#545`, `#552`):** the weekly session judge (`sidecars/nuri-scorer/training/session_labels.py`) skips an unavailable judge provider for the rest of a run, adds `--judge-models` and `--min-valid-judges` (default 3), computes the median only at quorum and records `unavailable_judges` as model IDs only; no score is fabricated and an invalid-format score does not blacklist a judge. Four `internal/policyclient` retry tests use an `atomic.Int32` attempt counter so `go test -race` passes.
- **Upstream sync through `5ded59f02` (`#565`, `#569`):** seven upstream commits merge with three keep-both conflicts (`internal/api/openai/models.go`, `internal/server/services.go`, `internal/translate/chat_tool_call_id_clamp.go`). Upstream's `TestReadOnlyHistoryPassesDoNotCopyTheHistory` would have failed on the fork's `decodedPrompt`; it is now a zero-copy byte scanner with the same JSON token state machine, pinned by a differential test, so golden numbers are unchanged. Incoming: per-turn opt-in for marked compact route models (`af26538b0`), single-pass Codex system-role rewriting, classifier-attribution skipping, packed-double cached embeddings, no-copy history reads, a Codex model-catalog `ETag`, and the nightly cassette refresh. Credential funding, the rescue walk, routing eligibility and billing accounting are untouched.
- **Operator rollout notes (upgrading from `402-v0.3.49`):**
  - `sidecars/nuri-scorer/` changed (`scorer.py`, `training/session_labels.py`), moving the core fingerprint (`core_paths` in `deploy/nuri/build-release.sh`), so this is not a pool-only release: the host timer refuses it without operator stack acceptance. Pause the timer, run the installed updater once by hand with `--apply --accept-stack` (it replaces only `server`), then **build and recreate only `nuri-scorer` from the activated release stack** so the equal-cost included-arm guard from `#544` is active:
    ```sh
    docker compose -p nuri-router --env-file <NURI_ENV_FILE> \
      -f /var/lib/nuri-router-release/stack/<sha>/deploy/nuri/docker-compose.prod.yml \
      up -d --build --no-deps nuri-scorer
    ```
    The `--no-build` command in `deploy/nuri/README.md` ("One-time migration", step 4) restarts the scorer image already on the host and leaves the new guard inactive; the whole-stack `--build` example is for a clean first install and must not be used here. The `nuri-scorer` service builds from `sidecars/nuri-scorer/` in the release stack directory, so the `--build` flag reads the released source, not the host checkout. `nuri-embedder` is unchanged and is not recreated.
  - `deploy/nuri/docker-compose.prod.yml`, `deploy/nuri/release.py`, `db/migrations/` and `config/nuri-models.yaml` are unchanged since `402-v0.3.49`, so no updater reinstall, no new `NEW_SETTINGS` and no pool edit are needed; the `402-v0.3.49` updater already declares `CODEFAST_API_KEY_2`.
  - **Second CodeFast Unlimited account (`CODEFAST_API_KEY_2`), two operator situations.** `check_settings` in `deploy/nuri/release.py` refuses the release when any live `server` setting differs from what the release Compose file renders from the environment file, and `402-v0.3.49` already injects `CODEFAST_API_KEY_2` into `server`, including when its value is empty:
    - **Key already configured and live on `402-v0.3.49`:** nothing to do before `--apply`. The value in the environment file matches the running container, `check_settings` agrees, and the recreated `server` keeps the key.
    - **Key newly configured on a `402-v0.3.49` host:** adding `CODEFAST_API_KEY_2=<key>` to the environment file first makes `check_settings` compare the new value with the running empty one and refuse with `running settings differ from the release: CODEFAST_API_KEY_2`. Follow "Rotate or remove a deployment provider key" in `deploy/nuri/README.md` **before** `--apply`: pause the timer, add the line, and recreate only `server` from the release image it already runs (`up -d --no-build --no-deps --pull never --force-recreate server`, never `--build`), confirm it came up, then run `--apply --accept-stack`. The key must belong to an account with an active Unlimited package, verified through the account's mode and package in the CodeFast console, not because a base URL answered (`docs/CODEFAST-PI.md`, "Entitlement and quarantine"). A key without an active package is a dead route on every Unlimited turn that, since `#546`, enters a 5-minute cooldown per refusal rather than being hidden.
  - **Verifying the sibling routes after `--apply`.** A model ID does not pin an account: forcing a model returns its primary binding (`internal/proxy/force_model.go`, `m.Providers[0].Provider`), so a `200` on `glm-5.4` proves nothing about the second account, and rescue may answer from any route. Verify from the serving evidence instead:
    - **Telemetry (required):** the router logs one `Upstream attempt <outcome>` line per attempt with `provider` and `model` attributes (`internal/proxy/attempt_trace.go`). Under normal serving the siblings are appended after every pre-existing binding of each included model (`withCodeFastUnlimitedSiblingBindings`), so they are reached when the primary binding is cooling (429 cooldown from `#555`, entitlement cooldown from `#546`) or when the primary account's quota is exhausted. A line with `provider=codefast_unlimited_openai_2` and a served outcome is the only proof that the OpenAI-shaped sibling served; a `200` answered by `codefast_unlimited_openai` is the primary route and does not count. Every response also carries `x-router-provider` (`internal/requestcontext/headers.go`); on a rescue or fallback turn a different provider in that header means a fallback answered, not the sibling.
    - **Subscription-only check:** both siblings stay in the `unlimited` pool (`EndpointPlanForBinding` returns `included_subscription` for them, `internal/router/catalog/endpoint_plan.go`) while PAYG stays `ForceModelOnly` on `CODEFAST_API_KEY`, so a turn served by a `_2` binding is billed against the included Unlimited package and must produce no PAYG debit on `CODEFAST_API_KEY`; any metered debit on a turn whose attempt log names a `_2` binding is a fault.
    - **What counts as verified in this release:** `codefast_unlimited_openai_2` (`/core/packages/unlimited/v1`) has one recorded live probe (2026-12-31 00:19Z, `200` for `glm-5.4` with the stored second key) and is the route to confirm from telemetry after rollout. `codefast_unlimited_anthropic_2` (`/core/packages/unlimited`) has **no recorded live probe**; this release verifies it only by discovery: the binding is present in the released catalog (`internal/router/catalog/codefast_models.go`, `cmd/router/provider_registration.go`) and shares the key and the Unlimited pool. Confirming it served requires an Anthropic-shaped (`/v1/messages`) turn whose attempt log names `codefast_unlimited_anthropic_2`; until then it is **UNVERIFIED**.
  - **Rollback.** The updater keeps its environment snapshot only in memory for an activation that fails inside `--apply`; after `Verified <tag> <sha>` nothing persists for a later rollback, and `nuri-router-release:rollback` is only the previous `server` image tag (`deploy/nuri/release.py`). A later rollback therefore restores each part by hand, with the timer stopped: (1) `server`: the stack file names the absent local build image, so pin the rollback image with the stdin override from "Rotate or remove a deployment provider key" (`printf 'services:\n  server:\n    image: %s\n' nuri-router-release:rollback | docker compose -p nuri-router --env-file <NURI_ENV_FILE> -f <stack>/deploy/nuri/docker-compose.prod.yml -f - up -d --no-build --no-deps --pull never --force-recreate server`, never `--build`), then reconcile `current.json` in `/var/lib/nuri-router-release` to the image actually running so the next timer run does not re-apply `402-v0.3.50`; (2) **configuration:** the `402-v0.3.49` Compose file is byte-identical to this release's, so only the environment file matters: restore the pre-rollout copy of `NURI_ENV_FILE` taken before `--apply` (remove the `CODEFAST_API_KEY_2` line if it was added; the key rolls back by removing the line and recreating `server`, after which both siblings are inert BYOK-only routes and primary binding indices are unchanged); (3) **scorer (separate from the server rollback):** `nuri-scorer:v0.2.0` is a locally built tag, so `up -d --no-build nuri-scorer` does not restore the previous scorer. Rebuild it from the rollback release's stack directory with the `--build --no-deps nuri-scorer` command above pointed at the `402-v0.3.49` stack (`/var/lib/nuri-router-release/stack/<v0.3.49 sha>/...`) so `scorer.py` and `training/session_labels.py` return together with the `server` image; a `402-v0.3.49` server with a `402-v0.3.50` scorer is a mismatch and vice versa. No database change is undone or needed: there are no migrations in this release.
  - `ROUTER_TRANSIENT_RATE_LIMIT` is read by the router (`cmd/router/main.go`, `transientRateLimitFromEnv`, default `true`) but **not declared in the release Compose file**, so setting it in `NURI_ENV_FILE` does not pass it into the container, and release-managed Compose provides no supported override for it. This release therefore runs with transient 429 cooling on; restoring lifetime session strikes would need a Compose change in a release, not an environment edit. It is not in `NEW_SETTINGS`, so a line in the environment file is ignored by `check_settings` and harmless.

## 402-v0.3.49 — 2026-12-31: Second CodeFast key, Auto transient retries, and payment-edge resilience

- **Second CodeFast Unlimited credential (`CODEFAST_API_KEY_2`):** optional env var (`#527`, `#537`) adding `codefast_unlimited_openai_2` and `codefast_unlimited_anthropic_2` sibling bindings appended after all pre-existing bindings of each included model (`withCodeFastUnlimitedSiblingBindings` in `internal/router/catalog/codefast_models.go`) for concurrent Unlimited capacity. Inert (BYOK-only, not deployment-keyed) when unset; primary binding indices and PAYG config are unchanged (`cmd/router/provider_registration.go`, `internal/providers/codefast.go`); declared in `deploy/nuri/docker-compose.prod.yml` (`${CODEFAST_API_KEY_2:-}`) and `deploy/nuri/release.py` `NEW_SETTINGS`.
- **Auto 60s transient exhaustion retry (`#341`, `#541`):** Chat (`/v1/chat/completions`), Messages (`/v1/messages`), and Responses (`/v1/responses`) Auto requests retry transient route exhaustion (`429`, `5xx`, and network/stall/header-timeout failures) across a `60s` retry window (`AutoRetryBudget`, starting after the first route walk exhausts; not a request deadline, so a later dispatch started inside the window may continue past it without being canceled) with bounded exponential backoff (`1s` to `10s`) and `Retry-After` clamping, emit SSE keepalives on streaming Chat and Messages turns while sleeping, abort immediately on visible answer commit or caller cancellation, keep permanent refusals (and non-Auto or user-forced requests) immediate without waiting, and charge zero debits on expiry.
- **Payment edge transient-outage resilience (`#310`, `#539`):** short-lived `verifiedKeyCache` (`30s` TTL, `4096` entries, `tokenHash`-keyed in `internal/paymentedge/verified_keys.go`) keeps previously verified `nuri_sk_*` keys serving during brief Postgres/token-store blips without inventing or duplicating request-count increments. Cached keys are evicted only when the reachable token store confirms them invalid or revoked (a key revoked during a store outage may continue serving until its `30s` TTL expires), while `token_store_unavailable` is replaced with generic `503 service_unavailable` (`Cache-Control: no-store`, `Retry-After: 1`).
- **Medium-band cold-start prior and near-tie guards (`#534`, `#540`):** extends the `#513` conservative cold-start prior to medium-difficulty turns (`difficulty >= 0.34`), guards price-only near-ties against thin-sample (`measured_samples < 5`) and measured-slower (`speed_score < fastest * 0.5`, outside hard turns and below the top-ranked candidate) candidates, keeps cheapest-media selection among measured candidates when the prior applies (falling back to all selectable routes when none are measured), emits `measured_samples` from evaluation summaries and lifecycle pool generation, and mirrors capped ranking and guard explanations in `bench/nuri/selection_audit.py`.
- **Evaluation, measurement, and test stabilization (`#206`/`#380`, `#369`/`#370`, `#397`/`#468`, `#284`/`#291`/`#524`):** preserves completed evaluation rows and `mean_quality: null` handling across missing judges with configurable `--min-valid-judges` / `judge_min_valid` (defaulting to panel majority) and fail-closed promotion and refresh checks (`#206`, `#380`); fixes `.github/workflows/nuri-measurement.yml` scorer runtime dependencies (`PyYAML`, `numpy`, `xgboost`, `httpx`) and adds the offline maintenance checklist script, doc, and tests (`bench/nuri/maintenance.py`, `docs/NURI-MAINTENANCE.md`, `#369`, `#370`); adds the offline tool-skill coverage planner (`bench/nuri/tool_coverage.py`, `bench/nuri/TOOL_COVERAGE.md`, `#397`, `#468`); and stabilizes stalled-error-body and Responses reasoning-progress integration tests (`#284`, `#291`, `#524`).
- **Operator rollout notes (covering both `402-v0.3.48` and `402-v0.3.46` sources):**
  - `deploy/nuri/docker-compose.prod.yml` and `sidecars/nuri-scorer/` both changed since `402-v0.3.48` (adding `CODEFAST_API_KEY_2` and updating scorer ranking/table loading), moving `core_paths`, while `deploy/nuri/release.py` sits outside `core_paths` and outside the release image. Install the `402-v0.3.49` updater (`git show <sha>:deploy/nuri/release.py > /usr/local/libexec/nuri-router-release.py`, running read-only first per `deploy/nuri/README.md`) before `--apply --accept-stack` so `NEW_SETTINGS` accepts `CODEFAST_API_KEY_2` (and upgrades from `402-v0.3.46` keep `RETIRED_SETTINGS` handling for `ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS`).
  - Add `CODEFAST_API_KEY_2=<key>` to the active environment file (`NURI_ENV_FILE`, which may be `.env.prod` or `.env.production` per `deploy/nuri/README.md`) **before** running `--apply` to enable concurrent second-key sibling routing (leave unset to keep it inert). If set afterward, re-applying the same release does not recreate the container (`deploy/nuri/release.py`), so recreate the `server` service per `deploy/nuri/README.md`.
  - Rebuild and restart `nuri-scorer` after applying the stack update for both `402-v0.3.48 -> 402-v0.3.49` and `402-v0.3.46 -> 402-v0.3.49` upgrades (`sidecars/nuri-scorer/` changed in `402-v0.3.47` and again in `402-v0.3.49`). No `db/migrations/` changes or production deployment claims are made here.

## 402-v0.3.48 — 2026-12-31: Rate-limit cooldown env fix and settings retirement

- The deploy Compose file and the updater's allow-list declared `ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS`, a name the current router binary never reads; the router reads `ROUTER_RATE_LIMIT_COOLDOWN_SECONDS`. Both deploy files now use the name the Go source reads, and a new source-derived guard in `scripts/test_nuri_release.py` fails the release if any `ROUTER_*` setting the release Compose file declares for `server` or `NEW_SETTINGS` allows is absent from the Go sources (#526, #530).
- The effective rate-limit cooldown remains 45 s (unchanged). Production always ran the router's built-in default because the old 120 sat under the dead name; correcting the name does not turn that never-effective value into the production default. The Compose file declares `ROUTER_RATE_LIMIT_COOLDOWN_SECONDS: ${ROUTER_RATE_LIMIT_COOLDOWN_SECONDS:-}` with no deploy-side default, and a release test pins the built-in `DefaultRateLimitCooldownSeconds` at 45. Operators who want a different cooldown set `ROUTER_RATE_LIMIT_COOLDOWN_SECONDS` in `.env.production`; a stale `ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS=` line there is ignored and may optionally be removed.
- The updater gains a fail-closed `RETIRED_SETTINGS` retirement path in `deploy/nuri/release.py`: a live setting on that list that the release no longer declares is dropped instead of refusing the release, named in the journal without its value, and kept on the rollback snapshot. The list is not an allow-list: a retired name the release still declares is a value difference and still refuses, and a live setting that is neither declared nor retired still refuses. The scope is the one dead cooldown name (#526, #530).
- This release supersedes `402-v0.3.47`: its artifact built, but the GitHub `publish` step aborted because PR #530 merged into `paymentrequired` mid-build (`tip != GITHUB_SHA`). Published tags are never moved, so the fix ships as a new version; every `402-v0.3.47` feature listed below is included in `402-v0.3.48`.

Stack acceptance carries over from `402-v0.3.47`: `deploy/nuri/docker-compose.prod.yml` moves the core fingerprint (`core_paths` in `deploy/nuri/build-release.sh`) and `sidecars/nuri-scorer/` changed in the `402-v0.3.47` range, so the host updater refuses automatic apply. `deploy/nuri/release.py` sits outside `core_paths` and outside the release image: the host runs the installed `/usr/local/libexec/nuri-router-release.py`, and `--accept-stack` gates only the fingerprint check, so an operator who keeps the previous updater installed still gets `running settings differ from the release: ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS` from `check_settings`. Install this release's updater first (`git show <sha>:deploy/nuri/release.py > /usr/local/libexec/nuri-router-release.py`, running it read-only first per `deploy/nuri/README.md`), then run it once with `--apply --accept-stack`, and then rebuild and restart `nuri-scorer`; updating only the router image leaves the old scorer active. No database migration or final model-pool change is included. No production deployment or live quality claim is made.

## 402-v0.3.47 — 2026-12-30: P0 failover hardening, cold-start prior, and think-tag stripping

- Chat, Messages and Responses Auto can recover from a missing primary provider client through a funded alternate; explicit and forced requests keep their early refusal. A failed sidecar decision retries once without only automatic exclusions when that adds candidates, while hard, safety, media, credential and provider filters stay intact (#377, #408; #411, #498; #518, #522).
- Rescue handling retries an empty completion on its binding before failover, lets a recovered route win the next healthy turn, reports `failover_used` only when a rescue served, keeps image rescue on capable routes, distinguishes image limits from context windows, reports missing providers behind all-window-excluded requests, protects the last route for a capability class, and serves a sole installed endpoint model except on vision turns (#505, #506, #502, #409, #496; #329, #510; #410, #511; #500).
- Compatible handover summaries now use the selected target's credentials and protocol, preserve media constraints and share one deadline. Error-journal writes use a bounded asynchronous queue with shutdown draining instead of blocking the HTTP response (#139, #514; #158, #520).
- Supported translated response paths move a leading `<think>` block into the reasoning channel instead of the visible answer, streaming and non-streaming; same-format raw passthrough and Gemini-to-Chat remain outside that split. Same-format OpenAI Chat history also strips assistant `reasoning_details` before forwarding (#322, #508; #521, #523).
- On high-difficulty or tool-error turns with a measured candidate, an unmeasured newcomer ranks just below the best measured candidate without a speed or near-tie bonus; easier turns and all-unmeasured candidate sets remain eligible. Capability variants no longer inherit base profiles, near ties use expected output length, and promotion measures the candidate's own inference latency (#513, #517; #463, #487, #488).
- Training skips unavailable judge providers without weakening quorum, collects difficulty judges independently, reports incomplete answers and exhausted judge budgets, and publishes skill profiles only from complete graded evidence (#87, #512; #489; #421, #473; #482). A new offline export turns an analytics telemetry export into deterministic per-call and per-session scorer training rows from a fixed metadata allowlist: rows that disallow training are dropped, prompt and response text is emitted only with an explicit capture opt-in followed by scrubbing, credential-shaped fields and structured identifier fields are never written (scrubbed opt-in text may still retain identifiers that appear inside the prose), and session hashes are salted and scoped to the installation. The scorer fails closed on training consent and keeps the Stage 1 streak (#516, #519).
- Offline evaluation adds full domain/difficulty sampling, independent task-fit outcomes, self-check and paired comparisons, opt-in Pi and per-binding evidence, a bounded resumable upstream-only runner, independent pre-merge review and judge calibration checks, and failed-probe regressions (#460, #467, #466, #472, #469, #418, #479, #485, #480). An offline plan-mix comparison prices a logged usage window against published subscription plans and pay-as-you-go APIs in reference-model list-price dollars, ranking only plans with a published dollar allowance, crediting only included allowances and allocating overlapping lineups exactly for mixes of at most two plans (larger `--max-plans` mixes use a greedy upper bound on spill) (#337, #528).
- The catalog gains Synthetic GPT-OSS 120B and a Synthetic binding on canonical GLM-5.3-Flash, with regenerated price artifacts. Routing-key model lists reflect what the installation can route, while offline audits add provider-access diffs and explicit image-input uncertainty and binding limits (#97, #340; #395, #404, #402).
- The dashboard coalesces duplicate Spend telemetry requests, separates unanswered user requests from unserved operations in Health, names linked bearer users after their routing key, and lists x402 payers by wallet address (#477, #484, #497, #501). Health is now a visual, data-driven console built only from the existing read-only health and routing-distribution APIs, with status cards, per-model detail from live responses and no copyable mutating commands (#412, #529).
- Payment hardening journals L402 payments and rejects payment-hash replays, reclaims stale settling rows with ambiguous cases fenced, adds an opt-in strict worker funding guard, and makes the x402 test's spending ceilings fail closed (#495, #493, #483, #474).
- Requests that omit the model can use the installation default without overriding force-model precedence. Action-first reply guidance is optional, and attempt logs and the error journal retain short redacted upstream 4xx text behind the content-capture control (#504, #470, #503).
- The updater auto-applies only pool-only releases with matching core fingerprints; Compose, migration and sidecar changes still require stack acceptance (#360, #509). Maintenance verifies the running scorer mount and snapshot provenance, rolls back unhealthy promotes, distinguishes unresolved Compose, adds an offline preflight and history-free settings-guard coverage, improves lifecycle reporting, and documents provider-key rotation (#373, #478, #491, #465, #490; #371, #515; #476, #494).
- Added offline upstream-reuse and fork-drift reporting, fork, decision-log and model-review guides, corrected CodeFast guidance and dated Auto field notes. The Pi plugin binds the local 402-router provider with consistent credential handling (#486, #475, #492, #391, #471, #464; #342, #344).

The scorer source changed (#463, #487, #488; #513, #517; #516, #519), so this is not a pool-only update and the host timer refuses it without operator stack acceptance: apply the stack update with `--apply --accept-stack`, then rebuild and restart `nuri-scorer`; updating only the router image leaves the old scorer active. The dashboard changes ship inside the router image and need no separate action. No database migration or final model-pool change is included. No production deployment or live quality claim is made.

## 402-v0.3.46 — 2026-12-30: Optional Auto reply guidance and offline calibration

- Three independent reply-guidance options for Auto requests are available and off by default; see [REPLY_GUIDANCE.md](REPLY_GUIDANCE.md). No general gain is proven.
- Since 402-v0.3.45 the work is offline evidence checks and a balanced difficulty calibration (#455).

The scoring pool is unchanged, nothing is activated, and no production claim is made.

## 402-v0.3.45 — 2026-12-30: Upstream sync, offline task pilot and domain audit

- Upstream sync (#447) includes failover on dial timeout, causal HMM history and API key cache invalidation.
- Added an offline synthetic repository task pilot (#445).
- Added an offline domain audit (#446).

This release does not change the deployed scoring profiles, and no classifier candidate is activated.

## 402-v0.3.44 — 2026-12-30: Chat fallback and subscription routing

- Auto can try another route when the first model cannot represent a Chat Completions or Responses request. The fallback keeps the request's tool history and checks the serving provider's credentials and billing rules (#438).
- Both CodeFast Unlimited endpoints can now receive requests for DeepSeek V4.1 Flash 1214. The catalog keeps the 1017 and 1214 builds separate. The provider may return a generic model name, so a successful request alone cannot confirm the exact build (#440).
- Sponsored free chat retains its four approved models. Existing sponsors need no allowlist change.

The scoring profiles from 402-v0.3.43 remain in use. No database migration or scorer restart is required.

## 402-v0.3.43 — 2026-12-30: Incremental open-model calibration

- Added three open-model profiles for existing bindings and refreshed six profiles from complete general and coding samples. Aligned four fallback price pairs with the catalog. Reasoning, tool and refusal-only measurements remain pending.
- The [coverage report](NURI-MODEL-COVERAGE.md) distinguishes provisional profiles and reports graded domain means separately. The lifecycle workflow summarizes candidates from its existing listings without extra inference.

The profile update preserves routing preferences, rescue, credentials and billing rules. No migration or difficulty retraining is required.

## 402-v0.3.42 — 2026-12-29: Model inventory and refresh checks

- The refresh tools account for advertised provider IDs, group aliases deterministically and keep distinct builds and capability variants separate (#374, #403, #407).
- Operators can verify individual provider and model observations against a frozen inventory and review eight refresh steps in the [checklist](NURI-REFRESH-CHECKLIST.md). Missing observations or a dry run block promotion (#414, #415).
- The post-release workflow stops after discovery. Scheduled and manual runs can still start measurement and open a review PR (#419).
- The self-hosted `/ui/health` page is a read-only, admin-only Health view of release, readiness, recorded serving outcomes, catalog bindings and the exact eight checklist steps; missing evidence stays unknown (#412).

Serving weights, model pool, credentials and fallback rules are unchanged. No migration or sidecar update is required.

## 402-v0.3.41 — 2026-12-29: A routing key can list the router's models

- `GET /v1/models` was wired as an Anthropic passthrough, so it forwarded the
  client credential to Anthropic. A routing key (`rk_…`) is not an Anthropic
  credential, so every OpenAI client that called `models.list()` with a routing
  key failed before its first turn (#349). A routing key now gets the router's
  own catalog in the OpenAI list shape, with the auto model first. Anthropic
  credentials and Codex clients keep their existing paths.

No migration, Compose, model pool or sidecar change. Verified in CI: full test
suite, race detector on core packages, smoke replay, legacy runtime
compatibility, inference boundary, architecture ratchet and secret scan.

## 402-v0.3.40 — 2026-12-29: Dashboard telemetry stops timing out

- The five dashboard telemetry aggregations (facts, active users, people,
  drill-down, individual facts) ran under the proxy's 1.5 s per-operation
  budget, which also covers the pool wait. The Spend tab issues sixteen of
  them at once against a six-connection pool, so most queued past the budget
  and answered 500 while one card rendered and the next failed (#343). They
  now run on an 8 s budget under the 10 s admin request timeout, and the
  handlers log the underlying error so the next 500 names its cause.
- The dashboard aggregations moved from `internal/postgres/telemetry.go` to
  `internal/postgres/telemetry_dashboard.go`, so the file shrinks instead of
  growing past its size limit.

No migration, Compose, model pool or sidecar change. Verified in CI: full
test suite, race detector on core packages, smoke replay, inference
boundary, architecture ratchet and secret scan.

## 402-v0.3.39 — 2026-12-28: Upstream sync, one Amazon Ergo, lifecycle for every provider

- Upstream `weave-os/router` main is merged through `77b7e3210` (33 commits).
  The fork keeps every Nuri behavior; upstream's security and
  credential-isolation fixes are taken in full: log redaction (`logsafe`),
  customer-funded siblings after subscription exhaustion, the registry path
  fix, cortexagents origin validation, policyclient ID token expiry,
  benchmark pin middleware and screenshot fitting. Makora is retired
  everywhere, following upstream #3360; the fork's last Makora binding is
  removed, so `deepseek/deepseek-v4.1-flash` prices from Fireworks.
- Amazon Ergo is one model. Synthetic's `hf:Amazon-FMR/Ergo` and OpenRouter's
  `amazon/ergo-1.0` are the same weights (Hugging Face card "Amazon Ergo",
  `amazon-ergo-open-weight-license`). The `synthetic/ergo` row is gone and
  Synthetic serves `amazon/ergo-1.0`; the pool entry follows at the
  Synthetic price.
- The unattended model lifecycle follows every connected provider except
  OpenRouter, binds every advertised model id, folds the same model across
  providers and route variants, retires ids a provider dropped in two
  listings, and never takes a price from another provider or another model
  family. An existing calibrated pool row is never rewritten by a
  three-sample measurement, and a retirement needs the confirmation listing.
- The daily lifecycle job can open its pull request (repository Actions
  permission) and no longer pins `minimax,openai_gateway`.
- A new skill, `.agents/skills/model-catalog-sync`, carries the scan, fold,
  pool, regenerate, verify and deploy steps with the pitfalls seen here.

No migration, Compose or sidecar change. The model pool changes
(`config/nuri-models.yaml`), so the host updater treats this as a stack
change and asks for operator review before applying. Verified on the branch:
full test suite, scorer tests, architecture ratchet against upstream main,
inference boundary, secret scan and the lifecycle actor's 47 unit tests.

## 402-v0.3.38 — 2026-12-22: Reduce oversized histories, name the overflow, see third-party compaction

- An auto-routed request whose history exceeds every model window is now
  reduced until an authorized model can answer (#327, #333). The handover
  reducer chunks the oversized plain-text run, summarizes every chunk,
  combines the summaries and summarizes again while the result still exceeds
  every window; each level must strictly shrink the estimate, so a repeated or
  growing summary is a failed attempt, never a loop. The walk tries every
  authorized route before it gives up instead of stopping after two attempts.
  The original envelope survives every failure and the main answer is routed
  again over the reduced history. Every summary call that served is billed
  once against the binding that served it. The handover policy revision moves
  to 4; generated policy projections and golden decision traces follow.
- The context-overflow 400 now carries a `context_overflow` object beside the
  unchanged "prompt is too long" message: served model and provider, the
  served model's window, the router's token estimate, the requested
  `max_tokens` and the upstream's own counts when it reported them (#65,
  #332). It is rendered on Anthropic, OpenAI chat, OpenAI Responses, Gemini,
  the in-stream error frames and the server log line. Routing keeps its own
  `max_tokens` reader, so no routing decision changes.
- A trailing user instruction that pairs a handoff-summary phrase with a
  tool-suppression clause and carries no tool results is classified as
  compaction, as Claude Code's and Codex's markers already were (#64, #331).
  When every summarizer overflows, such a turn now ends as
  compaction-unservable instead of asking the client to compact and retry the
  same summary until the turn fails.
- A request no model can serve names the context window as the reason only
  when the window-excluded model had a provider binding; otherwise the
  provider diagnostics decide the error (#316, #325).
- The model lifecycle actor's render test compares the catalog file with
  gofmt of the render, so a run that retires models of differing name lengths
  no longer fails its final check (#309, #326). Test only.

No migration, Compose, model pool or sidecar change. Verified in CI on each
merge: full test suite, race detector on core packages, smoke replay,
inference boundary, architecture ratchet and secret scan. Serving on the host
is confirmed only by `/v1/version` and `/readyz` after the updater runs.

## 402-v0.3.37 — 2026-12-21: Release-visible nightly pool updates

- The released Compose file reads `NURI_CONFIG_DIR` and defaults to the model
  pool it ships, so the host's environment file can point the scorer's `/config`
  mount at the pool the nightly loop writes. The mount uses the long bind form,
  which `docker compose config --no-interpolate` can parse.
- The nightly loop resolves the active release's `/config` mount before it
  snapshots, probes, disables or measures anything, and refuses unless it is
  the directory it writes its pool into (#297). A refusal leaves the pool and
  the environment file unchanged and still writes the day's report. Before a
  release the checkout's Compose file resolves its default to that directory, so
  the pre-release path is unchanged.
- Operators enabling the host nightly loop set `NURI_CONFIG_DIR=/opt/nuri-router/config`
  in the environment file as well as `NURI_ARTIFACTS_DIR=/opt/nuri-router/sidecars/nuri-scorer/artifacts`.
  The release still owns both defaults. Snapshots keep the pool config and the
  served version, never the credential-bearing environment file. The scorer
  hot-reloads the mounted pool when the file changes and keeps the last valid
  pool after a malformed edit, so a pool update needs no recreate.

Only the Compose file, the nightly loop, their tests and this runbook change.

## 402-v0.3.36 — 2026-12-21: Release-owned nightly promotion and model lifecycle

- The nightly loop promotes the scorer through the active release's Compose
  file and writes only `NURI_ARTIFACT_VERSION` into the environment file.
  The released Compose file reads `NURI_ARTIFACT_VERSION` and
  `NURI_ARTIFACTS_DIR`, defaulting to its own artifacts; snapshots keep the
  pool config and served version, never the credential-bearing env file.
- The unattended model lifecycle job discovers twice, binds priced models in
  the generated catalog, measures every offered model without a quota, adds
  its pool row and retires bindings both listings dropped. It opens one
  `model-lifecycle` pull request and never merges, tags or releases.
- Error recognition is log-only in the rescue walk: a refused provider key no
  longer hides routes sharing that key, a billing refusal no longer asks for
  a separate repick, and every failure takes the same ranked-sibling path.
  Status, class, refusal reason and billing class remain log fields.

## 402-v0.3.35 — 2026-12-21: Allow a release to add a setting

The updater refuses a release whose Compose file declares a setting the
running container does not have yet, unless that setting is on its short
list. The list had fallen behind, so a release that only added a setting
could not be installed. The list now covers every setting the Compose
file can add, and a test keeps it in step with the Compose file.

## 402-v0.3.33 — 2026-12-21: Carry the host's own settings in the released Compose file

The host ran with six settings that the released Compose file did not
declare, so the updater refused the release and named them. The released
Compose file now declares the CodeFast keys, the subscription-pool switch
and the Codex overage switch, and every one of them reads its value from
the environment file, so the host keeps its own configuration and the
release carries the declarations.

Only the Compose files and the configuration reference change.

## 402-v0.3.32 — 2026-12-21: Model discovery, per-attempt logs and a generic final error

- A new read-only discovery check asks every provider which models it offers and
  files a fork issue when a provider adds or drops a model. It never edits the
  catalog or the pool. It needs the internal service token in the environment
  file.
- Every upstream attempt is logged with its route, status, class and sanitised
  message, and the rescue walk logs why it stopped.
- When every route refused, the caller receives one generic error instead of the
  last upstream wording.
- Error recognition stays for the logs only; no decision in the rescue walk reads
  it any more.
- The scorer ranks exactly the routes Go offers, so an untrained model is still
  tried instead of being hidden.
- The host updater now serves the released stack files instead of the host
  checkout, so a stack change no longer needs a hand-edited copy.

Only the router image and the Compose files change. The host applies the new
stack files once, by hand, as the deploy guide describes.

402-v0.3.31 carried stack files the host updater refused to install; this
release fixes that, so the stack files arrive with safe permissions.

## 402-v0.3.30 — 2026-12-21: Let the scorer start without a healthy embedder

- The scorer container now starts as soon as the embedder container starts and
  treats the embedder as optional, in both Compose files. A slow, restarting or
  unhealthy embedder no longer keeps the scorer from starting, so routing keeps
  working while embeddings are unavailable.
- A configuration test checks both Compose files.

The router image is unchanged by this release: the change is in the Compose
files and their test. A host that keeps its own Compose copy must apply the
change to that copy; the host checkout on our server is a drifted copy and is
tracked separately.

Only the Compose files and their test change. No migration, scorer rebuild or
settings change is needed.

## 402-v0.3.29 — 2026-12-21: Never stop failover before every route refused

- Any upstream error now asks Auto for the next route. The error's status,
  wording and type no longer decide whether the walk continues, so a new
  upstream error message needs no router change.
- A refused caller key, a provider out of credit, a plan attempt budget, a
  caller that disconnects and the caller's model allowlist no longer end the
  walk. Every route with a client, credentials and a binding is tried.
- Auto's own ranking is the only order in the rescue path; the extra
  ordering rules that could hide an allowed route are gone.
- The walk ends only when every route refused, or when answer bytes already
  reached the caller.

Only the router image changes. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.28 — 2026-12-21: Continue past upstream HTML access denials

- Auto can try another eligible route when a gateway returns an HTML access
  denial before output. Explicit caller and policy denials still stop.

Only the router image changes. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.27 — 2026-12-21: Recover when an upstream requires an active package

- If a provider returns 403 saying an active package or subscription is required,
  Auto can try another eligible route before output. Both the inactive package
  code and the message alone trigger recovery.

Only the router image changes. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.26 — 2026-12-20: Recover from bare gateway 403s and keep streams readable

- In Auto, a bare upstream access denial can move to another eligible connection
  before output. Explicit caller, policy and router rejections still stop.
- Keep the final error event valid JSON if a gateway sends plain text, HTML or a
  multiline body and no route can deliver an answer.

Only the router image changes. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.25 — 2026-12-20: Keep Auto trying when a provider key lacks model access

- When an upstream 403 identifies an invalid provider key or missing model access,
  try another eligible route before output begins in Chat and Messages.
- Log a fixed reason for each 403 without including raw upstream replies.
- Preserve caller restrictions, policy refusals and unclassified permission denials.

Only the router image changes. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.24 — 2026-12-20: Keep Auto trying across saved endpoints and server providers

- Before an answer starts, ask Auto to rank the remaining eligible routes when the first
  list fails. Preserve the original input and keep each provider's credentials separate.
- Keep other connections for the same model available when a custom endpoint fails.
- Let Messages keep the stream alive during retries without sending a failed attempt's
  message start. Never replay output or tool calls already sent to the client.
- Keep attempt numbers distinct across model switches so the router can record failures
  and the eventual winner under one request ID. Log why a recovery pool ran out.

Only the router image changes from 402-v0.3.23. No migration, scorer rebuild or settings change is needed.

## 402-v0.3.23 — 2026-12-20: Keep Auto trying eligible routes before the first answer

- Retry the original request on another eligible route when a gateway reports an upstream
  failure as HTTP 400 or returns an unexplained 403. Explicit denials still stop the request.
- Let Chat and Messages reach eligible saved endpoints and ask Auto for more choices when a
  short ranking runs out. A canceled attempt no longer cancels the next stream writer.
- Save the first Auto session pin after a successful answer, using the model and provider
  that served it. Preserve a pin already saved by a concurrent turn.

From 402-v0.3.22 only the router image changes. No database migration, scorer rebuild or
configuration change is required. The router does not replay text or tool calls already delivered.

## 402-v0.3.22 — 2026-12-20: Add custom endpoints and recover from errors before Chat output

- Add or remove independent Chat Completions and Messages endpoints in Settings → Provider keys.
  Discover models or enter their IDs by hand. An empty list keeps the connection idle.
- Let Auto rank eligible models even when the scorer has no training row for them.
- Retry eligible provider errors inside HTTP 200 responses before Auto Chat sends visible output.
  Keep the original request and the existing safeguards against duplicate text and tool calls.
- Correct Synthetic context limits, output caps and pricing in the router catalog.

**Operator action required.** Back up the database, apply migration 0183 and deploy the matching
scorer. The signed image includes the dashboard. The host timer cannot upgrade this stack by itself.
Follow the [operator guide](https://github.com/eminogrande/router/blob/402-v0.3.22/deploy/nuri/README.md#automatic-releases-from-github)
and verify the new baseline before resuming automatic updates. Remove custom connections before
downgrading the schema.

## 402-v0.3.21 — 2026-12-20: Start the last ready backup without waiting for another ranking

- Auto Chat can start the last scheduled provider without calling the scorer to check the deadline.
- If that attempt fails, ask for more eligible routes and reuse the result. Keep the original request,
  existing spending limits and stream safeguards. No changes to the database, dashboard or scorer.

## 402-v0.3.20 — 2026-12-20: Preserve the original task when Auto switches routes

- Keep Auto Chat and Messages history intact through model switches. When no eligible route fits the
  estimated input, summarize older plain dialogue only if the smaller request fits. Keep the initial
  goal, instructions, current task and tool exchanges.
- Ask the existing scorer for more candidates when an ordinary Auto Chat ranking runs out. A confirmed
  upstream key rejection can move to another authorized account. Keep caller authentication errors terminal.
- If a backup is ready, leave it time to answer before the caller deadline. Stop the timer at usable output.
  Recognize reported input token counts above the actual context window on HTTP 400.
- Keep committed responses, tool effects and spending limits protected. This release leaves the database,
  model catalog, deployment configuration and scorer unchanged.

## 402-v0.3.19 — 2026-12-20: Reach working backups with saved provider keys

- Auto can re-rank compatible models on the same installation's other direct keys when it has no usable backup.
  Keep the winning key with its own provider and account for the answer once.
- On ordinary unpinned Auto Chat, move on after a confirmed provider context limit rejection.
  Skip repeat waits for 429, 503 and disconnects when another ranked provider has a usable binding.
  Preserve normal retries on the final route.
- Keep explicit choices, exclusive gateways, billing rules and the boundary after visible output.
  No changes to the database, model pool, Compose or sidecars.

## 402-v0.3.18 — 2026-12-20: Keep Auto backups available when providers fail

- Keep eligible alternatives after a provider runs out of credit, even when the next choice fails.
  Recover the prior ranking on a transient scoring connection failure. Reuse the initial context limit check.
- Leave time for another attempt when a Chat provider sends only pings or stalls after a 503.
- Retry empty Chat streams and blank Auto JSON replies before they reach the agent. Hold reasoning until usable
  output arrives or the existing 1 MiB stream limit is reached. This can delay reasoning display.
  JSON validation covers small replies up to 64 KiB.
- Use an eligible pin or configured default on a registered scorer timeout when fallback is enabled.
- The database, model pool, production Compose file and sidecars are unchanged.

## 402-v0.3.17 — 2026-12-19: Pass the Synthetic key into the router container

- 402-v0.3.16 added the Synthetic provider, but `deploy/nuri/docker-compose.prod.yml`
  never declared `SYNTHETIC_API_KEY`, so the release snapshot dropped the credential and
  the provider had no key. Every Synthetic request was silently answered by another model.
- The compose file now declares the variable, so the release passes the key through.

## 402-v0.3.16 — 2026-12-19: Add the Synthetic provider and wire the summarizer to the sidecar

- Add a Synthetic provider. Only one provider answered on the deployment, so a single
  provider failure emptied the pool. Synthetic serves an OpenAI-compatible API at
  `https://api.synthetic.new/openai/v1` and an Anthropic-compatible API at
  `https://api.synthetic.new/anthropic/v1`, with a `SYNTHETIC_API_KEY` environment
  variable. Catalog bindings use the fixed `hf:` upstream IDs; the `syn:` aliases are not
  bound because they move over time, and the `infinite:` aliases are not bound because
  they require streaming.
- Wire the handover summarizer to the running policy sidecar. #73 made it ask the HMM
  router, which is disabled on the deployment, so it switched itself off and every model
  switch preserved the full history. It now falls back to the first configured policy
  sidecar, which already routes normal turns. The HMM router still wins when present.
- Full `go test ./...` is green on the merged tree; `go vet`, `gofmt`, the inference
  boundary and the architecture tests are clean.

## 402-v0.3.15 — 2026-12-19: Route the handover summarizer

- The summarizer that shrinks a session on a model switch was pinned to one model on one
  provider with a single attempt. On the deployment it never ran once: plan resolution
  failed with "no catalog binding satisfies the request constraints" and every switch
  preserved the full history. The pinned model also had a 200k window, too small to
  summarise a long session.
- Handover now selects its summarizer from the routable catalog like a normal turn and
  takes a second attempt. The full-history fallback, the 800 token output cap and the
  8 second timeout are unchanged.
- The deployment override that pinned the summarizer and the `ROUTER_HANDOVER_MODEL` knob
  are removed.
- Behaviour change: the summarizer now runs only on deployment credentials. A
  bring-your-own-key tenant falls back to full history instead of risking its key on
  another provider.
- Full `go test ./...` is green on the merged tree; `go vet`, `gofmt`, the inference
  boundary and the architecture tests are clean.

## 402-v0.3.14 — 2026-12-18: Delete the provider cooldown and fix the context estimate

- Delete the fork-only provider cooldown. A provider that returned 402 or 403 was put
  into a 120 second global cooldown and stripped before routing, so the router could
  resolve zero candidates and answer a 15k token turn with HTTP 400. Upstream has no
  cooldown and already tries the next model inside the same request; the fork addition
  was redundant. 511 lines removed, 177 added. New test
  `TestFallback403TriesNextModelThenRetriesFirstModelNextRequest` fails without the change.
- Estimate agentic prompts from decoded content instead of raw JSON bytes.
  `ContextOverflowTokenEstimate` divided the raw body by 4, so tool schemas and
  `tool_use`/`tool_result` JSON inflated the estimate while the router's own text count
  did not see them. Over 1312 live turns the two numbers disagreed by a median of 2.5x
  and up to 34.5x, and estimate plus reserve exceeded every eligible window. New test
  `TestPrefilterAgenticTurnFitsOneMillionWindow` fails without the change.
- Add four MiniMax models that were missing from the catalog: `minimax/minimax-m2.5`,
  `minimax/minimax-m2.5-highspeed`, `minimax/minimax-m2.7-highspeed` and
  `deepseek/deepseek-flash`, all verified against `api.minimax.io/v1`. Price artifacts and
  proxy goldens regenerated for the new rows.
- Full `go test ./...` is green on the merged tree; `gofmt` and `go vet` are clean.

## 402-v0.3.13 — 2026-12-17: Sync upstream weave-os/router main (3 commits)

- Merge `upstream/main` (`806339bcc`) into `paymentrequired`; the fork is back at zero commits behind.
  Highlights: request preparation and usage extraction now run per provider on cross-family failover,
  an Anthropic stream fails cleanly on an in-band upstream error instead of hanging, and a truncated
  handover summary keeps the full conversation history.
- The merge was clean: no conflicts, no new migrations, and no golden changes were needed beyond
  upstream's own. Full `go test ./...` is green on the merged tree (125 packages).

## 402-v0.3.12 — 2026-12-17: Sync upstream weave-os/router main (49 commits)

- Merge `upstream/main` (`6c8b797c1`) into `paymentrequired`; the fork is back at zero commits behind.
  Highlights: billing debits recover exactly once across retries and restarts, Responses/Chat
  translation and SSE settlement fixes, admin cross-origin protection and atomic IP lockout, verified
  sign-in for Claude refresh-token enrollment, production-mix-weighted routing selection, Concentrate
  bindings and seven new tool-capable roster models, Codex client-selected model passthrough, and
  faster single-pass request translation.
- Conflict resolutions keep the fork's CodeFast pools: `deepseek/deepseek-v4.1-flash` and
  `moonshotai/kimi-k3.1` keep their CodeFast unlimited and PAYG bindings on top of upstream's inline
  entries; `catalog_open_source.go` now holds only fork-exclusive models (`minimax/minimax-m4`,
  gemma-4-26b, inkling-2-small, ergo-1.0, hy4), and `activeForceOnlyModels()` drops any force-only
  entry that is also served elsewhere. `z-ai/glm-5.4` stays CodeFast-primary and adopts upstream's
  OpenRouter list price (1.40 in / 4.40 out, 0.26 cached).
- Stream-terminal observer, SSE prelude loop, multiline credit errors, Makefile and regenerated
  prices/goldens were reconciled by hand; 399 proxy goldens pass. Six exact-cap ratchet exceptions
  were added for pre-existing fork file-size debt.
- Full `go test ./...` is green on the merged tree.

## 402-v0.3.11 — 2026-12-16: Hide a blocked lane's body when every lane is blocked

- With 0.3.10 the router switches on a CodeFast 403 block, but when *every* eligible lane returned a
  billing block the response still carried the raw upstream text
  (`{"type":"error","error":{"message":"Wallet balance is too low to start a usage-metered request"}}`)
  instead of the generic 503.
- `dispatch.IsExhaustionFailure` classified the 403 as a rejected credential before it reached the
  billing-block check, because `CodexOAuthCredentialRejected` accepts any 401/403. The billing-block
  test now runs first, so an all-lanes-blocked set is collapsed to `ErrAllCandidatesFailed` and the
  client receives `All models are busy right now — please retry in a moment.` on a 503.
- A new regression drives two blocked lanes and asserts the upstream text never reaches the client,
  red before green. Ordinary credential and policy 403s are unchanged.

## 402-v0.3.10 — 2026-12-16: Match the real CodeFast 403 entitlement envelope

- The 0.3.9 fix keyed the 403-billing skip on English prose. CodeFast's actual denial body is a
  structured envelope — `{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"API access
  denied","details":{"payg_excluded":true}}}`, plus `MODEL_NOT_INCLUDED` and `API_KEY_NOT_FOUND` —
  which matched none of the phrases, so `auto` surfaced the raw 403 instead of switching.
- `IsUpstreamProviderBillingBlocked` now also recognizes the structured signal: a known entitlement
  code under `error.code`/`error.details.error_code`, a truthy `payg_excluded`, or a `success:false`
  body with an `error` object. A provider that returns this is cooled for the turn and the next
  eligible arm serves the turn; the blocked body is never returned to the client.
- The regression is driven by the three envelopes captured from the live endpoint, red before green.
  Ordinary 403s (for example an auth `invalid api key`) stay terminal and are still surfaced.

## 402-v0.3.9 — 2026-12-16: Skip providers that return a 403 billing or package block

- CodeFast returns HTTP 403 with a JSON body when a wallet is exhausted or a model is excluded from
  a package, not 402. The failover classifier only skipped 402, 429, 5xx and 404, so a 403 from one
  endpoint was surfaced to the client instead of failing over.
- `IsUpstreamProviderBillingBlocked` now also treats a 403 whose body names a billing or
  package-entitlement condition (`INSUFFICIENT_WALLET_BALANCE`, `insufficient credits`/`quota`,
  `not included in this package`, `usage-metered`) as a provider block. The router cools that
  provider for the turn and continues to the next eligible target; the blocked provider text is
  never returned.
- A synthetic nova/PAYG 403 with an unlimited sibling that answers proves the red-before-green
  rescue on both the wallet and the package body. When every lane is blocked the response stays a
  clean 503. No pricing, entitlement or credential isolation changes.

## 402-v0.3.8 — 2026-12-16: Explicit CodeFast billing pools and model-specific thinking

- Add four explicit CodeFast bindings — unlimited and PAYG, each on OpenAI and Anthropic — with a
  pinned `api.codefast.app` base URL and the shared `CODEFAST_API_KEY`. The sponsored free-chat
  binding now targets the exact unlimited OpenAI route instead of the generic gateway.
- Keep the two billing pools isolated during candidate filtering: an unlimited decision selects only
  unlimited bindings, a PAYG decision only its exact provider, and ordinary decisions never fall into
  a PAYG lane silently.
- Give the CodeFast open models model-specific reasoning metadata (Kimi adaptive levels, DeepSeek and
  GLM extended-thinking budgets, Qwen disabled-effort) and normalize raw/adaptive effort through each
  model's supported levels on both the OpenAI and Anthropic emit paths.
- Preserve the canonical paid list price for spend reporting while unlimited bindings route at the
  synthetic `0.01` price. $0.01 route pricing no longer displaces the statusline and export list price.
- Regression tests cover the PAYG/unlimited OpenAI and Anthropic wire paths, pool isolation, pricing
  lookup and the reasoning conversions. No provider entitlement, spending permission or subscription
  state is changed by this release.

## Unreleased — 2026-12-15: CodeFast billing and thinking contract documented

- Add a sanitized [CodeFast + Pi runbook](CODEFAST-PI.md) for four explicit PAYG/unlimited ×
  OpenAI/Anthropic bindings, model-specific thinking metadata, and capture/live verification boundaries.
- Record the [accepted no-silent-PAYG decision](decisions.md): unlimited-first recovery, explicit paid
  opt-in with allowlist and hard budget, fail-closed entitlement, and no replay after output begins.
- Link the future Auto implementation to [#62](https://github.com/eminogrande/router/issues/62), direct
  measurements to [#21](https://github.com/eminogrande/router/issues/21), and preserved Codex/Nova behavior
  to [#60](https://github.com/eminogrande/router/issues/60).
- Documentation only. No router production code, deployment, provider entitlement, spending permission,
  model pool, or Codex subscription state changed. PAYG Claude remains blocked by its observed package exclusion.

## 402-v0.3.7 — 2026-12-13: Auto switches models before an answer starts

- When a provider fails and Auto has no ranked alternative, ask the original policy once for
  another eligible model. Keep the conversation, restrictions and funding checks.
- Recover from early stream errors, dropped connections and empty replies. Do not restart
  visible output or switch for malformed requests.
- Add separate optional CodeFast bindings for GPT-6.3 Astra (Codex) and Claude Fable 5.2 (Nova).
  Both appear in Pi without a prompt keyword. Neither is a free chat model.
  Manual picks now request one model or return an error. Auto still switches on failure.
  This server release does not change the deployed model pool, settings or spending permissions.
- Detect CodeFast live keys in tracked snapshots without printing their values.
- Run payment recovery and sponsor tests with disposable PostgreSQL on fork PRs and pushes. Add
  [opt-in publication](../deploy/nuri/README.md#optional-publication-after-a-merge) for a merged
  version increase after the checks pass. Leave automatic publication off by default.

## 402-v0.3.6 — 2026-12-13: Auto recovers from provider credit refusals

- If an OpenAI-compatible provider refuses a routed request for lack of credit, try another authorized binding before any answer is visible. Skip the rejected provider for this turn and temporarily withdraw depleted deployment providers from Auto.
- Keep explicit fallback orders. When Auto needs a new choice, ask the same policy once with the remaining eligible open models, including on a pinned conversation. Preserve the prompt and history. Never restart a visible answer.
- Hide provider billing details. If no eligible alternative succeeds, return a temporary service error, not a request to top up the customer's wallet. No changes to prices, credentials, payment challenges or sponsored chat settings.

- Link the [assistant request paths](../README.md#what-reaches-a-model) with the [release and rollback map](NURI-ARCHITECTURE.md#release-and-rollback). Distinguish image publication, activation and successful inference.
- Show the x402 purchase separately from credential admission. Document the timer's monitoring path for an unchanged release.
- Confirm the serving revision against the [operator report](https://github.com/eminogrande/router/issues/54#issuecomment-7674513680). Readiness returned 200 and the public version matched 402-v0.3.5. Sponsored chat was paused at rollout.

## 402-v0.3.5 — 2026-12-13: 🧭 Compass icon for 402 Router

- Use the compass in browser tabs, dashboard navigation, charts, sign-in, wallet accounts, feedback pages, the README and the Pi client’s route status.
- Include a home-screen icon and a multi-size browser fallback. The new tab icon URL refreshes cached artwork.
- No changes to routing, payment, authentication or sponsored chat settings.

## 402-v0.3.4 — 2026-12-13: Allow updates while free chat is paused

- The [initial setup](https://github.com/eminogrande/router/blob/402-v0.3.4/deploy/nuri/README.md#one-time-operator-activation) and subsequent automatic updates no longer require CodeFast approval to deploy the rest of the router.
- With missing or mismatched approvals, the signed candidate must confirm free chat stays paused. The sponsor key remains protected. No paid fallback, reservation, or payment is introduced.
- Ordinary sponsor checks remain strict. A configured, approved gateway must still pass the database check. Release identity, rollback, dashboard login and paid routing are unchanged.
- Publication alone does not activate a server or establish production recovery.

## 402-v0.3.3 — 2026-12-13: One-time setup for automatic releases

- The [operator command](https://github.com/eminogrande/router/blob/402-v0.3.3/deploy/nuri/README.md#one-time-operator-activation) checks the server over one pinned SSH connection. It makes no changes by default.
- Explicit activation installs an isolated, checksum-verified GitHub CLI; it preserves host settings and checks the exact reviewed commit before the first rollout. Missing sponsor approvals stop setup.
- After successful activation the server checks GitHub every five minutes without needing the operator's card. Publishing this release by itself does not install or activate the updater.

## 402-v0.3.2 — 2026-12-13: Protect the release cutover

- Verify the signed image before publication and check the tag again after downloading. Allow more time for slower connections.
- Reuse the exact settings checked by sponsor preflight. Restore previous server settings on rollback and detect a replaced image even without a new release.
- Use the [updated operator setup](https://github.com/eminogrande/router/blob/402-v0.3.2/deploy/nuri/README.md#one-time-operator-activation). The [first release build](https://github.com/eminogrande/router/actions/runs/49106421823) produced a verified image, not a live deployment. No model, payment or routing behavior changed.

## 402-v0.3.1 — 2026-12-13: Verified GitHub release delivery

- Stable fork releases now trigger a tested, revision-stamped Linux amd64 router build. GitHub attaches the image archive and signed provenance in a separate job.
- The [one-time host setup](https://github.com/eminogrande/router/blob/402-v0.3.1/deploy/nuri/README.md#one-time-operator-activation) enables automatic updates without a GitHub-held server key. The updater checks the release, existing settings, sponsor eligibility, image and serving revision, and attempts rollback on failure.
- This changes release delivery only. No routing, billing, provider or model changes. The current production revision remains unverified; publication does not deploy to an unconfigured server or demonstrate a paid or sponsored completion.

## 402-v0.3.0 — 2026-12-13: Included-only free chat and wallet accounts

- Free Auto selects among four direct CodeFast models. It queues briefly, reports busy capacity and blocks metered fallback without changing paid Auto.
- **Migration required:** confirm the included plan with overage disabled, pin the endpoint and credential, migrate the sponsor allowlist and run the [read-only check](https://github.com/eminogrande/router/blob/402-v0.3.0/deploy/nuri/README.md#optional-sponsored-chat). Missing approvals pause free chat. Never reset reservations.
- The paying Base wallet can sign in to view its own confirmed payment count and latest settlement. The separate admin dashboard lists recent payers. No historical attribution, balances or automatic payments.
- The dashboard has a yellow and black 402 tab icon.
- Source release only. Live availability, deployment and wallet compatibility still require operator verification.

## 402-v0.2.1 — 2026-12-13: Safer payment retries and sponsor checks

- Identical simultaneous payments now return a retryable in-progress response while the first request generates. A completed retry replays the original receipt and result.
- Added a read-only sponsor check and redacted denial counters. Fixed duplicate deployment settings and made the serving revision available to the build.
- Merged upstream stream validation while keeping the fork's fallback and error handling. The model pool and credential golden are unchanged.
- Nightly probes stop on HTTP 402 rather than retrying and scoring a funding failure as a model failure.
- Added secret scanning for the staged snapshot, CI and release preparation. This does not rotate credentials.
- This is a source release. It does not establish a production rollout or recovery of sponsored chat.

## 402-v0.2.0 — 2026-12-13: Reliable turns, durable payments, provider accounts

- Merged cross-provider failover with clean operator-facing errors: raw upstream errors never reach the client, and a failing provider no longer ends the turn.
- Merged SSE keepalive and slow-upstream failover, eliminating the observed client timeouts on long turns.
- Merged the durable error journal with signature grouping and a fixed 24-hour daily digest.
- Recovered signed completions after gateway failure: the exact-payment journal now persists generation and settlement across crashes, replays a paid result without a second charge, and reconciles ambiguous settlements. The recovery path was split to meet the architecture ratchet, with the invariants documented in `NURI-ARCHITECTURE.md`.
- Added metered isolated starter chat: a sponsor key funds a single-model free-chat route with per-request budget reservation and strict credential isolation.
- Added dashboard provider accounts with credits and per-request provider attribution.
- Kept Pi plugin router metadata out of Codex Responses requests; the plugin's 101 tests pass.
- Added an end-to-end x402 payment test script and trained the scorer loop on the operator's Pi session corpus.
- Gate repairs: catalog-owned provider/model ID matching, one fewer global logger call, and zero new production Go comments; `arch-ratchet` is green against the upstream merge base.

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

## Round 5 — 2026-12-12: Media routing, subscription enrolment, pool verification and the first fork release

**What changed**

- Image, audio and document turns are routed only to models that can read them, with the cheapest healthy capable model preferred. Committed as `38d380a2c` and merged as `c6e8c05ee`.
- Kimi K3.1 and DeepSeek V4.1 Flash were repointed to OpenRouter (`da81ddfb2`) after the scorer was found to drop them: their previous provider bindings were registered without a key, so they never reached candidate scoring.
- Every model the CodeFast unlimited package serves was added to the pool (`b1209bc5b`) and re-measured (`e3f728332`, `93a6070f3`).
- A self-hosted flags route and a Connect ChatGPT panel with admin start and complete routes were added to the dashboard, and subscription pools plus Codex extra credits were enabled in the production configuration.
- A Codex subscription seat was enrolled through device auth: start route, browser approval, completion route.
- The refusal-only gate for abliterated models shipped (`6f76a6fd7`).
- User-facing surfaces were rebranded to 402 Router (`402697885`), the branch README was replaced with our own document and `README.nuri.md` removed (`b3916adad`), and the fork's default branch was set to `paymentrequired`.
- The fork release script was added and `402-v0.1.0` was cut (`8a2775f72`).

**Why**

A soft capability filter let text-only models receive image turns. Keyless provider bindings silently removed two models from routing, which looked like a scoring problem. The flat-rate CodeFast package is our cheapest capacity and needed measured profiles rather than placeholders. Subscription enrolment, the dashboard panel, and the fork's own release and README make the deployment usable and the fork self-explanatory without depending on upstream's release cadence.

**Measured effect**

- Image routing: an image turn was served by a model that reads images, text turns scored unchanged, health returned 200, and a request without a key returned 402. Go packages, architecture ratchets and 95 scorer tests were green.
- Pool verification: forced calls returned HTTP 200 for all four CodeFast ids (Kimi and DeepSeek through the OpenRouter fallback, GLM-5.4 and Qwen4 Max through the gateway). 20 varied routes resolved 20/20 with DeepSeek 50%, GLM 45%, Qwen 5%, Kimi 0% and no collapse warning. An earlier 12-prompt, concurrency-2 measurement recorded Kimi 0.656 and DeepSeek 0.667.
- Codex enrolment: the account was created, enabled and active, and a real completion through the router returned HTTP 200 in 0.99 s with `credential_source: codex_subscription`. Reported quota was plan pro, primary weekly window 0% used, credits 53,486.56. A later container recreate dropped the subscription environment; that regression is tracked as fork issue #9 and is not recorded as fixed.
- Daily external test on 2026-12-11: 4/4 models callable, 20/20 routes resolved, p95 91 ms and median 26 ms against a 300 ms limit, 10/10 auto answers non-empty, collapse warning false with a top share of 0.54.
- Refusal-only gate: 80/80 scorer tests green. The seven abliterated entries still carry uncalibrated quality priors; that is fork issue #11.
- Rebrand: 43 files changed (4 docs, 27 plugin, 12 dashboard). No Go file, package name, environment variable, `LICENSE` or `NOTICE` changed.

**Not finished in this round**

Cross-provider failover with provider cooldown, the error journal, client-timeout keepalives, the server-side training cycle, the token dashboard, payer accounts, and the architecture-ratchet fixes are open. The board is [`STATUS.md`](STATUS.md) and each item has an issue in [`eminogrande/router`](https://github.com/eminogrande/router/issues).

## Round 6 — 2026-12-13: Reconcile payments, streams and upstream

**What changed and why:** Merged [the journal review](https://github.com/eminogrande/router/pull/52) and resolved six upstream conflicts. The losing request in a payment race used a stale lookup and could report a permanent conflict. It now checks the exact binding again. Sponsor checks can run without a charge. A nightly payment challenge no longer leads to a second probe or changes to model scores.

**Measured effect:** On the combined source, all 31 top-level payment tests passed under the race detector with disposable PostgreSQL. The simultaneous-request test observed one generation and one synthetic settlement, with identical replay. The full Go suite, 95 scorer tests and architecture checks passed. In the offline probe regression, a three-model plan made two calls instead of five and stopped before scoring.

**Not measured:** Live recovery and rollout. The [earlier funded chat replay](https://github.com/eminogrande/router/issues/37#issuecomment-7655579674) was a separate test. The current sponsor denial, credential rotation, provider balance checks and payer login remain unverified or unfinished. No model change or training was part of this round.

## Round 7 — 2026-12-20 — Auto routing vision and mission

The [README](../README.md#vision-and-mission) explains how a self-hosted router should keep sessions alive,
match models to tasks and let operators change providers. It also describes current limits on failover and setup.

**Measured effect** — Not measured. This round changes documentation only.

## Round 8 — 2026-12-20 — Auto recovery under changing availability

A live review task exposed HTTP 200 replies with no visible answer. We reproduced the failure with synthetic
providers and exercised the fixes above. One test changes which of five providers has credit on every turn.
All seven unpinned turns returned one answer and recorded one debit, including a turn with four credit failures.

**Measured effect** — In a local stress test of the initial patches, 1,096 of 1,100 recoverable requests
succeeded, up from 300 on the original fork. Four stalled error responses missed the two-second client deadline
under load. A repeat recovered all 1,100. Each run also included 100 cuts after visible output, with no replay.
These deliberately selected failures do not estimate production uptime. Saved routes and BYOK-only recovery
need more work. A router cannot retract text or tool calls already delivered to an agent.

## How to add an entry

**Rule: every future Nuri round must append an entry here as part of that round's changes, before the round is pushed.** Put the new round after the latest round and before this section. Use plain English, include the date and reason for the work, and name the exact measurement and sample size when available. Write "Not measured" rather than inventing a result. Clearly mark unmerged or unfinished work. Do not silently rewrite an old measurement; add a dated correction instead.

Copy this three-line template:

```md
## Round N — YYYY-MM-DD: Short title
**What changed and why:** Describe the work and the problem it solved.
**Measured effect:** Give the metric, sample, and comparison, or write "Not measured" and say why.
```
