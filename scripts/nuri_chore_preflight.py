#!/usr/bin/env python3
"""Offline, read-only preflight for Nuri maintenance prerequisites and reports.

Reads host files only: no network, Docker, database or writes. Never prints
credential values, log contents, or report bodies: only paths, dates, and a
fixed status vocabulary.

Covers the daily health test, daily pool measurement and weekly retraining,
for both layouts: the split agent chores (reports/chores/) and the legacy
combined auto-improve job (reports/auto-<date>.md).
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
from datetime import date, datetime, timezone
from pathlib import Path

OK = "ok"
NO_NEW_DATA = "no_new_data"
MISSED = "missed"
FAILED = "failed"
MISSING_PREREQUISITE = "missing_prerequisite"
RETRAIN_WINDOW_DAYS = 7

NO_NEW_RE = re.compile(
    r"(?i)\bno[- ]new[- ](?:data|rows)\b|\bno new (?:labelled|labeled|rows?|data)\b"
    r"|\bnothing to train\b|\bno new labelled or pi rows\b"
)
RESULT_RE = re.compile(r"(?im)^Result:[ \t]*(.*)$")
HEALTH_GATES = {
    "models_callable", "collapse_warning_clear", "route_p95_within_limit",
    "routes_resolved", "answers_non_empty",
}
LEGACY_FIELD_RE = re.compile(r"^(Probes|Pool changes|Measure|Label|Pi corpus|Retrain|Promote|Health|Rollback): (.*)$")
LEGACY_HEADER_RE = re.compile(r"^# Nuri auto-improve (\S+) — (.+)$")
HEALTH_MD_RE = re.compile(r"^# Nuri daily test (\d{4}-\d{2}-\d{2}) — (PASS|FAIL)\b")
REPORT_DATE_RE = re.compile(r"^retrain-(\d{4}-\d{2}-\d{2})\.md$")


class Result:
    def __init__(self, status: str, detail: str) -> None:
        self.status = status
        self.detail = detail

    def render(self, job: str) -> str:
        return f"{job}: {self.status} ({self.detail})"


def has_operator_token(path: Path) -> bool:
    """Match the first exact assignment used by the split agent's key helper."""
    try:
        with path.open(encoding="utf-8", errors="replace") as stream:
            for line in stream:
                if line.startswith("NURI_OPERATOR_TOKEN="):
                    value = line.partition("=")[2].strip().strip("'\"").strip()
                    return bool(value) and not value.startswith("#")
    except OSError:
        pass
    return False


def missing_agent_credentials(chores_root: Path) -> list[str]:
    missing = []
    if not (chores_root / "agent" / "models.json").is_file():
        missing.append("agent/models.json")
    key_script = chores_root / "agent" / "router-key.sh"
    if not key_script.is_file():
        missing.append("agent/router-key.sh")
    elif not os.access(key_script, os.X_OK):
        missing.append("agent/router-key.sh (not executable)")
    return missing


def detect_mode(cron_dir: Path) -> str:
    if (cron_dir / "nuri-chores").is_file():
        return "conflict" if (cron_dir / "nuri-auto-improve").is_file() else "split"
    if (cron_dir / "nuri-auto-improve").is_file():
        return "legacy"
    return "none"


def classify_markdown(path: Path, *, retrain: bool = False) -> tuple[str, str]:
    try:
        text = path.read_text(encoding="utf-8", errors="replace").replace("**", "")
    except OSError:
        return FAILED, "unreadable report"
    results = list(RESULT_RE.finditer(text.lstrip()))
    if len(results) != 1 or results[0].start() != 0:
        return FAILED, "expected one leading result line"
    outcome = results[0].group(1).strip().lower()
    if retrain and outcome in {"no_new_data", "no new data"}:
        return NO_NEW_DATA, "legitimate no-new-data result"
    if outcome != "ok":
        return FAILED, "failed or unrecognised result line"
    return OK, "fresh report"


