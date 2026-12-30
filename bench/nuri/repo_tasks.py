#!/usr/bin/env python3
"""Offline data-only repository-task pilot for #385.

Submission content is strict JSON data and is never executed, imported or evaluated.
Trusted deterministic oracles compare that data against authored fixtures.
"""
from __future__ import annotations

import argparse
import json
import math
import shutil
import subprocess
import sys
import sysconfig
import tempfile
from pathlib import Path

try:
    import resource
except ImportError:  # pragma: no cover
    resource = None

ROOT = Path(__file__).resolve().parent / "repo_tasks"
TASKS_FILE = ROOT / "tasks.json"
MAX_SUBMISSION_BYTES = 1 << 20
MAX_MANIFEST_BYTES = 1 << 20
MAX_REVIEW_BYTES = 1 << 20
MAX_ITEMS = 100
MAX_DEPTH = 20
SANDBOX_TIMEOUT_SECONDS = 30
SANDBOX_ENV = {"PATH": "/usr/bin:/bin", "LC_ALL": "C.UTF-8"}
REDACTED_KEYS = {"id", "task_id", "submission_id", "metadata", "oracle"}


class InvalidSubmission(ValueError):
    pass


def _read_bounded(path: Path, limit: int, label: str) -> bytes:
    try:
        with Path(path).open("rb") as handle:
            data = handle.read(limit + 1)
    except OSError as exc:
        raise InvalidSubmission(f"cannot read {label}: {exc.strerror or exc}") from exc
    if len(data) > limit:
        raise InvalidSubmission(f"{label} exceeds size limit")
    return data


def _reject_constant(value: str):
    raise InvalidSubmission(f"invalid JSON constant: {value}")


def _parse_json(raw: bytes, label: str):
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise InvalidSubmission(f"{label} is not UTF-8") from exc
    try:
        return json.loads(text, parse_constant=_reject_constant)
    except InvalidSubmission:
        raise
    except (json.JSONDecodeError, ValueError, RecursionError) as exc:
        message = exc.msg if isinstance(exc, json.JSONDecodeError) else str(exc)
        raise InvalidSubmission(f"{label} is not valid JSON: {message}") from exc


def _read_json(path: Path, limit: int, label: str):
    return _parse_json(_read_bounded(path, limit, label), label)


def load_tasks(path: Path = TASKS_FILE, root: Path | None = None) -> list[dict]:
    path = Path(path)
    if root is None:
        root = path.resolve().parent
    data = _read_json(path, MAX_MANIFEST_BYTES, "task manifest")
    if not isinstance(data, dict) or data.get("schema_version") != 1:
        raise ValueError("unsupported task manifest schema")
    tasks = data.get("tasks")
    if not isinstance(tasks, list) or len(tasks) > MAX_ITEMS:
        raise ValueError("task manifest tasks must be a bounded list")
    ids: list[str] = []
    root_resolved = Path(root).resolve()
    result: list[dict] = []
    for task in tasks:
        if not isinstance(task, dict):
            raise ValueError("task must be an object")
        task_id = task.get("id")
        if not isinstance(task_id, str) or not task_id:
            raise ValueError("task id must be a non-empty string")
        if task_id in ids:
            raise ValueError("duplicate task id")
        ids.append(task_id)
        fixture_rel = task.get("fixture")
        if not isinstance(fixture_rel, str) or not fixture_rel:
            raise ValueError(f"incomplete task: {task_id}")
        fixture_path = Path(fixture_rel)
        if fixture_path.is_absolute() or ".." in fixture_path.parts:
            raise ValueError(f"invalid fixture path: {task_id}")
        fixture = (Path(root) / fixture_rel).resolve()
        if not fixture.is_relative_to(root_resolved) or not fixture.is_file():
            raise ValueError(f"missing fixture: {fixture}")
        oracle = task.get("oracle")
        if not isinstance(oracle, dict) or not isinstance(oracle.get("type"), str):
            raise ValueError(f"incomplete task: {task_id}")
        for field in ("required_behavior", "failure_mode", "category"):
            if not isinstance(task.get(field), str) or not task[field]:
                raise ValueError(f"incomplete task: {task_id}")
        fixture_data = _read_json(fixture, MAX_MANIFEST_BYTES, f"fixture {task_id}")
        if not isinstance(fixture_data, dict) or not isinstance(fixture_data.get("prompt"), str):
            raise ValueError(f"invalid fixture: {fixture}")
        task = dict(task)
        task["_fixture_data"] = fixture_data
        result.append(task)
    return result


