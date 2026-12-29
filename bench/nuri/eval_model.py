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
from typing import Any, Mapping, Optional, Sequence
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
DEFAULT_MIN_VALID_JUDGES = 3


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
        base.update(
            {
                "selected_model": selected,
                "status": 200,
                "inference_succeeded": True,
                "graded": True,
                "quality": quality,
                "judge_scores": [
                    max(0.0, quality - 0.02),
                    quality,
                    min(1.0, quality + 0.02),
                ],
                "output_tokens": output_tokens,
                "cost_usd": _cost(raw, base["input_tokens"], output_tokens),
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
        selected = _served_model(response, response_headers)
        base["selected_model"] = selected
        if not selected or selected in AUTO_MODELS:
            raise RequestError("missing served model for %s" % requested_model, status)
        if requested_model not in AUTO_MODELS and selected != requested_model:
            raise RequestError(
                "router served %s instead of requested %s" % (selected, requested_model),
                status,
            )
        answer = _message_content(response)
        input_tokens, output_tokens = _usage(response, prompt, answer)
        raw = (config.get("models") or {}).get(selected) or (
            (config.get("models") or {}).get(requested_model) or {}
        )
        base.update(
            {
                "input_tokens": input_tokens,
                "output_tokens": output_tokens,
                "cost_usd": _cost(raw, input_tokens, output_tokens),
            }
        )

        base["inference_succeeded"] = True

        async def judge(model: str) -> float:
            judge_payload = {
                "model": model,
                "max_tokens": 512,
                "temperature": 0,
                "messages": _judge_messages(prompt, answer),
                "metadata": {"user_id": "nuri-judge-" + str(uuid.uuid4())},
            }
            async with semaphore:
                _, judged, headers = await _post(
                    args.url, judge_payload, api_key, args.timeout, _pin(model)
                )
            if _served_model(judged, headers) != model:
                raise JudgeIdentityError("unverified served identity for judge %s" % model)
            return _judge_score(_message_content(judged))

        outcomes = await asyncio.gather(
            *(judge(model) for model in args.judge_models), return_exceptions=True
        )
        scores = []
        identity_error = None
        for model, outcome in zip(args.judge_models, outcomes):
            if isinstance(outcome, BaseException) and not isinstance(outcome, Exception):
                raise outcome
            if isinstance(outcome, Exception):
                # Never copy arbitrary provider or transport exception text into reports.
                if isinstance(outcome, JudgeIdentityError):
                    identity_error = outcome
                    reason = "unverified identity"
                elif isinstance(outcome, ValueError):
                    reason = "invalid score"
                else:
                    reason = "judge request failed"
                base["judge_failures"].append({"model": model, "error": reason})
            else:
                scores.append(float(outcome))
        # A substituted judge invalidates the panel even at reduced quorum.
        if identity_error is not None:
            raise identity_error
        base["judge_scores"] = scores
        # An answer is judged only when enough judges score it; a judge outage
        # is neither the model's fault nor evidence of poor quality.
        if len(scores) >= getattr(args, "min_valid_judges", DEFAULT_MIN_VALID_JUDGES):
            base["graded"] = True
            base["quality"] = float(statistics.median(scores))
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
        summaries[model] = {
            "requests": len(rows),
            "succeeded": len(successful),
            "inference_errors": len(rows) - len(successful),
            "errors": sum(bool(row.get("error")) for row in rows),
            "graded": len(graded),
            "ungraded": len(ungraded),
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
    return {
        "formula": QUALITY_COST_FORMULA,
        "all_enabled_evaluated": complete,
        "error_free": error_free,
        "evidence_complete": evidence_complete,
        "compared_models": singles,
        "routing_quality_cost_score": routing_score,
        "single_model_quality_cost_scores": {
            model: _finite_score(summaries[model]) for model in singles
        },
        "beats_every_evaluated_model": beats_evaluated,
        "beats_every_single_model": beats_every,
        "anti_collapse_passed": not bool(anti_collapse["collapse_warning"]),
        "promotion_passed": beats_every and not bool(anti_collapse["collapse_warning"]),
    }


def update_config_skills(
    config: dict[str, Any], results: Sequence[Mapping[str, Any]]
) -> list[str]:
    grouped: dict[str, list[Mapping[str, Any]]] = defaultdict(list)
    for row in results:
        if row["model"] not in AUTO_MODELS and _has_grade(row):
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
        help="valid scores required: 2 or 3 (default 3, config: judge_min_valid)",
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
        configured_minimum = config.get("judge_min_valid", DEFAULT_MIN_VALID_JUDGES)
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
        prompts = evaluation_sample(population, args.limit)
        if len(prompts) != min(args.limit, len(population)):
            parser.error("cannot sample requested prompts from the available difficulty tiers")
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
            "min_valid_judges": args.min_valid_judges,
            "holdout_sha256": hashlib.sha256(args.prompts.read_bytes()).hexdigest(),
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
    return 1 if any(row.get("error") for row in results) else 0


if __name__ == "__main__":
    raise SystemExit(main())