def health_result(reports: Path, day: str) -> Result:
    payload_path = reports / f"{day}.json"
    markdown_path = reports / f"{day}.md"
    if payload_path.is_file():
        try:
            payload = json.loads(payload_path.read_text(encoding="utf-8", errors="replace"))
        except (OSError, ValueError):
            payload = None
        if not isinstance(payload, dict) or payload.get("date") != day:
            return Result(FAILED, f"report {day} unreadable or wrong date")
        gates = payload.get("gates", {})
        if (not isinstance(gates, dict) or not HEALTH_GATES.issubset(gates)
                or any(type(value) is not bool for value in gates.values())):
            return Result(FAILED, f"report {day} invalid gates")
        if payload.get("status") == "pass" and all(gates.values()):
            return Result(OK, f"report {day} pass")
        failed = sorted(name for name in HEALTH_GATES if gates.get(name) is False)
        suffix = f" with failed gates {', '.join(failed)}" if failed else ""
        return Result(FAILED, f"report {day} failed{suffix}")
    if markdown_path.is_file():
        try:
            first = markdown_path.read_text(encoding="utf-8", errors="replace").splitlines()[:1]
        except OSError:
            first = []
        match = HEALTH_MD_RE.match(first[0] if first else "")
        if match and match.group(1) == day:
            if match.group(2) == "PASS":
                return Result(OK, f"report {day} PASS")
            return Result(FAILED, f"report {day} FAIL")
        return Result(FAILED, f"report {day} unrecognised format")
    if payload_path.exists():
        return Result(FAILED, f"report {day} unreadable")
    return Result(MISSED, f"no report for {day}")


def legacy_fields(path: Path, day: str) -> tuple[str | None, dict[str, str]]:
    try:
        lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return None, {}
    header = None
    fields: dict[str, str] = {}
    for line in lines:
        match = LEGACY_HEADER_RE.match(line)
        if match:
            fields.clear()
            header = match.group(2).strip() if match.group(1) == day else None
            continue
        match = LEGACY_FIELD_RE.match(line)
        if match:
            fields[match.group(1)] = match.group(2).strip()
    return header, fields


def legacy_pool_result(reports: Path, day: str) -> Result:
    path = reports / f"auto-{day}.md"
    if not path.is_file():
        return Result(MISSED, f"no legacy auto report for {day}")
    header, fields = legacy_fields(path, day)
    if header is None:
        return Result(FAILED, f"report auto-{day}.md unrecognised format")
    if header.lower() != "ok":
        return Result(FAILED, f"report auto-{day}.md status not ok")
    measure = fields.get("Measure", "")
    if not measure or measure.lower().startswith("skipped"):
        return Result(MISSED, f"report auto-{day}.md measurement skipped")
    if not re.match(r"^(?:updated|measured) [1-9]\d*\b", measure, re.IGNORECASE):
        return Result(FAILED, f"report auto-{day}.md measurement failed")
    return Result(OK, f"report auto-{day}.md")


def legacy_retrain_result(reports: Path, day: str) -> Result:
    path = reports / f"auto-{day}.md"
    if not path.is_file():
        return Result(MISSED, f"no legacy auto report for {day}")
    header, fields = legacy_fields(path, day)
    if header is None:
        return Result(FAILED, f"report auto-{day}.md unrecognised format")
    if header.lower() != "ok":
        return Result(FAILED, f"report auto-{day}.md status not ok")
    promote = fields.get("Promote", "")
    if not (promote.startswith("promoted ") and promote.endswith(", gate passed")
            or promote.startswith("kept ") and ", gate rejected " in promote
            or promote.endswith(", no new candidate") or promote == "kept current version"):
        return Result(FAILED, f"report auto-{day}.md promotion incomplete or failed")
    retrain = fields.get("Retrain", "")
    if retrain.lower().startswith("skipped") and NO_NEW_RE.search(retrain):
        return Result(NO_NEW_DATA, f"report auto-{day}.md: no new labelled or Pi rows")
    if not retrain.lower().startswith("trained "):
        return Result(FAILED, f"report auto-{day}.md retraining failed")
    return Result(OK, f"report auto-{day}.md retrained")


