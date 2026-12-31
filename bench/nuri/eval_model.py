#!/usr/bin/env python3
"""Evaluate open models, calibrate domain skills, and prove router promotion.

The live path sends candidate answers through three open-model judges and uses
the median of the valid scores. Judge failures are collected independently: an
answer that arrived stays a success, and fewer valid scores than the configured
minimum leave it ungraded instead of scoring it zero. ``--dry-run`` is
deterministic and performs no network I/O. Router credentials come only from
WEAVE_ROUTER_KEY and are never reported.
"""

from __future__ import annotations

import argparse
import asyncio
import hashlib
import json
import math
import os
import re
import statistics
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid
from collections import Counter, defaultdict
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Dict, List, Mapping, Optional, Sequence, Set, Tuple
from urllib.parse import urlsplit, urlunsplit

import yaml

try:
    from .latency import (
        RequestError,
        balanced_sample,
        load_prompts,
        summarize_latencies,
    )
except ImportError:  # Direct execution: python3 bench/nuri/eval_model.py
    from latency import (
        RequestError,
        balanced_sample,
        load_prompts,
        summarize_latencies,
    )

AUTO_MODEL = "weave-auto"
AUTO_MODELS = frozenset((AUTO_MODEL, "auto"))
DEFAULT_URL = "http://127.0.0.1:8080/v1/chat/completions"
DEFAULT_CONFIG = Path(__file__).resolve().parents[2] / "config" / "nuri-models.yaml"
DEFAULT_PROMPTS = Path(__file__).resolve().parent / "holdout" / "prompts.jsonl"
DEFAULT_JUDGE_MODELS = (
    "moonshotai/kimi-k3.1",  # CodeFast: kimi-k3.1-pro
    "minimax/minimax-m4",  # MiniMax: MiniMax-M4
    "deepseek/deepseek-v4.1-flash",  # CodeFast: deepseek-v4.1-flash-1017
)
# #421: the termination strings that count as a normally stopped answer or
# judge output. Anything else - a length limit, a content filter, a missing
# reason - is incomplete evidence and never promotes.
ACCEPTED_STOP_REASONS = ("stop", "end_turn")


class JudgeIdentityError(RequestError):
    """A judge answered from a model other than the one requested."""


DOMAINS = ("coding", "reasoning", "tools", "general")
CATEGORY_DOMAINS = {
    "quick_edit": "coding",
    "bug_fix": "coding",
    "api_wiring": "coding",
    "sql_query": "coding",
    "test_writing": "coding",
    "multi_step_refactor": "coding",
    "concurrency_debugging": "coding",
    "tool_session": "tools",
    "distributed_systems_design": "reasoning",
    "security_audit": "reasoning",
}
QUALITY_COST_FORMULA = "mean_quality / (1 + 1000 * mean_cost_usd)"
# Difficulty bands (#437, #455). The lifecycle's difficulty centre needs
# MIN_BAND_SAMPLES graded prompts in each band, so its measurement sample
# (#384) plans every domain and every band instead of rounding tiers.
EASY_BAND = (0.0, 0.45)
MID_BAND = (0.45, 0.70)
HARD_BAND = (0.70, 1.0)
BAND_ORDER = ("easy", "mid", "hard")
MIN_BAND_SAMPLES = 2
SAMPLING_MODES = ("balanced", "coverage")


def difficulty_band(difficulty: float) -> str:
    """The #437 band of a ``target_difficulty`` in [0, 1]."""
    if difficulty < EASY_BAND[1]:
        return "easy"
    if difficulty < HARD_BAND[0]:
        return "mid"
    return "hard"


def load_config(path: Path) -> dict[str, Any]:
    payload = yaml.safe_load(path.read_text(encoding="utf-8"))
    if not isinstance(payload, dict) or not isinstance(payload.get("models"), dict):
        raise ValueError("model config must contain a models mapping")
    if not payload["models"]:
        raise ValueError("model config must not be empty")
    return payload


def enabled_models(config: Mapping[str, Any]) -> list[str]:
    models = config.get("models") or {}
    return [
        model
        for model, raw in models.items()
        if isinstance(model, str) and isinstance(raw, Mapping) and raw.get("enabled") is not False
    ]


def prompt_domain(prompt: Mapping[str, Any]) -> str:
    category = str(prompt.get("category") or "")
    if category in CATEGORY_DOMAINS:
        return CATEGORY_DOMAINS[category]
    text = " ".join(
        str(message.get("content") or "")
        for message in prompt.get("messages") or []
        if isinstance(message, Mapping) and message.get("role") == "user"
    ).lower()
    if re.search(r"```|\b(?:code|debug|bug|refactor|function|python|sql|api|testing)\b", text):
        return "coding"
    if re.search(r"\b(?:reasoning|prove|analyze|design|tradeoffs|optimize)\b", text):
        return "reasoning"
    return "general"


def evaluation_sample(prompts: Sequence[dict], limit: int) -> list[dict]:
    """Interleave categories within each tier for short runs, keeping full replays stable."""
    if limit < len(prompts):
        counts = Counter()
        ordered = []
        for prompt in prompts:
            key = (prompt.get("expected_tier"), prompt.get("category"))
            ordered.append((counts[key], prompt))
            counts[key] += 1
        prompts = [prompt for _, prompt in sorted(ordered, key=lambda pair: pair[0])]
    return balanced_sample(prompts, limit)


def coverage_targets(limit: int) -> Dict[str, int]:
    """Per-domain target for a budget of ``limit`` prompts.

    Every domain gets a share once the budget can hold one prompt each; a
    smaller budget covers the first ``limit`` domains in ``DOMAINS`` order.
    """
    if limit >= len(DOMAINS):
        base, extra = divmod(limit, len(DOMAINS))
        return {domain: base + (1 if index < extra else 0) for index, domain in enumerate(DOMAINS)}
    return {domain: (1 if index < limit else 0) for index, domain in enumerate(DOMAINS)}


def _canonical_row(row: Mapping[str, Any]) -> str:
    return json.dumps(row, sort_keys=True, default=str)


def _band_of(prompt: Mapping[str, Any]) -> Optional[str]:
    """The #437 band of a prompt, or ``None`` when it carries no usable label.

    The numeric bounds are compared before any float conversion: a huge int
    such as ``10 ** 400`` overflows ``math.isfinite`` and ``float()``, and a
    label that is not in [0, 1] is unlabelled, never an exception.
    """
    raw = prompt.get("target_difficulty")
    if isinstance(raw, bool) or not isinstance(raw, (int, float)):
        return None
    if raw != raw:  # NaN: every comparison below is false for it.
        return None
    if raw < 0 or raw > 1:
        return None
    return difficulty_band(float(raw))


