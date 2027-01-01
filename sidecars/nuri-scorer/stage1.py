"""Deterministic, allocation-light features and rules for the first routing stage."""

from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Any, Mapping

ESCALATION_MODEL = "moonshotai/kimi-k3.1"
# The greeting target must be a model the open-only product offers: Go filters
# candidates before this rule runs, and a rule naming an absent model degrades
# to the best eligible utility. minimax/minimax-m3.1-flash is open-source with
# published weights, carries a native MiniMax binding and is the cheapest
# measured MiniMax row in config/nuri-models.yaml. minimax/minimax-m4 left the
# open pool when its first-party weights stayed unpublished (#662, #664).
GREETING_MODEL = "minimax/minimax-m3.1-flash"

NUMERIC_FEATURE_NAMES = (
    "estimated_input_tokens",
    "has_tools",
    "consecutive_tool_errors",
    "turn_index",
    "has_images",
    "session_pinned",
    "prompt_chars",
    "latest_user_chars",
    "message_count",
    "tool_call_count",
)
MODEL_NUMERIC_FEATURE_NAMES = NUMERIC_FEATURE_NAMES + ("embedding_available",)
EMBEDDING_DIM = 512
FEATURE_NAMES = tuple(f"embedding_{index}" for index in range(EMBEDDING_DIM)) + MODEL_NUMERIC_FEATURE_NAMES

_ERROR_MARKER = re.compile(
    r"(?:\btool(?:\s+call)?\s+(?:error|failed|failure)\b|\berror\s*:|\bexception\b|\btraceback\b|\bexit(?:ed)?\s+(?:code\s+)?[1-9])",
    re.IGNORECASE,
)
_GREETING = re.compile(
    r"(?:hi|hello|hey|hola|bonjour|hi there|hello there|hey there|good morning|good afternoon|good evening)[!. ]*",
    re.IGNORECASE,
)


@dataclass(frozen=True)
class Stage1Features:
    estimated_input_tokens: int
    has_tools: bool
    consecutive_tool_errors: int
    turn_index: int
    has_images: bool
    session_pinned: bool
    prompt_chars: int
    latest_user_chars: int
    message_count: int
    tool_call_count: int

    def numeric_features(self, embedding_available: bool = False) -> list[float]:
        values = (
            self.estimated_input_tokens,
            self.has_tools,
            self.consecutive_tool_errors,
            self.turn_index,
            self.has_images,
            self.session_pinned,
            self.prompt_chars,
            self.latest_user_chars,
            self.message_count,
            self.tool_call_count,
            embedding_available,
        )
        return [float(value) for value in values]


@dataclass(frozen=True)
class Stage1Rule:
    target_model: str
    difficulty: float


def _nonnegative_int(value: Any, default: int = 0) -> int:
    if isinstance(value, bool):
        return default
    try:
        return max(0, int(value))
    except (TypeError, ValueError, OverflowError):
        return default


def _message_error_events(message: Mapping[str, Any]) -> list[bool]:
    results = message.get("tool_results") or []
    if isinstance(results, list) and results:
        events: list[bool] = []
        for result in results:
            if not isinstance(result, Mapping):
                events.append(False)
                continue
            text = result.get("text") if isinstance(result.get("text"), str) else ""
            events.append(bool(result.get("is_error")) or bool(_ERROR_MARKER.search(text)))
        return events
    role = message.get("role")
    text = message.get("text") if isinstance(message.get("text"), str) else ""
    if role in {"tool", "tool_result"}:
        return [bool(_ERROR_MARKER.search(text))]
    return []


def consecutive_tool_errors(messages: list[Mapping[str, Any]]) -> int:
    """Count the trailing run of failed tool results, ignoring prose between them."""
    events = [event for message in messages for event in _message_error_events(message)]
    count = 0
    for failed in reversed(events):
        if not failed:
            break
        count += 1
    return count


def extract_stage1(request: Mapping[str, Any]) -> Stage1Features:
    prompt = request.get("prompt_text") if isinstance(request.get("prompt_text"), str) else ""
    latest = request.get("latest_user_text") if isinstance(request.get("latest_user_text"), str) else ""
    raw_messages = request.get("conversation_messages") or []
    messages = [message for message in raw_messages if isinstance(message, Mapping)] if isinstance(raw_messages, list) else []
    tools = request.get("tools") or []
    available = request.get("available_tools") or []
    invoked = request.get("invoked_tools") or []
    tool_call_count = sum(
        len(message.get("tool_calls") or [])
        for message in messages
        if isinstance(message.get("tool_calls") or [], list)
    )
    estimated = _nonnegative_int(
        request.get("estimated_input_tokens"),
        (len(prompt) + 3) // 4,
    )
    return Stage1Features(
        estimated_input_tokens=estimated,
        has_tools=bool(request.get("has_tools")) or bool(tools) or bool(available) or bool(invoked) or tool_call_count > 0,
        # Live requests carry the conversation; exported training rows carry
        # only the precomputed streak and must not have it silently zeroed.
        consecutive_tool_errors=consecutive_tool_errors(messages) if messages else _nonnegative_int(request.get("consecutive_tool_errors")),
        turn_index=_nonnegative_int(request.get("turn_index")),
        has_images=bool(request.get("has_images")),
        session_pinned=bool(str(request.get("previous_served_model") or "").strip()),
        prompt_chars=len(prompt),
        latest_user_chars=len(latest),
        message_count=len(messages),
        tool_call_count=tool_call_count,
    )


def deterministic_rule(request: Mapping[str, Any], features: Stage1Features) -> Stage1Rule | None:
    if features.consecutive_tool_errors >= 2:
        return Stage1Rule(ESCALATION_MODEL, 1.0)
    latest = request.get("latest_user_text") if isinstance(request.get("latest_user_text"), str) else ""
    prompt = request.get("prompt_text") if isinstance(request.get("prompt_text"), str) else ""
    text = (latest or prompt).strip()
    if (
        not features.has_tools
        and features.consecutive_tool_errors == 0
        and features.estimated_input_tokens <= 12
        and len(text) <= 48
        and _GREETING.fullmatch(text)
    ):
        return Stage1Rule(GREETING_MODEL, 0.0)
    return None
