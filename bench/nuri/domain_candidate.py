"""Frozen offline candidate for task-domain classification.

This module is deliberately outside the live scorer. It tests whether task
domain can be inferred without conflating domain with tool eligibility, and
without prompt-specific rules. Evaluation labels are never accepted here.
"""

from __future__ import annotations

import hashlib
import re
from pathlib import Path
from typing import Any, Mapping

CANDIDATE_VERSION = "domain-candidate-v1"

_CODE_FENCE = re.compile(r"```")
_SQL = re.compile(r"\b(?:postgresql|sqlite|mysql|sql)\b", re.IGNORECASE)
_SQL_SYNTAX = re.compile(
    r"\b(?:select|insert\s+into|update\s+\w+\s+set|delete\s+from|"
    r"create\s+table|alter\s+table|group\s+by|order\s+by|"
    r"inner\s+join|left\s+join|union\s+all|partition\s+by|"
    r"window\s+function|returning)\b",
    re.IGNORECASE,
)
_SCHEMA = re.compile(r"`[A-Za-z_][\w.]*\([^`)]*\)`")
_CODE_LITERAL = re.compile(
    r"`[^`]*(?:[;{}()=<>]|::|\b(?:var|let|const|def|function|return|print|"
    r"select|from|where|class|import|async|await|go\s+func)\b)[^`]*`",
    re.IGNORECASE,
)
_LANG = re.compile(
    r"\b(?:python|javascript|typescript|go(?:lang)?|rust|java|kotlin|swift|"
    r"c\+\+|c#|react|node(?:\.js)?|fastapi|express|sql|postgresql|sqlite|"
    r"mysql|html|css|yaml|json|tokio|asyncio)\b",
    re.IGNORECASE,
)
_CODING_ACTION = re.compile(
    r"\b(?:write|implement|fix|debug|refactor|patch|edit|change|modify|"
    r"repair|split|introduce|rewrite|migrate|port|wire|add|create|update|"
    r"remove|rename|complete|correct|test|tests|testing|helper|endpoint|"
    r"route|function|method|class|component|handler|client|query|repository|"
    r"caller|callers|service|controller|schema\s+migration|goroutines?|"
    r"thread|deadlock|panic|exception|stack\s+trace|race\s+condition)\b",
    re.IGNORECASE,
)
_REASON_INTENT = re.compile(
    r"\b(?:design|audit|analy[sz]e|prove|justify|recommend|specify|assess|"
    r"review)\b",
    re.IGNORECASE,
)
_REASONING = re.compile(
    r"\b(?:design|audit|trade-?offs?|architecture|analy[sz]e|prove|"
    r"distributed\s+systems?|exactly-once|consistency|availability|"
    r"partition|consensus|leader\s+election|security\s+audit|"
    r"threat\s+model|vulnerabilit(?:y|ies)|exploit|policy|strategy|"
    r"scheduler\s+interaction)\b",
    re.IGNORECASE,
)
_FORMAT_ACTION = re.compile(
    r"^\s*(?:format|reformat|convert|turn|uppercase|lowercase|render|transform)\b",
    re.IGNORECASE,
)
_DATA_FORMAT = re.compile(
    r"\b(?:json|yaml|markdown|csv|table|bullet(?:s)?|list|date|"
    r"iso\s+8601|thousands|separators|indent(?:ed)?|columns?|uppercase|"
    r"lowercase)\b",
    re.IGNORECASE,
)
_GENERAL_QUESTION = re.compile(
    r"^\s*(?:what|why|which|who|when|where|how)\b|"
    r"\b(?:explain|difference\s+between|stand\s+for|purpose\s+of|protect|"
    r"speed\s+up|slow\s+down)\b",
    re.IGNORECASE,
)
_MODIFY = re.compile(
    r"^\s*(?:write|implement|fix|debug|refactor|patch|edit|change|modify|"
    r"repair|split|introduce|rewrite|migrate|port|wire|add|create|update|"
    r"remove|rename|complete|correct)\b",
    re.IGNORECASE,
)
_SOFTWARE_NOUNS = re.compile(
    r"\b(?:repository|callers?|methods?|functions?|endpoint|route|component|"
    r"tests?|refactor|api)\b",
    re.IGNORECASE,
)


def _has_tool_activity(request: Mapping[str, Any], stage1: Any) -> bool:
    """True only for observed tool calls/results, not declared schemas."""
    if stage1.consecutive_tool_errors or stage1.tool_call_count:
        return True
    messages = request.get("conversation_messages") or []
    if not isinstance(messages, list):
        return False
    for message in messages:
        if not isinstance(message, Mapping):
            continue
        if message.get("role") in {"tool", "tool_result"}:
            return True
        if message.get("tool_results") or message.get("tool_calls"):
            return True
    return False


def classify_task_domain_candidate(request: Mapping[str, Any], stage1: Any) -> str:
    """Classify task domain from request content and actual tool activity."""
    explicit = str(request.get("task_domain") or request.get("domain") or "").lower()
    if explicit in {"coding", "reasoning", "tools", "general"}:
        return explicit
    if _has_tool_activity(request, stage1):
        return "tools"
    text = str(request.get("latest_user_text") or request.get("prompt_text") or "")

    # Design/audit/analysis intent outranks incidental technical nouns.
    if _REASON_INTENT.search(text):
        return "reasoning"

    # Data formatting is general unless the task is software construction.
    if (
        _FORMAT_ACTION.search(text)
        and _DATA_FORMAT.search(text)
        and not _SOFTWARE_NOUNS.search(text)
    ):
        return "general"

    if _CODE_FENCE.search(text):
        return "coding"
    if _SCHEMA.search(text) or (_SQL.search(text) and _SQL_SYNTAX.search(text)):
        return "coding"
    if _CODE_LITERAL.search(text) and (_CODING_ACTION.search(text) or _MODIFY.search(text)):
        return "coding"

    if _LANG.search(text) and _CODING_ACTION.search(text):
        if _GENERAL_QUESTION.search(text) and not _MODIFY.search(text):
            return "reasoning" if _REASONING.search(text) else "general"
        return "coding"

    if _MODIFY.search(text) and _CODING_ACTION.search(text):
        if _GENERAL_QUESTION.search(text) and not _MODIFY.search(text):
            return "reasoning" if _REASONING.search(text) else "general"
        return "coding"
    if _REASONING.search(text):
        return "reasoning"
    return "general"


def candidate_fingerprint() -> str:
    return hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
