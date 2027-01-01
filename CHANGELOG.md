# Changelog

Dated, factual changes. Verification boundaries are stated per entry; `UNVERIFIED` marks untested claims.

## 2027-01-01

- The Health page's single-model collapse gauge no longer judges the projected Auto mix against a hardcoded `0.60`. It reads the cap from the same response it draws the mix from (`anti_collapse_max_share`) and, when the response reports no usable cap, keeps the largest projected share visible, draws no cap line, claims no verdict and lists **Anti-collapse cap unreported** as an unknown anomaly: a share that cannot be judged against a cap is missing evidence, not a healthy pool. The constant `ANTI_COLLAPSE_MAX_SHARE` is gone from `frontend/src/components/healthVisuals.ts`; no threshold is invented in the page.
  **Documented gap:** no Go read reports the cap today, and the gauge therefore reads unknown on every deployment. The projection this page draws is produced by the Go HMM selection (`internal/router/hmm/selection`), which applies no single-model share cap; the anti-collapse cap (`routing.anti_collapse.max_share`, operator-owned in `config/nuri-models.yaml`, default `0.60`) and the per-session collapse guard of #619 (`sidecars/nuri-scorer`) belong to the nuri-scorer sidecar and shape the routes it serves from observed traffic, not this projection. The page keeps the projected and the observed apart: it judges the projection only against a cap the response itself reports. Making the cap authoritative is a separate serving change and is not part of this slice; no new serving preference, roster field or second model policy was added.
  Verified: frontend `npm run test` (255 passed across 34 files), `npm run lint`, `npm run format:check`, `npm run typecheck`, `python3 scripts/check_docs.py` (211 Markdown files), `python3 scripts/scan_secrets.py --worktree` (5462 tracked blobs), `git diff --check`. RED-first: the six new frontend cases — the gauge judged against a reported cap of `0.45` and `0.8`, a `70%` share with an unreported cap (absent, `null`, `0`, `1.5`, `NaN`) reading unknown with no borrowed `60%`, the unreported cap named as its own `unknown` anomaly, and the three page-level counterparts (the `45%` caption, the unknown gauge detail with no dashed-line copy, the `Anti-collapse cap unreported` anomaly row) — were run unchanged against the `77fc880b7` page and failed there before the change. UNVERIFIED: CI, a live deployment; no production mutation was performed.
