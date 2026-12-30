# Changelog

Dated, factual changes. Verification boundaries are stated per entry; `UNVERIFIED` marks untested claims.

## 2026-12-30

- Error journal, attempt logs and turn-complete logs now keep a short redacted upstream 4xx error text instead of only the generic `upstream returned status <code>` line: the attempt log gains an `upstream_err_body` field, the turn-complete `upstream_err_body` no longer requires capture mode, and the journal message appends the upstream text to the generic message. The text is capped at 160 bytes, and secrets, bearer tokens, credential assignments, emails, URLs and JSON blobs are stripped; bare JSON arrays and JSON objects are dropped while array-index paths such as `messages[0].content` are preserved.
  Verified: `go test ./internal/proxy/... ./internal/errorjournal/...`, `go vet ./...`, `go run ./scripts/arch_ratchet -base origin/paymentrequired`, `go test ./internal/architecture/...`, `python3 scripts/scan_secrets.py --worktree`, `git diff --check`. UNVERIFIED: a live production excerpt; no production mutation was performed.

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
