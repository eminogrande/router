# Decision log

Durable decisions adopted in the `paymentrequired` fork. Implementation claims require separate code, tests, and
release evidence. Issue links track future work; they do not imply deployment.

## 2026-12-16 — Endpoint availability is handled by native failover

**Status:** accepted. No new service.

### WON'T DO — No endpoint-probe cron

Do not add a recurring cron job that probes every activated endpoint and toggles eligibility. The router already
covers a dead endpoint without one:

- Same-turn failover tries another eligible model after a retryable failure before output. Examples include
  throttling, timeouts, insufficient credit and a confirmed context overflow.
- The cross-turn planner can switch a session away from a model that keeps failing.
- A billing failure affects the current turn. A later turn can use a replenished account immediately.
- The existing daily pool-measurement chore already disables a model that fails three probes and re-enables it.

A probe cron would add surface area and a second source of truth for eligibility without improving correctness.

**Revisit condition:** real traffic shows repeated wasted attempts on an endpoint that stays offline, or a provider needs model-level entitlement probing
that request-time failover cannot cover.

## 2026-12-15 — CodeFast unlimited model selection after live benchmarks

**Status:** accepted and applied to the operator's Pi host; router scoring input for
[#21](https://github.com/eminogrande/router/issues/21). Evidence:
[`bench/codefast-unlimited/`](../bench/codefast-unlimited/README.md) (LiveCodeBench v6 hard split,
24 problems x 8 model/endpoint combos, official tests, grader validated against canonical solutions).

### DO NOW — Default to qwen4-max on the Anthropic-protocol unlimited binding

Operator: "stick with qwen for a while". qwen4-max scored 19/24 on anthropic vs 16/24 on openai,
was fastest on easy/medium tasks, and reads images. Host default set to
`codefast-unlimited-anthropic/qwen4-max`. Revisit: quality regressions in real use or a new benchmark round.

### DO NOW — Enable image input and raise output budget on all custom CodeFast entries

All 35 entries got `input: ["text","image"]` and `maxTokens: 32000` (Pi default 16384 caused
thinking-budget exhaustion: glm-5.4 died on 12/24 openai hard problems). Verified via
`pi --list-models` and a live Pi image attach. Revisit: post-change re-benchmark (UNVERIFIED conversion rate).

### DO NOW — Benchmark with official discriminating suites, not home-made tasks

Operator correction: home-made tasks saturated (all models 100%) and one home-made expectation was wrong
(C5 is 3-colorable). Use HumanEval+/LiveCodeBench official tests; require every model to fail >=1 problem;
validate graders with canonical/correct/wrong controls before trusting scores.

### Finding (not a decision) — deepseek-flash/openai is the speed workhorse; glm-5.4 avoid

deepseek-v4.1-flash-1017/openai matched 19/24 at ~101-119s median (vs qwen ~175-182s) but corrupted
integers in a strict-spec round; glm-5.4 scored 7/24 on both endpoints with frequent budget deaths.

## 2026-12-15 — CodeFast billing pools and thinking defaults

**Status:** accepted for Pi configuration and future router design. Router implementation is pending in
[#62](https://github.com/eminogrande/router/issues/62).

### DO NOW — Keep billing pool and API format explicit

Use four logical bindings: PAYG OpenAI-compatible, PAYG Anthropic Messages, unlimited OpenAI-compatible, and unlimited
Anthropic Messages. They may share one server-only credential, but exact host/path bindings determine the pool.
Preserve all built-in Pi providers and the router's existing Codex/Nova registrations.

The fork removed the PAYG Anthropic Messages binding on 2027-01-01 (#625): the fork now has three CodeFast billing
bindings — PAYG OpenAI-compatible, unlimited OpenAI-compatible and unlimited Anthropic Messages. The Pi-side guide keeps
describing the four logical bindings, because the choice is a Pi configuration, not a router route.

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

### RESOLVED (2027-01-01) — The proprietary PAYG Claude route is removed

The tested PAYG Claude model returned `403 NO_ACTIVE_PACKAGE` with `payg_excluded: true` and exclusion reason
`claude_max_manual_delivery`. Capture-only request formatting passed, but live entitlement is absent. Keep this route
disabled/quarantined until the provider/account state is independently resolved; do not convert the error into another
paid request.

**Resolution (#625):** the fork does not wait for that entitlement. The proprietary PAYG route `codefast_payg_anthropic`
is removed from the provider registry, the catalog, the deployment's provider registration and the lifecycle actor's
policy, because it carried closed-source Claude models into a metered lane that the Auto product serves from open
models. Both Unlimited accounts and the open-model PAYG route (`codefast_payg_openai`, explicit model choice only)
stay. Rollback is a revert of the removal commit.

### Boundaries

The 2026-12-15 documentation change authorizes no deployment, new spending, Codex subscription change, or modification
of existing Codex/Nova behavior. It is not a production health result or an unlimited entitlement guarantee.
