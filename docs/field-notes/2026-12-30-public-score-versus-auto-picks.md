Created: 2026-12-30
Last edited: 2026-12-30

# Field note: a high public coding score can produce zero coding picks

Observations dated 2026-12-30. Scope is one public leaderboard page, one direct
check run and the router's offline five-candidate selection replay on the
402-v0.3.45 scorer. Nothing was deployed and no live route changed.

## Summary

On 2026-12-30 the DeepSeek V4.1 Flash build 1214 had the highest coding score
among the five candidates in this note. It was eighth on the public BenchLM
coding page and passed eight short direct checks. In the offline selection
replay it received zero picks on the 100 coding-classified prompts. The replay
reads a scoring profile per catalog binding. The CodeFast entry for build 1214
had none, so all four of its domains took the 0.620 default for a new endpoint,
and all 24 reasoning selects went to it. The count depends on the replay's
history rules, including anti-collapse, so it describes that replay only.

## What we observed

Each row is (BenchLM coding score out of 100, direct checks passed out of eight,
offline coding picks out of 100). The 100 coding prompts are the 94 classified
coding holdout prompts plus the 6 classified coding Go tasks.

| Model (build) | BenchLM coding | Direct checks | Offline coding picks |
| --- | ---: | ---: | ---: |
| DeepSeek V4.1 Flash (1214) | 86.2 (estimate) | 8, build unverified | 0 |
| DeepSeek V4.1 Flash (1017) | 78.7 | 7 | 22 |
| Kimi K3.1 Pro | 74.6 | 6 (one 429) | 0 |
| Qwen4 Max | 74.5 | 7 | 16 |
| GLM-5.4 | 67.8 | 7 | 62 |

The 1214 build was highest of these five only, not highest overall. The
BenchLM page ranked it eighth and marked the entry as an estimate backed by two
tests.

The other picks split by classified domain as follows. The 1214 build took 24
reasoning picks and nothing else. The 1017 build took 22 coding and 56 general.
Kimi K3.1 Pro took 67 general and 27 tools. Qwen4 Max took 16 coding and 31
general. GLM-5.4 took 62 coding and 3 general. That is 100 classified coding,
24 classified reasoning, 157 classified general and 27 classified tools across
the 300 holdout prompts and 8 Go tasks.

## How each number was measured

- **Public score.** Read from [benchlm.ai/coding](https://benchlm.ai/coding) on
  2026-12-30. The offline report tool ranks an entry only when its harness,
  reasoning effort and budget are known, so an estimate without those settings
  stays listed and unranked.
- **Direct checks.** Eight short code-trace tasks with exact-array answers,
  sent directly to each model on its CodeFast Unlimited endpoint. CodeFast
  returned the same generic Flash model name for both DeepSeek builds, so the
  build identity is unverified, including the 8/8 for the requested 1214. A
  separate catalog entry for build 1214 under the synthetic provider has its own
  pool profile (coding 0.9933, reasoning 0.3875, general 0.9925) and confirmed
  8/8 separately. Seven of the eight cases returned HTTP 200 for every model.
  Eight cases cannot separate models a few points apart, so no pairwise
  comparison here is decisive.
- **Offline picks.** `bench/nuri/selection_audit.py` replayed the five
  candidates, feature-only with no embeddings, over the frozen 300-prompt
  holdout and the 8 Go tasks. Each prompt starts from the same prior history,
  then selection history accumulates with anti-collapse enabled and no session
  pins. The committed values are in
  [SELECTION_AUDIT.md](../../bench/nuri/SELECTION_AUDIT.md).

## Why the zero

The replay reads one scoring profile per catalog binding. The CodeFast 1017
entry has coding 0.997, reasoning 0.388, tools 0.792 and general 0.985. The
CodeFast 1214 entry became its own catalog entry in 402-v0.3.44 and has no
profile of its own, so every domain took the 0.620 default the scorer uses for
an explicitly unknown or new endpoint. The synthetic provider entry for the
same build does have its own profile, as noted above, so the two bindings are
not treated alike.

An offline follow-up on the 402-v0.3.45 scorer substituted a hypothetical coding
value of 1.0 for the CodeFast 1214 entry in memory. In the sequential replay
that produced 24 coding picks and changed 88 general picks. With anti-collapse
disabled, both the baseline and the substituted arm gave the candidate zero
coding picks. The count therefore follows from the replay's history rules and
input values, not from the model alone. This is sensitivity, not a calibrated
score, and it writes nothing.

## What this does and does not say

- It makes no ranking claim about any model.
- It does not say build 1214 is worse at coding than build 1017. The public page
  and the direct checks point the other way.
- The zero describes one offline replay of the CodeFast binding under its
  default profile and the current history rules. It is not a permanent state.
  A local measurement that gives the binding its own profile can change the
  result.
- The public-score fixtures committed in the repository are synthetic. They
  exercise matching and ranking rules and are not public data
  ([#449](https://github.com/eminogrande/router/pull/449),
  [#451](https://github.com/eminogrande/router/pull/451)).

## Limitations

- Build identity on CodeFast is unverified because the endpoint returned a
  generic model name. The synthetic provider entry was confirmed separately.
- Eight direct checks, one 429 and no repeat runs. The direct check script and
  its outputs are not committed.
- The BenchLM entry is an estimate backed by two tests, and its harness, effort
  and budget are unknown to the offline tool.
- The replay is offline, with no live traffic and no latency. The frozen pool
  stores no grade counts or measurement timestamps, so freshness is unknown.
- Sequential history depends on anti-collapse and other inputs. A different
  prompt order or rule set moves the counts.

## Decision

- Keep the 0.620 default for an unprofiled binding. Do not derive a profile from
  a public score.
- Give the CodeFast 1214 binding its own profile through a local measurement.
  The audit's incremental evaluation queue already lists all four of its domains
  as `measure_domain_skill`.
- The rank-based starting prior in the public-scores report stays a proposal
  with `adopt: false`.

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

# selection audit (scorer environment: httpx, numpy, xgboost, pyyaml)
sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --json \
  > /tmp/selection_audit.json
```

Checked on 2026-12-30 against `origin/paymentrequired`. The report command
exited 0 and wrote `report.json`, `report.md` and `priority.json`. The
public-score tests passed. The selection audit command exited 0 and printed the
baseline picks per classified domain. Both runs are offline and use no
credentials. The 1.0 substitution and the anti-collapse comparison are an
offline follow-up run, not a flag in the checked-in script.
