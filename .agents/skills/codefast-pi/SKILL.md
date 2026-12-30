---
name: codefast-pi
description: Configure or repair a CodeFast route in Pi or in the router - per-API base URLs, package vs metered billing, live model discovery and thinking metadata. Use when choosing a CodeFast base URL, when a CodeFast model is missing or refused, or when checking whether a CodeFast model is entitled.
context: fork
---

# CodeFast in Pi

The runbook is [docs/CODEFAST-PI.md](../../../docs/CODEFAST-PI.md). Read it before changing a CodeFast base URL, a
billing class or a model list. The rules that matter most:

1. **The base URL picks the API family, not the billing pool.** Published bases (checked 2026-12-30): Open Source
   `https://api.codefast.app/open-source-api/v1`, Claude `https://api.codefast.app/claude-vertex-api`, Codex
   `https://api.codefast.app/codex-api/v1`, Composer `https://api.codefast.app/composer-api/v1`, Gemini
   `https://api.codefast.app/gemini-api/v1`, Grok `https://api.codefast.app/grok-api/v1`; the image, video, voice and
   decision bases are listed in the guide. `https://api.codefast.app/v1` answers the aggregate catalog and is not a
   published per-API base; the bare host is a web front door.
2. **Package vs metered.** Access comes either from a package (daily quota, monthly fixed-request, per-API balance,
   Unlimited Plan) or from the prepaid balance (PAYG; no package required). PAYG excludes account-delivery packages
   and monthly fixed-request packages. The account's mode and package decide the models and the price, not the path.
   The Unlimited Plan sells a day (24 h) or a week (7 days) of access with no daily or weekly request or token quota,
   only rate limits; it is not a quota package.
3. **Never pin a model list.** Discover it: `GET <base>/models` with the key, or the public
   `GET https://api.codefast.app/v1/models`, whose entries carry the `codefast_api_slug` of the API that serves each
   model. The list changes with mode and package.
4. **No secrets in the repo.** Use `CODEFAST_API_KEY` from the host's secret mechanism and `"apiKey":
   "${CODEFAST_API_KEY}"`; never a literal key in a file, a commit, an issue or a log.
5. **A `200` is not entitlement.** Unauthenticated probes only prove routing. Before enabling a route, verify the
   account's mode and package for that API family, and keep automatic PAYG off unless the operator asked for metered
   continuation. Quarantine only the confirmed `403 NO_ACTIVE_PACKAGE` / `payg_excluded` refusal for that exact
   account and route, and re-check it after an entitlement change (package activated or expired, mode switched, key
   replaced); a generic `403`, `401` or transport failure is not a permanent exclusion.
6. **Thinking metadata.** Custom Pi entries need `"reasoning": true` and a per-model `thinkingLevelMap` copied from
   Pi's installed catalogs; one map does not fit every model.
7. **Do not move router constants from a client guide.** Router-side bases live in `internal/providers/codefast.go`;
   a guide correction and a routing change are separate issues with separate reviews.

Sources of truth: <https://www.codefast.app/en/docs.md>, <https://www.codefast.app/en/packages.md>,
<https://www.codefast.app/en/modes.md>, <https://www.codefast.app/llms.txt>.
