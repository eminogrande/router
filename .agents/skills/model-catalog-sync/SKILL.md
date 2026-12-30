---
name: model-catalog-sync
description: Add or change providers and models, scan what providers offer, fold the same model across providers, update the auto-router pool, verify and ship. Use when adding a provider, when provider model lists change, or before any deploy that touches the catalog.
context: fork
---

# Model and provider sync

Goal: every model any connected provider offers is a candidate, the same model is one
candidate, and the auto router chooses among them by score. No provider or model name is
special-cased in code. Names live in data: `config/nuri-models.yaml`, the generated
`internal/router/catalog/catalog_discovered.go`, and provider registration.

## What exists today (2026-12-28)

- Catalog: static Go rows (`internal/router/catalog`), one logical model id per model, one
  binding per provider with that provider's upstream id and price.
- Discovery: `go run ./cmd/model-discovery --router-url <url> --out report.md --json findings.json`
  lists every connected provider from the running router and compares with the catalog. Needs
  `ROUTER_INTERNAL_SERVICE_TOKEN`. `--catalog-json <path>` dumps the checkout catalog.
- Lifecycle actor: `scripts/nuri_model_lifecycle.py` turns findings into catalog edits, measures
  models, and opens one pull request. It follows every listed provider except OpenRouter, binds
  every advertised id, folds same-model ids, retires dropped ids, and never invents a price from
  another provider. The daily workflow runs it at 05:30 UTC.
- Auto routing: the scorer ranks the candidates Go sends it. A model missing from
  `config/nuri-models.yaml` is scored on a tier default until measured; `enabled: false` removes it.

## Steps

0. Checklist: after steps 1 to 6, run `python3 scripts/nuri_refresh_checklist.py --as-of <iso-time> --<step> <file> ... --json-out checklist.json`
   over the evidence files those steps wrote. See [docs/NURI-REFRESH-CHECKLIST.md](../../../docs/NURI-REFRESH-CHECKLIST.md).
   It is read-only and offline; exit 0 means every step passed, 3 means something is review, failed, missing or stale.
   Run it daily after the lifecycle run, weekly with benchmark, simulate and compare, and on every provider change or upstream merge.
   A dry run, a skipped step or an old report is never PASS. Nothing to roll back: it writes only its two reports.
1. Scan: run discovery against the running router, or read issues labelled `model-discovery`
   (#304 unbound, #305 dropped) from the last scheduled run.
2. Fold: let the actor decide identity. Check its report for `Folded into an existing binding`
   and `left_for_a_person`. Variant suffixes (`:floor`, `:nitro`) and route wrappers (`hf:`)
   fold; 4-digit build tokens (`-1017`, `-1214`) stay separate models.
3. Provider change: today a new provider needs a Go constant, family, key env var and base URL in
   `internal/providers` and `cmd/router`. Never branch on a provider or model name string in
   logic; add a typed catalog field instead (see `add-model-or-quirk`).
4. Pool: add or edit the entry in `config/nuri-models.yaml`. `provider:` is a preference hint only;
   the router may serve the model from any bound provider.
5. Regenerate: `go run ./cmd/genprices` (prices, statusline, install scripts, exports).
   Proxy goldens: `go test ./internal/proxy -run TestGolden -update` only after the code compiles.
6. Verify: `go build ./...`, `go test ./...`, `go run ./scripts/arch_ratchet -base upstream/main`,
   `python3 -m unittest scripts.test_nuri_model_lifecycle`, `python3 bench/nuri/eval_model.py --all-enabled --dry-run`.
7. Ship: merge, then deploy (see below). Pushing a workflow file needs a token with `workflow` scope.

## Deploy checklist

1. Server env first: provider keys and base URLs (never in the repo). Empty key = provider off.
2. Build and restart the router; confirm `/readyz` and `/v1/version`.
3. Run discovery once after the deploy and review the report.
4. Keep a second inference route that does not depend on the router (a direct provider endpoint in
   the coding agent) so a broken router can still be fixed.

## Pitfalls seen

- Discovery matches advertised ids to catalog rows by exact string only. Same weights under two
  provider names (Synthetic `hf:Amazon-FMR/Ergo` vs OpenRouter `amazon/ergo-1.0`) were two models
  until unified. Prove identity from the model card before unifying.
- A provider that lists a model is not proof of credit. Listing works with an empty balance.
- CodeFast offers the same build under an alias (`codefast…`) and several route variants; folding
  handles it, but check the report before merging a large catalog change.
- `/tmp` on the dev box is cleaned while agents work. Keep artifacts under `/root/`.
- The dev box may lack Go, `make` and pytest; install them before running the checks.
