Created: 2026-12-30
Last edited: 2026-12-30

# Field note: a declared tool schema re-labels the task and leaves difficulty alone

Observations dated 2026-12-30. Scope is the router's offline scorer replay on
the frozen 300-prompt holdout, one independent 40-case diagnostic set, the
402-v0.3.43 incremental measurement run and the lifecycle sampler. Nothing was
deployed and no classifier change is live.

## Summary

In a controlled five-candidate replay with the same prior selection history per
prompt, telling the scorer that tools are available on every prompt classified
300 of 300 prompts as tools tasks. That changed 275 domain labels and 209 of the
winning model choices. It changed zero difficulty labels. Coding clients always
send a tool schema, so the domain label is where tool declaration leaks into
routing today, and difficulty is unaffected by it.

## What we observed

| Replay (five candidates, same history per prompt) | Prompts labelled tools | Domain labels changed | Winners changed | Difficulty labels changed |
| --- | ---: | ---: | ---: | ---: |
| Baseline (tools only where tool activity is observed) | 25 / 300 | 0 | 0 | 0 |
| Tools declared available on every prompt | 300 / 300 | 275 | 209 | 0 |

Difficulty comes from the prompt label and the request shape, and a declared
schema does not touch it. The domain does move because the baseline classifier
returns tools as soon as the request declares a nonempty tool schema, before any
text is examined. The audit in [DOMAIN_AUDIT.md](../../bench/nuri/DOMAIN_AUDIT.md)
records the mechanism and the rubric: tools means observed tool activity (a
call, a result or an error history), and a declared schema is an eligibility
signal.

Two smaller checks agree on direction and disagree on size:

| Check | Baseline | Frozen candidate | Kept |
| --- | ---: | ---: | --- |
| Eight synthetic negative controls (schema-only SQL, general, reasoning, quick edit, no-tools coding, tool-error history, assistant tool call) | 4 / 8 | 8 / 8 | offline |
| 40 independent diagnostic cases, 10 per category | 19 correct | 21 correct | offline |
| Same 40 cases, tool intent recall | 10 / 10 | 5 / 10 | offline |

The candidate fixes schema-only mislabels and loses half of the tool-intent
cases, so it stays frozen in `bench/nuri/domain_candidate.py` and unwired
([#446](https://github.com/eminogrande/router/pull/446)).

## Difficulty: what the incremental run can support

The 402-v0.3.43 incremental calibration measured 16 models with 12 prompts
each, 192 planned rows, of which 111 were fully graded. Every model's sample
planned six easy and six hard prompts and no mid-band prompt. A verified
difficulty centre needs at least two graded prompts in each of the three bands,
so [#455](https://github.com/eminogrande/router/pull/455) withholds the centre
for every one of those models and keeps the provisional fallback. That is the
correct outcome for that sample, and those rows should never be re-used as
centre evidence.

The stock lifecycle sampler has the same gap in a different shape. At its
default `--limit 12` it plans 8 easy, 0 mid and 4 hard prompts and no tools
prompt on the holdout. [#460](https://github.com/eminogrande/router/pull/460)
proposes a `--sample coverage` mode that plans 4 easy, 2 mid and 6 hard across
3 prompts per domain, with the band minimums planned first. Its offline proof
grades the balanced sample as `incomplete-bands` and the coverage sample as
verified, using synthetic grades over the real labels. It is a proposal and is
not deployed.

## Which release did what

- 402-v0.3.43: live incremental calibration. The pool went from 23 to 26
  profiles and six profiles were refreshed from complete general and coding
  samples.
- 402-v0.3.44: chat fallback and subscription routing, including both CodeFast
  Unlimited endpoints for the 1214 build.
- 402-v0.3.45: upstream fixes and the offline domain audit. No classifier
  candidate was activated.

## Limitations

- The 275 and 209 figures come from one offline replay with the current
  classifier. A different classifier would produce different counts.
- The 40-case diagnostic set is small and its confidence interval for the change
  crosses zero. It rules out no harm and proves no gain.
- Domain labels and difficulty bands say nothing about answer quality.
- The incremental run's rows are incomplete by design of its sampler. The
  graded 111 are usable for domain means, not for difficulty centres.

## Decision

- Treat a declared tool schema as eligibility, never as domain evidence. The
  baseline classifier's early return on `has_tools` is the known source of the
  300/300 result and stays owned by the domain work, not by routing.
- Keep the frozen candidate offline until an independent set shows no tool-intent
  loss.
- Accept the withheld difficulty centres from the incremental run. Do not backfill
  them.
- Support the coverage sampler in #460 as the next measurement step.

## Reproduce offline

```sh
# domain audit unit tests and negative controls (need xgboost, httpx, numpy)
sidecars/nuri-scorer/.venv/bin/python -m unittest bench.nuri.tests.test_domain_audit -v
sidecars/nuri-scorer/.venv/bin/python bench/nuri/domain_audit.py controls

# selection replay with tools forced available (same scorer environment)
sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --json \
  > /tmp/selection_audit.json

# difficulty centre withholding and the coverage sampler (standard library, Go on PATH)
PATH=$HOME/sdk/go/bin:$PATH python3 -m unittest scripts.test_nuri_model_lifecycle
cd bench/nuri && python3 -m unittest tests.test_eval_model
```

On 2026-12-30 the 106 lifecycle tests and the 12 `eval_model` tests passed.
Without the scorer environment 7 of the 12 domain-audit tests error on import,
so run them from a venv that has the sidecar requirements. The controls command
prints the 4/8 and 8/8 rows. The selection audit prints the baseline wins
table. The tools-forced replay is not committed as a flag, so its 275 and 209
counts are the recorded run of that day.
