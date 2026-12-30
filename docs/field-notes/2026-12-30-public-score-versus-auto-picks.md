Created: 2026-12-30
Last edited: 2026-12-30

# Field note: a high public coding score can produce zero coding picks

Observations dated 2026-12-30. Scope is one public leaderboard page, one direct
check run and the router's offline selection replay on the 402-v0.3.45 scorer.
Nothing was deployed and no live route changed.

## Summary

The newest DeepSeek V4.1 Flash build (1214) held the highest coding score on the
public BenchLM coding page, passed all eight short direct code checks, and was
picked for coding zero times in 100 offline coding choices. The three numbers
answer three different questions. The replay explains the zero. The 1214 build
had no scoring profile of its own, so every domain took the 0.620 default, and
the sequential replay gave it all 24 of its wins on reasoning prompts.

## What we observed

Each tuple is (BenchLM coding score out of 100, direct checks passed out of
eight, offline coding picks out of 100). The 100 coding picks are the 94
holdout coding prompts plus the 6 coding Go tasks in the baseline replay.

| Model (build) | BenchLM coding | Direct checks | Offline coding picks |
| --- | ---: | ---: | ---: |
| DeepSeek V4.1 Flash (1214) | 86.2 (estimated) | 8 | 0 |
| DeepSeek V4.1 Flash (1017) | 78.7 | 7 | 22 |
| Kimi K3.1 Pro | 74.6 | 6 (one 429) | 0 |
| Qwen4 Max | 74.5 | 7 | 16 |
| GLM-5.4 | 67.8 | 7 | 62 |

The other 208 picks went to general, tools and reasoning prompts. The 1214
build took 24 reasoning picks and nothing else. GLM-5.4 took 62 coding and 3
general. Qwen4 Max took 16 coding and 31 general. Kimi K3.1 Pro took 67 general
and 27 tools. The 1017 build took 22 coding and 56 general.

## How each number was measured

- **Public score.** Read from [benchlm.ai/coding](https://benchlm.ai/coding) on
  2026-12-30. The source marks the 1214 entry as an estimate. The offline
  report tool ranks an entry only when its harness, reasoning effort and budget
  are known, so an estimate without settings stays listed and unranked.
- **Direct checks.** Eight short code-trace tasks with exact-array answers,
  sent directly to each model on its CodeFast Unlimited endpoint. CodeFast
  reported the same generic Flash model name for both DeepSeek builds, so the
  served build is unverified for both. A separate synthetic check of the 1214
  build passed 8/8. Seven cases returned HTTP 200 for every model and form the
  common comparison set. Eight cases cannot separate models a few points apart,
  so no pairwise comparison here is statistically decisive.
- **Offline picks.** `bench/nuri/selection_audit.py` replayed the five
  candidates on the 402-v0.3.45 scorer over the frozen 300-prompt holdout and
  the 8 Go tasks, with a sequential selection history (a win repeats on the next
  similar prompt), no session pins and no embeddings. Baseline wins per domain
  are in [SELECTION_AUDIT.md](../../bench/nuri/SELECTION_AUDIT.md).

## Why the zero

The replay reads one scoring profile per catalog revision. The 1017 build has a
profile with coding 0.997, reasoning 0.388, tools 0.792 and general 0.985. The
1214 build became its own catalog entry in 402-v0.3.44 and has no profile yet,
so every domain took the 0.620 default the scorer uses for an unknown or new
endpoint. A flat 0.620 never wins a coding prompt when four other candidates
score between 0.87 and 0.997 there. It does win the 24 reasoning prompts,
because every other candidate scores between 0.33 and 0.485 on reasoning. The
audit's in-memory sensitivity check shows the size of the lever. Substituting
coding 1.0 for the 1214 build, in memory only, changes 126 winners and gives it
24 coding picks while it keeps the 24 reasoning picks.

## What this does and does not say

- It does not say the 1214 build is worse at coding than the 1017 build. The
  public page and the direct checks point the other way.
- It says the router's choice depends on locally measured profiles, and a new
  build without one is ranked by a default. That is deliberate. An unmeasured
  build should not displace measured ones on the strength of a public number
  whose harness and build identity are unknown.
- The public-score fixtures committed in the repository are synthetic and
  exercise the matching and ranking rules only ([#449](https://github.com/eminogrande/router/pull/449),
  [#451](https://github.com/eminogrande/router/pull/451)).

## Limitations

- Build identity for both DeepSeek builds is unverified because the endpoint
  returned a generic model name.
- Eight direct checks, one 429 and no repeat runs. The direct check script and
  its outputs are not committed.
- The BenchLM entry for the 1214 build is an estimate.
- The replay is offline. It has no live traffic, no latency, and the frozen
  pool stores no grade counts or measurement timestamps, so freshness is
  unknown.
- Sequential history amplifies small score gaps. A different prompt order would
  move the counts.

## Decision

- Keep the 0.620 default for unprofiled builds. Do not derive a profile from a
  public score.
- Measure the 1214 build locally. The audit's incremental evaluation queue
    already lists all four of its domains as `measure_domain_skill`. Until that
    runs the build stays eligible, listed and unpicked for coding.
- The rank-based starting prior in the public-scores report stays a proposal
    with `adopt: false`.
- This note makes no ranking claim about any model.

## Reproduce offline

```sh
# public scores versus local evidence (standard library only, synthetic fixtures)
F=bench/nuri/leaderboards/fixtures
python3 bench/nuri/public_scores.py report \
  --catalog bench/nuri/leaderboards/catalog_frozen.json \
  --local-evidence $F/local_evidence_fixture.json \
  --out /tmp/ps-field-note --as-of 2026-12-30 \
  --snapshot $F/benchlm_coding_2026-12-28.json
python3 -m unittest bench.nuri.tests.test_public_scores

# selection audit (needs the scorer environment: xgboost, httpx, numpy)
sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --json \
  > /tmp/selection_audit.json
```

On 2026-12-30 the report command exited 0 and wrote `report.json`, `report.md`
and `priority.json`, and the 24 public-score tests passed. The selection audit
command regenerates the baseline wins table above. Both runs are offline and
use no credentials.