- The proprietary CodeFast PAYG route `codefast_payg_anthropic` is removed from the fork (issue #625). The route served
  closed-source Claude models (`claude-fable-5`, `claude-opus-4-6` … `claude-sonnet-5-5`) from the prepaid balance on
  `https://api.codefast.app/claude-vertex-api`, and it was quarantined since 2026-12-15 (`403 NO_ACTIVE_PACKAGE`,
  `payg_excluded`). It is now gone from the provider registry (`internal/providers/codefast.go`), from the catalog
  (`withCodeFastPAYGClaudeBindings` and its twelve Claude bindings, `internal/router/catalog/codefast_models.go`), from
  the deployment's provider registration (`cmd/router/provider_registration.go`) and from the lifecycle actor
  (`config/nuri-lifecycle.json`: the route moved from `curated_providers` to `skip_providers`, so its listings are never
  followed). The provider name stays in `internal/providers/retired.go` as a retired constant, like `makora`, so a
  stored exclusion entry or a stale credential key that names it is filtered instead of acted on, and the catalog's
  refresh (`withDiscovered`, `internal/router/catalog/discovered.go`) never binds a retired provider, so a stale
  generated discovery file cannot bring the route back either. No proprietary model carries a CodeFast PAYG binding any more, so the
  metered CodeFast lane cannot serve a closed-source model. Unchanged: both Unlimited accounts
  (`codefast_unlimited_openai`, `codefast_unlimited_anthropic`, `codefast_unlimited_openai_2`,
  `codefast_unlimited_anthropic_2`, `CODEFAST_API_KEY` and `CODEFAST_API_KEY_2`), the verified open-model PAYG route
  (`codefast_payg_openai` on `https://api.codefast.app/open-source-api/v1`, explicit model choice only, bound to
  `deepseek/deepseek-v4.1-flash`, `moonshotai/kimi-k3.1` and `qwen/qwen4-max`), the Codex and Nova channels, the
  billing-pool isolation in `codeFastCandidateAllowed`, the never-stop rescue walk, the sponsorship roster and
  `export/model_catalog.json`. The admin catalog row and the exclusion roster no longer name the removed provider, and
  `ValidateCodeFastBaseURL` rejects the retired base. Pinned by the synthetic inventory
  `TestCodeFastPAYGBindingsExistOnlyOnOpenModels`, `TestCodeFastPAYGOpenModelsStayBound`,
  `TestCodeFastUnlimitedBindingsSurviveForBothAccounts`, `TestDiscoveredRefreshCannotBindProprietaryCodeFastPAYG`,
  `TestNoCatalogModelCarriesTheRetiredProprietaryPAYGRoute`, `TestWithDiscoveredNeverBindsARetiredProvider`,
  `TestDeploymentRegistersNoProprietaryCodeFastPAYGProvider`,
  `TestForcedWalkKeepsBothUnlimitedAccounts`, `TestExplicitOpenModelPAYGDecisionStaysDispatchable` and
  `TestForcedWalkNeverSpendsPAYGOnANonPAYGDecision`, `TestRetiredProprietaryCodeFastPAYGKeySuppliesNothing`, plus the
  lifecycle policy tests `test_the_retired_proprietary_payg_provider_is_not_curated` and
  `test_a_refresh_cannot_rebind_the_retired_proprietary_payg_provider`. Rollback is a revert of this commit: it restores
  the provider constant, the binding builder, the registration entry and the policy entry. **UNVERIFIED:** no
  production turn, deployment or release was run; the change is proven by the synthetic inventory and the Go suite only.

## 2026-12-31

- Correction to the #527 Part 2 entry below. Its unauthenticated probe was recorded as "`/open-source-api/v1/models`
  and `/claude-vertex-api/v1/models` answer `401`, i.e. routed". That overstated the evidence: the same auth gate
  answers `401 API_KEY_REQUIRED` for every path under those prefixes, including unknown ones
  (`/open-source-api/v1/does-not-exist-xyz`, `/claude-vertex-api/v9/models`, probed 2026-12-31). A `401` proves the
  prefix is fronted by auth, not that a `/models` route exists. Neither the Open Source nor the Claude API publishes a
  `/models` endpoint (only the Gemini package page does). Before this release the two PAYG listings resolved to the
  public aggregate catalog `GET https://api.codefast.app/v1/models` (200, 91 entries across every API family), so
  the earlier `listed` result was never a PAYG entitlement answer for those surfaces. After the release, discovery on
  the published bases answers `403` for the deployment key while both Unlimited accounts stay healthy; live PAYG
  serving on the new bases is UNVERIFIED (no authenticated PAYG request was made). The published bases stay; this is
  not a revert and not an eligibility change. `docs/CODEFAST-PI.md` carries the same correction.

- Model discovery reports the upstream machine code of a failed listing (issue #571). `ModelListHTTPStatusError`
  gains `UpstreamCode`, read from at most 8 KiB of the failed body (`error.code`, `error.type`,
  `error.details.error_code`) and kept only when it is on a closed allowlist of gateway, authentication, package and
  balance codes (`api_key_required`, `invalid_api_key`, `api_key_not_found`, `turnstile_required`, `forbidden`,
  `permission_error`, `authentication_error`, `not_found_error`, `no_active_package`, `package_not_active`,
  `insufficient_wallet_balance`, `insufficient_credits`, `insufficient_quota`, `model_not_included`,
  `model_access_denied`), lowercased. Any other value, the message and the body are dropped: `Error()` is unchanged,
  nothing else of the body leaves the provider client, and the OpenAI-compatible and Anthropic listers now read a
  failed body capped instead of up to 1 MiB. `GET /internal/v1/model-discovery` adds `upstream_code` (omitted when
  empty) to each provider row and to its warn log; `cmd/model-discovery` carries it into the findings JSON and prints
  `upstream code <code>` in the report and in the failure exit line; `scripts/nuri_model_lifecycle.py` preserves it
  through normalization. Boundaries unchanged: a `403` is still `failed`/`upstream_status`, never `unsupported`; a
  listing failure never enters the entitlement cooldown (`RecordOutcome` is reached only from a dispatch attempt) and
  the lifecycle actor still records the provider under `skipped: listing failed`, binding, offering and retiring
  nothing. The `404` fallbacks (`{base}/models` on both families) keep the code of the last attempt.
  Verified: `go test ./internal/providers/... ./internal/api/admin/ ./internal/dispatch/ ./cmd/model-discovery/`
  with the new `TestNewModelListStatusErrorFromReader_*`, `TestModelListUpstreamCode_*`,
  `TestListModels_ForbiddenKeepsAllowlistedCodeAndNeverTheBody`, `TestListModels_*FallbackKeepsCodeOfLastAttempt`,
  `TestInternalModelDiscoveryHandler_PublishesAllowlistedUpstreamCodeOnly`,
  `TestEntitlementCooldown_IgnoresModelListingFailures`, `TestFailedListingCarriesAllowlistedUpstreamCodeIntoFindingsAndReport`
  and the lifecycle `test_a_failed_listing_keeps_its_upstream_code_for_the_report_and_is_skipped`, all red before the
  change. UNVERIFIED: the production `403` code itself, which needs the next scheduled discovery run; no production
  mutation and no authenticated request were performed.

- CodeFast PAYG routes use the published per-API bases (issue #527 Part 2): `codefast_payg_openai` now points at
  `https://api.codefast.app/open-source-api/v1` and `codefast_payg_anthropic` at `https://api.codefast.app/claude-vertex-api`,
  replacing the retired aggregate-catalog `https://api.codefast.app/v1` and bare-host `https://api.codefast.app`.
  `ValidateCodeFastBaseURL` pins the exact new paths and rejects both retired URLs. Pool isolation is unchanged:
  the PAYG bindings stay `ForceModelOnly` with `EndpointPlanMetered`, the Unlimited routes keep their own pinned
  `https://api.codefast.app/core/packages/unlimited*` endpoints and included pool, and the free-chat sponsorship gate
  still admits only the pinned Unlimited route. No catalog pricing, export, or `golden_credentials_test.go` change.
  Verified: public unauthenticated probes on 2026-12-31 (`https://api.codefast.app/open-source-api/v1/models` and
  `https://api.codefast.app/claude-vertex-api/v1/models` answer `401`, i.e. routed; `/v1/models` answers `200` as the
  aggregate catalog), `go test ./cmd/router/ ./internal/providers/... ./internal/router/... ./internal/dispatch/...
  ./internal/credentials/...`, `go test ./internal/proxy/... ./internal/architecture/...`. UNVERIFIED: live
  authenticated PAYG requests and production entitlement; no production mutation was performed.

- The `router.permanent_error` telemetry sink now follows the same content-capture discipline as the attempt log and the turn-complete logs (issue #507): the known upstream error type (`upstream.error_type`, read from the upstream error body only when it matches `providers.KnownProviderErrorType`) is always present, and the bounded upstream error body (`upstream.error_response`, `upstream.error_response_truncated`) is written only when content capture is enabled, through the configured redactor when one exists. With capture off the sink keeps the status, the error class, the body format, the body byte count, the truncation flag, the upstream request id and the known error type, and emits no provider free text even when no redactor is configured. Status handling, body recovery, routing, accounting, the error bodies returned to clients and the other log sinks are unchanged.
  Verified: `go test ./internal/proxy/... -count=1`, `go test ./internal/architecture/... -count=1`, `go run ./scripts/arch_ratchet -base origin/paymentrequired`, `go vet ./internal/proxy/...`, `golangci-lint run ./internal/proxy/...`, `python3 scripts/scan_secrets.py --worktree`, `git diff --check`, plus the new synthetic regression `TestPermanentErrorSinkKeepsTheUpstreamBodyOutOfTelemetryWithCaptureOff` (failed before the fix: the marker and a credential-shaped token appeared in `upstream.error_response`) and the capture-on controls `TestRecordCallLog_CaptureOffKeepsUpstreamErrorBodyOutOfPermanentErrorEvent`, `TestPermanentErrorDiagnostics_CaptureOnKeepsBoundedRedactedErrorResponse` and `TestPermanentErrorDiagnostics_CaptureOnWithoutRedactorKeepsErrorResponse`. UNVERIFIED: `go test -race` (this host's kernel rejects ThreadSanitizer VMA ranges: `unsupported VMA range Found 47 - Supported 48`); a live production excerpt; no production mutation was performed.

## 2026-12-30

- The read-only Health page (`/ui/health`) is now an at-a-glance console. It adds four separate status cards (serving reliability, unserved operations, active rescues, policy-refresh freshness) with green / amber / red / unknown tones; zero recorded traffic renders `No traffic`, never a green zero. It reads the existing `GET /v1/router/routing-distribution?grid=21` beside `GET /admin/v1/health` and draws the projected Auto model mix per quality-dial position, a single-model collapse gauge against the scorer's `anti_collapse_max_share` (`0.60`), catalog and folding counts (folded wire ids, unpriced and unconfigured bindings), and a reliability-anomaly list that keeps exhaustion, rescues, incomplete evidence, unserved ancillary operations, an unavailable endpoint lookup, unconfigured providers and a projected collapse distinct. Every model id on the page comes from the response: no model id is hardcoded, no threshold names a model, and a missing benchmark score or unmeasured tool quality is not reported as a fault. The copyable mutating refresh commands were removed from `HealthOverview.tsx`; the page renders no step command and issues only the two `GET`s. Verified: frontend `npm run test` (227), `npm run lint`, `npm run format:check`, `npm run typecheck`, and `python3 scripts/check_docs.py` (206 tracked Markdown files). UNVERIFIED: CI, a live deployment; no production mutation was performed.

- Upstream 4xx diagnostics now reach the attempt log, the turn-complete logs and the error journal in a shape that does not leak customer text: every sink carries `upstream_err_type`, taken from the upstream error body only when it matches the existing known provider error type list (`providers.KnownProviderErrorType`), and the free-text upstream message (`upstream_err_body`, redacted and capped at 160 bytes) is written only when content capture is enabled and never to the error journal. Arbitrary provider-supplied `code` values are not persisted at all: a shape-matching token can still carry an opaque customer identifier. With capture off, a provider message that echoes customer text or a credential no longer reaches a log or the journal; the journal message keeps the status, the error class and the known error type. Journal messages are redacted again on write. JSON objects and arrays are removed whole, and a brace or bracket inside a JSON string does not end the blob, so a partial value cannot survive; an unterminated blob removes the rest of the message rather than leaking a partial value, and a short array-index path such as `messages[0].content` is kept. Secrets, bearer tokens, credential assignments, emails and URLs are stripped.
  Verified: `go test ./internal/proxy/... ./internal/errorjournal/...`, `golangci-lint run ./internal/proxy/... ./internal/errorjournal/...`, `go vet ./...`, `go run ./scripts/arch_ratchet -base origin/paymentrequired`, `go test ./internal/architecture/...`, `python3 scripts/scan_secrets.py --worktree`, `git diff --check`, plus the new `TestRedactRemovesJSONWithBracesInsideStrings`, `TestRedactRemovesJSONWithEscapedQuotes`, `TestRedactFailsClosedOnUnterminatedJSON`, `TestRedactFailsClosedOnUnterminatedJSONArray` and `TestRedactKeepsOnlyShortArrayIndexPaths`. UNVERIFIED: `make check-docs` (its Python venv dependency is not installed in this environment), a live production excerpt; no production mutation was performed. The pre-existing `router.permanent_error` telemetry sink still wrote the bounded upstream error body with capture off; that was out of scope there and is fixed separately in the 2026-12-31 entry for issue #507.

- `docs/CODEFAST-PI.md`: replaced the retired CodeFast base URLs with the per-API bases published on
  2026-12-30 (`https://api.codefast.app/open-source-api/v1` for Open Source, `https://api.codefast.app/claude-vertex-api`
  for Claude Messages, `https://api.codefast.app/codex-api/v1`, `.../composer-api/v1`, `.../gemini-api/v1`,
  `.../grok-api/v1`), and separated package access (daily quota, monthly fixed-request, per-API balance, Unlimited
  Plan) from metered PAYG, which the published FAQ excludes account-delivery and monthly fixed-request packages from.
  The guide no longer pins a model list; it points at live discovery (`<base>/models`, and the public aggregate
  `GET https://api.codefast.app/v1/models`, whose entries carry the serving `codefast_api_slug`). The
  `https://api.codefast.app/core/packages/unlimited*` paths the router uses are marked unpublished and unverified,
  and the Unlimited Plan is described as a day or week of access with no daily or weekly request or token quota, only
  rate limits. A `403` quarantine is limited to the confirmed `NO_ACTIVE_PACKAGE` / `payg_excluded` case on that
  exact account and route, with a re-check after an entitlement change; a generic `403`, `401` or transport failure is
  not a permanent exclusion.
  Verified: public unauthenticated probes on 2026-12-30 (`/v1/models` 200 with 91 catalog entries; the published
  per-API bases 401 `API_KEY_REQUIRED`; the bare host 401 `TURNSTILE_REQUIRED`) and the published docs pages listed
  in the guide. UNVERIFIED: account entitlement, per-mode model lists, live requests, CI.
- `.agents/skills/codefast-pi/SKILL.md`: new agent skill matching the runbook, with the same base URLs, the
  package-vs-metered rule, discovery over a fixed model list, the no-secrets rule and the "a client guide does not
  move router constants" boundary. The matching skill did not exist at `origin/paymentrequired`; the router-side
  constants in `internal/providers/codefast.go` still name `https://api.codefast.app/v1` and `https://api.codefast.app`
  and are left unchanged here on purpose.
- The read-only Health page (`/ui/health`, `GET /admin/v1/health`) now reports user-facing
  request evidence beside the existing recorded-operation totals. A request is counted once per
  (`installation_id`, `request_id`) from its main-inference operations, so a request with several
  operations and retries counts once, and an ancillary operation (handover or precompaction
  summary, escalation judge, probe, title, classifier, sub-agent, client compaction) never decides
  whether a user-facing request was answered. Requests with no served attempt are separated into
  `confirmed_exhausted`, `cancelled`, `predispatch_failed` and `incomplete`; only-skipped and
  only-aborted operations no longer read as unanswered users, and unknown evidence stays
  `incomplete`. Existing `recorded_operations`, `answered`, `rescued` and `unanswered` fields keep
  their meaning and the window stays the same `[from, to)`; an older response without the new
  fields still renders. The page keeps the recorded-operation total visible beside the separate
  user-facing request and ancillary-operation tiles, and when the outcome read is `unavailable` or
  `unknown` those tiles show the evidence status instead of zero counts. Verified: `go test
  ./internal/sqlc/ ./internal/api/admin/ ./internal/postgres/ ./internal/telemetry/turnrecord/
  ./internal/server/ ./internal/architecture/ ./internal/router/policy/`, the generated SQL and
  `internal/postgres` adapter against a local PostgreSQL 18.7 instance with all 181 migrations
  applied (successful request with a failing ancillary operation, multi-operation retries counted
  once, rescue by attempt order, aborted, skipped and cancelled requests, pre-dispatch telemetry
  without attempts, confirmed exhaustion, mixed and unknown evidence, `[from, to)` boundaries on
  attempts and telemetry, two installations sharing request and operation ids), frontend `vitest
  run src/components/healthDisplay.test.ts src/components/HealthOverview.test.tsx` (24), `npm run
  test` (193), `npm run format:check`, `npm run lint` and `tsc --project tsconfig.json` (Debian,
  Go 1.26.12, Node v22.21.1, PostgreSQL 18.7). UNVERIFIED: CI, live deployment.

## 2026-12-29

- Added the read-only Health tab to the self-hosted dashboard (`/ui/health`) backed by
  `GET /admin/v1/health`. It shows the deployed release, serving policy release, readiness,
  and answered, rescued and unanswered operations recorded over the last 24 hours. The last
  successful policy refresh is historical. The page does not judge its age. Catalog coverage
  includes wire ids, alias and price flags, saved endpoint counts without key material and
  search and provider filters. The eight catalog refresh steps stay `unknown` because the
  page reads no report files. The page makes no provider calls and cannot change routing.
  Verified: `go test ./internal/api/admin/ ./internal/server/
  ./internal/postgres/ ./internal/telemetry/... ./internal/architecture/...`, `make arch-ratchet
  BASE=origin/paymentrequired`, frontend `npm test`, `npm run typecheck`, `npm run lint`,
  `npm run build` (static export includes `/health`), `sqlc generate` clean (Debian, Go 1.26.12,
  Node v22.24.0). UNVERIFIED: CI, live deployment.

## 2026-12-22

- Context-overflow 400s now carry structured detail beside the unchanged "prompt is too long"
  message: a `context_overflow` object with the served model and provider, the served model's
  context window, the router's token estimate, the requested `max_tokens`, and the upstream's
  own token counts when it reported them. Rendered on every client surface (Anthropic, OpenAI
  chat, OpenAI Responses, Gemini, in-stream error frames) and added to the server log line for
  the context-window-exceeded class. Verified: `go test ./internal/proxy -run TestContextOverflowDetail`
  covers all six surfaces plus the negative case; `make precommit`, `make arch-ratchet`,
  `make inference-boundary` and `golangci-lint` on the changed packages pass locally (Debian,
  Go 1.26.12). UNVERIFIED: CI.

## 2026-12-15

- Added `bench/codefast-unlimited/`: reproducible live benchmark of the four CodeFast unlimited models
  on both protocol bindings (easy/hard custom rounds, HumanEval+ runner [aborted: saturated],
  LiveCodeBench v6 hard-split runner, vision probe, regrade tool, preserved results summary).
  Verified: graders validated against canonical/correct/wrong controls; 192 hard-split runs completed;
  vision 8/8. Datasets are downloaded at run time, not committed.
- `docs/decisions.md`: model-selection decision (qwen4-max/anthropic default), image-input +
  `maxTokens: 32000` host config, official-discriminating-benchmark methodology; deepseek/openai
  workhorse and glm-5.4 avoid recorded as findings, not decisions.
- `docs/CODEFAST-PI.md` + `README.md`: benchmark results table and pointers.
- Safety boundaries preserved: unlimited-only probes, no silent PAYG fallback, credentials read from
  host config at run time (never committed). UNVERIFIED: post-`maxTokens` re-benchmark conversion rate;
  single-run variance.
