"""Synthetic tool-output fixtures for the offline compression benchmark.

Every fixture is a tool result a coding agent might receive. Each carries
``markers``: unique strings that must survive compression for the output to be
useful (an error, a path with a line number, a JSON value, a tool id). No real
user content, no transcripts.
"""

from __future__ import annotations

import json
import random
from typing import Dict, List

# Deterministic generator; the same fixture bytes every run.
SEED = 20261230


def _log_lines(count: int, failing: bool) -> List[str]:
    rng = random.Random(SEED)
    lines = []
    for i in range(count):
        lines.append(f"INFO  [worker-{i % 7}] processed job {i:05d} in {rng.randint(10, 900)} ms status=ok")
    lines[count // 2] = f"INFO  [worker-3] marker_mid_4d1e: batch {count // 2} committed"
    if failing:
        lines[count // 2] = "ERROR [worker-3] ECONNRESET_marker_mid_4d1e: connection reset by peer while writing job 00231"
        lines[-3] = "FATAL marker_end_9f3a: disk full on /dev/sda1, aborting"
    else:
        lines[-3] = "INFO  [worker-0] marker_end_9f3a: all jobs drained"
    return lines


def _grep_lines(count: int) -> List[str]:
    lines = [
        f"src/pkg{i % 9}/file{i:03d}.go:{100 + i}: func handler{i}() {{ return nil }}" for i in range(count)
    ]
    lines[count // 2] = "src/pkg6/file150.go:250: func handler150() { return Err_marker_grep_mid_7c01 }"
    return lines


def _json_rows(count: int) -> List[Dict[str, object]]:
    rows = [
        {"id": f"call_{i:04d}", "path": f"src/pkg{i % 9}/file{i:03d}.go", "line": 100 + i, "status": "ok", "value": i * 1.5}
        for i in range(count)
    ]
    rows[count // 2] = {
        "id": "call_0150",
        "path": "src/pkg6/file150.go",
        "line": 250,
        "status": "Error_marker_json_7b2c",
        "value": 150.5,
    }
    return rows


def _pytest_output() -> str:
    passed = "\n".join(f"tests/test_case_{i:03d}.py::test_ok_{i} PASSED" for i in range(60))
    return (
        "============================= test session starts ==============================\n"
        "collected 62 items\n\n"
        f"{passed}\n"
        "tests/test_case_061.py::test_marker_pytest_mid_5e2f FAILED\n"
        "tests/test_case_062.py::test_marker_pytest_end_a1b0 FAILED\n\n"
        "=================================== FAILURES ===================================\n"
        "___________________________ test_marker_pytest_mid_5e2f ____________________________\n"
        "\n"
        "    def test_marker_pytest_mid_5e2f():\n"
        ">       assert compute(41) == 42\n"
        "E       assert 41 == 42\n"
        "\n"
        "tests/test_case_061.py:12: AssertionError\n"
        "=========================== 2 failed, 60 passed in 3.20s ===========================\n"
    )


def _tool_call_json() -> str:
    # Exact JSON a model must read back verbatim to continue a multi-tool turn.
    return json.dumps(
        {
            "tool_calls": [
                {"id": "call_marker_tool_a901", "name": "read_file", "arguments": {"path": "src/main.go"}},
                {"id": "call_marker_tool_b902", "name": "edit_file", "arguments": {"path": "src/main.go", "line": 42}},
            ],
            "model_switch": {"from": "model-marker-from-1c", "to": "model-marker-to-2d"},
            "values": [0, 1.0, 12345678901234567, None, True, "quote\"back\\slash"],
        },
        indent=2,
    ) + "\n"


def _code_with_error() -> str:
    return "\n".join(
        f"func helper{i}(x int) int {{\n\tif x < {i} {{\n\t\treturn x * {i}\n\t}}\n\treturn x + {i}\n}}"
        for i in range(40)
    ) + "\n\n./src/helpers.go:41:12: error: undefined: marker_compile_3f88\nmake: *** [Makefile:20: build] Error 1\n"


def _repeated_block() -> str:
    block = "DEBUG cache miss for key user:profile:0001 refreshing from db\n" * 50
    return block + "WARN marker_repeat_last_8e77: giving up after 3 retries\n" + block


def build_fixtures() -> Dict[str, Dict[str, object]]:
    """Return ``{name: {"content": str, "markers": [str, ...], "kind": str}}``."""
    logs = _log_lines(400, failing=True)
    success_logs = _log_lines(400, failing=False)
    grep = _grep_lines(300)
    rows = _json_rows(300)
    return {
        "success_log_repeated": {
            "content": "\n".join(success_logs) + "\n",
            "markers": ["marker_mid_4d1e", "marker_end_9f3a"],
            "kind": "log",
        },
        "failing_log_errors_mid_and_end": {
            "content": "\n".join(logs) + "\n",
            "markers": ["marker_mid_4d1e", "marker_end_9f3a", "job 00231"],
            "kind": "log",
        },
        "grep_paths_and_line_numbers": {
            "content": "\n".join(grep) + "\n",
            "markers": ["src/pkg6/file150.go:250:", "Err_marker_grep_mid_7c01", "src/pkg0/file000.go:100:"],
            "kind": "text",
        },
        "pytest_two_failures": {
            "content": _pytest_output(),
            "markers": [
                "test_marker_pytest_mid_5e2f",
                "test_marker_pytest_end_a1b0",
                "tests/test_case_061.py:12",
                "assert 41 == 42",
                "2 failed, 60 passed",
            ],
            "kind": "text",
        },
        "exact_json_large_array": {
            "content": json.dumps(rows, indent=2) + "\n",
            "markers": ["Error_marker_json_7b2c", '"line": 250', "call_0150"],
            "kind": "json",
        },
        "exact_json_tool_calls": {
            "content": _tool_call_json(),
            "markers": ["call_marker_tool_a901", "call_marker_tool_b902", "12345678901234567", "model-marker-to-2d"],
            "kind": "json",
        },
        "code_with_compile_error": {
            "content": _code_with_error(),
            "markers": ["marker_compile_3f88", "./src/helpers.go:41:12", "Error 1"],
            "kind": "text",
        },
        "repeated_block_with_last_warning": {
            "content": _repeated_block(),
            "markers": ["marker_repeat_last_8e77", "user:profile:0001"],
            "kind": "log",
        },
        "small_output": {"content": "ok\n", "markers": ["ok"], "kind": "text"},
    }
