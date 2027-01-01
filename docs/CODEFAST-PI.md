# CodeFast + Pi: per-API base URLs, billing classes and thinking levels

**Status (2026-12-30):** the base URLs, billing classes and discovery steps below were re-read from CodeFast's
public documentation and probed live on 2026-12-30. Sources: [docs](https://www.codefast.app/en/docs)
(markdown: <https://www.codefast.app/en/docs.md>), [packages](https://www.codefast.app/en/packages),
[Claude API Balance](https://www.codefast.app/en/packages/claude-vertex-api),
[Open Source API Balance](https://www.codefast.app/en/packages/open-source-api),
[Unlimited Plan](https://www.codefast.app/en/packages/unlimited-plan), [modes](https://www.codefast.app/en/modes),
[llms.txt](https://www.codefast.app/llms.txt). The docs live under `www.codefast.app`; `docs.codefast.app` did not
resolve on 2026-12-30.

The corresponding router Auto integration is **proposed, not implemented or deployed**. Track it in
[issue #62](https://github.com/eminogrande/router/issues/62). This document does not enable spending, change a
subscription, or modify the existing Codex/Nova routes.

## Where the truth lives

CodeFast prices, model lists and access rules move per API family, per account mode and per package. The published
documents are the only authority; this file records what was published on 2026-12-30 and how to re-check it.

| Fact | Published source |
| --- | --- |
| Base URL per API family | `/en/docs` |
| Which models a mode serves | `/en/modes`, plus `<base>/models` for the account |
| Package vs PAYG rules | `/en/packages` FAQ |
| Unlimited Plan scope and limits | `/en/packages/unlimited-plan` |

## Base URLs

The base URL selects the API family. The billing pool is selected in the account (mode and package), not by the
path. Pin the HTTPS host and the exact path, reject userinfo/query/fragment overrides, and never log the credential.

| API family | Protocol | Base URL | Access class | Published? |
| --- | --- | --- | --- | --- |
| Open Source API | `openai-completions` (also OpenAI Responses and Anthropic-compatible messages) | `https://api.codefast.app/open-source-api/v1` | metered (PAYG from balance) or Open Source API Balance package | yes |
| Claude API | `anthropic-messages` | `https://api.codefast.app/claude-vertex-api` | metered (PAYG) or Claude API Balance package; account-delivery packages are excluded from PAYG | yes |
| Codex API | `openai-responses` | `https://api.codefast.app/codex-api/v1` | Codex daily-quota package, or PAYG where supported | yes |
| Composer API | `openai-completions` or `anthropic-messages` | `https://api.codefast.app/composer-api/v1` | Composer daily-quota package, or PAYG where supported | yes |
| Gemini API | `google-generative-ai` | `https://api.codefast.app/gemini-api/v1` | Gemini balance package, or PAYG where supported | yes |
| Grok API | `openai-completions` | `https://api.codefast.app/grok-api/v1` | Grok daily-quota package, or PAYG where supported | yes |
| Image, GPT Image 2, Nano Banana 3, Video, Grok Imagine, Voice, Decision | per API | see `/en/docs` | package, or PAYG where supported | yes |
| Unlimited Plan | `openai-completions` / `anthropic-messages` | `https://api.codefast.app/core/packages/unlimited/v1` and `https://api.codefast.app/core/packages/unlimited` (the paths the router uses) | package only: a day (24 h) or a week (7 days) of access with no daily or weekly request or token quota, only rate limits (5 concurrent requests, 35 requests per minute, 700,000 tokens per minute); whether PAYG may continue on top is not stated in the published pages | **no** - not published; verify before use |

Notes:

- `https://api.codefast.app/v1` is not a published per-API base. `GET https://api.codefast.app/v1/models` answers
  `200` with the whole catalog and a `codefast_api_slug` per model, and that slug names the API family that serves
  the model. Use it for discovery, not as a client base.
- The bare host `https://api.codefast.app` is a web front door (`GET /models` answers `401 TURNSTILE_REQUIRED`). A
  `200` from `/v1/models` on the bare host is the aggregate catalog, not evidence of a documented chat or messages
  route there.
- This guide used `https://api.codefast.app/v1` and `https://api.codefast.app` for its two metered rows until
  2026-12-30. Both are replaced above by the published per-API bases.
- The Unlimited Plan page states that the package base URL accepts OpenAI Chat Completions (`/v1/chat/completions`),
  OpenAI Responses (`/v1/responses`) and Anthropic Messages (`/v1/messages`) requests, but does not publish the path.
  Verify the path with your own key before relying on it.

## Package (subscription-style) vs metered (PAYG)

Published rules from the packages FAQ and the modes guide:

- **Package access** comes as a daily-quota package, a monthly fixed-request package, a non-expiring per-API balance
  package (Claude API Balance, Open Source API Balance, Decision, Gemini, Voice) or the Unlimited Plan. The package
  sets the duration, the allowance and the model scope: the daily-quota and fixed-request packages meter requests, the
  balance packages meter tokens from a balance, and the Unlimited Plan sells a day (24 h) or a week (7 days) of access
  with no daily or weekly request or token quota, only rate limits (5 concurrent requests, 35 requests per minute,
  700,000 tokens per minute).
- **Metered (PAYG)** is charged from the prepaid balance. "No package is required for pay-as-you-go usage", and the
  PAYG unit price matches the package price.
- **PAYG exclusions**: "PAYG is available on supported APIs. Account-delivery packages and monthly fixed-request
  packages are excluded." A package activated by an administrator is an account-delivery package. On 2026-12-15 one
  account's Claude route answered `403 NO_ACTIVE_PACKAGE` with `payg_excluded: true` and exclusion reason
  `claude_max_manual_delivery`; that is a dated observation about one account and one route, not a rule about every
  `403`.
- **Automatic PAYG**: a package can keep charging the balance after its allowance runs out. Keep that switch off
  unless the operator asked for metered continuation.
- **A mode is the route**: the mode is an account setting per API. The key and the base URL stay the same; the
  price, the billing type and the model list change with the mode. Switching a mode changes which models that base
  URL serves.

So the base URL picks the API family and the mode plus the package decide the models, the price and whether PAYG is
allowed. Never treat "the base URL answered" as entitlement.

## Model discovery (no fixed list)

The model list changes with the mode, the package and the catalog. Do not pin it in a guide, a config or a commit.
Ask the account:

```sh
# Public, unauthenticated aggregate catalog: every model plus the API family that serves it.
curl -sS https://api.codefast.app/v1/models | jq -r '.data[] | [.id, .codefast_api_slug] | @tsv'

# The models your account's current mode serves, for one API family.
curl -sS -H "Authorization: Bearer $CODEFAST_API_KEY" \
  https://api.codefast.app/open-source-api/v1/models | jq -r '.data[].id'
```

Take the key from the environment or a secret manager, never from a literal key in a file, a commit, an issue or
shell history. Write only the models your mode serves into Pi's `models.json`, and re-run discovery whenever a mode
or a package changes.

## Pi configuration

For a new Pi installation, put the existing key in `CODEFAST_API_KEY` through the host's secret mechanism and use
`"apiKey": "${CODEFAST_API_KEY}"` in each custom provider. Keep `models.json` at mode `0600` if it contains a literal
key instead. Do not copy a literal key into documentation, issues, shell history, or source control.

```json
{
  "providers": {
    "codefast-openai": {
      "baseUrl": "https://api.codefast.app/open-source-api/v1",
      "api": "openai-completions",
      "apiKey": "${CODEFAST_API_KEY}",
      "models": [{ "id": "<model-id-from-discovery>", "reasoning": true }]
    },
    "codefast-claude": {
      "baseUrl": "https://api.codefast.app/claude-vertex-api",
      "api": "anthropic-messages",
      "apiKey": "${CODEFAST_API_KEY}",
      "models": [{ "id": "<model-id-from-discovery>", "reasoning": true }]
    }
  }
}
```

Provider ids are local names you choose. Renaming them does not migrate historical session references: if an old
session names a removed custom provider id, select one of the current ids with `/model`; do not rewrite historical
session JSONL for a rename.

## Thinking metadata

Custom model entries need `"reasoning": true`; an ID-only custom entry defaults to non-reasoning and does not expose
Pi's normal thinking controls. Copy model-specific metadata from Pi's installed catalogs instead of applying one map
to every model. `thinkingLevelMap` values are provider effort strings; `null` hides an unsupported level.

```json
{
  "id": "<model-id-from-discovery>",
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

Dated observations from the local Pi `1.10.0` check on 2026-12-15, not a current catalog: one Kimi entry clamped
`off` to `low`; one Qwen4 Max entry clamped `max` to its native `xhigh`; the Anthropic Messages entry for Kimi used
`"compat": {"forceAdaptiveThinking": true}` because Pi's model metadata required it. Do not blindly enable adaptive
thinking for every Anthropic-compatible model.

Set the startup default in Pi's `settings.json`, not a permanent environment override:

```json
{
  "defaultProvider": "codefast-openai",
  "defaultModel": "<model-id-from-discovery>",
  "hideThinkingBlock": false,
  "defaultThinkingLevel": "max"
}
```

`defaultThinkingLevel` affects new sessions; `/thinking low` and `pi --thinking low` remain request/session controls.
An inherited `PI_REASONING_LEVEL=off` can mask the configured default in an existing process. Restart Pi or select
`/thinking max`; unset the inherited variable for verification rather than forcing a new global override.

Only the custom CodeFast entries need this metadata repair. Built-in Google/Gemini, Anthropic, and other providers
already carry their own standard thinking configuration and must remain unchanged.

## Verification evidence

Public, unauthenticated probes on 2026-12-30 (`curl -sS -o /dev/null -w '%{http_code}' <url>`):

| URL | Status | What it proves |
| --- | --- | --- |
| `https://api.codefast.app/v1/models` | `200` | aggregate catalog; 91 entries, each with `codefast_api_slug` |
| `https://api.codefast.app/open-source-api/v1/models` | `401 API_KEY_REQUIRED` | the published Open Source base is routed |
| `https://api.codefast.app/claude-vertex-api/v1/models` | `401 API_KEY_REQUIRED` | the published Claude base is routed |
| `https://api.codefast.app/codex-api/v1/models` | `401 API_KEY_REQUIRED` | the published Codex base is routed |
| `https://api.codefast.app/core/packages/unlimited/v1/models` | `401 INVALID_API_KEY` | the router's Unlimited Plan path still routes; the path itself is not published |
| `https://api.codefast.app/models` | `401 TURNSTILE_REQUIRED` | the bare host is a web front door, not a catalog API |
| `https://api.codefast.app/open-source-api/v1/does-not-exist-xyz` (2026-12-31) | `401 API_KEY_REQUIRED` | the per-API prefix is fronted by one auth gate that answers `401` for any path, including an unknown one |
| `https://api.codefast.app/claude-vertex-api/v9/models` (2026-12-31) | `401 API_KEY_REQUIRED` | same for the Claude prefix |

A `401` proves only that an auth gate fronts the path prefix, not that a `/models` route exists behind it, not
entitlement, and not that a chat or messages path on that URL is documented. Neither the Open Source nor the Claude
API publishes a `/models` endpoint; only the Gemini package page does. A listing on those two surfaces is an
inferred discovery method, and a `403` from it is answered after key validation. The machine code of the production
`403` and its cause are unverified until a discovery run reports it (`upstream_code` in
`GET /internal/v1/model-discovery` and in the discovery findings). A code names what the gateway refused on that one
request; no code on its own establishes why, and none is evidence that a chat or messages request on that base would
be refused. Codes such as `NO_ACTIVE_PACKAGE` or `INSUFFICIENT_WALLET_BALANCE` are a reason to check that account's
mode, package and balance for that API on the Modes and package pages, not a finding; `FORBIDDEN` or
`MODEL_NOT_INCLUDED` do not by themselves show that the listing method is the cause either. The public aggregate
catalog `GET https://api.codefast.app/v1/models`, filtered by `codefast_api_slug`, is only a best-effort fallback
for learning which ids an API family serves: it answers without a key, so it is never an entitlement test and never
evidence that this account is served on a route. A failed listing changes no serving: it never enters the entitlement
cooldown and never retires a binding. An authenticated check needs the operator's key, an authorized budget and an
explicit request.

The local Pi checks of 2026-12-15 (Pi `1.10.0`, capture-only plus bounded live probes) established the request shapes
and the clamping behavior quoted above, and direct low/max probes returned HTTP 200 for the models that account could
use at that time. Those are bounded connectivity and request-format checks, not quality benchmarks, not full latency
measurements, not proof of zero overage and not proof that any model is enabled today. A successful response must be
checked for usable output; an HTTP 200 alone is insufficient.

For future checks, use an ephemeral session and disable tools. Live PAYG calls require explicit authorization and a
hard budget:

```sh
# Configuration recognition only; no model request.
pi --list-models codefast

# Example request shape. Set CODEFAST_API_KEY through a secret mechanism first.
# Use only an authorized binding; --no-session avoids persisting the probe.
env -u PI_REASONING_LEVEL pi --no-session --no-tools \
  --model codefast-openai/<model-id-from-discovery> --thinking max \
  --print 'Reply with exactly PI_OK'
```

## Entitlement and quarantine

- A route is enabled only after the account's mode and package are verified for that API family. A model list is not
  entitlement, and a metered request is not proof that a package covers it.
- Quarantine a route only on a structured refusal of that exact account and route: `403 NO_ACTIVE_PACKAGE` with
  `payg_excluded: true` and an exclusion reason, as observed on 2026-12-15 on one account's Claude route
  (`claude_max_manual_delivery`, an account-delivery package, which the published FAQ excludes from PAYG). The fork
  removed that route entirely on 2027-01-01 (#625), so the observation is history and no longer a live quarantine.
- That quarantine is not permanent. Re-check the route after an entitlement change (a package activated or expired, a
  mode switched, a key replaced) before serving it again, and record the result on the issue.
- A generic `403`, `401` or transport failure is not an exclusion and does not quarantine a route permanently. Report
  it with the response body and re-check it; do not mark it excluded, and never silently retry a refused entitlement
  through another paid route.
- Keep package allowances bounded and automatic PAYG off unless the operator asked for metered continuation.

## Router handoff

The accepted routing boundary is in [the decision log](decisions.md) and
[issue #62](https://github.com/eminogrande/router/issues/62):

1. Use verified unlimited capacity first.
2. Never silently fall back to PAYG. Paid fallback needs explicit opt-in, a model allowlist, and a hard budget.
3. Reserve worst-case paid cost before dispatch; fail closed on ambiguous entitlement or reservation state.
4. Keep retries inside the authorized pool and never replay a response after visible output or tool execution starts.
5. Forward/clamp reasoning per model, preserve thinking-signature rules, and make health checks route/model-specific.
6. Record only safe telemetry: logical route, pool, model, requested/effective effort, fallback/reservation state.

Router-side base URLs live in `internal/providers/codefast.go` and are changed separately from this document. As of
2026-12-31 the router's metered (PAYG) route uses the published per-API base `https://api.codefast.app/open-source-api/v1`
for `codefast_payg_openai`; it no longer names the retired aggregate-catalog `https://api.codefast.app/v1` or the bare host
`https://api.codefast.app`, and `ValidateCodeFastBaseURL` rejects both. The Unlimited routes keep their own pinned
`https://api.codefast.app/core/packages/unlimited*` paths and pool, and the PAYG route stays explicit-model only
(`ForceModelOnly`) with no Auto or sponsorship change.

As of 2027-01-01 (#625) the fork no longer carries the proprietary PAYG route `codefast_payg_anthropic` on
`https://api.codefast.app/claude-vertex-api`. That route served closed-source Claude models from the prepaid balance, so
it is gone from the provider registry, from the catalog and from the deployment's provider registration, and the
lifecycle actor no longer follows its listings (`config/nuri-lifecycle.json` lists it under `skip_providers`). The name
stays retired in `internal/providers/retired.go`, like `makora`, so a stored exclusion entry or a stale credential key
that names it is filtered instead of acted on. Both Unlimited accounts and the open-model PAYG route are unchanged: `codefast_payg_openai`
still serves `deepseek/deepseek-v4.1-flash`, `moonshotai/kimi-k3.1` and `qwen/qwen4-max` on an explicit model choice
only, and `CODEFAST_API_KEY` / `CODEFAST_API_KEY_2` keep their four Unlimited routes. The Codex and Nova channels are
untouched. Rollback is a revert of the removal commit: it restores the provider constant, the catalog binding builder,
the registration entry and the `curated_providers` policy entry.

### Optional second Unlimited account (`CODEFAST_API_KEY_2`)

Setting `CODEFAST_API_KEY_2` enables two sibling routes, `codefast_unlimited_openai_2` and
`codefast_unlimited_anthropic_2`, on the same pinned Unlimited endpoints and in the same included pool as the
primaries. Their bindings are appended after every existing binding of each included model, so no existing binding
index or walk order changes. While the variable is unset the siblings are not deployment-keyed and are never called.
A `403` package refusal or a `429` on the primary routes fails over to them; the turn is billed once against the
route that served it. No PAYG route joins that walk. Set the variable only for an account whose Unlimited package is
verified active: a non-entitled second key is refused per attempt and re-checked on the next turn, exactly like the
primary, and nothing cools it permanently.

Direct model/entitlement measurements remain coordinated with
[issue #21](https://github.com/eminogrande/router/issues/21). Existing Codex/Nova behavior remains governed by
[issue #60](https://github.com/eminogrande/router/issues/60).

## Unlimited model benchmark (2026-12-15, dated)

Dated measurement, not a current catalog: the models, their modes and their prices change, so re-run the benchmark
before quoting these numbers. Four unlimited models x both protocol bindings were benchmarked through Pi itself.
Decisive round: LiveCodeBench v6 hard split (24 problems: 12 LeetCode functional + 12 AtCoder stdin), official public +
50 sampled private tests, thinking=high, pass = all tests. Every model failed >=1 problem.

| Model | anthropic | openai | median wall s (A/O) |
|---|---|---|---|
| qwen4-max | 19/24 | 16/24 | 175 / 182 |
| deepseek-v4.1-flash-1017 | 18/24 | 19/24 | 101 / 119 |
| kimi-k3.1-pro | 15/24 | 17/24 | 222 / 207 |
| glm-5.4 | 7/24 | 7/24 | 357 / 182 |

All four models read images on both endpoints (rendered-PNG probe). Host config applied afterwards:
`input: ["text","image"]` and `maxTokens: 32000` on all 35 custom entries; default
`codefast-unlimited-anthropic/qwen4-max` (the local provider names of that day's Pi configuration). Pi `exit 1`
token-limit deaths are counted as failures; the 32000 budget addresses the 16384 default that caused them. Runners,
methodology, grader validation and traps: [`bench/codefast-unlimited/`](../bench/codefast-unlimited/README.md).
Post-budget-change re-benchmark: UNVERIFIED (2026-12-15).
