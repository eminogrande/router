# Changelog

Dated, factual changes. Verification boundaries are stated per entry; `UNVERIFIED` marks untested claims.

## 2026-12-30

- Upstream 4xx diagnostics now reach the attempt log, the turn-complete logs and the error journal in a shape that does not leak customer text: every sink carries `upstream_err_type`, taken from the upstream error body only when it matches the existing known provider error type list (`providers.KnownProviderErrorType`), and the free-text upstream message (`upstream_err_body`, redacted and capped at 160 bytes) is written only when content capture is enabled and never to the error journal. Arbitrary provider-supplied `code` values are not persisted at all: a shape-matching token can still carry an opaque customer identifier. With capture off, a provider message that echoes customer text or a credential no longer reaches a log or the journal; the journal message keeps the status, the error class and the known error type. Journal messages are redacted again on write. JSON objects and arrays are removed whole, and a brace or bracket inside a JSON string does not end the blob, so a partial value cannot survive; an unterminated blob removes the rest of the message rather than leaking a partial value, and a short array-index path such as `messages[0].content` is kept. Secrets, bearer tokens, credential assignments, emails and URLs are stripped.
  Verified: `go test ./internal/proxy/... ./internal/errorjournal/...`, `golangci-lint run ./internal/proxy/... ./internal/errorjournal/...`, `go vet ./...`, `go run ./scripts/arch_ratchet -base origin/paymentrequired`, `go test ./internal/architecture/...`, `python3 scripts/scan_secrets.py --worktree`, `git diff --check`, plus the new `TestRedactRemovesJSONWithBracesInsideStrings`, `TestRedactRemovesJSONWithEscapedQuotes`, `TestRedactFailsClosedOnUnterminatedJSON`, `TestRedactFailsClosedOnUnterminatedJSONArray` and `TestRedactKeepsOnlyShortArrayIndexPaths`. UNVERIFIED: `make check-docs` (its Python venv dependency is not installed in this environment), a live production excerpt; no production mutation was performed. The pre-existing `router.permanent_error` telemetry sink still writes the bounded upstream error body with capture off; it is out of scope here and is tracked separately.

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
