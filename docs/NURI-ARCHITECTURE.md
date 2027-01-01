# Nuri architecture

Nuri is the auto-routing configuration and policy stack in the `eminogrande/router` fork, on the
`paymentrequired` branch. It adds a configurable model scorer, local embeddings, subscription-first operation and a pay-per-call
edge to the Weave Go proxy. This document describes the implemented `paymentrequired` design; the older
[Nuri implementation checklist](NURI-IMPLEMENTATION-CHECKLIST.md) is a historical plan, not the serving contract.

For the short project overview and measured results, start with [`README.md`](../README.md). For commands and
secret handling, use the [production runbook](../deploy/nuri/README.md).

## Release and rollback

```mermaid
flowchart TD
    Tag["Latest stable 402 release"] --> CI["Test, build and attest the image"]
    CI --> Asset["Publish archive and proof"]
    Asset --> Host["Operator activates the first reviewed tag"]
    Timer["Timer after successful activation"] --> Same{"Same tag and commit as installed?"}
    Same -->|Yes| Monitor["Check running image, readiness and revision, then exit"]
    Same -->|Newer version| Verify
    Same -->|Replacement or downgrade| Stop["Stop for review"]
    Host --> Verify["Verify tag, attestation, image and host state"]
    Verify --> Settings["Capture settings and check configured sponsorship"]
    Settings -->|Ready, confirmed paused or unconfigured| Recheck["Recheck tag and running image"]
    Settings -->|Check failed| Stop
    Recheck --> Replace["Swap server with the checked settings"]
    Replace --> Live{"Local and public readiness and revision match?"}
    Live -->|Yes| Record["Record installed image and revision"]
    Live -->|No| Undo["Attempt previous image and settings, retain pending marker"]
    Record --> Accept["Test each enabled inference path separately"]
```

