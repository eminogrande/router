# Issue 379: outage, credit and recovery diagnostics

Tests and diagnostics. No serving default changed; a rescue-born pin is a soft
choice for the next Auto turn since #177: the fresh pick wins whenever it names
a different route — another model, or the same model on another provider — and
the pin refreshes to the fresh reason when the scorer agrees with it. The
recheck also runs with the planner disabled (`ROUTER_PLANNER_ENABLED=false`); a
scorer outage there keeps the rescue pin instead of failing the turn. Softening
does not apply in tool-result turns that are pinned sticky. A cooling arm the
rescue walk readmitted and that then answers has its cooldown cleared at once.

## Reproduce

```sh
GOMAXPROCS=2 go test -p 1 ./internal/proxy -run '^TestIssue379' -count=1 -v
```

The tests are offline by default: local fake providers, the golden harness fake
clock, fake pin store and capturing billing repository. No live provider call,
credential, production log or dashboard is read.

## Upstream comparison and reuse

Compared against `upstream/main` (`e63206276`). Upstream has the same dispatch
throttle and retry-after tests (`internal/dispatch/executor_test.go`,
`throttle_test.go`, `throttle_ledger.go`) and the four pre-commit failure
binding matrices in the proxy golden scenarios (`rate_limited`,
`server_error`, `timeout`, `bindings_exhausted`). This fork adds multi-turn Auto
recovery and credit scenarios in `auto_recovery_integration_test.go`,
`auto_remaining_test.go`, `auto_mixed_rescue_test.go`,
`credit_reroute_integration_test.go` and `credit_readmit_integration_test.go`.

The new tests reuse the fork's golden fakes, fake clock, pin store, billing and
catalog fixtures rather than adding a second harness or copying upstream
production code. Upstream and fork already exercise HTTP 402 failover; tests
here extend that to consecutive turns, listing failure, funding isolation and
recovery without restart. Gateway exclusivity remains pinned by the existing
`TestShouldFailover/BYOK_gateway_keys_skip_failover` and routing-policy golden;
the new funding test adds the adjacent no-cross-provider-funding boundary.

## Observed behavior

| Case | Observed behavior |
| --- | --- |
| Temporary 503 across turns | Failed route is retried on each turn, sibling serves, original session pin recovers on the same Service once healthy. Another installation starts independently. No catalog removal or demotion event. |
| Last callable route beyond short ranking | Ranking advertises two candidates; rescue rescoring reaches all six routes. Attempts include two bindings of one model, a model only on the failed provider, timeout retries, 429, 403 inactive package and the final route. One settlement on success. |
| 429 Retry-After | With an alternate route, rescue is immediate; `Retry-After` does not delay it. With a sole route, default configuration retries after 250 ms; `ROUTER_TRANSIENT_RATE_LIMIT=true` honors `Retry-After: 4` and waits 4 s. |
| All routes refused | Every distinct callable binding is attempted before the walk ends, verified as a set over `trace.Attempts` independent of retry count: both bindings of the shared model, the model unique to the down provider, and the alternate binding of the fourth route's model. No answer bytes, no billing. |
| Committed stream / cancellation | Committed partial stream never dispatches a second route and bills nothing. Cancellation produces no answer and no billing; the fork's existing golden also records a canceled second binding attempt. |
| Listing offline, inference healthy | `ListUpstreamModels` returns the listing error; both inference turns still serve and bill once. Healthy listing with inference down fails with no billing. Catalog bindings stay present. |
| 402 / 401 / 429 refusal then refill | First turn rescues to the funded alternate. The rescued session re-attempts the refused route on the next turn while it still refuses, and serves it once it answers, without a restart. A new session on the same Service serves the recovered route too. Another installation retries its own route independently. |
| 403 entitlement refusal then refill | First turn rescues to the funded alternate and cools that `(provider, credential)` binding for 5 m (`dispatch.DefaultEntitlementCooldown`). Subsequent turns/sessions skip the cooling binding while healthy alternates exist; after the TTL elapses, new sessions on the same Service serve the recovered primary route cleanly without restart (while an existing session with an active `"auto"` pin may retain its cache-stable alternate). |
| Funding boundary | No funded route refuses before dispatch with 402. A customer key funds only its provider; a failed customer-funded route does not fall through to another provider's deployment key. Customer keys for both routes fund the alternate. |
| Inbound authorization | Rejected caller API key/OAuth stops the walk: no alternate attempt and no billing. |
| Token allowance vs context overflow | 402 `max_tokens` affordability is billing-blocked; 400 context overflow classifies as context window exceeded and is not billing-blocked. |
| Raw refusals | Client response bytes do not contain the upstream credit, credential, package or quota wording in the rescue cases. |

## Observed gaps (reproducible skipped regressions)

1. **#358 (fixed): credential-binding entitlement cooldown across sessions.**
   `TestIssue379InactiveEntitlementCooldownRegression` now runs by default (no
   skip) and verifies that a new session one second after `PACKAGE_NOT_ACTIVE`
   routes directly to the funded alternate without retrying the cooling binding.
   Wait-free 403 cooldown behavior is further verified in `provider_entitlement_cooldown_test.go`.
2. **#42: balance-aware gate / max-token clamp remains absent.** The current
   behavior is per-turn rescue and a soft rescue pin (continuity planner
   enabled); the raw provider wording is hidden in these paths, but the router
   still attempts the credit-blocked route on the first turn.
3. **`ROUTER_TRANSIENT_RATE_LIMIT` default was off at the time of this PR.**
   Without the flag, `Retry-After` is ignored for same-binding retry and a sole
   route waits the default 250 ms backoff instead of the header. Enabling the
   flag was the operator action; that PR did not change defaults. The default
   is `true` since #549 (`cmd/router/main.go`, `transientRateLimitFromEnv`).
4. **#394 catalog/provider changes** are separate; no catalog entry is removed
   in these tests. **#400** owns image routing and is not covered here.

To check #358 and #379 behavior directly without env overrides:

```sh
GOMAXPROCS=2 go test -p 1 ./internal/proxy \
  -run '^TestIssue379InactiveEntitlementCooldownRegression$' -count=1
```

## Limitations

- Fake providers and a fake clock only; no production incident logs or live
  provider timing were used.
- The ranking fake assigns fixed candidate scores. Score values in these tests
  are fixtures, not evidence about production learning; outage safety is pinned
  through pin events (no demotion/disable) and intact catalog bindings instead.
- Transient-rate-limit behavior was exercised through the existing test setter
  and dispatch-unit tests, not a live deployment.
- Upstream `main` was compared statically; its tests were not run on this
  overloaded machine. Full CI, architecture ratchet, lint and race suites are
  deferred to remote verification.
