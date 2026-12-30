#!/usr/bin/env python3
"""Offline attribution of Auto worker tasks to verified serving routes (#405).

Standard library only. Reads one operator capture JSON and writes a report.
It never calls the network, runs inference, changes scores or routing.

Input schema (``nuri_auto_capture_v1``), synthetic example in
``auto_worker_capture_example.json``:

- ``tasks[]``: ``task_id`` (opaque local ID), ``requested`` (the alias the
  worker asked for, usually ``auto``), ``submission_revision``,
  ``checks`` (``{revision, suite, result}``), ``fixes`` (``{revision,
  by: fresh_worker|reviewer}``), ``elapsed_ms``, ``cost_usd`` or null,
  ``input_tokens``/``output_tokens`` or null.
- ``turns[]``: ``task_id``, ``turn`` (int), and the router response headers
  captured for that turn: ``decision`` (``x-router-decision``),
  ``model`` (``x-router-model``), ``provider`` (``x-router-provider``),
  ``switch_reason`` (``x-router-switch-reason``), ``fallback_from``
  (``x-router-fallback-from``), plus optional ``status`` and tokens.

Rules that come from the router's own contract (docs/ENDPOINTS.md):

- ``x-router-model`` is the model that served the turn. ``x-router-decision``
  is the original pick. ``switch_reason=fallback`` or a ``fallback_from``
  value means a different model served in place of that pick.
- A requested alias is never a serving model. A turn whose ``model`` is
  missing or equals the requested alias is unknown attribution; a bare HTTP
  200 is not evidence of who wrote the turn.
- Nothing here ranks models. Mixed-model tasks are reported apart from
  single-model ones and never compared per model.

Replay: a task is keyed by (task_id, submission_revision). Feeding the same
capture twice counts it once.

Run: python3 bench/nuri/auto_worker_report.py --capture <file> [--json] [--md-out <path>]
"""

from __future__ import annotations

import argparse
import json
import sys
from collections import Counter
from pathlib import Path
from typing import Any, Mapping, Sequence

SCHEMA = "nuri_auto_capture_v1"
REPORT_SCHEMA = "nuri_auto_worker_report_v1"
AUTO_ALIASES = {"auto", "router", "nuri-auto", "weave-auto"}
MAX_ITEMS = 100_000


class InvalidCapture(ValueError):
    pass


def _nonempty(value: Any) -> bool:
    return isinstance(value, str) and value.strip() != ""


def _opt_number(value: Any, label: str, where: str) -> float | int | None:
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, (int, float)) or value < 0:
        raise InvalidCapture(f"{where}: {label} must be null or a number >= 0")
    return value


def load_capture(path: Path) -> dict[str, list[dict[str, Any]]]:
    """Parse and validate the capture. Returns {"tasks": [...], "turns": [...]}."""
    data = json.loads(path.read_text(encoding="utf-8"))
    try:
        return load_capture_from(data)
    except InvalidCapture as exc:
        raise InvalidCapture(f"{path.name}: {exc}") from exc


