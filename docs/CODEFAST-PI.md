# CodeFast + Pi: explicit billing pools and thinking levels

**Status (2026-12-15):** the Pi configuration and request behavior below were verified locally with Pi `1.10.0`.
The corresponding router Auto integration is **proposed, not implemented or deployed**. Track it in
[issue #62](https://github.com/eminogrande/router/issues/62). This document does not enable spending, change a
subscription, or modify the existing Codex/Nova routes.

## Four logical bindings

Billing pool and API format are independent. Keep both unlimited protocols: the Anthropic-compatible unlimited route
serves Kimi, DeepSeek, GLM, and Qwen; it is not a Claude-only route.

| Pi/router logical name | Billing pool | Pi `api` / router family | Exact base URL |
| --- | --- | --- | --- |
| `codefast-payg-openai` | PAYG | `openai-completions` / OpenAI-compatible | `https://api.codefast.app/v1` |
| `codefast-payg-claude` | PAYG | `anthropic-messages` / Anthropic Messages | `https://api.codefast.app` |
| `codefast-unlimited-openai` | Unlimited | `openai-completions` / OpenAI-compatible | `https://api.codefast.app/core/packages/unlimited/v1` |
| `codefast-unlimited-anthropic` | Unlimited | `anthropic-messages` / Anthropic Messages | `https://api.codefast.app/core/packages/unlimited` |

All four may reference the same server-side secret. A shared credential does **not** imply a shared billing pool or
permission to fall back to PAYG. Pin the HTTPS host and exact path, reject userinfo/query/fragment overrides, and never
log the credential.

For a new Pi installation, put the existing key in `CODEFAST_API_KEY` through the host's secret mechanism and use
`"apiKey": "${CODEFAST_API_KEY}"` in each custom provider. Keep `models.json` at mode `0600` if it contains a literal
key instead. Do not copy a literal key into documentation, issues, shell history, or source control.

The currently observed unlimited model IDs on either protocol are:

- `kimi-k3.1-pro`
- `deepseek-v4.1-flash-1017`
- `glm-5.4`
- `qwen4-max`

The local Pi configuration also contains 13 PAYG OpenAI models and 14 PAYG Claude models. Their presence is not proof
of account entitlement or a recommendation to enable them in Auto.

## Thinking metadata

Custom model entries need `"reasoning": true`; an ID-only custom entry defaults to non-reasoning and does not expose
Pi's normal thinking controls. Copy model-specific metadata from Pi's installed catalogs instead of applying one map
to every model. `thinkingLevelMap` values are provider effort strings; `null` hides an unsupported level.

Examples verified in the local configuration:

```json
{
  "id": "kimi-k3.1-pro",
  "reasoning": true,
  "thinkingLevelMap": {
    "off": null,
    "minimal": null,
    "low": "low",
    "medium": null,
    "high": "high",
    "xhigh": null,
    "max": "max"
  }
}
```

```json
{
  "id": "qwen4-max",
  "reasoning": true,
  "thinkingLevelMap": {
    "off": "none",
    "minimal": null,
    "low": "low",
    "medium": null,
    "high": "high",
    "xhigh": "xhigh",
    "max": null
  }
}
```

Kimi has no verified true `off` level in this configuration: requesting `off` clamps to `low`. Requesting `max` for
Qwen4 Max clamps to its native `xhigh`. For the Anthropic Messages Kimi binding, the local entry uses
`"compat": {"forceAdaptiveThinking": true}` based on Pi's model metadata. Do not blindly enable adaptive thinking for
every Anthropic-compatible model.

Set the startup default in Pi's `settings.json`, not a permanent environment override:

```json
{
  "defaultProvider": "codefast-payg-openai",
  "defaultModel": "kimi-k3.1-pro",
  "hideThinkingBlock": false,
  "defaultThinkingLevel": "max"
}
```

`defaultThinkingLevel` affects new sessions; `/thinking low` and `pi --thinking low` remain request/session controls.
An inherited `PI_REASONING_LEVEL=off` can mask the configured default in an existing process. Restart Pi or select
`/thinking max`; unset the inherited variable for verification rather than forcing a new global override.

Only the custom CodeFast entries need this metadata repair. Built-in Google/Gemini, Anthropic, and other providers
already carry their own standard thinking configuration and must remain unchanged.

Renaming custom providers does not migrate historical session references. If an old session names a removed custom
provider ID, select one of the new IDs with `/model`; do not rewrite historical session JSONL for this rename.

## Verification evidence

Capture-only checks used Pi's `streamSimple`, `clampThinkingLevel`, `onPayload`, and a replacement `fetch` that never
sent an upstream request:

| Binding/model | Requested | Effective/payload observed |
| --- | --- | --- |
| PAYG OpenAI Kimi | `low` / `max` | `reasoning_effort: "low"` / `"max"` |
| PAYG OpenAI Kimi | `off` | clamped to `low`; transmitted `reasoning_effort: "low"` |
| Unlimited OpenAI Qwen4 Max | `max` | clamped to `xhigh` |
| Unlimited OpenAI GLM 5.4 | `max` | `reasoning_effort: "max"` |
| Unlimited Anthropic Kimi | `low` / `max` | adaptive `thinking`, `display: "summarized"`, and `output_config.effort: "low"` / `"max"` |
| PAYG Anthropic Claude | `low` / `max` | same native adaptive/effort field shape; format capture only |

Live Pi checks, with inherited `PI_REASONING_LEVEL` removed, passed for:

- PAYG OpenAI Kimi at the global `max` default and after switching to `low`.
- Unlimited OpenAI GLM at `max`.
- Unlimited Anthropic Kimi at both `max` and `low`.
- Direct low/max probes returned HTTP 200 for all four unlimited model IDs.

These are bounded connectivity and request-format checks, not quality benchmarks, full latency measurements, proof of
zero overage, or proof that every PAYG model is enabled. A successful response must be checked for usable output; an
HTTP 200 alone is insufficient.

PAYG Claude `claude-opus-5-5` returned `403 NO_ACTIVE_PACKAGE`, `remaining: 0`, `payg_excluded: true`, and exclusion
reason `claude_max_manual_delivery`. Its request format was capture-verified, but the route has no verified live
entitlement. Keep it disabled/quarantined; do not retry it through another paid route.

For future checks, use an ephemeral session and disable tools. Live PAYG calls require explicit authorization and a
hard budget:

```sh
# Configuration recognition only; no model request.
pi --list-models codefast

# Example request shape. Set CODEFAST_API_KEY through a secret mechanism first.
# Use only an authorized binding; --no-session avoids persisting the probe.
env -u PI_REASONING_LEVEL pi --no-session --no-tools \
  --model codefast-unlimited-openai/glm-5.4 --thinking max \
  --print 'Reply with exactly PI_UNLIMITED_MAX_OK'
```

## Router handoff

The accepted routing boundary is in [the decision log](decisions.md) and
[issue #62](https://github.com/eminogrande/router/issues/62):

1. Use verified unlimited capacity first.
2. Never silently fall back to PAYG. Paid fallback needs explicit opt-in, a model allowlist, and a hard budget.
3. Reserve worst-case paid cost before dispatch; fail closed on ambiguous entitlement or reservation state.
4. Keep retries inside the authorized pool and never replay a response after visible output or tool execution starts.
5. Forward/clamp reasoning per model, preserve thinking-signature rules, and make health checks route/model-specific.
6. Record only safe telemetry: logical route, pool, model, requested/effective effort, fallback/reservation state.

Direct model/entitlement measurements remain coordinated with
[issue #21](https://github.com/eminogrande/router/issues/21). Existing Codex/Nova behavior remains governed by
[issue #60](https://github.com/eminogrande/router/issues/60).

## Unlimited model benchmark (2026-12-15, verified)

Four unlimited models x both protocol bindings were benchmarked through Pi itself. Decisive round:
LiveCodeBench v6 hard split (24 problems: 12 LeetCode functional + 12 AtCoder stdin), official public +
50 sampled private tests, thinking=high, pass = all tests. Every model failed >=1 problem.

| Model | anthropic | openai | median wall s (A/O) |
|---|---|---|---|
| qwen4-max | 19/24 | 16/24 | 175 / 182 |
| deepseek-v4.1-flash-1017 | 18/24 | 19/24 | 101 / 119 |
| kimi-k3.1-pro | 15/24 | 17/24 | 222 / 207 |
| glm-5.4 | 7/24 | 7/24 | 357 / 182 |

All four models read images on both endpoints (rendered-PNG probe). Host config applied afterwards:
`input: ["text","image"]` and `maxTokens: 32000` on all 35 custom entries; default
`codefast-unlimited-anthropic/qwen4-max`. Pi `exit 1` token-limit deaths are counted as failures; the
32000 budget addresses the 16384 default that caused them. Runners, methodology, grader validation and
traps: [`bench/codefast-unlimited/`](../bench/codefast-unlimited/README.md). Post-budget-change
re-benchmark: UNVERIFIED (2026-12-15).
