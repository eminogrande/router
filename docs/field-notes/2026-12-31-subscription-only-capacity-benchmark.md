Created: 2026-12-31
Last edited: 2027-01-01

# Field note: a subscription-only capacity benchmark needs the funding guard, not credits off

Observations dated 2026-12-31. Scope is the sanitized operator capacity report of
that day: a direct-provider harness outside the router called the pinned Unlimited
path, and router telemetry from 402-v0.3.49 was read passively. It also covers a
read-only verification of the trunk guard code at `2588f8598`. Nothing was
deployed, no credential was created, no live inference was run by this check, and
no router default changed.

## Summary

Two Unlimited accounts give two independent rate budgets. The prior direct-provider
harness waves measured **10 concurrent long turns in aggregate (5 per key) with zero
429** and **44.6 completed requests per minute in aggregate** on short work, while a
single key refused at concurrency 4 on short work. Those are *provider* numbers. The
router's own capacity was never driven, and zero overage is still unverified.

For a router-routed benchmark the enforceable no-paid-rescue lever is the
per-installation strict funding guard, `worker_included_subscription_only=true`.
Turning Weave credits **off** is not that lever: it removes the deployment's own
keys from the funded set, so the included endpoints are refused too. A dedicated
benchmark installation therefore keeps credits enabled and relies on the guard,
which refuses every metered, PAYG and unknown-price endpoint at every hop.

## What the prior run measured (provider capacity, not router capacity)

Conditions: a direct-provider harness outside the router called the pinned
package-only Unlimited path
(`https://api.codefast.app/core/packages/unlimited/v1`), non-streaming,
temperature 0, public synthetic tasks, from the deployment host in a quiet
window. Waves ran 25–162 s. An abort monitor stopped a wave on 429s or on its
own 5xx. Both accounts were ramped simultaneously in the joint waves. No request
touched a metered path.

| Wave | Shape | Offered per key | 200 | 429 | Completed RPM (joint waves: aggregate; ramps: per key) | In flight (per key / aggregate) |
| --- | --- | --- | --- | --- | --- | --- |
| A (joint, short mix) | 137 s | 15 RPM | 62 | 0 | 26.7 | max 3–4 / 6 |
| B (joint, short mix) | 137 s | 25 RPM | 102 | 0 | **44.6** | max 4 / 8 |
| C (joint, long) | 162 s | 12 RPM | 38 | 0 | n/a (all `length` at a 2400-token cap) | **5 / 10** |
| per-key ramp, short | 25 s | C=2 | 16–17 | 0 | 32.8–39.2 | – |
| per-key ramp, short | 25 s | C=4 | 23 of 28–29 | 5–6 | 48.9–52.5 | – |

Reading the table precisely:

- **Concurrency 4 on short work is an RPM effect, not a concurrency rejection
  point.** Short tasks finish in 2–12 s, so C=4 offers ~49–52 RPM per key, above
  the published 35 RPM. The 429s there are rate refusals; in flight never reached
  5. Recovery to the next 200 was 2.5–4.0 s with `Retry-After` of 1–6 s.
- **5 per key / 10 aggregate is a usable level, not a rejection point.** Wave C
  held that level with zero 429. Passive router telemetry showed 429 pairs only
  at 5–6 in-flight long turns on one key, so rejection begins above 5; the exact
  rejection point (6 or 7 per key) was not directly measured.
- **Two budgets are independent.** One rescue chain had the first key refuse with
  429 on both protocols while the second key served 200, and the joint waves ran
  clean at an aggregate rate where a single key refuses.
- **TPM was never stressed.** Wave C moved ~33k tokens aggregate against a
  published 700k per minute per key. The TPM ceiling is unverified.

Published plan terms at the time (vendor statement, not an account reading): no
daily or weekly request or token quota; rate limits of 5 concurrent requests,
35 requests per minute and 700,000 tokens per minute per key.

## What it did not measure

| Layer | Status | Why |
| --- | --- | --- |
| Direct provider capacity | measured, dated | the direct-provider harness waves above |
| Router-routed capacity | **not measured** | the waves were direct-provider harness calls outside the router; router behaviour was read passively from telemetry, never driven |
| Zero overage | **UNVERIFIED** | the account usage endpoints answer 401 to an API key; confirming no balance change needs a dashboard credential the run did not hold |
| Sustained saturation recovery | **UNVERIFIED** | only ordinary-traffic recovery was observed |

The passive window did show the sibling group rescuing a refused turn
(first key 429 on both protocols, second key 200) and **zero PAYG dispatches**,
but that is an observation of ordinary traffic, not a capacity measurement.

## Current code: what the strict guard does today

Verified at `2588f8598` by reading the guard and running its regressions.

