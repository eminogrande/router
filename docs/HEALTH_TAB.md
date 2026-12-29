Created: 2026-12-30
Last edited: 2026-12-30

# Health tab

The self-hosted dashboard (`/ui/`, shipped inside the Go router release) has a read-only **Health** page at `/ui/health`, beside Dashboard. It answers two questions an operator otherwise asks an agent: *is this release still answering requests*, and *is the catalog ready to publish a change*. The two signals are kept apart; a green catalog never implies live health.

## What it reads

One authenticated endpoint, `GET /admin/v1/health` (`internal/api/admin/health_overview.go`), composes facts the process already holds. No new daemon, no live provider call on page load, no control that changes routing.

| Section | Source | Meaning |
|---|---|---|
| Deployed release | `internal/version`, policy registry status | Binary display string, commit, pool release id and SHA, router schema version, serving source when managed admission is on, last successful pool refresh. |
| Observed readiness | The same `CheckHealth` behind `/readyz` | `ready`, `not_ready`, or `unknown` when no checker is wired. Checked at page load; the timestamp is shown. |
| Answered / rescued / unanswered | `router.model_router_inference_attempts` via `turnrecord.ServingOutcomeReader` | Final serving evidence over the last 24 hours, counted per operation (`request_id` + `operation_id`), not per attempt. `answered` includes `rescued` (a failed attempt preceded the served one). `unanswered` counts operations no attempt served, including only-skipped or only-aborted ones. |
| Catalog coverage | `internal/router/catalog` | Canonical model ids, one row per model, every provider binding with its wire id (`UpstreamID`), whether the binding is an alias and whether it is priced, plus image-input and tool-quality evidence. Providers with no credential are listed as unconnected. |
| Connected endpoints | The installation's saved provider keys | Counts only: endpoints per provider, alias count, custom-host count. No key material, endpoint names or hosts leave the process. |
| Refresh checklist | The eight steps below | Status comes from evidence gathered at request time; everything else is `unknown`. |

## Status vocabulary

- `observed` — this process witnessed it now (readiness, release, a served-attempt aggregate).
- `failed` — witnessed and negative (readiness failed). First action: read the router log and `/readyz`; the dashboard itself is not the cause.
- `unknown` — no evidence in this process. Never rendered as healthy. First action is the step's `next_action`.
- `unavailable` (outcomes only) — the attempt store is configured but the read failed. Other sections still render.

Empty traffic is `No recorded traffic`, not an outage. A missing benchmark score is `unknown`, not "no tool support".

## The eight refresh steps

Order follows the [model-catalog-sync skill](../.agents/skills/model-catalog-sync/SKILL.md). The checklist definition is static documentation; per-step status is never hardcoded.

1. **Discovery** — every connected provider's advertised models are listed. `go run ./cmd/model-discovery --router-url <url> --out report.md --json findings.json`.
2. **Normalization** — advertised ids fold into one canonical model per build; variant suffixes fold, build tokens stay separate.
3. **Reconciliation** — catalog and pool match the discovery report.
4. **Provider change** — new providers are typed catalog data, not name branches.
5. **Pool** — every served model has a `config/nuri-models.yaml` entry.
6. **Regenerate** — `go run ./cmd/genprices` and the generated goldens are current.
7. **Verify** — build, tests, architecture ratchet and lifecycle tests pass on the release branch.
8. **Ship** — deployed release answers readiness and post-deploy discovery ran. This is the only step the running process can witness (`observed` when ready, `failed` when not).

Steps 1–7 stay `unknown` until the operator runs them and records evidence; the automation is tracked in issues #388 and #390. Discovery artifacts are not mounted into this view, so the tab reuses the deployed router's own endpoints instead of reading report files. A passing checklist never replaces independent evidence that a request was answered.

## Access and privacy

The route sits behind the same `WithAdminOrAuth` middleware as the metrics endpoints and only exists in self-hosted mode. An admin-cookie session reads every installation's outcomes; a saved routing key reads only its own installation's outcomes and endpoints. Unauthenticated calls get 401. Response bodies carry no prompts, keys, key hashes, raw upstream errors, hosts or tokens. A failed dashboard read leaves serving untouched.

## Tests

Synthetic only: `internal/api/admin/health_overview_test.go` (missing/stale evidence, failed readiness, store failure, alias and binding coverage, unconnected providers, endpoint counts without key material, unauthorized access) and `frontend/src/components/HealthOverview.test.tsx` plus `healthDisplay.test.ts` (separated signals, search/filter, unknown states, retry without leaking the error). SQL is generated by `sqlc` from `db/queries/model_router_inference_attempts.sql`.
