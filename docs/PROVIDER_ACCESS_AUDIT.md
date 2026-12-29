# Provider access audit

Offline, read-only diff of two snapshots of configured endpoints and model bindings. It reports what provider
configuration changed, which models gained or lost their last available route, which routes are metered instead of
subscription-included, and what remains unknown. It never calls a provider, never edits the catalog or pool, and never
changes ranking, dispatch, failover or billing.

## Commands

Export this week's snapshot from the router's static compiled catalog and built-in provider metadata (offline):

```sh
PATH=/usr/local/go/bin:$PATH go run ./cmd/provider-access-audit -snapshot this-week.json
```

Compare last week with this week:

```sh
PATH=/usr/local/go/bin:$PATH go run ./cmd/provider-access-audit -before last-week.json -after this-week.json
PATH=/usr/local/go/bin:$PATH go run ./cmd/provider-access-audit -before last-week.json -after this-week.json -json
```

Keep snapshot files outside committed paths (for example in `.context/`); identical replays produce `No changes.`.
The command writes only the file named by `-snapshot`; the diff mode writes stdout and nothing else.

Run the synthetic fixtures and checks:

```sh
export PATH=/usr/local/go/bin:$PATH
go run ./cmd/provider-access-audit \
  -before cmd/provider-access-audit/testdata/before.json \
  -after cmd/provider-access-audit/testdata/after.json
go run ./cmd/provider-access-audit \
  -before cmd/provider-access-audit/testdata/outage-before.json \
  -after cmd/provider-access-audit/testdata/outage-after.json
go test -count=1 ./cmd/provider-access-audit/...
go vet ./cmd/provider-access-audit/
go run ./scripts/arch_ratchet -base origin/paymentrequired
```

Identical replay check:

```sh
go run ./cmd/provider-access-audit \
  -before cmd/provider-access-audit/testdata/outage-after.json \
  -after cmd/provider-access-audit/testdata/outage-after.json
```

## Snapshot format

Schema `provider-access-snapshot-v1`. Names and provider ids are opaque keys; the audit never infers model identity,
protocol or plan from substrings.

- `endpoints[]`: `id`, `provider`, `protocol`, `plan` (`subscription`, `payg`, `unknown`), optional `plan_limits`,
  `status` (`available`, `listing_failed`).
- `bindings[]`: `model`, `endpoint`, `upstream_id`, optional `force_model_only`, `subscription_overflow_only`,
  and `price` with `provenance` (`included`, `payg`, `catalog`, `explicit_zero`, `estimated`, `missing`) and optional
  `input_usd_per_1m` / `output_usd_per_1m`.
- `force_model_only` means forced-only (not Auto); `subscription_overflow_only` means overflow-only. The audit reuses
  `catalog.RoutableBindings` semantics so eligibility matches serving.
- `included` is subscription inclusion and may carry plan limits. `explicit_zero` is an operator-configured zero
  incremental price. `missing` and `estimated` are never treated as free service.

The exporter reads the statically compiled Go catalog (`catalog.Models`), `catalog.UpstreamIDFor`,
`providers.FamilyFor`, `providers.CodeFastBillingPool` and `binding.CodeFastIncluded`. It does not read runtime
configuration, environment-driven endpoints, database state or live provider listings: `-snapshot` describes what the
built binary's catalog knows, not what a deployment is configured to call. To audit configured endpoints, write a
snapshot by hand or from deployment configuration using the schema above; `-before`/`-after` only read snapshot files.

Plans come only from explicit metadata: CodeFast billing pool metadata (`unlimited` becomes `subscription`, `payg`
becomes `payg`) and the explicit CodeFast subscription providers. Every other provider, including providers in a known
protocol family or registered custom protocol, exports `plan: unknown`; the audit never assumes a provider is PAYG
from its protocol, family or registration. CodeFast unlimited-pool bindings become subscription routes with
`included` provenance; CodeFast PAYG-pool bindings become separate `payg` routes. Catalog entries without positive
rates export as `missing`, never as explicit zero.

Snapshots are validated before comparison: `endpoints` and `bindings` must both be present arrays (an empty array is
valid, a missing key or `null` is rejected), unknown fields and trailing data after the JSON document are rejected,
rates may not be negative, and an `explicit_zero` price with a nonzero rate is rejected. Malformed input is an error
rather than a route loss.

## What the report sections mean

- **Endpoints added/removed/changed/unavailable**: removed endpoints are deliberate configuration removal;
  `listing_failed` is an outage and leaves access unknown.
- **Routes added/removed/changed/unverified (outage)**: every route shows provider, protocol, plan, plan limits,
  upstream build, price provenance/rates and `auto`, `forced-only` or `overflow-only` eligibility.
- **Models**: gains, last-route loss, outage-unknown, newly metered-only (explicit payg plan), unknown-plan-only
  or explicitly-zero-only transitions, and Auto eligibility changes. Outages never appear as last-route loss or
  deliberate route removal.
