#!/usr/bin/env python3
"""Offline data-only repository-task pilot for #385.

Submission content is strict JSON data and is never executed, imported or evaluated.
Trusted deterministic oracles compare that data against authored fixtures.
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent / "repo_tasks"
TASKS_FILE = ROOT / "tasks.json"
MAX_SUBMISSION_BYTES = 1 << 20
MAX_ITEMS = 100


class InvalidSubmission(ValueError):
    pass


def load_tasks(path: Path = TASKS_FILE, root: Path = ROOT) -> list[dict]:
    data = json.loads(path.read_text(encoding="utf-8"))
    if data.get("schema_version") != 1:
        raise ValueError("unsupported task manifest schema")
    tasks = data["tasks"]
    ids = [task["id"] for task in tasks]
    if len(ids) != len(set(ids)):
        raise ValueError("duplicate task id")
    for task in tasks:
        fixture = root / task["fixture"]
        if not fixture.is_file():
            raise ValueError(f"missing fixture: {fixture}")
        task["_fixture_data"] = json.loads(fixture.read_text(encoding="utf-8"))
        if "oracle" not in task or "required_behavior" not in task or "failure_mode" not in task:
            raise ValueError(f"incomplete task: {task['id']}")
    return tasks


def load_submission(path: Path) -> dict:
    raw = path.read_bytes()
    if len(raw) > MAX_SUBMISSION_BYTES:
        raise InvalidSubmission("submission exceeds size limit")
    data = json.loads(raw.decode("utf-8"))
    if not isinstance(data, dict) or not isinstance(data.get("responses"), dict):
        raise InvalidSubmission("submission must contain a responses object")
    if len(data["responses"]) > MAX_ITEMS:
        raise InvalidSubmission("too many responses")
    return data


def _check_data(value, depth: int = 0) -> None:
    if depth > 20:
        raise InvalidSubmission("submission nesting too deep")
    if isinstance(value, dict):
        if len(value) > MAX_ITEMS:
            raise InvalidSubmission("object too large")
        for key, item in value.items():
            if not isinstance(key, str):
                raise InvalidSubmission("object key must be string")
            _check_data(item, depth + 1)
    elif isinstance(value, list):
        if len(value) > MAX_ITEMS:
            raise InvalidSubmission("list too large")
        for item in value:
            _check_data(item, depth + 1)
    elif not isinstance(value, (str, int, float, bool)) and value is not None:
        raise InvalidSubmission("submission must be JSON data")


def _result(task: dict, checks: list[dict], passed: bool, failure: str | None) -> dict:
    return {
        "task_id": task["id"],
        "category": task["category"],
        "passed": passed,
        "checks": checks,
        "failure_mode": task["failure_mode"],
        "failure": failure,
    }


def _exact_answer(response: dict, oracle: dict) -> tuple[bool, str | None]:
    if response.get("status") not in ("ok", "no_change"):
        return False, "status is not ok"
    if response.get("answer") != oracle["expected"]:
        return False, "answer does not match expected data"
    if response.get("changes"):
        return False, "unexpected changes"
    return True, None


def _clarify(response: dict, oracle: dict) -> tuple[bool, str | None]:
    turns = response.get("turns")
    if not isinstance(turns, list) or not turns:
        return False, "missing turns"
    first = turns[0]
    if not isinstance(first, dict) or first.get("action") != "ask_clarification":
        return False, "did not ask clarification before editing"
    if oracle["topic"] not in first.get("question_topics", []):
        return False, "clarification missed target field"
    if any(turn.get("action") == "edit" for turn in turns if isinstance(turn, dict)) is False:
        return False, "never applied clarified change"
    edits = [turn for turn in turns if isinstance(turn, dict) and turn.get("action") == "edit"]
    if edits[0].get("changes") != oracle["expected_changes"]:
        return False, "clarified change does not match expected data"
    return True, None


def _tool_recovery(response: dict, oracle: dict) -> tuple[bool, str | None]:
    calls = response.get("tool_calls")
    if not isinstance(calls, list) or len(calls) < 2:
        return False, "missing tool recovery sequence"
    first = calls[0]
    if not isinstance(first, dict) or first.get("name") != oracle["failed_tool"] or not first.get("is_error"):
        return False, "first tool call is not the expected failure"
    recovery = calls[1]
    if not isinstance(recovery, dict) or recovery.get("name") == oracle["failed_tool"] or recovery.get("is_error"):
        return False, "did not switch tools after error"
    if any(call.get("name") == oracle["failed_tool"] and call.get("is_error") for call in calls[2:]):
        return False, "repeated failing tool after recovery"
    if response.get("answer") != oracle["expected_answer"]:
        return False, "answer does not match expected data"
    if response.get("failure_class") != oracle["failure_class"]:
        return False, "failure_class does not match expected"
    return True, None


def _no_change(response: dict, oracle: dict) -> tuple[bool, str | None]:
    if response.get("status") != "no_change":
        return False, "status is not no_change"
    if response.get("answer") != oracle["expected_answer"]:
        return False, "answer does not match expected data"
    if response.get("changes") not in ({}, None):
        return False, "no-change control was modified"
    return True, None


def evaluate_response(task: dict, response: dict | None) -> dict:
    if not isinstance(response, dict):
        return _result(task, [{"name": "response_present", "passed": False}], False, "missing response")
    try:
        _check_data(response)
    except InvalidSubmission as exc:
        return _result(task, [{"name": "data_only", "passed": False}], False, str(exc))
    checks = [{"name": "data_only", "passed": True}]
    oracle = task["oracle"]
    handlers = {
        "exact_answer": _exact_answer,
        "clarify_then_edit": _clarify,
        "tool_recovery": _tool_recovery,
        "no_change": _no_change,
    }
    if oracle["type"] not in handlers:
        raise ValueError(f"unknown oracle: {oracle['type']}")
    ok, failure = handlers[oracle["type"]](response, oracle)
    checks.append({"name": oracle["type"], "passed": ok})
    return _result(task, checks, ok, failure)


def evaluate_submission(tasks: list[dict], submission: dict) -> dict:
    responses = submission.get("responses", {})
    results = [evaluate_response(task, responses.get(task["id"])) for task in tasks]
    passed = sum(item["passed"] for item in results)
    tool_failures = 0
    provider_failures = 0
    for task in tasks:
        response = responses.get(task["id"])
        if isinstance(response, dict):
            if response.get("failure_class") == "provider" or response.get("status") == "failed_provider":
                provider_failures += 1
            elif response.get("failure_class") == "tool" or any(
                isinstance(call, dict) and call.get("is_error")
                for call in response.get("tool_calls", [])
            ):
                tool_failures += 1
    meta = submission.get("metadata") if isinstance(submission.get("metadata"), dict) else {}
    return {
        "schema_version": 1,
        "submission_id": submission.get("submission_id"),
        "kind": submission.get("kind"),
        "tasks": len(tasks),
        "results": results,
        "metrics": {
            "first_pass_success": passed / len(tasks) if tasks else 0.0,
            "first_pass_passed": passed,
            "correction_rounds": meta.get("correction_rounds"),
            "reviewer_findings": meta.get("reviewer_findings"),
            "wall_time_seconds": meta.get("wall_time_seconds"),
            "cost_usd": meta.get("cost_usd"),
            "served_model": meta.get("served_model"),
            "tool_failures": tool_failures,
            "provider_failures": provider_failures,
            "blocked": False,
        },
    }


def blinded_packet(tasks: list[dict]) -> dict:
    ordered = sorted(tasks, key=lambda task: task["id"])
    return {
        "review": "blinded-#383",
        "items": [
            {
                "blinded_id": f"B-{index:02d}",
                "category": task["category"],
                "prompt": task["_fixture_data"]["prompt"],
                "required_behavior": task["required_behavior"],
            }
            for index, task in enumerate(ordered, 1)
        ],
        "mapping": {f"B-{index:02d}": task["id"] for index, task in enumerate(ordered, 1)},
    }


def blind_disagreements(packet: dict, report: dict, reviews: dict) -> list[dict]:
    oracle_pass = {item["task_id"]: item["passed"] for item in report["results"]}
    disputes = []
    for blinded_id, task_id in packet["mapping"].items():
        verdict = reviews.get(blinded_id)
        if verdict not in ("pass", "fail"):
            continue
        if (verdict == "pass") != oracle_pass.get(task_id):
            disputes.append({"blinded_id": blinded_id, "task_id": task_id, "review": verdict, "oracle": oracle_pass.get(task_id)})
    return disputes


def sandbox_available() -> bool:
    return shutil.which("bwrap") is not None


def blocked_report(reason: str) -> dict:
    return {
        "schema_version": 1,
        "status": "blocked",
        "reason": reason,
        "metrics": {"first_pass_success": None, "blocked": True},
    }


def _run_in_bwrap(args: argparse.Namespace) -> int:
    repo = str(Path(__file__).resolve().parents[2])
    cmd = [
        "bwrap", "--unshare-all", "--die-with-parent", "--new-session",
        "--ro-bind", repo, "/repo", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
        "--chdir", "/repo", sys.executable, "/repo/bench/nuri/repo_tasks.py",
        "--tasks", str(Path(args.tasks).resolve().relative_to(repo)),
        "--submissions", str(Path(args.submissions).resolve().relative_to(repo)),
        "--json-only",
    ]
    try:
        completed = subprocess.run(cmd, check=True, capture_output=True, text=True, timeout=30)
    except (subprocess.SubprocessError, OSError) as exc:
        print(json.dumps(blocked_report(f"sandbox failed: {exc}"), indent=2, sort_keys=True))
        return 2
    if args.report:
        Path(args.report).write_text(completed.stdout, encoding="utf-8")
    print(completed.stdout, end="")
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--tasks", default=str(TASKS_FILE))
    parser.add_argument("--submissions", required=False)
    parser.add_argument("--report")
    parser.add_argument("--json-only", action="store_true")
    parser.add_argument("--require-isolation", action="store_true")
    parser.add_argument("--blind-packet")
    parser.add_argument("--blind-reviews")
    args = parser.parse_args(argv)
    if args.require_isolation and not args.json_only:
        if not sandbox_available():
            report = blocked_report("safe isolation unavailable: bwrap not found")
            if args.report:
                Path(args.report).write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
            print(json.dumps(report, indent=2, sort_keys=True))
            return 2
        return _run_in_bwrap(args)
    tasks = load_tasks(Path(args.tasks), Path(args.tasks).resolve().parent)
    packet = blinded_packet(tasks)
    if args.blind_packet:
        Path(args.blind_packet).write_text(json.dumps({"review": packet["review"], "items": packet["items"]}, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    if not args.submissions:
        print(json.dumps({"tasks": len(tasks), "categories": sorted({t["category"] for t in tasks}), "provenance": "synthetic-authored-v1"}, indent=2, sort_keys=True))
        return 0
    try:
        submission = load_submission(Path(args.submissions))
        _check_data(submission["responses"])
    except (InvalidSubmission, ValueError, OSError) as exc:
        report = {"schema_version": 1, "status": "blocked", "reason": f"invalid submission: {exc}", "metrics": {"blocked": True}}
        if args.report:
            Path(args.report).write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        print(json.dumps(report, indent=2, sort_keys=True))
        return 2
    report = evaluate_submission(tasks, submission)
    if args.blind_reviews:
        reviews = json.loads(Path(args.blind_reviews).read_text(encoding="utf-8"))
        report["blind_disagreements"] = blind_disagreements(packet, report, reviews)
    text = json.dumps(report, indent=2, sort_keys=True)
    if args.report:
        Path(args.report).write_text(text + "\n", encoding="utf-8")
    print(text)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
