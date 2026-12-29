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
- `--confirmation FILE` takes a second findings snapshot so a drop counts as `unavailable` only when both listings dropped it.
- `--endpoint-names` adds the provider key beside the opaque `endpoint-NN` label for local operator use. Default output uses labels only.
- Exit code `0` complete, `2` completeness check failed (reports still written), `1` input error.
- On the real checkout, drop `--root`: it defaults to the repository root and reads `config/nuri-models.yaml`, `internal/router/catalog/catalog_discovered.go`, `internal/providers/*.go` and `config/nuri-lifecycle.json`.

To repeat the check next week: save the fresh `cmd/model-discovery --json` and `--catalog-json` output, then run the command above with `--root` pointing at the serving checkout.

## Report contract

JSON schema `nuri-model-coverage-v1`, deterministic: sorted offers, sorted endpoints, no timestamps, and input SHA-256 hashes under `inputs`. Same inputs produce the same bytes.

Each distinct `(endpoint, upstream_id)` offer appears once with one primary `outcome`:

| Outcome | Meaning |
| --- | --- |
| `measured` | Bound and the pool row carries measured `skills` |
| `awaiting_measurement` | Bound or planned by the lifecycle plan, not measured yet |
| `verified_fold` | Same-model advertised id folded into an existing binding |
| `unpriced` | No published price and no same-provider price to inherit |
| `needs_review` | Ambiguous id, unconfirmed drop, conflicting rows or no decision |
| `disabled` | Endpoint listed under `skip_providers` in `config/nuri-lifecycle.json` |
| `policy_skipped` | Curated endpoint or no Go provider constant |
| `unavailable` | Endpoint dropped the id and a second listing confirmed it |
| `unknown_listing` | Listing failed or endpoint absent from the snapshot: unknown, never deletion |

Every offer also carries `canonical_id`, `binding`, `price_source` (`published`, `estimated` or `none`), the separate facts `listed`, `eligible` (pool row exists) and `verified_served` (skills measured), and a `reason`.

Completeness fails when a distinct offer has no outcome, when rows for one `(endpoint, upstream_id)` conflict, or when an endpoint present in the catalog or pool is absent from the snapshot. An unavailable listing leaves last good catalog data untouched (#162): it is reported as `unknown_listing`, never as deletion.

## Before evidence

Running the lifecycle actor's `plan` directly on the synthetic fixture yields one skipped row for the unpriced aliases `mumble-x` and `syn:mumble-x` (only `mumble-x` is named; `syn:mumble-x` is not accounted), and the failed `delta_relay` listing contributes no offer rows. `scripts/test_nuri_model_coverage.py::test_actor_gap_before_fix_unaccounted_offers` pins that gap; the coverage report accounts for both aliases as `unpriced` and reports the catalog binding on the failed endpoint as `unknown_listing`.

## Upstream reuse

Identity, folding and price rules stay in their owner: the report imports `scripts/nuri_model_lifecycle.py` and reuses `load_findings`, `load_catalog`, `load_policy`, `provider_constants`, `parse_generated`, `Pool`, `catalog_knowledge`, `Identities` and `plan` on an in-memory copy of the checkout state. `scripts/nuri_model_lifecycle.py` and its tests are not edited here (#376 owns them). Endpoint diffing is #394.

## Tests

```sh
python3 -m unittest scripts.test_nuri_model_coverage -v
```

Offline only. Covers deterministic reruns, reordered providers/rows and repeated pages, missing and conflicting outcomes, endpoint absent from snapshot, an unavailable listing, confirmed versus unconfirmed drops, aliases and two unpriced aliases in one group, distinct builds, mixed pricing, disabled and curated endpoints, opaque labels, and read-only behaviour.

## Limits and operator action

- The report reads the snapshot it is given; it cannot tell a provider-side removal from a partial listing. Treat `unknown_listing` as unknown and re-run discovery.
- Modality and capabilities are not in the findings schema yet (#352); the report does not compare them.
- `plan` mirrors the lifecycle actor: providers without a Go constant are `policy_skipped`, so a new provider needs its constant before offers can be planned.
- Canonical ids for new models may embed the provider key (`provider/model`), as the actor generates them; endpoint labels stay opaque.
- Prices marked `estimated` are inherited from the same provider only; re-check when the provider publishes a price.
- Operator action on `FAIL`: fix the conflicting or missing rows in the snapshot or catalog, then rerun before any lifecycle edit. Operator action on `needs_review` or `unpriced`: decide by hand; the report neither binds nor enables anything.
