# Issue 410: can a failed probe hide the last working route?

Tests and diagnostics, plus the fail-closed last-route guard (#410) in the probe
stage: before the nightly probe may disable an enabled model, it asks
`last_route_classes` in `deploy/nuri/auto-improve.sh` whether any other enabled
route confirms coverage of every class the failing model serves. A refused
disable keeps the model enabled and reports `kept_last_route`. No probe policy,
scoring, pool default, mount guard (`deploy/nuri/auto-improve.sh`
`running_config_mount`, owned by #373), rescue walk or funding rule changed.
This document records what the nightly probe does to the pool when a model
fails, and which of those effects can hide a route that would have answered.

## Reproduce

```sh
python3 -m unittest scripts.test_nuri_probe -v
GOMAXPROCS=2 go test -p 1 ./internal/proxy -run '^TestIssue379' -count=1
```

Both suites are offline. The Python suite extracts the probe stage and the
shared helper module verbatim from `deploy/nuri/auto-improve.sh`, runs them
under `bash` with a synthetic `curl` on `PATH`, and reads the pool and state
files the real stage would write. The synthetic router answers each probe from
a fixture of bindings, logs the requested model, every binding attempted in
order, the binding that served and the final status, and returns HTTP 200, 429,
503, 402, 404 or a connection error. No live curl, provider, credential,
release directory or production host is touched. Base revision: `9c25c82bb`
(trunk `paymentrequired`).

## Upstream comparison and reuse

The probe loop is fork-only; upstream has no nightly `auto-improve.sh`. The
harness reuses the chunk-extraction pattern of `scripts/test_nuri_auto_improve.py`
and keeps the existing 402 loop test unchanged. Binding names follow the
synthetic provider vocabulary of the #382 binding-probe fixture. The Go side of
the question (does the rescue walk still try every route) stays pinned by the
#379 tests above and by `internal/proxy/failover_integration_test.go`; nothing
here duplicates them.

## Mechanism, as read from source

1. Stage 1 of `auto-improve.sh` builds its probe list from `config/nuri-models.yaml`:
   every model with `enabled: true`, plus every model in `state/auto-improve.json`
   carrying `auto_disabled: true`. An `enabled: false` without `auto_disabled` is an
   operator decision and is never probed or re-enabled.
2. Each probe is one text completion against the router, with the router's own
   binding walk and one retry. The outcome is recorded per requested model:
   `fail_streak` or `pass_streak` in `state/auto-improve.json`. The streak is
   model-wide; it does not know which binding answered or refused.
3. After three consecutive failures the stage writes `enabled: false` for that
   model into the pool file and marks it `auto_disabled`. An auto-disabled model
   is re-enabled only after three consecutive passes.
4. Two guards keep an infrastructure outage from disabling the pool: if every
   probe failed, or the router was unreachable, nothing is written. A 402 on any
   probe aborts the cycle before scoring.
5. `enabled: false` is read only by the scorer sidecar. `sidecars/nuri-scorer/capability_table.py`
   moves the model to `table.disabled`, and `scorer.py score_candidates` drops it
   before ranking; if nothing remains it raises `no eligible candidates after
   dropping disabled models`. The Go router's own automatic exclusions
   (`internal/proxy/global_automatic_exclusions.go`) are a separate mechanism
   and are not fed by the pool file.

## Observed behavior

| Case | Router attempts per probe | After three rounds | Recovery |
| --- | --- | --- | --- |
| Two bindings of one model; primary 429, alternate 200 | both, alternate serves | model stays `enabled`, `fail_streak` 0, `pass_streak` 3 | n/a |
| Two bindings of one model; 503 then connection error; a second model serves | both, none serves | failing model `enabled: false`; survivor stays enabled and is served every round | three passes |
| One binding on an included plan answers 429; a second model serves | the one binding, none serves | 429 counts as a model failure; model disabled on round 3 | three passes; hidden for the first two passing rounds |
| One binding, connection error; a second model serves | the one binding, none serves | model disabled on round 3 | three passes |
| Every probe connection error, or every probe 429/503 | all bindings, none serves | nothing written; both guards fire | n/a |
| Model absent from the router catalog (stale discovery, 404) | no binding is dispatched | counts as a model failure; model disabled on round 3 | three passes after discovery refresh; hidden for two further rounds |
| Operator `enabled: false` without `auto_disabled` | never requested | stays disabled, no state entry | n/a |
| Only image-capable model fails 503; a text-only model passes | both requested | image-capable model stays `enabled` with `kept_last_route: ["image"]`; text model stays enabled | three passes once a peer confirms `image` |
| First probe answers 402 | no retry, later models not requested | nothing written; cycle aborts | n/a |

Before the guard, the image-capable model went to `disabled` and absent from the
enabled table while the text model remained: an image turn had no eligible
candidate. After the guard the image-capable route stays enabled instead.
That sidecar suite needs numpy and xgboost wheels this environment cannot
install offline, so those two tests were cited, not executed, here.

## Verdict on the flagged model-wide `fail_streak`

The model-wide streak does **not** hide a route when one binding of a model
fails and another binding of the same model answers: the router walks the
alternate binding during the probe itself, the probe passes and the streak stays
at zero. A failed binding can stay masked behind a healthy one, which is the
per-binding evidence gap #382 owns, not a disable.

The streak **does** hide the whole model, and therefore every binding of it,
when each attempted route for that model fails for three consecutive nights,
including when the failure is a plan-level 429 on a single included binding, a
connection error on one binding, or the router rejecting a model that stale
discovery still lists. Because the probe is a text-only completion, a passing
text model elsewhere in the pool is enough to defeat the every-probe-failed
guard, so the last route for a capability the probe never tests (media, tools)
can be disabled on text evidence alone (the pre-#410 behavior this document
records). After #410 the last route for a capability class cannot be
auto-disabled on text evidence even when a passing text peer is present: the
fail-closed guard keeps it enabled and reports `kept_last_route`. Recovery is
also slow: after the upstream recovers, a disabled route stays hidden for two
more nightly cycles, and a kept route re-enables through the normal three-pass
path.

## Smallest changes, if an operator wants them

None are implemented here; each is a policy decision for the issue owner.

- Do not count a router-side rejection (404 unknown model, 400) toward
  `fail_streak`; treat it as stale discovery and surface it in the report.
- Require the failing outcome to be a provider or transport error (5xx,
  timeout, connection error) before incrementing `fail_streak`; keep 429 as the
  plan and funding signal it is, owned by the credit path (#379).
- Before disabling a model, check whether it is the last enabled route for a
  capability class; if so, report instead of disabling. **Implemented** in the
  probe stage, as two fail-closed rules:
  - the failing model's own classes come from its own `capabilities` (or
    `input_capabilities`) list plus a positive measured `skills.tools` (never
    from a model ID); an entry that declares nothing or a token the pool cannot
    classify is unknown and serves every class.
  - only an enabled peer with a well-formed declaration counts as a confirmed
    replacement for a class; a well-formed declaration always covers `text`,
    and a positive measured `skills.tools` adds `tools` on top. Unknown or
    malformed peers cover nothing (not even `text`).
  An entry with a well-formed declaration gets per-class protection from that
  rule; on today's undeclared pool every failing model is kept with
  `kept_last_route: ["image", "text", "tools"]` and no model is ever
  auto-disabled until the operator declares classes in `config/nuri-models.yaml`.
  Entries that declare their classes get per-class protection too; declaring
  them in `config/nuri-models.yaml` is the operator's next step. The two
  bullets above stay open.

## Limitations

The synthetic router emulates the documented binding walk; it does not execute
the Go rescue walk, the scorer, or real provider behavior, and the 429 case
models a single included binding without a paid alternate. Streak counts are
per requested model in the real script and in the harness alike; no per-binding
streak exists to test. The new suite is not wired into `.github/workflows/nuri-ci.yml` yet (the push
token lacks workflow scope); run it locally with the command above. The scorer
pytest suite was not executed locally for the reason above.

## Rollback

Revert the PR. No runtime state, pool file, release or deployment is touched.
