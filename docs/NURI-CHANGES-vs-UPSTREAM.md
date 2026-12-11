# Nuri changes vs upstream

Generated on 2026-12-11 from the real three-dot diff:

```sh
git diff --stat origin/main...paymentrequired
```

Source snapshot: `paymentrequired` at `cae9605783a32d7b48d1ed305d7b2d80525ffb0c`,
`origin/main` at `1083d219acdf53a6af97c7c66d5425969b85404d`, with merge base
`7737b57c2b5b873141b75150d94f77ebc8364641`. At that snapshot the branch was
54 commits ahead and 71 commits behind upstream. The three-dot comparison
shows Nuri changes since the common ancestor; it does not mix in upstream's
71 newer commits. This stat snapshot immediately precedes the commit that adds
this change list, the sync procedure, and the sync script.

## Human summary

### Auto router

- Adds Nuri Stage 1 routing rules, a deadline-safe policy sidecar path, and a
  fail-safe routing budget.
- Adds session-pin escalation, automatic thinking-effort selection, and effort
  fields in policy route responses.
- Connects the Go catalog and sidecar router to the Nuri scorer and embedder.
- Adds regression tests for sidecar deadlines, effort routing, Stage 1, and
  pin escalation.

### Payments edge

- Adds `internal/paymentedge/**`: PayAI x402/L402 verification, payment
  middleware, administrative operations, and durable `nuri_sk_*` API tokens.
- Adds the `cmd/nuri-token` CLI and its tests.
- Extends telemetry SQL and generated query code used by the token-aware
  dashboard; missing credential source is treated as API traffic.

### Model pool

- Adds hot-reloadable `config/nuri-models.yaml` and the Nuri Docker Compose
  deployment.
- Adds and tunes CodeFast, MiniMax, Kimi, DeepSeek, OpenRouter, AllModels, and
  open-model catalog entries and provider registration.
- Keeps primary provider identities separate from gateway bindings, supports
  configured OpenRouter sidecar candidates, and adds refusal-only and pool
  anti-collapse controls.

### Training and evaluation

- Adds the EmbeddingGemma 2 ONNX embedder sidecar and the XGBoost difficulty
  scorer sidecar, including versioned v0.1.0, v0.2.0, and v0.3.0 artifacts.
- Adds dataset building, evaluation, judging, calibration, training, promotion,
  and continuous measure/retrain/promote tooling.
- Adds the 300-prompt holdout, Go tasks, latency and preference benchmarks,
  promotion gates, and the daily self-improvement loop.

### Dashboard and client

- Adds the `clients/x402-pi-router/**` Pi extension with routed models,
  dispatch, compaction, safety checks, LSP integration, skills, and tests.
- Enables the `/ui/` dashboard path and adds dashboard telemetry coverage.
- Adds automatic effort behavior used by the router UI and clients.

### Documentation, deployment, and automation

- Adds `README.nuri.md`, Nuri architecture and implementation documentation,
  deployment instructions, production Compose configuration, and Nuri model
  configuration.
- Adds daily external router testing and the existing fork-main upstream sync
  workflow.
- Adds the daily `paymentrequired` sync procedure, fail-closed sync script,
  daily GitHub workflow and read-only server report alongside this generated
  inventory.

## Additional shared files in the real diff

The small-edit list in the sync guide is not the whole diff. The comparison
also contains Nuri additions or edits in `cmd/nuri-token/**`,
`cmd/router/provider_registration.go`, `cmd/router/allmodels_provider_test.go`,
`db/queries/model_router_request_telemetry.sql`,
`internal/sqlc/model_router_request_telemetry.sql.go`,
`internal/postgres/telemetry_dashboard_test.go`, `internal/providers/**`,
`internal/router/catalog/*models*`, `internal/router/policy/**`,
`internal/policyclient/route_response*`, `docs/README.md`, and
`.github/workflows/{daily-router-test,sync-upstream}.yml`. Review these during
conflict resolution as well.

## Full diff stat

