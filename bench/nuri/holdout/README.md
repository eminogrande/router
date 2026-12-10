# Nuri golden holdout

`prompts.jsonl` is the canonical 300-prompt evaluation set for the Nuri Open-Model Auto Router. Every prompt is synthetic and authored for this repository; no production transcripts, private identifiers, or third-party datasets are embedded. The set is licensed under Apache-2.0 and its provenance is `synthetic-nuri-v1`.

## Construction

The set contains exactly 100 prompts at each expected difficulty tier:

| Tier | Categories | Count |
| --- | --- | ---: |
| Low | Simple Q&A, quick edits, formatting, short explanations | 100 |
| Medium | Bug fixes, API wiring, SQL queries, test writing, multi-step refactors | 100 |
| High | Distributed-systems design, concurrency debugging, security audits, tool sessions | 100 |

Each JSONL record has a stable `id`, a `category`, an `expected_tier`, a model-agnostic `target_difficulty` in `[0,1]`, tool and consecutive-error signals, a user `turn_index`, and an Anthropic-style `messages` array. Difficulty values are author-assigned evaluation labels, not measurements from the live models.

The 25 high-difficulty tool sessions contain bounded multi-turn conversations with explicit synthetic `is_error=true` traces. Twenty end after two consecutive tool errors and five end after three. They exercise diagnosis, escalation, recovery, verification, and rollback rather than rewarding blind retries.

`manifest.json` binds the exact bytes of `prompts.jsonl` using SHA-256 and records its count, provenance, license, tier counts, and frozen status.

## Freeze and evaluation rules

1. Treat IDs, prompt text, message history, labels, ordering, and the trailing newline as frozen bytes. A change to any of them requires a new holdout version and provenance; never silently revise `synthetic-nuri-v1`.
2. Verify the manifest before every replay. Both benchmark CLIs refuse to send requests when the hash or count differs.
3. Never send `expected_tier`, `target_difficulty`, or the manifest to a router or scorer. They are evaluation labels and must not influence routing.
4. Evaluate the candidate, current policy, and Weave baseline on the same 300 records under equivalent runner settings. Do not drop failed requests from latency or quality aggregates.
5. The holdout may be used for the explicitly approved live-pool calibration, but never for training the offline difficulty regressor or adding prompt-specific routing branches. Any new calibration batch must be versioned separately.
6. Promotion requires a strictly higher quality-cost score than both comparison policies and strict candidate p95 latency below 50 ms. Equality does not pass; missing or non-finite metrics fail closed.
7. Keep generated benchmark reports under `bench/nuri/out/`, which is ignored. Reports contain prompt IDs and decisions, not router keys.

Validate locally with either runner:

```sh
python3 -m unittest discover -s bench/nuri/tests -v
python3 -m pytest bench/nuri/tests -q
```
