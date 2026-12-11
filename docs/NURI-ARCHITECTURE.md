# Nuri architecture

Nuri is the open-model auto-routing configuration and policy stack in the `eminogrande/router` fork, on the
`paymentrequired` branch. It adds an open-model scorer, local embeddings, subscription-first operation and a pay-per-call
edge to the Weave Go proxy. This document describes the implemented `paymentrequired` design; the older
[Nuri implementation checklist](NURI-IMPLEMENTATION-CHECKLIST.md) is a historical plan, not the serving contract.

For the short project overview and measured results, start with [`README.nuri.md`](../README.nuri.md). For commands and
secret handling, use the [production runbook](../deploy/nuri/README.md).

## Design boundaries

1. **The Nuri automatic pool contains open-weights models only.** API compatibility with OpenAI or Anthropic does not
   add a closed model to that pool.
2. **Go owns serving policy.** It filters request-compatible candidates, owns session pins and chooses the final
   fallback. The Python scorer ranks only eligible candidates it receives.
3. **Learning is offline.** `/outcome` and `/feedback` acknowledge requests without retaining them or updating a model.
4. **The live pool is data, not a new trained artifact.** Operators can calibrate skills and prices without retraining
   the difficulty regressor.
5. **Payments are isolated at the edge.** `internal/paymentedge/` protects three API paths; provider funding remains a
   separate, authorized operation inside Weave.
6. **No credential crosses its authorized surface.** Client keys, linked subscriptions, operator keys and Nuri bearer
   tokens have distinct roles.

## Request path

```mermaid
flowchart LR
    Client["Client<br/>OpenAI or Anthropic API · /v1/route"]

    subgraph Edge["x402 / MPP + bearer edge · internal/paymentedge"]
        Direction{"Credential or payment"}
        NuriToken["nuri_sk_*<br/>PostgreSQL token store"]
        RouterKey["existing rk_* auth"]
        X402["x402 v2<br/>Base USDC · PayAI verify + settle"]
        MPP["Lightning L402 / MPP<br/>macaroon + preimage"]
        Challenge["HTTP 402<br/>PAYMENT-REQUIRED"]
        Direction --> NuriToken
        Direction --> RouterKey
        Direction --> X402
        Direction --> MPP
        Direction -. "none valid" .-> Challenge
    end

    Go["Weave Go proxy<br/>compatibility · eligibility · dispatch"]
    Rules["Stage 1<br/>deterministic request facts"]
    Pin{"Reusable<br/>Turn-1 pin?"}
    Embed["nuri-embedder<br/>EmbeddingGemma 2 · quantized ONNX"]
    Score["nuri-scorer v0.3.0<br/>XGBoost + live skill/price table"]
    Pool["config/nuri-models.yaml<br/>enabled models · skills · prices"]

    MiniMax["MiniMax<br/>M4 · M Plan"]
    Kimi["Kimi<br/>K3.1 Pro · Kimi Code"]
    OpenRouter["OpenRouter<br/>Inkling · Ergo · optional overflow"]

    Client --> Edge --> Go --> Rules --> Pin
    Pin -- "yes: retain session model" --> Go
    Pin -- "no: first turn or allowed escalation" --> Embed --> Score
    Pool -. "mtime reload" .-> Score
    Score -- "one eligible model/provider" --> Go
    Go --> MiniMax
    Go --> Kimi
    Go --> OpenRouter
```

The backward arrows to Go represent reuse of its existing pin or dispatch state, not another payment pass. The payment
edge runs once on inbound admission. Provider retries, if any, remain inside Weave's normal inference boundary.

### Protected endpoints

| Endpoint | Purpose | Payment-edge protection |
| --- | --- | --- |
| `POST /v1/chat/completions` | OpenAI-compatible inference | Yes |
| `POST /v1/messages` | Anthropic-compatible inference | Yes |
| `POST /v1/route` | Decision-only model/effort route | Yes |
| Health, UI and unrelated API paths | Operations and inherited Weave behavior | Not added by `paymentedge` |

Disabling `ROUTER_PAYMENT_EDGE_ENABLED` removes this extra admission layer; it does not disable Weave's ordinary router
authentication.

## Payment edge

### Admission order

The middleware deliberately uses a fixed order:

1. **Nuri token.** If any supported credential slot contains `nuri_sk_*`, the edge authenticates it against PostgreSQL.
   A valid token skips 402 and is exchanged for the configured internal router credential before reaching Weave.
   Multiple conflicting Nuri tokens, an unknown token and a revoked token are rejected with 401. A token-store outage
   returns 503 rather than falling through to payment.
