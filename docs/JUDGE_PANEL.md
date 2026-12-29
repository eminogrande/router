# Reproducible judge panel for benchmark runs

`bench/nuri/judge_panel.py` selects, freezes and validates the three judges that
grade a benchmark run. It is standard-library only and offline: it reads a dated
evidence registry, never calls a provider, and contains no model or provider
name. Judge identities, versions, families and scores are data in the registry.

## Decision

Each run uses either:

| Shape | Judges | Review |
|---|---|---|
| `open-3` | three open judges from independent families | independent blind review always required before scores are used |
| `open-2-external-1` | two open judges from independent families plus one independently authorized external judge | review required when grades diverge or a substitution is flagged |

Quorum is always three graded answers. There is no implicit fourth endpoint: a
missing, substituted or conflicted judge leaves the panel incomplete and the
sample abstains. A judge never grades a candidate from its own family.

## Evidence registry

JSON with `schema_version` `nuri-judge-evidence-v1`, a `judges` list and an
optional `correlated_families` list of pairs. `bench/nuri/judges/evidence.example.json`
is a synthetic example; every id in it is fictitious. Each judge record has:

| Field | Meaning |
|---|---|
| `id`, `version`, `family` | identity. `family` groups models that share training lineage. |
| `external`, `authorized` | an external judge is proprietary and must carry `authorized: {by, on, scope}`. |
| `evidence` | `source`, `date` and `coding_score` from a dated external coding board. |
| `attribution` | `publisher`, `license`, `weights_open` and `verified` with `verified_on`. |
| `anchors` | accuracy (`accuracy`) and size (`count`) on a human-labeled anchor set (`set`, `date`). |
| `availability` | `verified_on` and `ok` from a live reachability check. |
| `reference_disagreement` | mean absolute difference from the fixed reference panel on the anchors. |

## Eligibility, ranking and omissions

A judge is eligible only when every rule passes. Each failed rule is a reason
published in the manifest's `omitted` list:

| Reason | Rule |
|---|---|
| `attribution-unverified` | attribution is not verified, or lacks publisher or license |
| `weights-not-open` | an open judge whose weights are not open |
| `external-unauthorized` | an external judge without an authorization record |
| `evidence-missing`, `evidence-stale` | dated external evidence missing or older than 180 days on the run date |
| `anchors-stale`, `anchor-accuracy-below-min`, `anchor-count-below-min` | anchors older than 180 days, accuracy below 0.8, or fewer than 20 anchors |
| `availability-unverified`, `availability-stale` | last availability check failed, is missing, or is older than 7 days |
| `family-conflict:<id>` | a higher-ranked judge from the same family group was selected |

Families listed in `correlated_families` form one group and only the
highest-ranked member of a group may sit on the panel.

Eligible judges are ranked by, in order: higher anchor accuracy, higher external
coding score, newer evidence date, lower reference disagreement, then `id`
ascending. Later keys only decide ties, so the order is deterministic and a new
release of a judge replaces the old one only through its evidence. The reserve
is the next open judge from a family group not on the panel.

## Frozen manifest

`select` writes `nuri-judge-manifest-v1`: the run date, shape, prompt version,
rubric version, reference panel id, the SHA-256 of the evidence registry, the
selected judges, the reserve, every omission with reasons, `complete` and the
manifest hash. `verify` recomputes the hash and rejects an unfrozen or edited
manifest, a duplicate judge, two judges from one family group, an incomplete
quorum, a missing external judge or a reserve that conflicts with the panel.

## Blinding and validation

Answers are presented as the blind pair `A` and `B`. `blind_order` derives the
label order from the prompt version and sample id, so it is stable for a sample
and varies across samples. Candidate names never reach a judge. `validate`
unblinds each judge's `scores` with that order and records the order used.

Each grade names the `judge` it was requested from and the model that actually
`served` it. A grade is dropped and flagged when the served identity differs
(`substitution:<id>`), the judge is not on the panel (`unexpected-judge`), the
judge graded twice (`duplicate-grade`) or a score is missing or outside `[0, 1]`
(`invalid-grade`). A panel judge with no accepted grade is an `outage:<id>`.

Statuses:

| Status | Meaning |
|---|---|
| `ok` | three accepted grades, spread at most 0.4, no flags |
| `review` | `open-3` shape, divergent grades (`divergent:<spread>`), or the reserve replaced a conflicted judge (`reserve-replaced:<ids>`); score is computed but must not be used before review |
| `abstain` | fewer than three accepted grades (`quorum-incomplete`) or the manifest failed verification (`panel-incomplete`); score is `null` |

A conflicted open judge is replaced by the reserve. A conflicted external judge
is not replaced: the sample abstains until an operator authorizes another
external judge. Raw grades are preserved in every result for regrading.

`summarize` records the prompt, rubric and panel (manifest hash) versions, the
reference panel id, mean pairwise judge agreement per domain, and the change
against the fixed reference panel: mean absolute score difference and the count
of samples that moved more than 0.1.

## Commands

```sh
python3 bench/nuri/judge_panel.py select --evidence <registry.json> --at 2026-01-11 --shape open-2-external-1 --out manifest.json
python3 bench/nuri/judge_panel.py verify --manifest manifest.json
python3 bench/nuri/judge_panel.py validate --manifest manifest.json --grades grades.jsonl
python3 -m unittest discover -s bench/nuri/tests -p 'test_judge_panel.py'
```

`select` exits 1 when the panel is incomplete. `validate` exits 1 when any
sample abstains. Grades are JSONL, one sample per line:

```json
{"sample_id": "nuri-001", "domain": "coding", "candidate_family": "family-zeta", "reference_score": 0.71,
 "grades": [{"judge": "<id>", "served": "<id>", "scores": {"A": 0.7, "B": 0.5}}]}
```

## Limitations and operator action

- The shipped registry is synthetic. Before a real run, an operator compiles a
  registry from dated external coding evidence, anchor accuracy, attribution and
  a fresh availability check, and records the authorization for the external
  judge. Nothing in this module fetches that evidence.
- Judge families and their correlation are declared by the operator; an
  undeclared shared lineage between two judges is not detected.
- This module does not call judges or change `bench/nuri/eval_model.py`. Wiring
  the runner to a frozen manifest is a separate change.
- Keep the registry and grades free of private identifiers; reports contain
  sample ids and scores only.