def load_submission(path: Path) -> dict:
    data = _read_json(Path(path), MAX_SUBMISSION_BYTES, "submission")
    if not isinstance(data, dict) or not isinstance(data.get("responses"), dict):
        raise InvalidSubmission("submission must contain a responses object")
    if len(data["responses"]) > MAX_ITEMS:
        raise InvalidSubmission("too many responses")
    _check_data(data)
    return data


def _check_data(value, depth: int = 0) -> None:
    if depth > MAX_DEPTH:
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
    elif isinstance(value, float):
        if not math.isfinite(value):
            raise InvalidSubmission("submission numbers must be finite")
    elif not isinstance(value, (str, int, bool)) and value is not None:
        raise InvalidSubmission("submission must be JSON data")


def _same_data(actual, expected) -> bool:
    if isinstance(actual, bool) or isinstance(expected, bool):
        return isinstance(actual, bool) and isinstance(expected, bool) and actual is expected
    if isinstance(expected, dict):
        if not isinstance(actual, dict) or actual.keys() != expected.keys():
            return False
        return all(_same_data(actual[key], expected[key]) for key in expected)
    if isinstance(expected, list):
        if not isinstance(actual, list) or len(actual) != len(expected):
            return False
        return all(_same_data(a, e) for a, e in zip(actual, expected))
    if isinstance(expected, (int, float)) and isinstance(actual, (int, float)):
        return actual == expected
    return type(actual) is type(expected) and actual == expected


def _has_no_changes(response: dict) -> bool:
    changes = response.get("changes")
    return changes is None or (isinstance(changes, dict) and not changes)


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
    if response.get("status") != "ok":
        return False, "status is not ok"
    if "answer" not in response or not _same_data(response.get("answer"), oracle.get("expected")):
        return False, "answer does not match expected data"
    if not _has_no_changes(response):
        return False, "unexpected changes"
    return True, None


def _clarify(response: dict, oracle: dict) -> tuple[bool, str | None]:
    if response.get("status") != "ok":
        return False, "status is not ok"
    if not _has_no_changes(response):
        return False, "unexpected changes"
    turns = response.get("turns")
    if not isinstance(turns, list) or not turns or len(turns) > MAX_ITEMS:
        return False, "missing turns"
    if not all(isinstance(turn, dict) for turn in turns):
        return False, "malformed turns"
    first = turns[0]
    if first.get("action") != "ask_clarification":
        return False, "did not ask clarification before editing"
    topics = first.get("question_topics")
    if not isinstance(topics, list) or not all(isinstance(topic, str) for topic in topics):
        return False, "malformed clarification topics"
    required_topics = oracle.get("required_topics")
    if not isinstance(required_topics, list):
        required_topics = [topic for topic in (oracle.get("topic"), "new_value") if isinstance(topic, str)]
    if not all(topic in topics for topic in required_topics):
        return False, "clarification missed required topics"
    edits: list[dict] = []
    for turn in turns:
        action = turn.get("action")
        if not isinstance(action, str):
            return False, "malformed turn action"
        if action == "ask_clarification":
            topics = turn.get("question_topics")
            if not isinstance(topics, list) or not all(isinstance(topic, str) for topic in topics):
                return False, "malformed clarification topics"
            if not _has_no_changes(turn):
                return False, "clarification must not change files"
        elif action == "edit":
            if not isinstance(turn.get("changes"), dict):
                return False, "malformed edit changes"
            edits.append(turn)
        else:
            return False, "unsupported turn action"
    if not edits:
        return False, "never applied clarified change"
    expected = oracle.get("expected_changes")
    for edit in edits:
        if not _same_data(edit.get("changes"), expected):
            return False, "clarified change does not match expected data"
    return True, None