- **Plan transition rules**: plan access and numeric price are separate facts. A model counts as newly metered-only
  only when it had a no-incremental-price route before (subscription `included` or `explicit_zero`) and every
  remaining available route is now on an endpoint whose plan is explicitly `payg`. The numeric rate is reported
  separately: a `payg` route without input/output rates is listed in Unknowns as `rate unknown`, and `missing` or
  `estimated` prices stay unverified; neither upgrades nor downgrades the plan claim. Positive `catalog` numbers on
  an endpoint whose plan is `unknown` do not establish a metered plan, so such a model is listed as
  unknown-plan-only with a "possible plan transition" review flag instead. An `explicit_zero` route still has no
  incremental price, so metered plus zero is not a plan transition. Losing `included` while only `explicit_zero`
  routes remain is reported separately as explicit-zero-only; `explicit_zero` to an explicit `payg` plan is a plan
  transition. If the former included route is behind a `listing_failed` endpoint the transition is reported as
  outage uncertainty instead of a deliberate plan change, even when an `explicit_zero` route remains.
- **Subscription inclusion is not free service**: an `included` route means the request is covered by the
  subscription plan and may carry plan limits; limits are reported textually and the route is never described as
  free or unmetered.
- **Unknowns**: missing/estimated prices, payg or catalog prices without rates, explicit zero rates, subscription
  limits, plan contradictions and failed listings. Unknowns are retained on replays even when nothing changed.
- **Review flags**: plan transitions, possible plan transitions, lost last routes, lost Auto eligibility with only
  forced routes remaining, and plan changes. These are review prompts, not automatic config edits.
- **No changes**: replaying identical snapshots reports `No changes.` even when both contain a persistent
  `listing_failed` endpoint or an existing plan warning; those stay in Unknowns. A newly failed or recovered endpoint,
  or a changed route, is reported as a change.

## Eligibility and funding boundaries

`eligibility` classifies one binding as `auto`, `forced-only` or `overflow-only` by reusing
`catalog.RoutableBindings` on that binding. It is a static catalog classification only: it does not prove that a
request will select the route, that a credential exists, or that the turn can be funded.

Existing funding restrictions are not evaluated or changed by this tool: a client-supplied key serves only its
inbound surface's provider, a BYOK gateway displaces other providers, BYOK and subscription credentials never fund
another installation's turn, subscription overflow routes are only reached under the existing overflow rules, and
credits fund a turn only after the customer's own options are exhausted. Eligibility, overflow-only and forced-only
flags are reported for review; they do not widen credentials or authorize a paid fallback.

## Fixtures

`cmd/provider-access-audit/testdata/` covers two protocols on one included subscription plan, an equivalent metered
endpoint, an unrelated provider, missing/estimated/explicit-zero prices, different upstream builds, deliberate
removal, addition, changed build/price, forced-only eligibility loss, and a listing outage. `audit_test.go` renames and
reorders endpoints and models with opaque labels, includes a provider-name decoy, and verifies fixture bytes are
unchanged.

## Boundaries and verification

The audit only reads catalog/provider metadata and snapshots; it does not modify pricing, ranking, rescue, failover,
dispatch or billing. Existing credential and billing boundaries remain pinned by the unchanged tests below:

```sh
PATH=/usr/local/go/bin:$PATH go test ./internal/router/catalog/... ./internal/dispatch/...
PATH=/usr/local/go/bin:$PATH go test ./internal/proxy -run 'TestCodeFastUnlimitedFailureNeverCallsPAYG|TestGolden|TestSpentCodexPoolNativeOnlyContinuationIsServed'
```

## Limitations

- Snapshots are point-in-time configuration, not live quota or availability probes. Mark `listing_failed` from the
  operator's own offline evidence; the tool makes no live calls.
- Model and endpoint identity are exact keys: aliases and builds are never folded.
- Price provenance comes from the explicit snapshot fields or catalog metadata; estimated prices remain unverified and
  missing rates remain unknown. The audit does not calculate spend or ranking cost.
- Subscription limits are reported textually; the audit does not enforce or measure quota headroom.
- Paid-transition flags compare no-incremental-price and explicit `payg` plan routes in the two snapshots; they do
  not authorize paid fallback, prove what a particular request will select, or prove that a payg route is billable to
  a given tenant.
- Plans for non-CodeFast providers stay `unknown` in exported snapshots because the catalog carries no pool metadata
  for them; an operator-provided snapshot may set an explicit plan, and the tool trusts only that field.
- Read-only by construction: it does not write `config/nuri-models.yaml`, measured skills or serving defaults.

## Operator action

Export a snapshot before and after a provider change, run the diff, and review every flag. For a listing outage,
retry the listing before treating routes as removed. For a plan transition or lost last route, decide explicitly
whether the change is intended before deploying; this tool makes no config change.
