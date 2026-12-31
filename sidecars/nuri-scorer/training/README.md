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

Promotion requires a strictly lower 300-prompt holdout MAE than both the current Nuri policy and Weave's default cluster scorer, the candidate's own single-row inference p95 under 50 ms, and `p95_route_ms < 50`. Metrics files are reviewed offline evaluation outputs; promotion copies and re-verifies the immutable artifact.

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
artifact and the Weave baseline, the candidate's own single-row inference p95 stays
under 50 ms, and measured p95 route latency stays under 50 ms;
`--apply` is required before `NURI_ARTIFACT_VERSION` changes anywhere.

## Real-work labelling

`collect_labels.py` turns work the router already did into labelled rows under
`/opt/nuri-router/training/labelled`. The daily auto-improve loop runs it as the
`label` step before `retrain`, so a new run artefact becomes training signal
without a human. Run it by hand with:

```sh
python3 sidecars/nuri-scorer/training/collect_labels.py --root /opt/nuri-router --dry-run
python3 sidecars/nuri-scorer/training/collect_labels.py --root /opt/nuri-router
```

The two collectors:

- `real_work` reads every run root under `/opt/nuri-router/runs/` (plus
  `/tmp/swarm14` when present) for `*outcomes*.jsonl` rows and
  `results/**/*.result.json` files, resolves the prompt from the row, a sibling
  `<task>.prompt.txt`, or `prompts/t<task>.txt`, and writes one row per
  `(prompt, model, outcome)`. Difficulty is a property of the prompt:
  `difficulty_center` from `config/nuri-models.yaml` places each model in a
  ladder band (`fast` < 0.25, `mid` < 0.50, `balanced` < 0.70, `strong`), then
  the documented table maps the weakest band that passed, and whether a cheaper
  band failed, onto difficulty: 0.15, 0.30/0.45, 0.45/0.60, 0.60/0.75, or 0.95
  when nothing passed. A prompt whose models are absent from the pool config is
  kept at 0.50 when it passed and 0.80 when it failed. The mapping is monotonic:
  a stronger weakest passer is harder, and a cheaper failure is harder.
- `production_judged` runs weekly, samples 200 recent turns from the router
  Postgres, and writes the median difficulty of three open-model judges
  (Kimi K3.1, MiniMax M4, DeepSeek V4.1 Flash). It reads prompt text only when
  the installation's content capture mode is `full`; otherwise it writes
  nothing and records "content capture is off" in the report. Even with capture
  on, the known `embed_input` labels and short values are rejected rather than
  mistaken for prompt text.

Every judge is scored independently: one failed call is recorded as a judge
failure and never discards the scores the other judges already returned. A
prompt is labelled only when at least `--min-valid-judges` judges returned a
valid score (default 3, mirroring the three-judge default in
`bench/nuri/eval_model.py`); `--min-valid-judges 2` is the smallest accepted
panel. Below that minimum the prompt stays ungraded: no difficulty label is
invented, no row is written and nothing is embedded for it, so incomplete
evidence never enters the training set. A judge whose answer did not come from
the requested model is a failure too: the collector compares the router's
`x-router-model` response header with the judge it asked for, and a missing or
different served model is recorded as `unverified` or `substituted`. Only an
answer that finished with `finish_reason: stop` and parses as one complete JSON
object counts: a judge cut off by `max_tokens` or a content filter is a failed
judge (`invalid`), never a label read from the numeric prefix of its truncated
output.

A judge whose provider/model is unavailable is skipped for the rest of the run
instead of being called (and timing out) once per prompt. The skip applies to
the errors issue #87 treats as unavailability — a missing or refused credential
(HTTP 401/402/403), a provider/gateway that is down (HTTP 502/503/504) or a
network failure (connection refused, DNS, timeout). A single bad answer is not
unavailability: a judge that returns an invalid score stays in the panel and
can recover on the next prompt. Skipping never fabricates a score; the quorum
above still decides whether a prompt is labelled, so with the default
minimum of 3 a lone unavailable judge still leaves the turns ungraded, and
`--min-valid-judges 2` is the explicit operator choice to tolerate one
unavailable judge. The skipped judges are named in the run summary
(`unavailable_judges` in the JSON results and `unavailable judges skipped: ...`
in the `note` column), so an operator can tell a provider outage apart from a
bad answer without reading any provider error text.

