# Changelog

Dated, factual changes. Verification boundaries are stated per entry; `UNVERIFIED` marks untested claims.

## 2026-12-22

- Context-overflow 400s now carry structured detail beside the unchanged "prompt is too long"
  message: a `context_overflow` object with the served model and provider, the served model's
  context window, the router's token estimate, the requested `max_tokens`, and the upstream's
  own token counts when it reported them. Rendered on every client surface (Anthropic, OpenAI
  chat, OpenAI Responses, Gemini, in-stream error frames) and added to the server log line for
  the context-window-exceeded class. Verified: `go test ./internal/proxy -run TestContextOverflowDetail`
  covers all six surfaces plus the negative case; `make precommit`, `make arch-ratchet`,
  `make inference-boundary` and `golangci-lint` on the changed packages pass locally (Debian,
  Go 1.26.12). UNVERIFIED: CI.

## 2026-12-15

- Added `bench/codefast-unlimited/`: reproducible live benchmark of the four CodeFast unlimited models
  on both protocol bindings (easy/hard custom rounds, HumanEval+ runner [aborted: saturated],
  LiveCodeBench v6 hard-split runner, vision probe, regrade tool, preserved results summary).
  Verified: graders validated against canonical/correct/wrong controls; 192 hard-split runs completed;
  vision 8/8. Datasets are downloaded at run time, not committed.
- `docs/decisions.md`: model-selection decision (qwen4-max/anthropic default), image-input +
  `maxTokens: 32000` host config, official-discriminating-benchmark methodology; deepseek/openai
  workhorse and glm-5.4 avoid recorded as findings, not decisions.
- `docs/CODEFAST-PI.md` + `README.md`: benchmark results table and pointers.
- Safety boundaries preserved: unlimited-only probes, no silent PAYG fallback, credentials read from
  host config at run time (never committed). UNVERIFIED: post-`maxTokens` re-benchmark conversion rate;
  single-run variance.