An unchanged release takes the monitoring path in [release.py](../deploy/nuri/release.py).
If a health check fails there, the timer reports failure and exits. It skips attestation, sponsor checks,
replacement and rollback. A pending marker blocks further updates until an operator inspects the server.
The release image carries the stack files (database files, model pool, Compose and sidecars) at `/stack`,
and the updater serves Compose from that verified copy under its state directory, never from a checkout.
A non-pool stack fingerprint change stops the timer until an operator accepts it once with `--accept-stack`;
a release that changes only `config/nuri-models.yaml` applies when the core fingerprint matches.
For a new release the signed candidate may confirm that sponsored chat is paused while the rest of
the service updates. See the [operator guide](../deploy/nuri/README.md#one-time-operator-activation).

**Verification on 2026-12-13.** The [operator report](https://github.com/eminogrande/router/issues/54#issuecomment-7674513680)
records activation of 402-v0.3.4 and the timer update to [402-v0.3.5](https://github.com/eminogrande/router/releases/tag/402-v0.3.5).
An independent public check returned HTTP 200 from [readiness](https://auto.paymentrequired.com/readyz)
and commit `9bfe01c18bf3fe92cbb2035140ad2234d75d7432` from [version](https://auto.paymentrequired.com/v1/version).
The operator reported sponsored chat intentionally paused (503) and a paid challenge (402). The original
empty 503 remains unexplained. See [#54](https://github.com/eminogrande/router/issues/54) for sponsored
completion and [#37](https://github.com/eminogrande/router/issues/37) for paid recovery. Neither path was
invoked during the independent revision check.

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
   Multiple conflicting Nuri tokens, an unknown token and a revoked token are rejected with 401. The edge remembers a
   verified key for a short bounded window, so a momentary token-store outage serves that key instead of stopping the
   turn; a key the store never verified is never admitted, and a key the reachable store rejects is forgotten at once.
   With no remembered key the edge returns a generic 503 `service_unavailable`, never the internal store reason.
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

### Exact-payment recovery invariants

The durable journal (`internal/paymentedge/journal.go`) keeps every paid turn exactly-once across crashes and
reconnects:

- Every journal write is a single autocommitted statement. No transaction or connection is held while generating a
  completion or calling the facilitator.
- The binding hashes the method, resource, proof, idempotency key, salt, Anthropic version/beta headers and body.
  Proof, body and idempotency key must all match on replay, even after the nonce is spent. Only the one-way binding
  and the sealed output persist; the binding secret is a SHA-256 digest, which is always a valid AES-256-GCM key.
- Only a verified payer may reserve a payment or idempotency key. Unfinished generation can be reclaimed after five
  minutes, fenced by a new request ID; a settling payment is never reclaimed while active. A settling row older
  than 30 seconds is reclaimed only for an identical request whose proof verifies again, because verification is
  the evidence that the nonce is unspent. The reclaim keeps the original request ID, so a failed recovery leaves the
  same row for reconciliation: it returns to `settling` with its first sealed result and never to `retry`. A binding
  whose settlement was attempted never answers a replay with a payment challenge.
- `prepare` commits the complete result and consumes the only permission to call `/settle` in one atomic write. A
  crash from that point on requires reconciliation, never a second charge.
- The route token travels NUL-separated inside the encrypted result because HTTP header values cannot contain NUL;
  the provider JSON stays byte-for-byte intact.
- Generation strips caller-supplied credentials, funding and routing overrides, injects the internal router key, and
  cannot outlive the verified authorization deadline. A canceled turn must not start settlement.
- Settlement runs on a detached context so the outcome persists even if the client disappears, and is never
  re-submitted. If the final journal write fails after a confirmed payment, the edge still delivers the durable
  result with `X-Payment-Recovery: reconciliation_required`; the fence prevents retries.
- The settlement barrier isolates both headers and body, including Gin's `WriteString` and `Flush` paths. Only
  usable output for the requested endpoint crosses it; a compact `/v1/route` decision may contain just the model.
- A facilitator may omit the payer in its settlement response; the verified authorization already binds it.
- `verifyX402` remains for standalone verifier clients; HTTP admission uses the durable journal.

Free-chat sponsorship follows the same discipline: `presentsSponsor` checks every credential header, query parameter
and decoded path segment (not just the first credential auth selects), and a single autocommitted `UPDATE` serializes
budget reservations across replicas. An ambiguous reservation is never retried or refunded, even if downstream
inference fails. Sponsorship requires the exact catalog provider/model ID; `catalog.ByID` also resolves dated
variants, so the edge rejects anything but a canonical provider-qualified ID.

### Lightning L402/MPP

The L402/MPP verifier requires:

- a packet-serialized macaroon with an identifier containing the invoice's 32-byte `payment_hash`;
- a valid first-party HMAC chain rooted at `ROUTER_L402_MACAROON_SECRET`;
- a 32-byte hex preimage whose SHA-256 equals that payment hash; and
- no unsupported third-party caveat.

Each redeemed `payment_hash` is recorded once as a paid row in `router.x402_payments` before forwarding,
keyed by the 32-byte payment hash; the preimage and macaroon are never stored. Replaying an already-redeemed
payment hash is rejected with HTTP 402, and a missing or unavailable journal fails closed with HTTP 503. A
failed turn does not free the credential; the client needs a new invoice.

Lightning can be disabled explicitly with `ROUTER_L402_ENABLED=false`. If it is enabled in production, its macaroon
secret is mandatory.

### Durable `nuri_sk_*` tokens

`cmd/nuri-token` calls the internal token-administration API using `ROUTER_INTERNAL_BEARER`. It supports `add`, `list`
and `revoke`.

- A token is generated from 24 random bytes and has the `nuri_sk_` prefix.
- PostgreSQL stores its SHA-256 hash and a safe display prefix, not plaintext.
- `add` prints plaintext once. `list` exposes metadata and request counts, never the hash or plaintext.
- Authentication and request-count increment happen in one PostgreSQL update. The increment stays exactly-once per
  served request: a request served from the remembered-key fallback during a store outage records no increment for
  that request rather than inventing one, and a re-verified request is never counted twice.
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

### When a provider runs out of credit

An upstream credit refusal is not an x402 quote. On routed generation the OpenAI-compatible client
recognizes a refusal in an HTTP error, a successful JSON envelope or a stream. It withholds the
billing message. Once output is committed, the router does not replay the prompt.

Before output, dispatch tries the same model's other permitted bindings first. It skips the rejected
provider for the rest of this turn. A deployment-owned failure also starts the existing provider
cooldown (120 seconds by default). This is evidence from a refusal, not a balance lookup. The next
Auto request can avoid that provider before scoring. A customer key cannot withdraw another account.

An explicit rescue order still takes precedence. Without one, a reusable automatic session pin may
have no alternatives attached. For a deployment-funded Auto request the router can ask the original
strategy once to choose among the remaining eligible models. It uses the same conversation and
the normal authorization and accounting path. It does not create a new session, switch payment
methods, lower the requested output limit or move sponsored chat to a paid provider.

If an automatic choice has no viable sibling, the same recovery path also covers missing models,
rate limits, server and transport errors, and empty completions. It excludes the failed provider
and model. In addition to open models, the two metered CodeFast bindings can participate if enabled.
The rescue walk never stops while a callable route remains: context fit, the caller's allowlist,
the request subset, product eligibility and hard filters no longer hide a route, so oversized
requests may reach small models and the upstream's own refusal moves the loop on. Hard pins and
the funding limits still apply, and a route without a client, credentials or a binding is never
called. A malformed client request does not trigger this recovery.

### Deadline and failure behavior

| Failure | Behavior |
| --- | --- |
| Deterministic Stage-1 rule hit | Select the rule's target without requesting an embedding; the greeting target is `minimax/minimax-m3.1-flash` (open pool, published weights; #662) |
| Embedder unavailable or over its budget | Continue with zeroed embeddings and Stage-1 features when route time remains |
| XGBoost/feature failure or exhausted scorer budget | Use the scorer's deterministic fallback, which forces `minimax/minimax-m3.1-flash` when Go offers it |
| Scorer HTTP failure or Go's 50 ms sidecar deadline | Use Go's configured `ROUTER_POLICY_DEADLINE_DEFAULT_MODEL` (`minimax/minimax-m3.1-flash` in the prod Compose) fallback |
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
- per-domain `skills` and `overall_win_rate`, with the optional `measured_samples` count of graded answers behind
  them (written by `bench/nuri/eval_model.py` when it calibrates the pool); and
- input/output USD prices per million tokens.

For a candidate with a measured domain skill, the quality estimate blends that skill with difficulty fit. The reported
utility also accounts for estimated token cost and the request's quality/price bias. Automatic selection then applies
these safeguards:

1. Filter out candidates whose measured overall win rate is zero.
2. Respect Go's eligible candidates and preferred models. The scorer never narrows the offered set to the pool table: a
   route outside the table stays scored, and an on-offer model without measurements is an untrained newcomer that keeps
   its roster identity and competes on a tier-derived default capability. Only an explicit `enabled: false` in the pool
   file, a zero win rate, a text-only route on a media turn or a refusal-only route without a refusal signal drops a
   candidate here. Pool discipline is Go's, see design boundary 2.
3. Prefer the configured provider binding where it is available, preserving subscription-first operation. The
   configured binding only breaks same-model price ties: it never moves selection off an arm Go marks
   `endpoint_plan: "included_subscription"` onto a metered or unclassified peer at equal cost.
4. On easy turns, add the configured speed bonus (`routing.speed_bonus`).
4a. On `medium`- and `high`-difficulty turns and tool-error escalations, an unmeasured newcomer beside measured
   candidates gets the conservative cold-start prior: it ranks below the best measured candidate, outside the
   near-tie band, without the speed bonus, and its reported utility is capped the same way, so cost or throughput
   cannot hand it such a turn until it has a measured row. It stays eligible and is never dropped, and a `low` turn
   stays open to it (issues #513, #534).
5. On repeated tool errors, favor measured coding/tool recovery skill when
   `routing.tool_error_escalation` is enabled.
6. Find the best quality estimate, treat everything within `routing.near_tie_band.width` as a near tie, and choose the
   cheapest near-tie. Price decides only among candidates that may claim a price-only tie (#534): a candidate whose
   `measured_samples` is below the scorer's minimum, or whose measured relative speed (`speed_score`) is less than
   half the fastest measured peer in the band — a measured p50 of more than twice that peer's — is set aside for
   this tie, so a thin sample or a much slower model cannot win the tie on price alone. The latency guard applies
   only where the scorer prices throughput (not on hard turns, which carry no speed bonus) and never demotes the
   band's top-ranked candidate, which leads on quality rather than stealing a tie. Candidates from outside the band
   are never pulled in, nobody is dropped from the scores, and if the guards would leave nothing to choose from the
   unguarded band decides as before.

Prices must describe the actual funding lane. A fixed subscription's effective accounting can differ from public PAYG
prices, so operators should review configured numbers rather than treating them as live provider quotes.

### Hot reload

The scorer checks the YAML mtime during route and readiness requests. A changed valid file replaces the capability
table and the `routing:` preferences without a container restart. An unreadable or invalid file is ignored and the
previous valid table and preferences remain active. Disabling a model or switching a routing preference is therefore
an operational configuration change; changing XGBoost behavior still requires a new immutable artifact.

### Anti-collapse accounting

The scorer records selected model identities in an in-memory deque of at most 200 routes. A model share **strictly
greater than 80%** sets `collapse_warning` in readiness output. The evaluation runner performs the same check over the
last up-to-200 auto-routed results and includes it in promotion proof.

The warning is observability and a promotion guard. The dampener that acts on it is `routing.anti_collapse`:
`penalty` charges a model for share above an even split, and a model above `max_share` yields to a healthy peer while
the pool is at least three models wide. It is off only if the operator disables it. Zero-winner filtering is the
separate eligibility mechanism. A 12-request run with no warning is evidence only about that run.

The 200-route window is global and unkeyed, so it cannot see one session talking to a single model for its whole life
while other installations keep that model's global share low. The scorer therefore also keeps a bounded per-session
window of the last 20 routes for each client session id Go already sends (at most 4096 sessions, least recently used
first). When more than 75% of a session's recent routes landed on one model and it has at least 10 routes, the turn is
offered to the candidates whose difficulty-fit quality and ranking score are both within `near_tie_band.width` of that
incumbent's, and the usual band tie-break decides among them. Only a peer that also survives the price-tie guards
(#534) is handed the turn, so a thin-sample or far slower peer is never a hand-off target even when it is the only
route in the band. Nothing outside the band is ever chosen, a hard turn is protected because the quality band compares
skill without price or speed, and the guard shares the `anti_collapse.enabled` switch. Reported candidate scores are
unchanged: the hand-off changes which route is chosen, not how any route is scored, so Go's fallback order is the
order an unconcentrated turn would see. It does not guarantee the incumbent first, because an in-band peer may
out-score it. A request without a client session id keeps the global behaviour.

### Routing preferences (measured defaults)

The four routing behaviours are configuration, not constants. `config/nuri-models.yaml` carries a `routing:` block;
the scorer reloads it on the same mtime check as the model table, so each preference can be switched off or retuned
without a restart. A preference that is disabled leaves the decision untouched.

| Flag | Keys | Effect when enabled |
| --- | --- | --- |
| `speed_bonus` | `enabled`, `weight`, `easy_quality` | Adds `(1 - difficulty) * weight * speed_score` to an easy turn's ranking score. `easy_quality` is how much of that turn's quality score is throughput rather than measured skill. |
| `near_tie_band` | `enabled`, `width` | Picks the cheapest candidate whose ranking score is within `width` of the best one. |
| `tool_error_escalation` | `enabled`, `threshold` | After `threshold` consecutive tool errors, picks the eligible model with the strongest measured coding/tools skill. |
| `anti_collapse` | `enabled`, `max_share`, `penalty` | Charges `penalty` for share above an even split and yields a model above `max_share` to a healthy peer. |

`bench/nuri/pref_ab.py` measures them. It replays the 300 frozen holdout prompts and 8 synthetic Go coding tasks
through the real Stage-1, deterministic-rule and XGBoost decision path, in order, with no upstream calls; the
`expected_tier` and `target_difficulty` labels never reach the scorer. It sweeps an all-off baseline, each flag alone,
all four together, and a grid over the numeric values. The metrics are:

- **quality proxy** — the routed model's calibrated skill for the prompt's domain, falling back to measured overall
  capability. The router's difficulty-fit term is deliberately excluded so the evaluation does not reuse the ranking
  objective as its own target.
- **cost** — the scorer's estimated USD for the turn.
- **latency proxy** — `400 + 2600 * (1 - speed_score)` ms. It is a proxy, not a wall-clock measurement.
- **diversity** — distinct models and maximum rolling share. A share above 0.80 is a collapse.

A configuration is kept only if it improves at least one of quality, cost, latency or maximum share and does not lower
the quality proxy by more than 1% relative to the baseline. The defaults are the per-flag decisions: keep the historical
value when it clears the rule, use the best grid keeper when it does not, and switch the flag off when no configuration
clears it. The combined defaults must themselves clear the rule. Re-run and rewrite the defaults with:

```bash
/tmp/nuri-embed-bench/bin/python bench/nuri/pref_ab.py --write-evidence
```

The current defaults select `speed_bonus` with `easy_quality: 0.0`, the 0.02 near-tie band, `tool_error_escalation`
off, and `anti_collapse` at 0.60/0.50. The historical 0.65 throughput blend cost 2.15% quality proxy; the additive
speed bonus alone improved quality, cost, latency and share at once. Escalation changed no decision: the Stage-1
deterministic rule already sends repeated tool errors to the frontier model on this pool. Anti-collapse removes the
collapse but buys diversity with more expensive turns. The table is committed verbatim in
`bench/nuri/evidence/pref_table.md` and checked against the YAML by the scorer tests.

| configuration | quality proxy | Δ quality | cost/turn | latency proxy | models | max share | collapse | keep | improves |
|---|---:|---:|---:|---:|---:|---:|:---:|:---|
| baseline (all off) | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | reference | — |
| speed bonus only | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| near-tie band only | 0.8493 | -0.01% | $0.000030 | 1552 ms | 3 | 0.873 | yes | keep | cost, latency, max_share |
| tool-error escalation only | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| anti-collapse only | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| all four on | 0.8562 | +0.80% | $0.000143 | 1253 ms | 4 | 0.318 | no | keep | quality, latency, max_share |
| speed weight 0.04 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed weight 0.08 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed weight 0.20 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed weight 0.30 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed easy-quality 0.00 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed easy-quality 0.35 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive weight 0.04 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed additive weight 0.08 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed additive weight 0.20 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive weight 0.30 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive only | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| near-tie width 0.005 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| near-tie width 0.010 | 0.8494 | +0.00% | $0.000030 | 1566 ms | 3 | 0.886 | yes | keep | cost, latency, max_share |
| near-tie width 0.030 | 0.8493 | -0.01% | $0.000030 | 1552 ms | 3 | 0.873 | yes | keep | cost, latency, max_share |
| near-tie width 0.050 | 0.8492 | -0.02% | $0.000028 | 1437 ms | 3 | 0.763 | no | keep | cost, latency, max_share |
| near-tie width 0.080 | 0.8485 | -0.10% | $0.000023 | 1181 ms | 3 | 0.516 | no | keep | cost, latency, max_share |
| escalation threshold 1 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| escalation threshold 3 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| collapse cap 0.45 | 0.8476 | -0.21% | $0.000191 | 1200 ms | 4 | 0.422 | no | keep | latency, max_share |
| collapse cap 0.55 | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| collapse cap 0.70 | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| collapse penalty 0.25 | 0.8476 | -0.21% | $0.000097 | 1263 ms | 4 | 0.555 | no | keep | latency, max_share |
| collapse penalty 0.75 | 0.8477 | -0.19% | $0.000212 | 1169 ms | 4 | 0.396 | no | keep | latency, max_share |
| selected defaults | 0.8562 | +0.80% | $0.000143 | 1253 ms | 4 | 0.318 | no | keep | — |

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
  --url https://auto.paymentrequired.com/v1/chat/completions \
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

The `/ui/` dashboard is the inherited BYOK and subscription management surface for supported providers. Environment-based
provider keys are the direct path in the supplied production Compose deployment, which sets `ROUTER_UI_ENABLED=false`.
Enabling the UI is a separate exposure decision; keep the service behind TLS and the router's normal authentication.

Our example workload budget is two approximately $50 fixed subscriptions plus approximately $50 of OpenRouter
overflow: **~$150/month versus ~$350–430/month PAYG**. These are measured-workload budgeting assumptions, not universal
savings. Included quotas, provider fair-use rules, overage settings and traffic mix remain authoritative.

Weave's subscription routing prefers observed included headroom, then load and quota-reset signals, with authorized API
capacity as overflow under its funding policy. It does not let one customer's subscription or BYOK credential fund
another installation's turn. See [Subscription routing](SUBSCRIPTION_ROUTING.md) for the complete inherited rules.

## Deterministic lifecycle identity

`scripts/nuri_model_lifecycle.py` reconciles advertised model ids without a provider- or model-name table. It freezes
and sorts provider listings, exact repeated rows, catalog/state bindings and the lifecycle policy before deciding.
The result is therefore stable across provider order, row order, repeated listing pages and a rerun. A second run
recognizes the binding it already wrote and leaves the generated catalog, pool rows, `HMMTarget` and measured skills
untouched.

A fold needs evidence. Exact findings bindings, an existing catalog binding, the findings' catalog match, a normalized
catalog id, a version fold whose base exists, or a publisher-compatible catalog path can prove identity. Publisher
roots, declared weights/revisions, modalities, capabilities, context, funding and billing constraints must agree;
unknown metadata is not filled in and a mismatch stays separate in `unresolved` and `skipped`. Similar spelling alone
never merges two rows. Provider-specific upstream ids and prices stay on their own bindings. Capability suffixes stay
separate, and four-digit build tokens stay separate.

Publisher evidence is complete: the id's path prefix plus any declared `publisher`/`vendor` metadata, including nested
metadata. Two publishers agree only when they are equal or one is a full token-prefix of the other; sibling paths that
share only a generic first token never fold. Contradictions never bind or retire: the same upstream advertised with
different facts across listing pages or between the findings and the confirmation listing, and a binding listed as both
known and dropped, stay visible in `unresolved` and `skipped` and change no catalog, pool or binding state. A new model
id never reuses an id the catalog, generated file or pool already carries, so a rejected constraint match cannot merge
through another path.

Competing identities create nothing. When more than one existing catalog id could be the advertised id, the advertised id
stays in `unresolved` with the competing ids, binds nothing and creates no new id, so two identities for one build never
grow a third one and an unpriced alias never gets an estimated price for a model nobody confirmed. Strong unambiguous
evidence still decides: the provider's own exact binding for the advertised upstream picks that existing id, and one
existing id that matches the advertised id binds it.

The generated Go binding carries an upstream id and price but no constraint metadata, and the actor stays conservative:
a rerun of an already-bound upstream keeps the binding and reports the unknown constraints for review instead of
guessing a new identity. Inside one run the actor does not persist constraints either; the declared constraints and
binding metadata stay in the result, report and evidence snapshot, so a reviewed identity store is still required
before those facts can be compared with a later listing.

Each bind/fold records its evidence sources. `--evidence-out` writes a sorted snapshot with SHA-256 digests of the
frozen listings, catalog, prior state, pool and policy revision. The pool digest hashes complete pool blocks keyed by
model id, so field associations survive a swap of scores between models; the catalog digest sorts rows (and duplicate
bindings) by full-row tie breaker, so conflicting rows with equal ids hash the same in any order. `--evidence-baseline`
plus `--evidence-diff` writes a stable unified diff when that evidence changes. The snapshot is diagnostic: reviewed
identity storage remains owned by its issue, and the actor never changes scoring, dispatch or serving defaults. The
generated Go binding keeps its upstream id and price; declared constraints and binding metadata stay in the result,
report and evidence snapshot, so a reviewed identity store is still required before those facts can be compared with a
later listing.

Repeat the offline checks with one command:

```sh
PATH=/usr/local/go/bin:$PATH python3 -m unittest discover -s scripts -p 'test_nuri_model_lifecycle.py'
```

The fixtures use invented publishers, families, build ids, protocols and constraints. The upstream interfaces reused
are `providers.ModelLister.ListModels` and `providers.ParseModelEntries` for advertised ids, plus
`catalog.UpstreamIDFor` for the provider spelling of a catalog binding. `requestcontext.ApplyModelAlias` and credential
`ModelAliases` remain request-scoped serving aliases; they are not identity evidence and are not read by the actor.
`cmd/model-discovery` and `internal/modeldiscovery.Compare` supply the existing findings/catalog JSON boundary; this
change adds no second catalog or provider-specific matching path.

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
