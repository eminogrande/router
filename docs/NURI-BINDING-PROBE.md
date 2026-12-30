# Nuri per-binding probe evidence

Offline step 4 of the model refresh (#382): turn the #375 coverage report into a
per-binding probe plan, and verify observation records per binding. A listing
proves a model is advertised. This proves or disproves that a specific endpoint
served a specific wire model id, so a rescue fallback cannot make a broken
binding look healthy or contaminate benchmark labels.

It makes no network call, writes nothing but its two reports, and never edits
the pool, keys, serving defaults or rescue.

## Plan (dry run, default)

```sh
# plan over the committed fixture (works on a clean checkout)
python3 scripts/nuri_binding_probe.py \
  --coverage scripts/fixtures/nuri_binding_probe/coverage.json \
  --json-out /tmp/probe-plan.json --markdown-out /tmp/probe-plan.md
```

`--coverage` must come from `nuri_model_coverage.py --endpoint-names` (#403).
The tool refuses (exit `1`) a report that is not `complete: true` with
`problems: []`, one whose `offers` is not a list of rows, a bound offer without
a provider name (regenerate with `--endpoint-names`), one without the findings
hash, or one that leaves no probe target. One row per wire identity
`provider/upstream-id`.

**Scope is the top-level `offers` list.** `global_only.offers` are shared pool
entries outside the deployment scope: they never become probe targets and
never appear in `not_planned`.

```sh
# real discovery snapshot; the coverage script is #403 and is not merged yet
python3 scripts/nuri_model_coverage.py \
  --findings /tmp/findings.json --catalog /tmp/catalog.json \
  --endpoint-names --json-out /tmp/coverage.json
python3 scripts/nuri_binding_probe.py \
  --coverage /tmp/coverage.json --json-out /tmp/probe-plan.json
```
Every row is `result: "planned"`, `verified_served: null`, `dry_run: true`.
Offers without a binding (`unpriced`, `disabled`, `policy_skipped`,
`needs_review`) and confirmed drops are listed under `not_planned`. Folded ids
share one row: `payg:talios-2` and `talios-2` both plan `alpha_gateway/talios-2`.

A plan is never evidence: no row reports `served`, `unavailable` or success,
and the #414 checklist's `probe` step cannot pass on it.

## Evidence verification

Pass `--samples FILE` with records written by an authorized collector (none
exists yet; live probing is future work requiring explicit authorization,
credential isolation and call/time/cost limits). Offline record shape:

```json
{"samples": [{"binding": "alpha_gateway/talios-2",
              "snapshot_sha256": "203bd80f1ad86a9f77ca729137fa87c35d2a2375306db44bcb513f0e7a4f91aa",
              "generated_at": "2026-06-02T11:00:00Z", "http": 200, "latency_ms": 321,
              "served": {"provider": "alpha_gateway", "model": "talios-2"},
              "empty": false, "error_class": null}]}
```

`binding` and `served.{provider,model}` are the exact endpoint and wire model
id; `snapshot_sha256` is `inputs.findings_sha256` from the coverage report.
The file must be an object with a `samples` list and no `dry_run`/`skipped`
flag; a flagged envelope is refused (exit `1`). Only fixed vocabulary
reaches a report: `served.{provider,model}` count only as nonempty strings,
timestamps are kept only when they parse (otherwise `null`) and no other
record field is ever copied. A record whose `binding` is missing, blank or not
a string is reported under `problems` as `unusable_record` with
`binding: null`, never echoed, and the rest of the report still verifies.

Output JSON is `nuri-binding-evidence-v1` and matches the #414 `probe` step
contract: `bindings` rows carry `binding`, `generated_at`, `result`,
`verified_served`, plus trustworthy `requested`, `observed`, `latency_ms`,
`reason`, `offers`, `listing` (the snapshot outcomes for that binding) and
`samples`. Unknown free-text fields in a record are dropped; reasons are a
fixed vocabulary and no request or response content is kept.

A record without a binding, or naming a binding the coverage report does not
plan, is listed under `problems` and never counts as evidence. A record with a
binding but no integer http status, a `dry_run` or `skipped` flag, or a
non-empty `error_class` outside the vocabulary is `invalid_record`. When supplied, `latency_ms` must be a finite, non-negative number.

`verified_served` equals the requested binding string only when the same
provider served the same wire model id, or when the same provider returned a
different response id **and** a separate, operator-supplied attestation proves
exactly that pair (#420, #454):

```json
--attestations attestations.json
{"attestations": [{"verified": true, "provider": "beta_forge", "requested_model": "glorp-3",
                   "observed_model": "glorp-3-0614", "build_id": "glorp-3-0614", "settings_sha256": "…64 lowercase hex…"}]}
```

**Provenance.** The proof is a *separate* input from the collector's samples
file, so it is not part of the untrusted record. A claim written inside a
sample (`"attestation": {...}`) is never verification by itself: without
`--attestations` such a row stays `identity_mismatch`. Trust comes from the
operator supplying the file; this tool does not check where the proof came
from (#416).

The attestation is accepted only when every field is well formed and `verified`
is exactly `true`: `provider`, `requested_model` and `observed_model` equal the
record's requested and observed ids, `build_id` is a bounded safe token
(`[A-Za-z0-9._:-]{1,128}`) and `settings_sha256` is exactly 64 lowercase hex
characters. A malformed proof for that exact pair fails closed (no credit) and
is never echoed into a report. When the record itself attributes a
`build_id` or `settings_sha256` (in `served` or in its own claim), the proof
must agree with it; a disagreement is `identity_mismatch`.

Two or more trusted proofs for the same pair that disagree on build or digest
leave no winner: the row is `conflicting` with no `verified_served` and no
`alias_evidence`. Two latest same-time records that disagree on outcome,
observed identity or alias evidence are `conflicting` as well; the row clears
`alias_evidence`, `verified_served` and `observed`. An accepted alias reads `served` with reason `alias_served`, keeps
both raw ids in `requested` and `observed`, and exposes only `build_id` and
`settings_sha256` as `alias_evidence`. No suffix is stripped globally and no
model name is special-cased; a namespace prefix or a missing build suffix
alone is never reconciled. Everything else stays `null`:

| Result | Meaning |
| --- | --- |
| `served` | Same provider served the requested wire id; `verified_served` set |
| `unavailable` | A probe recorded HTTP 404 or 410, or an explicit unavailable error. A listing alone cannot establish this. |
| `timeout` | No response before the deadline (http 0 or `error_class: timeout`) |
| `capacity` | 429 or 5xx: overloaded or capacity, not model quality |
| `credential` | 401/403 and not entitlement: rejected credential |
| `entitlement` | 402, or 403 with `error_class: entitlement`: payment or entitlement |
| `incompatible_request` | 400/422 or another 4xx: request shape rejected |
| `empty_answer` | http 200 without an explicit `empty: false`, or with a recorded error |
| `fallback` | A known rescue answered: another provider, or the record's explicit `failover_used: true` flag (even within the same provider). Unverified for this binding |
| `identity_mismatch` | The same provider returned a different response id: an unproven namespace alias, an omitted build or a substitution. `requested` and `observed` keep both raw ids; no route or eligibility changes follow |
| `missing_attribution` | http 200 without a recorded serving identity: unknown |
| `conflicting` | Latest records share a timestamp and disagree on outcome, observed identity or alias evidence, or trusted attestations for one pair disagree; no winner is reported |
| `stale` | No readable timestamp, in the future, or older than `--max-age-hours` (default 24) |
| `wrong_snapshot` | Record names a different discovery snapshot |
| `invalid_record` | Malformed record, `dry_run`/`skipped` flag, or unknown `error_class` |
| `no_sample` | No record for this binding; the listing is context only |
| `planned` | Dry run only |

Per binding, the latest record decides and earlier records stay in
`samples.history` (last five), so an outage that recovered reads `served` and
a binding without a sample reads `no_sample` whatever its listing says.
Records naming a binding the coverage report does not plan are reported under
`problems`, never verified.

`complete` is true only when there are no problems and every planned binding
has `verified_served` equal to its binding string. An `unavailable`,
`no_sample`, `invalid_record` or any other row means not complete. Exit codes:
`0` plan written or every binding verified served, `2` evidence is not
complete (report still written), `1` input or usage error: a non-positive, NaN
or infinite `--max-age-hours`, an unparseable `--as-of` or `--generated-at`,
a malformed `--attestations` file, or any invalid argument (`--help` exits
`0`). Output paths must be distinct
from each other and from all inputs (coverage, samples, attestations), including through hard links; nothing
is written when that check fails. Every dynamic value in the Markdown summary
is kept inside its cell or list item (line breaks flattened, pipes escaped);
the JSON keeps the valid raw strings.

A record may carry `failover_used: true` to say the router rescued that turn.
It is a statement about a rescue, so the row is `fallback` (a known rescue,
not evidence for this binding) even when the rescue stayed inside the same
provider; no alias or direct identity credit is given. The flag must be a real
boolean: any other value makes the record `invalid_record`. An absent flag
changes nothing.

## Limitations and operator action

- This command runs offline. Issue [#416](https://github.com/eminogrande/router/issues/416) tracks collection of live samples with explicit operator authorization and call, time and spend limits.
- It verifies what an observation record says, not that the collector was honest
  or the router did not silently rescue. A future collector must pin the exact
  binding (not the pool model name) and record the upstream served identity.
- An alias needs the operator's `--attestations` file. The tool cannot tell a
  genuine attestation from a forged one; it only keeps the proof out of the
  collector's own record and fails closed when proofs, records or timestamps
  disagree (#416 tracks verifying the collector).
- An `identity_mismatch` is a report, not a route change: nothing here removes a
  route, strips a suffix or changes live eligibility. Reconciliation needs the
  provider-scoped build and settings attestation above; until a collector
  writes one, a mismatch stays a mismatch.
- A single `served` record is one sample, not a quality score or a stable
  binding; repeated samples and `samples.history` show the trend.
- Next operator action: run the plan on the current coverage, review
  `not_planned`, and add synthetic records for each binding to see which outcome
  each one maps to before authorizing any live probe.

## Tests

```sh
python3 -m unittest scripts/test_nuri_binding_probe.py
```

`AliasTests` hold the #420 regressions: a reversible namespace, an ambiguous
omitted build, an unrelated model, an actual rescue on another provider,
unknown attribution and a wrong-provider attestation. They also hold the
#454 regressions: an in-sample claim alone never verifies, a matching operator
attestation does, a malformed digest or build is rejected and not echoed,
duplicate and same-time conflicting proofs leave no winner, an explicit
`failover_used` is a known rescue, and `--attestations` is a separate fail-closed
input with output-path protection.

The coverage fixture `scripts/fixtures/nuri_binding_probe/coverage.json` is the
unmodified output of `scripts/nuri_model_coverage.py --endpoint-names` (#403,
run at `647c0b57a`) over its synthetic fixtures.