def load_capture_from(data: Any) -> dict[str, list[dict[str, Any]]]:
    """Validate an already parsed capture object."""
    if not isinstance(data, dict) or data.get("schema") != SCHEMA:
        raise InvalidCapture(f"capture schema must be {SCHEMA!r}")
    errors: list[str] = []
    tasks: list[dict[str, Any]] = []
    seen: set[tuple[str, str]] = set()
    for i, task in enumerate(data.get("tasks") or []):
        where = f"tasks[{i}]"
        if not isinstance(task, dict) or not _nonempty(task.get("task_id")) or not _nonempty(task.get("requested")):
            errors.append(f"{where}: task_id and requested are required")
            continue
        if not _nonempty(task.get("submission_revision")):
            errors.append(f"{where}: submission_revision is required")
            continue
        key = (task["task_id"], task["submission_revision"])
        if key in seen:
            continue  # replay of the same task revision: counted once
        seen.add(key)
        try:
            _opt_number(task.get("elapsed_ms"), "elapsed_ms", where)
            _opt_number(task.get("cost_usd"), "cost_usd", where)
            _opt_number(task.get("input_tokens"), "input_tokens", where)
            _opt_number(task.get("output_tokens"), "output_tokens", where)
        except InvalidCapture as exc:
            errors.append(str(exc))
            continue
        checks = task.get("checks") or []
        fixes = task.get("fixes") or []
        if not isinstance(checks, list) or not isinstance(fixes, list):
            errors.append(f"{where}: checks and fixes must be lists")
            continue
        bad_fix = [f for f in fixes if not isinstance(f, dict) or f.get("by") not in ("fresh_worker", "reviewer")]
        if bad_fix:
            errors.append(f"{where}: every fix needs by=fresh_worker|reviewer")
            continue
        tasks.append(task)
    if len(tasks) > MAX_ITEMS:
        errors.append(f"more than {MAX_ITEMS} tasks")
    turns: list[dict[str, Any]] = []
    task_keys = seen
    for i, turn in enumerate(data.get("turns") or []):
        where = f"turns[{i}]"
        if not isinstance(turn, dict) or not _nonempty(turn.get("task_id")):
            errors.append(f"{where}: task_id is required")
            continue
        if turn["task_id"] not in {k[0] for k in task_keys}:
            errors.append(f"{where}: turn references an unknown task")
            continue
        if isinstance(turn.get("turn"), bool) or not isinstance(turn.get("turn"), int):
            errors.append(f"{where}: turn must be an integer")
            continue
        try:
            _opt_number(turn.get("input_tokens"), "input_tokens", where)
            _opt_number(turn.get("output_tokens"), "output_tokens", where)
        except InvalidCapture as exc:
            errors.append(str(exc))
            continue
        turns.append(turn)
    if len(turns) > MAX_ITEMS:
        errors.append(f"more than {MAX_ITEMS} turns")
    if errors:
        raise InvalidCapture("; ".join(errors[:20]) + (f" (+{len(errors) - 20} more)" if len(errors) > 20 else ""))
    return {"tasks": tasks, "turns": turns}


def classify_turn(turn: Mapping[str, Any], requested: str) -> dict[str, Any]:
    """Attribution facts for one turn. Only x-router-model counts as served."""
    model = turn.get("model")
    provider = turn.get("provider")
    alias = requested.strip().lower()
    model_is_alias = isinstance(model, str) and model.strip().lower() in AUTO_ALIASES
    if not _nonempty(model) or model == requested or model_is_alias:
        return {"served": None, "state": "unknown"}
    fallback = turn.get("switch_reason") == "fallback" or _nonempty(turn.get("fallback_from"))
    state = "fallback" if fallback else "served"
    return {"served": {"model": model, "provider": provider or None}, "state": state}


def _outcome(task: Mapping[str, Any], checks: Sequence[Mapping[str, Any]], fixes: Sequence[Mapping[str, Any]]) -> str:
    """Separate wrong results from CI/tool failures and from no evidence."""
    kinds = {c.get("kind") for c in checks if isinstance(c, dict)}
    if kinds & {"ci_infrastructure", "tool_failure"}:
        return "ci_or_tool_failure"
    if any(c.get("result") == "fail" and c.get("kind") in (None, "test") for c in checks if isinstance(c, dict)):
        if any(f.get("by") == "reviewer" for f in fixes if isinstance(f, dict)):
            return "corrected_by_reviewer"
        if fixes:
            return "corrected_by_fresh_worker"
        return "incorrect"
    if checks and all(c.get("result") == "pass" for c in checks if isinstance(c, dict)):
        return "passed_uncorrected"
    return "unknown"


