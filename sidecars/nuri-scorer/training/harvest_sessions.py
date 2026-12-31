#!/usr/bin/env python3
"""Harvest the operator's local AI coding session stores into one scrubbed corpus.

Every store is opened read-only. The only writes are the two output files:

    /tmp/nuri-sessions/corpus.jsonl
    /tmp/nuri-sessions/INVENTORY.md

Nothing is uploaded, committed or pushed.

Record shape (one JSON object per line):

    prompt, model, provider, tool_error_count, correction_count, abandoned,
    outcome, source_store, timestamp
    plus session_hash, prompt_hash, user_turns, user_chars, tool_call_count,
    upstream_error_count, end_reason, prompt_truncated, scrubbed, signals

Outcome is a proxy, never ground truth. A session is ``bad`` when the store
shows tool errors (2 or more and at least 10% of tool-calling turns), a user
correction, an upstream error or abandonment; ``good`` when it finished with
none of those; ``unknown`` when the store keeps no assistant or tool activity
to judge (prompt-only histories).

Secrets are scrubbed before any row is written. A row that still looks like it
carries a credential after scrubbing is dropped and counted, never written.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import re
import sqlite3
import sys
from collections import Counter, OrderedDict, defaultdict
from datetime import datetime, timedelta, timezone
from typing import Any, Dict, Iterable, Iterator, List, Optional, Sequence, Tuple

HOME = pathlib.Path.home()
OUTPUT_DIR = pathlib.Path("/tmp/nuri-sessions")
CORPUS_PATH = OUTPUT_DIR / "corpus.jsonl"
INVENTORY_PATH = OUTPUT_DIR / "INVENTORY.md"

MAX_PROMPT_CHARS = 8_000
MIN_USER_TURNS = 2
MIN_USER_CHARS = 200
TOOL_ERROR_BAD_THRESHOLD = 2
# Two tool errors in a 200-call session is normal agent work; two in a
# two-call session is not. Tool errors count as a failure signal only when they
# are at least this share of the tool-calling turns.
TOOL_ERROR_BAD_RATE = 0.10

CORRECTION = re.compile(
    # Only phrases aimed at the agent's own work. Bare "actually", "wrong",
    # "fix that" and "don't do that" are excluded: they appear in ordinary task
    # text and in harness-injected instructions, and they marked most sessions
    # as corrections.
    r"\b(?:try again|do it again|again please|that(?:'s| is) (?:wrong|incorrect)|"
    r"not what (?:i|we) (?:asked|wanted|meant)|wrong again|still (?:broken|wrong|failing)|"
    r"you broke|you did(?:n't| not)|why did you|revert (?:that|this)|undo (?:that|this)|stop doing)\b",
    re.IGNORECASE,
)

# --- scrubbing -------------------------------------------------------------
# Order matters: strip whole private keys and JWTs before the generic
# assignment rule, and strip URL credentials before plain emails. The
# router-issued ``rk_``/``ra_``/``rs_`` prefixes are listed explicitly: their
# 24-character alphanumeric body is too short for the generic token detector.
SCRUB_PATTERNS: Tuple[Tuple[str, "re.Pattern[str]", str], ...] = (
    (
        "private-key",
        re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)", re.DOTALL),
        "<private-key>",
    ),
    (
        "jwt",
        re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}"),
        "<jwt>",
    ),
    (
        "api-key",
        re.compile(
            r"\b(?:nuri_sk_|llmgtwy_|sk-or-|sk-cp-|sk-kimi-|sk-proj-|sk-ant-|sk-live-|sk-test-|sk-|rk_live_|rk_|ra_|rs_|"
            r"ghp_|gho_|ghs_|ghu_|github_pat_|glpat-|xoxb-|xoxp-|xoxa-|npm_|pypi-|dop_v1_|hf_|"
            r"AIza|ya29\.)[A-Za-z0-9_\-.~]{8,}"
        ),
        "<api-key>",
    ),
    ("aws-key", re.compile(r"\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b"), "<aws-key>"),
    (
        "url-credentials",
        re.compile(r"(?i)\b(https?://)[^/\s:@]+:[^/\s@]+@"),
        r"\1<credentials>@",
    ),
    (
        "bearer",
        re.compile(r"(?i)\b(bearer)\s+(?!<)[A-Za-z0-9._~+/=-]{16,}"),
        r"\1 <secret>",
    ),
    (
        "secret-assignment",
        re.compile(
            r"(?i)\b(api[_-]?keys?|secret|secrets|password|passwd|token|access[_-]?token|refresh[_-]?token|"
            r"client[_-]?secret|authorization)\b(\s*[:=]\s*)([\"']?)(?!<)[^\s\"',;]{12,}\3"
        ),
        r"\1\2\3<secret>\3",
    ),
    ("email", re.compile(r"\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b"), "<email>"),
    (
        "phone",
        re.compile(
            r"(?<![\w.])(?:\+\d{1,3}[\s.-]?)?(?:\(\d{2,4}\)[\s.-]?|\d{2,4}[\s.-])\d{3,4}[\s.-]?\d{3,4}(?![\w.])"
        ),
        "<phone>",
    ),
    ("home-path", re.compile(r"/(?:Users|home)/[A-Za-z0-9._-]+"), "~"),
    ("windows-home", re.compile(r"[A-Za-z]:\\\\?Users\\\\?[^\\\s\"']+"), "~"),
)

_PRIVATE_KEY = re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----")
_JWT = re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}")
_KEY_PREFIX = re.compile(
    r"\b(?:nuri_sk_|llmgtwy_|sk-or-|sk-cp-|sk-kimi-|sk-proj-|sk-ant-|sk-live-|sk-test-|sk-|rk_live_|rk_|ra_|rs_|"
    r"ghp_|gho_|ghs_|ghu_|github_pat_|glpat-|xoxb-|xoxp-|xoxa-|npm_|pypi-|dop_v1_|hf_|AIza|ya29\.)"
    r"[A-Za-z0-9_\-.~]{8,}"
)
_AWS_KEY = re.compile(r"\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b")
_ASSIGNMENT = re.compile(
    r"(?i)\b(?:api[_-]?keys?|secret|secrets|password|passwd|token|access[_-]?token|refresh[_-]?token|"
    r"client[_-]?secret|authorization)\b\s*[:=]\s*[\"']?(?!<)[^\s\"',;]{12,}"
)
_BEARER = re.compile(r"(?i)\bbearer\s+(?!<)[A-Za-z0-9._~+/=-]{16,}")
_URL_CREDENTIALS = re.compile(r"(?i)\bhttps?://[^/\s:@]+:[^/\s@]+@")
_TOKEN_CANDIDATE = re.compile(r"[A-Za-z0-9_+/=-]{48,}")


def _looks_like_token(value: str) -> bool:
    """Generic high-entropy credential detector for unknown key formats."""
    if value.lower().startswith(("http", "www.")):
        return False
    if re.fullmatch(r"[0-9a-fA-F]+", value):
        return False  # git hash, digest, UUID-like hex
    if "/" in value and ("~" in value or value.count("/") >= 2):
        return False  # a scrubbed home path, not a credential
    if not (re.search(r"[0-9]", value) and re.search(r"[A-Za-z]", value)):
        return False
    mixed = re.search(r"[a-z]", value) and re.search(r"[A-Z]", value)
    return bool(mixed) or any(char in value for char in "_-+")


def has_unremovable_secret(text: str) -> bool:
    """True when scrubbing left something that still looks like a credential."""
    if any(
        pattern.search(text)
        for pattern in (
            _PRIVATE_KEY,
            _JWT,
            _KEY_PREFIX,
            _AWS_KEY,
            _ASSIGNMENT,
            _BEARER,
            _URL_CREDENTIALS,
        )
    ):
        return True
    return any(_looks_like_token(candidate) for candidate in _TOKEN_CANDIDATE.findall(text))


def scrub(text: str) -> Tuple[str, bool]:
    """Return (scrubbed text, changed)."""
    original = text
    for _name, pattern, replacement in SCRUB_PATTERNS:
        text = pattern.sub(replacement, text)
    # Unknown credential shapes, digests and inline base64 blobs: removed rather
    # than guessed at, so nothing opaque survives into the corpus.
    text = _TOKEN_CANDIDATE.sub(
        lambda match: "<token>" if _looks_like_token(match.group(0)) else match.group(0),
        text,
    )
    return text, text != original


# --- small helpers ---------------------------------------------------------
def parse_time(value: Any) -> Optional[datetime]:
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, (int, float)):
        seconds = float(value) / 1000.0 if abs(float(value)) > 10_000_000_000 else float(value)
        try:
            return datetime.fromtimestamp(seconds, timezone.utc)
        except (ValueError, OSError, OverflowError):
            return None
    if isinstance(value, str) and value.strip():
        raw = value.strip().replace("Z", "+00:00")
        try:
            parsed = datetime.fromisoformat(raw)
        except ValueError:
            try:
                parsed = datetime.fromisoformat(raw.replace(" ", "T", 1))
            except ValueError:
                return None
        return parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)
    return None


def iso(stamp: Optional[datetime]) -> str:
    return stamp.astimezone(timezone.utc).isoformat().replace("+00:00", "Z") if stamp else ""


def text_blocks(content: Any) -> str:
    """Flatten the text of Anthropic/OpenAI/pi-style content blocks."""
    if isinstance(content, str):
        return content
    if isinstance(content, dict):
        for key in ("text",):
            value = content.get(key)
            if isinstance(value, str):
                return value
        for key in ("content", "message", "parts", "input", "output"):
            if key in content:
                flattened = text_blocks(content[key])
                if flattened:
                    return flattened
        return ""
    if isinstance(content, list):
        parts: List[str] = []
        for item in content:
            if isinstance(item, str):
                parts.append(item)
            elif isinstance(item, dict):
                if isinstance(item.get("text"), str):
                    parts.append(item["text"])
                elif isinstance(item.get("content"), str):
                    parts.append(item["content"])
        return "\n".join(part for part in parts if part)
    return ""


def coerce_text(content: Any) -> str:
    """Plain text, or the text inside a JSON envelope, or the raw text."""
    if isinstance(content, str):
        raw = content.strip()
        if raw[:1] in "{[":  # noqa: SIM118 - explicit membership
            try:
                payload = json.loads(raw)
            except ValueError:
                return content
            flattened = text_blocks(payload)
            return flattened or content
        return content
    return text_blocks(content)


def read_jsonl(path: pathlib.Path) -> Iterator[Dict[str, Any]]:
    try:
        handle = path.open("r", encoding="utf-8", errors="replace")
    except OSError:
        return
    with handle:
        for line in handle:
            line = line.strip()
            if not line:
                continue
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if isinstance(event, dict):
                yield event


def read_json(path: pathlib.Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8", errors="replace"))
    except (OSError, ValueError):
        return None


def paths_bytes(paths: Iterable[pathlib.Path]) -> int:
    total = 0
    for path in paths:
        try:
            total += path.stat().st_size
        except OSError:
            continue
    return total


def tree_bytes(path: pathlib.Path) -> int:
    if not path.exists():
        return 0
    if path.is_file():
        return paths_bytes([path])
    total = 0
    for item in path.rglob("*"):
        try:
            if item.is_file():
                total += item.stat().st_size
        except OSError:
            continue
    return total


def human_bytes(size: int) -> str:
    value = float(size)
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if value < 1024 or unit == "TB":
            return "%.1f %s" % (value, unit)
        value /= 1024
    return "%.1f TB" % value


def _one_day() -> timedelta:
    return timedelta(days=1)


class Session:
    """Accumulator for one session; keeps only aggregate text state."""

    def __init__(self, store: str, session_id: str) -> None:
        self.store = store
        self.session_id = session_id
        self.prompt = ""
        self.user_turns = 0
        self.user_chars = 0
        self.corrections = 0
        self.models: Counter = Counter()
        self.providers: Counter = Counter()
        self.tool_calls = 0
        self.tool_errors = 0
        self.upstream_errors = 0
        self.last_role = ""
        self.last_stop = ""
        self.started: Optional[datetime] = None
        self.ended: Optional[datetime] = None
        self.end_reason = ""
        self.derivable = False
        self.implicit_abandoned = False
        self.abandoned_override: Optional[bool] = None
        self.prompt_truncated = False

    def touch(self, value: Any) -> None:
        stamp = parse_time(value)
        if stamp:
            self.started = self.started or stamp
            self.ended = stamp

    def add_user(self, text: Any, truncated: bool = False) -> None:
        value = coerce_text(text).strip()
        if not value:
            return
        if not self.prompt:
            self.prompt = value[:MAX_PROMPT_CHARS]
            if truncated or len(value) > MAX_PROMPT_CHARS:
                self.prompt_truncated = True
        self.user_turns += 1
        self.user_chars += len(value)
        if CORRECTION.search(value):
            self.corrections += 1
        self.last_role = "user"

    def add_assistant(
        self,
        model: str = "",
        provider: str = "",
        tool_calls: int = 0,
        stop: str = "",
        error: bool = False,
    ) -> None:
        if model:
            self.models[str(model).strip()[:120]] += 1
        if provider:
            self.providers[str(provider).strip()[:120]] += 1
        self.tool_calls += tool_calls
        self.upstream_errors += 1 if error else 0
        self.last_role = "assistant"
        self.last_stop = stop or ""
        self.derivable = True

    def add_tool_result(self, is_error: bool) -> None:
        self.tool_errors += 1 if is_error else 0
        self.derivable = True

    def record(self) -> Dict[str, Any]:
        abandoned = self.abandoned_override
        if abandoned is None:
            if not self.derivable:
                abandoned = False
            else:
                abandoned = self.implicit_abandoned or self.last_role != "assistant" or self.last_stop in {
                    "toolUse", "tool_use", "tool_calls", "error", "aborted", "incomplete", "length",
                }
        return {
            "source_store": self.store,
            "session_id": self.session_id,
            "prompt": self.prompt,
            "model": self.models.most_common(1)[0][0] if self.models else "unknown",
            "provider": self.providers.most_common(1)[0][0] if self.providers else "unknown",
            "user_turns": self.user_turns,
            "user_chars": self.user_chars,
            "tool_error_count": self.tool_errors,
            "tool_call_count": self.tool_calls,
            "correction_count": self.corrections,
            "upstream_error_count": self.upstream_errors,
            "abandoned": bool(abandoned),
            "derivable": self.derivable,
            "end_reason": self.end_reason,
            "timestamp": iso(self.started),
            "prompt_truncated": self.prompt_truncated,
        }


# --- store parsers ---------------------------------------------------------
def parse_pi_like(root: pathlib.Path, store: str) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session(store, path.stem)
        for event in read_jsonl(path):
            session.touch(event.get("timestamp"))
            kind = event.get("type")
            if kind == "session":
                session.session_id = str(event.get("id") or session.session_id)
            elif kind == "model_change":
                model = str(event.get("modelId") or event.get("model") or "")
                provider = str(event.get("provider") or "")
                if model:
                    session.models[model] += 1
                if provider:
                    session.providers[provider] += 1
            elif kind == "message":
                message = event.get("message") or {}
                role = message.get("role")
                content = message.get("content")
                if role == "user":
                    session.add_user(content)
                elif role == "assistant":
                    calls = 0
                    if isinstance(content, list):
                        calls = sum(
                            isinstance(item, dict) and item.get("type") in {"toolCall", "tool_use", "tool_call"}
                            for item in content
                        )
                    stop = str(message.get("stopReason") or message.get("stop_reason") or "")
                    session.add_assistant(
                        model=str(message.get("model") or ""),
                        provider=str(message.get("provider") or ""),
                        tool_calls=calls,
                        stop=stop,
                        error=stop in {"error", "aborted"},
                    )
                elif role == "toolResult":
                    session.add_tool_result(bool(message.get("isError")))
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "events: message(role, content, model, provider, stopReason), model_change, toolResult(isError); JSON timestamps",
        "derivable": "yes - assistant turns, tool calls/results and stop reasons",
    }


HERMES_TOOL_ERROR = """
CASE WHEN json_valid(content) THEN (
    (json_extract(content,'$.exit_code') IS NOT NULL AND json_extract(content,'$.exit_code') NOT IN (0,'0'))
    OR json_extract(content,'$.success') = 0
    OR json_extract(content,'$.is_error') IN (1,'true')
    OR (json_extract(content,'$.error') IS NOT NULL
        AND json_type(content,'$.error') != 'null'
        AND COALESCE(json_extract(content,'$.error'),'') NOT IN ('', 'None'))
    OR json_extract(content,'$.status') IN ('error','failed','failure','timeout')
    OR (json_extract(content,'$.exitCode') IS NOT NULL AND json_extract(content,'$.exitCode') NOT IN (0,'0'))
) ELSE (
    content LIKE 'Traceback (most recent call last)%' OR content LIKE 'Error:%' OR content LIKE 'error:%'
) END
"""
HERMES_ABANDONED_ENDS = frozenset({
    "ws_orphan_reap", "startup_orphan_reap", "cron_incomplete_no_output", "lru_evict", "idle_timeout",
})


def parse_hermes(db_path: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    conn = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
    conn.row_factory = sqlite3.Row
    try:
        sessions: Dict[str, Session] = {}
        meta: Dict[str, Dict[str, Any]] = {}
        for row in conn.execute(
            "SELECT id, source, model, started_at, ended_at, end_reason, tool_call_count, billing_provider"
            " FROM sessions"
        ):
            session = Session("hermes_state_db", str(row["id"]))
            session.touch(row["started_at"])
            session.ended = parse_time(row["ended_at"]) or session.ended
            session.end_reason = str(row["end_reason"] or "")
            session.tool_calls = int(row["tool_call_count"] or 0)
            if row["model"]:
                session.models[str(row["model"])] += 1
            if row["billing_provider"]:
                session.providers[str(row["billing_provider"])] += 1
            sessions[session.session_id] = session
            meta[session.session_id] = {
                "source": str(row["source"] or ""),
                "started_at": row["started_at"],
                "ended_at": row["ended_at"],
            }

        # One aggregate pass over the message table; only aggregate numbers cross
        # the SQL/Python boundary, never tool output or assistant text.
        for row in conn.execute(
            "SELECT session_id,"
            " SUM(CASE WHEN role='assistant' THEN 1 ELSE 0 END) AS assistant_rows,"
            " SUM(CASE WHEN role='tool' AND (%s) THEN 1 ELSE 0 END) AS tool_errors,"
            " SUM(CASE WHEN role='assistant' AND finish_reason IN ('error','interrupted','incomplete')"
            "   THEN 1 ELSE 0 END) AS upstream_errors,"
            " SUM(CASE WHEN role='assistant' AND tool_calls IS NOT NULL"
            "   AND tool_calls NOT IN ('','[]','null') THEN 1 ELSE 0 END) AS tool_call_messages"
            " FROM messages WHERE active=1 GROUP BY session_id" % HERMES_TOOL_ERROR
        ):
            session = sessions.get(str(row["session_id"]))
            if session is None:
                continue
            session.tool_errors = int(row["tool_errors"] or 0)
            session.upstream_errors = int(row["upstream_errors"] or 0)
            session.tool_calls = max(session.tool_calls, int(row["tool_call_messages"] or 0))
            session.derivable = int(row["assistant_rows"] or 0) > 0

        for row in conn.execute(
            "SELECT session_id, model, billing_provider, api_call_count FROM session_model_usage"
        ):
            session = sessions.get(str(row["session_id"]))
            if session is None:
                continue
            weight = max(1, int(row["api_call_count"] or 0))
            if row["model"]:
                session.models[str(row["model"])] += weight
            if row["billing_provider"]:
                session.providers[str(row["billing_provider"])] += weight

        for row in conn.execute(
            "SELECT session_id, substr(content, 1, %d) AS content, length(content) AS size, timestamp"
            " FROM messages WHERE role='user' AND active=1 AND content IS NOT NULL AND content <> ''"
            " ORDER BY session_id, id" % (MAX_PROMPT_CHARS + 1)
        ):
            session = sessions.get(str(row["session_id"]))
            if session is None:
                continue
            session.touch(row["timestamp"])
            session.add_user(
                row["content"],
                truncated=int(row["size"] or 0) > MAX_PROMPT_CHARS,
            )
    finally:
        conn.close()

    now = datetime.now(timezone.utc)
    records: List[Dict[str, Any]] = []
    for session_id, session in sessions.items():
        info = meta[session_id]
        started = parse_time(info["started_at"])
        ended = parse_time(info["ended_at"])
        stale_open = ended is None and started is not None and (now - started > _one_day())
        session.abandoned_override = session.end_reason in HERMES_ABANDONED_ENDS or stale_open
        record = session.record()
        record["store_source"] = info["source"]
        records.append(record)
    return records, {
        "sessions": len(sessions),
        "bytes": paths_bytes([
            db_path,
            pathlib.Path(str(db_path) + "-wal"),
            pathlib.Path(str(db_path) + "-shm"),
        ]),
        "files": 1,
        "shape": "sqlite sessions + messages(role, content, finish_reason, tool_calls) + session_model_usage; epoch timestamps",
        "derivable": "yes - roles, tool result payloads, finish reasons, session end_reason",
    }


def parse_a2a(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("hermes_a2a", path.stem)
        for event in read_jsonl(path):
            session.touch(event.get("ts"))
            role = str(event.get("role") or "")
            if role == "user":
                session.add_user(event.get("text"))
            elif role in {"agent", "assistant"}:
                session.add_assistant(model="unknown", provider="hermes-a2a")
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl: ts, role(user|agent), text, task_id",
        "derivable": "partial - roles and timestamps, no tool or error records",
    }


def parse_claude_projects(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("claude_projects", path.stem)
        for event in read_jsonl(path):
            session.touch(event.get("timestamp"))
            session.session_id = str(event.get("sessionId") or session.session_id)
            kind = event.get("type")
            message = event.get("message") or {}
            if kind == "user":
                content = message.get("content")
                blocks = content if isinstance(content, list) else []
                tool_results = [
                    item for item in blocks if isinstance(item, dict) and item.get("type") == "tool_result"
                ]
                if tool_results and not text_blocks(
                    [item for item in blocks if isinstance(item, dict) and item.get("type") != "tool_result"]
                ).strip():
                    for item in tool_results:
                        session.add_tool_result(bool(item.get("is_error")))
                elif not event.get("isMeta"):
                    session.add_user(content)
            elif kind == "assistant":
                content = message.get("content")
                calls = 0
                if isinstance(content, list):
                    calls = sum(
                        isinstance(item, dict) and item.get("type") == "tool_use" for item in content
                    )
                stop = str(message.get("stop_reason") or "")
                session.add_assistant(
                    model=str(message.get("model") or ""),
                    provider="anthropic",
                    tool_calls=calls,
                    stop=stop,
                    error=stop == "error",
                )
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl: user/assistant events with message content blocks, tool_use/tool_result(is_error), model, stop_reason",
        "derivable": "yes - assistant, tool use/results and stop reasons",
    }


def parse_codex_threads(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    db_path = root / "thread_history_1.sqlite"
    state_path = root / "state_5.sqlite"
    if not db_path.exists():
        return [], {"sessions": 0, "bytes": 0, "files": 0, "shape": "", "derivable": ""}

    thread_meta: Dict[str, Dict[str, Any]] = {}
    if state_path.exists():
        state = sqlite3.connect("file:%s?mode=ro" % state_path, uri=True)
        try:
            for thread_id, model, provider, created, first in state.execute(
                "SELECT id, model, model_provider, created_at_ms, first_user_message FROM threads"
            ):
                thread_meta[str(thread_id)] = {
                    "model": str(model or ""),
                    "provider": str(provider or ""),
                    "created": created,
                    "first": str(first or ""),
                }
        finally:
            state.close()

    conn = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
    try:
        turns: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
        for thread_id, turn_id, status, error_json, first_item in conn.execute(
            "SELECT thread_id, turn_id, status, error_json, first_user_item_id FROM thread_turns"
            " ORDER BY thread_id, rollout_ordinal"
        ):
            turns[str(thread_id)].append({
                "turn_id": turn_id,
                "status": str(status or ""),
                "error": bool(error_json),
                "first": str(first_item or ""),
            })

        user_items: Dict[Tuple[str, str], Dict[str, Any]] = {}
        for thread_id, item_id, created, item_json in conn.execute(
            "SELECT thread_id, item_id, created_at_ms, item_json FROM thread_items"
            " WHERE item_type='userMessage' ORDER BY thread_id, rollout_ordinal"
        ):
            try:
                payload = json.loads(item_json)
            except (TypeError, ValueError):
                continue
            parts = [
                str(part.get("text") or "")
                for part in payload.get("content", [])
                if isinstance(part, dict) and isinstance(part.get("text"), str)
            ]
            real_parts = [part for part in parts if not part.lstrip().startswith("<")]
            text = "\n".join(real_parts).strip()
            if text:
                user_items[(str(thread_id), str(item_id))] = {"text": text, "created": created}

        activity: Dict[str, Counter] = defaultdict(Counter)
        timestamps: Dict[str, int] = {}
        last_type: Dict[str, str] = {}
        last_phase: Dict[str, str] = {}
        for thread_id, item_type, created, status, exit_code, error, phase in conn.execute(
            "SELECT thread_id, item_type, created_at_ms,"
            " COALESCE(json_extract(item_json,'$.status'),''),"
            " COALESCE(json_extract(item_json,'$.exitCode'),''),"
            " COALESCE(json_extract(item_json,'$.error'),''),"
            " COALESCE(json_extract(item_json,'$.phase'),'')"
            " FROM thread_items WHERE item_type IN"
            " ('agentMessage','commandExecution','mcpToolCall','fileChange')"
            " ORDER BY thread_id, rollout_ordinal"
        ):
            thread_id = str(thread_id)
            created = int(created or 0)
            if created:
                timestamps[thread_id] = min(timestamps.get(thread_id, created), created)
            last_type[thread_id] = str(item_type)
            activity[thread_id]["items"] += 1
            if item_type == "agentMessage":
                activity[thread_id]["assistant"] += 1
                if str(phase) == "final_answer":
                    last_phase[thread_id] = "final_answer"
            elif item_type == "commandExecution":
                activity[thread_id]["tool_calls"] += 1
                if str(status) == "failed" or str(exit_code) not in ("", "None", "0"):
                    activity[thread_id]["tool_errors"] += 1
            elif item_type == "mcpToolCall":
                activity[thread_id]["tool_calls"] += 1
                if str(status) == "failed" or str(error) not in ("", "None"):
                    activity[thread_id]["tool_errors"] += 1
            elif item_type == "fileChange":
                activity[thread_id]["tool_calls"] += 1
                if str(status) == "failed":
                    activity[thread_id]["tool_errors"] += 1
    finally:
        conn.close()

    records: List[Dict[str, Any]] = []
    thread_ids = set(turns) | set(activity) | {key[0] for key in user_items}
    for thread_id in sorted(thread_ids):
        meta = thread_meta.get(thread_id, {})
        session = Session("codex_threads", thread_id)
        created = timestamps.get(thread_id) or meta.get("created")
        session.touch(created)
        if meta.get("model"):
            session.models[str(meta["model"])] += 1
        if meta.get("provider"):
            session.providers[str(meta["provider"])] += 1
        thread_turns = turns.get(thread_id) or []
        if thread_turns:
            for turn in thread_turns:
                item = user_items.get((thread_id, turn["first"]))
                if item:
                    session.add_user(item["text"])
        else:
            for (tid, _iid), item in user_items.items():
                if tid == thread_id:
                    session.add_user(item["text"])
        counts = activity.get(thread_id) or Counter()
        session.derivable = counts["assistant"] > 0
        session.tool_calls = counts["tool_calls"]
        session.tool_errors = counts["tool_errors"]
        session.upstream_errors = sum(1 for turn in thread_turns if turn["status"] == "failed" and turn["error"])
        if thread_turns:
            last = thread_turns[-1]["status"]
            session.end_reason = last
            session.abandoned_override = last != "completed"
        else:
            session.end_reason = last_type.get(thread_id, "")
            session.abandoned_override = last_type.get(thread_id) != "agentMessage"
        records.append(session.record())
    return records, {
        "sessions": len(records),
        "bytes": paths_bytes([db_path, state_path]),
        "files": 2,
        "shape": "sqlite thread_items(userMessage/agentMessage/commandExecution/mcpToolCall), thread_turns(status,error_json), threads(model,provider)",
        "derivable": "yes - per-turn status (completed/failed/interrupted), tool exit codes, mcp errors",
    }


def parse_codex_rollouts(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("codex_rollouts", path.stem)
        model = ""
        provider = ""
        for event in read_jsonl(path):
            session.touch(event.get("timestamp"))
            kind = event.get("type")
            payload = event.get("payload") or {}
            if kind == "session_meta":
                session.session_id = str(payload.get("id") or session.session_id)
                provider = str(payload.get("model_provider") or provider)
            elif kind == "turn_context":
                model = str(payload.get("model") or model)
            elif kind == "response_item":
                item_type = payload.get("type")
                if item_type == "message":
                    role = payload.get("role")
                    text = text_blocks(payload.get("content"))
                    if role == "user" and text and not text.lstrip().startswith("<"):
                        session.add_user(text)
                    elif role == "assistant":
                        session.add_assistant(model=model, provider=provider)
                elif item_type in {"function_call", "custom_tool_call", "local_shell_call"}:
                    session.tool_calls += 1
                elif item_type in {"function_call_output", "custom_tool_call_output", "local_shell_call_output"}:
                    output = str(payload.get("output") or "")
                    session.add_tool_result(output.lstrip().lower().startswith("error"))
            elif kind == "event_msg":
                event_type = str(payload.get("type") or "")
                if event_type in {"error", "turn_aborted", "stream_error"}:
                    session.upstream_errors += 1
                    session.last_stop = "error"
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl: response_item messages/tool calls, turn_context(model), event_msg(error/abort)",
        "derivable": "partial - messages and aborts; live rollouts overlap codex_threads",
    }


def parse_prompt_history(
    path: pathlib.Path, store: str, session_key: str, text_key: str, time_key: str, provider: str
) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    """Prompt-only histories: no assistant or tool record, so outcome is unknown."""
    sessions: Dict[str, Session] = {}
    if not path.exists():
        return [], {"sessions": 0, "bytes": 0, "files": 0, "shape": "", "derivable": ""}
    for event in read_jsonl(path):
        key = str(event.get(session_key) or "")
        if not key:
            continue
        session = sessions.get(key)
        if session is None:
            session = Session(store, key)
            session.providers[provider] += 1
            sessions[key] = session
        session.touch(event.get(time_key))
        session.add_user(event.get(text_key))
    records = [session.record() for session in sessions.values()]
    for record in records:
        record["prompt_only"] = True
    return records, {
        "sessions": len(sessions),
        "bytes": paths_bytes([path]),
        "files": 1,
        "shape": "jsonl prompt history: %s, %s, %s; no assistant or tool records" % (session_key, text_key, time_key),
        "derivable": "no - prompts only, outcome unknown",
    }


def parse_antigravity(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/transcript.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        brain = next(
            (parent for parent in path.parents if parent.name not in {".system_generated", "logs", "agents", "main"}),
            path.parent,
        )
        session = Session("antigravity", "%s/%s" % (brain.name, path.parent.name))
        last: Dict[str, Any] = {}
        for event in read_jsonl(path):
            session.touch(event.get("created_at"))
            source = str(event.get("source") or "")
            kind = str(event.get("type") or "")
            status = str(event.get("status") or "")
            content = event.get("content")
            truncated = "content" in (event.get("truncated_fields") or [])
            last = {"source": source, "type": kind, "status": status, "tool_calls": event.get("tool_calls")}
            if source == "USER_EXPLICIT" and kind == "USER_INPUT":
                session.add_user(content, truncated=truncated)
            elif source == "MODEL" and kind == "PLANNER_RESPONSE":
                calls = len(event.get("tool_calls") or [])
                session.add_assistant(
                    model=str(event.get("model") or ""),
                    provider="google",
                    tool_calls=calls,
                    stop="",
                    error=status == "ERROR",
                )
            elif source == "MODEL":
                text = str(content or "")
                lowered = text.lower()
                is_error = status == "ERROR" or "command failed with exit code" in lowered or lowered.startswith("error")
                session.add_tool_result(is_error)
            elif kind == "ERROR_MESSAGE":
                session.upstream_errors += 1
                session.last_stop = "error"
        if last:
            session.end_reason = "%s/%s" % (last.get("type") or "", last.get("status") or "")
            session.abandoned_override = (
                last.get("status") in {"RUNNING", "ERROR", "INVALID"}
                or (last.get("source") == "MODEL" and last.get("type") == "PLANNER_RESPONSE" and last.get("tool_calls"))
            )
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl steps: source(USER_EXPLICIT|MODEL|SYSTEM), type, status, content, model, tool_calls, truncated_fields",
        "derivable": "yes - model steps, tool calls/results, ERROR status and truncation flags",
    }


def parse_gemini_chats(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("tmp/*/chats/*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("gemini_chats", path.stem)
        for event in read_jsonl(path):
            session.touch(event.get("timestamp") or event.get("startTime"))
            if event.get("sessionId"):
                session.session_id = str(event["sessionId"])
            kind = event.get("type")
            if kind == "user":
                session.add_user(event.get("content"))
            elif kind in {"model", "assistant", "gemini"}:
                session.add_assistant(
                    model=str(event.get("model") or "gemini"),
                    provider="google",
                    stop=str(event.get("finishReason") or ""),
                )
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl: session header, user entries, model entries; ISO timestamps",
        "derivable": "partial - single-turn sessions in this store",
    }


def session_id_from_path(path: pathlib.Path, markers: Sequence[str]) -> str:
    """Prefer the enclosing session directory over a generic leaf name."""
    for parent in path.parents:
        if parent.name.startswith(tuple(markers)):
            return parent.name
    return path.stem


def parse_kimi_wire(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/wire.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("kimi_wire", session_id_from_path(path, ("ses_", "session_")))
        for event in read_jsonl(path):
            session.touch(event.get("time"))
            kind = str(event.get("type") or "")
            if kind == "turn.prompt":
                text = text_blocks(event.get("input"))
                if text:
                    session.add_user(text)
            elif kind == "context.append_message":
                message = event.get("message") or {}
                role = message.get("role")
                if role == "assistant":
                    session.add_assistant(
                        model=str(event.get("model") or ""),
                        provider=str((event.get("replyModel") or {}).get("provider") or "kimi"),
                    )
            elif kind == "usage.record":
                if event.get("model"):
                    session.models[str(event["model"])] += 1
            elif kind == "context.append_loop_event":
                loop_event = event.get("event") or {}
                loop_type = str(loop_event.get("type") or "")
                if loop_type == "tool.call":
                    session.tool_calls += 1
                elif loop_type == "tool.result":
                    result = loop_event.get("result") or {}
                    broken = bool(result.get("error") or result.get("isError")) or str(
                        result.get("output") or ""
                    ).lstrip().lower().startswith("error")
                    session.add_tool_result(broken)
            elif kind == "turn.ended":
                reason = str(event.get("reason") or "")
                session.end_reason = reason
                session.abandoned_override = reason not in {"completed", ""}
                reply = event.get("replyModel") or {}
                if reply.get("model"):
                    session.models[str(reply["model"])] += 1
                if reply.get("provider"):
                    session.providers[str(reply["provider"])] += 1
            elif kind == "prompt.completed":
                if str(event.get("reason") or "") not in {"completed", ""}:
                    session.abandoned_override = True
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl wire events: turn.prompt(input), context.append_message, tool.call/result, usage.record(model), turn.ended(reason)",
        "derivable": "yes - tool calls/results, turn reason, model usage",
    }


def parse_opencode_db(path: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    if not path.exists():
        return [], {"sessions": 0, "bytes": 0, "files": 0, "shape": "", "derivable": ""}
    conn = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
    try:
        messages: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
        for message_id, session_id, created, data in conn.execute(
            "SELECT id, session_id, time_created, data FROM message ORDER BY session_id, time_created, id"
        ):
            try:
                payload = json.loads(data)
            except (TypeError, ValueError):
                continue
            messages[str(session_id)].append({
                "id": str(message_id),
                "created": created,
                "data": payload if isinstance(payload, dict) else {},
            })
        parts: Dict[str, List[Dict[str, Any]]] = defaultdict(list)
        for message_id, created, data in conn.execute(
            "SELECT message_id, time_created, data FROM part ORDER BY message_id, time_created, id"
        ):
            try:
                payload = json.loads(data)
            except (TypeError, ValueError):
                continue
            parts[str(message_id)].append({"created": created, "data": payload if isinstance(payload, dict) else {}})
        sessions = {}
        for session_id, created, updated, model in conn.execute(
            "SELECT id, time_created, time_updated, model FROM session"
        ):
            sessions[str(session_id)] = {"created": created, "updated": updated, "model": model}
    finally:
        conn.close()

    records: List[Dict[str, Any]] = []
    for session_id, model_row in sessions.items():
        session = Session("opencode_db", session_id)
        session.touch(model_row["created"])
        for message in messages.get(session_id, []):
            data = message["data"]
            role = data.get("role")
            message_parts = parts.get(message["id"], [])
            if role == "user":
                text = "\n".join(
                    str(part["data"].get("text") or "")
                    for part in message_parts
                    if part["data"].get("type") == "text"
                )
                if text.strip():
                    session.add_user(text)
            elif role == "assistant":
                calls = [part["data"] for part in message_parts if part["data"].get("type") == "tool"]
                errors = 0
                for tool in calls:
                    state = tool.get("state") or {}
                    if state.get("status") == "error" or state.get("error"):
                        errors += 1
                session.add_assistant(
                    model=str(data.get("modelID") or ""),
                    provider=str(data.get("providerID") or ""),
                    tool_calls=len(calls),
                    stop=str((data.get("finish") or {}).get("reason") or "") if isinstance(data.get("finish"), dict) else "",
                    error=bool(data.get("error")),
                )
                for _ in range(errors):
                    session.add_tool_result(True)
        if not session.models and isinstance(model_row.get("model"), str) and model_row["model"]:
            try:
                model_info = json.loads(model_row["model"])
            except ValueError:
                model_info = {}
            if isinstance(model_info, dict):
                if model_info.get("id"):
                    session.models[str(model_info["id"])] += 1
                if model_info.get("providerID"):
                    session.providers[str(model_info["providerID"])] += 1
        session.abandoned_override = session.last_role == "user"
        records.append(session.record())
    return records, {
        "sessions": len(sessions),
        "bytes": paths_bytes([path, pathlib.Path(str(path) + "-wal"), pathlib.Path(str(path) + "-shm")]),
        "files": 1,
        "shape": "sqlite session/message/part: message data(role, modelID, providerID, error), parts(text, tool state.status/error)",
        "derivable": "yes - assistant turns, tool states, message errors",
    }


def parse_qwen(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    files = sorted(root.glob("**/*.jsonl"))
    records: List[Dict[str, Any]] = []
    for path in files:
        session = Session("qwen", path.stem)
        for event in read_jsonl(path):
            session.touch(event.get("timestamp"))
            session.session_id = str(event.get("sessionId") or session.session_id)
            kind = event.get("type")
            message = event.get("message") or {}
            parts = message.get("parts") if isinstance(message.get("parts"), list) else []
            if kind == "user":
                session.add_user(parts)
            elif kind == "assistant":
                calls = sum(isinstance(item, dict) and "functionCall" in item for item in parts)
                session.add_assistant(
                    model=str(event.get("model") or ""),
                    provider="qwen",
                    tool_calls=calls,
                    stop=str(message.get("finishReason") or ""),
                )
            elif kind == "tool_result":
                result = event.get("toolCallResult") or {}
                error = str(result.get("status") or "").lower() in {"error", "failed", "failure"}
                for item in parts:
                    if not isinstance(item, dict):
                        continue
                    response = (item.get("functionResponse") or {}).get("response")
                    if isinstance(response, dict):
                        error = error or bool(response.get("error")) or response.get("success") is False
                session.add_tool_result(error)
        records.append(session.record())
    return records, {
        "sessions": len(files),
        "bytes": paths_bytes(files),
        "files": len(files),
        "shape": "jsonl: user/assistant/system/tool_result events, message.parts(functionCall/functionResponse), model, toolCallResult.status",
        "derivable": "yes - assistant calls, tool result status, model",
    }


def parse_goose(path: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    if not path.exists():
        return [], {"sessions": 0, "bytes": 0, "files": 0, "shape": "", "derivable": ""}
    conn = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
    sessions: Dict[str, Session] = {}
    try:
        for session_id, created, updated, provider, model_config in conn.execute(
            "SELECT id, created_at, updated_at, provider_name, model_config_json FROM sessions"
        ):
            session = Session("goose", str(session_id))
            session.touch(created)
            session.ended = parse_time(updated) or session.ended
            if provider:
                session.providers[str(provider)] += 1
            if model_config:
                try:
                    model_info = json.loads(model_config)
                except (TypeError, ValueError):
                    model_info = {}
                if isinstance(model_info, dict) and model_info.get("model_name"):
                    session.models[str(model_info["model_name"])] += 1
            sessions[session.session_id] = session
        for session_id, model in conn.execute(
            "SELECT session_id, model FROM usage_ledger WHERE model IS NOT NULL"
        ):
            session = sessions.get(str(session_id))
            if session is not None and model:
                session.models[str(model)] += 1
        for session_id, role, content_json, timestamp, created in conn.execute(
            "SELECT session_id, role, content_json, timestamp, created_timestamp FROM messages"
            " ORDER BY session_id, id"
        ):
            session = sessions.get(str(session_id))
            if session is None:
                continue
            session.touch(timestamp or created)
            try:
                blocks = json.loads(content_json)
            except (TypeError, ValueError):
                blocks = content_json
            if role == "user":
                texts = text_blocks(blocks)
                if texts.strip():
                    session.add_user(texts)
                for block in blocks if isinstance(blocks, list) else []:
                    if isinstance(block, dict) and block.get("type") == "toolResponse":
                        result = block.get("toolResult") or {}
                        if str(result.get("status") or "").lower() == "error":
                            session.add_tool_result(True)
            elif role == "assistant":
                calls = 0
                for block in blocks if isinstance(blocks, list) else []:
                    if not isinstance(block, dict):
                        continue
                    if block.get("type") == "toolRequest":
                        calls += 1
                    elif block.get("type") == "toolResponse":
                        result = block.get("toolResult") or {}
                        if str(result.get("status") or "").lower() == "error":
                            session.add_tool_result(True)
                session.add_assistant(tool_calls=calls)
        for session_id, session in sessions.items():
            session.abandoned_override = session.last_role == "user"
    finally:
        conn.close()
    return [session.record() for session in sessions.values()], {
        "sessions": len(sessions),
        "bytes": paths_bytes([path, pathlib.Path(str(path) + "-wal")]),
        "files": 1,
        "shape": "sqlite sessions(model_config, provider), messages(role, content_json text/toolRequest/toolResponse status), usage_ledger(model)",
        "derivable": "yes - tool request/response status, session model, message roles",
    }


def parse_vscode_tasks(root: pathlib.Path, store: str) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    tasks = sorted(path for path in root.glob("*") if path.is_dir()) if root.exists() else []
    records: List[Dict[str, Any]] = []
    total_bytes = 0
    for task in tasks:
        ui_path = task / "ui_messages.json"
        api_path = task / "api_conversation_history.json"
        ui = read_json(ui_path)
        api = read_json(api_path)
        ui = ui if isinstance(ui, list) else []
        api = api if isinstance(api, list) else []
        total_bytes += paths_bytes([ui_path, api_path])
        session = Session(store, task.name)
        timestamps = []
        completed = False
        # The task prompt is the first user message of the API history; the
        # follow-ups the operator typed are the ui_messages user_feedback rows.
        for message in api:
            if not isinstance(message, dict):
                continue
            role = message.get("role")
            content = message.get("content")
            if role == "assistant":
                session.add_assistant(provider=store)
            elif role == "user" and not session.prompt:
                text = text_blocks(content).split("<environment_details>", 1)[0]
                if "<task>" in text:
                    text = text.split("<task>", 1)[-1].split("</task>", 1)[0]
                session.add_user(text)
            if isinstance(content, list):
                for block in content:
                    if isinstance(block, dict) and block.get("type") == "tool_result" and block.get("is_error"):
                        session.add_tool_result(True)
        for entry in ui:
            if not isinstance(entry, dict):
                continue
            timestamps.append(entry.get("ts"))
            say = entry.get("say")
            ask = entry.get("ask")
            if say == "user_feedback":
                session.add_user(str(entry.get("text") or "").split("<environment_details>", 1)[0])
            elif say == "tool" or ask == "tool":
                session.tool_calls += 1
            elif say == "completion_result":
                completed = True
            elif say in {"api_req_failed", "error"} or ask == "api_req_failed":
                session.upstream_errors += 1
        for stamp in timestamps:
            session.touch(stamp)
        session.derivable = session.derivable or bool(api)
        session.end_reason = "completed" if completed else "stopped"
        session.abandoned_override = not completed
        records.append(session.record())
    return records, {
        "sessions": len(tasks),
        "bytes": total_bytes,
        "files": len(tasks),
        "shape": "per task: ui_messages.json(say/ask, ts) + api_conversation_history.json(role, text/tool_result blocks)",
        "derivable": "partial - completion/tool/api failure messages; model not stored",
    }


def parse_devin(root: pathlib.Path) -> Tuple[List[Dict[str, Any]], Dict[str, Any]]:
    dbs = sorted(root.glob("*.db"),
                 key=lambda path: path.stat().st_size if path.exists() else 0, reverse=True)
    records: List[Dict[str, Any]] = []
    for db_path in dbs:
        try:
            conn = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
        except sqlite3.Error:
            continue
        session = Session("devin_acp", db_path.stem)
        try:
            for kind, payload in conn.execute("SELECT kind, payload FROM messages ORDER BY position"):
                try:
                    data = json.loads(payload)
                except (TypeError, ValueError):
                    continue
                if not isinstance(data, dict):
                    continue
                content = data.get("content") or []
                chunks = []
                timestamp = ""
                for chunk in content if isinstance(content, list) else []:
                    if not isinstance(chunk, dict):
                        continue
                    body = chunk.get("content") or {}
                    if isinstance(body, dict):
                        if isinstance(body.get("text"), str):
                            chunks.append(body["text"])
                        meta = body.get("_meta") or chunk.get("_meta") or {}
                        if isinstance(meta, dict):
                            timestamp = timestamp or str(meta.get("cognition.ai/timestamp") or "")
                text = "\n".join(chunks).strip()
                session.touch(timestamp)
                if kind == "user_message":
                    session.add_user(text)
                elif kind == "agent_message":
                    session.add_assistant(model="unknown", provider="devin")
                elif kind == "tool_call":
                    session.tool_calls += 1
                    body = data.get("content") or {}
                    meta = body.get("_meta") if isinstance(body, dict) else {}
                    terminal = (meta or {}).get("terminal_exit") or {}
                    status = str(body.get("status") or "").lower() if isinstance(body, dict) else ""
                    if status in {"failed", "error"} or terminal.get("exit_code") not in (None, 0, "0"):
                        session.add_tool_result(True)
                if kind == "user_message":
                    session.last_role = "user"
        finally:
            conn.close()
        session.abandoned_override = session.last_role == "user"
        records.append(session.record())
    return records, {
        "sessions": len(dbs),
        "bytes": paths_bytes(dbs),
        "files": len(dbs),
        "shape": "sqlite messages(kind=user_message|agent_message|agent_thought|tool_call, payload chunks, terminal exit codes)",
        "derivable": "yes - tool exit codes, agent replies; model not stored",
    }


# --- finalisation ----------------------------------------------------------
def classify(record: Dict[str, Any]) -> Tuple[str, List[str]]:
    if not record.get("derivable"):
        return "unknown", []
    signals: List[str] = []
    errors = int(record.get("tool_error_count") or 0)
    calls = max(int(record.get("tool_call_count") or 0), 1)
    if errors >= TOOL_ERROR_BAD_THRESHOLD and errors >= TOOL_ERROR_BAD_RATE * calls:
        signals.append("tool_errors")
    if int(record.get("correction_count") or 0):
        signals.append("user_correction")
    if int(record.get("upstream_error_count") or 0):
        signals.append("upstream_error")
    if record.get("abandoned"):
        signals.append("abandoned")
    return ("bad" if signals else "good"), signals


def finalise(record: Dict[str, Any]) -> Tuple[Optional[Dict[str, Any]], str]:
    """Return (row, status) where status is ok | trivial | secret | empty."""
    prompt = str(record.get("prompt") or "").strip()
    if not prompt:
        return None, "empty"
    if int(record.get("user_turns") or 0) < MIN_USER_TURNS:
        return None, "trivial"
    if int(record.get("user_chars") or 0) < MIN_USER_CHARS:
        return None, "trivial"
    prompt, prompt_changed = scrub(prompt)
    fields = {
        "model": str(record.get("model") or "unknown"),
        "provider": str(record.get("provider") or "unknown"),
        "end_reason": str(record.get("end_reason") or ""),
        "store_source": str(record.get("store_source") or ""),
    }
    changed = prompt_changed
    for key, value in list(fields.items()):
        fields[key], field_changed = scrub(value)
        changed = changed or field_changed
    outcome, signals = classify(record)
    row = {
        "prompt": prompt,
        "model": fields["model"],
        "provider": fields["provider"],
        "tool_error_count": int(record.get("tool_error_count") or 0),
        "correction_count": int(record.get("correction_count") or 0),
        "abandoned": bool(record.get("abandoned")),
        "outcome": outcome,
        "source_store": record.get("source_store"),
        "timestamp": record.get("timestamp") or "",
        "session_hash": hashlib.sha256(
            ("%s|%s" % (record.get("source_store"), record.get("session_id"))).encode("utf-8")
        ).hexdigest(),
        "prompt_hash": hashlib.sha256(prompt.encode("utf-8")).hexdigest(),
        "user_turns": int(record.get("user_turns") or 0),
        "user_chars": int(record.get("user_chars") or 0),
        "tool_call_count": int(record.get("tool_call_count") or 0),
        "upstream_error_count": int(record.get("upstream_error_count") or 0),
        "end_reason": fields["end_reason"],
        "prompt_truncated": bool(record.get("prompt_truncated")),
        "scrubbed": changed,
        "signals": signals,
    }
    if fields["store_source"]:
        row["store_source"] = fields["store_source"]
    # Check the exact line that would be written, not just the fields: a value
    # that is harmless alone can look like a credential once serialised.
    if has_unremovable_secret(json.dumps(row, sort_keys=True, separators=(",", ":"))):
        return None, "secret"
    return row, "ok"


# --- inventory -------------------------------------------------------------
NOT_PARSED: Tuple[Tuple[str, str, str], ...] = (
    ("~/.aider.chat.history.md", "aider", "markdown chat log; 7 sessions, 1 user turn in total, nothing trainable"),
    ("~/.aider.input.history", "aider", "single-line prompt history, duplicates the markdown log"),
    ("~/.cline", "cline", "only a certificate file; tasks live in VS Code globalStorage (parsed)"),
    ("~/.continue", "continue", "no session files"),
    ("~/.amp", "amp", "no transcript; ~/.local/share/amp/session.json is 259 bytes of UI state"),
    ("~/.crush", "crush", "directory absent"),
    ("~/.config/opencode", "opencode-config", "configuration and plugins only; the session DB is parsed"),
    ("~/.gemini/antigravity/conversations", "antigravity-db", "protobuf step blobs; readable transcript.jsonl is parsed instead"),
    ("~/.gemini/antigravity-cli/conversations", "antigravity-cli-db", "protobuf step blobs; readable transcript.jsonl is parsed instead"),
    ("~/.kimi-code/sessions", "kimi-attachments", "attachments/source/*.db are copies of antigravity protobuf DBs; wire.jsonl is parsed"),
    ("~/.kimi-code/user-history", "kimi-history", "one 374-byte prompt-only history file"),
    ("~/.kimi/telemetry", "kimi-telemetry", "failed-call telemetry, not sessions"),
    ("~/.codex/archived_sessions", "codex-archive", "empty"),
    ("~/BACKUP-SAFE/codex-raw", "codex-backup", "2481 zstd rollouts, 100% already in codex_threads; projection preferred"),
    ("~/.codex/sqlite/codex.db", "codex-catalogue", "thread catalogue only; no transcripts"),
    ("~/.codex/logs_2.sqlite", "codex-logs", "runtime logs, not sessions"),
    ("~/.hermes/sessions/sessions.json", "hermes-sessions-index", "session metadata index; state.db holds the transcripts"),
    ("~/.hermes/sessions.db", "hermes-sessions-db", "0 bytes"),
    ("~/.hermes/logs", "hermes-logs", "runtime logs, not sessions"),
    ("~/.hermes/.hermes_history", "hermes-input-history", "prompt-only input history, duplicated by state.db"),
    ("~/.hermes/state-snapshots", "hermes-snapshot", "old copy of state.db; current state.db is parsed"),
    ("~/.hermes/transcript-wrapped.txt", "hermes-transcript-text", "one wrapped conversation text without structure"),
    ("~/Library/Application Support/AgentSessions/index.db", "agent-sessions-index", "search index with lossy text; used for cross-check only"),
    ("~/Library/Application Support/Claude/claude-code-sessions", "claude-desktop", "session metadata only, no prompts"),
    ("~/Library/Application Support/Claude", "claude-desktop-app", "Electron cache; no transcripts"),
    ("~/Library/Application Support/Codex", "codex-desktop", "Electron cache; no transcripts"),
    ("~/Library/Application Support/Hermes", "hermes-desktop", "Electron cache; no transcripts"),
    ("~/Library/Application Support/Goose", "goose-desktop", "Electron cache; sessions live in ~/.local/share/goose (parsed)"),
    ("~/Library/Application Support/kimi-code-app", "kimi-desktop", "browser receipts, no transcripts"),
    ("~/Library/Application Support/kimi-desktop", "kimi-daimon", "conversations.sqlite has 0 rows"),
    ("~/Library/Application Support/Trae", "trae", "ai-agent database is not a readable sqlite file"),
    ("~/Library/Application Support/ZCode", "zcode-desktop", "Electron perf DBs only"),
    ("~/Library/Application Support/Antigravity", "antigravity-app", "Electron perf DBs only"),
    ("~/Library/Application Support/Devin/User/History", "devin-history", "file edit history, not sessions"),
    ("~/Library/Application Support/Command Code", "command-code", "thread index has 0 rows"),
    ("~/Library/Application Support/app.chatwise", "chatwise", "general chat app: 1 chat, 1 message"),
    ("~/Library/Application Support/xyz.chatboxapp.app", "chatbox", "database index has 0 rows"),
    ("~/.empryo", "empryo", "patch-log sessions without prompt text"),
    ("~/Developer/.empryo", "empryo-dev", "one 2KB patch log, no prompt text"),
    ("~/.atomic-agent", "atomic-agent", "8 traces with route metadata but no full user prompts"),
    ("~/.zcode/cli/rollout", "zcode-rollout", "model I/O records carry responses but no request messages"),
    ("~/.zcode/cli/log", "zcode-log", "runtime logs, not sessions"),
    ("~/.lmstudio/conversations", "lmstudio", "general chat, not a coding agent"),
    ("~/.grok/sessions", "grok", "indexed by AgentSessions but no files remain"),
    ("~/.dsh/sessions", "deepseek-harness", "indexed by AgentSessions but no files remain"),
    ("~/.factory/sessions", "droid", "indexed by AgentSessions but no files remain"),
    ("~/.t3/userdata/logs", "t3", "renderer and server traces, not sessions"),
    ("~/.openpocket/workspace/sessions", "openpocket", "markdown session notes, no prompt record"),
    ("~/.codex-chatgpt-web", "chatgpt-web", "browser login profile, no transcripts"),
    ("~/Library/Application Support/Code/User/globalStorage/state.vscdb", "copilot-chat", "no chat transcripts stored, only UI keys"),
)


def store_paths() -> "OrderedDict[str, pathlib.Path]":
    return OrderedDict([
        ("pi", HOME / ".pi/agent/sessions"),
        ("pi_backup", HOME / ".pi/agent.backup-before-clean-20261116T111752Z/sessions"),
        ("omp", HOME / ".omp/agent/sessions"),
        ("hermes_state_db", HOME / ".hermes/state.db"),
        ("hermes_a2a", HOME / ".hermes/a2a_conversations"),
        ("claude_projects", HOME / ".claude/projects"),
        ("codex_threads", HOME / ".codex"),
        ("codex_rollouts", HOME / ".codex/sessions"),
        ("antigravity", HOME / ".gemini"),
        ("kimi_wire", HOME / ".kimi-code/sessions"),
        ("opencode_db", HOME / ".local/share/opencode/opencode.db"),
        ("qwen", HOME / ".qwen/projects"),
        ("goose", HOME / ".local/share/goose/sessions/sessions.db"),
        ("gemini_chats", HOME / ".gemini"),
        ("vscode_cline", HOME / "Library/Application Support/Code/User/globalStorage/saoudrizwan.claude-dev/tasks"),
        ("vscode_roo", HOME / "Library/Application Support/Code/User/globalStorage/rooveterinaryinc.roo-cline/tasks"),
        ("vscode_kilo", HOME / "Library/Application Support/Code/User/globalStorage/kilocode.kilo-code/tasks"),
        ("devin_acp", HOME / "Library/Application Support/Devin/User/acp-messages"),
        ("claude_history", HOME / ".claude/history.jsonl"),
        ("codex_history", HOME / ".codex/history.jsonl"),
    ])


def new_stats() -> Dict[str, Any]:
    return {
        "scanned": 0,
        "usable": 0,
        "trivial": 0,
        "secret": 0,
        "empty": 0,
        "duplicate": 0,
        "scrubbed": 0,
        "models": Counter(),
        "outcomes": Counter(),
        "first": "",
        "last": "",
    }


def harvest(
    stores: Sequence[str],
    paths: Optional[Dict[str, pathlib.Path]] = None,
    log: bool = False,
) -> Tuple[List[Dict[str, Any]], "OrderedDict[str, Dict[str, Any]]"]:
    all_paths = store_paths()
    if paths:
        all_paths.update(paths)
    rows: List[Dict[str, Any]] = []
    stats: "OrderedDict[str, Dict[str, Any]]" = OrderedDict()
    seen: Dict[str, str] = {}
    seen_ids: set = set()

    for name in stores:
        path = all_paths.get(name)
        if path is None:
            continue
        if log:
            print("harvest: %s (%s)" % (name, path), file=sys.stderr, flush=True)
        if not path.exists():
            entry = new_stats()
            entry["missing"] = True
            stats[name] = entry
            continue
        try:
            if name in {"pi", "pi_backup"}:
                records, info = parse_pi_like(path, name)
            elif name == "omp":
                records, info = parse_pi_like(path, name)
            elif name == "hermes_state_db":
                records, info = parse_hermes(path)
            elif name == "hermes_a2a":
                records, info = parse_a2a(path)
            elif name == "claude_projects":
                records, info = parse_claude_projects(path)
            elif name == "claude_history":
                records, info = parse_prompt_history(
                    path, name, "sessionId", "display", "timestamp", "anthropic"
                )
            elif name == "codex_threads":
                records, info = parse_codex_threads(path)
            elif name == "codex_rollouts":
                records, info = parse_codex_rollouts(path)
            elif name == "codex_history":
                records, info = parse_prompt_history(
                    path, name, "session_id", "text", "ts", "openai"
                )
            elif name == "antigravity":
                records, info = parse_antigravity(path)
            elif name == "gemini_chats":
                records, info = parse_gemini_chats(path)
            elif name == "kimi_wire":
                records, info = parse_kimi_wire(path)
            elif name == "opencode_db":
                records, info = parse_opencode_db(path)
            elif name == "qwen":
                records, info = parse_qwen(path)
            elif name == "goose":
                records, info = parse_goose(path)
            elif name in {"vscode_cline", "vscode_roo", "vscode_kilo"}:
                records, info = parse_vscode_tasks(path, name)
            elif name == "devin_acp":
                records, info = parse_devin(path)
            else:
                continue
        except (OSError, sqlite3.Error, ValueError) as error:
            entry = new_stats()
            entry["error"] = "%s: %s" % (type(error).__name__, error)
            stats[name] = entry
            continue

        entry = new_stats()
        entry.update(info)
        entry["scanned"] = len(records)
        if entry.get("bytes", 0) == 0 and path.is_file():
            entry["bytes"] = paths_bytes([path])
        for record in records:
            stamp = record.get("timestamp") or ""
            if stamp:
                entry["first"] = min(entry["first"] or stamp, stamp)
                entry["last"] = max(entry["last"] or stamp, stamp)
            session_id = str(record.get("session_id") or "")
            if record.get("prompt_only") and session_id and session_id in seen_ids:
                # The same session already arrived from a store with real
                # outcome signal; a prompt-only copy adds nothing.
                entry["duplicate"] += 1
                continue
            if session_id:
                seen_ids.add(session_id)
            row, status = finalise(record)
            if row is None:
                entry[status if status in {"trivial", "secret", "empty"} else "empty"] += 1
                continue
            digest = row["prompt_hash"]
            if digest in seen:
                entry["duplicate"] += 1
                continue
            seen[digest] = name
            if row["scrubbed"]:
                entry["scrubbed"] += 1
            entry["usable"] += 1
            entry["models"][row["model"]] += 1
            entry["outcomes"][row["outcome"]] += 1
            rows.append(row)
        stats[name] = entry
    return rows, stats


def indexed_only() -> Optional[List[Tuple[str, int, int, int]]]:
    """Sessions known to the AgentSessions index, with how many files remain."""
    path = HOME / "Library/Application Support/AgentSessions/index.db"
    if not path.exists():
        return None
    try:
        conn = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
    except sqlite3.Error:
        return None
    results: List[Tuple[str, int, int, int]] = []
    try:
        for source, sessions, size in conn.execute(
            "SELECT source, COUNT(*), SUM(size) FROM session_meta GROUP BY source ORDER BY COUNT(*) DESC"
        ):
            paths = [row[0] for row in conn.execute(
                "SELECT DISTINCT path FROM files WHERE source=? AND path IS NOT NULL", (source,)
            )]
            present = sum(1 for raw in paths if pathlib.Path(str(raw)).exists())
            results.append((str(source), int(sessions or 0), int(size or 0), present))
    except sqlite3.Error:
        return None
    finally:
        conn.close()
    return results


def write_inventory(
    path: pathlib.Path,
    rows: Sequence[Dict[str, Any]],
    stats: "OrderedDict[str, Dict[str, Any]]",
    indexed: Optional[Sequence[Tuple[str, int, int, int]]],
) -> None:
    outcomes: Counter = Counter(row["outcome"] for row in rows)
    stores = [name for name in stats if not stats[name].get("missing")]
    lines = [
        "# Local AI session inventory",
        "",
        "Generated %s by `harvest_sessions.py`. Corpus: `%s` (%d rows, %s)."
        % (
            datetime.now(timezone.utc).strftime("%Y-%m-%d %H:%M UTC"),
            CORPUS_PATH.name,
            len(rows),
            human_bytes(CORPUS_PATH.stat().st_size if CORPUS_PATH.exists() else 0),
        ),
        "",
        "Everything was read in place and read-only. Nothing was uploaded or committed.",
        "",
        "## Stores parsed",
        "",
        "| Store | Sessions | Usable | Trivial | Secret | Dup | Scrubbed | Date range | Size | Top models | Good | Bad | Unknown |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: | --- | ---: | ---: | ---: |",
    ]
    for name in stores:
        entry = stats[name]
        counts = entry.get("outcomes") or Counter()
        models = ", ".join(
            "%s (%d)" % (model, count) for model, count in (entry.get("models") or Counter()).most_common(3)
        ) or "-"
        span = "%s -> %s" % (str(entry.get("first") or "?")[:10], str(entry.get("last") or "?")[:10])
        lines.append(
            "| %s | %d | %d | %d | %d | %d | %d | %s | %s | %s | %d | %d | %d |"
            % (
                name,
                entry.get("scanned", 0),
                entry.get("usable", 0),
                entry.get("trivial", 0),
                entry.get("secret", 0),
                entry.get("duplicate", 0),
                entry.get("scrubbed", 0),
                span,
                human_bytes(int(entry.get("bytes") or 0)),
                models,
                counts["good"],
                counts["bad"],
                counts["unknown"],
            )
        )
    lines.append(
        "| **total** | %d | %d | %d | %d | %d | %d | | | | %d | %d | %d |"
        % (
            sum(stats[name].get("scanned", 0) for name in stores),
            len(rows),
            sum(stats[name].get("trivial", 0) for name in stores),
            sum(stats[name].get("secret", 0) for name in stores),
            sum(stats[name].get("duplicate", 0) for name in stores),
            sum(stats[name].get("scrubbed", 0) for name in stores),
            outcomes["good"],
            outcomes["bad"],
            outcomes["unknown"],
        )
    )
    lines += [
        "",
        "## Record shape and derivability",
        "",
        "| Store | What the store records | Can outcomes be derived? |",
        "| --- | --- | --- |",
    ]
    for name in stores:
        entry = stats[name]
        lines.append("| %s | %s | %s |" % (name, entry.get("shape") or "-", entry.get("derivable") or "-"))
    lines += [
        "",
        "## Outcome distribution",
        "",
        "| Outcome | Rows |",
        "| --- | ---: |",
        "| good | %d |" % outcomes["good"],
        "| bad | %d |" % outcomes["bad"],
        "| unknown | %d |" % outcomes["unknown"],
        "",
        "`bad` means at least one observed signal: tool errors (2 or more and at",
        "least %d%% of tool-calling turns), a user correction, an upstream error, or" % int(TOOL_ERROR_BAD_RATE * 100),
        "abandonment. `good` means a finished session with none. `unknown` means the",
        "store keeps no assistant or tool activity to judge.",
        "",
        "## Filtering",
        "",
        "| Reason | Records |",
        "| --- | ---: |",
        "| Written to corpus | %d |" % len(rows),
        "| Scrubbed before writing | %d |"
        % sum(stats[name].get("scrubbed", 0) for name in stores),
        "| Dropped: fewer than %d user turns or %d chars | %d |"
        % (
            MIN_USER_TURNS,
            MIN_USER_CHARS,
            sum(stats[name].get("trivial", 0) for name in stores),
        ),
        "| Dropped: unremovable secret | %d |"
        % sum(stats[name].get("secret", 0) for name in stores),
        "| Dropped: duplicate prompt | %d |"
        % sum(stats[name].get("duplicate", 0) for name in stores),
        "| Dropped: empty prompt | %d |"
        % sum(stats[name].get("empty", 0) for name in stores),
        "",
        "Dedupe key is the SHA-256 of the scrubbed prompt. Structured stores are read",
        "before prompt-only histories, so a prompt that exists in both keeps the row",
        "with real outcome signal; a prompt-only row whose session id was already",
        "harvested from a structured store is dropped as a duplicate.",
        "",
        "## Stores present but not parsed",
        "",
        "| Path | Store | Reason | Size |",
        "| --- | --- | --- | ---: |",
    ]
    for raw_path, name, reason in NOT_PARSED:
        target = pathlib.Path(raw_path.replace("~", str(HOME), 1))
        if not target.exists():
            continue
        lines.append(
            "| %s | %s | %s | %s |"
            % (raw_path, name, reason, human_bytes(tree_bytes(target)))
        )
    if indexed:
        lines += [
            "",
            "## AgentSessions index cross-check",
            "",
            "The operator's AgentSessions index was not used as a data source (its text is lossy).",
            "It shows which stores exist and where source files have since disappeared.",
            "",
            "| Source | Indexed sessions | Indexed bytes | Files still on disk |",
            "| --- | ---: | ---: | ---: |",
        ]
        for source, sessions, size, present in indexed:
            lines.append("| %s | %d | %s | %d |" % (source, sessions, human_bytes(size), present))
    for name, entry in stats.items():
        if entry.get("error"):
            lines += ["", "## Parse error: %s" % name, "", "`%s`" % entry["error"]]
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output-dir", default=str(OUTPUT_DIR))
    parser.add_argument("--stores", default=",".join(store_paths()))
    parser.add_argument("--log", action="store_true")
    args = parser.parse_args(argv)

    output_dir = pathlib.Path(args.output_dir)
    output_dir.mkdir(parents=True, exist_ok=True)
    corpus = output_dir / "corpus.jsonl"
    inventory = output_dir / "INVENTORY.md"

    global CORPUS_PATH, INVENTORY_PATH
    CORPUS_PATH, INVENTORY_PATH = corpus, inventory

    wanted = [item.strip() for item in args.stores.split(",") if item.strip() in store_paths()]
    rows, stats = harvest(wanted, log=args.log)

    with corpus.open("w", encoding="utf-8") as handle:
        for row in rows:
            handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")
    write_inventory(inventory, rows, stats, indexed_only())

    outcomes = Counter(row["outcome"] for row in rows)
    summary = {
        "rows": len(rows),
        "outcomes": dict(outcomes),
        "scrubbed": sum(entry.get("scrubbed", 0) for entry in stats.values()),
        "dropped_secret": sum(entry.get("secret", 0) for entry in stats.values()),
        "dropped_trivial": sum(entry.get("trivial", 0) for entry in stats.values()),
        "dropped_duplicate": sum(entry.get("duplicate", 0) for entry in stats.values()),
        "corpus": str(corpus),
        "inventory": str(inventory),
        "stores": {name: entry.get("usable", 0) for name, entry in stats.items()},
        "errors": {name: entry["error"] for name, entry in stats.items() if entry.get("error")},
    }
    print(json.dumps(summary, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
