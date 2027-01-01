Created: 2027-01-01
Last edited: 2027-01-01

# 402 Auto standing test battery

One repeatable battery that puts 402 Auto through the request kinds that actually fail in use: very easy, easy,
medium, hard, very hard, refusal-then-reroute, images and very long context (issue
[#637](https://github.com/eminogrande/router/issues/637)). Each run records, per task, the served model and provider,
whether a later route rescued the turn, the final answer, latency and the failure if any. A change that lowers
completion or quality on any band is a regression.

Offline recorder self-test first; live runs only when an Auto credential is already in the environment.

## Files

| Path | Role |
| --- | --- |
| `bench/nuri/auto_battery/tasks.json` | Frozen 21-task battery across the eight bands, each with an objective answer oracle (`answer_contains`). Synthetic, authored here. |
| `bench/nuri/auto_battery/replay_cassette.json` | Synthetic stub answers for the offline replay. Invented model names (`*/open-m`), no measured value. Never a baseline. |
| `bench/nuri/auto_battery/manifest.json` | SHA-256 of both files, count 21 each, frozen marker. The harness refuses to run when bytes differ. |
| `bench/nuri/auto_battery.py` | The harness: `replay`, `run`, `compare`. Standard library only. |
| `bench/nuri/tests/test_auto_battery.py` | Offline unit tests: fixture, manifest, recorder, rescue rule, replay outcomes, regression rule. |

Generated parts are rebuilt deterministically from the task spec, so no large blob is committed: the image is a
64×64 solid-colour PNG the prompt never names, and the long-context tasks generate 120k and 240k characters of seeded
filler with one planted fact at about 60% depth.

## Commands

```sh
# Offline: prove the recorder, rescue detection and scoring. No network, no credential.
python3 bench/nuri/auto_battery.py replay

# Live: needs NURI_OPERATOR_TOKEN, NURI_OPERATOR_TOKENS or WEAVE_ROUTER_KEY already set. Never printed.
python3 bench/nuri/auto_battery.py run --serving-revision 402-v0.3.55

# Regression check against the previous live baseline (both must be mode=live).
python3 bench/nuri/auto_battery.py compare --baseline <prev-live.json> --current <new-live.json>

# Offline unit tests.
python3 -m unittest discover -s bench/nuri/tests -p 'test_auto_battery.py' -v
```

Reports land under `bench/nuri/out/auto_battery/` (ignored) as `live-<date>-<hhmmss>.json` and `.md`. Archive each
live report with its serving revision; no baseline file is committed.

## What is recorded

Per task: `status` (`completed`, `refused`, `failed`, `quality_miss`), `served_model`, `served_provider`,
`rescued`, `fallback_from`, `fallback_attempt`, `switch_reason`, `decision`, context-window headers, `cost_usd`,
`finish_reason`, `quality_pass`, `answer_chars`, `answer` (first 2000 chars), `ms`, and `failure`.

Rules come from the router's own contract ([ENDPOINTS.md](ENDPOINTS.md)):

- **Served identity.** `x-router-model` / `x-router-provider`. A row with no served identity (or the `auto` alias) is
  `failed: no_served_identity`, never a completed turn.
- **Rescued.** Only an explicit marker: `x-router-switch-reason: fallback` or any `x-router-fallback-from`. A
  non-fallback switch reason (`no_pin`, …) is not a rescue.
- **Refusal.** The router's `message.refusal`, `finish_reason: content_filter`, or a known refusal opener as the
  first 40 characters. The battery records a refusal and never infers a reroute from a model name.
- **Quality.** The task's `answer_contains` oracle (case-folded, all required unless `any_contains`). An answer that
  fails it is `quality_miss`, distinct from an empty answer or an HTTP failure.
- **Completion** is `completed` only: a 2xx answer, not refused, non-empty, with a served identity and a passing
  oracle.

## Regression rule

`compare` needs two `mode: live` reports (a replay is refused as a baseline). On any band, a lower completion, a
lower quality or more hard failures is a **regression**, and the command exits 1. A band present in the baseline and
missing from the current report is also a regression. Rescue counts and latency are reported side by side, not
gated.

## Status

- **Offline battery:** landed. `replay` covers every outcome class (serve, rescue, refusal, HTTP failure, quality
  miss, image, long context) and `test_auto_battery.py` passes.
- **Live funded run:** UNVERIFIED on this machine. No Auto credential (`NURI_OPERATOR_TOKEN`, `NURI_OPERATOR_TOKENS`
  or `WEAVE_ROUTER_KEY`) is present in the environment, so `run` exits 2 without sending. It has never produced a
  live baseline here; the first live run must record its serving revision and become the baseline.

## Limits

- The battery measures the answer oracle, served identity markers and rescue markers the router reports. It is not
  proof that a specific provider binding served the turn or that a rescue debited once; that is the call inspector
  and Health tab ([HEALTH_TAB.md](HEALTH_TAB.md), `GET /admin/v1/debug/calls`).
- General refusal reroute is environment-controlled (#347), so a refused row in the `refusal_reroute` band is a
  recorded outcome, not an assumed pass.
- Image capability depends on the catalog's image facts ([IMAGE_ROUTING_RESCUE.md](IMAGE_ROUTING_RESCUE.md)); the
  battery sends one solid-colour PNG per image task and checks the colour answer.
- Long-context tasks are about 30k and 60k tokens; a route that truncates the document fails the oracle.
