# CodeFast unlimited model benchmark — 2026-12-15

Live comparison of the four CodeFast **unlimited** models on both protocol bindings
(`codefast-unlimited-anthropic`, `codefast-unlimited-openai`), run through Pi itself
(`pi --no-session --no-tools --mode json --print`) so wire payloads match real usage.
Models: `kimi-k3.1-pro`, `deepseek-v4.1-flash-1017`, `glm-5.4`, `qwen4-max`.

## Rounds

| Round | Script | Task | Thinking | Discrimination |
|---|---|---|---|---|
| 1 | `bench_easy.py` | top-k frequent + expression evaluator | low / high | none (all 100%) — speed only |
| 2 | `bench_hard.py` | strict RFC-8259 JSON parser (57 tests) + DPLL SAT (17 tests) | max | partial |
| 3 | `bench_humaneval.py` | HumanEval+ 164 official problems | low | **saturated — aborted** |
| 4 | `bench_livecodebench.py` | LiveCodeBench v6 **hard** split, 24 problems | high | **decisive** |
| — | `vision_probe.py` | read rendered "42" PNG | none | all 4 models see images on both endpoints |

Operator requirement: a benchmark where **every model fails at least one problem**.
Only round 4 satisfies it (fails per combo: 5–17).

## Run

```sh
# datasets (not committed; large):
curl -L -o lcb_v6.jsonl https://huggingface.co/datasets/livecodebench/code_generation_lite/resolve/main/test6.jsonl
curl -L -o humanevalplus.jsonl https://huggingface.co/datasets/evalplus/humanevalplus/resolve/main/test.jsonl
python3 -m venv venv && venv/bin/pip install numpy   # HumanEval+ tests need numpy
export CF_BENCH_PY=$PWD/venv/bin/python               # grading interpreter
export CF_BENCH_DIR=$PWD                              # outputs land here, NOT /tmp
python3 bench_livecodebench.py                        # resumes from results_lcb.json
```

Credentials are read at runtime from `~/.pi/agent/models.json` (never embedded).
Unlimited pool only; no PAYG fallback (see `docs/CODEFAST-PI.md` spend-safety rules).

## Verified results (2026-12-15)

LiveCodeBench v6 hard, pass = ALL official public + 50 sampled private tests, thinking=high:

| Model | anthropic | openai | median wall s (A/O) | dominant failure |
|---|---|---|---|---|
| qwen4-max | **19/24** | 16/24 | 175 / 182 | wrong-answer; openai 7 token-limit deaths |
| deepseek-v4.1-flash-1017 | 18/24 | **19/24** | **101 / 119** | token-limit 4/3 |
| kimi-k3.1-pro | 15/24 | 17/24 | 222 / 207 | wrong-answer; slowest |
| glm-5.4 | 7/24 | 7/24 | 357 / 182 | token-limit 8/12 — avoid |

`arc190_a`, `arc192_b`, `arc196_d` failed ≥7/8 combos. Round 1: qwen4-max fastest
(3.2s easy / 16s hard). Round 2: all perfect except deepseek-openai integer corruption
(52/57) and glm-anthropic budget exhaustion. `results-summary.json` preserves all numbers.

## Grader validation (mandatory before trusting scores)

- HumanEval+: 164/164 canonical solutions pass (numpy venv, tests via file — they exceed argv limits).
- LiveCodeBench: hand-written correct solutions pass all official tests on one functional
  (`3708`, 34 tests) and one stdin (`abc387_b`, 43 tests) problem; a wrong-solution control fails.
- Round 2 expectations checked against known answers (C5 odd cycle IS 3-colorable; K4/K5 are not).

## Traps learned

- Pi `exit 1` + "reached its output token limit" = model spent the whole output budget on
  thinking. Pi's custom-model default `maxTokens` is 16384; host now sets 32000. Counted as failure.
- Custom Pi models need `"input": ["text","image"]` before Pi will attach images (host now sets it).
- String-replace graders: replace longer tokens first or use unique `@@TOKENS@@`
  (`VALID_JSON` is a substring of `INVALID_JSON` — silently corrupted the harness once).
- Keep artifacts under `$HOME`: `/tmp` cleanup wiped the first run's raw outputs.
- `pkill -f <pattern>` matches your own shell's command line; use `pkill -f "name_[x]"`.

## UNVERIFIED

- Single run per combo (no variance estimate); private tests sampled (50), not exhaustive.
- Post-`maxTokens: 32000` re-benchmark not yet run; budget-death conversion rate unknown.
- Zero-overage entitlement not independently re-confirmed this session.
