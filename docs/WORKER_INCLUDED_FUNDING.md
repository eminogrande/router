Created: 2026-12-30
Last edited: 2026-12-31

# Strict worker funding guard (#433)

`worker_included_subscription_only` (`flags.KeyWorkerIncludedSubscriptionOnly`)
is a reversible, per-installation, off-by-default guard for an Auto worker. When
on, an inference turn may only be served on an open-weight catalog model through
a **verified included subscription** endpoint. Everything else (metered, PAYG,
Codex, credit-funded, overflow, unknown-price or non-open endpoints) is refused
instead of attempted.

This is a partial implementation of #433. #433 stays open for the remaining
coverage listed under [Gaps](#gaps-still-open-in-433).

The guard is endpoint-oriented, not provider- or model-oriented: it asks
whether the catalog binding for the target endpoint carries the verified
included-subscription marker and the unlimited billing pool (`binding.CodeFastIncluded`
with a CodeFast Unlimited pool). An Anthropic-compatible or otherwise
compatible endpoint is never treated as a subscription endpoint — compatibility
describes the transport, not the billing plan. The classification lives in
`internal/router/catalog/endpoint_plan.go`; unknown price is classified
separately from metered price so an unpriced endpoint cannot be mistaken for a
free one.

## Surfaces this partial implementation protects

All of these read the installation's stored override from the request context:

| Surface | Guard point |
| --- | --- |
| `/v1/messages`, `/v1/route/handoff` | `proxy.ProxyMessages` → `withSubscriptionFundingAuthorization`, `requestEligibility`, `allowedModelsForRequest`, `resolveBindingsForDispatch` |
| `/v1/chat/completions` (and Gemini routes) | `proxy` OpenAI chat entrypoint → the same four points |
| `/v1/responses` | `proxy` Responses entrypoint → the same four points |
| `/v1/route/preview`, `/v1/route`, `/v1/route/chat/completions`, `/v1/route/responses` | route preview and decision surfaces use `requestEligibility` and `allowedModelsForRequest`, so a strict installation sees only authorized models |
| Handover summarizer | runs inside the request context, so it inherits the funding authorization (not the allowed-model set); a metered or non-included summarizer pick is refused before it is dialed, and the turn proceeds with the full history |
| OpenRouter exhausted-subscription overflow | `openRouterOverflowEnabled` returns false while the guard is on |

The four guard points:

1. `proxy.allowedModelsForRequest` intersects Auto candidates with
   verified-included open models. An empty result fails closed (it does not fall
   back to every model).
2. `proxy.requestEligibility` intersects enabled providers with
   deployment-keyed verified-included providers; none leaves no routable model
   (`policy.ErrNoRoutableModels`).
3. `dispatch.OrderedBindings` (and `resolveBindingsForDispatch` on the sponsored
   path) enumerates only verified-included bindings; the decision's own included
   endpoint still leads, and a metered decision recovers inside the included
   pool. This filters every rescue, retry, sibling and overflow path because they
   all resolve bindings through `resolveBindingsForDispatch`.
4. `credentials.AuthorizeFunding` re-checks every attempt and backup path against
   the target endpoint, so retries, pins, protocol changes, rescue, handover and
   auxiliary inference executed with the request's authorization fail closed.
   Denial returns `credentials.ErrWorkerIncludedSubscriptionOnly`.

## Authorized-route rescue limit (named exception to the never-stop walk)

The never-stop rescue walk still tries **every authorized route** — every route
that has a client, a binding and a funding authorization. Strict mode changes
which routes are callable, not how far the walk goes: with the guard on, a route
is callable only when its endpoint plan is verified-included and the model is
open-weight, and `AuthorizeFunding` refuses anything else. The guard therefore
does not end the walk early; the walk still visits every rescue candidate, and a
candidate whose bindings resolve to zero authorized endpoints is simply not
dialed. This is the named exception allowed by the rescue rule: the funding
guard decided the route was never callable. Metered and PAYG endpoints, closed
models and open models with no included binding are never dialed.

There is no cap on authorized included attempts: the walk continues until every
authorized route has refused or answer bytes reached the caller.

## Opt-in

The flag is off by default. The only control is the per-installation override:

```
worker_included_subscription_only = true
```

stored on the installation's `FlagOverrides`. There is no deployment-wide
environment switch: registering one would advertise a knob that no startup code
reads. `cmd/router/main.go` publishes `boolDefault(false)` as the definition's
deployment default, the same pattern as
`subscription_exhausted_openrouter_only`.

A request carrying the `x-weave-flag-overrides` header may **turn the guard on**
for that request (tightening), but it cannot turn a stored opt-in off: the
stored `true` wins (`flags.OnceOnStaysOn`, `flags.OverlayRequest`,
`flags.GuardOn`). Other keys in the same header overlay normally. With the flag
off and absent the request path is unchanged.

For a capacity benchmark on a dedicated installation, see the dated field note
[Subscription-only capacity benchmark](field-notes/2026-12-31-subscription-only-capacity-benchmark.md):
the guard is the no-paid-rescue lever, and `weave_credit_inference_enabled=false`
is not — credits off removes the deployment's own keys from the funded set and
refuses the included endpoints too.

## Rollback

Clear the installation override. The flag is not stored in a migration, so no
schema change is required or possible. The grace period is the API-key cache TTL
for per-installation overrides.

## Gaps still open in #433

These are not covered by this change and remain open:

- **No paid exception.** A separately funded, capped metered exception
  (refusal-recovery) is not implemented. An operator who wants paid recovery
  must disable the guard or wait for the dedicated mode.
- **Only deployment-keyed included endpoints.** A customer BYOK credential on
  the included URL is not counted as verified; strict mode fails closed instead
  of widening to an unverified key.
- **Passthrough and auxiliary surfaces** (`/v1/messages/count_tokens`, model
  listing, Cloud Code RPC passthrough, client images) and background/out-of-band
  inference (escalation judges, dashboard tasks) do not run under the request's
  authorization context and are not filtered by this guard. Some of them (client
  images, Cloud Code RPC) may still call providers, so they are uncovered
  rather than non-inference; they are outside the worker inference turn this
  partial guard targets.
- **No entitlement or health probe.** The guard trusts the catalog binding
  metadata and does not verify the endpoint's live quota or health beyond
  normal upstream refusal.
- **Prefer-included, offline coverage preview, rollout comparison** and other
  #433 modes are not implemented.
- **Claude/Codex text subscriptions** have no open-weight bindings, so the
  guard only ever refuses them in strict mode; their included-quota behavior is
  unchanged.
