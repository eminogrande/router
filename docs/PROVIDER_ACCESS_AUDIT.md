# Provider access audit

Offline, read-only diff of two snapshots of configured endpoints and model bindings. It reports what provider
configuration changed, which models gained or lost their last available route, which routes are metered instead of
subscription-included, and what remains unknown. It never calls a provider, never edits the catalog or pool, and never
changes ranking, dispatch, failover or billing.

## Commands

Export this week's snapshot from the router's current catalog and provider metadata (offline):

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

Run the synthetic fixtures and tests:

```sh
PATH=/usr/local/go/bin:$PATH go run ./cmd/provider-access-audit \
  -before cmd/provider-access-audit/testdata/before.json \
  -after cmd/provider-access-audit/testdata/after.json
PATH=/usr/local/go/bin:$PATH go run ./cmd/provider-access-audit \
  -before cmd/provider-access-audit/testdata/outage-before.json \
  -after cmd/provider-access-audit/testdata/outage-after.json
PATH=/usr/local/go/bin:$PATH go test ./cmd/provider-access-audit/...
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

The exporter reads the live Go catalog (`catalog.Models`), `catalog.UpstreamIDFor`, `providers.FamilyFor`,
`providers.CodeFastBillingPool` and `binding.CodeFastIncluded`. CodeFast unlimited-pool bindings become subscription
routes with `included` provenance; CodeFast PAYG-pool bindings become separate `payg` routes. Catalog entries without
positive rates export as `missing`, never as explicit zero.

## What the report sections mean

- **Endpoints added/removed/changed/unavailable**: removed endpoints are deliberate configuration removal;
  `listing_failed` is an outage and leaves access unknown.
- **Routes added/removed/changed/unverified (outage)**: every route shows provider, protocol, plan, plan limits,
  upstream build, price provenance/rates and `auto`, `forced-only` or `overflow-only` eligibility.
- **Models**: gains, last-route loss, outage-unknown, newly metered-only or explicitly-zero-only transitions, and Auto
  eligibility changes. Outages never appear as last-route loss or deliberate route removal.
- **Unknowns**: missing/estimated prices, explicit zero rates, subscription limits, plan contradictions and failed
  listings.
- **Review flags**: paid transitions, lost last routes, lost Auto eligibility with only forced routes remaining, and
  plan changes. These are review prompts, not automatic config edits.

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
- Paid-transition flags compare included and metered routes in the two snapshots; they do not authorize paid fallback
  or prove what a particular request will select.
- Read-only by construction: it does not write `config/nuri-models.yaml`, measured skills or serving defaults.

## Operator action

Export a snapshot before and after a provider change, run the diff, and review every flag. For a listing outage,
retry the listing before treating routes as removed. For a paid transition or lost last route, decide explicitly
whether the change is intended before deploying; this tool makes no config change.