def coverage_sample(prompts: Sequence[dict], limit: int) -> Tuple[List[dict], Dict[str, Any]]:
    """Plan a deterministic sample that covers every domain and difficulty band.

    Returns the selected prompts in id order and the plan. The budget is
    ``min(limit, unique prompts)`` and never repeats a prompt id. A prompt id
    that appears twice with different rows is a fixture error, not an
    order-dependent choice, and raises ``ValueError``; identical duplicate
    rows count once. A prompt without a nonempty id is a ``ValueError``.

    Labelled prompts (a ``target_difficulty`` in [0, 1]) are always spent
    before any unlabelled one, across every domain, so an unlabelled row never
    stands in for a domain shortfall while a labelled option exists anywhere.
    One counting pass fixes how many prompts each band and domain cell takes,
    and each cell then takes its prompts at evenly spaced positions across the
    cell's difficulty range, so an equally graded sample is not biased toward
    the easiest prompts of a band. Each pick goes, in order, to:

    1. a domain nothing has covered yet, so all four domains are covered from
       limit 4 whenever the fixture can;
    2. a band below ``MIN_BAND_SAMPLES``, the least-covered band first, which
       is the evidence difficulty calibration needs and therefore outranks the
       per-domain remainder targets;
    3. the largest remaining domain shortfall.

    The band requirement never shrinks with the limit: every band under it and
    every domain under its target is listed in ``shortfalls``, so a small
    limit is never reported complete. Selection depends on ids and labels
    only, never on input order, so a plan repeats exactly. The plan describes
    the intended sample, never what was graded.
    """
    if limit <= 0:
        raise ValueError("limit must be positive")
    unique: Dict[str, dict] = {}
    for prompt in prompts:
        prompt_id = str(prompt.get("id") or "").strip()
        if not prompt_id:
            raise ValueError("coverage sample requires a nonempty prompt id")
        if prompt_id in unique:
            if _canonical_row(prompt) != _canonical_row(unique[prompt_id]):
                raise ValueError("coverage sample refuses conflicting duplicate prompt id %r" % prompt_id)
            continue
        unique[prompt_id] = prompt
    ordered = sorted(unique.values(), key=lambda p: str(p["id"]))

    label = {str(p["id"]): (prompt_domain(p), _band_of(p)) for p in ordered}
    domain_targets = coverage_targets(limit)
    budget = min(limit, len(ordered))

    # Cells are band x domain and hold only labelled prompts, each sorted by
    # difficulty so a position inside a cell is a difficulty position.
    cells: Dict[tuple, List[dict]] = {}
    for prompt in ordered:
        domain, band = label[str(prompt["id"])]
        if band is None:
            continue
        cells.setdefault((band, domain), []).append(prompt)
    for cell in cells.values():
        cell.sort(key=lambda p: (p["target_difficulty"], str(p["id"])))

    band_available = {
        band: sum(len(cell) for (cell_band, _domain), cell in cells.items() if cell_band == band)
        for band in BAND_ORDER
    }
    domain_available = {
        domain: sum(len(cell) for (_band, cell_domain), cell in cells.items() if cell_domain == domain)
        for domain in DOMAINS
    }

    # Counting pass: how many prompts each cell takes, no prompt chosen yet.
    band_selected: Counter = Counter()
    domain_selected: Counter = Counter()
    cell_selected: Counter = Counter()
    picks: List[tuple] = []

    def open_cells() -> List[tuple]:
        return [key for key, cell in cells.items() if len(cell) > cell_selected[key]]

    def spread_key(key: tuple) -> tuple:
        band, domain = key
        return (
            band_selected[band],
            band_available[band],
            domain_selected[domain],
            len(cells[key]) - cell_selected[key],
            DOMAINS.index(domain),
            BAND_ORDER.index(band),
        )

    while len(picks) < budget:
        options = open_cells()
        if not options:
            break
        uncovered = [key for key in options if domain_selected[key[1]] == 0]
        unfilled_bands = [
            key for key in options if band_selected[key[0]] < MIN_BAND_SAMPLES
        ]
        short_domains = [
            key for key in options if domain_selected[key[1]] < domain_targets[key[1]]
        ]
        if uncovered:
            key = min(uncovered, key=spread_key)
        elif unfilled_bands:
            key = min(unfilled_bands, key=spread_key)
        elif short_domains:
            key = max(
                short_domains,
                key=lambda k: (
                    domain_targets[k[1]] - domain_selected[k[1]],
                    -domain_available[k[1]],
                    -DOMAINS.index(k[1]),
                    -BAND_ORDER.index(k[0]),
                ),
            )
        else:
            # Every target is met and the budget is not: take any labelled
            # prompt rather than leave the budget unused.
            key = min(options, key=spread_key)
        cell_selected[key] += 1
        band_selected[key[0]] += 1
        domain_selected[key[1]] += 1
        picks.append(key)

    # Assignment pass: each cell spends its slots at evenly spaced positions.
    taken: Set[str] = set()
    for key in dict.fromkeys(picks):
        cell = cells[key]
        count = cell_selected[key]
        if count >= len(cell):
            chosen_in_cell = list(cell)
        else:
            chosen_in_cell = [
                cell[min(len(cell) - 1, int((index + 0.5) / count * len(cell)))] for index in range(count)
            ]
        for prompt in chosen_in_cell:
            taken.add(str(prompt["id"]))

    # Unlabelled rows are spent last, across every domain, in id order.
    for prompt in ordered:
        if len(taken) >= budget:
            break
        if label[str(prompt["id"])][1] is None and str(prompt["id"]) not in taken:
            taken.add(str(prompt["id"]))

    chosen_ids = [str(p["id"]) for p in ordered if str(p["id"]) in taken][:budget]
    shortfalls = []
    for band in BAND_ORDER:
        if band_selected[band] < MIN_BAND_SAMPLES:
            shortfalls.append(
                "band %s: planned %d of minimum %d" % (band, band_selected[band], MIN_BAND_SAMPLES)
            )
    for domain in DOMAINS:
        if domain_selected[domain] < domain_targets[domain]:
            shortfalls.append(
                "domain %s: planned %d of target %d" % (domain, domain_selected[domain], domain_targets[domain])
            )
    plan = {
        "mode": "coverage",
        "limit": limit,
        "available": len(ordered),
        "selected_ids": chosen_ids,
        "selected_order": "id order",
        "planned": {
            "bands": {
                band: {
                    "minimum": MIN_BAND_SAMPLES,
                    "selected": band_selected[band],
                    "available": band_available[band],
                }
                for band in BAND_ORDER
            },
            "domains": {
                domain: {
                    "target": domain_targets[domain],
                    "selected": domain_selected[domain],
                    "available": domain_available[domain],
                }
                for domain in DOMAINS
            },
        },
        "unlabelled": sum(1 for p in ordered if label[str(p["id"])][1] is None),
        "shortfalls": shortfalls,
        "complete": not shortfalls,
        "note": "sample plan from holdout labels before any answer; not graded support",
    }
    return [unique[prompt_id] for prompt_id in chosen_ids], plan