def attribute_task(task: Mapping[str, Any], turns: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    requested = task["requested"]
    ordered = sorted(turns, key=lambda t: (t["turn"], str(t.get("submission_revision") or "")))
    facts = [classify_turn(t, requested) for t in ordered]
    first = facts[0] if facts else {"served": None, "state": "unknown"}
    initial = ordered[0].get("decision") if ordered else None
    served_pairs = sorted({(f["served"]["provider"], f["served"]["model"]) for f in facts if f["served"]})
    if all(f["state"] == "unknown" for f in facts):
        attribution = "unknown"
    elif any(f["state"] == "fallback" for f in facts):
        attribution = "fallback"
    elif len(served_pairs) > 1:
        attribution = "switched_models"
    else:
        attribution = "single_model"
    fixes = task.get("fixes") or []
    outcome = _outcome(task, task.get("checks") or [], fixes)
    final_rev_checks = [c for c in task.get("checks") or [] if c.get("revision") == task["submission_revision"]]
    independent = sorted({c.get("suite") for c in final_rev_checks
                          if _nonempty(c.get("suite")) and c["suite"] != "local"})
    if outcome == "passed_uncorrected" and not independent:
        outcome = "unknown"  # local-only pass is not an independent check
    return {
        "task_id": task["task_id"],
        "submission_revision": task["submission_revision"],
        "requested": requested,
        "initial_selection": initial,
        "verified_serving": [{"provider": p, "model": m} for p, m in served_pairs],
        "attribution": attribution,
        "outcome": outcome,
        "checks_at_submission": independent,
        "fix_rounds": {"fresh_worker": sum(1 for f in fixes if f.get("by") == "fresh_worker"),
                       "reviewer": sum(1 for f in fixes if f.get("by") == "reviewer")},
        "turns": len(ordered),
        "elapsed_ms": task.get("elapsed_ms"),
        "cost_usd": task.get("cost_usd"),
        "tokens": {"input": _sum_tokens(ordered, "input_tokens"), "output": _sum_tokens(ordered, "output_tokens")},
        "initial_turn_state": first["state"],
    }


def _sum_tokens(turns: Sequence[Mapping[str, Any]], key: str) -> int | None:
    values = [t.get(key) for t in turns]
    return sum(values) if values and all(isinstance(v, int) for v in values) else None


def build_report(capture: Mapping[str, Any]) -> dict[str, Any]:
    by_task: dict[str, list[dict[str, Any]]] = {}
    for turn in capture["turns"]:
        by_task.setdefault(turn["task_id"], []).append(turn)
    rows = [attribute_task(t, by_task.get(t["task_id"], [])) for t in capture["tasks"]]
    single = [r for r in rows if r["attribution"] == "single_model"]
    mixed = [r for r in rows if r["attribution"] in ("switched_models", "fallback")]
    unknown = [r for r in rows if r["attribution"] == "unknown"]
    return {
        "schema": REPORT_SCHEMA,
        "tasks": len(rows),
        "by_attribution": dict(Counter(r["attribution"] for r in rows)),
        "single_model": {"tasks": len(single), "outcomes": dict(Counter(r["outcome"] for r in single))},
        "mixed_model": {"tasks": len(mixed), "outcomes": dict(Counter(r["outcome"] for r in mixed))},
        "unknown_attribution": {"tasks": len(unknown), "outcomes": dict(Counter(r["outcome"] for r in unknown))},
        "cost_known_tasks": sum(1 for r in rows if r["cost_usd"] is not None),
        "cost_usd_known_sum": round(sum(r["cost_usd"] for r in rows if r["cost_usd"] is not None), 6) or None,
        "ranking": None,
        "note": "No ranking: verified serving is self-reported response headers, not provider attestation.",
        "rows": rows,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    out = ["# Auto worker outcome report (#405)", "",
           f"Tasks: {report['tasks']}. Attribution: {json.dumps(report['by_attribution'], sort_keys=True)}.", "",
           "| Group | Tasks | Outcomes |", "|---|---:|---|"]
    for key, label in (("single_model", "Single verified model"), ("mixed_model", "Switched or fallback"),
                       ("unknown_attribution", "Unknown")):
        out.append(f"| {label} | {report[key]['tasks']} | {json.dumps(report[key]['outcomes'], sort_keys=True)} |")
    out += ["", "| Task | Requested | Initial | Verified serving | Attribution | Outcome | Fixes (worker/reviewer) | Cost USD |",
            "|---|---|---|---|---|---|---:|---:|"]
    for r in report["rows"]:
        served = ", ".join(f"{s['provider']}/{s['model']}" for s in r["verified_serving"]) or "unknown"
        cost = "unknown" if r["cost_usd"] is None else f"{r['cost_usd']:.4f}"
        out.append(f"| {r['task_id']} | {r['requested']} | {r['initial_selection'] or 'unknown'} | {served} | "
                   f"{r['attribution']} | {r['outcome']} | {r['fix_rounds']['fresh_worker']}/{r['fix_rounds']['reviewer']} | {cost} |")
    out += ["", report["note"], ""]
    return "\n".join(out)


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--capture", type=Path, required=True)
    parser.add_argument("--json", action="store_true", help="write the full report as JSON to stdout")
    parser.add_argument("--md-out", type=Path, help="also write the markdown report here")
    args = parser.parse_args(argv)
    try:
        report = build_report(load_capture(args.capture))
    except InvalidCapture as exc:
        print(f"invalid capture: {exc}", file=sys.stderr)
        return 1
    if args.json:
        json.dump(report, sys.stdout, indent=2, sort_keys=True)
        sys.stdout.write("\n")
    else:
        print(render_markdown(report))
    if args.md_out:
        args.md_out.write_text(render_markdown(report), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
