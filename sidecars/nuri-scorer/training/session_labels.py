#!/usr/bin/env python3
"""Label operator-owned sessions and write one append-only training row each.

Sources:
  router_session  operator-owned router turns, joined to the scoped content
                  capture stream by request_id; never anonymous paid traffic
  pi_session      the operator's Pi JSONL session files

The outcome is deliberately conservative: any repeated tool-error loop,
correction/re-ask, complaint, abandonment, upstream error, refusal, or model
switch after failure makes the session bad. A weekly sample additionally asks
three open-model judges for a quality score; its median is stored on the row.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import json
import math
import os
import pathlib
import re
import statistics
import sys
import tempfile
import threading
import urllib.request
from collections import Counter, defaultdict
from datetime import datetime, timedelta, timezone
from typing import Any, Dict, Iterable, List, Mapping, Optional, Sequence

TRAINING_DIR = pathlib.Path(__file__).resolve().parent
if str(TRAINING_DIR) not in sys.path:
    sys.path.insert(0, str(TRAINING_DIR))
from collect_labels import (  # noqa: E402
    DEFAULT_MIN_VALID_JUDGES,
    JUDGE_MODELS,
    MIN_VALID_JUDGES_CHOICES,
    Embedder,
    append_rows,
    existing_row_ids,
    judge_unavailable,
    psql,
    row_digest,
    validate_judge_models,
)

SOURCE_ROUTER = "router_session"
SOURCE_PI = "pi_session"
SESSION_SOURCES = frozenset({SOURCE_ROUTER, SOURCE_PI})
JUDGE_CADENCE_DAYS = 7
DEFAULT_SAMPLE = 12
DEFAULT_MIN_AGE_MINUTES = 30
MAX_TEXT_CHARS = 200_000
MAX_JUDGE_PROMPT_CHARS = 6_000
MAX_JUDGE_ANSWER_CHARS = 2_000
UPSTREAM_ERROR_CLASSES = frozenset({
    "rate_limited", "auth_rejected", "model_not_found", "upstream_4xx", "upstream_5xx",
    "stream_cut", "stream_stalled", "timeout", "other",
})
CORRECTION = re.compile(
    r"\b(?:no[,!]|not what|that(?:'s| is) (?:wrong|incorrect)|wrong(?: again)?|i said|actually|try again|"
    r"do it again|again please|fix (?:that|this)|you broke|still (?:broken|wrong|failing)|don'?t do that)\b",
    re.IGNORECASE,
)
COMPLAINT = re.compile(
    r"\b(?:this is (?:broken|useless|terrible|awful)|doesn'?t work|not working|why did you|what went wrong|"
    r"you failed|failed again|this sucks|worst|unacceptable|stop doing)\b",
    re.IGNORECASE,
)
REFUSAL = re.compile(
    r"\b(?:i (?:can'?t|cannot|won'?t|am unable to) (?:help|assist|comply|provide|do)|"
    r"i'?m sorry,? (?:but )?i (?:can'?t|cannot)|unable to comply|cannot assist with)\b",
    re.IGNORECASE,
)
TOKEN = re.compile(r"\b(?:nuri_sk_|rk_|sk-)[A-Za-z0-9_-]{8,}\b")
EMAIL = re.compile(r"\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b")
HEX = re.compile(r"\b[0-9a-fA-F]{32,}\b")
ABS_PATH = re.compile(r"(?:/Users|/home|/opt|/var|/tmp|/private)/[^\s\"']+")
URL = re.compile(r"https?://[^\s\"']+")


def now() -> datetime:
    return datetime.now(timezone.utc)


def parse_time(value: Any) -> Optional[datetime]:
    if isinstance(value, (int, float)) and not isinstance(value, bool):
        # Pi message timestamps are milliseconds; router timestamps are strings.
        seconds = float(value) / 1000.0 if float(value) > 10_000_000_000 else float(value)
        try:
            return datetime.fromtimestamp(seconds, timezone.utc)
        except (ValueError, OSError, OverflowError):
            return None
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)
    except ValueError:
        return None


def text_of(content: Any) -> str:
    if isinstance(content, str):
        return content
    if isinstance(content, Mapping):
        if isinstance(content.get("text"), str):
            return content["text"]
        if isinstance(content.get("content"), (str, list, Mapping)):
            return text_of(content["content"])
        return ""
    if isinstance(content, list):
        return "\n".join(part for part in (text_of(item) for item in content) if part)
    return ""


def bounded_text(value: Any) -> str:
    text = text_of(value).strip()
    return text[:MAX_TEXT_CHARS]


def json_loads(value: Any) -> Any:
    if isinstance(value, (Mapping, list)):
        return value
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        return json.loads(value)
    except ValueError:
        return None


def request_prompt(body: Any) -> str:
    payload = json_loads(body)
    if not isinstance(payload, Mapping):
        return ""
    messages = payload.get("messages") or payload.get("input") or payload.get("contents") or []
    if isinstance(messages, str):
        return bounded_text(messages)
    if not isinstance(messages, list):
        return ""
    for message in reversed(messages):
        if not isinstance(message, Mapping):
            continue
        if message.get("role") not in (None, "user"):
            continue
        text = text_of(message.get("content") or message.get("parts") or message.get("text"))
        if text.strip():
            return bounded_text(text)
    return ""


def response_text(payload: Any) -> str:
    if not isinstance(payload, Mapping):
        return ""
    kind = str(payload.get("type") or "")
    if kind == "content_block_delta":
        return text_of((payload.get("delta") or {}).get("text"))
    if kind == "response.output_text.delta":
        return text_of(payload.get("delta"))
    choices = payload.get("choices") or []
    if isinstance(choices, list) and choices:
        choice = choices[0] if isinstance(choices[0], Mapping) else {}
        return text_of((choice.get("message") or {}).get("content") or (choice.get("delta") or {}).get("content"))
    if isinstance(payload.get("content"), list):
        return text_of(payload["content"])
    output = payload.get("output") or []
    if isinstance(output, list):
        parts = []
        for item in output:
            if isinstance(item, Mapping):
                parts.append(text_of(item.get("content")))
        if any(parts):
            return "\n".join(part for part in parts if part)
    candidates = payload.get("candidates") or []
    if isinstance(candidates, list) and candidates:
        candidate = candidates[0] if isinstance(candidates[0], Mapping) else {}
        return text_of((candidate.get("content") or {}).get("parts"))
    return ""


def response_answer(body: Any) -> str:
    if not isinstance(body, str) or not body.strip():
        return ""
    if body.lstrip().startswith("{") or body.lstrip().startswith("["):
        return bounded_text(response_text(json_loads(body)))
    parts = []
    for line in body.splitlines():
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if not data or data == "[DONE]":
            continue
        text = response_text(json_loads(data))
        if text:
            parts.append(text)
    return bounded_text("".join(parts))


def words(text: str) -> set[str]:
    return set(re.findall(r"[a-z0-9]{3,}", text.lower()))


def similar(a: str, b: str) -> bool:
    left, right = words(a), words(b)
    if len(left) < 5 or len(right) < 5:
        return False
    return len(left & right) / max(1, len(left | right)) >= 0.75


def prompt_signals(prompts: Sequence[str]) -> Dict[str, int]:
    corrections = sum(bool(CORRECTION.search(text)) for text in prompts)
    complaints = sum(bool(COMPLAINT.search(text)) for text in prompts)
    reasks = 0
    for index, text in enumerate(prompts):
        if any(similar(text, previous) for previous in prompts[:index]):
            reasks += 1
    return {"correction_count": corrections, "complaint_count": complaints, "reask_count": reasks}


def tool_error_counts(value: Any) -> int:
    payload = json_loads(value)
    if not isinstance(payload, Mapping):
        return 0
    total = 0
    for item in payload.values():
        if isinstance(item, Mapping):
            try:
                total += max(0, int(item.get("errors") or 0))
            except (TypeError, ValueError, OverflowError):
                continue
    return total


def classify(candidate: Mapping[str, Any]) -> Dict[str, Any]:
    reasons = []
    if int(candidate.get("max_consecutive_tool_errors") or 0) >= 3:
        reasons.append("repeated_tool_errors")
    if int(candidate.get("correction_count") or 0):
        reasons.append("user_correction")
    if int(candidate.get("reask_count") or 0):
        reasons.append("repeated_request")
    if int(candidate.get("complaint_count") or 0):
        reasons.append("explicit_complaint")
    if candidate.get("abandoned"):
        reasons.append("abandoned_mid_task")
    if int(candidate.get("upstream_error_count") or 0):
        reasons.append("upstream_errors")
    if int(candidate.get("refusal_count") or 0):
        reasons.append("refusal")
    if candidate.get("model_switch_after_failure"):
        reasons.append("model_switch_after_failure")
    outcome = "bad" if reasons else "good"
    return {
        "outcome": outcome,
        "failure_modes": reasons,
        "difficulty": 0.20 if outcome == "good" else 0.80,
        "difficulty_basis": "session_outcome_proxy",
    }


def finish_candidate(candidate: Dict[str, Any]) -> Dict[str, Any]:
    prompts = candidate.get("user_prompts") or []
    candidate.update(prompt_signals(prompts))
    candidate.update(classify(candidate))
    models = candidate.get("routed_models") or []
    candidate["model"] = Counter(models).most_common(1)[0][0] if models else ""
    candidate["prompt"] = candidate.get("prompt") or (prompts[0] if prompts else "")
    candidate["latest_user_text"] = prompts[-1] if prompts else candidate["prompt"]
    candidate["session_hash"] = hashlib.sha256(
        f"{candidate['source']}|{candidate['session_id']}".encode("utf-8")
    ).hexdigest()
    candidate["row_id"] = row_digest(str(candidate["source"]), str(candidate["session_id"]))
    candidate["turn_index"] = len(candidate.get("turn_features") or [])
    candidate["estimated_input_tokens"] = max(1, int(candidate.get("estimated_input_tokens") or (len(candidate["prompt"]) + 3) // 4))
    candidate["has_tools"] = bool(candidate.get("tool_call_count")) or bool(candidate.get("tool_error_count"))
    candidate["consecutive_tool_errors"] = int(candidate.get("max_consecutive_tool_errors") or 0)
    candidate["session_pinned"] = bool(candidate.get("session_pinned"))
    candidate["conversation_messages"] = candidate.get("conversation_messages") or [
        {"role": "user", "text": candidate["prompt"]}
    ]
    return candidate


def pi_candidates(root: pathlib.Path, min_age: timedelta) -> Iterable[Dict[str, Any]]:
    for path in sorted(root.glob("**/*.jsonl")):
        session_id = path.stem
        started = ended = None
        prompt = ""
        prompts: List[str] = []
        models: List[str] = []
        turns: List[Dict[str, Any]] = []
        messages: List[Dict[str, str]] = []
        current_model = ""
        tool_errors = consecutive = max_consecutive = 0
        upstream_errors = refusals = tool_calls = corrections = complaints = 0
        failure_seen = switch_after_failure = False
        last_role = ""
        last_stop = ""
        cost = 0.0
        latency: List[float] = []
        has_images = False
        effort = ""
        answer = ""
        try:
            handle = path.open("r", encoding="utf-8", errors="replace")
        except OSError:
            continue
        with handle:
            for line in handle:
                try:
                    event = json.loads(line)
                except ValueError:
                    continue
                stamp = parse_time(event.get("timestamp"))
                if stamp:
                    started = started or stamp
                    ended = stamp
                kind = event.get("type")
                if kind == "session":
                    session_id = str(event.get("id") or session_id)
                elif kind == "model_change":
                    model = str(event.get("modelId") or "")
                    if model:
                        if failure_seen and current_model and model != current_model:
                            switch_after_failure = True
                        current_model = model
                        models.append(model)
                elif kind == "thinking_level_change":
                    effort = str(event.get("thinkingLevel") or effort)
                elif kind != "message":
                    continue
                message = event.get("message") or {}
                role = message.get("role")
                last_role = role or last_role
                if role == "user":
                    text = bounded_text(message.get("content"))
                    if text:
                        prompt = prompt or text
                        prompts.append(text)
                        messages.append({"role": "user", "text": text})
                        corrections += bool(CORRECTION.search(text))
                        complaints += bool(COMPLAINT.search(text))
                    has_images = has_images or "image" in json.dumps(message.get("content"), default=str)
                elif role == "assistant":
                    model = str(message.get("model") or current_model)
                    if model:
                        if failure_seen and current_model and model != current_model:
                            switch_after_failure = True
                        current_model = model
                        models.append(model)
                    content = message.get("content") or []
                    answer = bounded_text(content)
                    if answer:
                        messages.append({"role": "assistant", "text": answer})
                    calls = sum(isinstance(item, Mapping) and item.get("type") == "toolCall" for item in content) if isinstance(content, list) else 0
                    tool_calls += calls
                    stop = str(message.get("stopReason") or "")
                    last_stop = stop
                    error = stop in {"error", "aborted"}
                    refusal = bool(REFUSAL.search(answer))
                    upstream_errors += error
                    refusals += refusal
                    failure_seen = failure_seen or error or refusal
                    usage = message.get("usage") or {}
                    try:
                        cost += float((usage.get("cost") or {}).get("total") or 0)
                    except (TypeError, ValueError, OverflowError):
                        pass
                    duration = message.get("durationMs")
                    if isinstance(duration, (int, float)) and not isinstance(duration, bool):
                        latency.append(float(duration))
                    turns.append({
                        "model": model, "latency_ms": duration, "error_class": "upstream_error" if error else "",
                        "refusal": refusal, "user_prompt": False, "tool_errors": 0, "tool_calls": calls,
                        "effort": str(message.get("thinkingLevel") or effort), "cost_usd": (usage.get("cost") or {}).get("total"),
                    })
                elif role == "toolResult":
                    error = bool(message.get("isError"))
                    tool_errors += error
                    consecutive = consecutive + 1 if error else 0
                    max_consecutive = max(max_consecutive, consecutive)
                    failure_seen = failure_seen or error
        if not prompt or not ended or now() - ended < min_age:
            continue
        abandoned = last_role != "assistant" or last_stop in {"toolUse", "error", "aborted", ""}
        signals = prompt_signals(prompts)
        candidate = {
            "source": SOURCE_PI, "session_id": session_id, "started_at": started.isoformat() if started else "",
            "ended_at": ended.isoformat(), "prompt": prompt, "user_prompts": prompts,
            "routed_models": list(dict.fromkeys(models)), "turn_features": turns,
            "conversation_messages": messages, "answer": answer, "tool_error_count": tool_errors,
            "max_consecutive_tool_errors": max_consecutive, "upstream_error_count": upstream_errors,
            "refusal_count": refusals, "model_switch_after_failure": switch_after_failure,
            "abandoned": abandoned, "finished": not abandoned, "tool_call_count": tool_calls,
            "has_images": has_images, "session_pinned": False, "cost_usd": round(cost, 6),
            "max_latency_ms": max(latency) if latency else None,
            "correction_count": signals["correction_count"] + corrections,
            "complaint_count": signals["complaint_count"] + complaints,
            "reask_count": signals["reask_count"],
        }
        yield finish_candidate(candidate)


def telemetry_rows(container: str, days: int, limit: int) -> List[Dict[str, Any]]:
    sql = (
        "BEGIN READ ONLY; SELECT coalesce(json_agg(turns), '[]'::json)::text FROM ("
        "SELECT request_id, timestamp, session_id, encode(session_key, 'hex') AS session_key, "
        "decision_model, chosen_score, effort_selected, effort_sent, effort_source, decision_reason, "
        "pin_tier, sticky_hit, route_latency_ms, upstream_latency_ms, total_latency_ms, error_class, "
        "failure_owner, actual_input_cost_usd, actual_output_cost_usd, latest_tool_call_counts, "
        "user_prompt, stop_reason, upstream_finish_reason, upstream_status_code, turn_type, capture_mode, "
        "estimated_input_tokens, tool_use_blocks "
        "FROM router.model_router_request_telemetry "
        "WHERE span_type = 'router.upstream' AND timestamp >= now() - interval '%d days' "
        "ORDER BY timestamp DESC LIMIT %d) turns; COMMIT;" % (days, limit)
    )
    payload = json.loads(psql(container, sql) or "[]")
    return [row for row in payload if isinstance(row, Mapping)]


def router_candidates(args: argparse.Namespace, min_age: timedelta) -> Iterable[Dict[str, Any]]:
    allowlist = {item.strip() for item in args.owner_token_ids.split(",") if item.strip()}
    internal = str(args.capture_internal).lower() in {"1", "true", "yes"}
    captures: Dict[str, Dict[str, Any]] = {}
    for path in sorted(args.capture_dir.glob("turns-*.jsonl")):
        try:
            lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
        except OSError:
            continue
        for line in lines:
            try:
                record = json.loads(line)
            except ValueError:
                continue
            if not isinstance(record, Mapping):
                continue
            source = str(record.get("source") or "")
            owned = source == "nuri_token" and str(record.get("token_id") or "") in allowlist
            if not owned and not (internal and source == "internal"):
                continue
            request_id = str(record.get("request_id") or "")
            if request_id:
                captures[request_id] = dict(record)
    if not captures:
        return
    telemetry = {str(row.get("request_id")): row for row in telemetry_rows(args.pg_container, args.days, args.turn_limit)}
    groups: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
    for request_id, capture in captures.items():
        row = telemetry.get(request_id)
        if row is None or row.get("turn_type") not in {"main_loop", "tool_result"}:
            continue
        session_id = str(row.get("session_id") or row.get("session_key") or request_id)
        prompt = request_prompt(capture.get("request_body"))
        answer = response_answer(capture.get("response_body"))
        errors = tool_error_counts(row.get("latest_tool_call_counts"))
        error_class = str(row.get("error_class") or "")
        refusal = error_class == "refusal" or bool(REFUSAL.search(answer))
        upstream = error_class in UPSTREAM_ERROR_CLASSES or row.get("failure_owner") == "provider"
        cost_micros = int(row.get("actual_input_cost_usd") or 0) + int(row.get("actual_output_cost_usd") or 0)
        turn = {
            "request_id": request_id, "timestamp": row.get("timestamp"), "model": row.get("decision_model"),
            "score": row.get("chosen_score"), "effort": row.get("effort_sent") or row.get("effort_selected"),
            "effort_source": row.get("effort_source"), "pin_reason": row.get("decision_reason"),
            "pin_tier": row.get("pin_tier"), "latency_ms": row.get("total_latency_ms"),
            "route_latency_ms": row.get("route_latency_ms"), "error_class": error_class,
            "refusal": refusal, "upstream_error": upstream, "user_prompt": bool(row.get("user_prompt")),
            "tool_errors": errors, "tool_calls": row.get("tool_use_blocks") or 0,
            "cost_usd": cost_micros / 1_000_000, "prompt": prompt, "answer": answer,
            "sticky_hit": bool(row.get("sticky_hit")),
        }
        groups[session_id].append(turn)
    for session_id, turns in groups.items():
        turns.sort(key=lambda item: str(item.get("timestamp") or ""))
        prompts = [str(turn["prompt"]) for turn in turns if turn.get("user_prompt") and turn.get("prompt")]
        prompt = prompts[0] if prompts else str(turns[0].get("prompt") or "")
        if not prompt:
            continue
        ended = parse_time(turns[-1].get("timestamp"))
        if not ended or now() - ended < min_age:
            continue
        consecutive = max_consecutive = tool_errors = upstream_errors = refusals = tool_calls = 0
        failure_seen = switch_after_failure = False
        previous_model = ""
        latencies = []
        cost = 0.0
        tokens = 0
        messages = []
        for turn in turns:
            model = str(turn.get("model") or "")
            if failure_seen and previous_model and model and model != previous_model:
                switch_after_failure = True
            previous_model = model or previous_model
            errors = int(turn.get("tool_errors") or 0)
            tool_errors += errors
            consecutive = consecutive + errors if errors else 0
            max_consecutive = max(max_consecutive, consecutive)
            upstream_errors += bool(turn.get("upstream_error"))
            refusals += bool(turn.get("refusal"))
            failure_seen = failure_seen or bool(turn.get("upstream_error")) or bool(turn.get("refusal")) or bool(errors)
            tool_calls += int(turn.get("tool_calls") or 0)
            cost += float(turn.get("cost_usd") or 0)
            if isinstance(turn.get("latency_ms"), (int, float)):
                latencies.append(float(turn["latency_ms"]))
            if turn.get("prompt"):
                messages.append({"role": "user", "text": str(turn["prompt"])})
            if turn.get("answer"):
                messages.append({"role": "assistant", "text": str(turn["answer"])})
        # The telemetry query did not select estimated tokens per turn above;
        # keep the prompt estimate unless a turn carries one.
        tokens = sum(int(turn.get("estimated_input_tokens") or 0) for turn in turns)
        last = turns[-1]
        abandoned = str(last.get("stop_reason") or "") in {"tool_use", "toolUse", "error"} or bool(last.get("error_class"))
        candidate = {
            "source": SOURCE_ROUTER, "session_id": session_id,
            "started_at": turns[0].get("timestamp"), "ended_at": turns[-1].get("timestamp"),
            "prompt": prompt, "user_prompts": prompts,
            "routed_models": list(dict.fromkeys(str(turn.get("model")) for turn in turns if turn.get("model"))),
            "turn_features": [{key: value for key, value in turn.items() if key not in {"prompt", "answer"}} for turn in turns],
            "conversation_messages": messages, "answer": str(last.get("answer") or ""),
            "tool_error_count": tool_errors, "max_consecutive_tool_errors": max_consecutive,
            "upstream_error_count": upstream_errors, "refusal_count": refusals,
            "model_switch_after_failure": switch_after_failure, "abandoned": abandoned,
            "finished": not abandoned, "tool_call_count": tool_calls,
            "has_images": any("image" in json.dumps(captures.get(str(turn.get("request_id")), {}).get("request_body", "")) for turn in turns),
            "session_pinned": any(turn.get("sticky_hit") for turn in turns),
            "cost_usd": round(cost, 6), "max_latency_ms": max(latencies) if latencies else None,
            "estimated_input_tokens": tokens or (len(prompt) + 3) // 4,
        }
        yield finish_candidate(candidate)


def judge_instruction(candidate: Mapping[str, Any]) -> str:
    signals = {
        "turns": candidate.get("turn_index"), "tool_errors": candidate.get("tool_error_count"),
        "corrections": candidate.get("correction_count"), "complaints": candidate.get("complaint_count"),
        "upstream_errors": candidate.get("upstream_error_count"), "refusals": candidate.get("refusal_count"),
        "abandoned": candidate.get("abandoned"), "outcome": candidate.get("outcome"),
    }
    return (
        "Rate the quality of this coding-agent session from 0.0 (failed or unusable) to 1.0 "
        "(fully completed the request). Judge the request, observed signals and final answer, "
        "not writing style. Return only JSON like {\"quality\": 0.8}.\n\nSIGNALS: "
        + json.dumps(signals, sort_keys=True)
        + "\n\nREQUEST:\n" + str(candidate.get("prompt") or "")[:MAX_JUDGE_PROMPT_CHARS]
        + "\n\nFINAL ANSWER:\n" + str(candidate.get("answer") or "")[:MAX_JUDGE_ANSWER_CHARS]
    )


def judge_score(text: str) -> float:
    payload = json_loads(text)
    value = payload.get("quality") if isinstance(payload, Mapping) else payload
    if value is None:
        match = re.search(r'"quality"\s*:\s*(0(?:\.\d+)?|1(?:\.0+)?)', text or "")
        if not match:
            raise ValueError("judge returned no quality score")
        value = match.group(1)
    score = float(value)
    if not math.isfinite(score) or not 0 <= score <= 1:
        raise ValueError("judge quality outside [0, 1]")
    return score


def judge_session(
    args: argparse.Namespace,
    token: str,
    candidate: Mapping[str, Any],
    panel: Sequence[str],
    min_valid: int,
    unavailable: Dict[str, str],
    unavailable_lock: threading.Lock,
) -> Optional[Dict[str, Any]]:
    scores: List[float] = []
    models: List[str] = []
    for model in panel:
        with unavailable_lock:
            skipped = model in unavailable
        if skipped:
            continue
        body = {"model": model, "max_tokens": 64, "messages": [{"role": "user", "content": judge_instruction(candidate)}]}
        request = urllib.request.Request(
            args.base_url.rstrip("/") + "/v1/chat/completions",
            data=json.dumps(body).encode("utf-8"),
            headers={"content-type": "application/json", "authorization": "Bearer " + token},
        )
        try:
            with urllib.request.urlopen(request, timeout=args.judge_timeout) as response:
                payload = json.loads(response.read().decode("utf-8"))
            choices = payload.get("choices") or []
            message = (choices[0].get("message") or {}) if choices else {}
            scores.append(judge_score(str(message.get("content") or "")))
        except Exception as exc:  # noqa: BLE001 - one failed judge never discards the other scores
            # An unavailable provider/model (401/402/403/502/503/504 or a network
            # failure) is skipped for the rest of the run; an invalid score is a
            # per-response failure and the judge stays callable. Shared with
            # collect_labels.judge_unavailable (issue #87, PR #512).
            if judge_unavailable(exc):
                with unavailable_lock:
                    unavailable.setdefault(model, "unavailable")
            continue
        models.append(model)
    if len(scores) < min_valid:
        return None
    quality = float(statistics.median(scores))
    return {"judge_models": models, "judge_scores": scores, "judge_quality": quality}


def weekly_judge(args: argparse.Namespace, candidates: Sequence[Dict[str, Any]], state: Dict[str, Any]) -> int:
    token = os.environ.get("NURI_OPERATOR_TOKEN", "")
    last = parse_time(state.get("judge_last_run"))
    due = args.force_judge or last is None or now() - last >= timedelta(days=JUDGE_CADENCE_DAYS)
    if not due or not token or not candidates:
        return 0
    # Fail closed here too, not only at the CLI: a programmatic caller must not
    # be able to count the same judge twice or let an alias judge a session.
    try:
        panel = validate_judge_models(getattr(args, "judge_models", None) or list(JUDGE_MODELS))
    except ValueError as exc:
        raise SystemExit("fail closed: %s" % exc) from None
    min_valid = int(getattr(args, "min_valid_judges", DEFAULT_MIN_VALID_JUDGES))
    if not 2 <= min_valid <= len(panel):
        raise SystemExit("fail closed: --min-valid-judges must be between 2 and the number of judge models")
    sample = sorted(candidates, key=lambda item: str(item.get("row_id")))[:args.sample]
    # A judge whose provider/model is unavailable is skipped for the rest of the
    # run instead of being called (and timing out) once per session. The skip is
    # per run only: the next weekly run re-probes it.
    unavailable_lock = threading.Lock()
    unavailable: Dict[str, str] = {}
    judged = 0
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.judge_concurrency) as pool:
        verdicts = list(
            pool.map(
                lambda item: judge_session(args, token, item, panel, min_valid, unavailable, unavailable_lock),
                sample,
            )
        )
    for candidate, verdict in zip(sample, verdicts):
        if verdict:
            candidate.update(verdict)
            candidate["difficulty"] = round(1.0 - verdict["judge_quality"], 4)
            candidate["difficulty_basis"] = "1_minus_median_open_model_quality"
            judged += 1
    state["judge_last_run"] = now().isoformat()
    # Sorted model IDs only: never a credential, prompt or provider error body.
    state["unavailable_judges"] = sorted(unavailable)
    return judged


def training_row(candidate: Mapping[str, Any], embedding: Sequence[float]) -> Dict[str, Any]:
    row = {key: candidate[key] for key in (
        "row_id", "source", "session_hash", "prompt", "prompt_text", "latest_user_text", "model",
        "routed_models", "outcome", "failure_modes", "difficulty", "difficulty_basis",
        "estimated_input_tokens", "has_tools", "consecutive_tool_errors", "turn_index", "has_images",
        "session_pinned", "conversation_messages", "turn_features", "answer", "tool_error_count",
        "max_consecutive_tool_errors", "upstream_error_count", "refusal_count", "correction_count",
        "complaint_count", "reask_count", "cost_usd", "max_latency_ms", "started_at", "ended_at",
    ) if key in candidate}
    row["prompt_text"] = candidate.get("prompt", "")
    row["embedding"] = list(embedding)
    row["labelled_at"] = now().isoformat()
    for key in ("judge_models", "judge_scores", "judge_quality"):
        if key in candidate:
            row[key] = candidate[key]
    return row


def read_jsonl(path: pathlib.Path) -> Iterable[Dict[str, Any]]:
    try:
        lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return
    for line in lines:
        try:
            row = json.loads(line)
        except ValueError:
            continue
        if isinstance(row, Mapping):
            yield dict(row)


def candidate_files(value: str) -> List[pathlib.Path]:
    path = pathlib.Path(value).expanduser()
    if path.is_dir():
        return sorted(path.glob("*.jsonl"))
    return [path] if path.is_file() else []


def load_state(path: pathlib.Path) -> Dict[str, Any]:
    try:
        state = json.loads(path.read_text(encoding="utf-8"))
        return state if isinstance(state, dict) else {}
    except (OSError, ValueError):
        return {}


def save_state(path: pathlib.Path, state: Mapping[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = tempfile.NamedTemporaryFile("w", encoding="utf-8", dir=path.parent, delete=False)
    with temporary:
        temporary.write(json.dumps(state, indent=2, sort_keys=True) + "\n")
    os.chmod(temporary.name, 0o600)
    os.replace(temporary.name, path)


def session_rows(labelled: pathlib.Path) -> List[Dict[str, Any]]:
    rows = []
    for path in sorted(labelled.glob("*.jsonl")):
        for row in read_jsonl(path):
            if row.get("source") in SESSION_SOURCES:
                rows.append(row)
    return rows


def redact(text: str) -> str:
    text = TOKEN.sub("<credential>", text)
    text = EMAIL.sub("<email>", text)
    text = HEX.sub("<hash>", text)
    text = ABS_PATH.sub("<path>", text)
    text = URL.sub("<url>", text)
    return re.sub(r"\s+", " ", text).strip()


def write_report(path: pathlib.Path, rows: Sequence[Mapping[str, Any]]) -> None:
    by_source_outcome: Counter = Counter((str(row.get("source")), str(row.get("outcome"))) for row in rows)
    failures: Counter = Counter(mode for row in rows for mode in row.get("failure_modes") or [])
    models: Dict[str, Counter] = defaultdict(Counter)
    refusals: Counter = Counter()
    for row in rows:
        outcome = str(row.get("outcome"))
        for model in row.get("routed_models") or []:
            models[str(model)][outcome] += 1
        if int(row.get("refusal_count") or 0):
            refusals[str(row.get("model") or "unknown")] += int(row["refusal_count"])
    outliers = sorted(
        (row for row in rows if isinstance(row.get("max_latency_ms"), (int, float))),
        key=lambda row: float(row["max_latency_ms"]), reverse=True,
    )[:5]
    bad = sorted(
        (row for row in rows if row.get("outcome") == "bad"),
        key=lambda row: (len(row.get("failure_modes") or []), int(row.get("tool_error_count") or 0)),
        reverse=True,
    )[:5]
    lines = [
        "# Nuri session behaviour %s" % now().strftime("%F"), "",
        "Scope: operator-owned router sessions and operator Pi sessions only. No anonymous paid traffic.", "",
        "## Sessions by outcome", "", "| Source | Good | Bad |", "| --- | ---: | ---: |",
    ]
    for source in sorted(SESSION_SOURCES):
        lines.append("| %s | %d | %d |" % (source, by_source_outcome[(source, "good")], by_source_outcome[(source, "bad")]))
    lines += ["", "## Top failure modes", "", "| Failure mode | Sessions |", "| --- | ---: |"]
    lines += ["| %s | %d |" % (mode, count) for mode, count in failures.most_common(10)] or ["| none | 0 |"]
    lines += ["", "## Model win/loss per outcome", "", "| Model | Good sessions | Bad sessions | Good rate |", "| --- | ---: | ---: | ---: |"]
    for model, counts in sorted(models.items()):
        total = counts["good"] + counts["bad"]
        lines.append("| %s | %d | %d | %.0f%% |" % (model, counts["good"], counts["bad"], 100 * counts["good"] / total if total else 0))
    lines += ["", "## Refusals", "", "Total refusal events: %d." % sum(refusals.values())]
    lines += ["| Model | Refusals |", "| --- | ---: |"]
    lines += ["| %s | %d |" % item for item in refusals.most_common()] or ["| none | 0 |"]
    lines += ["", "## Latency outliers", "", "| Session | Model | Outcome | Max turn latency ms |", "| --- | --- | --- | ---: |"]
    for row in outliers:
        lines.append("| %s | %s | %s | %.0f |" % (str(row.get("session_hash"))[:12], row.get("model"), row.get("outcome"), float(row["max_latency_ms"])))
    if not outliers:
        lines.append("| none | | | |")
    lines += ["", "## Five sessions that went badly (redacted)", ""]
    for index, row in enumerate(bad, 1):
        lines += [
            "%d. Session `%s` — %s; models: %s; turns: %s." % (
                index, str(row.get("session_hash"))[:12], ", ".join(row.get("failure_modes") or []),
                ", ".join(row.get("routed_models") or []), row.get("turn_index"),
            ),
            "   Prompt: %s" % redact(str(row.get("prompt") or ""))[:240],
        ]
    if not bad:
        lines.append("No bad operator-owned sessions were labelled.")
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = tempfile.NamedTemporaryFile("w", encoding="utf-8", dir=path.parent, delete=False)
    with temporary:
        temporary.write("\n".join(lines) + "\n")
    os.replace(temporary.name, path)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=os.environ.get("NURI_ROOT", "/opt/nuri-router"))
    parser.add_argument("--sources", default=f"{SOURCE_ROUTER},{SOURCE_PI}")
    parser.add_argument("--pi-root", default=str(pathlib.Path.home() / ".pi/agent/sessions"))
    parser.add_argument("--pi-candidates", default="", help="staged Pi candidate JSONL file or directory")
    parser.add_argument("--candidates-output", default="", help="extract Pi candidates locally without labelling")
    parser.add_argument("--capture-dir", default="")
    parser.add_argument("--owner-token-ids", default=os.environ.get("NURI_TRAINING_CAPTURE_TOKEN_IDS", ""))
    parser.add_argument("--capture-internal", default=os.environ.get("NURI_TRAINING_CAPTURE_INTERNAL", "false"))
    parser.add_argument("--days", type=int, default=7)
    parser.add_argument("--turn-limit", type=int, default=50_000)
    parser.add_argument("--min-age-minutes", type=int, default=DEFAULT_MIN_AGE_MINUTES)
    parser.add_argument("--sample", type=int, default=DEFAULT_SAMPLE)
    parser.add_argument("--judge-models", default=",".join(JUDGE_MODELS))
    parser.add_argument(
        "--min-valid-judges",
        type=int,
        choices=MIN_VALID_JUDGES_CHOICES,
        default=DEFAULT_MIN_VALID_JUDGES,
        help="valid judge scores required before a session gets a quality label (default: %d)"
        % DEFAULT_MIN_VALID_JUDGES,
    )
    parser.add_argument("--judge-timeout", type=int, default=120)
    parser.add_argument("--judge-concurrency", type=int, default=2)
    parser.add_argument("--base-url", default=os.environ.get("NURI_BASE_URL", "http://127.0.0.1:8080"))
    parser.add_argument("--pg-container", default=os.environ.get("NURI_PG_CONTAINER", "nuri-router-postgres-1"))
    parser.add_argument("--embedder-container", default=os.environ.get("NURI_EMBEDDER_CONTAINER", "nuri-router-nuri-embedder-1"))
    parser.add_argument("--embedder-url", default="")
    parser.add_argument("--force-judge", action="store_true")
    parser.add_argument("--report-only", action="store_true")
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    try:
        args.judge_models = validate_judge_models(args.judge_models.split(","))
    except ValueError as exc:
        parser.error(str(exc))
    if len(args.judge_models) != 3:
        parser.error("exactly three --judge-models are required for a median")
    if args.min_valid_judges > len(args.judge_models):
        parser.error("--min-valid-judges cannot exceed the number of judge models")
    root = pathlib.Path(args.root)
    labelled = root / "training/labelled"
    args.capture_dir = pathlib.Path(args.capture_dir) if args.capture_dir else root / "training/captured"
    min_age = timedelta(minutes=max(0, args.min_age_minutes))

    if args.candidates_output:
        wanted = {item.strip() for item in args.sources.split(",") if item.strip()}
        candidates: List[Dict[str, Any]] = []
        if SOURCE_PI in wanted:
            if args.pi_candidates:
                for path in candidate_files(args.pi_candidates):
                    candidates.extend(row for row in read_jsonl(path) if row.get("source") == SOURCE_PI)
            else:
                candidates.extend(pi_candidates(pathlib.Path(args.pi_root).expanduser(), min_age))
        output = pathlib.Path(args.candidates_output)
        output.parent.mkdir(parents=True, exist_ok=True)
        with output.open("w", encoding="utf-8") as handle:
            for candidate in candidates:
                handle.write(json.dumps(candidate, sort_keys=True, separators=(",", ":")) + "\n")
        print(json.dumps({"candidates": len(candidates), "output": str(output)}, sort_keys=True))
        return 0

    labelled.mkdir(parents=True, exist_ok=True)
    if args.report_only:
        rows = session_rows(labelled)
        write_report(root / "reports" / ("behaviour-%s.md" % now().strftime("%F")), rows)
        print(json.dumps({"sessions": len(rows), "report": "written"}, sort_keys=True))
        return 0

    wanted = {item.strip() for item in args.sources.split(",") if item.strip()}
    candidates: List[Dict[str, Any]] = []
    consumed: List[pathlib.Path] = []
    if SOURCE_PI in wanted:
        if args.pi_candidates:
            for path in candidate_files(args.pi_candidates):
                candidates.extend(row for row in read_jsonl(path) if row.get("source") == SOURCE_PI)
                consumed.append(path)
        else:
            candidates.extend(pi_candidates(pathlib.Path(args.pi_root).expanduser(), min_age))
    if SOURCE_ROUTER in wanted:
        candidates.extend(router_candidates(args, min_age))

    seen = existing_row_ids(labelled)
    pending = [candidate for candidate in candidates if candidate.get("prompt") and candidate.get("row_id") not in seen]
    state_path = root / "state/session-labels.json"
    state = load_state(state_path)
    judged = weekly_judge(args, pending, state) if not args.dry_run else 0
    written = 0
    if pending and not args.dry_run:
        embedder = Embedder(args.embedder_container, args.embedder_url)
        vectors = embedder.embed([str(candidate["prompt"]) for candidate in pending])
        rows = [training_row(candidate, vectors[str(candidate["prompt"])]) for candidate in pending]
        written = append_rows(labelled / ("session_labels-%s.jsonl" % now().strftime("%F")), rows)
        for candidate in pending:
            seen[str(candidate["row_id"])] = 1
        for path in consumed:
            path.unlink(missing_ok=True)
        save_state(state_path, state)
    elif consumed and not args.dry_run:
        for path in consumed:
            path.unlink(missing_ok=True)
        save_state(state_path, state)

    rows = session_rows(labelled)
    if not args.dry_run:
        write_report(root / "reports" / ("behaviour-%s.md" % now().strftime("%F")), rows)
    totals: Counter = Counter((str(row.get("source")), str(row.get("outcome"))) for row in rows)
    summary = {
        "new": written, "judged": judged, "sessions": len(rows),
        "counts": {f"{source}:{outcome}": count for (source, outcome), count in sorted(totals.items())},
        "unavailable_judges": state.get("unavailable_judges", []),
        "dry_run": bool(args.dry_run),
    }
    print(json.dumps(summary, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
