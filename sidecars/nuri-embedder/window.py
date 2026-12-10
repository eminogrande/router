"""Bounded, deterministic conversation windows for EmbeddingGemma 2."""

from __future__ import annotations

import re
from collections.abc import Mapping, Sequence
from typing import Any, Final

MAX_WINDOW_TOKENS: Final = 512
PREFIX: Final = "task: classification | query: "
MAX_RECENT_TURNS: Final = 8
_DEFAULT_SPECIAL_TOKENS: Final = 2
_TOKEN_PATTERN: Final = re.compile(r"\w+|[^\w\s]", re.UNICODE)


def normalize_text(text: str) -> str:
    """Collapse whitespace so equivalent inputs share one cache entry."""
    return " ".join(text.split())


def _encode(text: str, tokenizer: Any | None) -> list[Any]:
    if tokenizer is None:
        return _TOKEN_PATTERN.findall(text)
    return list(tokenizer.encode(text, add_special_tokens=False).ids)


def _decode(tokens: Sequence[Any], tokenizer: Any | None) -> str:
    if not tokens:
        return ""
    if tokenizer is None:
        return " ".join(str(token) for token in tokens)
    return normalize_text(tokenizer.decode(list(tokens), skip_special_tokens=True))


def _clip(text: str, budget: int, tokenizer: Any | None) -> str:
    if budget <= 0:
        return ""
    return _decode(_encode(text, tokenizer)[:budget], tokenizer)


def _token_count(text: str, tokenizer: Any | None) -> int:
    return len(_encode(text, tokenizer))


def _body_budget(tokenizer: Any | None) -> int:
    special_tokens = (
        len(tokenizer.encode("", add_special_tokens=True).ids)
        if tokenizer is not None
        else _DEFAULT_SPECIAL_TOKENS
    )
    # Tokenize the prefix without its trailing whitespace: once a body follows,
    # that whitespace is a separator, not a standalone SentencePiece token.
    budget = MAX_WINDOW_TOKENS - _token_count(PREFIX.rstrip(), tokenizer) - special_tokens
    if budget <= 0:
        raise ValueError("tokenizer prefix exceeds the embedding window")
    return budget


def _recent_turns(
    latest: str,
    messages: Sequence[Mapping[str, Any]],
    tokenizer: Any | None,
) -> list[str]:
    turns: list[tuple[str, str]] = []
    for message in messages:
        if not isinstance(message, Mapping):
            continue
        content = message.get("content")
        if not isinstance(content, str) or not normalize_text(content):
            continue
        role = message.get("role")
        role = role if role in {"user", "assistant", "system"} else "message"
        turns.append((role, normalize_text(content)))

    # The API accepts the latest user turn both as text and in messages. Remove
    # only its newest copy; earlier repeated turns remain valid context.
    for index in range(len(turns) - 1, -1, -1):
        if turns[index] == ("user", latest):
            turns.pop(index)
            break
    return [f"{role}: {content}" for role, content in turns[-MAX_RECENT_TURNS:]]


def build_window(
    latest_user_text: str,
    conversation_messages: Sequence[Mapping[str, Any]],
    tokenizer: Any | None = None,
) -> str:
    """Build a compact window whose prefixed encoding never exceeds 512 tokens.

    ONNX inference supplies the model tokenizer for exact SentencePiece counts.
    Hash mode uses a deterministic lexical tokenizer, keeping tests download-free.
    The latest turn receives up to three quarters of a full window; recent turns
    share the rest equally, oldest to newest. Final truncation preserves that order.
    """
    if not isinstance(latest_user_text, str):
        raise TypeError("latest user text must be a string")
    latest = normalize_text(latest_user_text)
    if not latest:
        for message in reversed(conversation_messages):
            if isinstance(message, Mapping) and message.get("role") == "user":
                content = message.get("content")
                if isinstance(content, str) and normalize_text(content):
                    latest = normalize_text(content)
                    break
    if not latest:
        raise ValueError("embedding window is empty")

    budget = _body_budget(tokenizer)
    history = _recent_turns(latest, conversation_messages, tokenizer)
    if not history:
        return _clip(latest, budget, tokenizer)

    latest_excerpt = _clip(latest, max(1, budget * 3 // 4), tokenizer)
    header = f"Latest user: {latest_excerpt} | Recent turns: "
    remaining = max(0, budget - _token_count(header, tokenizer))
    # Very small remaining budgets retain fewer, newer turns instead of
    # producing one- or two-token fragments from every message.
    turn_count = min(len(history), max(1, remaining // 8))
    selected = history[-turn_count:]
    per_turn = remaining // turn_count
    compact = [_clip(turn, per_turn, tokenizer) for turn in selected]
    candidate = header + " | ".join(compact)
    return _clip(candidate, budget, tokenizer)