2. **Existing router key.** A syntactically valid `rk_*` bearer, `X-Weave-Router-Key` or `x-api-key` continues to
   Weave's normal authentication. The payment edge does not mark arbitrary bearer strings as router keys.
3. **x402.** `PAYMENT-SIGNATURE` contains the base64 x402 v2 payment payload. Nuri validates its shape and requirements,
   then calls PayAI `/verify` and `/settle` before allowing inference.
4. **L402/MPP.** `Authorization: L402 <base64-macaroon>:<hex-preimage>` or the `Payment` scheme presents a Lightning
   credential. Nuri validates the packet, macaroon HMAC chain and preimage hash locally.

If no method succeeds, the response is 402 with `Cache-Control: no-store`, a base64 `PAYMENT-REQUIRED` challenge and,
when Lightning is enabled, an L402 `WWW-Authenticate` challenge. A client must not interpret a challenge as payment
proof or inference success.

### x402 v2 on Base

The implemented exact-payment requirements are:

| Field | Value |
| --- | --- |
| Network | Base, `eip155:8453` |
| Asset | Native Base USDC contract, `0x833589fcd6edb6e08f4c7c32d4f71b54bda02913` |
| Scheme | `exact` |
| Facilitator | PayAI, `https://facilitator.payai.network` by default |
| Default amount | `1000` atomic units = `0.001` USDC |
| USDC EIP-712 extra fields | Name `USD Coin`, version `2` |

Nuri checks the accepted network, asset, recipient and amount, and also checks the authorization recipient and value.
It rejects malformed base64/JSON, underpayment, wrong assets, wrong recipients, unsuccessful verification and
unsuccessful settlement. Redirects from the facilitator are not followed.

After settlement, the edge admits the request and returns a base64 `PAYMENT-RESPONSE` receipt containing PayAI's
settlement response, including the Base transaction hash. It also sets `X-Payment-Rail: x402`. Operators must preserve
payment headers in their reverse proxy; the production runbook shows the expected wallet flow.

**Payment is not provider funding.** The settled USDC pays the Nuri API operator. The selected upstream model still
needs an authorized subscription or provider key.

### Lightning L402/MPP

The L402/MPP verifier requires:

- a packet-serialized macaroon with an identifier containing the invoice's 32-byte `payment_hash`;
- a valid first-party HMAC chain rooted at `ROUTER_L402_MACAROON_SECRET`;
- a 32-byte hex preimage whose SHA-256 equals that payment hash; and
- no unsupported third-party caveat.

Lightning can be disabled explicitly with `ROUTER_L402_ENABLED=false`. If it is enabled in production, its macaroon
secret is mandatory.

### Durable `nuri_sk_*` tokens

`cmd/nuri-token` calls the internal token-administration API using `ROUTER_INTERNAL_BEARER`. It supports `add`, `list`
and `revoke`.

- A token is generated from 24 random bytes and has the `nuri_sk_` prefix.
- PostgreSQL stores its SHA-256 hash and a safe display prefix, not plaintext.
- `add` prints plaintext once. `list` exposes metadata and request counts, never the hash or plaintext.
- Authentication and request-count increment happen in one PostgreSQL update.
- Revocation is immediate for subsequent requests.
- The internal administration bearer and internal `rk_*` router key are server secrets, not client Nuri tokens.

This provides the convenient owned-tool and shared-access path associated with legacy `router.paymentrequired.com`,
alongside per-call x402 and MPP. It does not assert compatibility with every legacy client.

## Go-owned routing and session continuity

The Nuri strategy is selected with `ROUTER_DEFAULT_STRATEGY=nuri`; Compose points its `nuri` policy-sidecar name at
`nuri-scorer`. Weave still performs protocol translation, tool/schema handling, model catalog checks, credential
selection, dispatch and streaming. Nuri does not bypass those controls with a provider-specific Python dispatch path.

### Stage 1 facts

Stage 1 runs before semantic scoring and needs no embedding call for deterministic rule hits. Its request facts include:

| Fact | Why it matters |
| --- | --- |
| Estimated input tokens and prompt/message sizes | Difficulty and estimated price |
| Tool schema and tool-call presence | Tool-aware domain and eligibility |
| Consecutive tool errors | Recovery/escalation signal |
| Turn index and message count | First-turn and session-depth signal |
| Image presence | Request compatibility and difficulty |
| Existing session pin | Reuse instead of unnecessary rescoring |

