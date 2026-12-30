#!/usr/bin/env python3
"""Export privacy-safe per-call and per-session training rows from telemetry JSONL.

Input is an analytics export of ``router.model_router_request_telemetry`` rows
(one JSON object per line, telemetry column names). Output is two deterministic
JSONL files: one row per served call and one aggregate row per session. Call
rows carry the Stage 1 feature fields, so ``stage1.extract_stage1`` and the
trainers in this directory read them without further preparation; rows without
a judged ``difficulty`` are marked ``unlabelled_needs_judge`` and skipped by
``row_filter`` until a label exists.

Privacy is structural: output rows are built from a fixed allowlist of metadata
fields, never copied from the input. Raw session/request/installation IDs are
replaced by a salted SHA-256 session hash of the compound (session, installation)
identity, so one client session ID reused on two installations stays two
sessions. Consent fails closed: only rows with
an explicit ``training_allowed: true`` are exported (``false``, ``NULL``, a
missing key or any non-boolean value is dropped). Prompt/response text is emitted only
with ``--include-captured-content`` AND an explicit per-row opt-in
(``content_capture: true`` or ``capture_mode: "full"``), and only after secret
scrubbing; anything still credential-shaped is dropped, never written.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Iterable, Mapping

try:
    from .harvest_sessions import has_unremovable_secret, parse_time, scrub
except ImportError:
    from harvest_sessions import has_unremovable_secret, parse_time, scrub

DEFAULT_SALT = "nuri-export-v1"
CONTENT_FIELDS = ("prompt_text", "response_text")
TRUNCATED_FINISH_REASONS = frozenset({"length", "max_tokens"})


def session_hash(session_id: str, salt: str, installation_id: str | None = None) -> str:
    """Salted SHA-256 of the session identity; never the raw identifiers.

    Client session IDs are not globally scoped, so the installation is part of
    the identity whenever the row carries one. Each component is length-prefixed
    before hashing, so no separator inside a raw ID can make two different
    (session, installation) pairs hash to the same value, and a missing
    installation is distinct from an empty one.
    """
    identity = "%s|%d:%s" % (salt, len(session_id), session_id)
    if installation_id:
        identity += "|%d:%s" % (len(installation_id), installation_id)
    return hashlib.sha256(identity.encode("utf-8")).hexdigest()


def _int(value: Any) -> int | None:
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and math.isfinite(value) and value.is_integer():
        return int(value)
    return None


def _float(value: Any) -> float | None:
    if isinstance(value, bool) or value is None:
        return None
    try:
        number = float(value)
    except (TypeError, ValueError):
        return None
    return number if math.isfinite(number) else None


def _unit_float(value: Any) -> float | None:
    number = _float(value)
    return number if number is not None and 0.0 <= number <= 1.0 else None


def _iso(moment: datetime) -> str:
    if moment.tzinfo is None:
        moment = moment.replace(tzinfo=timezone.utc)
    return moment.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def _label(value: Any, tally: dict[str, int]) -> str | None:
    """A metadata string, or None when absent or still credential-shaped."""
    if not isinstance(value, str) or not value.strip():
        return None
    if has_unremovable_secret(value):
        tally["unsafe_label_fields_dropped"] += 1
        return None
    return value


def _tool_counts(row: Mapping[str, Any]) -> tuple[int, int]:
    counts = row.get("latest_tool_call_counts")
    calls = errors = 0
    if isinstance(counts, Mapping):
        for entry in counts.values():
            if isinstance(entry, Mapping):
                calls += _int(entry.get("calls")) or 0
                errors += _int(entry.get("errors")) or 0
    return calls, errors


def _build_call(
    row: Mapping[str, Any], salt: str, tally: dict[str, int], include_content: bool
) -> tuple[dict[str, Any], datetime] | None:
    session_id = row.get("session_id")
    moment = parse_time(row.get("timestamp"))
    if not isinstance(session_id, str) or not session_id.strip() or moment is None:
        return None
    installation_id = row.get("installation_id")
    hashed = session_hash(
        session_id, salt, installation_id if isinstance(installation_id, str) and installation_id else None
    )
    status = _int(row.get("upstream_status_code"))
    if status is None:
        status = _int(row.get("http_status"))
    output_tokens = _int(row.get("output_tokens"))
    finish = _label(
        row.get("upstream_finish_reason") or row.get("stop_reason") or row.get("finish_reason"),
        tally,
    )
    tool_calls, tool_errors = _tool_counts(row)
    attempts = row.get("attempts")
    retry_count = _int(row.get("retry_count"))
    if retry_count is None:
        retry_count = max(0, len(attempts) - 1) if isinstance(attempts, list) else 0
    fallback_count = _int(row.get("rescue_count"))
    if fallback_count is None:
        fallback_count = _int(row.get("fallback_count"))
    if fallback_count is None:
        fallback_count = 1 if row.get("failover_used") else 0
    cost_usd = _float(row.get("cost_usd"))
    if cost_usd is None:
        input_micros = _int(row.get("actual_input_cost_usd"))
        output_micros = _int(row.get("actual_output_cost_usd"))
        if input_micros is not None or output_micros is not None:
            cost_usd = ((input_micros or 0) + (output_micros or 0)) / 1_000_000
    captured = row.get("content_capture") is True or row.get("capture_mode") == "full"
    difficulty = _unit_float(row.get("difficulty"))
    call: dict[str, Any] = {
        "row_type": "call",
        "session_hash": hashed,
        "timestamp": _iso(moment),
        "has_tools": bool(row.get("has_tools"))
        or (_int(row.get("tool_use_blocks")) or 0) > 0
        or tool_calls > 0,
        "has_images": bool(row.get("has_images") or row.get("has_media")),
        "estimated_input_tokens": _int(row.get("estimated_input_tokens")) or 0,
        "message_count": _int(row.get("spiral_message_count")) or 0,
        "tool_call_count": _int(row.get("spiral_tool_call_count"))
        or _int(row.get("tool_use_blocks"))
        or tool_calls,
        "tool_error_count": _int(row.get("spiral_errored_results")) or tool_errors,
        "consecutive_tool_errors": _int(row.get("spiral_err_streak")) or 0,
        "predicted_difficulty": _unit_float(row.get("predicted_difficulty"))
        if row.get("predicted_difficulty") is not None
        else _unit_float(row.get("chosen_score")),
        "domain": _label(row.get("classifier_predicted_label") or row.get("domain"), tally),
        "requested_model": _label(row.get("requested_model"), tally),
        "initial_model": _label(row.get("plan_model") or row.get("decision_model"), tally),
        "served_model": _label(row.get("served_model") or row.get("decision_model"), tally),
        "provider": _label(row.get("decision_provider") or row.get("provider"), tally),
        "fallback_count": max(0, fallback_count),
        "retry_count": max(0, retry_count),
        "finish_reason": finish,
        "latency_ms": _int(row.get("total_latency_ms"))
        or _int(row.get("route_latency_ms"))
        or _int(row.get("latency_ms")),
        "input_tokens": _int(row.get("input_tokens")),
        "output_tokens": output_tokens,
        "cost_usd": cost_usd,
        "http_status": status,
        "empty_response": bool(row.get("empty_response") or row.get("empty"))
        if ("empty_response" in row or "empty" in row)
        else (status == 200 and output_tokens == 0),
        "truncated": bool(row.get("truncated"))
        if "truncated" in row
        else finish in TRUNCATED_FINISH_REASONS,
        "error_in_200": bool(row.get("error_in_200"))
        if "error_in_200" in row
        else (status == 200 and bool(row.get("error_class"))),
        "spiral_signal": bool(row.get("spiral_signal"))
        or bool(row.get("spiral_reasons"))
        or (_int(row.get("spiral_err_streak")) or 0) >= 2,
        "correction_signal": bool(row.get("correction_signal") or row.get("correction")),
        "content_capture": captured,
        "difficulty": difficulty,
        "label_status": "labelled" if difficulty is not None else "unlabelled_needs_judge",
        "_request_id": row.get("request_id") if isinstance(row.get("request_id"), str) else None,
        "_explicit_turn": _int(row.get("turn_index")),
    }
    for field in CONTENT_FIELDS:
        if field not in row:
            continue
        text = row[field]
        if not include_content or not captured or not isinstance(text, str):
            tally["content_fields_dropped"] += 1
            continue
        scrubbed, changed = scrub(text)
        if has_unremovable_secret(scrubbed):
            tally["content_fields_dropped"] += 1
            continue
        call[field] = scrubbed
        tally["content_fields_redacted" if changed else "content_fields_included"] += 1
    return call, moment


def _session_row(
    hashed: str, calls: list[dict[str, Any]], first_seen: str, last_seen: str
) -> dict[str, Any]:
    return {
        "row_type": "session",
        "session_hash": hashed,
        "turns": len(calls),
        "first_timestamp": first_seen,
        "last_timestamp": last_seen,
        "requested_models": sorted({c["requested_model"] for c in calls if c["requested_model"]}),
        "served_models": sorted({c["served_model"] for c in calls if c["served_model"]}),
        "total_input_tokens": sum(c["input_tokens"] or 0 for c in calls),
        "total_output_tokens": sum(c["output_tokens"] or 0 for c in calls),
        "total_cost_usd": round(sum(c["cost_usd"] or 0.0 for c in calls), 6),
        "fallback_turns": sum(1 for c in calls if c["fallback_count"] > 0),
        "retry_total": sum(c["retry_count"] for c in calls),
        "empty_turns": sum(1 for c in calls if c["empty_response"]),
        "truncated_turns": sum(1 for c in calls if c["truncated"]),
        "error_in_200_turns": sum(1 for c in calls if c["error_in_200"]),
        "spiral_signal": any(c["spiral_signal"] for c in calls),
        "correction_signal": any(c["correction_signal"] for c in calls),
        "has_tools": any(c["has_tools"] for c in calls),
        "has_images": any(c["has_images"] for c in calls),
    }


def export_rows(
    rows: Iterable[Any],
    *,
    salt: str,
    now: datetime,
    max_age_days: float | None = None,
    include_content: bool = False,
) -> tuple[list[dict[str, Any]], list[dict[str, Any]], dict[str, Any]]:
    """Return (call rows, session rows, summary) — deterministic for equal inputs."""
    tally = {
        "input_rows": 0,
        "dropped_malformed": 0,
        "dropped_expired": 0,
        "dropped_not_allowed": 0,
        "content_fields_dropped": 0,
        "content_fields_redacted": 0,
        "content_fields_included": 0,
        "unsafe_label_fields_dropped": 0,
    }
    cutoff = now - timedelta(days=max_age_days) if max_age_days is not None else None
    groups: dict[str, list[tuple[dict[str, Any], datetime]]] = {}
    for row in rows:
        tally["input_rows"] += 1
        if not isinstance(row, Mapping):
            tally["dropped_malformed"] += 1
            continue
        # Fail closed: only an explicit ``true`` is consent. Legacy rows carry
        # NULL (or no key) from before the column existed; a missing, falsy or
        # non-boolean value must never be read as permission to train.
        if row.get("training_allowed") is not True:
            tally["dropped_not_allowed"] += 1
            continue
        # Retention runs before the row is built, so an expired row is counted
        # as expired only: it never touches the content or label tallies, which
        # describe exported rows. (A row whose timestamp does not parse falls
        # through to the shape check below.)
        if cutoff is not None:
            moment = parse_time(row.get("timestamp"))
            if moment is not None and moment < cutoff:
                tally["dropped_expired"] += 1
                continue
        built = _build_call(row, salt, tally, include_content)
        if built is None:
            tally["dropped_malformed"] += 1
            continue
        call, moment = built
        groups.setdefault(call["session_hash"], []).append((call, moment))
    calls: list[dict[str, Any]] = []
    sessions: list[dict[str, Any]] = []
    for hashed in sorted(groups):
        items = sorted(groups[hashed], key=lambda item: (item[1], item[0]["_request_id"] or ""))
        # Time bounds are the min/max over the calls' instants, independent of
        # the emitted turn order (explicit turn_index may disagree with time).
        # Compared as datetimes: ISO strings with and without microseconds do
        # not sort chronologically as text.
        first_seen = _iso(min(moment for _, moment in items))
        last_seen = _iso(max(moment for _, moment in items))
        session_calls: list[dict[str, Any]] = []
        for position, (call, moment) in enumerate(items):
            explicit = call.pop("_explicit_turn")
            call["turn_index"] = explicit if explicit is not None and explicit >= 0 else position
            request_id = call.pop("_request_id")
            identity = request_id or "%d|%s" % (call["turn_index"], _iso(moment))
            call["row_id"] = hashlib.sha256((hashed + "|" + identity).encode("utf-8")).hexdigest()
            session_calls.append(call)
        session_calls.sort(key=lambda c: (c["turn_index"], c["timestamp"], c["row_id"]))
        # The previous-model chain describes the emitted order, so it is built
        # only after the explicit turn_index sort, not in timestamp order.
        previous = ""
        for call in session_calls:
            call["previous_served_model"] = previous
            previous = call["served_model"] or ""
        calls.extend(session_calls)
        sessions.append(_session_row(hashed, session_calls, first_seen, last_seen))
    total = len(calls)

    def rate(predicate: Any) -> float:
        return round(sum(1 for call in calls if predicate(call)) / total, 4) if total else 0.0

    summary = dict(tally)
    summary.update(
        {
            "exported_calls": total,
            "exported_sessions": len(sessions),
            "empty_rate": rate(lambda c: c["empty_response"]),
            "truncated_rate": rate(lambda c: c["truncated"]),
            "error_in_200_rate": rate(lambda c: c["error_in_200"]),
            "fallback_rate": rate(lambda c: c["fallback_count"] > 0),
        }
    )
    return calls, sessions, summary


def _write_jsonl(path: Path, rows: Iterable[Mapping[str, Any]]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", encoding="utf-8") as handle:
        for row in rows:
            handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", required=True, help="telemetry export JSONL")
    parser.add_argument("--output", required=True, help="per-call training JSONL")
    parser.add_argument("--sessions-output", help="per-session JSONL (default: <output stem>-sessions.jsonl)")
    parser.add_argument("--summary", help="also write the summary JSON to this path")
    parser.add_argument("--salt", default=os.environ.get("NURI_EXPORT_SALT", DEFAULT_SALT))
    parser.add_argument("--max-age-days", type=float, help="drop rows older than this many days")
    parser.add_argument("--now", help="reference time for retention (ISO 8601; default: current UTC)")
    parser.add_argument(
        "--include-captured-content",
        action="store_true",
        help="include scrubbed prompt/response text only on rows explicitly opted into capture",
    )
    args = parser.parse_args(argv)
    if args.max_age_days is not None and args.max_age_days <= 0:
        parser.error("--max-age-days must be positive")
    now = datetime.now(timezone.utc)
    if args.now:
        parsed = parse_time(args.now)
        if parsed is None:
            parser.error("--now must be an ISO 8601 timestamp")
        now = parsed
    rows: list[Any] = []
    with Path(args.input).open("r", encoding="utf-8") as handle:
        for line in handle:
            if not line.strip():
                continue
            try:
                rows.append(json.loads(line))
            except json.JSONDecodeError:
                rows.append(None)
    calls, sessions, summary = export_rows(
        rows,
        salt=args.salt,
        now=now,
        max_age_days=args.max_age_days,
        include_content=args.include_captured_content,
    )
    output = Path(args.output)
    sessions_output = (
        Path(args.sessions_output)
        if args.sessions_output
        else output.with_name(output.stem + "-sessions.jsonl")
    )
    _write_jsonl(output, calls)
    _write_jsonl(sessions_output, sessions)
    if args.summary:
        summary_path = Path(args.summary)
        summary_path.parent.mkdir(parents=True, exist_ok=True)
        summary_path.write_text(json.dumps(summary, sort_keys=True, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(summary, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())