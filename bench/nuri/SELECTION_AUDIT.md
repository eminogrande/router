# Auto selection and missing-domain audit

Created: 2026-12-30
Last edited: 2026-12-30

## Reproduce

```sh
sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --write-evidence
sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --json > bench/nuri/evidence/selection_audit.json
sidecars/nuri-scorer/.venv/bin/python -m pytest -q bench/nuri/tests/test_selection_audit.py
```

Offline, feature-only embeddings; 300 frozen holdout prompts then eight Go tasks; no live route was observed.
`--json` writes the full report, including every per-turn candidate factor, to stdout; the redirected JSON remains untracked.
Decision rows and `baseline.accounting` are simulated replay bookkeeping, not serving or credential evidence. `planned_binding` is not an actual serving route, and no credentials or live inference are used.

## Domain classification

Holdout: `{"coding": 94, "general": 157, "reasoning": 24, "tools": 25}`. Go tasks: `{"coding": 6, "tools": 2}`.
Schema-only tool definitions produce `tools` before coding text is examined. #442 owns classifier changes.

## Candidate evidence

| catalog ID | revision | binding | profile | domain | value | state | grades | freshness |
|---|---|---|---|---|---:|---|---:|---|
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash | coding | 0.996667 | unverified | unknown | unknown |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash | reasoning | 0.387500 | unverified | unknown | unknown |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash | tools | 0.791667 | aggregate_fallback | unknown | unknown |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash | general | 0.985000 | unverified | unknown | unknown |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash-1214 | coding | 0.620000 | default | unknown | unknown |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash-1214 | reasoning | 0.620000 | default | unknown | unknown |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash-1214 | tools | 0.620000 | default | unknown | unknown |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | codefast_unlimited_openai | deepseek/deepseek-v4.1-flash-1214 | general | 0.620000 | default | unknown | unknown |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | codefast_unlimited_openai | moonshotai/kimi-k3.1 | coding | 0.866667 | unverified | unknown | unknown |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | codefast_unlimited_openai | moonshotai/kimi-k3.1 | reasoning | 0.330000 | unverified | unknown | unknown |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | codefast_unlimited_openai | moonshotai/kimi-k3.1 | tools | 0.710000 | aggregate_fallback | unknown | unknown |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | codefast_unlimited_openai | moonshotai/kimi-k3.1 | general | 1.000000 | unverified | unknown | unknown |
| qwen/qwen4-max | qwen4-max | codefast_unlimited_openai | qwen/qwen4-max | coding | 0.970000 | unverified | unknown | unknown |
| qwen/qwen4-max | qwen4-max | codefast_unlimited_openai | qwen/qwen4-max | reasoning | 0.450000 | unverified | unknown | unknown |
| qwen/qwen4-max | qwen4-max | codefast_unlimited_openai | qwen/qwen4-max | tools | 0.793333 | aggregate_fallback | unknown | unknown |
| qwen/qwen4-max | qwen4-max | codefast_unlimited_openai | qwen/qwen4-max | general | 0.950000 | unverified | unknown | unknown |
| z-ai/glm-5.4 | glm-5.4 | codefast_unlimited_openai | z-ai/glm-5.4 | coding | 0.978333 | unverified | unknown | unknown |
| z-ai/glm-5.4 | glm-5.4 | codefast_unlimited_openai | z-ai/glm-5.4 | reasoning | 0.485000 | unverified | unknown | unknown |
| z-ai/glm-5.4 | glm-5.4 | codefast_unlimited_openai | z-ai/glm-5.4 | tools | 0.805000 | aggregate_fallback | unknown | unknown |
| z-ai/glm-5.4 | glm-5.4 | codefast_unlimited_openai | z-ai/glm-5.4 | general | 0.925000 | unverified | unknown | unknown |

## Baseline wins by domain

Replayed on 2026-12-30 with #534 (conservative cold-start prior extended to the `medium` band,
plus measured-latency / sample-depth guards on price-only near-ties). The guards change no baseline
winner on this pool; the medium-band prior does. The pre-#534 replay is recorded in git history.
Per-turn `selection_reason` values mirror the scorer's capped ranking quality, cold-start prior and
guarded near-tie set: a prior-capped newcomer is explained as losing ranking, and a candidate the
sample-depth or measured-latency guard excludes from the price tie as losing to that guard.

| model | domains |
|---|---|
| deepseek/deepseek-v4.1-flash | `{"coding": 28, "general": 53}` |
| deepseek/deepseek-v4.1-flash-1214 | `{"reasoning": 2}` |
| moonshotai/kimi-k3.1 | `{"general": 70, "tools": 27}` |
| qwen/qwen4-max | `{"coding": 23, "general": 31, "reasoning": 5}` |
| z-ai/glm-5.4 | `{"coding": 49, "general": 3, "reasoning": 17}` |

## In-memory sensitivity

Target `deepseek/deepseek-v4.1-flash-1214` baseline wins: `{"reasoning": 2}` (was `{"reasoning": 24}` before #534).
The target has no pool row, and all 24 frozen reasoning turns sit at difficulty 0.425-0.43 (medium band), so the
extended cold-start prior caps the unmeasured revision below the measured pool rows on 22 of them.
With coding substituted as 1.0 only in memory: `{"coding": 24, "reasoning": 24}` (unchanged: the target then
carries a measured value, so no cold-start prior applies).
Changed winners: 155. This is sensitivity, not a calibrated score.

## Identity probes

Two revisions: `['deepseek-v4.1-flash-1017', 'deepseek-v4.1-flash-1214']`.
Ambiguous response alias: `ambiguous_response_alias`; no sharing.
Verified equivalent synthetic alias: `verified_equivalent_alias`; provider, build and settings attested.
Absent tier default: 0.760; explicitly unknown/new endpoint default: 0.620.

## Incremental evaluation queue

| catalog ID | revision | domain | reasons | action |
|---|---|---|---|---|
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | coding | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | general | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | reasoning | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| deepseek/deepseek-v4.1-flash | deepseek-v4.1-flash-1017 | tools | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | coding | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | general | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | reasoning | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| deepseek/deepseek-v4.1-flash-1214 | deepseek-v4.1-flash-1214 | tools | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | coding | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | general | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | reasoning | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| moonshotai/kimi-k3.1 | kimi-k3.1-pro | tools | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| qwen/qwen4-max | qwen4-max | coding | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| qwen/qwen4-max | qwen4-max | general | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| qwen/qwen4-max | qwen4-max | reasoning | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| qwen/qwen4-max | qwen4-max | tools | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |
| z-ai/glm-5.4 | glm-5.4 | coding | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| z-ai/glm-5.4 | glm-5.4 | general | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| z-ai/glm-5.4 | glm-5.4 | reasoning | freshness_unknown, grade_count_unavailable | verify_existing_quality_evidence |
| z-ai/glm-5.4 | glm-5.4 | tools | freshness_unknown, grade_count_unavailable, missing_domain_skill | measure_domain_skill |

## Missing evidence and limitations

- No valid grade counts or measurement timestamps are stored in the frozen pool; freshness and grade_count are unknown, not stale.
- No offline input verifies the actual served response identity or inference settings; planned binding is not actual serving route.
- No measured latency is available for these bindings; speed_score is a profile input, not a new latency observation.
- No verified evidence permits sharing the synthetic dated build's coding score with the unmeasured catalog revision.
- Offline scorer replay demonstrates selection sensitivity, not answer quality or live traffic.
- Domain labels come from the current classifier; schema-only tools are classified before text. See #442 for classification effects.
- The sensitivity substitution changes memory only and does not justify a score.
