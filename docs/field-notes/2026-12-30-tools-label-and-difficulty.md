Created: 2026-12-30
Last edited: 2026-12-30

# Field note: a declared tool schema re-labels the task in a replay and leaves difficulty estimates unchanged

Observations dated 2026-12-30. Scope is a controlled offline replay of the task
classifier on the frozen 300-prompt holdout, one independent 40-case
diagnostic set, the 402-v0.3.43 incremental measurement run and the lifecycle
sample plan. Nothing was deployed and no classifier change is live.

## Summary

In a controlled feature-only replay with no embeddings and the same prior
selection history per prompt, marking tools available on every prompt classified
300 of 300 prompts as tools tasks. That changed 275 domain labels and 209 model
choices, and zero difficulty estimates in this run. Some clients include tool
schemas and some do not. Where a schema is declared, the domain label is where
it reaches routing, and the difficulty estimate did not move.

## What we observed

This replay is a separate controlled experiment, not a run of
`selection_audit.py`.

| Replay (same prior history per prompt) | Prompts classified tools | Domain labels changed | Model choices changed | Difficulty estimates changed |
| --- | ---: | ---: | ---: | ---: |
| Original replay requests | 25 / 300 | 0 | 0 | 0 |
| Tools declared available on every prompt | 300 / 300 | 275 | 209 | 0 |

The baseline classifier returns tools as soon as a request declares a nonempty
tool schema, before any text is examined. The original requests carry that
schema where the record has tools or prior tool errors, which is what
`pref_ab.sidecar_request` produces. Difficulty is not read from the request
schema. No target labels are passed to the scorer. It uses separate
deterministic rules and a feature-only regressor without embeddings, and the
estimate did not change in this run. The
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

The stock balanced eval sample has a similar gap in a different shape. At its
`--limit 12` it plans 8 easy, 0 mid and 4 hard prompts and no tools prompt on
the holdout. The coverage mode from
[#460](https://github.com/eminogrande/router/pull/460) is merged into trunk
(`f3274c70e`, reviewed commit `731fc00a7`). Lifecycle measurements now pass
`--sample coverage`, while the eval CLI default stays `balanced`. A dry run of
the coverage mode on the frozen holdout reproduced the plan of 4 easy, 2 mid
and 6 hard prompts and 3 prompts per domain, with no shortfalls. No live
measurement ran for it and no difficulty centre is verified by this change.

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
- Lifecycle measurements now use the coverage sample from #460, and the eval
  CLI default stays `balanced`. The dry run confirms the plan only. A verified
  difficulty centre still needs graded rows in every band.

## Reproduce offline

```sh
# scorer environment: httpx, numpy, xgboost and pyyaml are required
sidecars/nuri-scorer/.venv/bin/python -m unittest bench.nuri.tests.test_domain_audit
sidecars/nuri-scorer/.venv/bin/python bench/nuri/domain_audit.py controls

# difficulty centre withholding and the stock sampler (standard library)
PATH=$HOME/sdk/go/bin:$PATH python3 -m unittest scripts.test_nuri_model_lifecycle
(cd bench/nuri && python3 -m unittest tests.test_eval_model)

# coverage sample plan on the frozen holdout, offline dry run
python3 bench/nuri/eval_model.py --model deepseek/deepseek-v4.1-flash \
  --sample coverage --limit 12 --dry-run --output /tmp/coverage-dry.json
```

Checked on 2026-12-30 against `origin/paymentrequired`. The `controls` command
exited 0 and printed all eight cases with their baseline and candidate labels:
4 of 8 pass for the baseline and 8 of 8 for the candidate. The counts also
appear in the `negative_controls` block of the compare report. The domain-audit
tests passed with the scorer environment. The lifecycle and `eval_model` tests
passed. The dry run planned 4 easy, 2 mid and 6 hard prompts and 3 per domain,
with an empty shortfall list. All runs are offline and use no credentials.