def _finite_unit(value: Any, default: float = 0.0) -> float:
    if isinstance(value, bool):
        return default
    try:
        number = float(value)
    except (TypeError, ValueError, OverflowError):
        return default
    return number if math.isfinite(number) and 0 <= number <= 1 else default


def _quality_prior(raw: Mapping[str, Any], domain: str, difficulty: float) -> float:
    center = _finite_unit(raw.get("difficulty_center"), 0.5)
    fit = max(0.0, 1.0 - abs(difficulty - center))
    skills = raw.get("skills") if isinstance(raw.get("skills"), Mapping) else {}
    if domain in skills:
        skill = _finite_unit(skills[domain], 0.5)
        return 0.55 * skill + 0.45 * fit
    capability = _finite_unit(raw.get("capability"), 0.5)
    return 0.55 * capability + 0.45 * fit


def _input_tokens(prompt: Mapping[str, Any]) -> int:
    chars = sum(
        len(str(message.get("content") or ""))
        for message in prompt.get("messages") or []
        if isinstance(message, Mapping)
    )
    return max(1, math.ceil(chars / 4))


def _cost(raw: Mapping[str, Any], input_tokens: int, output_tokens: int) -> float:
    try:
        input_usd = max(0.0, float(raw.get("input_usd", 0.0)))
        output_usd = max(0.0, float(raw.get("output_usd", 0.0)))
    except (TypeError, ValueError, OverflowError):
        return 0.0
    cost = (input_tokens * input_usd + output_tokens * output_usd) / 1_000_000
    return cost if math.isfinite(cost) else 0.0


def choose_dry_run_model(config: Mapping[str, Any], prompt: Mapping[str, Any]) -> str:
    """Mirror skill ranking, zero-winner filtering, and the 0.02 cost band."""
    models = config.get("models") or {}
    eligible = []
    for index, model in enumerate(enabled_models(config)):
        raw = models[model]
        skills = raw.get("skills") if isinstance(raw.get("skills"), Mapping) else {}
        if "overall_win_rate" in skills and _finite_unit(skills["overall_win_rate"]) == 0.0:
            continue
        eligible.append((index, model, raw))
    if not eligible:
        raise ValueError("no enabled models remain after dropping zero-win models")
    if int(prompt.get("consecutive_tool_errors") or 0) >= 2 and any(
        isinstance(raw.get("skills"), Mapping)
        and ({"coding", "tools"} & set(raw["skills"]))
        for _, _, raw in eligible
    ):
        return max(
            eligible,
            key=lambda item: (
                max(
                    _finite_unit(item[2].get("skills", {}).get("coding")),
                    _finite_unit(item[2].get("skills", {}).get("tools")),
                ),
                -item[0],
            ),
        )[1]
    domain = prompt_domain(prompt)
    difficulty = _finite_unit(prompt.get("target_difficulty"), 0.5)
    scored = [
        (
            _quality_prior(raw, domain, difficulty),
            _cost(raw, _input_tokens(prompt), 512),
            index,
            model,
        )
        for index, model, raw in eligible
    ]
    top_quality = max(item[0] for item in scored)
    near_ties = [item for item in scored if item[0] >= top_quality - 0.02 - 1e-12]
    return min(near_ties, key=lambda item: (item[1], -item[0], item[2]))[3]


def _jitter(prompt_id: str, model: str) -> float:
    digest = hashlib.sha256(f"{prompt_id}:{model}".encode("utf-8")).digest()
    return int.from_bytes(digest[:8], "big") / 2**64 - 0.5


def _dry_quality(prompt: Mapping[str, Any], model: str, raw: Mapping[str, Any]) -> float:
    prior = _quality_prior(
        raw, prompt_domain(prompt), _finite_unit(prompt.get("target_difficulty"), 0.5)
    )
    return min(1.0, max(0.0, prior + 0.10 * _jitter(str(prompt["id"]), model)))


def _message_content(response: Mapping[str, Any]) -> str:
    choices = response.get("choices")
    if not isinstance(choices, list) or len(choices) != 1 or not isinstance(choices[0], Mapping):
        raise RequestError("response omitted one completion choice")
    message = choices[0].get("message")
    if not isinstance(message, Mapping):
        raise RequestError("response omitted completion message")
    content = message.get("content")
    if isinstance(content, str) and content.strip():
        return content
    if isinstance(content, list):
        text = "".join(
            str(part.get("text") or "")
            for part in content
            if isinstance(part, Mapping) and part.get("type") in (None, "text")
        )
        if text.strip():
            return text
    for reasoning_key in ("reasoning_content", "reasoning"):
        reasoning = message.get(reasoning_key)
        if isinstance(reasoning, str) and reasoning.strip():
            return reasoning
    raise RequestError("response omitted completion text")


def _usage(response: Mapping[str, Any], prompt: Mapping[str, Any], answer: str) -> tuple[int, int]:
    usage = response.get("usage") if isinstance(response.get("usage"), Mapping) else {}
    prompt_tokens = usage.get("prompt_tokens", _input_tokens(prompt))
    completion_tokens = usage.get("completion_tokens", max(1, math.ceil(len(answer) / 4)))
    try:
        return max(0, int(prompt_tokens)), max(0, int(completion_tokens))
    except (TypeError, ValueError, OverflowError):
        return _input_tokens(prompt), max(1, math.ceil(len(answer) / 4))


def _finish_reason(response: Mapping[str, Any]) -> str | None:
    """The completion's finish_reason, or None when the metadata is missing.

    #421: HTTP 200 says nothing about termination. A missing or non-string
    finish_reason is reported as missing metadata, never assumed complete.
    """
    choices = response.get("choices")
    if not isinstance(choices, list) or len(choices) != 1 or not isinstance(choices[0], Mapping):
        return None
    reason = choices[0].get("finish_reason")
    return reason if isinstance(reason, str) and reason else None


def judge_quorum(judge_models: Sequence[str]) -> int:
    """Majority of the configured judges: two of the default three (#421)."""
    return len(judge_models) // 2 + 1


def min_valid_judges(args: Any) -> int:
    """The minimum number of valid judge scores a row needs to be graded.

    #206: ``--min-valid-judges`` or the pool's ``judge_min_valid`` sets it to 2
    or 3. Without either, the default is the panel majority that #421 merged
    (two of three), so the knob keeps or tightens the merged rule and never
    silently changes it.
    """
    minimum = getattr(args, "min_valid_judges", None)
    if isinstance(minimum, int) and not isinstance(minimum, bool):
        return minimum
    return judge_quorum(args.judge_models)


