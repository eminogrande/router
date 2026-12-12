# 402 Router — Open-Model Auto Router

**402 Router** (fork name Nuri) is the open-model routing fork of [weave-os/router](https://github.com/weave-os/router), developed in
[`eminogrande/router`](https://github.com/eminogrande/router) on the `paymentrequired` branch. It keeps the upstream Go
proxy, protocol translation, streaming, tools, BYOK dashboard and PostgreSQL core, and adds four things:

402 Router is a fork of weave-os/router (Apache-2.0); Weave is a trademark of its owner and this project is not affiliated with or endorsed by Weave.

| Pillar | What Nuri provides |
| --- | --- |
| **1. Open models only** | An automatic pool of MiniMax M4, Kimi K3.1 Pro, DeepSeek V4.1 Flash, Inkling 2 Small and Ergo 1.0, with optional GLM-5.4, HY4 and Qwen4. No closed model is required. |
| **2. Self-trained auto router** | Apache-2.0 EmbeddingGemma 2 plus the locally trained XGBoost `v0.3.0` artifact, deterministic rules, Turn-1 session pinning, cost-aware selection and anti-collapse checks. |
| **3. Your subscriptions and tokens** | Flat-rate MiniMax and Kimi capacity first, metered OpenRouter overflow second, configured through the built-in `/ui/` dashboard or environment variables. |
| **4. x402 and MPP payments** | Base USDC x402 v2, Lightning L402/MPP and durable `nuri_sk_*` bearer tokens in the isolated `internal/paymentedge/` package. |

Nuri's **automatic pool** is open-model-only, with zero required lock-in to closed-model vendors. The inherited upstream
proxy still speaks OpenAI- and Anthropic-compatible API formats; that protocol compatibility does not make a closed
model part of the Nuri pool.

## Architecture

```mermaid
flowchart LR
    Client["Client<br/>coding agent · curl · your app"]

    subgraph Edge["Payment edge · internal/paymentedge"]
        Pay["x402 v2 · Base USDC · PayAI<br/>Lightning L402 / MPP"]
        Token["nuri_sk_* bearer tokens<br/>PostgreSQL · cmd/nuri-token"]
    end

    Proxy["Upstream Go proxy<br/>OpenAI · Anthropic · /v1/route"]
    Stage1["Stage 1 rules<br/>tokens · tools · errors · turns"]
    Pin{"Turn-1<br/>session pin?"}
    Embed["nuri-embedder<br/>EmbeddingGemma 2 · 512d ONNX"]
    Score["nuri-scorer v0.3.0<br/>XGBoost difficulty + skill/price map"]
    Config["config/nuri-models.yaml<br/>hot-reloadable open-model pool"]

    MiniMax["MiniMax M4<br/>M Plan"]
    Kimi["Kimi K3.1 Pro<br/>Kimi Code / compatible gateway"]
    Overflow["OpenRouter overflow<br/>Inkling · Ergo · optional models"]

    Client --> Edge --> Proxy --> Stage1 --> Pin
    Pin -- "existing session" --> Proxy
    Pin -- "first turn / escalation" --> Embed --> Score
    Config -. "skills · prices · enabled models" .-> Score
    Score --> MiniMax
    Score --> Kimi
    Score --> Overflow
    MiniMax --> Proxy
    Kimi --> Proxy
    Overflow --> Proxy
```

The pin branch above means “reuse the Go-owned session decision”; it does not recursively call the proxy. See
[the full request walk-through](docs/NURI-ARCHITECTURE.md) for the exact selection, fallback and payment order.
For secrets, TLS, token management and wallet examples, use the [production runbook](deploy/nuri/README.md).

## Changelog

The [Nuri changelog](docs/NURI-CHANGELOG.md) records each build round, its reasons, and its measured results. **Every future Nuri round must append an entry there as part of that round's changes, before the round is pushed.**

## 1. Open models only

The checked-in pool contains eight open-weights models. Five are enabled by default; the other three are opt-in.
Provider choice stays in `config/nuri-models.yaml`, so a model can move to another compatible provider without
retraining the difficulty model.

| Model | Catalog ID | Default provider | Role | Default |
| --- | --- | --- | --- | --- |
| MiniMax M4 | `minimax/minimax-m4` | MiniMax | Balanced coding; deterministic fallback | Enabled |
| Kimi K3.1 Pro | `moonshotai/kimi-k3.1` | OpenAI-compatible gateway | Hard prompts | Enabled |
| DeepSeek V4.1 Flash | `deepseek/deepseek-v4.1-flash` | OpenAI-compatible gateway | Fast, inexpensive turns | Enabled |
| Inkling 2 Small | `thinkingmachines/inkling-2-small` | OpenRouter | Mid-tier coding | Enabled |
| Ergo 1.0 | `amazon/ergo-1.0` | OpenRouter | Higher-difficulty turns | Enabled |
| GLM-5.4 | `z-ai/glm-5.4` | OpenRouter | Balanced coding | Optional |
| HY4 | `tencent/hy4` | OpenRouter | Higher-difficulty turns | Optional |
| Qwen4 35B-A3B | `qwen/qwen4-35b-a3b` | OpenRouter | Mid-tier turns | Optional |

“Open models only” describes routing policy, not a claim that every provider is identical. Provider availability,
context limits, tool support, terms and pricing still need review before enabling a model.

### Measured eight-model calibration

Our live calibration compared `weave-auto` with all eight single-model arms using the same runner and a
three-open-model median judge:

| Measurement | `weave-auto` result |
| --- | ---: |
| Mean judged quality | **0.702** |
| Successful requests | **10/12** |
| Comparison with single-model arms | **Beat all eight on the runner's quality-cost score** |
| Anti-collapse result | **No collapse warning** |

This was a **12-request calibration run**, not the full 300-prompt promotion gate and not an independent benchmark.
Failed requests count as zero quality in the runner. “Zero collapse” means no selected model exceeded 80% of the
run's routed calls; a small run cannot prove long-run diversity. The current default enables five models, so a new
`--all-enabled` run compares those five unless you explicitly enable and fund the optional three.

### Measured 8-task A/B against hosted Weave

We ran the same eight tasks through Nuri and through hosted Weave:

| Measurement | Nuri (self-trained router) | Hosted Weave |
| --- | ---: | ---: |
| Tasks passed | **7/8** | 8/8 |
| Total wall clock | **2,128 s** | 4,538 s |
| Speed | **2.1x faster** | 1.0x baseline |
| Anti-collapse guard | No collapse warning | Not measured |
| Observed route latency | ~21 ms | Not measured |

Nuri was 2.1x faster and passed one task fewer, so this is a latency result, not a quality win. Eight tasks is a small
sample; rerun on your own workload before making capacity decisions.

Measure the currently enabled pool yourself (provider and judge calls cost money):

```sh
export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
python3 bench/nuri/eval_model.py --all-enabled --limit 12 \
  --url https://auto.paymentrequired.com/v1/chat/completions \
  --output bench/nuri/out/calibration.json

# Offline contract check: no network calls and no provider spend.
python3 bench/nuri/eval_model.py --all-enabled --dry-run
```

Use `--limit 300` for a full frozen-holdout replay. Generated reports stay in the Git-ignored `bench/nuri/out/`
directory; review them before publishing measurements.

## 2. Self-trained Apache-2.0 auto router

Nuri does not call a hosted embedding API or learn from live requests. The serving and training code is Apache-2.0;
the benchmark dataset has its own MIT license.

### EmbeddingGemma 2, locally

`nuri-embedder` uses the text-only 270M backbone from
[`google/embeddinggemma-2`](https://huggingface.co/google/embeddinggemma-2), through the pinned
`onnx-community/embeddinggemma-2-ONNX` quantized CPU export. Each input:

1. receives the literal prefix `"task: classification | query: "`;
2. is capped at 512 model tokens;
3. is Matryoshka-sliced to **512 dimensions**; and
4. is L2-normalized after slicing.

Weights download on first boot (about 330 MiB) and are not committed. The Hugging Face revision is pinned, with an
optional SHA-256 check for the ONNX graph.

### XGBoost `v0.3.0`, trained offline

The scorer combines the 512 embedding values with 11 deterministic Stage-1 features. XGBoost predicts
**model-agnostic prompt difficulty**, defined as `1 − mean(available benchmark model scores)`. A separate live-pool
table maps that difficulty, task-domain skills and token prices to an eligible model.

Training used **28,403 prompts**: all **27,203 real prompts** from
[`NPULH/LLMRouterBench`](https://huggingface.co/datasets/NPULH/LLMRouterBench) plus **1,200 casual/short-chat** rows
authored in this repository so the regressor learns the low-difficulty manifold. No live-router traffic is used.

| `v0.3.0` artifact fact | Value |
| --- | ---: |
| Training rows | **28,403** (27,203 LLMRouterBench + 1,200 casual/short-chat) |
| Best boosting iteration | 399 |
| Test MAE, embeddings + Stage 1 | **0.1983** |
| Casual-prompt predicted difficulty, test slice mean | **0.0501** |

The `v0.3.0` manifest records those two metrics only. The last recorded rank-correlation, ablation and split numbers
come from the `v0.2.0` manifest (27,203 rows; 21,739 / 2,679 / 2,785 train/validation/test):

| `v0.2.0` comparison metric | Stage-1 only | Embeddings + Stage 1 |
| --- | ---: | ---: |
| Spearman ρ | 0.2183 | **0.6764** |
| MAE | 0.2915 | **0.2054** |
| RMSE | — | 0.2526 |

Mean-baseline MAE for that `v0.2.0` run was 0.3052. Do not read the `v0.2.0` Spearman as a `v0.3.0` measurement.

The immutable artifact and its manifest live in `sidecars/nuri-scorer/artifacts/v0.3.0/`; the loader verifies the
model SHA-256. Difficulty transfer matters because the benchmark's 33 models do not include Nuri's live models.
The older `v0.1.0` artifact is only a synthetic serving-path bootstrap and makes no quality claim.

### Selection behavior

- **Stage 1:** token estimate, tools, consecutive tool errors, turn depth and pin state require no model call.
- **Turn-1 pinning:** select once, then retain the session model to preserve context and provider prompt caches.
  Repeated tool errors or an explicit override can escalate the pin.
- **2% near-tie savings:** candidates within 0.02 quality of the best are tied; the cheapest estimated candidate wins.
- **Zero-winner drop:** a model with measured `overall_win_rate: 0.0` is ineligible.
- **Anti-collapse guard:** more than 80% share in the rolling window of up to 200 routes raises a warning. Evaluation
  also refuses promotion on a collapse warning; the warning itself is not a silent live rerouting rule.
- **Hot reload:** the scorer checks `config/nuri-models.yaml` for mtime changes on route/readiness calls. A malformed
  edit leaves the last valid pool active.
- **Observed live route latency:** approximately **21 ms** in our serving check. This is not an uncached p95 claim.

Embed and route budgets are 35 ms and 45 ms respectively, inside Go's 50 ms sidecar deadline. An unavailable embedder
can fall back to zeroed embeddings plus Stage-1 features; scorer failure uses deterministic MiniMax M4 when eligible,
and a Go sidecar deadline also selects the configured MiniMax fallback. Cold-cache CPU ONNX inference can exceed these budgets,
so production capacity and cache behavior need their own latency measurements.

### Test a new model without retraining

Add its catalog entry and provider to `config/nuri-models.yaml`, then run one calibration command:

```sh
export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
python3 bench/nuri/eval_model.py --model provider/model \
  --url https://auto.paymentrequired.com/v1/chat/completions \
  --update-config config/nuri-models.yaml \
  --output bench/nuri/out/new-model.json
```

The runner measures per-domain skills and atomically updates the YAML. It does not retrain XGBoost. Review the diff,
prices and failures before enabling the model. For a full policy replacement, the separate promotion gate requires a
strict quality-cost win over both the current Nuri policy and Weave's default cluster scorer on the 300-prompt holdout,
plus candidate p95 route latency strictly below 50 ms.

## 3. Bring your own subscriptions and tokens

Use included subscription capacity before metered API overflow. Our illustrative heavy-coding budget is:

| Component | Approximate monthly cost |
| --- | ---: |
| MiniMax M Plan | ~$50 fixed |
| Kimi Code | ~$50 fixed |
| OpenRouter overflow | ~$50 metered |
| **Total** | **~$150/month**, versus roughly **$350–430/month PAYG** for our comparison workload |

These figures are an example, not a quote or savings guarantee. Provider prices, included quotas, fair-use limits and
your traffic mix change the result. A subscription is not unlimited API credit.

There are two configuration paths:

- **Dashboard:** The built-in `/ui/` BYOK and subscription interface manages supported provider credentials and
  linked accounts. The supplied production Compose file disables the UI by default; enable and protect it deliberately.
- **Environment:** set `MINIMAX_API_KEY`, `OPENROUTER_API_KEY`, and the `OPENAI_GATEWAY_BASE_URL` /
  `OPENAI_GATEWAY_TOKEN` pair used by your Kimi/DeepSeek-compatible gateway. Use placeholders in documentation and
  real values only in your secret manager or Git-ignored env file.

Subscription-aware routing ranks eligible seats by observed included headroom, in-flight work and quota reset data.
Authorized API capacity handles overflow according to the inherited funding rules. A customer key or subscription only
funds its authorized surface; Nuri does not widen credentials across tenants. See
[`docs/SUBSCRIPTION_ROUTING.md`](docs/SUBSCRIPTION_ROUTING.md) for the inherited funding and isolation contract.

## 4. x402 and MPP pay-per-call payments

The isolated `internal/paymentedge/` middleware protects exactly:

- `POST /v1/chat/completions` — OpenAI-compatible inference;
- `POST /v1/messages` — Anthropic-compatible inference; and
- `POST /v1/route` — decision-only routing.

It admits the first applicable method in this order:

| Order | Method | Behavior |
| ---: | --- | --- |
| 1 | **`nuri_sk_*` token** | Authenticates against PostgreSQL, increments use and skips the 402 challenge. |
| 2 | **Existing `rk_*` router auth** | Uses the inherited bearer, `X-Weave-Router-Key` or `x-api-key` path. |
| 3 | **x402 v2** | Verifies and settles exact Base USDC through PayAI before inference; returns a settlement receipt. |
| 4 | **Lightning L402/MPP** | Verifies the macaroon HMAC chain and proves `sha256(preimage)` equals the invoice payment hash. |

Without valid authorization or payment, the edge returns **HTTP 402** and a base64 `PAYMENT-REQUIRED` x402 v2
challenge. The wallet retries with `PAYMENT-SIGNATURE`. An x402-admitted response includes base64
`PAYMENT-RESPONSE`, containing the Base transaction hash. Invalid, underpaid, wrong-asset, wrong-recipient and
facilitator-failed payments are not admitted. Unknown or revoked Nuri tokens return **401**, not a payment challenge.

The default x402 amount is 1000 atomic USDC units (**0.001 USDC**) per protected call. Token administration uses
`cmd/nuri-token`; plaintext tokens are printed once, while PostgreSQL stores their SHA-256 hashes and safe prefixes.
This restores the pay-per-call model of legacy `router.paymentrequired.com`; it is not a claim of byte-for-byte
compatibility with that legacy service.

```sh
# Set NURI_API_KEY to the token printed by `nuri-token add`.
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

See the [payment and token runbook](deploy/nuri/README.md#api-tokens) for administration and wallet flows. Payment
verification does not replace upstream provider credentials: operators still fund the selected MiniMax, Kimi or
OpenRouter call.

## Run it

The production path is the supported starting point:

```sh
# Follow deploy/nuri/README.md to create secrets and seed the internal router key first.
docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
curl --fail http://127.0.0.1:8080/readyz
```

For local container development without the payment edge, use
`ROUTER_PAYMENT_EDGE_ENABLED=false docker compose -f docker-compose.nuri.yml up -d --build`, then configure provider
credentials and ordinary router authentication before sending inference. Do not expose the development stack publicly.

## Honest limits

- The **0.702 / 10-of-12 / eight-model** result is a small operator-run calibration measurement, not an independent
  evaluation or a 300-request result. Rerun it on your workload before making capacity or savings decisions.
- The **21 ms** route observation is not a cold-cache or p95 guarantee. The embedder README publishes slower uncached
  CPU measurements; timeout fallbacks are part of the design.
- The **8-task A/B** is a latency comparison — 7/8 passed in 2,128 s against hosted Weave's 8/8 in 4,538 s. It is not a
  quality win and not a 300-task result.
- `v0.3.0` predicts difficulty, not a per-model winner. New live models need measured skills and current prices.
- `v0.3.0` publishes MAE and the casual-slice prediction only; the Spearman figure above is the `v0.2.0` measurement.
- Subscription prices and the ~$150 versus ~$350–430 comparison are approximate examples, not commitments.
- Open-weight availability and provider terms can change. Keep optional models disabled until you validate them.

## License and provenance

The fork is Apache-2.0, like upstream weave-os/router. EmbeddingGemma 2 is Apache-2.0; XGBoost is Apache-2.0;
`NPULH/LLMRouterBench` is MIT; the 300-prompt golden holdout is Apache-2.0 synthetic data authored for this repository.
See [`LICENSE`](LICENSE), [`NOTICE`](NOTICE) and [`THIRD_PARTY.md`](THIRD_PARTY.md). Model weights are downloaded from
their pinned upstream release and are not vendored here.
