# Nuri scorer sidecar

Nuri implements Weave Router's `policy_router_v1` HTTP contract. It combines deterministic Stage 1 rules, an offline XGBoost difficulty regressor, and live-pool quality/price mapping. It never learns from serving traffic.

## Run

```sh
python3.12 -m venv /tmp/nuri-scorer-venv
/tmp/nuri-scorer-venv/bin/pip install -e '.[dev]'
/tmp/nuri-scorer-venv/bin/pytest
PORT=8090 /tmp/nuri-scorer-venv/bin/uvicorn app:app --host 0.0.0.0
```

Or build `Dockerfile` and publish port 8090. Configure Weave with:

```sh
ROUTER_POLICY_SIDECARS='{"nuri":"http://nuri-scorer:8090"}'
```

| Variable | Default | Purpose |
|---|---|---|
| `PORT` | `8090` | HTTP listen port |
| `NURI_EMBEDDER_URL` | empty | Optional 512d `POST /embed` endpoint |
| `NURI_EMBED_TIMEOUT_MS` | `180` | Embed timeout in milliseconds; values below 1 ms are raised to 1 ms |
| `NURI_ROUTE_BUDGET_MS` | `240` | Internal route budget in milliseconds; values below 5 ms are raised to 5 ms |
| `NURI_ARTIFACT_ROOT` | `./artifacts` beside `artifacts.py` | Immutable artifact parent |
| `NURI_ARTIFACT_VERSION` | `v0.3.0` | Boot-loaded version |
| `NURI_CAPABILITY_TABLE` | built-in pool | Refreshable JSON or YAML table |

The embedder accepts `{"text":"..."}` and returns `{"embedding":[...512 values...]}`. Embedder failure or timeout uses zeroed embeddings plus Stage 1 features. Regressor failure or deadline expiry uses the deterministic fallback, which forces `capability_table.DEFAULT_MODEL` (`minimax/minimax-m3.1-flash`). If Go supplies candidates, every response selects only that set; a rule targeting an absent model degrades to the best eligible utility. Both deterministic targets (`stage1.GREETING_MODEL` and `DEFAULT_MODEL`) must therefore stay in the open-only pool: `internal/router/catalog/scorer_deterministic_targets_test.go` pins each to a `SourceOpenSource` catalog row with published-weight evidence, so a model that leaves the pool (#662) cannot remain a target.

## Candidate set rule

The scorer ranks exactly the routes Go offers and never narrows them to the pool table: Go owns pool discipline and filters candidates before calling the sidecar. A route whose model is not in the pool table is therefore still scored. An offered model without measurements is an untrained newcomer; it keeps its roster identity and competes on a capability derived from its catalog tier, so a new model can earn its place by being tried. On a `high`-difficulty turn (or a tool-error escalation) beside measured candidates that tier guess is not trusted to win: the newcomer is ranked below the best measured candidate, outside the near-tie band and without the speed bonus, and its reported utility is capped the same way, so neither price nor throughput can hand it a hard turn before `config/nuri-models.yaml` carries a measured row for it (issue #513). The prior is a floor, not an exclusion: the newcomer is still scored, still serves when it is the only route or on easier turns, and still beats measured candidates weaker than its prior. The scorer drops a candidate on its own only when the pool file sets `enabled: false` for it, its measured overall win rate is zero, it is text-only on a media turn, or it is refusal-only and the request carries no refusal signal. Without `NURI_CAPABILITY_TABLE` the built-in table in `capability_table.py` applies; the tests pin that it stays in step with `config/nuri-models.yaml`. Decision record: issue #278.

## Endpoints

- `GET /livez`, `/readyz`, `/capabilities`
- `POST /route`: echoes `route_id` and returns selected roster/provider, candidate utilities, policy label, artifact identities, and route/embed/select timings.
- `POST /outcome`, `/feedback`: acknowledge with 202 only; payloads are not retained and online learning is disabled.

`authoritative_per_turn_selection` is false, preserving Go's Turn-1 session pinning. Set `debug_enabled` on a route request to include difficulty and Stage 1 diagnostics. Prompt text is sent only to the configured embedder and is never logged by this service.

## Artifact identity

`artifacts/v0.3.0` is the boot-loaded default: an XGBoost model trained on 28,403 rows (27,203 `NPULH/LLMRouterBench` plus 1,200 casual-chat rows). `artifacts/v0.1.0` is the bootstrap model trained on 96 synthetic rows that proved the serving path. The loader verifies the manifest schema, feature order, dimensions, model size, and model SHA-256 before accepting it. Existing version directories cannot be overwritten. See `training/README.md` for benchmark training and promotion.