`--judge-models` must name three distinct concrete models. A name repeated after
case and whitespace normalization, or a routing alias such as `auto` or
`402-router/auto`, is rejected at the command line and again inside the
collector, and a router that echoes an alias in `x-router-model` cannot verify
which model judged: the same judge cannot be counted twice toward the median,
and a panel from which the router picks the model is never accepted.

Each run reports aggregate coverage only — sampled turns, graded turns, missing
grades, substitutions and judge-failure counts per fixed category (`request`,
`invalid`, `substituted`, `unverified`), plus the list of judges skipped as
unavailable this run, in the `note` column of `reports/labels-YYYY-MM-DD.md` and
in the JSON summary's `results` (`unavailable_judges`). No prompt text,
credential or provider error body is ever written there.

Identify a skipped batch by that note: a line such as `0/12 turns judged,
missing grades: 12, ...; checkpoint held for retry` means the turns were sampled
but not labelled. While any prompt is missing a grade the weekly checkpoint
(`state/labels.json`) is not advanced, so the next scheduled run re-samples the
same window and retries exactly the ungraded prompts; already-written rows are
never judged or embedded twice. The checkpoint is replaced atomically (written
to a temporary file in the same directory, then moved over the old one), so an
interrupted run leaves the previous checkpoint intact. Resume safely by
re-running the same command once the judges answer again, or with
`--force-production` to re-sample immediately; nothing has to be deleted or
repaired by hand.

Rows are idempotent and append-only. Every row carries `row_id`, a SHA-256 of
`(source, prompt, model, outcome)` (production rows also include the request
ID); a digest already in any labelled file is never written twice, and a rerun
that finds nothing new leaves the files byte-identical. Each row also carries
the 512d embedding and Stage 1 features, so retraining needs no further
preparation. Embeddings come from a one-shot container of the serving embedder
image, never from the serving container itself; if embedding fails the
collector writes nothing.

Each run appends per-source counts to `reports/labels-YYYY-MM-DD.md`.

Rows whose label is still waiting for a judge are noise, not signal: the same
prompt can appear twice with two different difficulties, and a neutral
placeholder at 0.50 pulls the model towards the middle. `training/row_filter.py`
skips such a row at read time, in the auto-improve plan and in the trainer, so a
pending row is never deleted and never trains. A pending file that has to leave
the `labelled/` glob is moved to `training/labelled-archive/`, never removed;
once its rows carry a judged label it can be moved back and trains on its own.

## Telemetry training export

`export_training_data.py` turns an offline analytics export of
`model_router_request_telemetry` rows (JSONL, telemetry column names) into two
deterministic JSONL files: per-call training rows and one aggregate row per
session.

```sh
python3 sidecars/nuri-scorer/training/export_training_data.py \
  --input /tmp/nuri/telemetry-export.jsonl \
  --output /tmp/nuri/calls.jsonl \
  --sessions-output /tmp/nuri/sessions.jsonl \
  --max-age-days 30 --summary /tmp/nuri/export-summary.json
```

Call rows carry hashed session identity (a salted SHA-256 of the
`session_id` together with its `installation_id`, so one client session ID
reused on two installations stays two sessions; neither raw ID is written),
turn index, tool/media presence, context tokens, predicted
difficulty and domain, requested/initial/served models, provider, fallback and
retry counts, `finish_reason`, latency, tokens, cost, HTTP status, and outcome
proxies (empty, truncated, error-in-200, spiral and correction signals). They
also carry the Stage 1 metadata fields (`estimated_input_tokens`, `has_tools`,
`turn_index`, `has_images`, `previous_served_model`, `consecutive_tool_errors`),
so `stage1.extract_stage1` reads them directly. The trainers need one more
step: `train_xgboost.py` requires a real 512-dimensional `embedding` on every
row and raises otherwise, and the export never emits one (it writes no request
text by default). Embed exported rows with the serving embedder image, as for
the other training rows, before passing them to a trainer. Rows with no
judged `difficulty` are marked `unlabelled_needs_judge` and skipped by
`row_filter` until a label exists.