def termination_state(row: Mapping[str, Any]) -> str:
    """The termination evidence a result row carries (#421).

    The rule: ``finish_reason`` is required and must be an accepted stop
    reason; ``answer_complete`` must be true whenever the key is present.

    ``complete``: the row claims a normally stopped answer - a present
    accepted ``finish_reason``, with ``answer_complete`` true when present.
    ``incomplete``: the row claims a cut-short answer and names the reason.
    ``unknown``: a boolean ``answer_complete`` claim without a named accepted
    reason - a cut-short claim, or a completion claim whose ``finish_reason``
    is absent or null (partial metadata claims nothing, #421 re-review).
    ``unclaimed``: the row makes no claim at all - a legacy replay row that
    omits ``answer_complete`` and ``finish_reason``, an explicit null
    ``answer_complete``, or a reason-only row with a null ``finish_reason``.
    Only ``complete`` is evidence; an omission can never promote.
    """
    answer_complete = row.get("answer_complete") if "answer_complete" in row else None
    raw_reason = row.get("finish_reason") if "finish_reason" in row else None
    reason = raw_reason if isinstance(raw_reason, str) and raw_reason else None
    if answer_complete is True:
        if "finish_reason" not in row:
            # A completion claim without a named stop reason is partial
            # metadata, not evidence (#421 re-review).
            return "unknown"
        if reason not in ACCEPTED_STOP_REASONS:
            return "incomplete" if reason else "unknown"
        return "complete"
    if answer_complete is False:
        return "incomplete" if reason else "unknown"
    if "answer_complete" in row:
        # Explicit null (or any non-boolean): no claim, whatever else it says.
        return "unclaimed"
    if "finish_reason" in row:
        if reason in ACCEPTED_STOP_REASONS:
            return "complete"
        return "incomplete" if reason else "unclaimed"
    return "unclaimed"


def claims_complete_answer(row: Mapping[str, Any]) -> bool:
    """Whether a row may promote, teach the pool config or verify a lifecycle."""
    return termination_state(row) == "complete"


def _judge_messages(prompt: Mapping[str, Any], answer: str) -> list[dict[str, str]]:
    original = "\n".join(
        str(message.get("content") or "")
        for message in prompt.get("messages") or []
        if isinstance(message, Mapping)
    )
    return [
        {
            "role": "user",
            "content": (
                "Score the answer's correctness, completeness, and instruction following "
                "from 0.0 to 1.0. Return only JSON like {\"score\": 0.8}.\n\n"
                f"PROMPT:\n{original}\n\nANSWER:\n{answer}"
            ),
        }
    ]


def _judge_score(content: str) -> float:
    text = content.strip()
    fenced = re.fullmatch(r"```(?:json)?\s*(.*?)\s*```", text, re.DOTALL)
    try:
        payload = json.loads(fenced.group(1) if fenced else text)
    except json.JSONDecodeError:
        raise ValueError("judge returned invalid JSON") from None
    value = payload.get("score") if isinstance(payload, Mapping) else payload
    if isinstance(value, bool) or not isinstance(value, (float, int)) or not 0 <= value <= 1:
        raise ValueError("judge returned no valid numeric score")
    return float(value)


