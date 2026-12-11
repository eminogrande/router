# Offline Nuri training

All learning is offline. The serving endpoints never retain outcomes or update a model.

## Dataset

Extract the MIT-licensed `NPULH/LLMRouterBench` `bench-release.tar.gz`, then run:

```sh
python training/build_dataset.py /path/to/bench-release \
  --embedder-url http://nuri-embedder:8091/embed --output /tmp/nuri/train.jsonl
```

The reader handles raw JSON and BaselineRecord-style JSONL, nested ArenaHard prompts, arbitrary source-file index offsets, and disjoint model pools. Null scores are skipped. Prompts join on `(dataset_id, split, normalised_record_index)` and difficulty is `1 - mean(available model scores)`. Source files must cover the same prompt sequence for index-offset normalisation. Without `--embedder-url`, the output contains labels but no embeddings; add 512d embeddings before training.

Synthetic wiring checks need no dataset or credentials:

```sh
python training/build_dataset.py --bootstrap --output /tmp/nuri/bootstrap.jsonl
python training/train_xgboost.py --dataset /tmp/nuri/bootstrap.jsonl \
  --output-root /tmp/nuri/artifacts --version v0.3.0
```

To rebuild the committed bootstrap artifact into an empty directory:

```sh
python training/train_xgboost.py --bootstrap --output-root /tmp/nuri/artifacts --version v0.1.0
```

Training uses 512 embedding values followed by the fixed Stage 1 numeric feature order. Ten percent embedding dropout by default teaches the feature-only fallback. Artifact writes are atomic and existing versions are rejected. The bootstrap model is deliberately small and makes no benchmark-quality claim.

## Evaluation and promotion

```sh
python training/evaluate.py --dataset /tmp/nuri/holdout.jsonl \
  --artifact-root /tmp/nuri/artifacts --version v0.3.0
python training/promote.py --candidate-metrics candidate.json \
  --current-metrics current.json --default-metrics default.json \
  --source-root /tmp/nuri/artifacts --destination-root artifacts --version v0.3.0
```

Promotion requires strictly higher 300-prompt `holdout_accuracy` than both the current Nuri policy and Weave's default cluster scorer, plus `p95_route_ms < 50`. Metrics files are reviewed offline evaluation outputs; promotion copies and re-verifies the immutable artifact.

The committed `artifacts/v0.3.0` release was trained on 28,403 rows (27,203 `NPULH/LLMRouterBench` plus 1,200
`nuri_casual_chat` rows) and its manifest records test MAE 0.1983 and casual-prompt predicted difficulty 0.0501.

## Live-pool calibration and judging

`calibrate_live_pool.py --holdout holdout.jsonl --output pool.json` estimates capabilities and successful-difficulty centres from `model_scores` for MiniMax-M4, GLM-5.4, and Kimi-K3.1. Prices stay explicit in the table. Review the generated JSON before deploying it through `NURI_CAPABILITY_TABLE`.

`judge_label.py --input judged.jsonl --output labelled.jsonl` accepts exactly three scores per row in `judge_scores` and writes their median. Judge calls and credential handling remain outside this repository; this script only combines already-produced offline judgments.

## Continuous improvement loop

`continuous.py` runs the whole loop. Every step is read-only against production and
fails closed: no step writes a prompt, a credential, or a partially measured result.

```sh
# 1. collect: append routed turns as hashes and metadata (weekly)
python training/continuous.py collect --hours 168 --limit 5000

# 2. measure: score every enabled model live and rewrite config/nuri-models.yaml (weekly)
WEAVE_ROUTER_KEY=... python training/continuous.py measure

# 3. retrain: write a NEW immutable artifact version from the corpus plus labelled rows (monthly)
python training/continuous.py retrain --corpus /tmp/nuri/train.jsonl --labelled /tmp/nuri/labelled.jsonl

# 4. promote: gate on the 300-prompt holdout and the p95 route budget, then swap the default (monthly)
python training/continuous.py promote --candidate-version v0.3.1 --current-version v0.3.0 \
  --holdout /tmp/nuri/holdout.jsonl --baseline-metrics baseline.json --apply
```

Cadence: run `collect` and `measure` weekly, `retrain` and `promote` monthly. Promotion
needs a full holdout and a fresh latency sample, so it never runs on a partial week.

`collect` queries the router Postgres over SSH in a read-only transaction, hashes the
prompt identity server-side, and never selects a content column. When an installation
has content capture off — the default — only the hash and metadata are stored, and any
row that carries a content-shaped field is dropped. `measure` evaluates into a temporary
copy of the model table and replaces the real file only after a clean run. `retrain`
refuses to write over an existing version and picks the next patch version itself.
`promote` fails closed unless the candidate's holdout MAE beats both the current
artifact and the Weave baseline while measured p95 route latency stays under 50 ms;
`--apply` is required before `NURI_ARTIFACT_VERSION` changes anywhere.
