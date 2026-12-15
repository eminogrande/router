# Decision log

Durable decisions adopted in the `paymentrequired` fork. Implementation claims require separate code, tests, and
release evidence. Issue links track future work; they do not imply deployment.

## 2026-12-15 — CodeFast billing pools and thinking defaults

**Status:** accepted for Pi configuration and future router design. Router implementation is pending in
[#62](https://github.com/eminogrande/router/issues/62).

### DO NOW — Keep billing pool and API format explicit

Use four logical bindings: PAYG OpenAI-compatible, PAYG Anthropic Messages, unlimited OpenAI-compatible, and unlimited
Anthropic Messages. They may share one server-only credential, but exact host/path bindings determine the pool.
Preserve all built-in Pi providers and the router's existing Codex/Nova registrations.

For Pi, default new sessions to `max` while leaving `/thinking` and `--thinking` switchable. Set `reasoning` and
model-specific thinking maps on custom entries; clamp or hide unsupported levels. Verify both outgoing payloads and
usable live responses. See [CodeFast + Pi](CODEFAST-PI.md) for endpoints and bounded evidence.

### WON'T DO — No silent PAYG recovery

Do not use a configured PAYG credential as implicit permission to spend when unlimited capacity fails. Return a
retryable error or recover only within another authorized unlimited binding.

**Revisit condition:** an explicit installation policy must enable paid fallback, restrict eligible models, set a hard
budget, reserve worst-case cost before dispatch, and pass the failure/replay tests in #62. A free/sponsored reservation
can never be spent on PAYG. A started response or tool execution can never be replayed onto another model.

### DO LATER — Implement and measure the router integration

Implement route-specific bindings, entitlement quarantine, bounded same-pool recovery, reasoning forwarding/clamping,
safe telemetry, and budget guards under #62. Complete forced per-model/per-protocol measurements and private
entitlement/no-overage confirmation with #21 before enabling included capacity. Any PAYG canary needs separate
authorization and its own hard cap.

### OPEN QUESTION — PAYG Claude entitlement

The tested PAYG Claude model returned `403 NO_ACTIVE_PACKAGE` with `payg_excluded: true` and exclusion reason
`claude_max_manual_delivery`. Capture-only request formatting passed, but live entitlement is absent. Keep this route
disabled/quarantined until the provider/account state is independently resolved; do not convert the error into another
paid request.

### Boundaries

The 2026-12-15 documentation change authorizes no deployment, new spending, Codex subscription change, or modification
of existing Codex/Nova behavior. It is not a production health result or an unlimited entitlement guarantee.
