# Public scores versus local evidence

`bench/nuri/public_scores.py` compares dated public task-score snapshots with the
router's frozen catalog, local skill estimates and Auto selection counts. It
answers "which models deserve a local test next?", never "which model wins". The
`report` command is offline and standard library only; `freeze` additionally reads
the scorer pool YAML. Neither writes skills, config or scores.

Everything under `fixtures/` is synthetic. The dates, sources, scores and model
names there exist to exercise the rules; none is real public data.

## Offline rerun

```sh
F=bench/nuri/leaderboards/fixtures
python3 bench/nuri/public_scores.py report \
  --catalog bench/nuri/leaderboards/catalog_frozen.json \
  --local-evidence $F/local_evidence_fixture.json \
  --out /tmp/ps --as-of 2026-12-30 \
  --snapshot $F/benchlm_coding_2026-12-28.json
```

Writes `report.json`, `report.md` and `priority.json` into `--out`. Pass
`--snapshot` once per source; formats are auto-detected (`nuri-public-scores-v1`
and the `vendor-report-v1` import). Exit `0` clean, `2` bad input, `3` when a
snapshot was unavailable (the report is still written and every eligible route
stays listed). Identical inputs give byte-identical outputs.

Tests: `python3 -m unittest bench.nuri.tests.test_public_scores`.

## Snapshot format

```json
{
  "schema_version": "nuri-public-scores-v1",
  "source": {"name": "benchlm", "url": "https://benchlm.ai/coding", "retrieved_at": "2026-12-28", "kind": "independent"},
  "task": {"domain": "coding", "benchmark": "BenchLM Coding", "components": ["swe-bench-verified"], "harness": "nuri-harness-v3"},
  "metric": {"name": "score", "direction": "higher", "scale": [0, 100]},
  "entries": [{"model_id": "...", "name": "...", "score": 71.2, "evidence": "independent", "revision": "...",
               "openness": "weights-available", "coverage": null, "citation": "...", "harness": "...",
               "reasoning_effort": "high", "budget": null, "reported_rank": null}]
}
```

`source.kind` and `entry.evidence` are `independent`, `estimate` or
`vendor_report`. Unknown fields are `null`, never omitted. Lower-is-better
metrics declare `direction: lower`; scores are normalized to 0..100 for
ranking, and ranks are competition ranks with ties by id.

## Rules the report enforces

- Identity uses the Go catalog's rewrite rules (`internal/router/catalog`,
  `TestDumpIdentityCandidates`); unknown builds, generic or ambiguous aliases,
  variant and date mismatches, a reported `revision` absent from the matched
  catalog id, and name-only matches are flagged. A flagged match never feeds a
  rank, percentile, pairwise statistic or prior proposal; it stays listed with
  its flags as a lead for a human.
- Public rank and percentile are computed within one snapshot (one source, date,
  domain, benchmark, metric and settings). Entries with an unreported harness,
  reasoning effort or budget get no rank. Stale, conflicting and invalid scores
  are excluded the same way.
- A build's `public_score` comes from its newest comparable source (then source
  name), never from `--snapshot` order. Other sources stay listed under `public`.
- Cross-source pairs count as comparable only when harness, reasoning effort
  and budget are all known and equal. Shared underlying benchmarks mark the
  pair as not independent; a snapshot that declares no components leaves
  independence unknown rather than independent.
- Public rank, local skill and its provenance, eligible count, fresh
  selections, sticky repeats and verified outcomes are separate columns.
  Pairwise Kendall tau-a (ties count in the denominator) is reported with its
  sample size; no column is derived from another.
- The priority list is ordered by tier then public rank. A rank-based starting
  prior is listed as an unvalidated proposal (`adopt: false`) and must be
  compared with current defaults on unseen tasks (#436) before adoption.
- A missing public score never hides an eligible route (`missing_public_score`).

## Refreshing the snapshot

1. Save the dated page or export under `bench/nuri/leaderboards/` as
   `<source>_<domain>_<date>.json` in the format above, recording the source
   URL and retrieval date. Keep the previous snapshot.
2. Refresh the catalog after a catalog change or release (#384). The freeze
   step reads the pool YAML, so it needs PyYAML (`pip install pyyaml`);
   `report` needs only the standard library:
   ```sh
   PATH=$HOME/sdk/go/bin:$PATH NURI_CATALOG_IDENTITY_DUMP=/tmp/ids.json \
     go test ./internal/router/catalog -run TestDumpIdentityCandidates
   python3 bench/nuri/public_scores.py freeze --catalog-dump /tmp/ids.json \
     --pool config/nuri-models.yaml --frozen-at $(date +%F) \
     --router-commit $(git rev-parse --short HEAD) \
     --out bench/nuri/leaderboards/catalog_frozen.json
   ```
3. Provide local evidence as a `nuri-local-evidence-v1` JSON file. Nothing in
   this repository exports it yet; it is assembled by hand from the router's
   replay counters, one entry per catalog id:

   ```json
   {"schema_version": "nuri-local-evidence-v1", "as_of": "2026-12-30", "provenance": "how this file was built",
    "models": {"<catalog id>": {"binding": {"model": "...", "provider": "..."},
                                "domains": {"<domain>": {"eligible": 0, "fresh_selections": 0, "sticky_repeats": 0,
                                                          "verified_outcomes": {"graded": 0, "mean_quality": null}}}}}}
   ```

   `verified_outcomes` comes from a graded offline holdout run
   (`bench/nuri/eval_model.py`); without it a numeric pool skill is reported as
   `provisional`. The fixture under `fixtures/` is synthetic and shows the shape.
4. Review `report.md`: flagged identities go to a human before any test; the
   priority list orders tests, it does not schedule them.

No live calls, credentials or inference run here; fixtures carry no secrets.