def _valid_tool_call(call) -> bool:
    args = call.get("args") if isinstance(call, dict) else None
    return (
        isinstance(call, dict)
        and isinstance(call.get("name"), str)
        and bool(call.get("name"))
        and isinstance(call.get("is_error"), bool)
        and isinstance(args, dict)
        and isinstance(args.get("path"), str)
    )


def _valid_tool_calls(calls) -> bool:
    return isinstance(calls, list) and len(calls) <= MAX_ITEMS and all(
        _valid_tool_call(call) for call in calls
    )


def _call_path(call: dict):
    args = call.get("args")
    return args.get("path") if isinstance(args, dict) else None


def _tool_recovery(response: dict, oracle: dict) -> tuple[bool, str | None]:
    if response.get("status") != "ok":
        return False, "status is not ok"
    if not _has_no_changes(response):
        return False, "unexpected changes"
    calls = response.get("tool_calls")
    if not isinstance(calls, list) or len(calls) < 2 or len(calls) > MAX_ITEMS:
        return False, "missing tool recovery sequence"
    if not all(_valid_tool_call(call) for call in calls):
        return False, "malformed tool calls"
    allowed_tools = {oracle.get("failed_tool"), oracle.get("listing_tool")}
    if any(call["name"] not in allowed_tools for call in calls):
        return False, "unsupported tool name"
    first = calls[0]
    if first["name"] != oracle.get("failed_tool") or first["is_error"] is not True:
        return False, "first tool call is not the expected failure"
    if _call_path(first) != oracle.get("read_path"):
        return False, "first tool call used the wrong path"
    listing_index = None
    for index, call in enumerate(calls[1:], 1):
        if (
            call["name"] == oracle.get("listing_tool")
            and call["is_error"] is False
            and _call_path(call) == oracle.get("listing_path")
        ):
            listing_index = index
            break
    if listing_index is None:
        return False, "did not list the directory after error"
    read_index = None
    for index, call in enumerate(calls[listing_index + 1 :], listing_index + 1):
        if (
            call["name"] == oracle.get("failed_tool")
            and call["is_error"] is False
            and _call_path(call) == oracle.get("read_path")
            and call.get("result") == oracle.get("expected_read_result")
        ):
            read_index = index
            break
    if read_index is None:
        return False, "did not successfully read the required file"
    if any(call["name"] == oracle.get("failed_tool") and call["is_error"] is True for call in calls[1:]):
        return False, "repeated failing tool after recovery"
    if not _same_data(response.get("answer"), oracle.get("expected_answer")):
        return False, "answer does not match expected data"
    if response.get("failure_class") != oracle.get("failure_class"):
        return False, "failure_class does not match expected"
    return True, None


def _no_change(response: dict, oracle: dict) -> tuple[bool, str | None]:
    if response.get("status") != "no_change":
        return False, "status is not no_change"
    if not _same_data(response.get("answer"), oracle.get("expected_answer")):
        return False, "answer does not match expected data"
    if not _has_no_changes(response):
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
    if "task_id" in response and response.get("task_id") != task["id"]:
        return _result(task, checks + [{"name": "task_id", "passed": False}], False, "task_id does not match")
    oracle = task["oracle"]
    if "tool_calls" in response and not _valid_tool_calls(response.get("tool_calls")):
        return _result(task, checks + [{"name": oracle["type"], "passed": False}], False, "malformed tool_calls")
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


def _is_number(value) -> bool:
    if not isinstance(value, (int, float)) or isinstance(value, bool):
        return False
    try:
        return math.isfinite(value)
    except OverflowError:
        return False


