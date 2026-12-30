#!/usr/bin/env python3
"""Join ephemeral Pi route-evidence JSONL into a nuri_auto_capture_v1 capture.

The extension (extension.mjs) emits one content-free turn row per assistant
turn. This tool validates those rows, merges them with operator-authored task
rows and writes a capture that `auto_worker_report.py` accepts.

Offline, read-only input: no network, no inference, no conversation access.
Task rows (checks/fixes/elapsed/cost) are NEVER fabricated by this tool; the
operator supplies them and the report decides outcomes from them.

Usage:
    python3 bench/nuri/pi_route_evidence/assemble_capture.py \
        --evidence <turns.jsonl> --tasks <tasks.json> --out <capture.json>
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import auto_worker_report as awr  # noqa: E402

SCHEMA = awr.SCHEMA
TASK_ROW_FIELDS = {"task_id", "requested", "submission_revision", "primary_provider", "primary_model",
                   "elapsed_ms", "cost_usd", "checks", "fixes"}
TURN_ROW_FIELDS = {"task_id", "submission_revision", "turn", "status", "decision", "model",
                   "provider", "switch_reason", "fallback_from", "input_tokens", "output_tokens"}


class AssembleError(ValueError):
    pass


def _load_json_lines(path: Path) -> list[dict[str, Any]]:
    rows: list[dict[str, Any]] = []
    for number, text in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        if not text.strip():
            continue
        try:
            row = json.loads(text)
        except json.JSONDecodeError as exc:
            raise AssembleError(f"{path.name}: line {number} is not valid JSON ({exc.msg})") from exc
        if not isinstance(row, dict):
            raise AssembleError(f"{path.name}: line {number} must be a JSON object")
        unknown = sorted(set(row) - TURN_ROW_FIELDS)
        if unknown:
            raise AssembleError(f"{path.name}: line {number} carries non-allowlisted keys "
                                f"({', '.join(unknown)}); refusing to carry them into the capture")
        rows.append(row)
    return rows


def _load_tasks(path: Path) -> list[dict[str, Any]]:
    data = json.loads(path.read_text(encoding="utf-8"))
    tasks: Any
    if isinstance(data, list):
        tasks = data
    elif isinstance(data, dict) and isinstance(data.get("tasks"), list):
        tasks = data["tasks"]
    else:
        raise AssembleError(f"{path.name}: expected a JSON list of task rows or an object with a 'tasks' list")
    for i, row in enumerate(tasks):
        if not isinstance(row, dict):
            raise AssembleError(f"{path.name}: task {i} must be an object")
        unknown = sorted(set(row) - TASK_ROW_FIELDS)
        if unknown:
            raise AssembleError(f"{path.name}: task {i} carries unexpected keys ({', '.join(unknown)})")
    return tasks


def assemble(evidence_path: Path, tasks_path: Path) -> dict[str, Any]:
    evidence = _load_json_lines(evidence_path)
    tasks = _load_tasks(tasks_path)
    capture = {"schema": SCHEMA, "tasks": tasks, "turns": evidence}
    # The report's own loader is the contract owner: it validates every row and
    # returns the normalized structure, which carries the contract fields only.
    # Writing that normalized structure (not the raw rows) is what keeps a
    # nested extra key - a prompt, a secret - out of the capture at any depth.
    normalized = awr.load_capture_from(capture)
    return {"schema": SCHEMA, **normalized}


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Join Pi route-evidence JSONL into a nuri_auto_capture_v1 capture.")
    parser.add_argument("--evidence", required=True, type=Path, help="JSONL file emitted by the Pi extension")
    parser.add_argument("--tasks", required=True, type=Path, help="Operator-authored task rows (JSON)")
    parser.add_argument("--out", required=True, type=Path, help="Destination capture JSON (must differ from inputs)")
    args = parser.parse_args(argv)

    if args.out.resolve() == args.evidence.resolve() or args.out.resolve() == args.tasks.resolve():
        print("--out must differ from --evidence and --tasks", file=sys.stderr)
        return 2
    if not args.evidence.is_file():
        print(f"evidence not found: {args.evidence}", file=sys.stderr)
        return 2
    if not args.tasks.is_file():
        print(f"tasks not found: {args.tasks}", file=sys.stderr)
        return 2

    try:
        capture = assemble(args.evidence, args.tasks)
    except (AssembleError, awr.InvalidCapture) as exc:
        print(f"assemble failed: {exc}", file=sys.stderr)
        return 1
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(json.dumps(capture, indent=2) + "\n", encoding="utf-8")
    print(f"wrote {args.out}: {len(capture['tasks'])} task row(s), {len(capture['turns'])} turn row(s)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
