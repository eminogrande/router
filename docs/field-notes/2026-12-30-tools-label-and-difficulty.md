Created: 2026-12-30
Last edited: 2026-12-30

# Field note: a declared tool schema re-labels the task and leaves difficulty alone

Observations dated 2026-12-30. Scope is a controlled offline replay of the task
classifier on the frozen 300-prompt holdout, one independent 40-case
diagnostic set, the 402-v0.3.43 incremental measurement run and the lifecycle
sampler. Nothing was deployed and no classifier change is live.

## Summary

In a controlled feature-only replay with no embeddings and the same prior
selection history per prompt, marking tools available on every prompt classified
300 of 300 prompts as tools tasks. That changed 275 domain labels and 209 model
choices, and zero difficulty estimates. Some clients include tool schemas and
some do not. Where a schema is declared, the domain label is where it reaches
routing, and difficulty is unaffected.

## What we observed

This replay is a separate controlled experiment, not a run of
`selection_audit.py`.

| Replay (same prior history per prompt) | Prompts classified tools | Domain labels changed | Model choices changed | Difficulty estimates changed |
| --- | ---: | ---: | ---: | ---: |
| Baseline (tools only where tool activity is observed) | 25 / 300 | 0 | 0 | 0 |
| Tools declared available on every prompt | 300 / 300 | 275 | 209 | 0 |

The baseline classifier returns tools as soon as a request declares a nonempty
tool schema, before any text is examined. Difficulty is estimated separately
from the prompt label and the request shape, so the schema does not move it. The
audit in [DOMAIN_AUDIT.md](../../bench/nuri/DOMAIN_AUDIT.md) records the
mechanism and the rubric. Under the rubric, tools means observed tool activity
(a call, a result or an error history), and a declared schema is only an
eligibility signal. Some coding clients include tool schemas in ordinary
requests, and some do not.

Two smaller checks agree on direction and disagree on size:

| Check | Baseline | Frozen candidate |
| --- | ---: | ---: |
| Eight synthetic negative controls | 4 / 8 | 8 / 8 |
| 40 independent diagnostic cases, 10 per category | 19 correct | 21 correct |
| Same 40 cases, tool intent recall | 10 / 10 | 5 / 10 |

The eight controls are schema-only SQL, general, reasoning and quick-edit
requests, a no-tools coding request, actual tool-error history, an assistant
tool call and a mixed tool-activity SQL request. The candidate fixes the
schema-only mislabels and loses half of the tool-intent cases, so it stays
frozen in `bench/nuri/domain_candidate.py` and unwired
([#446](https://github.com/eminogrande/router/pull/446)).

## Difficulty: what the incremental run can support

The 402-v0.3.43 incremental calibration ran 16 models with 12 prompts each, six
easy and six hard, for 192 planned rows and 111 fully graded rows. Only 51 rows
in 17 complete general and coding groups on ordinary routes were used. They
produced 3 added and 6 refreshed provisional profiles, and seven refusal-only
profiles stayed unchanged.

The [#455](https://github.com/eminogrande/router/pull/455) retrospective
advisory run withheld all 16 difficulty centres, and the existing pool values
were retained. A verified centre needs at least two graded prompts in each
band, and that sample had no mid band rows at all.

The stock lifecycle sampler has a similar gap in a different shape. At its
default `--limit 12` it plans 8 easy, 0 mid and 4 hard prompts and no tools
prompt on the holdout. [#460](https://github.com/eminogrande/router/pull/460),
at its initial revision `6f455ad50` with work ongoing, proposes a
`--sample coverage` mode that plans 4 easy, 2 mid and 6 hard across 3 prompts
per domain. Its offline proof grades the balanced sample as `incomplete-bands`
and the coverage sample as verified, using synthetic grades over the real
labels. It is a proposal and is not deployed.

## Which release did what

- 402-v0.3.43: live incremental calibration. The pool went from 23 to 26
  profiles and six profiles were refreshed.
- 402-v0.3.44: subscription bindings and chat fallback, including both CodeFast
  Unlimited endpoints for build 1214.
- 402-v0.3.45: upstream fixes, the offline task pilot and the offline domain
  audit. The classifier is unchanged.

## Limitations

- The 275 and 209 figures come from one controlled offline replay with the
  current classifier and synthetic requests. A different classifier or request
  shape gives different counts.
- The 40-case diagnostic set is small, and its confidence interval for the
  change crosses zero. It rules out no harm and proves no gain.
- Domain labels and difficulty bands say nothing about answer quality.
- The incremental run's rows are incomplete by the design of its sampler. Its
  graded rows support provisional domain estimates only, not difficulty
  centres.

## Decision

- Treat a declared tool schema as eligibility, never as domain evidence. The
  early return on a nonempty tool schema is a known source of the 300/300
  result and belongs to the classifier work, not to routing.
- Keep the frozen candidate offline until an independent set shows no
  tool-intent loss.
- Keep the existing pool difficulty centres. Do not backfill the withheld ones
  from this run.
- Support the coverage sampler in #460 as the next measurement step.

## Reproduce offline

```sh
# scorer environment: httpx, numpy, xgboost and pyyaml are required
sidecars/nuri-scorer/.venv/bin/python -m unittest bench.nuri.tests.test_domain_audit
sidecars/nuri-scorer/.venv/bin/python bench/nuri/domain_audit.py controls

# difficulty centre withholding and the stock sampler (standard library)
PATH=$HOME/sdk/go/bin:$PATH python3 -m unittest scripts.test_nuri_model_lifecycle
cd bench/nuri && python3 -m unittest tests.test_eval_model
```

Checked on 2026-12-30 against `origin/paymentrequired`. The `controls` command
exited 0 and printed all eight cases with their baseline and candidate labels:
4 of 8 pass for the baseline and 8 of 8 for the candidate. The counts also
appear in the `negative_controls` block of the compare report. The domain-audit
tests passed with the scorer environment. The lifecycle and `eval_model` tests
passed. All runs are offline and use no credentials.