The artifact appends `embedding_available` to these features at inference time, producing 11 numeric Stage-1 features
in total. The scorer mirrors the feature order recorded in its immutable manifest.

### Turn-1 pin

Nuri selects on the first routable turn and reuses the resulting Go-owned pin for the session. This avoids per-action
model oscillation and keeps provider prompt caches warm. Repeated tool errors or an explicit user override can allow
escalation; an ordinary later turn does not trigger semantic model shopping by itself.

The scorer advertises `authoritative_per_turn_selection=false`. It returns a selected eligible roster/provider and
candidate diagnostics, while Go remains authoritative for pin transitions and dispatch.

### Deadline and failure behavior

| Failure | Behavior |
| --- | --- |
| Deterministic Stage-1 rule hit | Select without requesting an embedding |
| Embedder unavailable or over its budget | Continue with zeroed embeddings and Stage-1 features when route time remains |
| XGBoost/feature failure or exhausted scorer budget | Use the scorer's deterministic MiniMax-biased fallback |
| Scorer HTTP failure or Go's 50 ms sidecar deadline | Use Go's configured `minimax/minimax-m4` fallback |
| Explicit policy pin that cannot be honored | Follow Weave's explicit-pin failure behavior rather than silently substituting |
| No configured pool candidate is eligible | Keep Go's candidate eligibility authoritative and score only supplied candidates |
| Malformed live-pool reload | Retain the last known-good table |

The configured scorer budgets are 35 ms for embedding and 45 ms for the overall sidecar route, reserving time for
serialization and Go's fallback below the 50 ms sidecar timeout. These are controls, not proof that every uncached CPU
inference finishes within the budget.

## `nuri-embedder`

