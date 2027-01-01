Created: 2026-12-29
Last edited: 2027-01-02

# Health tab

The self-hosted dashboard (`/ui/`, shipped inside the Go router release) has a read-only, admin-only **Health** page at `/ui/health`, beside Dashboard. It shows recorded serving outcomes, the deployed catalog and what Auto would serve. Operators evaluate catalog readiness separately using the [refresh checklist](NURI-REFRESH-CHECKLIST.md).

## What it reads

Two authenticated reads compose facts the process already holds:

- `GET /admin/v1/health` (`internal/api/admin/health_overview.go`) — release, readiness, recorded outcomes, catalog and endpoints.
- `GET /v1/router/routing-distribution?grid=21` (`internal/api/admin/routing_distribution.go`) — the Auto projection over the quality dial, from the same Go scorer that serves.

No new daemon, no live provider call on page load, no write on either read, no control that changes routing. Both are `GET`s; the page issues no other request.

| Section | Source | Meaning |
|---|---|---|
| Deployed release | `internal/version`, policy registry status | Binary display string, commit, **serving policy** release id and SHA-256, router schema version, serving source when managed admission is on, last successful policy refresh. The policy release is not the Nuri model pool. The page prints a **pool revision** of `unknown`: no catalog or policy artifact on trunk carries one, and the serving-policy release is never relabeled as it. |
| Catalog snapshot | The refresh checklist report's `as_of` (`refresh_checklist.as_of`) | The time the catalog evidence was snapshotted, shown as `snapshot_time`. It is the report's own `as_of`, never the request-time `generated_at`. A missing, unreadable or undated report reads `unknown`. |
| Observed readiness | The same `CheckHealth` behind `/readyz` | `ready`, `not_ready`, or `unknown` when no checker is wired. Checked at page load; the timestamp is shown. |
| Recorded operations (24 h) | `router.model_router_inference_attempts` via `turnrecord.ServingOutcomeReader` | Shown beside the request evidence. Final serving evidence over the last 24 hours, counted per recorded operation (`request_id` + `operation_id`, plus `installation_id` across installations), not per attempt and not per HTTP request. `answered` includes `rescued`. `rescued` requires a failed attempt with a lower `attempt_index` than the first served attempt. `unanswered` counts operations no attempt served, including only-skipped or only-aborted ones. It is an operation count, never a count of unanswered users. |
| User-facing requests (24 h) | The same attempts plus `router.model_router_request_telemetry` (`router.upstream`) | `outcomes.user_requests`, counted once per (`installation_id`, `request_id`) over the operations whose purpose is a main inference purpose, so retries and several operations of one request never count twice. `answered` includes `rescued`. A request with no served user-facing attempt is `confirmed_exhausted` only when a dispatched attempt failed and no pre-dispatch, cancelled or unclassifiable attempt exists; `cancelled` when a cancellation was recorded; `predispatch_failed` when only skipped, aborted or funding-authorized attempts (or a `routing_refused` / `funding_refused` request row whose request has no attempt in the window) exist; `incomplete` otherwise. `incomplete` is the honest unknown: client-visible delivery or route exhaustion cannot be proven. |
| Ancillary operations (24 h) | The same attempts | `outcomes.ancillary_operations`, one count per recorded operation whose purpose is not main inference (handover and precompaction summaries, escalation judge, probes, title, classifier, sub-agent and client-compaction calls). They never decide whether a user-facing request was answered. |
| Served by provider (24 h) | The same attempts (`outcomes.served_by_provider`) | One count per answered user-facing request, attributed to the provider of the served attempt with the lowest `attempt_index` across the request's main-inference operations. It is the provider that **actually served** the request: a rescue away from the first route counts against the serving provider, never the first route tried, the policy-selected plan (`plan_provider`) or a configured provider. Requests are keyed by (`installation_id`, `request_id`), so retries, several operations and two installations sharing a request id count once, and ancillary operations never attribute a request. `sample_size` is the sum of the per-provider counts and equals `outcomes.user_requests.answered` for the same `[from, to)` 24 h window; the window is printed beside the table. Configured providers with no served request in the window are listed separately as **absence of evidence in this window**, not as unavailable. This is a different count scope from Provider Accounts usage, which counts `router.upstream` telemetry rows per provider, not answered user requests. |
| Catalog coverage | `internal/router/catalog` | Canonical model ids, one row per model, every provider binding with its wire id (`UpstreamID`), whether the binding is an alias and priced, its **endpoint plan** (`included_subscription`, `metered` or `unknown`), whether the provider is configured, plus image-input and tool-quality evidence. The plan comes from `catalog.EndpointPlanForBinding`, the same evidence that decides funding. An included subscription endpoint carries a nominal `0.010` price, so `priced` alone cannot tell it apart from a metered one; the plan can. An unpriced binding reads `unknown`, never assumed included. `configured_providers` is the deduped union of environment-configured providers and the admin installation's saved endpoint providers, with saved providers included only when the lookup succeeds. If the lookup fails, only environment configuration is known. Configuration does not mean availability: no provider is called. |
| Saved endpoints | The admin installation's saved provider keys, read without creating one | Status `ok` or `unknown`; counts only: endpoints per provider, alias count, custom-host count. No key material, endpoint names or hosts leave the process. A missing admin installation or a failed lookup reads `unknown`; the page then shows no saved-endpoint count and calls remaining providers unconfirmed, not disconnected. |
| Auto distribution | `GET /v1/router/routing-distribution` | One point per quality-dial position (`grid=21`), each carrying the projected model mix and a projected cost. The page merges adjacent positions that project the same mix into one row and orders shares largest first. It is a **projection**, never recorded traffic: observed requests are counted only in the outcome tiles. The response may also carry `anti_collapse_max_share`, the single-model share cap the projection is judged against, when the router has an authoritative value for it. |
| Single-model collapse gauge | The same distribution | The largest share any single model is **projected** to take, judged against the `anti_collapse_max_share` the same response reports: above that cap the gauge reads **Single-model collapse**, at or below it the gauge reads green. A response that reports no usable cap (no field, `null`, or a value outside `(0, 1]`) keeps the largest projected share visible, draws no cap line and claims no verdict — the cap is **unknown**, never a borrowed default. The threshold is a number, not a model id. **Gap:** no Go read reports the cap today. The projection on this page is produced by the Go HMM selection (`internal/router/hmm/selection`), which applies no single-model share cap at all; the anti-collapse cap (`routing.anti_collapse.max_share`, operator-owned in `config/nuri-models.yaml`, default `0.60`) and the per-session collapse guard of #619 (`sidecars/nuri-scorer`) belong to the nuri-scorer sidecar and shape the routes it serves from **observed** traffic, not this projection. Until a Go read reports a cap the gauge stays unknown. |
| Catalog and folding | `internal/router/catalog` | Counts only: canonical models, provider bindings, folded wire ids (wire id differs from the canonical id), models on several providers, distinct wire ids, unpriced bindings and unconfigured bindings. An unpriced or unconfigured binding is not proof of unavailability. |
| Reliability anomalies | Both reads | Readiness failure, exhausted requests, rescues, incomplete evidence, unserved ancillary operations, a failed saved-endpoint lookup, unconfigured catalog providers, a projected collapse and an unreported anti-collapse cap — each listed separately, so no single badge hides a failure. A missing benchmark score or an unmeasured tool quality is **not** listed: absent evidence is unknown, not a fault. |
| Refresh checklist | The exact eight steps of `scripts/nuri_refresh_checklist.py`, plus the report that command wrote when `ROUTER_REFRESH_CHECKLIST_PATH` is set | Each step shows the report's own state (`pass`, `review`, `failed`, `missing`, `stale`), the blocker it names, the evidence age and the report's `as_of` and overall verdict. Without a path or a report every step stays `unknown`; an unreadable report reads `Checklist report unreadable` and keeps every step unknown. `review`, `missing` and `stale` are never rendered as observed. A step the report names twice with contradictory states is dropped and stays `unknown`, never the first word. Each step carries a `runbook_url`, a relative path to the [refresh checklist runbook](NURI-REFRESH-CHECKLIST.md#steps-and-their-producers) already in this repository, rendered as non-navigable source text; it is a source reference, not a link, a served route or a command. The report's `as_of` is also shown as the catalog snapshot time. The router runs no step, and the API no longer sends any step command. The report's own freshness decides whether its verdict is current evidence: see [Checklist freshness](#checklist-freshness). |

Search matches a canonical model id or a binding’s wire id. The provider filter and wire id must match the same binding. With **Configured bindings only** selected, that binding must also have confirmed configuration. The **Plan** filter narrows the table to models with at least one binding of the selected endpoint plan; the plan, the provider and the wire id must match the same binding. A binding without plan evidence (an older build) never matches a plan filter.

All response arrays serialize as `[]`, never `null`; the page also tolerates null lists defensively.

## Summary cards

Four cards, each with a green / amber / red / unknown tone. They stay separate on purpose: no single badge combines serving reliability, unserved operations, rescues and refresh freshness.

| Card | Green | Amber | Red | Unknown |
|---|---|---|---|---|
| Serving reliability (24 h) | every recorded user request answered, no rescue, no incomplete evidence | a rescue, `incomplete` or `predispatch_failed` evidence | a request exhausted every callable route, or none answered | no outcome read, or no traffic |
| Unserved operations (24 h) | `unanswered` is 0 | — | `unanswered` > 0 | no outcome read, or no traffic |
| Active rescues (24 h) | no rescue | a rescue was needed | — | no outcome read, or no traffic |
| Last policy refresh | refreshed within 24 h | older than 24 h, or dated in the future | — | no successful refresh recorded |

**Zero traffic is `No traffic`, never a green zero.** An idle router is not a proven outage and not a pass. A response without request evidence (an older build) still fills the first three cards from the operation totals; only `unanswered` can be read there, so exhaustion is reported as amber rather than red.


## Status vocabulary

- `ok` / `ready` — this process witnessed it now (readiness, outcome read, endpoint read).
- `not_ready` — readiness failed. First action: read the router log and `/readyz`; the dashboard itself is not the cause.
- `unknown` — no evidence in this process. Never rendered as healthy. First action is the step's `next_action`.
- `unavailable` (outcomes and refresh checklist only) — the store or the report path is configured but the read failed; the refresh checklist then keeps every step unknown. Other sections still render. The recorded-operations, user-facing-requests and ancillary-operations tiles all read `Evidence unavailable` (or `Unknown` for `unknown`) instead of zero counts.

Empty traffic is `No recorded operations` (or `No recorded user requests` / `No recorded ancillary operations`), not an outage. On the summary cards it is `No traffic`, never a green zero. The served-by-provider section reads `No served user requests in this window` when zero requests were served, `Unknown` when no attribution was read (or an older build omits `served_by_provider`), and `Evidence unavailable` when the outcome read failed; it never renders a zero table without evidence. `unattributed` answered requests are shown rather than silently dropped. A missing benchmark score is `unknown`, not "no tool support". An `unknown` build display string is rejected as release evidence and reads `Unknown`. The last successful policy refresh is labeled historical: it dates the last refresh, not a freshness claim.

The collapse gauge is a **projection** of the Auto mix over the quality dial; the anti-collapse dampener and the per-session collapse guard of #619 act on **observed** traffic in the scorer sidecar. The page never mixes the two: it judges the projection only against a cap the same response reports, and reports the cap as unknown when the response reports none.

A failed distribution read leaves every other section rendered: the gauge and the distribution rows read `Unknown`, and the anomalies list reports `Auto distribution unread`. The request evidence and the release above are unaffected.

## Checklist freshness

A checklist report is evidence only while it is fresh. The page judges it from
the report's own `as_of` (the same value it shows as the catalog snapshot time),
the request time of the read, and the freshness window the report itself
declares (`max_age_hours`, the `--max-age-hours` of the checklist command,
default 24 h).

- **Fresh** — the report is inside its own window. Its overall verdict and its
  per-step states are shown as the report wrote them.
- **Stale** — the report is older than its window. The summary reads
  `overall unverified` with the report's age and the window it exceeded; a
  historical `pass` step reads `Pass (unverified)`, never a pass; a historical
  failure keeps its word, because a failure is history worth keeping. The
  report's per-step evidence age is shown as `measured at report time`, since
  it dates the step's evidence, not the report.
- **Unknown** — no report, an unreadable report, a missing or unreadable
  timestamp, or a timestamp in the future. The age cannot be judged, so nothing
  in the report is presented as current evidence.

The freshness verdict never reaches the request evidence: the answer rate, the
rescues and the served-by-provider counts are read from the attempt store and
stay independent of the checklist report.

## First action for each warning

| Warning | First action |
|---|---|
| `not_ready` readiness | Read the router log and `/readyz`. The dashboard is not the cause. |
| Exhausted requests | Read the attempt log for the request ids; every callable route refused. |
| Rescues above zero | Check which attempt failed first; the walk recovered, but the failing route is still a signal. |
| Incomplete evidence | Treat as unknown, not a failure. Client-visible delivery could not be proven either way. |
| Unserved operations | Read the recorded operations; no attempt served them. |
| Ancillary operations unserved | Check the summary, probe or classifier path. It never decides whether a user request was answered. |
| Saved endpoint lookup unavailable | Providers read `unconfirmed`, not disconnected. Re-read once the lookup succeeds. |
| Unconfigured catalog providers | Add the credential, or confirm the model is intentionally out of the pool. Configuration is not availability. |
| Single-model collapse | Review the projected mix and the anti-collapse penalty before publishing a catalog change. |
| Anti-collapse cap unreported | The largest projected share is shown, but folding cannot be judged: the distribution response carried no usable `anti_collapse_max_share`. See the gap note in the section table: the Go projection applies no cap of its own. |
| Policy refresh stale | Run the [refresh checklist](NURI-REFRESH-CHECKLIST.md) and review catalog readiness. |
| Checklist report stale | Run the [refresh checklist](NURI-REFRESH-CHECKLIST.md); a report outside its freshness window proves nothing about the current catalog. |

## The eight refresh steps

IDs and order follow `scripts/nuri_refresh_checklist.py` exactly: `discover`, `normalize`, `reconcile`, `probe`, `benchmark`, `simulate`, `compare`, `publish`. Every step shows its relative in-repo `runbook_url` pointing at the [runbook](NURI-REFRESH-CHECKLIST.md#steps-and-their-producers) as non-navigable source text; it is a source reference, not a link or a command, and the page still offers nothing to copy.

1. **discover** — `go run ./cmd/model-discovery --json findings.json --out findings.md --github-repo ''` contacts the running router to list provider models. The empty repository disables issue filing.
2. **normalize** — prepare `deployment-endpoints.txt` from the deployment configuration independently of discovery. List one configured endpoint key per line and exclude secrets. This [scopes the report](NURI-MODEL-COVERAGE.md) to the deployment. Export the matching checkout's catalog with `go run ./cmd/model-discovery --catalog-json catalog.json`. Then run `python3 scripts/nuri_model_coverage.py --findings findings.json --catalog catalog.json --expected-endpoints deployment-endpoints.txt --endpoint-names --json-out coverage.json`. Keep this report local. It contains the provider names required by the [binding probe](NURI-BINDING-PROBE.md).
3. **reconcile** — the lifecycle actor writes the generated catalog and pool. Run it only in a disposable checkout containing the same findings and catalog files. Redirect its JSON summary with `python3 scripts/nuri_model_lifecycle.py --findings findings.json --catalog catalog.json > lifecycle.json`. Review the changes and resolve every `left_for_a_person` decision. The dashboard offers no Copy button for this step.
4. **probe** — per-binding samples from the separate collector (#382) and `scripts/nuri_binding_probe.py --samples`; a dry-run plan never passes.
5. **benchmark** — operator-triggered weekly evaluation report; a dry run never passes.
6. **simulate** — router replay of the frozen holdout.
7. **compare** — metrics holding current, baseline and candidate; the promotion gate fails closed.
8. **publish** — a dated, non-dry-run release record.

Run the checklist command separately with the local reports, including `--reconcile lifecycle.json`. The command produces `refresh-checklist.json`. When `ROUTER_REFRESH_CHECKLIST_PATH` points at that file, the next `GET /admin/v1/health` reads it and shows its per-step state, blocker and evidence age; the file's local paths, hashes and detail payloads are never sent to the browser. A report is read on request only: nothing is polled, scheduled or re-run by the router. The router runs none of these commands and never infers post-deploy discovery from readiness. The page renders no step command and offers no Copy button for any of them, and the API no longer carries a command at all: this view runs nothing and changes no route. A passing checklist never replaces independent evidence that a request was answered. The `recorded_operations` aggregate is windowed by `created_at`; an operation whose earlier failed attempt falls outside the 24 h window can read as answered without its rescue. Request evidence windows attempts on `created_at` and request telemetry on `timestamp`, both `[from, to)`. A request telemetry row is read only when its request has no attempt inside the window, so a request with attempt evidence is never counted twice. The same window applies in reverse to the telemetry path: a request whose attempts all fall outside the window while its `router.upstream` row falls inside is counted from telemetry alone, so it reads `incomplete` or `predispatch_failed` even when an attempt was served just before the window. A request refused before dispatch with no telemetry row is not counted at all; that is missing evidence, not a proven failure.

## Request evidence rules

- One request is one (`installation_id`, `request_id`). Two installations sharing a request id and operation id stay separate.
- An operation is user-facing when its purpose is a main inference purpose in the inference policy registry (`dispatch_class = main_inference`); every other recorded operation is ancillary.
- Classification is conservative: `confirmed_exhausted` needs a dispatched failure (`upstream_status`, `upstream_model_not_found`, `upstream_billing_blocked`, `transport`) and no pre-dispatch, cancelled, aborted or unclassifiable attempt (for example `committed` or `target_mismatch`). A mixed operation reads `incomplete`.
- The rescue flag in request telemetry is not trusted; `rescued` follows the attempt order only (a failed attempt before the first served attempt).
- A probe, title, classifier or sub-agent turn is an ancillary operation, so a failing probe never reads as an unanswered user-facing request.

## Access and privacy

`/admin/v1/health` is mounted in the self-hosted admin group behind `WithAdminOnly`, like `/admin/v1/paid-wallets`. Only an admin-cookie session succeeds; a valid routing key gets 401. The GET never creates or updates an installation. Response bodies carry no prompts, keys, key hashes, raw upstream errors, hosts or tokens. A failed dashboard read leaves serving untouched.

`/v1/router/routing-distribution` is the existing read route on the discovery group. It returns only model ids already published in the catalog, their projected shares, a projected cost and, when the router has one, the single-model share cap (`anti_collapse_max_share`, a number): no credential, no host, no prompt. It takes a `grid` and optional exclusion lists; the page sends `grid=21` and nothing else.

## Tests

Synthetic only: `internal/api/admin/health_overview_test.go` (missing evidence, exact step ids and order, no command in the response, checklist report evidence for every state, unreadable report, empty arrays, failed readiness, store failure, request evidence passthrough, configured vs unconfigured providers, every catalog binding carries a known endpoint plan, endpoint counts without key material or writes, unauthorized access, snapshot time is the checklist `as_of` and never request time, snapshot time and pool revision read `unknown` without evidence, every step shows its runbook source path as non-navigable text and still offers no command), `internal/api/admin/health_overview_boundaries_test.go` (two aliases of one build fold to one canonical model with both bindings flagged as aliases, distinct builds stay distinct models, every binding carries its endpoint plan: an included CodeFast binding with the nominal `0.010` price reads `included_subscription`, a metered binding reads `metered` and an unpriced binding reads `unknown`, never assumed included), `internal/api/admin/routing_distribution_test.go` (grid bounds, exclusion handling, non-HMM refusal, source failure), `internal/server/health_route_test.go` (routing key rejected, admin accepted), `internal/auth/find_admin_installation_test.go` (read-only lookup), `internal/sqlc/serving_outcomes_queries_test.go` (attempt-index rescue, installation grouping, request grouping, window boundaries, served-provider attribution per answered request and its shared window), `internal/refreshchecklist/reader_test.go` (report evidence mapped without local paths or detail, missing report is not an error, malformed or foreign-schema reports rejected, unknown state words dropped, a step named twice with contradictory states is dropped so it stays unknown), `internal/router/catalog/health_boundaries_test.go` (included and metered bindings of one build are distinct plans, an unpriced binding is unknown), `internal/postgres/serving_outcomes_integration_test.go` (gated on `ROUTER_TEST_DATABASE_URL`: served attribution against real PostgreSQL, rescue counted against the serving provider, ancillary operations never attributing, installation scoping, reconciliation with answered requests, all-installations read inside the dashboard budget), `internal/postgres/serving_outcomes_test.go` (a request with several operations, retries, a failing auxiliary operation, a rescued request, an aborted request, cancellation, pre-dispatch telemetry without attempts, confirmed exhaustion, mixed and unknown evidence, served-provider ordering and merging), and on the frontend `frontend/src/components/healthDisplay.test.ts` (recorded-operation totals stay visible beside the separate request and ancillary counts; unavailable or unknown evidence never renders zero counts; served-by-provider keeps serving, configured and unattributed requests apart; the plan filter narrows to the selected plan and must match the same binding; a fresh checklist report keeps its verdict and its observed steps, while a stale report never reads as a pass and keeps its failures), `healthVisuals.test.ts` (zero traffic reads `Unknown`; rescued and incomplete evidence is amber, exhaustion red; the collapse gauge reads the cap the response reports, and a share with no reported cap reads unknown instead of a borrowed default; segment merging; anomaly selection) and `HealthOverview.test.tsx` (the four cards stay separate; the gauge and distribution render model ids from the response only; served-by-provider shows the sample, window and serving provider or Unknown/empty; the binding table distinguishes included, metered and unpriced bindings; the plan filter narrows the table; no copyable command; the refresh re-reads both GETs; the catalog snapshot time comes from the checklist `as_of` and reads `unknown` without evidence, the pool revision reads `unknown`, and every step shows its in-repo runbook path as non-navigable source text; a stale checklist report reads unverified and never shows a current pass while the live answer and rescue metrics stay untouched, and a future or invalid report time reads unverified rather than fresh). SQL is generated by `sqlc` from `db/queries/model_router_inference_attempts.sql`.

The generated SQL and the `internal/postgres` adapter were also run against a local PostgreSQL 18.7 instance with all 181 migrations applied (throwaway probe, not committed): successful request with a failing ancillary operation, multi-operation retries counted once, rescue by attempt order, aborted, skipped and cancelled requests, pre-dispatch telemetry without attempts, confirmed exhaustion, mixed and unknown evidence, `[from, to)` boundaries on attempts and telemetry, and two installations sharing request and operation ids.
