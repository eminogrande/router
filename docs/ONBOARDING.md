Created: 2026-12-12
Last edited: 2026-12-12

# 402 Router onboarding

Everything a fresh agent or engineer needs to be productive in ten minutes. Development happens in
[`eminogrande/router`](https://github.com/eminogrande/router) on the `paymentrequired` branch; upstream is
[`weave-os/router`](https://github.com/weave-os/router) on `main`. The internal fork name is **Nuri**; 402 Router is the
public name.

Read in this order if you only have ten minutes: this page, [`README.md`](../README.md),
[architecture](NURI-ARCHITECTURE.md), [operator runbook](../deploy/nuri/README.md).

## What 402 Router is

402 Router is a fork of the Weave Go proxy that routes coding-agent and API traffic to a pool of **open-weight models**
instead of one closed vendor. It keeps upstream protocol translation, streaming, tools, BYOK, the dashboard, PostgreSQL and
telemetry, and adds a locally trained router, a pay-per-call payment edge, refusal and exception paths, a daily
self-improvement loop and a Pi plugin.

### The four pillars

| Pillar | What it means | Where it lives |
| --- | --- | --- |
| Open models only | The automatic pool contains open-weight models only. API compatibility with OpenAI or Anthropic does not put a closed model in the pool. | `config/nuri-models.yaml`, `internal/router/catalog/` |
| Self-trained router | A local embedder plus a locally trained XGBoost scorer predict prompt difficulty and map it onto measured skills and prices. No hosted embedding API, no per-request learning. | `sidecars/nuri-embedder/`, `sidecars/nuri-scorer/`, `bench/nuri/` |
| Own subscriptions and tokens | Included subscription capacity is used before metered overflow. Access is by durable `nuri_sk_*` token, existing `rk_*` router key, or a linked subscription. A credential never funds another surface or tenant. | `internal/paymentedge/`, `cmd/nuri-token/`, `internal/credentials/` |
| x402 / MPP payments | Without a valid credential, a protected request pays per call: x402 v2 exact Base USDC through PayAI, or Lightning L402/MPP. Otherwise it gets HTTP 402 with a challenge. | `internal/paymentedge/`, [payments guide](../README.md#payments-x402-l402mpp-and-access-tokens) |

## Repository layout: ours vs upstream

`origin` is upstream (`weave-os/router`), `fork` is ours (`eminogrande/router`). Never push to `origin`.

| Path | Owner | Rule |
| --- | --- | --- |
| `internal/paymentedge/**` | Fork only | Upstream must never replace it. |
| `sidecars/nuri-embedder/**`, `sidecars/nuri-scorer/**` | Fork only | Embedder, scorer, training, immutable artifacts. |
| `bench/nuri/**` | Fork only | Holdout, calibration, gates, promotion, evidence. |
| `clients/x402-pi-router/**` | Fork only | Pi plugin. |
| `config/nuri-models.yaml` | Fork only | Hot-reloadable live pool and routing preferences. |
| `deploy/nuri/**`, `docker-compose.nuri.yml` | Fork only | Production bundle, auto-improve loop, sync report. |
| `docs/NURI-*.md`, `docs/ONBOARDING.md` | Fork only | Fork documentation. |
| `README.md` | Fork, upstream also edits it | Keep the branch version on conflict; reapply upstream README changes as fork docs. |
| `internal/router/catalog/catalog.go`, `cmd/router/main.go`, `cmd/router/policy_sidecars.go`, `internal/policyclient/client.go`, `internal/routingpolicy/**` | Shared, with fork edits | Manual semantic review on every merge; combine both sides. |
| Everything else (`internal/proxy`, `internal/translate`, `internal/providers`, `db`, `frontend`, `install`, `smoke`, other `docs/`) | Upstream | Take upstream; reapply fork behavior if it depended on it. |

The current inventory of fork changes is [NURI-CHANGES-vs-UPSTREAM.md](NURI-CHANGES-vs-UPSTREAM.md); the merge rules are in
[NURI-UPSTREAM-SYNC.md](NURI-UPSTREAM-SYNC.md).

## Run it locally

Local Nuri stack: router, scorer, embedder, PostgreSQL and the Pub/Sub emulator, payment edge off. Do not expose it.

```sh
ROUTER_PAYMENT_EDGE_ENABLED=false docker compose -f docker-compose.nuri.yml up -d --build
curl --fail http://127.0.0.1:8080/readyz
```

| Service | Local address |
| --- | --- |
| Router (OpenAI, Anthropic, `/v1/route`, `/ui/`) | `http://127.0.0.1:8080` |
| PostgreSQL | `localhost:5433` |
| Pub/Sub emulator | `localhost:8085` |
| `nuri-scorer` | container network only, port 8090 |
| `nuri-embedder` | container network only, port 8091 |

Upstream-style hot reload without the scorer:

```sh
make db      # Postgres on 5433
make setup   # schema, migrations, seed one rk_ key (re-running rotates it)
make dev     # server with hot reload on 8080
```

Provider keys go in the Git-ignored `.env.local`. The payment edge refuses to boot without `ROUTER_INTERNAL_BEARER`, an
active `ROUTER_INTERNAL_ROUTER_KEY` and, when Lightning is on, `ROUTER_L402_MACAROON_SECRET`.

## Run it on the server

The production router runs on the VPS behind `auto.paymentrequired.com`, deploy root `/opt/nuri-router`, Compose project
`nuri-router`. It is not the `paymentrequired` tools host.

| What | Address |
| --- | --- |
| Public API and dashboard | `https://auto.paymentrequired.com` (TLS 443, Caddy or nginx in front) |
| Router on the box | `http://127.0.0.1:8080` — the only published port |
| `nuri-scorer` | container network only, port 8090 |
| `nuri-embedder` | container network only, port 8091 |
| PostgreSQL | container network only, port 5432 |
| Pub/Sub emulator | container network only, port 8085 |

```sh
cd /opt/nuri-router
docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
curl --fail http://127.0.0.1:8080/readyz
docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml logs --tail=200 server nuri-scorer
```

Secrets live in `.env.production` with mode `0600` and are never committed. The reverse proxy must preserve
`PAYMENT-SIGNATURE`, `PAYMENT-REQUIRED` and `PAYMENT-RESPONSE`. A local repair is not a production deploy: never deploy,
dispatch or run production SQL as part of a fix.

## Add or remove a model

1. Edit `config/nuri-models.yaml`. To remove a model set `enabled: false`. To add one, copy a block and fill in catalog
   model ID, provider, tier, capability, difficulty center, skills, speed score and per-million-token USD prices. The
   provider must be configured and the model must have a router catalog binding.
2. Check the pool offline, no provider spend:

   ```sh
   python3 bench/nuri/eval_model.py --all-enabled --dry-run
   ```

3. Re-measure live and write measured skills atomically (spends provider funds):

   ```sh
   export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
   python3 bench/nuri/eval_model.py --model provider/model \
     --url https://auto.paymentrequired.com/v1/chat/completions \
     --update-config config/nuri-models.yaml \
     --output bench/nuri/out/new-model.json
   ```

4. Review the diff, then enable. The scorer reloads the file when its mtime changes and keeps the last valid pool after a
   malformed edit. Retraining the difficulty model is not required.

Refusal-only models stay out of ordinary traffic: they need a refusal signal on the turn, and they are never re-measured
against generic prompts. The daily loop re-measures the enabled pool on its own.

## Issue and revoke access tokens

```sh
export ROUTER_URL=http://127.0.0.1:8080
export ROUTER_INTERNAL_BEARER='...'    # from .env.production, never printed
go run ./cmd/nuri-token add friend     # prints the nuri_sk_* value once
go run ./cmd/nuri-token list           # id, name, safe prefix, request count, timestamps
go run ./cmd/nuri-token revoke key_0123456789ab
```

PostgreSQL stores the SHA-256 hash and a safe prefix, never the plaintext. Revocation is immediate; unknown and revoked
tokens get 401, not a payment challenge. `ROUTER_INTERNAL_BEARER` and the internal `rk_*` key are server secrets, not
client tokens. Build a reusable binary with `go build -o /usr/local/bin/nuri-token ./cmd/nuri-token`.

The rail-by-rail guide, the exact 402 challenge and what is not yet proven are in
[Payments: x402, L402/MPP and access tokens](../README.md#payments-x402-l402mpp-and-access-tokens).

```sh
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

## Daily self-improvement loop

`deploy/nuri/auto-improve.sh` runs on the server at 04:00 UTC through `/etc/cron.d/nuri-auto-improve` (installed copy:
`/opt/nuri-router/auto-improve.sh`, log `/var/log/nuri-auto-improve.log`). Every step is idempotent and fails closed: a
failed step changes nothing.

1. Probe every enabled model; disable after three failing probes, re-enable after three passing ones.
2. Re-measure the pool and write measured quality, speed and cost into the config.
3. Label real work and judged production turns, and embed new Pi session rows.
4. Retrain into a **new** immutable artifact version when new rows appear.
5. Promote only when the 300-row holdout gate and the 50 ms p95 route budget pass.
6. Roll back to the previous version and pool config when the daily health test fails after a promote, or a collapse
   warning persists for two days.
7. Append a short summary report.

Reports and state, all under `/opt/nuri-router`:

| File | Content |
| --- | --- |
| `reports/auto-YYYY-MM-DD.md` | Ten-line daily summary: probes, pool, measure, label, retrain, promote, health, rollback. |
| `reports/training-YYYY-MM-DD.md` | Rows used, artifact created, gate result, holdout MAEs, route p95. |
| `reports/labels-YYYY-MM-DD.md` | Per-source labelled row counts. |
| `reports/measure-YYYY-MM-DD.json`, `.log` | Raw pool measurement. |
| `reports/YYYY-MM-DD.md`, `.json` | Server daily router test. |
| `reports/sync-YYYY-MM-DD.md` | Read-only upstream merge preview. |
| `state/auto-improve.json` | Probe streaks, consumed labelled files, promote and rollback history. |
| `history/<stamp>/` | Last five snapshots of config, compose file and served artifact. |

The external twin runs from GitHub at 06:00 UTC against the public endpoint and opens or comments on one issue when it
fails.

## Upstream sync (daily)

`scripts/nuri-sync-upstream.sh` merges upstream `main` into `paymentrequired`. GitHub runs it at 05:00 UTC; the server
writes a read-only preview at 05:30 UTC. It never deploys.

```sh
scripts/nuri-sync-upstream.sh --dry-run   # report only: fetch, merge preview, conflicts
scripts/nuri-sync-upstream.sh             # merge, test, commit; does not push
go test ./...
/tmp/nuri-embed-bench/bin/pytest -q sidecars/nuri-scorer/tests/
make arch-ratchet BASE=origin/main
git push fork paymentrequired
```

On conflicts: **fork behavior wins, upstream style is kept.** Identify both behaviors, reapply ours on the newest upstream
structure, never use `--ours` or `--theirs` wholesale, restore fork-only paths even when Git resolved them textually, keep
our `README.md`, and never discard an upstream security fix or credential-isolation rule to make the merge compile. Add a
regression test when behavior changed and rerun the three checks. A conflict or failed check leaves the branch unpushed and
updates the issue **Upstream sync needs a human** in `eminogrande/router`. Never force-push.

## Contributing pull requests upstream

Upstream changes go from a topic branch in the fork to `weave-os/router` `main`.

```sh
git switch -c fix/short-topic paymentrequired
git commit -s -m "fix(proxy): one conventional-commit subject"
gh pr create --repo weave-os/router --base main --head eminogrande:fix/short-topic
```

Rules that apply to every upstream PR and to fork work:

- DCO sign-off on every commit (`git commit -s`); Conventional Commits subjects.
- Imports flow inward only. Adapters never import each other; only `cmd/router` wires concrete adapters.
- No silent fallbacks: an undecidable route returns 503, not a default model.
- Never hand-edit generated code under `internal/sqlc/`; regenerate with `make generate`.
- No magic strings for provider or model names; use `internal/providers` constants.
- No DI containers, reflection wiring, `//nolint`, or growth of over-limit functions; `make arch-ratchet` enforces limits.
- The credential-isolation golden test stays byte-identical; never widen a credential across surfaces or tenants.
- Never log secrets, tokens, key hashes or full request bodies.
- Never put customer, company or private identifiers in anything committed here; the fork is public.
- New docs under `docs/` need a row in [`docs/README.md`](README.md); `python3 scripts/check_docs.py` enforces it.
- Every fork round appends an entry to [NURI-CHANGELOG.md](NURI-CHANGELOG.md) before it is pushed.

## Training data, retraining, and promotion

| Data | Location | Notes |
| --- | --- | --- |
| Frozen 300-prompt holdout | `bench/nuri/holdout/` in the repo; `/opt/nuri-router/training/holdout.jsonl` on the server | Synthetic, Apache-2.0, hash-pinned. Never used to train the regressor. |
| Base corpus | `/opt/nuri-router/training/corpus.jsonl` | 27,203 MIT `NPULH/LLMRouterBench` prompts plus 1,200 casual rows authored here. Empty until the extract is restored. |
| Operator session rows | `/opt/nuri-router/training/pi-sessions/`, `pi-rows.jsonl` | Embedded once, append-only, idempotent. |
| Labelled real work and judged turns | `/opt/nuri-router/training/labelled/` | Median of three open-model judges; prompt text only when content capture is on. |
| Baseline metrics | `/opt/nuri-router/training/baseline-metrics.json` | Bootstrap artifact holdout MAE. |
| Immutable artifacts | `sidecars/nuri-scorer/artifacts/vX.Y.Z/` | Version, manifest, model SHA-256. Existing versions are never overwritten. |

Retraining writes the next patch version from base corpus plus session rows plus labelled rows; `continuous.py
retrain` does the same by hand. Promotion is a separate gate (`bench/nuri/gates.py`): the candidate must beat both the
current artifact and the Weave baseline on at least 300 holdout rows, and measured p95 route latency must stay strictly
below 50 ms. Missing or non-finite metrics fail closed. Promotion only switches `NURI_ARTIFACT_VERSION` in the Compose
file and recreates the scorer.

```sh
python3 sidecars/nuri-scorer/training/continuous.py retrain --corpus /tmp/nuri/train.jsonl --labelled /tmp/nuri/labelled.jsonl
python3 sidecars/nuri-scorer/training/continuous.py promote --candidate-version v0.3.1 --current-version v0.3.0 \
  --holdout /tmp/nuri/holdout.jsonl --baseline-metrics baseline.json --apply
```

## Standing rules

1. **Routing must be learned, never hand-written rules.** Model choice comes from the trained difficulty model, the
   measured skill and price table, and measured preference flags. Do not add `if prompt contains X then model Y`
   branches, pinned winners or hand-tuned priors. Deterministic Stage-1 request facts and Go-owned eligibility, session
   pins, dispatch and the deadline fallback are safety invariants, not routing policy.
2. **Do not ask the operator about routine work.** Deploy, measure, retrain, promote, roll back, fix bugs and rerun tests,
   then report. Stop only for a destructive or irreversible action.
3. **Never train on upstream outputs.** No output of the hosted Weave router, or of any third-party router, may become a
   training row or a judge label. Allowed sources: the MIT benchmark, rows authored in this repository, and the
   operator's own sessions and open-model judged turns.
4. Learning is offline. Serving endpoints never retain outcomes or update a model.
5. Payments and provider funding are separate: settled USDC pays the router operator; the selected model still needs its
   own authorized credential.

## Current open work

Each item has a seeded issue in `eminogrande/router`.

### 1. Refusal detector rollout

Roll the refusal signal out end to end: the scorer admits refusal-only models only on a turn that carries
`previous_refusal` or a refusal with confidence at least 0.80, and fails closed otherwise. Wire the client signal, prove
the gate with tests, and measure a refusal turn. See [Add or remove a model](#add-or-remove-a-model) and
[Standing rules](#standing-rules).

### 2. Image routing verification

Image turns must reach image-capable models only. Verify the merged filter against the live pool: forced pins, session
pins, the fallback model and the scorer's candidate list all have to agree. See
[Add or remove a model](#add-or-remove-a-model).

### 3. Provider cooldown for rate limits

A provider that returns an upstream rate limit should cool down for a configurable window so the router stops hammering
it. Finish wiring, tests and the flag, then measure the effect on the pool. See
[Run it on the server](#run-it-on-the-server).

### 4. VPS training verification

Verify the retrain and promote path on the server: the base corpus file is empty, the last run trained a candidate on
session rows only, and the gate rejected it on route p95. Restore the corpus, confirm holdout and baseline inputs, and
prove one real promote. See [Training data, retraining, and promotion](#training-data-retraining-and-promotion).

### 5. Token dashboard

Give operators a token view in the dashboard: issued tokens, safe prefixes, request counts and revocation, with no
plaintext and no hashes. See [Issue and revoke access tokens](#issue-and-revoke-access-tokens).

### 6. Payer-account login

Finish payer accounts: wallet sign-in, account sessions, prepaid credits and account routes, without weakening the
credential-isolation rules. See [The four pillars](#the-four-pillars).

### 7. CodeFast pool re-measurement

CodeFast entries were re-pointed and re-measured once; re-measure them again and confirm skills, speed and prices in the
pool config still match the provider. See [Add or remove a model](#add-or-remove-a-model).

## First 30 minutes

- [ ] Clone the fork, `git switch paymentrequired`, confirm `origin` is upstream and `fork` is ours.
- [ ] Read [`README.md`](../README.md) and [architecture](NURI-ARCHITECTURE.md); skim the last round in the
      [changelog](NURI-CHANGELOG.md).
- [ ] Run `python3 scripts/agent_checks.py doctor` and `python3 scripts/agent_checks.py plan --base origin/main`.
- [ ] Start the local stack with the payment edge off and get `curl --fail http://127.0.0.1:8080/readyz`.
- [ ] Run `python3 bench/nuri/eval_model.py --all-enabled --dry-run` and read `config/nuri-models.yaml`.
- [ ] Run `go test ./...`, `make arch-ratchet BASE=origin/main` and the scorer tests; read any failure message.
- [ ] Read the latest `reports/auto-*.md` and `reports/training-*.md` on the server; know the current artifact version.
- [ ] Run `scripts/nuri-sync-upstream.sh --dry-run` once to see what a daily merge would do.
- [ ] Pick one seeded issue, branch from `paymentrequired`, commit with `-s`, and open the PR.