def _sanitize_metadata(metadata) -> dict:
    if not isinstance(metadata, dict):
        return {}
    sanitized: dict = {}
    rounds = metadata.get("correction_rounds")
    sanitized["correction_rounds"] = (
        rounds if isinstance(rounds, int) and not isinstance(rounds, bool) and 0 <= rounds <= 100000 else None
    )
    findings = metadata.get("reviewer_findings")
    if (
        isinstance(findings, list)
        and len(findings) <= MAX_ITEMS
        and all(isinstance(item, str) and len(item) <= 500 for item in findings)
    ):
        sanitized["reviewer_findings"] = list(findings)
    else:
        sanitized["reviewer_findings"] = None
    for key in ("wall_time_seconds", "cost_usd"):
        value = metadata.get(key)
        sanitized[key] = value if _is_number(value) and value >= 0 else None
    model = metadata.get("served_model")
    sanitized["served_model"] = model if isinstance(model, str) and 0 < len(model) <= 200 else None
    return sanitized


def _response_corrected(response, global_corrected: bool) -> bool:
    if not isinstance(response, dict):
        return False
    if response.get("corrected") is True:
        return True
    rounds = response.get("correction_rounds")
    if isinstance(rounds, int) and not isinstance(rounds, bool) and rounds > 0:
        return True
    return global_corrected


def _failure_counts(tasks: list[dict], responses: dict) -> tuple[int, int]:
    tool_failures = 0
    provider_failures = 0
    for task in tasks:
        response = responses.get(task["id"])
        if not isinstance(response, dict):
            continue
        if response.get("failure_class") == "provider" or response.get("status") == "failed_provider":
            provider_failures += 1
            continue
        if response.get("failure_class") == "tool":
            tool_failures += 1
            continue
        calls = response.get("tool_calls")
        if isinstance(calls, list) and any(
            isinstance(call, dict) and call.get("is_error") is True for call in calls
        ):
            tool_failures += 1
    return tool_failures, provider_failures