The export is allowlist-only: prompt/response text and any other request body
is never copied unless `--include-captured-content` is passed **and** the row
itself opted in (`content_capture: true` or `capture_mode: "full"`), and even
then the text is scrubbed and dropped if it still looks credential-shaped.
`model_router_request_telemetry` has the `capture_mode` column but no text
columns, so this option emits nothing for a plain telemetry export: it requires
input rows that already carry `prompt_text` and `response_text` (joined from
wherever captured content is stored) alongside the telemetry columns, and it
copies those fields only on rows opted in as above. Raw API keys, bearer
tokens, `rk_*`/`ra_*`/`rs_*`/`sk-*` secrets, credential prefixes/suffixes,
request, session and installation IDs are never written. `--max-age-days`
bounds retention (applied before any row is built or counted), and the export
fails closed on consent: only rows carrying an
explicit `training_allowed: true` are exported, while `false`, `NULL` (legacy
rows written before the column existed), a missing key and any non-boolean
value are all dropped. The printed
summary JSON (also written by `--summary`) reports exported row and session
counts, dropped (`dropped_not_allowed`, malformed, expired) rows,
dropped/redacted content fields, and empty/truncated/error-in-200/
fallback rates without any content.

## Operator session corpus

`harvest_sessions.py` runs on the operator's machine, not the server. It opens
the local AI coding session stores read-only, scrubs secrets and writes one
scrubbed row per session to `/tmp/nuri-sessions/corpus.jsonl` plus an
inventory. Nothing is uploaded by the script; the operator copies the parts to
`/opt/nuri-router/training/pi-sessions/` on the server.

`pi_corpus.py` runs nightly from `deploy/nuri/auto-improve.sh`. It turns every
uploaded session into one training row whose outcome comes from the proxy in
`session_labels.py`, embeds the prompt once through a one-shot embedder
container and appends the row to `training/pi-rows.jsonl`. A `row_id` already
present is never embedded or written again, so the file only grows and a later
retrain runs XGBoost only. `--budget-seconds` bounds a cold start.

`session_labels.py` labels operator-owned sessions conservatively: any tool-error
loop, correction, complaint, abandonment, upstream error, refusal or
post-failure model switch makes a session bad. The `router_session` source
joins the operator's turns to a content-capture directory (`--capture-dir`);
without one it reads only the Pi files under `--pi-root`. A weekly sample is
scored by three open-model judges and the median is stored on the row.

The weekly judge skips an unavailable judge for the rest of the run, using the
same classification as `collect_labels.py` (issue #87): a missing or refused
credential (HTTP 401/402/403), a provider/gateway that is down (HTTP
502/503/504) or a network failure. A malformed score is not unavailability —
that judge stays in the panel and can recover on the next session. Skipping
never fabricates a score: `--judge-models` must name three distinct concrete
models (routing aliases are rejected), and a session is labelled only when at
least `--min-valid-judges` judges returned a valid score (default 3; 2 is the
explicit operator choice to tolerate one unavailable judge). Below the quorum
the session keeps its conservative outcome-proxy difficulty and no
`judge_quality` is written. The judges skipped as unavailable are recorded as
sorted model IDs in `unavailable_judges` in `state/session-labels.json` and in
the run's JSON summary — never a credential, prompt or provider error body.
The skip is per run only; the next weekly run re-probes every judge.

The loop's training inputs live under `/opt/nuri-router/training`:
`corpus.jsonl` (base corpus, empty until the original LLMRouterBench extract is
restored), `holdout.jsonl` (the frozen 300-prompt holdout with serving-shape
features and embeddings), and `baseline-metrics.json` (the v0.1.0 bootstrap
artifact's holdout MAE). `holdout.jsonl` must never contain a row that appears
in a labelled file, or the promotion gate stops measuring generalization.