The embedder is a CPU FastAPI sidecar using the text backbone from
[`google/embeddinggemma-2`](https://huggingface.co/google/embeddinggemma-2), distributed as quantized ONNX by
`onnx-community/embeddinggemma-2-ONNX`.

| Property | Implementation |
| --- | --- |
| Backbone | 270M text-only; vision and audio configurations are not used |
| Runtime | ONNX Runtime on CPU |
| Input prefix | Literal `"task: classification | query: "` |
| Input window | Latest user text/recent context, hard-capped at 512 model tokens |
| Output | Matryoshka slice to 512 dimensions, then L2 normalization |
| Release identity | Pinned Hugging Face revision; optional ONNX SHA-256 verification |
| Weight storage | Persistent `/models` volume; approximately 330 MiB first download |
| Cache | Bounded normalized-text hash cache; cached vectors avoid ONNX inference |

The service exposes `/embed`, `/livez` and `/readyz`. Readiness means the tokenizer and ONNX session are loaded. Hash
mode exists for deterministic contract tests only; it has no semantic quality and must not be presented as the model.

The **~21 ms live-route observation** reported for Nuri is a point measurement from our serving checks, not a warm/cold
breakdown. The embedder README's uncached CPU benchmark is substantially slower at longer inputs. Treat cache hit rate, input length, CPU allocation and
p95/p99 fallback rate as production metrics; do not quote 21 ms as a universal cold-start latency.

## `nuri-scorer` `v0.3.0`

### Part 1: offline difficulty regression

The training target is model-agnostic:

```text
difficulty(prompt) = 1 - mean(available model scores for that prompt)
```

The source is **28,403 prompts**: all **27,203 real prompts** in the MIT-licensed `NPULH/LLMRouterBench` plus **1,200
casual/short-chat rows** authored in this repository (difficulty labels 0.02–0.15) so the regressor learns the
low-difficulty manifold. Records with unavailable scores are skipped during aggregation, and disjoint benchmark model
pools are handled by averaging the scores that exist. None of Nuri's current live models needs to appear in that
benchmark.

| Dataset | Prompts |
| --- | ---: |
| `NPULH/LLMRouterBench` | 27,203 |
| `nuri_casual_chat` | 1,200 |
| **Total** | **28,403** |

The `v0.3.0` manifest records the total row count and best boosting iteration, not the train/validation/test split
sizes. The `v0.2.0` manifest (27,203 rows) recorded 21,739 / 2,679 / 2,785.

The regressor consumes 512 embedding values followed by the manifest's 11 Stage-1 features. `v0.3.0` fits 400 boosting
rounds with early stopping at best iteration 399, `subsample 0.8` and `colsample_bytree 0.5`. Its manifest records no
fit time; the **7.15 seconds** figure belongs to `v0.2.0` and excludes downloading the benchmark, running EmbeddingGemma
over the corpus and packaging the release.

| `v0.3.0` test metric | Embeddings + Stage 1 |
| --- | ---: |
| MAE | **0.1983** |
| Casual-prompt predicted difficulty, test slice mean | **0.0501** |

`v0.3.0` records no Spearman, RMSE, Stage-1-only or mean-baseline metric. The last recorded values for those come from
`v0.2.0` and must not be quoted as `v0.3.0` measurements:

| `v0.2.0` test metric | Stage 1 only | Embeddings + Stage 1 |
| --- | ---: | ---: |
| Spearman ρ | 0.2183 | **0.6764** |
| MAE | 0.2915 | **0.2054** |
| RMSE | Not used as the comparison headline | 0.2526 |
| Mean-baseline MAE | 0.3052 | — |

The committed manifest binds artifact ID, feature names, training counts, metrics and model SHA-256. Artifact versions
are immutable; the loader rejects a digest or feature-contract mismatch. `v0.1.0` remains a synthetic bootstrap, not a
quality release.

### Part 2: live skill/price mapping

The regressor predicts difficulty, not a live-model winner. `config/nuri-models.yaml` supplies the current mapping:

- `enabled` and `provider`;
- catalog `tier`, `capability` and `difficulty_center`;
- per-domain `skills` and `overall_win_rate`; and
- input/output USD prices per million tokens.

For a candidate with a measured domain skill, the quality estimate blends that skill with difficulty fit. The reported
utility also accounts for estimated token cost and the request's quality/price bias. Automatic selection then applies
these safeguards:

1. Filter out candidates whose measured overall win rate is zero.
2. Respect Go's eligible candidates and preferred models.
3. Prefer the configured provider binding where it is available, preserving subscription-first operation.
4. On repeated tool errors, favor measured coding/tool recovery skill.
5. Find the best quality estimate, treat everything within **0.02** as a near tie, and choose the cheapest near-tie.

Prices must describe the actual funding lane. A fixed subscription's effective accounting can differ from public PAYG
prices, so operators should review configured numbers rather than treating them as live provider quotes.

### Hot reload

The scorer checks the YAML mtime during route and readiness requests. A changed valid file replaces the table without
a container restart. An unreadable or invalid file is ignored and the previous valid table remains active. Disabling a
model is therefore an operational configuration change; changing XGBoost behavior still requires a new immutable
artifact.

### Anti-collapse accounting

The scorer records selected model identities in an in-memory deque of at most 200 routes. A model share **strictly
greater than 80%** sets `collapse_warning` in readiness output. The evaluation runner performs the same check over the
last up-to-200 auto-routed results and includes it in promotion proof.

The warning is observability and a promotion guard, not an automatic load-balancing promise. Zero-winner filtering is
the separate eligibility mechanism. A 12-request run with no warning is evidence only about that run.

## Calibration and promotion are different gates

### Live model calibration

`bench/nuri/eval_model.py` evaluates one model or every enabled model, adds `weave-auto`, scores answers with the median
of three open-model judges, counts failed requests as zero quality and computes:

```text
quality_cost_score = mean_quality / (1 + 1000 * mean_cost_usd)
```

Our reported eight-model calibration run produced:

| Check | Result |
| --- | --- |
| `weave-auto` mean quality | **0.702** |
| `weave-auto` successful requests | **10/12** |
| Single-model comparison | Higher quality-cost score than each of the eight single-model arms |
| Route concentration | No model above the 80% collapse threshold |

This is explicitly a **12-request live calibration result**. It is not a 300-request result, an independent benchmark,
or proof of future cost/quality. The YAML now enables five of those eight models by default; the other three require
explicit enablement and provider funding.

### Live 8-task A/B against hosted Weave

The same eight tasks were run through Nuri and through hosted Weave:

| Measurement | Nuri (self-trained router) | Hosted Weave |
| --- | ---: | ---: |
| Tasks passed | **7/8** | 8/8 |
| Total wall clock | **2,128 s** | 4,538 s |
| Speed | **2.1x faster** | 1.0x baseline |
| Anti-collapse guard | No collapse warning | Not measured |
| Observed route latency | ~21 ms | Not measured |

Nuri was 2.1x faster and passed one task fewer, so this is a latency result, not a quality win, and eight tasks is far
below the 300-prompt promotion gate.

To calibrate one newly added model and atomically write its measured skills:

```sh
export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
python3 bench/nuri/eval_model.py --model provider/model \
  --url https://router.example.com/v1/chat/completions \
  --update-config config/nuri-models.yaml \
  --output bench/nuri/out/new-model.json
```

No XGBoost retraining occurs. Review the generated diff and report before enabling the model. Use `--dry-run` for an
offline deterministic contract check; dry-run numbers are synthetic and are not live quality evidence.

### Full policy promotion

The frozen `bench/nuri/holdout/` set contains 300 Apache-2.0 synthetic prompts and a SHA-256 manifest. A full replay
must explicitly use `--limit 300`; the evaluation CLI's default limit is smaller.

A policy artifact promotion is stricter than single-pool calibration. `bench/nuri/gates.py` requires:

- a strictly higher quality-cost score than the current Nuri policy;
- a strictly higher quality-cost score than Weave's default cluster scorer; and
- candidate p95 route latency strictly below 50 ms.

Missing, non-finite or negative metrics fail closed. The 12-request calibration headline must not be substituted for
these promotion inputs.

## Subscription-first funding

The default five-model pool combines fixed-plan capacity and metered overflow:

| Lane | Typical models | Configuration |
| --- | --- | --- |
| MiniMax M Plan | MiniMax M4 | `MINIMAX_API_KEY` |
| Kimi Code / compatible gateway | Kimi K3.1 Pro; configured DeepSeek lane | `OPENAI_GATEWAY_BASE_URL` and `OPENAI_GATEWAY_TOKEN` |
| OpenRouter overflow | Inkling 2 Small, Ergo 1.0 and optional models | `OPENROUTER_API_KEY` |

The `/ui/` dashboard is Weave's BYOK and subscription management surface for supported providers. Environment-based
provider keys are the direct path in the supplied production Compose deployment, which sets `ROUTER_UI_ENABLED=false`.
Enabling the UI is a separate exposure decision; keep the service behind TLS and Weave's normal authentication.

Our example workload budget is two approximately $50 fixed subscriptions plus approximately $50 of OpenRouter
overflow: **~$150/month versus ~$350–430/month PAYG**. These are measured-workload budgeting assumptions, not universal
savings. Included quotas, provider fair-use rules, overage settings and traffic mix remain authoritative.

Weave's subscription routing prefers observed included headroom, then load and quota-reset signals, with authorized API
capacity as overflow under its funding policy. It does not let one customer's subscription or BYOK credential fund
another installation's turn. See [Subscription routing](SUBSCRIPTION_ROUTING.md) for the complete inherited rules.

## Deployment topology

The production Compose bundle runs:

- the Go server on `127.0.0.1:8080` only;
- PostgreSQL and the Pub/Sub emulator without host ports;
- `nuri-embedder` and `nuri-scorer` on the internal container network only; and
- persistent volumes for PostgreSQL and downloaded embedding weights.

Caddy or nginx terminates public TLS and forwards to loopback. The internal network needs outbound access for model
downloads, provider APIs and PayAI settlement. Back up both PostgreSQL and the production env file; the token table is
durable only if its database volume is durable.

All secrets belong in a Git-ignored env file or secret manager. Documentation examples use placeholders such as
`nuri_sk_replace_with_your_token`, `router.example.com` and environment variable names. Do not commit generated token
output, `.env*`, provider responses containing credentials, payment signatures or full request bodies.

## What to measure before claiming production quality

1. Full 300-prompt quality-cost results against both required baselines.
2. p50/p95/p99 route overhead separated into cache hits, cold embeddings, scorer work and fallback.
3. Upstream success rates, including the two failures observed in the reported 12-request auto run.
4. Route share over sustained traffic, not only a 12-request anti-collapse check.
5. Included-subscription utilization and actual metered overflow spend.
6. Payment verification/settlement failures and token-store availability.
7. Credential-isolation and exactly-once accounting regression tests after any proxy refactor.

## License and data provenance

Nuri and upstream Weave code are Apache-2.0. EmbeddingGemma 2 and XGBoost are Apache-2.0; `NPULH/LLMRouterBench` is
MIT; the golden holdout is Apache-2.0 synthetic data authored for this repository. See `LICENSE`, `NOTICE` and
`THIRD_PARTY.md`. Keep third-party model and dataset license identifiers with their respective artifacts rather than
flattening them into one relicensing claim.
