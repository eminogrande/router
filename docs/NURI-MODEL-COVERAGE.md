# Nuri model discovery coverage report

Offline, read-only report that accounts for every advertised model offer in a discovery snapshot (#375). It reconciles the findings snapshot, catalog, pool and lifecycle plan before anyone binds, enables or retires a model. It never writes the catalog or pool and never makes a network call.

## Command

```sh
python3 scripts/nuri_model_coverage.py \
  --findings scripts/fixtures/nuri_model_coverage/findings.json \
  --catalog scripts/fixtures/nuri_model_coverage/catalog.json \
  --root scripts/fixtures/nuri_model_coverage/testdata/root \
  --json-out /tmp/coverage.json
```

- Omit `--markdown-out` to print the Markdown summary on stdout, or pass `--markdown-out FILE`.
- `--confirmation FILE` requires a second findings snapshot with a later `generated_at` so a drop counts as `unavailable` only when both listings dropped it.
- `--expected-endpoints FILE` supplies the offline operator's independent list of configured endpoints. Accepts a JSON array of endpoint keys or one key per line (`#` comment lines are ignored). It scopes deployment completeness without removing evidence: expected endpoints plus discovered endpoints are checked, unexpected discovered endpoints are flagged for review, and catalog or pool endpoints outside that scope are reported separately under `global_only`. Empty, duplicate or malformed lists exit `1`.
- Without `--expected-endpoints` the strict default is unchanged: every catalog, pool and discovered endpoint is in scope and an absent endpoint fails completeness.
- `--endpoint-names` adds the provider key beside the opaque `endpoint-NN` label for local operator use. Default output uses labels only, including the scope summary and global-only section.
- Exit code `0` complete, `2` completeness check failed (reports still written), `1` input error.
- On the real checkout, drop `--root`: it defaults to the repository root and reads `config/nuri-models.yaml`, `internal/router/catalog/catalog_discovered.go`, `internal/providers/*.go` and `config/nuri-lifecycle.json`.

To repeat the check next week: save the fresh `cmd/model-discovery --json` and `--catalog-json` output, write the deployment endpoint list to a file, then run:

```sh
python3 scripts/nuri_model_coverage.py \
  --findings /tmp/findings.json \
  --catalog /tmp/catalog.json \
  --expected-endpoints /tmp/deployment-endpoints.txt \
  --json-out /tmp/coverage.json
```

## Report contract

JSON schema `nuri-model-coverage-v1`, deterministic: sorted offers, sorted endpoints, no timestamps, and input SHA-256 hashes under `inputs`. Same inputs produce the same bytes.

The Markdown tables separate IDs advertised in a successful listing from unconfirmed rows, including missing IDs and failed listings. JSON `counts` includes both columns. Filter `offers` by `listed: true` to count current advertisements. An inventory can account for a failed listing while availability remains unknown.

Each distinct `(endpoint, upstream_id)` offer appears once with one primary `outcome`:

| Outcome | Meaning |
| --- | --- |
| `measured` | Canonical model has a numeric domain score in the pool, including for a planned binding |
| `awaiting_measurement` | Bound or planned by the lifecycle plan, not measured yet |
| `verified_fold` | Same-model advertised id folded into an existing binding |
| `unpriced` | No published price and no same-provider price to inherit |
| `needs_review` | Ambiguous id, unconfirmed drop, conflicting rows or no decision |
| `disabled` | Model disabled in the scorer pool or endpoint listed under `skip_providers` in `config/nuri-lifecycle.json` |
| `policy_skipped` | Curated endpoint or no Go provider constant |
| `unavailable` | Endpoint dropped the id and a second listing confirmed it |
| `unknown_listing` | Listing failed or endpoint absent from the snapshot: unknown, never deletion |

Each offer includes its `canonical_id`, `binding`, `reason` and `price_source` (`published`, `estimated`, `catalog` or `none`). Use `planned` to distinguish a proposed binding from a current one. A measured canonical model can still have a new, untested binding.

- `listed` means discovery actually saw this ID on this endpoint. Check the endpoint status before interpreting a false value.
- `eligible` is false for a disabled model or confirmed removal. Otherwise it is null because eligibility depends on the request, credentials and live router. Skipping an endpoint during discovery does not disable serving.
- `verified_served` is null throughout this offline report. Only a separate routing probe can establish which binding actually answered.

Completeness fails for missing decisions, conflicting rows, inconsistent confirmation, an expected or configured endpoint missing from the snapshot or a listed endpoint that omits a catalog binding from both known and dropped IDs. A failed listing stays visible in `endpoints` with its error class and leaves its offers `unknown_listing`, never `unavailable` and never proof of a healthy endpoint; the last good catalog stays untouched (#162). A pass means every offer was accounted for. It does not certify availability.

With `--expected-endpoints`, the top-level `scope` object lists the expected, unexpected and global-only endpoints (opaque labels by default, provider keys added by `--endpoint-names`). Deployment `offers`, `endpoints`, `counts` and `problems` cover the expected endpoints plus any endpoint discovered in the snapshot. An unexpected discovered endpoint keeps all its offers and is marked `expected: false` with a review note; it does not fail completeness by itself. A missing expected endpoint fails completeness. Global-only catalog or pool providers, their offers and their mapping conflicts stay visible in a separate `global_only` object with its own `endpoints`, `offers`, `counts` and `problems`; they do not fail deployment completeness. Global catalog identity evidence is still passed unchanged to lifecycle matching, so a deployment offer can fold onto a model known only from the global catalog. The strict report without an explicit scope keeps the original shape (no `scope` or `global_only`).

## Fixture example

The lifecycle plan can summarize a group of unpriced aliases in one skipped row. The coverage report lists both `mumble-x` and `syn:mumble-x` as `unpriced`. It also retains the catalog binding on the failed endpoint as `unknown_listing`.

## Upstream reuse

Identity, folding and price rules stay in their owner: the report imports `scripts/nuri_model_lifecycle.py` and reuses `load_findings`, `load_catalog`, `load_policy`, `provider_constants`, `parse_generated`, `Pool`, `catalog_knowledge`, `Identities` and `plan` on an in-memory copy of the checkout state. `scripts/nuri_model_lifecycle.py` and its tests are not edited here (#376 owns them). Endpoint diffing is #394.

## Tests

```sh
python3 -m unittest scripts.test_nuri_model_coverage -v
```

Offline only. Covers deterministic reruns, reordered providers/rows/scope lines and repeated pages, missing and conflicting outcomes, active versus global-only conflicts, endpoint absent from snapshot, missing expected endpoints, unexpected discovered endpoints, malformed and empty scopes, failed and partial listings, an unavailable listing, confirmed versus unconfirmed drops, aliases and two unpriced aliases in one group, distinct builds, mixed pricing, disabled and curated endpoints, global identity matching, opaque labels, and read-only behaviour.

## Limits and operator action

- The report reads the snapshot it is given; it cannot tell a provider-side removal from a partial listing. Treat `unknown_listing` as unknown and re-run discovery.
- The report preserves distinct advertised IDs and follows the lifecycle rules for folding. The findings schema lacks capability evidence. Verify image and tool support with separate probes.
- `plan` mirrors the lifecycle actor: providers without a Go constant are `policy_skipped`, so a new provider needs its constant before offers can be planned.
- By default, provider prefixes in canonical IDs use opaque labels. Upstream IDs and binding strings remain literal for reconciliation. Treat reports as local operator data.
- Prices marked `estimated` are inherited from the same provider only; re-check when the provider publishes a price.
- Operator action on `FAIL`: fix the conflicting or missing rows in the snapshot or catalog, or correct the expected endpoint list if it is wrong, then rerun before any lifecycle edit. Operator action on `needs_review`, unexpected endpoints or global-only conflicts: decide by hand; the report neither binds nor enables anything.