def split_pool_result(reports: Path, day: str) -> Result:
    path = reports / "chores" / f"pool-measure-{day}.md"
    if not path.is_file():
        return Result(MISSED, f"no report chores/pool-measure-{day}.md")
    status, detail = classify_markdown(path)
    return Result(status, f"chores/pool-measure-{day}.md: {detail}")


def split_retrain_result(reports: Path, now: date) -> Result:
    best: tuple[date, Path] | None = None
    try:
        candidates = sorted((reports / "chores").glob("retrain-*.md"))
    except OSError:
        candidates = []
    for path in candidates:
        match = REPORT_DATE_RE.search(path.name)
        if not match:
            continue
        try:
            report_date = date.fromisoformat(match.group(1))
        except ValueError:
            continue
        if report_date <= now and (best is None or report_date > best[0]):
            best = (report_date, path)
    if best is None:
        return Result(MISSED, "no retrain report")
    age = (now - best[0]).days
    if age > RETRAIN_WINDOW_DAYS:
        return Result(MISSED, f"newest retrain report {best[0].isoformat()} older than {RETRAIN_WINDOW_DAYS} days")
    status, detail = classify_markdown(best[1], retrain=True)
    return Result(status, f"chores/{best[1].name}: {detail}")


def evaluate(root: Path, chores_root: Path, cron_dir: Path, now: date) -> list[tuple[str, Result]]:
    reports = root / "reports"
    token_ok = has_operator_token(root / ".env.prod")
    mode = detect_mode(cron_dir)
    mode_result = Result(OK if mode in {"legacy", "split"} else MISSING_PREREQUISITE, f"schedule {mode}")

    if not token_ok:
        health = Result(MISSING_PREREQUISITE, "NURI_OPERATOR_TOKEN missing from .env.prod")
    else:
        health = health_result(reports, now.isoformat())

    agent_missing = missing_agent_credentials(chores_root)
    missing_split = []
    if not token_ok:
        missing_split.append("NURI_OPERATOR_TOKEN in .env.prod")
    missing_split.extend(agent_missing)

    if mode == "none":
        reason = f"no chore schedule in {cron_dir}"
        pool = Result(MISSING_PREREQUISITE, reason)
        retrain = Result(MISSING_PREREQUISITE, reason)
    elif mode == "legacy":
        if not token_ok:
            reason = "NURI_OPERATOR_TOKEN missing from .env.prod"
            pool = Result(MISSING_PREREQUISITE, reason)
            retrain = Result(MISSING_PREREQUISITE, reason)
        else:
            pool = legacy_pool_result(reports, now.isoformat())
            retrain = legacy_retrain_result(reports, now.isoformat())
    else:
        # Split, or conflict (both layouts installed): nuri-chores is present, so read
        # its reports. A conflicting schedule is rejected by the failing mode result,
        # which main includes in the exit code; healthy reports stay healthy.
        if missing_split:
            reason = "missing: " + ", ".join(missing_split)
            pool = Result(MISSING_PREREQUISITE, reason)
            retrain = Result(MISSING_PREREQUISITE, reason)
        else:
            pool = split_pool_result(reports, now.isoformat())
            retrain = split_retrain_result(reports, now)

    return [("mode", mode_result), ("health", health), ("pool", pool), ("retrain", retrain)]


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Offline read-only Nuri maintenance preflight")
    parser.add_argument("--root", type=Path, default=Path("/opt/nuri-router"))
    parser.add_argument("--chores-root", type=Path, default=Path("/opt/nuri-chores"))
    parser.add_argument("--cron-dir", type=Path, default=Path("/etc/cron.d"))
    parser.add_argument(
        "--now",
        type=date.fromisoformat,
        default=datetime.now(timezone.utc).date(),
        help="UTC date, YYYY-MM-DD (default today)",
    )
    args = parser.parse_args(argv)

    results = evaluate(args.root, args.chores_root, args.cron_dir, args.now)
    for job, result in results:
        print(result.render(job))
    # The mode (schedule) result participates: a conflicting or absent schedule fails
    # the run even when every report is healthy.
    healthy = all(result.status in {OK, NO_NEW_DATA} for _, result in results)
    return 0 if healthy else 1


if __name__ == "__main__":
    sys.exit(main())
