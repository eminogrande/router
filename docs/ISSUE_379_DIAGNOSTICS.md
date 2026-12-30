# Issue 379: outage, credit and recovery diagnostics

Tests and diagnostics only. No serving defaults or runtime policy changed.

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
| 402 / 401 / 403 / 429 refusal then refill | First turn rescues to the funded alternate. Same session pins the alternate and does not retry the refused route on the next turn or after reset. A new session on the same Service serves the recovered route without restart. Another installation retries its own route independently. |
| Funding boundary | No funded route refuses before dispatch with 402. A customer key funds only its provider; a failed customer-funded route does not fall through to another provider's deployment key. Customer keys for both routes fund the alternate. |
| Inbound authorization | Rejected caller API key/OAuth stops the walk: no alternate attempt and no billing. |
| Token allowance vs context overflow | 402 `max_tokens` affordability is billing-blocked; 400 context overflow classifies as context window exceeded and is not billing-blocked. |
| Raw refusals | Client response bytes do not contain the upstream credit, credential, package or quota wording in the rescue cases. |

## Observed gaps (reproducible skipped regressions)

1. **#358: no provider-level entitlement cooldown across sessions.**
   `TestIssue379InactiveEntitlementCooldownRegression` skips by default with the
   owning issue. Opted in, it fails because a new session one second later
   attempts the `PACKAGE_NOT_ACTIVE` provider again:
   `expected [bedrock/... ok]`, actual `[together/... upstream_status_403 bedrock/... ok]`.
2. **#177: recovered credit route does not win in the rescued session.**
   `TestIssue379RecoveredRouteWinsOnNextHealthyTurnRegression` skips by default
   with the owning issue. Opted in after the upstream balance recovers, it fails
   because the session stays on the alternate pin:
   `expected [together/... ok]`, actual `[bedrock/... ok]`.
3. **#42: balance-aware gate / max-token clamp remains absent.** The current
   behavior is per-turn rescue and alternate pinning; the raw provider wording
   is hidden in these paths, but the router still attempts the credit-blocked
   route on the first turn.
4. **`ROUTER_TRANSIENT_RATE_LIMIT` default is off.** Without the flag,
   `Retry-After` is ignored for same-binding retry and a sole route waits the
   default 250 ms backoff instead of the header. Enabling the flag is the
   operator action; this PR does not change defaults.
5. **#394 catalog/provider changes** are separate; no catalog entry is removed
   in these tests. **#400** owns image routing and is not covered here.

To reproduce a skipped regression without editing files, opt in via
`ROUTER_ISSUE379_KNOWN_GAPS=1` (only these two tests read it):

```sh
ROUTER_ISSUE379_KNOWN_GAPS=1 GOMAXPROCS=2 go test -p 1 ./internal/proxy \
  -run '^TestIssue379(InactiveEntitlementCooldown|RecoveredRouteWinsOnNextHealthyTurn)Regression$' -count=1
```

Both fail offline as described above. Without the variable they skip with a
message naming the owning issue and the opt-in; every current-behavior check
still runs in the normal suite, so coverage is not silently lost.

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
