Created: 2026-12-29
Last edited: 2026-12-29

# Health tab

The self-hosted dashboard (`/ui/`, shipped inside the Go router release) has a read-only, admin-only **Health** page at `/ui/health`, beside Dashboard. It answers two questions an operator otherwise asks an agent: *is this release still answering requests*, and *is the catalog ready to publish a change*. The two signals are kept apart; a green catalog never implies live health.

## What it reads

One authenticated endpoint, `GET /admin/v1/health` (`internal/api/admin/health_overview.go`), composes facts the process already holds. No new daemon, no live provider call on page load, no write on GET, no control that changes routing.

| Section | Source | Meaning |
|---|---|---|
| Deployed release | `internal/version`, policy registry status | Binary display string, commit, **serving policy** release id and SHA-256, router schema version, serving source when managed admission is on, last successful policy refresh. The policy release is not the Nuri model pool; the page never prints a pool revision. |
| Observed readiness | The same `CheckHealth` behind `/readyz` | `ready`, `not_ready`, or `unknown` when no checker is wired. Checked at page load; the timestamp is shown. |
| Recorded operations (24 h) | `router.model_router_inference_attempts` via `turnrecord.ServingOutcomeReader` | Final serving evidence over the last 24 hours, counted per recorded operation (`request_id` + `operation_id`, plus `installation_id` across installations), not per attempt and not per HTTP request. `answered` includes `rescued`. `rescued` requires a failed attempt with a lower `attempt_index` than the first served attempt. `unanswered` counts operations no attempt served, including only-skipped or only-aborted ones. |
| Catalog coverage | `internal/router/catalog` | Canonical model ids, one row per model, every provider binding with its wire id (`UpstreamID`), whether the binding is an alias and priced, whether the provider is configured, plus image-input and tool-quality evidence. `configured_providers` is the deduped union of environment-configured providers and the admin installation's saved endpoint providers, shown only when the saved lookup succeeded. Configuration does not mean availability: no provider is called. |
| Saved endpoints | The admin installation's saved provider keys, read without creating one | Status `ok` or `unknown`; counts only: endpoints per provider, alias count, custom-host count. No key material, endpoint names or hosts leave the process. A missing admin installation or a failed lookup reads `unknown`; the page then shows no saved-endpoint count and calls remaining providers unconfirmed, not disconnected. |
| Refresh checklist | The exact eight steps of `scripts/nuri_refresh_checklist.py` | Every step is `unknown` in the router: report files are not mounted and are not read. The page only reports process readiness and the binary's version. |

All response arrays serialize as `[]`, never `null`; the page also tolerates null lists defensively.

## Status vocabulary

- `ok` / `ready` — this process witnessed it now (readiness, outcome read, endpoint read).
- `not_ready` — readiness failed. First action: read the router log and `/readyz`; the dashboard itself is not the cause.
- `unknown` — no evidence in this process. Never rendered as healthy. First action is the step's `next_action`.
- `unavailable` (outcomes only) — the attempt store is configured but the read failed. Other sections still render.

Empty traffic is `No recorded operations`, not an outage. A missing benchmark score is `unknown`, not "no tool support". An `unknown` build display string is rejected as release evidence and reads `Unknown`. The last successful policy refresh is labeled historical: it dates the last refresh, not a freshness claim.

## The eight refresh steps

IDs and order follow `scripts/nuri_refresh_checklist.py` exactly: `discover`, `normalize`, `reconcile`, `probe`, `benchmark`, `simulate`, `compare`, `publish`.

1. **discover** — advertised provider models from `go run ./cmd/model-discovery --json findings.json --out findings.md`.
2. **normalize** — `python3 scripts/nuri_model_coverage.py --findings findings.json --json-out coverage.json`.
3. **reconcile** — lifecycle report from `python3 scripts/nuri_model_lifecycle.py --findings findings.json`; resolve every person decision.
4. **probe** — per-binding samples from the separate collector (#382) and `scripts/nuri_binding_probe.py --samples`; a dry-run plan never passes.
5. **benchmark** — operator-triggered weekly evaluation report; a dry run never passes.
6. **simulate** — router replay of the frozen holdout.
7. **compare** — metrics holding current, baseline and candidate; the promotion gate fails closed.
8. **publish** — a dated, non-dry-run release record.

The page shows the exact checklist command with placeholders only for evidence file names. The router does not run these commands, makes no paid calls and never claims a post-deploy discovery ran; the `unknown` state stays until an operator runs the checklist with report files. A passing checklist never replaces independent evidence that a request was answered. The `recorded_operations` aggregate is windowed by `created_at`; an operation whose earlier failed attempt falls outside the 24 h window can read as answered without its rescue.

## Access and privacy

The route is mounted in the self-hosted admin group behind `WithAdminOnly`, like `/admin/v1/paid-wallets`. Only an admin-cookie session succeeds; a valid routing key gets 401. The GET never creates or updates an installation. Response bodies carry no prompts, keys, key hashes, raw upstream errors, hosts or tokens. A failed dashboard read leaves serving untouched.

## Tests

Synthetic only: `internal/api/admin/health_overview_test.go` (missing/stale evidence, exact step ids, empty arrays, failed readiness, store failure, configured vs unconfigured providers, endpoint counts without key material or writes, unauthorized access), `internal/server/health_route_test.go` (routing key rejected, admin accepted), `internal/auth/find_admin_installation_test.go` (read-only lookup), `internal/sqlc/serving_outcomes_queries_test.go` (attempt-index rescue, installation grouping), and `frontend/src/components/HealthOverview.test.tsx` plus `healthDisplay.test.ts`. SQL is generated by `sqlc` from `db/queries/model_router_inference_attempts.sql`.
