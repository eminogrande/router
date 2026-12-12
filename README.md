# 402 Router

![402 Router](docs/assets/402-router-logo.svg)

**402 Router** routes coding-agent and API traffic to a pool of open-weight models instead of one closed vendor. It
keeps the upstream Go proxy — protocol translation, streaming, tools, BYOK, dashboard, telemetry — and adds a locally
trained auto router, a pay-per-call payment edge, refusal and exception paths, a daily self-improvement loop and a Pi
plugin.

**Start here:** [onboarding](docs/ONBOARDING.md) · [status board](docs/STATUS.md) · [changelog](docs/NURI-CHANGELOG.md) · [upstream sync](docs/NURI-UPSTREAM-SYNC.md) · [issue tracker](https://github.com/eminogrande/router/issues)

## What we changed and why

| Problem we hit | What we changed |
| --- | --- |
| Rate limits on a single provider | The pool spans several providers; included subscription capacity is used first, metered overflow second. |
| Refusals from aligned models | Abliterated models are in the pool but eligible only on a turn that carries a refusal signal. |
| Routing collapsed onto one model | An anti-collapse dampener charges a model for share above an even split, and a model above 60% share yields to a healthy peer. |
| No way to pay per call | A payment edge admits x402 v2, Lightning L402/MPP or a `nuri_sk_*` token before inference. |

## What we added

**Auto router.** `nuri-embedder` turns the prompt into a 512-dimension EmbeddingGemma 2 vector on CPU. `nuri-scorer`
runs an XGBoost regressor that predicts prompt difficulty, then maps difficulty, task domain, measured skills and
prices to one eligible model. Deterministic Stage-1 rules (tokens, tools, consecutive tool errors, turn depth, pin)
answer without an embedding call. The first turn of a session pins the model; repeated tool errors or an explicit
override can escalate it. Measured model profiles — per-domain skills, latency, price — live in
`config/nuri-models.yaml` and reload when the file's mtime changes.

**Payment edge.** `internal/paymentedge/` protects `POST /v1/chat/completions`, `POST /v1/messages` and
`POST /v1/route`. In order it admits: a `nuri_sk_*` token (PostgreSQL, hash-only storage), an existing `rk_*` router
key, an x402 v2 exact Base USDC payment verified and settled through PayAI (0.001 USDC per call by default), or a
Lightning L402/MPP credential. Anything else gets HTTP 402 with a base64 `PAYMENT-REQUIRED` challenge. Payment pays the
router operator; the selected upstream model still needs its own credential.

**Open-model pool.** `config/nuri-models.yaml` holds six enabled general models (MiniMax M4, Kimi K3.1, GLM-5.4,
Qwen4 Max, DeepSeek V4.1 Flash, Ergo 1.0), two disabled ones (HY4, Qwen4 35B-A3B), Inkling 2 Small disabled after a
provider stream error, and seven refusal-only models. No closed model is required.

**Refusal and exception paths.** Refusal-only models never win ordinary traffic: they need
`{"refusal": {"detected": true, "confidence": >= 0.80}}` or `{"previous_refusal": true}`, and the check fails closed.
Other exceptions: image turns go only to image-capable models; a model with a measured 0.0 win rate is dropped; if the
embedder is unavailable the scorer continues with Stage-1 features alone; if the scorer fails or misses Go's sidecar
deadline, the configured MiniMax fallback serves the turn; a malformed config reload keeps the last valid pool.

**Self-improvement loop.** `deploy/nuri/auto-improve.sh` runs daily: probe every enabled model (disable after three
failing probes, re-enable after three passing ones), re-measure the pool, retrain into a new immutable artifact
version when new labelled rows appear, promote only when the 300-prompt holdout gate and the 50 ms p95 route budget
pass, and roll back when the daily health test fails or a collapse warning persists for two days.

**Pi plugin.** `clients/x402-pi-router` (`@paymentrequired/x402-pi-router`) registers `x402-router/auto`, keeps
sticky sessions, dispatches context-isolated subagents, shares language servers and compacts long tool loops.

## What we kept from upstream

The Go proxy (`cmd/router`, `internal/proxy`), OpenAI- and Anthropic-compatible protocol translation, streaming and
tool handling, BYOK and subscription credential isolation, the `/ui/` dashboard, PostgreSQL storage and the telemetry
pipeline. Go still owns candidate eligibility, session pins and dispatch; the Python sidecar only ranks the
candidates it is given.

## Measured results

| Measurement | Result |
| --- | --- |
| Training corpus | 28,403 prompts (27,203 `NPULH/LLMRouterBench` + 1,200 casual/short-chat rows) |
| Scorer version | `v0.3.0`, best boosting iteration 399, test MAE 0.1983, casual-slice mean predicted difficulty 0.0501 |
| Earlier scorer | `v0.2.0` on 27,203 rows: Spearman 0.6764 and MAE 0.2054; Stage 1 alone: 0.2183 and 0.2915 |
| Calibration run | 12 requests, 8 models: mean judged quality 0.702, 10/12 successful, beat all eight single-model arms on the runner's quality-cost score |
| A/B against hosted Weave | 8 tasks: 7/8 passed in 2,128 s against 8/8 in 4,538 s (2.1x faster); an earlier run recorded 8/8 in about 2,460 s |
| Route latency | about 21 ms observed in one serving check |
| Collapse behaviour | No collapse warning; the check warns when one model takes over 80% of a 200-route window |

These are small operator runs, not benchmarks: the calibration is 12 requests, the A/B is 8 tasks and is a latency
result rather than a quality win, 21 ms is not a cold-cache or p95 figure, and the `v0.2.0` correlation is not a
`v0.3.0` measurement. Rerun them on your own workload before making capacity decisions.

## Run it

```sh
# Production path; deploy/nuri/README.md covers secrets and the one-time seed step.
docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
curl --fail http://127.0.0.1:8080/readyz

# Local development without the payment edge. Do not expose this stack.
ROUTER_PAYMENT_EDGE_ENABLED=false docker compose -f docker-compose.nuri.yml up -d --build
```

## Add or remove models

Edit `config/nuri-models.yaml`: set `enabled: false` to remove a model, or copy a block and fill in catalog model ID,
provider, tier, capability, difficulty center, skills and per-million-token prices to add one. The scorer reloads
the file when its mtime changes and keeps the last valid pool after a malformed edit. Retraining is not required.

```sh
python3 bench/nuri/eval_model.py --all-enabled --dry-run   # offline contract check, no provider spend
export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
python3 bench/nuri/eval_model.py --model provider/model \
  --url https://auto.paymentrequired.com/v1/chat/completions \
  --update-config config/nuri-models.yaml                  # measures skills; spends provider funds
```

## Issue access tokens

```sh
export ROUTER_URL=http://127.0.0.1:8080
export ROUTER_INTERNAL_BEARER='...'    # from .env.production
go run ./cmd/nuri-token add friend      # prints the nuri_sk_* value once
go run ./cmd/nuri-token list
go run ./cmd/nuri-token revoke key_0123456789ab
```

PostgreSQL stores the SHA-256 hash and a safe prefix, never the plaintext. Revocation is immediate; unknown and
revoked tokens get 401, not a payment challenge.

```sh
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

## Relationship to upstream

402 Router is a fork of [weave-os/router](https://github.com/weave-os/router) (Apache-2.0), developed in
[`eminogrande/router`](https://github.com/eminogrande/router) on the `paymentrequired` branch. We merge upstream
updates daily and contribute pull requests back upstream; the [sync procedure](docs/NURI-UPSTREAM-SYNC.md) keeps this
README ours while preserving upstream inheritance. Weave is a trademark of its owner; this project is not affiliated
with or endorsed by Weave.

The fork stays Apache-2.0: see [`LICENSE`](LICENSE), [`NOTICE`](NOTICE) and [`THIRD_PARTY.md`](THIRD_PARTY.md).
EmbeddingGemma 2 and XGBoost are Apache-2.0, `NPULH/LLMRouterBench` is MIT, and the 300-prompt holdout is Apache-2.0
synthetic data authored for this repository. Model weights are downloaded from their pinned upstream release and are
not vendored here. Details live in the [architecture guide](docs/NURI-ARCHITECTURE.md), the
[operator runbook](deploy/nuri/README.md) and the [changelog](docs/NURI-CHANGELOG.md).
