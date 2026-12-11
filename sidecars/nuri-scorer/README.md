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
| `NURI_EMBED_TIMEOUT_MS` | `35` | Strict embed timeout, capped at 35 ms |
| `NURI_ROUTE_DEADLINE_MS` | `45` | Internal route budget, capped at 49 ms |
| `NURI_ARTIFACT_ROOT` | `./artifacts` | Immutable artifact parent |
| `NURI_ARTIFACT_VERSION` | `v0.1.0` | Boot-loaded version |
| `NURI_CAPABILITY_TABLE` | built-in pool | Refreshable JSON or YAML table |
| `NURI_EXCEPTION_MIN_FAILURES` | `3` | Consecutive failures that admit `exception_only` models to a stuck turn |

The embedder accepts `{"text":"..."}` and returns `{"embedding":[...512 values...]}`. Embedder failure or timeout uses zeroed embeddings plus Stage 1 features. Regressor failure or deadline expiry uses the deterministic MiniMax-M4 fallback. If Go supplies candidates, every response selects only that set; a rule targeting an absent model degrades to the best eligible utility.

## Endpoints

- `GET /livez`, `/readyz`, `/capabilities`
- `POST /route`: echoes `route_id` and returns selected roster/provider, candidate utilities, policy label, artifact identities, and route/embed/select timings.
- `POST /outcome`, `/feedback`: acknowledge with 202 only; payloads are not retained and online learning is disabled.

`authoritative_per_turn_selection` is false, preserving Go's Turn-1 session pinning. Set `debug_enabled` on a route request to include difficulty and Stage 1 diagnostics. Prompt text is sent only to the configured embedder and is never logged by this service.

## Artifact identity

`artifacts/v0.1.0` contains a real, tiny XGBoost model trained on synthetic bootstrap data. It proves the serving path and is not a quality-calibrated release. The loader verifies the manifest schema, feature order, dimensions, model size, and model SHA-256 before accepting it. Existing version directories cannot be overwritten. See `training/README.md` for benchmark training and promotion.