`worker_included_subscription_only` is off by default and has exactly one control:
the stored per-installation override. There is no deployment-wide environment
switch. A request header may turn it on for that request but never turn a stored
opt-in off (`flags.OnceOnStaysOn`); the header is honored only for an installation
that enables policy headers and only while `ROUTER_FLAG_OVERRIDES_DISABLED` is
unset. Header rights are unchanged by this note and pinned by
`TestFlagOverridesHeader_CannotTurnOffTheStoredWorkerFundingGuard` and
`TestFlagOverridesHeader_MayTightenTheWorkerFundingGuard`.

Both CodeFast groups are in the included pool. The catalog appends the second-key
bindings (`codefast_unlimited_openai_2`, `codefast_unlimited_anthropic_2`) after
every existing binding of each included model, and `catalog.VerifiedIncludedProviders`
returns all four endpoints. A group is deployment-keyed only when its environment
key is set; an unset second key is never called.

Four guard points keep a strict installation inside that pool:

1. `allowedModelsForRequest` intersects Auto candidates with verified-included open
   models and fails closed on an empty result.
2. `requestEligibility` intersects enabled providers with deployment-keyed
   verified-included providers; none left means no routable model.
3. `dispatch.OrderedBindings` (and the sponsored path) enumerates only included
   bindings. Every rescue, retry, sibling and overflow hop resolves through
   `resolveBindingsForDispatch`, so the filter applies to the whole walk.
4. `credentials.AuthorizeFunding` re-checks each attempt and refuses anything
   outside the pool with `credentials.ErrWorkerIncludedSubscriptionOnly`.

The rescue walk is not truncated: it still visits every authorized route until
each refuses or answer bytes reached the caller. The caller's model allowlist does
**not** constrain rescue (see [FAILOVER.md](../FAILOVER.md)); the funding guard is
what keeps the walk inside the included pool, not an allowlist.

### Credits off is not the no-paid-rescue lever

`weave_credit_inference_enabled=false` makes the deployment's own keys unfunded.
The balance middleware marks credits denied, the entrypoints compute the funded
provider set from customer plans and BYOK keys only, and `requestEligibility`
then drops every deployment-keyed provider — the included CodeFast endpoints
included. The turn is refused with `credentials.ErrWeaveCreditsDisabled` (HTTP
402) before any provider I/O. New installations start with credits off; existing
ones keep it on.

So a dedicated benchmark installation with **no caller plan and no BYOK key**
cannot serve anything with credits off. The strict guard alone is sufficient to
forbid paid rescue: it refuses every metered, PAYG, credit-gateway, Codex,
unknown-price and closed-model endpoint at every hop, so credits can stay
enabled without any paid dispatch being reachable.

## Setup for a subscription-only benchmark installation

Operator actions; none were performed by this check.

1. A dedicated installation whose stored flag overrides contain
   `worker_included_subscription_only=true`. Keep `weave_credit_inference_enabled`
   enabled (the guard, not credits, is the no-paid-rescue lever).
2. Both Unlimited accounts deployment-keyed, with packages verified active, and
   the server container recreated so both groups register. Confirm the startup
   log names both groups as enabled.
3. No caller plan and no customer BYOK key on the benchmark key, so funding stays
   on the deployment's included pool.
4. Run in a quiet window with an abort monitor on router-side 429s; stop at the
   first wave where both groups refuse. Ramp concurrency and offered RPM
   separately so an RPM refusal is not read as a concurrency ceiling.
5. To close zero overage, read both accounts' package/usage pages with a dashboard
   credential after the run and confirm no balance change. Until then it stays
   UNVERIFIED.
6. Router-routed capacity is a separate measurement from the direct waves above;
   do not quote provider numbers as router numbers.

## Reproduce offline

The new focused regression pins the two-group behaviour that the earlier strict
tests did not cover (they keyed only the primary pair), including the credits
composition rule:

```sh
PATH=$HOME/sdk/go/bin:$PATH go test ./internal/proxy/ -run 'WorkerStrictTwoGroups' -count=1 -v
```

Checked locally on 2027-01-01 against the guard at trunk `2588f8598`: all five tests
pass. The wider guard regressions (`internal/proxy` `WorkerStrict*`,
`internal/dispatch` `WorkerIncludedOnly*`, `internal/credentials`
`AuthorizeFunding_*`, `internal/server/middleware` `FlagOverridesHeader_*`) and
`go test ./internal/architecture/` also pass. No credentials, no network and no
database are used.

## Limitations

- The provider numbers come from one dated run on one release; models, prices and
  plan terms change, so re-measure before quoting them.
- The concurrency rejection point above 5 per key, the TPM ceiling and sustained
  saturation recovery were not measured.
- Zero overage is a vendor statement plus an unverified account reading, not a
  confirmed account setting.
- The guard trusts catalog binding metadata; it does not verify a live quota or
  entitlement beyond the upstream's own refusal.