def post_json(
    url: str,
    payload: Mapping[str, Any],
    api_key: Optional[str],
    timeout: float,
    request_headers: Optional[Mapping[str, str]] = None,
) -> tuple[int, dict[str, Any], dict[str, str]]:
    """POST JSON synchronously and retain routing response headers."""
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if api_key:
        headers["X-Weave-Router-Key"] = api_key
    headers.update(request_headers or {})
    request = urllib.request.Request(
        url,
        data=json.dumps(payload, separators=(",", ":")).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            body = response.read()
            status = response.status
            response_headers = dict(response.headers.items())
    except urllib.error.HTTPError as exc:
        exc.close()
        raise RequestError("HTTP %d" % exc.code, exc.code) from None
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        reason = getattr(exc, "reason", exc)
        raise RequestError("request failed: %s" % str(reason)[:160]) from None
    try:
        decoded = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        raise RequestError("response was not valid JSON", status) from None
    if not isinstance(decoded, dict):
        raise RequestError("response JSON was not an object", status)
    return status, decoded, response_headers


def _served_model(response: Mapping[str, Any], headers: Mapping[str, str]) -> str | None:
    # The router reports the canonical selection in the header. Compatible
    # endpoints without that header must at least identify the model in JSON.
    routed = next((v for k, v in headers.items() if k.lower() == "x-router-model"), None)
    model = routed or response.get("selected_roster_id") or response.get("model")
    return model.strip() if isinstance(model, str) and model.strip() else None


def _pin(model: str) -> dict[str, str]:
    return {"x-weave-force-model": model, "x-weave-model-passthrough": "strict"}


async def _post(
    url: str,
    payload: Mapping[str, Any],
    api_key: Optional[str],
    timeout: float,
    request_headers: Optional[Mapping[str, str]] = None,
) -> tuple[int, dict[str, Any], dict[str, str]]:
    status, response, response_headers = await asyncio.to_thread(
        post_json, url, payload, api_key, timeout, request_headers
    )
    if response.get("error"):
        raise RequestError("endpoint returned an error", status)
    return status, response, response_headers


async def evaluate_one(
    prompt: Mapping[str, Any],
    requested_model: str,
    config: Mapping[str, Any],
    args: argparse.Namespace,
    api_key: Optional[str],
    semaphore: asyncio.Semaphore,
) -> dict[str, Any]:
    started = time.perf_counter()
    domain = prompt_domain(prompt)
    base = {
        "id": str(prompt["id"]),
        "model": requested_model,
        "domain": domain,
        "selected_model": None,
        "status": None,
        "inference_succeeded": False,
        "graded": False,
        "quality": None,
        "judge_scores": [],
        "judge_failures": [],
        "judge_results": [],
        "finish_reason": None,
        "answer_complete": None,
        "answer_input_tokens": _input_tokens(prompt),
        "answer_output_tokens": 0,
        "answer_cost_usd": 0.0,
        "judge_input_tokens": 0,
        "judge_output_tokens": 0,
        "judge_cost_usd": 0.0,
        "input_tokens": _input_tokens(prompt),
        "output_tokens": 0,
        "cost_usd": 0.0,
        "error": None,
    }
    if args.dry_run:
        selected = (
            choose_dry_run_model(config, prompt)
            if requested_model in AUTO_MODELS
            else requested_model
        )
        raw = (config.get("models") or {}).get(selected) or {}
        quality = _dry_quality(prompt, selected, raw)
        output_tokens = 128 + int((_jitter(str(prompt["id"]), selected) + 0.5) * 128)
        judge_scores = [max(0.0, quality - 0.02), quality, min(1.0, quality + 0.02)]
        answer_cost = _cost(raw, base["input_tokens"], output_tokens)
        base.update(
            {
                "selected_model": selected,
                "status": 200,
                "inference_succeeded": True,
                "graded": True,
                "quality": quality,
                "judge_scores": judge_scores,
                # A dry run makes no judge call, so the mock verdicts are
                # reported without usage and without cost; the row shape still
                # matches a live row.
                "judge_results": [
                    {
                        "model": model,
                        "score": score,
                        "finish_reason": "stop",
                        "failure": None,
                        "input_tokens": 0,
                        "output_tokens": 0,
                        "cost_usd": 0.0,
                    }
                    for model, score in zip(args.judge_models, judge_scores, strict=True)
                ],
                "finish_reason": "stop",
                "answer_complete": True,
                "answer_output_tokens": output_tokens,
                "answer_cost_usd": answer_cost,
                "output_tokens": output_tokens,
                "cost_usd": answer_cost,
            }
        )
        base["latency_ms"] = (time.perf_counter() - started) * 1000
        return base

    status = None
    try:
        payload = {
            "model": requested_model,
            "max_tokens": 1024,
            "messages": list(prompt["messages"]),
            "metadata": {"user_id": "nuri-eval-" + str(uuid.uuid4())},
        }
        request_headers = None if requested_model in AUTO_MODELS else _pin(requested_model)
        async with semaphore:
            started = time.perf_counter()
            try:
                status, response, response_headers = await _post(
                    args.url, payload, api_key, args.timeout, request_headers
                )
            finally:
                # The speed table must exclude queueing and all three judge calls.
                base["latency_ms"] = (time.perf_counter() - started) * 1000
        finish_reason = _finish_reason(response)
        base["finish_reason"] = finish_reason
        base["answer_complete"] = finish_reason in ACCEPTED_STOP_REASONS
        selected = _served_model(response, response_headers)
        base["selected_model"] = selected
        if not selected or selected in AUTO_MODELS:
            raise RequestError("missing served model for %s" % requested_model, status)
        if requested_model not in AUTO_MODELS and selected != requested_model:
            raise RequestError(
                "router served %s instead of requested %s" % (selected, requested_model),
                status,
            )

        # #421: a served response is billed whatever it contains. Its usage is
        # read before the answer text, so a 200 that carried no text still
        # reports the tokens it spent and their cost instead of a free call.
        answer = ""
        content_error = None
        try:
            answer = _message_content(response)
        except RequestError as exc:
            content_error = exc
        input_tokens, output_tokens = _usage(response, prompt, answer)
        raw = (config.get("models") or {}).get(selected) or (
            (config.get("models") or {}).get(requested_model) or {}
        )
        answer_cost = _cost(raw, input_tokens, output_tokens)
        base.update(
            {
                "answer_input_tokens": input_tokens,
                "answer_output_tokens": output_tokens,
                "answer_cost_usd": answer_cost,
                "input_tokens": input_tokens,
                "output_tokens": output_tokens,
                "cost_usd": answer_cost,
            }
        )
        if content_error is not None:
            raise content_error

        # #206: the answer arrived from the requested model. From here on a
        # judge problem is a grading problem, never an inference failure; the
        # row keeps its usage, cost and latency either way.
        base["inference_succeeded"] = True

        async def judge(model: str) -> dict[str, Any]:
            # #421: one exhausted or empty judge is a visible per-judge
            # failure, not a row error; only scores, usage and non-sensitive
            # termination metadata are recorded, never response text. A
            # failed judge is never retried.
            verdict: dict[str, Any] = {
                "model": model,
                "score": None,
                "finish_reason": None,
                "failure": None,
                "input_tokens": 0,
                "output_tokens": 0,
                "cost_usd": 0.0,
            }
            judge_messages = _judge_messages(prompt, answer)
            judge_payload = {
                "model": model,
                "max_tokens": 512,
                "temperature": 0,
                "messages": judge_messages,
                "metadata": {"user_id": "nuri-judge-" + str(uuid.uuid4())},
            }
            try:
                async with semaphore:
                    _, judged, headers = await _post(
                        args.url, judge_payload, api_key, args.timeout, _pin(model)
                    )
            except RequestError:
                verdict["failure"] = "request"
                return verdict
            # #421: a judge call is billed whatever it returns. Its usage is
            # read before the score, so a truncated, empty or untrusted judge
            # still reports what it spent.
            judge_input, judge_output = _usage(judged, {"messages": judge_messages}, "")
            judge_raw = (config.get("models") or {}).get(model) or {}
            verdict["input_tokens"] = judge_input
            verdict["output_tokens"] = judge_output
            verdict["cost_usd"] = _cost(judge_raw, judge_input, judge_output)
            verdict["finish_reason"] = _finish_reason(judged)
            if _served_model(judged, headers) != model:
                # #369: a paired judge grade only counts when the endpoint
                # confirms the requested judge served it. The call is still
                # billed above, and the row fails closed below.
                verdict["failure"] = "identity"
                return verdict
            if verdict["finish_reason"] not in ACCEPTED_STOP_REASONS:
                # Fail closed: a judge that does not say it stopped (a length
                # limit, a content filter, or no termination metadata at all)
                # cannot be trusted, even when its text parses as a score.
                verdict["failure"] = verdict["finish_reason"] or "missing_metadata"
                return verdict
            try:
                content = _message_content(judged)
            except RequestError:
                verdict["failure"] = "empty"
                return verdict
            try:
                verdict["score"] = _judge_score(content)
            except ValueError:
                verdict["failure"] = "invalid"
            return verdict

        verdicts = list(await asyncio.gather(*(judge(model) for model in args.judge_models)))
        base["judge_results"] = verdicts
        judge_input_tokens = sum(int(verdict["input_tokens"]) for verdict in verdicts)
        judge_output_tokens = sum(int(verdict["output_tokens"]) for verdict in verdicts)
        judge_cost = math.fsum(float(verdict["cost_usd"]) for verdict in verdicts)
        base.update(
            {
                "judge_input_tokens": judge_input_tokens,
                "judge_output_tokens": judge_output_tokens,
                "judge_cost_usd": judge_cost,
                "input_tokens": base["answer_input_tokens"] + judge_input_tokens,
                "output_tokens": base["answer_output_tokens"] + judge_output_tokens,
                "cost_usd": base["answer_cost_usd"] + judge_cost,
            }
        )
        # #206: the row names every judge that did not deliver a valid score by
        # model and fixed category only; provider or transport exception text
        # is never copied into a report.
        base["judge_failures"] = [
            {"model": verdict["model"], "error": verdict["failure"]}
            for verdict in verdicts
            if verdict["failure"] is not None
        ]
        identity_failure = next(
            (verdict["model"] for verdict in verdicts if verdict.get("failure") == "identity"),
            None,
        )
        if identity_failure is not None:
            # A substituted judge invalidates the panel even at a reduced
            # minimum (#206). The completed inference stays recorded above:
            # succeeded, ungraded, and counted in errors, not inference_errors.
            raise JudgeIdentityError(
                "unverified served identity for judge %s" % identity_failure
            )
        scores = [float(verdict["score"]) for verdict in verdicts if verdict["score"] is not None]
        base["judge_scores"] = scores
        # #206: an answer is judged only when the configured minimum number of
        # judges scored it. Below the minimum the row abstains: a judge outage
        # is neither the model's fault nor evidence of poor quality, so the
        # answer stays succeeded, ungraded and out of the mean instead of
        # borrowing a fabricated zero grade.
        if len(scores) >= min_valid_judges(args):
            base["graded"] = True
            base["quality"] = float(statistics.median(scores))
        else:
            base["quality"] = None
    except (RequestError, ValueError) as exc:
        base["error"] = str(exc)[:160]
    base["status"] = status
    return base


async def run_evaluation(
    prompts: Sequence[Mapping[str, Any]],
    models: Sequence[str],
    config: Mapping[str, Any],
    args: argparse.Namespace,
    api_key: Optional[str],
) -> list[dict[str, Any]]:
    semaphore = asyncio.Semaphore(args.concurrency)
    results = []
    for model in models:
        model_results = await asyncio.gather(
            *(evaluate_one(prompt, model, config, args, api_key, semaphore) for prompt in prompts)
        )
        results.extend(model_results)
        if not args.dry_run:
            summary = summarize_results(model_results, [model])[model]
            quality = summary["mean_quality"]
            print(
                "[eval] %s: ok=%d/%d qual=%s cost=$%.4f"
                % (
                    model,
                    summary["succeeded"],
                    summary["requests"],
                    "%.2f" % quality if quality is not None else "n/a",
                    summary["total_cost_usd"],
                ),
                file=sys.stderr,
                flush=True,
            )
    return results


def quality_cost_score(
    mean_quality: Optional[float], total_cost_usd: float, requests: int
) -> Optional[float]:
    if requests <= 0:
        return 0.0
    if mean_quality is None:
        return None
    return mean_quality / (1 + 1000 * total_cost_usd / requests)


def _has_grade(row: Mapping[str, Any]) -> bool:
    return not row.get("error") and math.isfinite(_finite_unit(row.get("quality"), math.nan))


def _judge_failed(row: Mapping[str, Any]) -> bool:
    """Whether any recorded judge verdict failed (#421 re-review).

    A quorum of healthy judges still grades the row in the report, but a
    failed judge is incomplete evidence: the row never promotes and never
    teaches the pool config. Rows without recorded verdicts (older replays)
    make no judge claim; a malformed verdict entry or a present non-list
    verdict record fails closed.
    """
    verdicts = row.get("judge_results")
    if not isinstance(verdicts, list):
        # Absent or explicit null makes no judge claim; a present non-list
        # record is malformed and fails closed (#421 final review).
        return "judge_results" in row and verdicts is not None
    return any(
        not isinstance(verdict, dict) or bool(verdict.get("failure"))
        for verdict in verdicts
    )


def _teaches_config(row: Mapping[str, Any]) -> bool:
    """Whether a row may teach the pool config (#421, #534).

    Only explicit, complete evidence with healthy judges updates a skill:
    a truncated answer, missing termination metadata, a legacy replay row
    that never claimed completion or a row with a failed judge keeps its
    measured score in the report but never updates a skill. The same
    predicate counts the `measured_samples` a report summary states, so the
    lifecycle actor and `--update-config` can never disagree on the count.
    """
    return (
        row["model"] not in AUTO_MODELS
        and _has_grade(row)
        and claims_complete_answer(row)
        and not _judge_failed(row)
    )


def summarize_results(
    results: Sequence[Mapping[str, Any]], models: Sequence[str]
) -> dict[str, dict[str, Any]]:
    summaries = {}
    for model in models:
        rows = [row for row in results if row["model"] == model]
        # A panel identity error blocks the report even when inference succeeded.
        successful = [
            row for row in rows if row.get("inference_succeeded", not row.get("error"))
        ]
        total_cost = sum(float(row.get("cost_usd") or 0.0) for row in rows)
        graded = [row for row in successful if _has_grade(row)]
        ungraded = [row for row in successful if not _has_grade(row)]
        total_quality = math.fsum(float(row["quality"]) for row in graded)
        # Answer failures lower the mean; judge outages (ungraded answers) are
        # excluded from both numerator and denominator so they neither look
        # weak nor earn credit.
        judged = len(graded) + len(rows) - len(successful)
        mean_quality = total_quality / judged if judged else None
        domain_scores = {}
        for domain in DOMAINS:
            values = [float(row["quality"]) for row in graded if row["domain"] == domain]
            if values:
                domain_scores[domain] = statistics.fmean(values)
        # #421: incomplete answers and exhausted judge budgets are reported
        # separately from request errors and stay in `ungraded` instead of
        # disappearing. #206: only inference failures and graded answers enter
        # the mean_quality denominator; an ungraded answer (judge outage,
        # panel identity error) neither lowers the mean nor earns credit.
        incomplete = 0
        missing_termination = 0
        unclaimed = 0
        judge_calls = 0
        judge_cost = 0.0
        judge_failures = 0
        for row in rows:
            state = termination_state(row)
            if state == "incomplete":
                incomplete += 1
            elif state == "unknown":
                missing_termination += 1
            elif state == "unclaimed" and not row.get("error"):
                # A legacy replay row that never claimed completion is not
                # evidence, exactly like an explicit null. A request error is
                # already visible as an error and is not double counted.
                unclaimed += 1
            verdicts = row.get("judge_results")
            if verdicts is None:
                continue
            if not isinstance(verdicts, list):
                # #421 final review: a present non-list verdict record is
                # malformed; count it as a judge failure instead of crashing
                # the report, exactly as _judge_failed fails closed.
                judge_failures += 1
                continue
            for verdict in verdicts:
                judge_calls += 1
                if not isinstance(verdict, dict):
                    judge_failures += 1
                    continue
                judge_cost += float(verdict.get("cost_usd") or 0.0)
                if verdict.get("failure"):
                    judge_failures += 1
        summaries[model] = {
            "requests": len(rows),
            "succeeded": len(successful),
            "inference_errors": len(rows) - len(successful),
            "errors": sum(bool(row.get("error")) for row in rows),
            "graded": len(graded),
            "ungraded": len(ungraded),
            # #534: how many rows would actually teach the config, the exact
            # count `--update-config` writes as `measured_samples`.
            "measured_samples": sum(1 for row in rows if _teaches_config(row)),
            "incomplete_answers": incomplete,
            "missing_finish_metadata": missing_termination,
            "unclaimed_termination": unclaimed,
            "judge_calls": judge_calls,
            "total_calls": len(rows) + judge_calls,
            "judge_failures": judge_failures,
            "judge_cost_usd": judge_cost,
            "mean_quality": mean_quality,
            "skill_win_rates": domain_scores,
            "overall_win_rate": mean_quality if rows else None,
            "total_cost_usd": total_cost,
            "quality_cost_score": quality_cost_score(mean_quality, total_cost, len(rows)),
            "latency_ms": summarize_latencies([float(row["latency_ms"]) for row in rows]),
        }
    return summaries


def paired_quality(
    results: Sequence[Mapping[str, Any]], singles: Sequence[str], judges: Sequence[str]
) -> dict[str, dict[str, Any]]:
    """Compare grades on the same prompt, retaining incomplete and self-judged counts."""
    by_model = defaultdict(dict)
    for row in results:
        by_model[row["model"]][row["id"]] = row
    auto = by_model[AUTO_MODEL]
    comparisons = {}
    for model in singles:
        pinned = by_model[model]
        deltas = []
        overlap = 0
        ids = auto.keys() | pinned.keys()
        for prompt_id in sorted(ids):
            left, right = auto.get(prompt_id, {}), pinned.get(prompt_id, {})
            if not (_has_grade(left) and _has_grade(right)):
                continue
            deltas.append(left["quality"] - right["quality"])
            if left["selected_model"] in judges or right["selected_model"] in judges:
                overlap += 1
        comparisons[model] = {
            "auto_wins": sum(delta > 0 for delta in deltas),
            "ties": deltas.count(0),
            "auto_losses": sum(delta < 0 for delta in deltas),
            "mean_auto_minus_pinned": statistics.fmean(deltas) if deltas else None,
            "ungraded_pairs": len(ids) - len(deltas),
            "judge_overlap_pairs": overlap,
        }
    return comparisons


def anti_collapse_check(
    results: Sequence[Mapping[str, Any]], config: Mapping[str, Any]
) -> dict[str, Any]:
    routed = [
        str(row["selected_model"])
        for row in results
        if row["model"] in AUTO_MODELS and row.get("selected_model")
    ][-200:]
    counts = Counter(routed)
    total = len(routed)
    shares = {model: count / total for model, count in sorted(counts.items())}
    zero_winners = []
    for model in enabled_models(config):
        raw = (config.get("models") or {})[model]
        skills = raw.get("skills") if isinstance(raw.get("skills"), Mapping) else {}
        if "overall_win_rate" in skills and _finite_unit(skills["overall_win_rate"]) == 0.0:
            zero_winners.append(model)
    return {
        "route_count": total,
        "route_window": 200,
        "route_share": shares,
        "collapse_warning": any(share > 0.80 for share in shares.values()),
        "collapsed_models": [model for model, share in shares.items() if share > 0.80],
        "zero_winners_dropped": zero_winners,
    }


def _finite_score(summary: Mapping[str, Any]) -> Optional[float]:
    value = summary.get("quality_cost_score")
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def _exact_counter(value: Any) -> bool:
    """Whether an evidence counter is an exact int (#421 final review).

    Fractions, strings and booleans are not counts; coercing them with
    ``int()`` truncated a fractional failure count to zero and promoted
    incomplete evidence. A present malformed counter fails closed instead.
    """
    return isinstance(value, int) and not isinstance(value, bool)


def promotion_proof(
    summaries: Mapping[str, Mapping[str, Any]],
    all_enabled: Sequence[str],
    anti_collapse: Mapping[str, Any],
) -> dict[str, Any]:
    singles = [model for model in summaries if model != AUTO_MODEL]
    complete = bool(singles) and set(all_enabled).issubset(singles)
    routing = summaries.get(AUTO_MODEL)
    error_free = all(not summary.get("errors") for summary in summaries.values())
    evidence_complete = error_free and all(
        not summary.get("ungraded") for summary in summaries.values()
    )
    routing_score = _finite_score(routing) if routing else None
    beats_evaluated = (
        evidence_complete
        and routing_score is not None
        and bool(singles)
        and all(
            (score := _finite_score(summaries[model])) is not None
            and routing_score > score
            for model in singles
        )
    )
    beats_every = complete and beats_evaluated
    # #421: a win measured on errored requests, truncated answers, missing
    # termination metadata, legacy rows that never claimed completion,
    # quorum-less abstentions or failed judges is incomplete evidence and
    # never promotes, regardless of the scores.
    incomplete_evidence = {
        model: {
            field: summary.get(field)
            for field in (
                "errors",
                "ungraded",
                "judge_failures",
                "incomplete_answers",
                "missing_finish_metadata",
                "unclaimed_termination",
            )
            # #421 final review: a present counter must be an exact int. A
            # malformed counter (a fraction like 0.9, a string, a bool)
            # fails closed as incomplete evidence instead of being
            # truncated to zero by int(). An absent counter makes no claim.
            if summary.get(field) is not None
            and (not _exact_counter(summary.get(field)) or summary.get(field))
        }
        for model, summary in summaries.items()
    }
    incomplete_evidence = {model: counts for model, counts in incomplete_evidence.items() if counts}
    complete_evidence = not incomplete_evidence
    return {
        "formula": QUALITY_COST_FORMULA,
        "all_enabled_evaluated": complete,
        "error_free": error_free,
        "evidence_complete": evidence_complete,
        "complete_evidence": complete_evidence,
        "incomplete_evidence": incomplete_evidence,
        "compared_models": singles,
        "routing_quality_cost_score": routing_score,
        "single_model_quality_cost_scores": {
            model: _finite_score(summaries[model]) for model in singles
        },
        "beats_every_evaluated_model": beats_evaluated,
        "beats_every_single_model": beats_every,
        "anti_collapse_passed": not bool(anti_collapse["collapse_warning"]),
        "promotion_passed": beats_every and not bool(anti_collapse["collapse_warning"]) and complete_evidence,
    }


def update_config_skills(
    config: dict[str, Any], results: Sequence[Mapping[str, Any]]
) -> list[str]:
    grouped: dict[str, list[Mapping[str, Any]]] = defaultdict(list)
    for row in results:
        # #421: only explicit, complete evidence teaches the pool config; the
        # shared predicate also backs the report's `measured_samples` count.
        if _teaches_config(row):
            grouped[str(row["model"])].append(row)
    updated = []
    for model, rows in grouped.items():
        raw = (config.get("models") or {}).get(model)
        if not isinstance(raw, dict):
            continue
        old_skills = raw.get("skills") if isinstance(raw.get("skills"), Mapping) else {}
        skills = {domain: old_skills[domain] for domain in DOMAINS if domain in old_skills}
        for domain in DOMAINS:
            values = [float(row["quality"]) for row in rows if row["domain"] == domain]
            if values:
                skills[domain] = statistics.fmean(values)
        overall = statistics.fmean(float(row["quality"]) for row in rows)
        skills["overall_win_rate"] = overall
        raw["skills"] = skills
        raw["capability"] = overall
        # #534: the pool row states how many graded answers back these skills,
        # so the scorer can tell a thin sample from a solid one.
        raw["measured_samples"] = len(rows)
        updated.append(model)
    return updated


def write_config(path: Path, config: Mapping[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    mode = path.stat().st_mode if path.exists() else None
    with tempfile.NamedTemporaryFile(
        "w", encoding="utf-8", dir=path.parent, prefix=path.name + ".", delete=False
    ) as handle:
        temporary = Path(handle.name)
        yaml.safe_dump(config, handle, sort_keys=False, allow_unicode=True)
    try:
        if mode is not None:
            os.chmod(temporary, mode)
        os.replace(temporary, path)
    finally:
        if temporary.exists():
            temporary.unlink()


def _safe_url(url: str) -> str:
    parts = urlsplit(url)
    host = parts.netloc.rsplit("@", 1)[-1]
    return urlunsplit((parts.scheme, host, parts.path, "", ""))


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    target = parser.add_mutually_exclusive_group(required=True)
    target.add_argument("--model", help="catalog model ID to evaluate")
    target.add_argument("--all-enabled", action="store_true", help="evaluate every enabled model")
    parser.add_argument("--url", default=DEFAULT_URL)
    parser.add_argument("--config", type=Path, default=DEFAULT_CONFIG)
    parser.add_argument("--update-config", type=Path, help="atomically update calibrated skills")
    parser.add_argument("--prompts", type=Path, default=DEFAULT_PROMPTS)
    parser.add_argument("--output", type=Path, help="optional JSON report path")
    parser.add_argument("--limit", type=int, default=30)
    parser.add_argument(
        "--sample",
        choices=SAMPLING_MODES,
        default="balanced",
        help="balanced: tier round-robin (default); coverage: every domain and difficulty band",
    )
    parser.add_argument("--concurrency", type=int, default=2)
    parser.add_argument("--timeout", type=float, default=120.0)
    parser.add_argument("--dry-run", action="store_true", help="deterministic offline mock; no network")
    parser.add_argument(
        "--judge-models",
        nargs=3,
        default=None,
        metavar="MODEL",
        help="three judges; defaults to CodeFast Kimi, MiniMax M4, CodeFast DeepSeek",
    )
    parser.add_argument(
        "--min-valid-judges",
        type=int,
        default=None,
        metavar="N",
        help="valid scores required: 2 or 3 (default: panel majority, "
        "config: judge_min_valid)",
    )
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    args.judge_models = args.judge_models or list(DEFAULT_JUDGE_MODELS)
    args.judge_models = [model.strip() for model in args.judge_models]
    if len(set(args.judge_models)) != 3 or any(
        not model or model in AUTO_MODELS for model in args.judge_models
    ):
        parser.error("specify three distinct, explicit judge model IDs")
    if args.limit <= 0 or args.concurrency <= 0 or args.timeout <= 0:
        parser.error("limit, concurrency, and timeout must be positive")
    config_path = args.update_config or args.config
    try:
        config = load_config(config_path)
        configured_minimum = config.get("judge_min_valid", judge_quorum(args.judge_models))
        minimum = (
            args.min_valid_judges if args.min_valid_judges is not None else configured_minimum
        )
        if isinstance(minimum, bool) or not isinstance(minimum, int) or not (
            2 <= minimum <= len(args.judge_models)
        ):
            raise ValueError(
                "min valid judges must be an integer between 2 and %d" % len(args.judge_models)
            )
        args.min_valid_judges = minimum
        population = load_prompts(args.prompts)
        # Reports and paired_quality key results by the string form of each ID.
        ids = [str(p["id"]) for p in population if p.get("id") is not None]
        if not population or any(not value.strip() for value in ids) or len(set(ids)) != len(population):
            parser.error("prompts must contain nonempty IDs unique after string conversion")
        if args.sample == "coverage":
            prompts, sampling = coverage_sample(population, args.limit)
        else:
            prompts = balanced_sample(population, args.limit)
            if len(prompts) != min(args.limit, len(population)):
                parser.error("cannot sample requested prompts from the available difficulty tiers")
            sampling = {
                "mode": args.sample,
                "limit": args.limit,
                "selected_ids": [str(p["id"]) for p in prompts],
            }
        singles = enabled_models(config) if args.all_enabled else [args.model]
        if not singles or any(model not in (config.get("models") or {}) for model in singles):
            parser.error("--model must exist in the selected model config")
        models = singles + [AUTO_MODEL]
        config_sha = hashlib.sha256(config_path.read_bytes()).hexdigest()
        api_key = os.environ.get("WEAVE_ROUTER_KEY")
        if not args.dry_run and not api_key:
            parser.error("set WEAVE_ROUTER_KEY; credentials are accepted only through the environment")
        results = asyncio.run(run_evaluation(prompts, models, config, args, api_key))
        summaries = summarize_results(results, models)
        updated = update_config_skills(config, results) if args.update_config else []
        if args.update_config:
            write_config(args.update_config, config)
        anti_collapse = anti_collapse_check(results, config)
        proof = promotion_proof(summaries, enabled_models(config), anti_collapse)
        if args.dry_run:
            proof["promotion_passed"] = False
        report = {
            "schema_version": "nuri-model-evaluation-v1",
            "config_sha256": config_sha,
            "paired_quality": paired_quality(results, singles, args.judge_models),
            "sample_domains": dict(Counter(prompt_domain(p) for p in prompts)),
            "judge_pool_overlap": sorted(set(args.judge_models).intersection(enabled_models(config))),
            "created_at": datetime.now(timezone.utc).isoformat(),
            "dry_run": args.dry_run,
            "url": _safe_url(args.url),
            "judge_models": args.judge_models,
            "min_valid_judges": min_valid_judges(args),
            "judge_quorum": judge_quorum(args.judge_models),
            "holdout_sha256": hashlib.sha256(args.prompts.read_bytes()).hexdigest(),
            "sampling": sampling,
            "models": summaries,
            "anti_collapse": anti_collapse,
            "promotion_proof": proof,
            "config_update": (
                {"path": str(args.update_config), "updated_models": updated}
                if args.update_config
                else None
            ),
            "results": results,
        }
    except (OSError, ValueError, json.JSONDecodeError, yaml.YAMLError) as exc:
        parser.error(str(exc))
    rendered = json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n"
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(rendered, encoding="utf-8")
    print(rendered, end="")
    # #421: keep the run fail-closed without turning a judged failure into a
    # row error: truncated answers, missing termination metadata, unclaimed
    # legacy rows and quorum abstentions mark a partial run, exactly as
    # request errors do.
    return (
        1
        if any(
            row.get("error")
            or not claims_complete_answer(row)
            or row.get("quality") is None
            for row in results
        )
        else 0
    )


if __name__ == "__main__":
    raise SystemExit(main())