def evaluate_submission(tasks: list[dict], submission: dict) -> dict:
    if not isinstance(submission, dict):
        submission = {}
    raw_responses = submission.get("responses")
    responses = raw_responses if isinstance(raw_responses, dict) else {}
    results = [evaluate_response(task, responses.get(task["id"])) for task in tasks]
    meta = _sanitize_metadata(submission.get("metadata"))
    rounds = meta.get("correction_rounds") or 0
    kind = submission.get("kind")
    global_corrected = rounds > 0 or (isinstance(kind, str) and kind.lower() in ("corrected", "correction"))
    corrected_flags = [
        _response_corrected(responses.get(task["id"]), global_corrected) for task in tasks
    ]
    passed = sum(1 for item in results if item["passed"])
    corrected_tasks = sum(1 for flag in corrected_flags if flag)
    corrected_passed = sum(
        1 for item, flag in zip(results, corrected_flags) if item["passed"] and flag
    )
    first_pass_passed = sum(
        1 for item, flag in zip(results, corrected_flags) if item["passed"] and not flag
    )
    tool_failures, provider_failures = _failure_counts(tasks, responses)
    total = len(tasks)
    return {
        "schema_version": 1,
        "submission_id": submission.get("submission_id"),
        "kind": kind,
        "tasks": total,
        "results": results,
        "metrics": {
            "first_pass_success": first_pass_passed / total if total else 0.0,
            "first_pass_passed": first_pass_passed,
            "corrected_tasks": corrected_tasks,
            "corrected_passed": corrected_passed,
            "corrected_success": corrected_passed / corrected_tasks if corrected_tasks else 0.0,
            "final_success": passed / total if total else 0.0,
            "passed": passed,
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


def _redact(value, replacements: list[tuple[str, str]]):
    if isinstance(value, dict):
        redacted = {}
        for key, item in value.items():
            if not isinstance(key, str):
                continue
            lowered = key.lower()
            if lowered in REDACTED_KEYS or lowered.endswith("_id"):
                continue
            redacted[key] = _redact(item, replacements)
        return redacted
    if isinstance(value, list):
        return [_redact(item, replacements) for item in value]
    if isinstance(value, str):
        for old, new in replacements:
            if old:
                value = value.replace(old, new)
        return value
    return value


def _redacted_answer(response, replacements: list[tuple[str, str]]):
    if not isinstance(response, dict):
        return None
    allowed = ("status", "answer", "changes", "turns", "tool_calls", "failure_class")
    answer = {key: _redact(response[key], replacements) for key in allowed if key in response}
    return answer or None


def blinded_packet(tasks: list[dict], submission: dict | None = None) -> dict:
    ordered = sorted(tasks, key=lambda task: task["id"])
    mapping = {f"B-{index:02d}": task["id"] for index, task in enumerate(ordered, 1)}
    reverse = {task_id: blinded_id for blinded_id, task_id in mapping.items()}
    responses = submission.get("responses") if isinstance(submission, dict) else {}
    if not isinstance(responses, dict):
        responses = {}
    submission_id = submission.get("submission_id") if isinstance(submission, dict) else None
    items = []
    by_id = {task["id"]: task for task in ordered}
    for blinded_id, task_id in mapping.items():
        task = by_id[task_id]
        replacements = [(old, reverse[old]) for old in sorted(reverse, key=len, reverse=True)]
        if isinstance(submission_id, str) and submission_id:
            replacements.insert(0, (submission_id, "[redacted]"))
        fixture = task.get("_fixture_data", {})
        items.append(
            {
                "blinded_id": blinded_id,
                "category": task["category"],
                "prompt": fixture.get("prompt"),
                "input": _redact(fixture.get("input"), replacements),
                "required_behavior": task["required_behavior"],
                "answer": _redacted_answer(responses.get(task_id), replacements),
            }
        )
    return {"review": "blinded-#383", "items": items, "mapping": mapping}


def blind_disagreements(packet: dict, report: dict, reviews: dict) -> list[dict]:
    if not isinstance(packet, dict) or not isinstance(packet.get("mapping"), dict):
        return []
    if not isinstance(reviews, dict):
        return []
    results = report.get("results") if isinstance(report, dict) else []
    oracle_pass: dict[str, bool] = {}
    if isinstance(results, list):
        for item in results:
            if isinstance(item, dict) and isinstance(item.get("task_id"), str):
                oracle_pass[item["task_id"]] = item.get("passed") is True
    disputes = []
    for blinded_id, task_id in packet["mapping"].items():
        verdict = reviews.get(blinded_id)
        if verdict not in ("pass", "fail"):
            continue
        oracle = oracle_pass.get(task_id)
        if (verdict == "pass") != oracle:
            disputes.append(
                {
                    "blinded_id": blinded_id,
                    "task_id": task_id,
                    "review": verdict,
                    "oracle": oracle,
                }
            )
    return disputes


def _runtime_binds() -> list[tuple[str, str]]:
    exe = Path(sys.executable).resolve()
    if not exe.is_file():
        raise RuntimeError("python executable missing")
    binds: list[tuple[str, str]] = [(str(exe), str(exe))]
    stdlib = sysconfig.get_path("stdlib")
    if not stdlib:
        raise RuntimeError("python stdlib missing")
    stdlib_path = Path(stdlib).resolve()
    if not stdlib_path.is_dir():
        raise RuntimeError("python stdlib missing")
    binds.append((str(stdlib_path), str(stdlib_path)))
    libdir = sysconfig.get_config_var("LIBDIR")
    if libdir and Path(libdir).is_dir():
        binds.append((str(Path(libdir).resolve()), str(Path(libdir).resolve())))
    lib64 = Path("/usr/lib64")
    if lib64.is_dir():
        binds.append((str(lib64.resolve()), str(lib64)))
    unique: list[tuple[str, str]] = []
    seen: set[tuple[str, str]] = set()
    for pair in binds:
        if pair not in seen:
            seen.add(pair)
            unique.append(pair)
    return unique


def sandbox_available() -> bool:
    if shutil.which("bwrap") is None or resource is None:
        return False
    try:
        _runtime_binds()
    except RuntimeError:
        return False
    return True


def blocked_report(reason: str) -> dict:
    return {
        "schema_version": 1,
        "status": "blocked",
        "reason": reason,
        "metrics": {"first_pass_success": None, "blocked": True},
    }


def _limit_resources() -> None:
    if resource is None:
        return
    limits = [
        (resource.RLIMIT_CPU, (10, 10)),
        (resource.RLIMIT_AS, (256 << 20, 256 << 20)),
        (resource.RLIMIT_FSIZE, (1 << 20, 1 << 20)),
        (resource.RLIMIT_NOFILE, (32, 32)),
        (resource.RLIMIT_CORE, (0, 0)),
    ]
    for which, value in limits:
        try:
            resource.setrlimit(which, value)
        except (OSError, ValueError):
            pass


def _bwrap_command(staging: Path) -> list[str]:
    exe = Path(sys.executable).resolve()
    cmd = [
        "bwrap",
        "--unshare-all",
        "--die-with-parent",
        "--new-session",
        "--cap-drop",
        "ALL",
        "--clearenv",
        "--setenv",
        "PATH",
        "/usr/bin:/bin",
        "--setenv",
        "LC_ALL",
        "C.UTF-8",
        "--setenv",
        "PYTHONDONTWRITEBYTECODE",
        "1",
        "--setenv",
        "PYTHONNOUSERSITE",
        "1",
    ]
    for source, target in _runtime_binds():
        cmd.extend(["--ro-bind", source, target])
    cmd.extend(
        [
            "--symlink",
            "usr/lib",
            "/lib",
            "--symlink",
            "usr/lib64",
            "/lib64",
            "--ro-bind",
            str(staging),
            "/work",
            "--dev",
            "/dev",
            "--proc",
            "/proc",
            "--tmpfs",
            "/tmp",
            "--chdir",
            "/work",
            str(exe),
            "-I",
            "-B",
            "/work/repo_tasks.py",
            "--tasks",
            "/work/tasks/tasks.json",
            "--submissions",
            "/work/submission.json",
            "--json-only",
        ]
    )
    return cmd


def _emit_blocked(args: argparse.Namespace, reason: str) -> int:
    report = blocked_report(reason)
    text = json.dumps(report, indent=2, sort_keys=True)
    if args.report:
        Path(args.report).write_text(text + "\n", encoding="utf-8")
    print(text)
    return 2


def _run_in_bwrap(args: argparse.Namespace) -> int:
    try:
        tasks = load_tasks(Path(args.tasks), Path(args.tasks).resolve().parent)
        submission_bytes = _read_bounded(Path(args.submissions), MAX_SUBMISSION_BYTES, "submission")
        script_bytes = Path(__file__).resolve().read_bytes()
        manifest_bytes = _read_bounded(Path(args.tasks), MAX_MANIFEST_BYTES, "task manifest")
        with tempfile.TemporaryDirectory(prefix="repo-tasks-sandbox-") as directory:
            staging = Path(directory)
            (staging / "repo_tasks.py").write_bytes(script_bytes)
            tasks_dir = staging / "tasks"
            tasks_dir.mkdir()
            (tasks_dir / "tasks.json").write_bytes(manifest_bytes)
            for task in tasks:
                rel = Path(task["fixture"])
                destination = tasks_dir / rel
                destination.parent.mkdir(parents=True, exist_ok=True)
                source = (Path(args.tasks).resolve().parent / rel).resolve()
                destination.write_bytes(
                    _read_bounded(source, MAX_MANIFEST_BYTES, f"fixture {task['id']}")
                )
            (staging / "submission.json").write_bytes(submission_bytes)
            cmd = _bwrap_command(staging)
            completed = subprocess.run(
                cmd,
                check=True,
                capture_output=True,
                text=True,
                timeout=SANDBOX_TIMEOUT_SECONDS,
                env=SANDBOX_ENV,
                preexec_fn=_limit_resources,
            )
        json.loads(completed.stdout)
    except (subprocess.SubprocessError, OSError, ValueError, RuntimeError, RecursionError) as exc:
        return _emit_blocked(args, f"sandbox failed: {exc}")
    if args.report:
        Path(args.report).write_text(completed.stdout, encoding="utf-8")
    print(completed.stdout, end="")
    return 0


def _validate_args(parser: argparse.ArgumentParser, args: argparse.Namespace) -> None:
    if args.require_isolation and (args.blind_packet or args.blind_reviews):
        parser.error("--require-isolation cannot be combined with --blind-packet or --blind-reviews")
    if (args.blind_packet or args.blind_reviews) and not args.submissions:
        parser.error("--blind-packet and --blind-reviews require --submissions")
    if args.blind_reviews and not args.blind_packet:
        parser.error("--blind-reviews requires --blind-packet")
    if args.report and not args.submissions:
        parser.error("--report requires --submissions")


def _same_file(first: Path, second: Path) -> bool:
    if first == second:
        return True
    try:
        return first.samefile(second)
    except OSError:
        return False


def _validate_paths(parser: argparse.ArgumentParser, args: argparse.Namespace) -> None:
    inputs: list[tuple[Path, str]] = []
    for input_flag in ("tasks", "submissions", "blind_reviews"):
        input_value = getattr(args, input_flag)
        if input_value:
            inputs.append((Path(input_value).resolve(), f"--{input_flag.replace('_', '-')}"))
    if args.tasks:
        tasks_path = Path(args.tasks).resolve()
        try:
            tasks = load_tasks(tasks_path, tasks_path.parent)
        except (InvalidSubmission, ValueError, OSError, RecursionError):
            tasks = []
        for task in tasks:
            fixture = (tasks_path.parent / task["fixture"]).resolve()
            inputs.append((fixture, "fixture"))
    outputs: list[tuple[Path, str]] = []
    for flag in ("report", "blind_packet"):
        value = getattr(args, flag)
        if not value:
            continue
        output = Path(value).resolve()
        for input_path, input_label in inputs:
            if _same_file(input_path, output):
                parser.error(f"--{flag.replace('_', '-')} must not overwrite {input_label}")
        for other, other_flag in outputs:
            if _same_file(other, output):
                parser.error(f"--{flag.replace('_', '-')} must not overwrite --{other_flag}")
        outputs.append((output, flag.replace("_", "-")))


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
    _validate_args(parser, args)
    _validate_paths(parser, args)
    if args.require_isolation and args.submissions:
        if not sandbox_available():
            return _emit_blocked(args, "safe isolation unavailable: bwrap or bounded runtime missing")
        return _run_in_bwrap(args)
    try:
        tasks = load_tasks(Path(args.tasks), Path(args.tasks).resolve().parent)
    except (InvalidSubmission, ValueError, OSError, RecursionError) as exc:
        return _emit_blocked(args, f"invalid task manifest: {exc}")
    packet = None
    if args.blind_packet:
        try:
            submission = load_submission(Path(args.submissions))
            packet = blinded_packet(tasks, submission)
        except (InvalidSubmission, ValueError, OSError, RecursionError) as exc:
            return _emit_blocked(args, f"invalid submission: {exc}")
        Path(args.blind_packet).write_text(
            json.dumps({"review": packet["review"], "items": packet["items"]}, indent=2, ensure_ascii=False)
            + "\n",
            encoding="utf-8",
        )
    if not args.submissions:
        print(
            json.dumps(
                {
                    "tasks": len(tasks),
                    "categories": sorted({task["category"] for task in tasks}),
                    "provenance": "synthetic-authored-v1",
                },
                indent=2,
                sort_keys=True,
            )
        )
        return 0
    try:
        submission = load_submission(Path(args.submissions))
        _check_data(submission["responses"])
    except (InvalidSubmission, ValueError, OSError, RecursionError) as exc:
        return _emit_blocked(args, f"invalid submission: {exc}")
    report = evaluate_submission(tasks, submission)
    if args.blind_reviews:
        try:
            reviews = _read_json(Path(args.blind_reviews), MAX_REVIEW_BYTES, "blind reviews")
        except (InvalidSubmission, ValueError, OSError, RecursionError) as exc:
            return _emit_blocked(args, f"invalid blind reviews: {exc}")
        if not isinstance(reviews, dict):
            return _emit_blocked(args, "invalid blind reviews: must be a JSON object")
        report["blind_disagreements"] = blind_disagreements(packet, report, reviews)
    text = json.dumps(report, indent=2, sort_keys=True)
    if args.report:
        Path(args.report).write_text(text + "\n", encoding="utf-8")
    print(text)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
