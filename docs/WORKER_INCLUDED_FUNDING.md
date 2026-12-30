Created: 2026-12-30
Last edited: 2026-12-30

# Strict worker funding guard (#433)

`worker_included_subscription_only` (`ROUTER_WORKER_INCLUDED_SUBSCRIPTION_ONLY`,
`flags.KeyWorkerIncludedSubscriptionOnly`) is a reversible, opt-in, off-by-default
guard for an Auto worker. When on, every attempt in the request — routing,
retries, sibling rescue, handover, auxiliary inference and the rescue walk —
is served on an open-weight catalog model through a **verified included
subscription** endpoint. Everything else (metered, PAYG, Codex, credit-funded,
overflow, unknown-price or non-open endpoints) is refused instead of attempted.

The guard is endpoint-oriented, not provider- or model-oriented: it asks
whether the catalog binding for the target endpoint carries the verified
included-subscription marker and the unlimited billing pool (`binding.CodeFastIncluded`
with a CodeFast Unlimited pool). An Anthropic-compatible or otherwise
compatible endpoint is never treated as a subscription endpoint — compatibility
describes the transport, not the billing plan.

## What is restricted

| Boundary | Effect |
| --- | --- |
| `proxy.allowedModelsForRequest` | Auto candidates are intersected with verified-included open models. An empty result fails closed. |
| `proxy.requestEligibility` | Enabled providers are intersected with deployment-keyed verified-included providers; none leaves no routable model. |
| `dispatch.OrderedBindings` | Fallback walks only enumerate verified-included bindings; the decision's own included endpoint still leads. |
| `credentials.AuthorizeFunding` | Every attempt and backup path is re-checked against the target endpoint; denial is terminal for that attempt. |

The model source and endpoint plan are derived from the catalog (`internal/router/catalog/endpoint_plan.go`), never from model or provider names. Unknown price is classified separately from metered price so that an unpriced endpoint cannot be mistaken for a free one.

## Scope and limitations

- Deployment-keyed endpoints only. A customer BYOK credential on the included URL is not counted as a verified included endpoint; in strict mode the request fails closed instead of silently widening to an unverified key.
- No paid exception is enabled. An explicit, separately funded refusal-recovery exception (issue #433's "explicit capped metered exceptions" mode) is not implemented by this flag; it remains closed and the request fails closed instead. An operator who wants paid recovery must turn the guard off or add the exception deliberately.
- A deployment without an included endpoint (no CodeFast key, codefast unlimited not configured) refuses the request in strict mode, by design.
- Claude/Codex text subscriptions have no open-weight bindings, so the guard does not change their already-strict included-quota rules; only verified included endpoints serving open models pass.
- The guard does not verify the endpoint's health beyond its binding metadata. It is not a entitlement probe.

## Opt-in

Deployment default off: set `ROUTER_WORKER_INCLUDED_SUBSCRIPTION_ONLY=true` at
startup. Per-installation: set the `worker_included_subscription_only` override
(`flags.Overrides{Bools: {worker_included_subscription_only: true}}`) for the
installation's `FlagOverrides`. With the flag off the request path is unchanged
(golden routing and billing tests are not affected).

## Rollback

Remove the deployment environment variable and clear the installation override.
The flag is not stored in a migration, so no schema change is required or
possible. The grace period is the API-key cache TTL for per-installation
overrides.
