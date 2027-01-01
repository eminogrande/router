# 402 Router

![402 Router](docs/assets/402-router-logo.svg)

**402 Router** is an open-source router you can self-host. Bring your own keys (BYOK), connect compatible
inference providers, and give your coding agent or app one endpoint. Auto uses a local scorer to choose among
your available open-weight models. The selected provider generates the answer.

[Run it](#run-it) · [For operators](#for-operators-keeping-auto-current) · [Connect providers](docs/CONFIGURATION.md#provider-api-keys) · [Configure models](#add-or-remove-models) · [Onboarding](docs/ONBOARDING.md) · [Status](docs/STATUS.md) · [Changelog](docs/NURI-CHANGELOG.md) · [Maintenance](docs/NURI-MAINTENANCE.md) · [Upstream sync](docs/NURI-UPSTREAM-SYNC.md) · [Issues](https://github.com/eminogrande/router/issues)

## For operators: keeping Auto current

**Auto** takes one request from your client, picks an open-weight model that can answer it, sends the request to a
provider that serves that model, and returns the answer. A local scorer ranks the eligible models; the Go proxy owns the
choice and the dispatch. If the first route fails before any answer byte reaches the client, the proxy tries the next
route until one answers or every callable route has refused. The turn is then settled and recorded once, against the
route that actually answered.

```mermaid
flowchart LR
    Client["Client: coding agent or app"] --> Proxy["Go proxy: eligibility, session pin, dispatch"]
    Proxy --> Catalog["Catalog and folding: one model, many provider routes"]
    Catalog --> Scorer["nuri-scorer: ranks the candidates"]
    Embedder["nuri-embedder: prompt vector"] --> Scorer
    Scorer -->|ranked candidates| Proxy
    Proxy -->|first route| Route1["Provider route 1"]
    Proxy -.->|rescue walk: next route, same request| RouteN["Provider route N"]
    Route1 -->|refused before any output byte| Proxy
    RouteN -->|answer| Settle["Settlement: account once, record once"]
    Settle --> Client
    Proxy -->|every route refused transiently| Window["Auto retry window: 60 s, or 300 s on a keepalive-held stream"]
    Window -->|walk every route again| Proxy
    Window -->|exhausted: capacity_exhausted, or upstream_outcome_unknown if ambiguous| Client
    Route1 -->|failed after output reached the client| Unknown["Never replayed: upstream_outcome_unknown, nothing settles"]
    Unknown --> Client
    Client -.->|opt-in wait, Pi client only, on trunk, not deployed| Proxy
```

The moving parts: the **client**, the **Go proxy**, the **catalog** (which folds the same model from different providers
into one identity with several routes), the **embedder** and **scorer** (which rank), the **provider routes**, the
**rescue walk** (which retries), the **Auto retry window**, the **capacity signal** and **settlement**. The diagram is
simplified; see [the request path](docs/NURI-ARCHITECTURE.md#request-path),
[failover](docs/FAILOVER.md) and [image routing rescue](docs/IMAGE_ROUTING_RESCUE.md).

**Retry, queue and handoff, as the code has them today.** There is no queue in the router. A turn is retried in
process for a bounded time, and a client that wants to wait longer does so itself. **Deployed** means the behaviour is
in the running build that `GET /v1/version` reports; **on trunk** means it is in `paymentrequired` but not yet running.

| Step | What the code does | State |
| --- | --- | --- |
| Retry | The rescue walk tries every callable route in turn; it ends only when every route refused or answer bytes reached the client ([failover](docs/FAILOVER.md)). | **Deployed.** |
| Bounded wait | After a transient exhaustion, an Auto turn sleeps with backoff (capped at 10 s) and walks every route again for up to `60 s`, or `ROUTER_AUTO_RETRY_BUDGET_SECONDS` (default `300`) while SSE keepalives hold the stream open. A silent turn keeps `60 s`. Nothing is persisted; the process holds the turn (`internal/dispatch/auto_retry_window.go`). | **Deployed** since `402-v0.3.51`. |
| Capacity signal | When every route still refuses, the answer carries `capacity_exhausted` (nothing was accepted; wait and retry) or `upstream_outcome_unknown` (an attempt may have been accepted; reconcile, never resend) ([capacity signal](docs/ENDPOINTS.md#capacity-signal)). A turn that never streamed gets a `503` with `Retry-After: 10` for `capacity_exhausted`; once keepalive pings have primed the stream the status and headers are already sent, so the code arrives in the first error frame, with `retry_after: 10` in the frame for `capacity_exhausted` only. | **Deployed** since `402-v0.3.52`. Not yet observed in production. |
| Client wait | The Pi client extension keeps an opted-in turn open through an outage, with paced retries and a visible waiting state, and resumes it when a standalone session reopens; an RPC session leaves the turn to the host and sends no continuation. A wait expires at its retention limit (7 days by default) (`clients/x402-pi-router`, default off: `X402_CAPACITY_WAIT=1`). | **On trunk** (`402-v0.3.54`), not deployed. |
| Survives a runner restart | A pending client wait does not survive a T3 process restart: on T3 `0.1.18` startup recovery cancels the waiting run. Measured and independently re-measured on [#572](https://github.com/eminogrande/router/issues/572). | **Open.** Needs a T3-side change; no router queue is planned. |
| Handoff before the first output byte | The failed route's refusal is followed by the next route; the route that answers settles the turn once. | **Deployed.** The pins are on trunk ([#627](https://github.com/eminogrande/router/pull/648)). |
| Handoff after output | Once text or a tool block has reached the client, the turn is never replayed, so a tool never runs twice; it ends with `upstream_outcome_unknown` and nothing settles ([output boundaries](docs/FAILOVER.md#model-switch-at-the-output-boundaries)). | **Deployed.** |

### The operator list

The regular work that keeps Auto current. Run each item at the trigger named; **live** means a command or dashboard
exists on `paymentrequired` today, **planned** means it does not exist yet and the issue tracks it.

1. **Refresh providers and available models.** Daily, and after every release.
   The [model discovery](docs/CHORES.md#model-discovery) cron runs at 04:40 UTC, and the
   [model lifecycle actor](docs/CHORES.md#model-lifecycle-actor) runs at 05:30 UTC and opens one `model-lifecycle`
   pull request; it never merges. One offline command composes the evidence of all eight refresh steps:
   `python3 scripts/nuri_refresh_checklist.py` ([refresh checklist](docs/NURI-REFRESH-CHECKLIST.md)). **Live.**
2. **Fold the same model from different providers into one catalog identity.** Each lifecycle run, then review the PR.
   The actor applies the [same-model folding rules](docs/CHORES.md#same-model-folding-rules); a fold needs evidence,
   and builds with different weights stay separate. The Health tab shows the folding counts (**Catalog and folding**).
   See [inventory and folding](.agents/skills/model-catalog-sync/SKILL.md#1-inventory-and-folding). **Live.**
3. **Run the Nuri benchmark and keep a measured baseline.** Weekly review, and on a new binding or changed build.
   `python3 bench/nuri/maintenance.py` is the offline checklist; the weekly report is under
   **Actions → Nuri measurement checklist** (Mondays 07:17 UTC). A funded comparison is
   `python3 bench/nuri/eval_model.py` ([weekly comparison checklist](docs/NURI-MAINTENANCE.md#weekly-comparison-checklist))
   and the frozen 300-prompt holdout replay is `python3 bench/nuri/baseline.py`. **Live**, but the funded model
   comparison spends quota and is an operator run. No baseline file is committed: archive each run's report with its
   serving revision and judge panel, and compare the next run against it. The controlled matched campaign against
   upstream is a different thing and is currently blocked; see
   [recorded comparisons](#recorded-comparisons-with-a-revision-and-a-sample-size).
4. **Check that automatic routing works.** Daily.
   The [daily router test](.github/workflows/daily-router-test.yml) runs at 06:00 UTC:
   `python3 scripts/nuri_daily_test.py` probes each enabled model, 20 `/v1/route` decisions and 10 real `auto` calls.
   In the dashboard, the admin-only **Health** page at `/ui/health` shows recorded outcomes and the projected Auto
   distribution ([Health tab](docs/HEALTH_TAB.md)). **Live.**
5. **Check refusal handling and reroute to another model.** Before a routing release, and as part of the battery in item 7.
   A refusal-only model is served only on an explicit refusal signal such as `{"previous_refusal": true}`; the daily test
   never forces one. The standing battery's `refusal_reroute` band records whether the first route refused and whether
   a later route answered; general refusal reroute is environment-controlled (#347), so a refused row is a recorded
   outcome, not an assumed pass. Until a live run, use the offline
   [reliability check](.agents/skills/model-catalog-sync/SKILL.md#reliability-check) with fake providers.
6. **Check reliability: keep trying until a callable route answers.** Before accepting any routing change.
   The offline [reliability check](.agents/skills/model-catalog-sync/SKILL.md#reliability-check) pins this with fake
   providers; the in-repo saturation harness drives concurrent sessions through and above a fixture admission ceiling
   and back and pins exactly one settlement per turn (`internal/proxy/capacity_saturation_integration_test.go`,
   [#592](https://github.com/eminogrande/router/pull/592), on trunk). The Health tab counts rescues and exhausted
   requests over the last 24 hours, and `GET /admin/v1/debug/calls?status=rescued` lists the rescued calls (item 8).
   A live capacity outage has never been exercised against production. **Live** offline; **unverified** in production.
7. **Run the standing test battery: very easy, easy, medium, hard, very hard, refusal, images, very long context.**
   The battery is one repeatable set in [AUTO_BATTERY.md](docs/AUTO_BATTERY.md): the frozen 21-task fixture under
   `bench/nuri/auto_battery/` and `bench/nuri/auto_battery.py` (`replay`, `run`, `compare`). Each run records served
   model, rescue, answer, latency and failure, and `compare` treats any lower completion or quality on any band as a
   regression ([#637](https://github.com/eminogrande/router/issues/637)). Offline `replay` is **live**; the funded
   live run is **partly live** — the command exists, but a live baseline is UNVERIFIED until one is recorded with its
   serving revision. The model-switch handover is pinned at the three output boundaries
   ([#627](https://github.com/eminogrande/router/issues/627) in
   [#648](https://github.com/eminogrande/router/pull/648), on trunk); the image-retry and compaction pins
   landed on trunk as well ([#626](https://github.com/eminogrande/router/issues/626) in
   [#650](https://github.com/eminogrande/router/pull/650), [#628](https://github.com/eminogrande/router/issues/628)
   in [#651](https://github.com/eminogrande/router/pull/651)).
8. **Read the failure logbook and live call inspector.** When a call fails or looks wrong, and before comparing
   changes. `GET /admin/v1/debug/calls` (admin-only, read-only, merged in
   [#616](https://github.com/eminogrande/router/pull/616)) lists recent, failed and rescued calls with the planned and
   the served model; it carries no prompts, keys or request bodies. **Live.** A durable logbook built on it is
   **planned**: [#638](https://github.com/eminogrande/router/issues/638).
9. **Confirm server-side routing logs exist for the current single-operator deployment.** Before relying on items 4,
   6 and 8. The production stack is wired to record each attempt and each serving outcome in PostgreSQL
   (`router.model_router_inference_attempts`, `router.model_router_request_telemetry`). The Health tab and the call
   inspector read them and return no prompts, keys, key hashes or request bodies; the raw tables also hold
   request-derived columns, so query them only in a private admin session. Whether the current deployment has written
   these rows is not verified in this repository: **unverified**. Open `GET /admin/v1/debug/calls` and the Health tab;
   **no traffic is not a pass**. The remaining gaps are part of [#638](https://github.com/eminogrande/router/issues/638).

**Rule for future changes.** A change that lowers the measured baseline (the frozen holdout replay, the paired
Auto-versus-pinned comparison, or completion on any battery band) is a regression. Record the serving revision and
sample size next to every result; an unverified number is not a baseline.

## Vision and mission

**Reliability comes first. If even one authorized, funded route can answer the original request,
Auto must keep trying until one answers or every callable route has failed.**
A route is a model served through a particular provider endpoint.
Quality, speed, cost and diversity help choose what to try first. None should prevent the last
working route from answering.

**Our vision is “connect and forget.”** Point your agent at one endpoint and get back to building.
These are the rules we use to review changes to Auto.

1. **Keep trying before output starts.** If the preferred route fails, try the other bindings and models,
   including those outside the initial ranking. Start each attempt from the original request. Preserve its
   instructions, images and tools. Shorten older history only when no route can take it in full.
   A text reply that ignores an attached image does not count as success.
2. **Keep temporary failures temporary.** Even an unlimited plan can return a rate limit. A timeout,
   a 429 or a failed model listing alone must never switch off a provider or erase a model's scores.
   If a route moves later in the order, keep it available as a last resort and reconsider it on later turns.
3. **Respect the caller's limits.** Use only credentials and funding authorized for each attempt.
   Never silently upgrade to paid access. Respect cancellation and deadlines. Once answer bytes or a tool
   call reach the client, do not replay the turn. Account for the answer once against the route that served it.
4. **Make providers interchangeable.** Adding a compatible provider should take configuration alone.
   Adding twenty failing routes must never prevent an existing working route from answering.

**How we check this.** Before accepting a routing change, [test with one working route](.agents/skills/model-catalog-sync/SKILL.md#reliability-check).
Move the working route to last place, then take it offline too. Expect one usable answer and one settlement
in the first case, a clear failure and no charge in the second. [Recovery with changing providers](https://github.com/eminogrande/router/issues/230)
tracks the wider test matrix. See [current routing limits](#what-we-added) for known gaps.

[Decision log](docs/decisions.md). [Reproducible results](docs/NURI-MAINTENANCE.md#how-to-decide-whether-the-fork-improved) and
[measured results](#measured-results) are recorded separately from planned work.

We build on the upstream Go proxy and keep fork changes small so updates stay easy to merge.
See the [agent blueprint](docs/agent-blueprint/README.md) for the contribution workflow.

## What reaches a model?

```mermaid
flowchart TD
    Client["Assistant or API client"] --> Free["POST /v1/free/chat/completions"]
    Client --> Paid["POST /v1/chat/completions via x402"]
    Free --> Check{"Sponsor configured and available?"}
    Check -->|Yes| Pool["Included models only"]
    Check -->|No| Stop["Return an error without charging"]
    Paid --> Quote["HTTP 402 quotes the price"]
    Quote --> Wallet["Client signs and resubmits"]
    Wallet --> Verify["Verify x402 proof"]
    Verify --> Auto["Choose eligible model and generate"]
    Auto --> Journal["Validate and store result"]
    Journal --> Settlement["Settle and return result with receipt"]
    Client -.-> Tools["Separate tool service and payment"]
```

The diagram follows a fresh sponsored request and a successful first x402 purchase. A 402 response
quotes the price. To verify inference, check for an actual answer. The client handles tool calls and
signing separately. If sponsorship is paused, the free route returns 503 without switching to paid chat.

Other [admission paths](docs/NURI-ARCHITECTURE.md#request-path) include a valid token, an existing
router key or a supported Lightning credential. Those requests skip x402 verification and settlement.

See the [release and rollback map](docs/NURI-ARCHITECTURE.md#release-and-rollback), [operator checklist](deploy/nuri/README.md#one-time-operator-activation), the [model refresh checklist](docs/NURI-REFRESH-CHECKLIST.md) and [open verification record](https://github.com/eminogrande/router/issues/54). Update both maps and the [changelog](docs/NURI-CHANGELOG.md) whenever the boundaries or deployment path change.

## What we changed and why

| Problem we hit | What we changed |
| --- | --- |
| Rate limits on a single provider | Auto can try other funded routes. Metered overflow requires authorization. |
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

**Free Auto.** A [dedicated sponsor](deploy/nuri/README.md#optional-sponsored-chat) can offer
`POST /v1/free/chat/completions`. Auto ranks only the included direct CodeFast models. Busy requests
wait briefly or receive a retry delay instead of a paid fallback. The route never asks for a wallet.
The [CodeFast + Pi runbook](docs/CODEFAST-PI.md) records verified client configuration and the proposed
Auto contract; the [decision log](docs/decisions.md) prohibits silent PAYG recovery. This is
documentation, not router enablement or deployment. Track implementation in
[#62](https://github.com/eminogrande/router/issues/62).

**Wallet accounts.** On the self-hosted router, open `/ui/account` with the paying Base wallet.
Sign in without making a payment to see your confirmed x402 count and most recent settlement.
The admin dashboard's **Paying wallets** view is separate. Neither includes historical payments
before tracking began, pending payments, free chats, balances or a right to spend.

**Payment edge.** `internal/paymentedge/` protects `POST /v1/chat/completions`, `POST /v1/messages` and
`POST /v1/route`. In order it admits: a `nuri_sk_*` token (PostgreSQL, hash-only storage), an existing `rk_*` router
key, an x402 v2 exact Base USDC payment verified and settled through PayAI (0.001 USDC per call by default), or a
Lightning L402/MPP credential. Anything else gets HTTP 402 with a base64 `PAYMENT-REQUIRED` challenge. Payment pays the
router operator; the selected upstream model still needs its own credential.

**Open-model pool.** See [the current configuration](config/nuri-models.yaml) for enabled models, provider
mappings, skills and prices. A model also needs a compatible, authorized route in the Go proxy.
After provider changes or upstream merges, use the [model review checklist](.agents/skills/model-catalog-sync/SKILL.md)
to check coverage, test failover and verify which model answered. The [review tracker](https://github.com/eminogrande/router/issues/390)
lists the remaining automation and benchmark work.

**Routing limits.** Image requests need an image-capable model. The scorer currently excludes models with a
measured win rate of zero. Refusal-only models require an explicit signal such as
`{"previous_refusal": true}` or `{"refusal": {"detected": true, "confidence": 0.80}}`. If embedding fails during a request,
the scorer can use request features alone. When deadline fallback is enabled, a scorer timeout can use an eligible
session choice or the configured default. [Other eligible routes can still be missed](https://github.com/eminogrande/router/issues/200).
A malformed configuration update leaves the last valid pool in place.

**Self-improvement loop.** The [host chores](docs/CHORES.md#the-list) separate daily pool probes and
speed measurements from weekly difficulty retraining. The older combined `deploy/nuri/auto-improve.sh`
is an alternative installation. Check the latest reports and the scorer's mounted config before assuming
an update reached serving. [Issue #410](https://github.com/eminogrande/router/issues/410) tracks whether
partial probe failures can hide the only working route for a task. The candidate latency measurement still
needs [independent verification](https://github.com/eminogrande/router/issues/38).

**Pi plugin.** `clients/x402-pi-router` (`@paymentrequired/x402-pi-router`) registers `402-router/auto`, keeps
sticky sessions, dispatches context-isolated subagents, shares language servers and compacts long tool loops.

## What we kept from upstream

The Go proxy (`cmd/router`, `internal/proxy`), OpenAI- and Anthropic-compatible protocol translation, streaming and
tool handling, BYOK and subscription credential isolation, the `/ui/` dashboard, PostgreSQL storage and the telemetry
pipeline. Go still owns candidate eligibility, session pins and dispatch; the Python sidecar only ranks the
candidates it is given.

## Maintaining routing quality

Our target is more completed tasks with open models. Compare Auto with a pinned open model, the previous
fork release and upstream on the same unseen tasks. Report correctness, retries, cost and speed separately.

Run `python3 bench/nuri/maintenance.py` with Python 3.12 and PyYAML 6 for the **offline checklist**.
It tests the benchmark and reports skill coverage, sample composition, judge overlap and the live call budget.
Find the same report under **Actions → Nuri measurement checklist** on Mondays at 07:17 UTC.

| When | What to review |
| --- | --- |
| Daily | Provider health, upstream sync, lifecycle PRs and host calibration failures |
| Weekly or after a pool change | Judge identities, missing skills and paired Auto versus pinned answers |
| Monthly and before routing releases | Held-out agent task completion against upstream, difficulty errors and routing tradeoffs |

The daily host sample defaults to four prompts per model. The full calibration uses 300 prompts and three judges. The [maintenance runbook](docs/NURI-MAINTENANCE.md)
explains which checks run unattended, how to run a funded comparison and when to recalibrate or retrain.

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

### Recorded comparisons with a revision and a sample size

Every row below is on a public issue with its commands and raw counts. The first two rows used live `402-v0.3.53`
(`23da618`), which is what `GET /v1/version` reports; the remaining rows are offline tests or trunk work on the
revision each row names. **None of them is a quality win for Auto**, and no number here is a baseline.

| Record | Revisions | Sample | What was measured | Limits |
| --- | --- | --- | --- | --- |
| 402 Auto against upstream `weave-auto` on unseen prompts ([#387](https://github.com/eminogrande/router/issues/387#issuecomment-8275545778)) | Live 402 Auto `402-v0.3.53`; upstream `af26538` as recorded after the run | 308 paired prompts: 101 low, 104 medium, 103 high | Non-empty answers 211/308 against 116/308; HTTP 200 on 285/308 against 308/308 (23 timeouts on the high band); latency p50/p90 20.9 s/80.8 s against 6.58 s/18.0 s; reported cost $0.120 against $0.218 | Delivery and latency only. The [audit](https://github.com/eminogrande/router/issues/387#issuecomment-8277574428) found answer text was not retained, so correctness cannot be graded; request order was fixed; trials were not repeated; a timeout cannot be attributed to provider, router or client. Earlier smaller runs on the same issue (6 and 18 prompts) are superseded. |
| 402 Auto alone under real coding load ([#387](https://github.com/eminogrande/router/issues/387#issuecomment-8269566783), [ThinkPad](https://github.com/eminogrande/router/issues/387#issuecomment-8269290635)) | Live 402 Auto `402-v0.3.53`; client Pi 1.12.0 | Pi 5: 10 sessions, 214 requests. ThinkPad: 51 turns across 2 tasks | 0 non-200, 0 `Retry-After`, 0 over-limit on both; all 10 Pi 5 sessions ended `rc=0` with a locally re-verified commit; one ThinkPad session died inside a long tool call under host memory pressure and passed when re-run | No upstream arm: neither machine holds the upstream credential, so this is availability, not a comparison. Wall time for the same prompt varied 3x with the served model, which is routing variance, not a speed signal. |
| Capacity signal on every-route-refused turns ([#572](https://github.com/eminogrande/router/issues/572#issuecomment-8262476261), [#573](https://github.com/eminogrande/router/pull/573)) | In the live build since `402-v0.3.52` | 40 failing-first assertions across Messages, Chat and Responses; 17 regenerated goldens; a localhost run with the real Pi client against a mock upstream | `capacity_exhausted` with `Retry-After: 10` on a transient refusal, or `retry_after: 10` inside the first error frame once the stream is primed; `upstream_outcome_unknown` with `x-should-retry: false` after output; permanent refusals unchanged | Never observed in production. Pi's SDK ignores `error.code` and retries `503` on its own schedule, so a client that waits on the signal must opt in (next row). |
| Pi client capacity wait ([#572](https://github.com/eminogrande/router/issues/572#issuecomment-8269112419), [#601](https://github.com/eminogrande/router/pull/601), [#604](https://github.com/eminogrande/router/pull/604)) | Trunk `402-v0.3.54`; not in the live build | 145 tests, 6 of them driving the real Pi agent loop against a loopback fixture | One request per attempt with the model's own retries off; the wait tool never appears in a request; cancel sends nothing; a standalone session reopened mid-wait resumes the turn, while an RPC session leaves it to the host; a wait past its retention limit expires | Opt-in `X402_CAPACITY_WAIT=1`. No live 402 Auto trial. A wait does not survive a T3 runner restart: measured and independently re-measured on T3 `0.1.18` ([#572](https://github.com/eminogrande/router/issues/572#issuecomment-8280709793)). |
| Saturation and recovery under concurrency ([#592](https://github.com/eminogrande/router/pull/592)) | Trunk `996c5fed5`, in `402-v0.3.54` | 6 scenarios; 12/12 pass on a Pi 5 (`go1.26.12 linux/arm64`) and 12/12 again on a local `go test` run | Turns above a fixture ceiling park, recover when capacity returns and settle once; an over-window outage settles nothing; committed work never replays | Synthetic loopback fixture and a virtual clock, no real provider capacity. |

**The controlled live matched comparison is blocked, not run.** [#387](https://github.com/eminogrande/router/issues/387)
asks for identical unseen prompts, randomized order and repeated trials against fork, upstream and pinned baselines. Its
runner passes its offline gates but fails closed on every live preflight (`ready: false`, last at 2027-01-01 11:59Z):
the router has no server-side proof that a chat turn cannot spend past an allowance, so a live campaign would be an
unenforceable spend. Until that proof exists, the rows above are what there is, and they are inconclusive on quality.

For a discriminating quality benchmark of the CodeFast unlimited models (LiveCodeBench v6 hard split,
official tests, both protocol endpoints, vision probe), see
[`bench/codefast-unlimited/`](bench/codefast-unlimited/README.md) and the
[2026-12-15 model-selection decision](docs/decisions.md).

## Run it

The upstream `make full-setup` stack uses fixed development credentials and a stub classifier. Never expose it.
For this fork, follow the [production guide](deploy/nuri/README.md) and use the release configuration below.

```sh
# Clean release checkout only; deploy/nuri/README.md covers secrets and the one-time seed step.
python3 scripts/scan_secrets.py --worktree && \
  ROUTER_SHA="$(git rev-parse HEAD)" docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
curl --fail http://127.0.0.1:8080/readyz
curl --fail http://127.0.0.1:8080/v1/version  # compare with the intended release

# Local development without the payment edge. Do not expose this stack.
ROUTER_PAYMENT_EDGE_ENABLED=false docker compose -f docker-compose.nuri.yml up -d --build
```

## Add or remove models

In the dashboard, go to **Settings → Provider API keys → Add custom endpoint**. Give each connection a name,
a compatible API protocol, a public HTTPS base URL and its own key. Discover models or type their IDs. Save a
connection with no models while it is offline and add IDs later. A connection without models receives no traffic.
See [custom endpoint setup](docs/CONFIGURATION.md#custom-endpoints) for protocol details and removal.

In [the model pool](config/nuri-models.yaml), set `enabled: false` to disable a model. To add an existing catalog
model, copy a block and fill in its ID, provider, tier, capability, difficulty center, skills and prices per million
tokens. The scorer reloads valid edits without retraining.

```sh
python3 bench/nuri/eval_model.py --all-enabled --dry-run   # offline contract check, no provider spend
```

Use the [live comparison checklist](docs/NURI-MAINTENANCE.md#weekly-comparison-checklist) before updating
skills. Measure into a disposable copy and review the diff before changing the serving pool.

## Payments: x402, L402/MPP and access tokens

Four credentials can admit `POST /v1/chat/completions`, `POST /v1/messages` and `POST /v1/route`. The edge tries them in this
order and answers HTTP 402 when none succeeds: a `nuri_sk_*` access token, an existing `rk_*` router key, an x402
payment, an L402/MPP credential.

| Rail | What it is | Use it when |
| --- | --- | --- |
| x402 | An HTTP 402 payment challenge. The client signs an exact EIP-3009 USDC authorization on Base; the facilitator verifies it before inference and settles after a usable answer is stored. | You are an agent with a funded Base wallet and no account with us. |
| L402 / MPP | A Lightning credential: a macaroon plus the invoice preimage in the `Authorization` header. | You already hold a macaroon minted with our secret. This router verifies credentials; it does not issue invoices. |
| Access token | A durable `nuri_sk_*` bearer stored as a hash in PostgreSQL. | You are our own tool, or a friend we issued one to. No per-call payment. |

### The 402 challenge

```sh
curl -sD - -o /dev/null -X POST https://auto.paymentrequired.com/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}' \
  | grep -i '^payment-required:' | cut -d' ' -f2 | tr -d '\r' | base64 -d | python3 -m json.tool
```

The response is HTTP 402 with `Cache-Control: no-store`, `WWW-Authenticate: L402 realm="nuri-router"`, the body
`{"error":"payment_required"}` and a base64 `Payment-Required` header that decodes to:

```json
{
  "x402Version": 2,
  "error": "payment required",
  "resource": {"url": "/v1/chat/completions", "description": "Nuri router inference", "mimeType": "application/json"},
  "accepts": [
    {
      "scheme": "exact",
      "network": "eip155:8453",
      "amount": "1000",
      "asset": "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
      "payTo": "0xd353663587c3eFbeF566cbA5527D755D624E0205",
      "maxTimeoutSeconds": 60,
      "extra": {"name": "USD Coin", "version": "2"}
    }
  ]
}
```

| Field | Value in production | Meaning |
| --- | --- | --- |
| `x402Version` | `2` | Challenge version. |
| `resource.url` | `/v1/chat/completions` | The path that was requested. |
| `accepts[0].scheme` | `exact` | Pay exactly the stated amount. |
| `accepts[0].network` | `eip155:8453` | Base. |
| `accepts[0].amount` | `1000` | Atomic USDC units, 0.001 USDC. Sign exactly the quoted amount. |
| `accepts[0].asset` | `0x833589fcd6edb6e08f4c7c32d4f71b54bda02913` | Native USDC on Base. |
| `accepts[0].payTo` | `0xd353663587c3eFbeF566cbA5527D755D624E0205` | The operator's Base address. |
| `accepts[0].maxTimeoutSeconds` | `60` | Window for `validAfter` / `validBefore`. |
| `accepts[0].extra` | `USD Coin`, version `2` | EIP-712 domain of the USDC contract; must be echoed back. |

### Paying with a wallet (x402 exact on Base USDC)

1. Send the request without a credential and keep the `accepts[0]` block from the 402.
2. Sign an EIP-3009 `transferWithAuthorization` for Base USDC: `to` = `payTo`, `value` equal to `amount`, `validAfter`
   and `validBefore` inside the timeout, a fresh `nonce`. The payer needs no gas; the facilitator submits the transfer.
3. Retry with the base64 payload in `PAYMENT-SIGNATURE`, echoing `accepted` back unchanged:

```json
{
  "x402Version": 2,
  "accepted": {
    "scheme": "exact",
    "network": "eip155:8453",
    "amount": "1000",
    "asset": "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
    "payTo": "0xd353663587c3eFbeF566cbA5527D755D624E0205",
    "maxTimeoutSeconds": 60,
    "extra": {"name": "USD Coin", "version": "2"}
  },
  "payload": {
    "signature": "0x…",
    "authorization": {
      "from": "0x…",
      "to": "0xd353663587c3eFbeF566cbA5527D755D624E0205",
      "value": "1000",
      "validAfter": "…",
      "validBefore": "…",
      "nonce": "0x…"
    }
  }
}
```

```sh
curl -i https://auto.paymentrequired.com/v1/chat/completions \
  -H "PAYMENT-SIGNATURE: $X402_PAYMENT_SIGNATURE" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

The exact-payment path checks the authorization locally, then asks PayAI to verify it. It generates a usable
nonstreaming answer, stores it encrypted, and only then submits settlement. A confirmed answer carries
`X-Payment-Rail: x402` and a base64 `PAYMENT-RESPONSE` with the transaction, network and payer.

A 402 means payment is required or was declined. A timeout or gateway error is **not** proof that no charge
occurred. Keep the original signed request private. To recover a confirmed result, replay the
[exact request and headers](internal/paymentedge/README.md#paid-x402-requests), not a fresh payment.
For `payment_in_progress`, wait before retrying the identical request. For `settlement_unknown`, stop
and reconcile. Paid streaming is not supported.

### Paying with Lightning (L402/MPP)

```http
Authorization: L402 <base64-macaroon>:<hex-preimage>
```

The `Payment` scheme is accepted as well. The macaroon must be packet-serialized, its identifier must contain the
invoice's 32-byte `payment_hash`, its HMAC chain must root at `ROUTER_L402_MACAROON_SECRET`, and `sha256(preimage)`
must equal that hash. Third-party caveats are rejected. Each payment hash is redeemed once: the first accepted
request records it in the payment journal, and replaying the same macaroon and preimage returns HTTP 402. A
missing or unavailable journal fails closed with HTTP 503. The router verifies only: it mints no invoice and no
macaroon, so a client needs one issued with our secret.

### Access tokens instead

```sh
export ROUTER_URL=http://127.0.0.1:8080
export ROUTER_INTERNAL_BEARER='...'    # from .env.production
go run ./cmd/nuri-token add friend      # prints the nuri_sk_* value once
go run ./cmd/nuri-token list
go run ./cmd/nuri-token revoke key_0123456789ab
```

`nuri-token` wraps the admin API at `/v1/internal/nuri-keys` (`POST` to create, `GET` to list, `DELETE /:id` to
revoke), which requires the internal bearer. PostgreSQL stores the SHA-256 hash and a safe prefix, never the plaintext.
Revocation is immediate; unknown and revoked tokens get 401, not a payment challenge.

```sh
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

A valid token is exchanged for the operator's internal router key before inference, so the turn skips payment and runs
on our own subscriptions and provider keys. It costs us, not the caller.

### What is verified today, and what is not

Verified on production:

- an unauthenticated `POST /v1/chat/completions` returns 402 with the challenge above, field for field, plus
  `WWW-Authenticate: L402 realm="nuri-router"` and `Cache-Control: no-store`;
- an unknown `nuri_sk_*` token returns 401 `{"error":"unauthorized"}`, and a valid token reaches inference;
- the [December 12, 2026 verification](https://github.com/eminogrande/router/issues/37#issuecomment-7655579674)
  recorded a funded nonstreaming chat answer, a receipt and one matching 0.001 USDC transfer on Base. Replaying
  the identical request after expiry returned the same answer, request ID and receipt without a second debit.

Verified by tests in `internal/paymentedge/`: the exact challenge, the token lifecycle, fail-closed rejection of
malformed, underpaid, wrong-asset and wrong-recipient payloads, and verify → settle → receipt against an in-process
fake facilitator.

Not verified:

- A successful sponsored chat on the current build is [not verified](https://github.com/eminogrande/router/issues/54).
  Use the [read-only sponsor check](deploy/nuri/README.md) before any funded test.
- Funded live calls on `/v1/messages` and `/v1/route` are not covered by the chat test.
- The [earlier gateway incident](https://github.com/eminogrande/router/issues/37) still needs private reconciliation.
- **No L402 payment has been proven**, and no invoice or macaroon issuer is deployed here.

### Pricing and where the money goes

- **Flat per call, not per token.** The challenge asks for `1000` atomic USDC units — 0.001 USDC — per request,
  whatever model and size the router picks. Both overpayment and underpayment are rejected.
- **The payer pays the operator.** Settled USDC lands at `payTo` on Base, the operator's address in production. PayAI
  is the facilitator; we have not measured its fee.
- **Payment is not provider funding.** The selected upstream model still runs on the operator's own subscriptions or
  provider keys.
- **Tokens cost the caller nothing per call.** A token turn consumes our own subscription capacity and metered
  overflow.
- Operators set the price and the destination with `ROUTER_X402_AMOUNT`, `ROUTER_X402_PAY_TO` and
  `ROUTER_X402_FACILITATOR_URL`, and turn Lightning off with `ROUTER_L402_ENABLED=false`.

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