```text
 .github/workflows/daily-router-test.yml            |  436 ++++
 .github/workflows/sync-upstream.yml                |   53 +
 README.nuri.md                                     |  307 +++
 bench/nuri/.gitignore                              |    1 +
 bench/nuri/baseline.py                             |  255 +++
 bench/nuri/eval_model.py                           |  717 +++++++
 bench/nuri/evidence/pref_evidence.json             | 1280 +++++++++++
 bench/nuri/evidence/pref_table.md                  |   32 +
 bench/nuri/gates.py                                |   41 +
 bench/nuri/go_tasks/prompts.jsonl                  |    8 +
 bench/nuri/holdout/README.md                       |   36 +
 bench/nuri/holdout/manifest.json                   |   14 +
 bench/nuri/holdout/prompts.jsonl                   |  300 +++
 bench/nuri/latency.py                              |  403 ++++
 bench/nuri/pref_ab.py                              |  524 +++++
 bench/nuri/promote.py                              |  223 ++
 bench/nuri/tests/test_eval_model.py                |  327 +++
 bench/nuri/tests/test_gates.py                     |  263 +++
 bench/nuri/tests/test_promote.py                   |  243 +++
 clients/x402-pi-router/LICENSE                     |  202 ++
 clients/x402-pi-router/NOTICE                      |   15 +
 clients/x402-pi-router/README.md                   |   98 +
 clients/x402-pi-router/package-lock.json           | 2231 ++++++++++++++++++++
 clients/x402-pi-router/package.json                |   37 +
 .../x402-pi-router/skills/install-lsps/SKILL.md    |   75 +
 clients/x402-pi-router/skills/lsp-guide/SKILL.md   |   64 +
 clients/x402-pi-router/src/compaction.ts           |  189 ++
 clients/x402-pi-router/src/config.ts               |  147 ++
 clients/x402-pi-router/src/context-window.ts       |   13 +
 clients/x402-pi-router/src/default-model.ts        |   18 +
 clients/x402-pi-router/src/dispatch.ts             |  367 ++++
 clients/x402-pi-router/src/index.ts                |   32 +
 clients/x402-pi-router/src/lsp-broker.ts           |  256 +++
 clients/x402-pi-router/src/lsp-client.ts           |  436 ++++
 clients/x402-pi-router/src/lsp-format.ts           |  231 ++
 clients/x402-pi-router/src/lsp-install.ts          |  216 ++
 clients/x402-pi-router/src/lsp-protocol.ts         |  129 ++
 clients/x402-pi-router/src/lsp-servers.ts          |  362 ++++
 clients/x402-pi-router/src/lsp.ts                  |  536 +++++
 clients/x402-pi-router/src/metadata.ts             |   20 +
 clients/x402-pi-router/src/provider.ts             |   49 +
 clients/x402-pi-router/src/routed-model.ts         |  117 +
 clients/x402-pi-router/src/safety.ts               |   67 +
 clients/x402-pi-router/src/ui.ts                   |   25 +
 clients/x402-pi-router/test/compaction.test.ts     |  274 +++
 clients/x402-pi-router/test/config.test.ts         |  128 ++
 clients/x402-pi-router/test/default-model.test.ts  |   52 +
 clients/x402-pi-router/test/dispatch.test.ts       |   64 +
 clients/x402-pi-router/test/lsp.test.ts            | 1031 +++++++++
 clients/x402-pi-router/test/metadata.test.ts       |   74 +
 clients/x402-pi-router/test/provider.test.ts       |  119 ++
 clients/x402-pi-router/test/routed-model.test.ts   |  157 ++
 clients/x402-pi-router/test/safety.test.ts         |   43 +
 clients/x402-pi-router/tsconfig.json               |   12 +
 cmd/nuri-token/main.go                             |  130 ++
 cmd/nuri-token/main_test.go                        |   79 +
 cmd/router/allmodels_provider_test.go              |   32 +
 cmd/router/main.go                                 |   44 +-
 cmd/router/policy_sidecars.go                      |    6 +-
 cmd/router/provider_registration.go                |   18 +
 config/nuri-models.yaml                            |  258 +++
 db/queries/model_router_request_telemetry.sql      |    8 +-
 deploy/nuri/README.md                              |  139 ++
 deploy/nuri/auto-improve.sh                        |  926 ++++++++
 deploy/nuri/docker-compose.prod.yml                |  199 ++
 docker-compose.nuri.yml                            |  151 ++
 docs/NURI-ARCHITECTURE.md                          |  510 +++++
 docs/NURI-IMPLEMENTATION-CHECKLIST.md              |  192 ++
 docs/README.md                                     |    1 +
 internal/paymentedge/admin.go                      |   68 +
 internal/paymentedge/middleware.go                 |  272 +++
 internal/paymentedge/middleware_test.go            |  293 +++
 internal/paymentedge/tokens.go                     |  332 +++
 internal/paymentedge/tokens_test.go                |  120 ++
 internal/paymentedge/verifier.go                   |  381 ++++
 internal/paymentedge/verifier_test.go              |  224 ++
 internal/policyclient/client.go                    |   14 +-
 internal/policyclient/client_test.go               |   28 +
 internal/policyclient/route_response.go            |   10 +
 .../policyclient/route_response_effort_test.go     |   67 +
 internal/postgres/telemetry_dashboard_test.go      |   37 +
 internal/providers/allmodels.go                    |    8 +
 internal/providers/openaicompat/client.go          |    2 +
 internal/router/catalog/allmodels_models.go        |   34 +
 internal/router/catalog/allmodels_models_test.go   |   35 +
 internal/router/catalog/catalog.go                 |   37 +-
 internal/router/catalog/catalog_force_only.go      |    4 -
 internal/router/catalog/catalog_force_only_test.go |    4 +-
 internal/router/catalog/catalog_test.go            |   66 +
 internal/router/catalog/codefast_models.go         |   18 +
 internal/router/catalog/family_test.go             |    4 +-
 internal/router/policy/contract.go                 |    1 +
 internal/router/policy/sidecar_router.go           |    7 +-
 .../router/policy/sidecar_router_effort_test.go    |   59 +
 internal/routingpolicy/session_pin_escalation.go   |   35 +
 .../routingpolicy/session_pin_escalation_test.go   |   92 +
 internal/routingpolicy/session_route.go            |   10 +-
 internal/routingpolicy/stage1.go                   |   56 +
 internal/routingpolicy/stage1_test.go              |   60 +
 .../sqlc/model_router_request_telemetry.sql.go     |   16 +-
 sidecars/nuri-embedder/.gitignore                  |    4 +
 sidecars/nuri-embedder/Dockerfile                  |   24 +
 sidecars/nuri-embedder/README.md                   |   83 +
 sidecars/nuri-embedder/app.py                      |  104 +
 sidecars/nuri-embedder/benchmark.py                |  106 +
 sidecars/nuri-embedder/contract.py                 |   31 +
 sidecars/nuri-embedder/embedder.py                 |  208 ++
 sidecars/nuri-embedder/pyproject.toml              |   28 +
 sidecars/nuri-embedder/tests/test_embedder.py      |  144 ++
 sidecars/nuri-embedder/window.py                   |  124 ++
 sidecars/nuri-scorer/Dockerfile                    |   24 +
 sidecars/nuri-scorer/README.md                     |   42 +
 sidecars/nuri-scorer/app.py                        |  206 ++
 sidecars/nuri-scorer/artifacts.py                  |   79 +
 .../artifacts/v0.1.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.1.0/manifest.json     |  548 +++++
 .../artifacts/v0.2.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.2.0/manifest.json     |  564 +++++
 .../artifacts/v0.3.0/difficulty_xgb.json           |    1 +
 .../nuri-scorer/artifacts/v0.3.0/manifest.json     |  555 +++++
 sidecars/nuri-scorer/capability_table.py           |  275 +++
 sidecars/nuri-scorer/pyproject.toml                |   28 +
 sidecars/nuri-scorer/scorer.py                     |  764 +++++++
 sidecars/nuri-scorer/stage1.py                     |  157 ++
 sidecars/nuri-scorer/tests/test_continuous.py      |  306 +++
 sidecars/nuri-scorer/tests/test_deadline.py        |  113 +
 sidecars/nuri-scorer/tests/test_refusal_only.py    |  229 ++
 sidecars/nuri-scorer/tests/test_routing_prefs.py   |  276 +++
 sidecars/nuri-scorer/tests/test_scorer.py          |  254 +++
 sidecars/nuri-scorer/tests/test_skill_ranking.py   |  353 ++++
 sidecars/nuri-scorer/training/README.md            |   84 +
 sidecars/nuri-scorer/training/build_dataset.py     |  278 +++
 .../nuri-scorer/training/calibrate_live_pool.py    |   57 +
 sidecars/nuri-scorer/training/continuous.py        |  533 +++++
 sidecars/nuri-scorer/training/evaluate.py          |   53 +
 sidecars/nuri-scorer/training/judge_label.py       |   43 +
 sidecars/nuri-scorer/training/promote.py           |   67 +
 sidecars/nuri-scorer/training/train_xgboost.py     |  163 ++
 138 files changed, 25316 insertions(+), 30 deletions(-)
```
