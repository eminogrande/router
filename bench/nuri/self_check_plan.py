#!/usr/bin/env python3
"""Offline plan and report for the #462 single-self-check pilot.

The pilot asks one narrow question: does a single brief "check your work once"
instruction change independently verified first-pass completion on Auto coding
jobs at the same budget?

This script is deliberately not a new runner. It reuses the two offline
machinery that already exist in this directory:

* `repo_tasks.py` (#385) grades every response against the authored, frozen
  acceptance oracles. The pilot's task manifest uses the same schema and the
  same oracles, so both arms are graded by one shared, executable check.
* `paired_report.py` (#436) supplies the paired statistics and the fail-closed
  decision rules. The pilot builds the same kind of arm rows and calls the
  same comparison and decision functions.

What this script adds is the part the issue asks for first: a deterministic,
frozen plan that pairs an unchanged control with a single self-check brief on
equivalent coding tasks, with balanced order, frozen difficulty labels and
shared acceptance checks, and an offline report that keeps simulated outcomes
separate from real worker results and never invents a benefit it cannot
measure.

Boundaries (see bench/nuri/SELF_CHECK_PILOT.md):

* No network call, no model or API call, no candidate code is executed.
* No production, serving-default or global-guidance change.
* Every number that the inputs do not carry is reported as unknown, never as
  zero and never as a win for either arm.
* The report recommends nothing. A live benchmark needs a separate, bounded
  opt-in.

Usage (system interpreter, standard library only):

    python3 bench/nuri/self_check_plan.py plan \
        --manifest bench/nuri/self_check_tasks.json \
        --json-out bench/nuri/self_check_plan.json

    python3 bench/nuri/self_check_plan.py report \
        --plan bench/nuri/self_check_plan.json \
        --results /tmp/results.jsonl \
        --json-out /tmp/self_check_report.json \
        --markdown-out /tmp/self_check_report.md

    python3 bench/nuri/self_check_plan.py demo --json-out /tmp/demo.json

Exit codes: 0 report produced with a settled comparison, 2 report produced but
the decision fails closed (insufficient evidence, inconclusive or
reject_regression), 1 input error.
"""

from __future__ import annotations

import argparse
import json
import random
import statistics
import sys
from hashlib import sha256
from pathlib import Path
from typing import Any

NURI_ROOT = Path(__file__).resolve().parent
if str(NURI_ROOT) not in sys.path:
    sys.path.insert(0, str(NURI_ROOT))

import paired_report  # noqa: E402  (local module, reused statistics and decision rules)
import repo_tasks  # noqa: E402  (local module, reused acceptance oracles)

PLAN_SCHEMA = "nuri_self_check_plan_v1"
REPORT_SCHEMA = "nuri_self_check_report_v1"

ARM_CONTROL = "control-no-self-check"
ARM_TREATMENT = "single-brief-self-check"
ARMS = (ARM_CONTROL, ARM_TREATMENT)

DIFFICULTIES = ("easy", "medium", "hard")
VARIANTS = ("A", "B")
SOURCES = ("simulated", "worker")
RUN_STATUSES = ("completed", "incomplete", "failed", "timeout")
FAILURE_KINDS = ("provider", "quota", "wrong_answer", "measurement")
INDEPENDENT_REVIEW = ("confirmed", "refuted")

DEFAULT_SEED = 462
DEFAULT_MANIFEST = NURI_ROOT / "self_check_tasks.json"
BOOTSTRAP_REPLICATES = 500
MIN_PAIRS = 4
MIN_PAIRS_PER_CLASS = 2

SELF_CHECK_INSTRUCTION = (
    "Self-check: before you answer, check your work once against the acceptance checks and fix "
    "anything they catch; keep the requested output format exactly as specified above."
)

LIMITS = {
    "max_attempts_per_task": 2,
    "max_tool_calls": 12,
    "max_model_calls": 2,
    "max_wall_time_seconds": 300,
    "paid_passes": 1,
    "auto_retry_of_tools": False,
    "regeneration_after_streaming_starts": False,
    "second_paid_pass": False,
    "global_prompt_change": False,
}

# Fixture input keys that must never reach a worker brief: they would leak the
# answer, the difficulty label or the pilot's own bookkeeping.
BLOCKED_INPUT_KEYS = frozenset(
    {
        "oracle",
        "expected",
        "expected_answer",
        "expected_changes",
        "expected_read_result",
        "difficulty",
        "family",
        "variant",
        "task_id",
        "acceptance_checks",
        "oracle_digest",
        "oracle_type",
        "required_behavior",
        "failure_mode",
    }
)

# paired_report works on two task classes; the pilot keeps three difficulty
# labels and maps them for the reuse only. The per-difficulty table in the
# report is always computed from the pilot's own labels.
CLASS_OF_DIFFICULTY = {"easy": "simple", "medium": "difficult", "hard": "difficult"}

METRIC_KEYS = ("extra_tool_calls", "extra_model_calls", "tokens", "elapsed_ms", "cost_usd")

# The only self-check findings a record may carry. Free text and no-defect
# sentinels are rejected; null means the self-check found nothing.
DEFECT_IDS = (
    "wrong_answer",
    "missing_required_field",
    "alias_not_preserved",
    "stale_entry_kept",
    "ambiguous_edit_without_clarification",
    "tool_error_misread",
    "format_violation",
)


class InputError(ValueError):
    """Raised for any malformed input; the CLI turns it into exit code 1."""


# --------------------------------------------------------------------------
# helpers
# --------------------------------------------------------------------------


def _digest(value: Any) -> str:
    payload = json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return sha256(payload.encode("utf-8")).hexdigest()[:16]


def _number(value: Any) -> float | None:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    if number != number or number in (float("inf"), float("-inf")):
        return None
    return number


def _optional_int(value: Any, label: str) -> int | None:
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        raise InputError(f"{label} must be a non-negative integer or null")
    return value


def _sanitize_input(value: Any) -> Any:
    """Drop anything that would leak the answer, labels or bookkeeping."""
    if isinstance(value, dict):
        return {
            key: _sanitize_input(item)
            for key, item in value.items()
            if isinstance(key, str) and key.lower() not in BLOCKED_INPUT_KEYS
        }
    if isinstance(value, list):
        return [_sanitize_input(item) for item in value]
    return value


def _leaves(value: Any):
    if isinstance(value, dict):
        for item in value.values():
            yield from _leaves(item)
    elif isinstance(value, list):
        for item in value:
            yield from _leaves(item)
    else:
        yield value


def _is_alias(model: str) -> bool:
    """An Auto or router alias is a request name, never a verified serving model."""
    lowered = model.strip().lower()
    return (
        lowered == "auto"
        or lowered.startswith("auto-")
        or lowered.startswith("auto/")
        or lowered.startswith("auto_")
        or lowered.startswith("router-")
    )


def _verified_serving_model(record: dict) -> str | None:
    """A served model counts only when the route is verified and is not an alias."""
    model = record.get("served_model")
    if not isinstance(model, str) or not model.strip():
        return None
    if record.get("serving_route_verified") is not True:
        return None
    if _is_alias(model):
        return None
    return model.strip()


def _attribution_known(records: list[dict]) -> bool:
    """Attribution is known only when every attempt carried a verified serving model."""
    return bool(records) and all(_verified_serving_model(record) for record in records)


# --------------------------------------------------------------------------
# manifest and plan
# --------------------------------------------------------------------------


def load_manifest(path: Path = DEFAULT_MANIFEST) -> list[dict]:
    """Load the pilot manifest with the #385 loader and check the pilot fields."""
    path = Path(path)
    try:
        tasks = repo_tasks.load_tasks(path, path.resolve().parent)
    except (repo_tasks.InvalidSubmission, ValueError, OSError, RecursionError) as exc:
        raise InputError(f"invalid task manifest: {exc}") from exc
    families: dict[str, set[str]] = {}
    for task in tasks:
        for field in ("family", "variant", "difficulty"):
            value = task.get(field)
            if not isinstance(value, str) or not value:
                raise InputError(f"incomplete task: {task['id']} (missing {field})")
        if task["difficulty"] not in DIFFICULTIES:
            raise InputError(f"unknown difficulty label: {task['id']}")
        if task["variant"] not in VARIANTS:
            raise InputError(f"unknown variant: {task['id']}")
        fixture = task.get("_fixture_data", {})
        if not isinstance(fixture.get("output_format"), str) or not fixture["output_format"].strip():
            raise InputError(f"fixture without a requested output format: {task['id']}")
        if not isinstance(fixture.get("input"), dict) or not fixture["input"]:
            raise InputError(f"fixture without input data: {task['id']}")
        families.setdefault(task["family"], set()).add(task["variant"])
    for family, variants in sorted(families.items()):
        if variants != set(VARIANTS):
            raise InputError(f"family {family} must carry variants A and B")
    return tasks


def _acceptance_checks(task: dict) -> list[str]:
    """The acceptance check names for a task, read from the reused oracle."""
    result = repo_tasks.evaluate_response(task, {})
    return [check["name"] for check in result.get("checks", [])]


def _compose_brief(body: str, sanitized_input: dict, output_format: str, arm: str) -> str:
    input_json = json.dumps(sanitized_input, indent=2, sort_keys=True, ensure_ascii=False)
    brief = (
        f"{body}\n\nInput:\n{input_json}\n\nRequested output format: {output_format}"
    )
    if arm == ARM_TREATMENT:
        brief = f"{brief}\n\n{SELF_CHECK_INSTRUCTION}"
    return brief


def _brief(task: dict, arm: str) -> str:
    fixture = task["_fixture_data"]
    return _compose_brief(
        fixture["prompt"].strip(),
        _sanitize_input(fixture["input"]),
        fixture["output_format"].strip(),
        arm,
    )


def brief_completeness(task: dict, brief: str) -> list[str]:
    """Check that a brief carries every fact the oracle needs (except live tool output)."""
    oracle = task.get("oracle") or {}
    kind = oracle.get("type") or task.get("oracle_type")
    missing: list[str] = []
    if kind in ("exact_answer", "no_change"):
        for leaf in _leaves(oracle.get("expected")):
            text = str(leaf)
            if text not in brief:
                missing.append(f"expected value {text!r} missing from brief")
    elif kind == "clarify_then_edit":
        for field in oracle.get("expected_changes") or {}:
            if field not in brief:
                missing.append(f"clarification field {field!r} missing from brief")
        for topic in oracle.get("required_topics") or []:
            if topic not in brief:
                missing.append(f"clarification topic {topic!r} missing from brief")
    elif kind == "tool_recovery":
        for key in ("failed_tool", "listing_tool", "read_path", "listing_path", "failure_class"):
            value = oracle.get(key)
            if not isinstance(value, str) or value not in brief:
                missing.append(f"tool recovery detail {key}={value!r} missing from brief")
    else:
        missing.append(f"no completeness rule for oracle {kind!r}")
    return missing


def _plan_digests(plan_tasks: list[dict]) -> dict:
    difficulty_labels = {task["task_id"]: task["difficulty"] for task in plan_tasks}
    acceptance_checks = {
        task["task_id"]: {
            "oracle_type": task["oracle_type"],
            "checks": task["acceptance_checks"],
            "oracle_digest": task["oracle_digest"],
        }
        for task in plan_tasks
    }
    output_formats = {task["task_id"]: task["requested_output_format"] for task in plan_tasks}
    prompt_bodies = {task["task_id"]: task["prompt_body"] for task in plan_tasks}
    inputs = {task["task_id"]: task["input"] for task in plan_tasks}
    return {
        "difficulty_labels": {"digest": _digest(difficulty_labels), "labels": difficulty_labels},
        "acceptance_checks": {"digest": _digest(acceptance_checks), "checks": acceptance_checks},
        "requested_output_format": {"digest": _digest(output_formats), "formats": output_formats},
        "prompt_bodies": {"digest": _digest(prompt_bodies), "bodies": prompt_bodies},
        "brief_inputs": {"digest": _digest(inputs), "inputs": inputs},
    }


def build_plan(tasks: list[dict], seed: int = DEFAULT_SEED) -> dict:
    """Build the frozen, deterministic control-vs-self-check plan."""
    ordered = sorted(tasks, key=lambda task: task["id"])
    rng = random.Random(seed)
    block_order = list(ordered)
    rng.shuffle(block_order)

    runs: list[dict] = []
    arm_first_counts = {arm: 0 for arm in ARMS}
    arm_first_by_difficulty: dict[str, dict[str, int]] = {
        difficulty: {arm: 0 for arm in ARMS} for difficulty in DIFFICULTIES
    }
    difficulty_seen: dict[str, int] = {difficulty: 0 for difficulty in DIFFICULTIES}
    for task in block_order:
        # The arm that runs first alternates inside every difficulty group, so
        # neither arm owns the early or the late slot of a difficulty.
        seen = difficulty_seen[task["difficulty"]]
        first_arm = ARM_CONTROL if seen % 2 == 0 else ARM_TREATMENT
        difficulty_seen[task["difficulty"]] = seen + 1
        second_arm = ARM_TREATMENT if first_arm == ARM_CONTROL else ARM_CONTROL
        arm_first_counts[first_arm] += 1
        arm_first_by_difficulty[task["difficulty"]][first_arm] += 1
        for arm in (first_arm, second_arm):
            runs.append(
                {
                    "run_id": f"{task['id']}::{arm}",
                    "arm": arm,
                    "task_id": task["id"],
                    "family": task["family"],
                    "variant": task["variant"],
                    "difficulty": task["difficulty"],
                    "order_index": len(runs),
                    "brief": _brief(task, arm),
                }
            )

    plan_tasks = []
    for task in ordered:
        fixture = task["_fixture_data"]
        prompt_body = fixture["prompt"].strip()
        output_format = fixture["output_format"].strip()
        sanitized_input = _sanitize_input(fixture["input"])
        control_brief = _compose_brief(prompt_body, sanitized_input, output_format, ARM_CONTROL)
        treatment_brief = _compose_brief(prompt_body, sanitized_input, output_format, ARM_TREATMENT)
        entry = {
            "task_id": task["id"],
            "family": task["family"],
            "variant": task["variant"],
            "difficulty": task["difficulty"],
            "category": task["category"],
            "fixture": task["fixture"],
            "required_behavior": task["required_behavior"],
            "failure_mode": task["failure_mode"],
            "prompt_body": prompt_body,
            "input": sanitized_input,
            "requested_output_format": output_format,
            "acceptance_checks": _acceptance_checks(task),
            "oracle_type": task["oracle"]["type"],
            "oracle": task["oracle"],
            "oracle_digest": _digest(task["oracle"]),
            "brief_diff_is_self_check_only": (
                treatment_brief == f"{control_brief}\n\n{SELF_CHECK_INSTRUCTION}"
            ),
        }
        gaps = brief_completeness(entry, treatment_brief)
        if gaps:
            raise InputError(f"brief for {task['id']} is not solvable: {gaps}")
        entry["brief_completeness"] = gaps
        plan_tasks.append(entry)

    freeze = _plan_digests(plan_tasks)
    freeze["note"] = (
        "Frozen before assignment: the acceptance checks, the difficulty labels, the requested "
        "output format, the prompt bodies and the sanitized inputs are digested here. Both arms run "
        "every task with the same checks, the same brief input and the same requested output format."
    )
    return {
        "schema": PLAN_SCHEMA,
        "issue": 462,
        "provenance": "synthetic-authored-v1",
        "seed": seed,
        "arms": {"control": ARM_CONTROL, "treatment": ARM_TREATMENT},
        "self_check_instruction": SELF_CHECK_INSTRUCTION,
        "defect_ids": list(DEFECT_IDS),
        "limits": LIMITS,
        "freeze": freeze,
        "balance": {
            "tasks": len(plan_tasks),
            "runs": len(runs),
            "arm_first_counts": arm_first_counts,
            "arm_first_by_difficulty": arm_first_by_difficulty,
            "tasks_per_arm": {arm: len(plan_tasks) for arm in ARMS},
            "variants_per_arm": {arm: sorted({task["variant"] for task in plan_tasks}) for arm in ARMS},
            "note": (
                "Every task runs in both arms, so variant difficulty cancels out and the acceptance "
                "checks are literally the same executable check in both arms. The arm that runs first "
                "alternates inside every difficulty, so neither arm owns the early or the late slot."
            ),
        },
        "tasks": plan_tasks,
        "runs": runs,
        "notes": [
            "The treatment arm differs from the control arm by exactly one appended sentence.",
            "Every brief carries the sanitized fixture input, never the oracle or a label.",
            "The requested output format is byte-identical in both arms and in every variant.",
            "This plan authorizes no live run, no serving change and no score update.",
        ],
    }


def verify_plan(plan: dict, manifest_path: Path = DEFAULT_MANIFEST) -> dict:
    """Reject a plan that does not match the manifest, seed and frozen digests."""
    if not isinstance(plan, dict) or plan.get("schema") != PLAN_SCHEMA:
        raise InputError(f"plan schema must be {PLAN_SCHEMA}")
    seed = plan.get("seed")
    if isinstance(seed, bool) or not isinstance(seed, int):
        raise InputError("plan seed must be an integer")
    plan_tasks = plan.get("tasks")
    if not isinstance(plan_tasks, list) or not plan_tasks:
        raise InputError("plan has no tasks")
    try:
        recomputed = _plan_digests(plan_tasks)
    except (KeyError, TypeError) as exc:
        raise InputError(f"plan tasks are malformed: {exc}") from exc
    freeze = plan.get("freeze")
    if not isinstance(freeze, dict):
        raise InputError("plan freeze block is missing")
    for key, block in recomputed.items():
        if freeze.get(key, {}).get("digest") != block["digest"]:
            raise InputError(f"plan freeze digest mismatch for {key}")
    expected = build_plan(load_manifest(manifest_path), seed)
    if expected != plan:
        differing = sorted(
            key for key in set(expected) | set(plan) if expected.get(key) != plan.get(key)
        )
        raise InputError(
            "frozen plan does not match the manifest, seed and digests; differing sections: "
            + ", ".join(differing)
        )
    return plan


# --------------------------------------------------------------------------
# worker results
# --------------------------------------------------------------------------


def _validate_record(row: dict, where: str) -> dict:
    record = dict(row)
    source = record.get("source")
    if source not in SOURCES:
        raise InputError(f"{where}: source must be one of {list(SOURCES)}")
    arm = record.get("arm")
    if arm not in ARMS:
        raise InputError(f"{where}: arm must be one of {list(ARMS)}")
    task_id = record.get("task_id")
    if not isinstance(task_id, str) or not task_id:
        raise InputError(f"{where}: task_id must be a nonempty string")
    attempt = record.get("attempt", 1)
    if isinstance(attempt, bool) or not isinstance(attempt, int) or attempt < 1:
        raise InputError(f"{where}: attempt must be an integer >= 1")
    status = record.get("status")
    if status not in RUN_STATUSES:
        raise InputError(f"{where}: status must be one of {list(RUN_STATUSES)}")
    failure_kind = record.get("failure_kind")
    if failure_kind is not None and failure_kind not in FAILURE_KINDS:
        raise InputError(f"{where}: failure_kind must be one of {list(FAILURE_KINDS)}")
    if status == "failed" and failure_kind is None:
        # An unclassified failure keeps the grading unknown instead of guessing.
        failure_kind = "measurement"
    if status != "failed" and failure_kind is not None:
        raise InputError(f"{where}: failure_kind is only valid on failed runs")
    for field in ("truncated", "serving_route_verified"):
        value = record.get(field, False)
        if not isinstance(value, bool):
            raise InputError(f"{where}: {field} must be a boolean")
        record[field] = value
    for field in ("extra_tool_calls", "extra_model_calls", "tokens"):
        record[field] = _optional_int(record.get(field), f"{where}: {field}")
    for field in ("elapsed_ms", "cost_usd"):
        value = _number(record.get(field))
        if value is not None and value < 0:
            raise InputError(f"{where}: {field} must be >= 0 or null")
        record[field] = value
    served_model = record.get("served_model")
    if served_model is not None and (not isinstance(served_model, str) or not served_model.strip()):
        raise InputError(f"{where}: served_model must be a nonempty string or null")
    finding = record.get("self_check_finding")
    if finding is not None and finding not in DEFECT_IDS:
        raise InputError(
            f"{where}: self_check_finding must be null or a defect id in {list(DEFECT_IDS)}; "
            f"got {finding!r}"
        )
    review = record.get("independent_review")
    if review is not None and review not in INDEPENDENT_REVIEW:
        raise InputError(f"{where}: independent_review must be one of {list(INDEPENDENT_REVIEW)} or null")
    if review is not None and finding is None:
        raise InputError(f"{where}: independent_review needs a self_check_finding defect id")
    if finding is not None and record["arm"] == ARM_CONTROL:
        raise InputError(
            f"{where}: the control arm has no self-check step; it cannot report a defect id"
        )
    response = record.get("response")
    if response is not None and not isinstance(response, dict):
        raise InputError(f"{where}: response must be an object or absent")
    record["source"] = source
    record["arm"] = arm
    record["task_id"] = task_id
    record["attempt"] = attempt
    record["status"] = status
    record["failure_kind"] = failure_kind
    record["run_id"] = record.get("run_id") or f"{task_id}::{arm}::{attempt}"
    return record


def load_records(path: Path) -> list[dict]:
    """Load run records (one JSON object per line) and validate them."""
    path = Path(path)
    try:
        raw = path.read_text(encoding="utf-8")
    except OSError as exc:
        raise InputError(f"cannot read results: {exc.strerror or exc}") from exc
    records: list[dict] = []
    for lineno, line in enumerate(raw.splitlines(), start=1):
        if not line.strip():
            continue
        try:
            row = json.loads(line)
        except json.JSONDecodeError as exc:
            raise InputError(f"line {lineno}: invalid JSON ({exc})") from exc
        if not isinstance(row, dict):
            raise InputError(f"line {lineno}: record must be an object")
        records.append(_validate_record(row, f"line {lineno}"))
    if not records:
        raise InputError("no run records found")
    _check_sources(records)
    return records


def _check_sources(records: list[dict]) -> str:
    sources = {record.get("source") for record in records}
    if sources - set(SOURCES):
        raise InputError(f"record source must be one of {list(SOURCES)}")
    if len(sources) > 1:
        raise InputError(
            "records mix simulated and worker results; simulated outcomes never join real worker evidence"
        )
    return records[0]["source"]


# --------------------------------------------------------------------------
# grading (reused #385 oracles) and attempt rules
# --------------------------------------------------------------------------


def _grader_task(task: dict) -> dict:
    """The task fields repo_tasks.evaluate_response reads, from a plan task."""
    return {
        "id": task["task_id"],
        "category": task["category"],
        "failure_mode": task["failure_mode"],
        "oracle": task["oracle"],
    }


def _grade(task: dict, record: dict) -> bool | None:
    """Grade one record with the shared oracle. None means unknown grading: no
    usable response, or a response whose shape the oracle cannot grade."""
    response = record.get("response")
    if not isinstance(response, dict):
        return None
    oracle_type = task["oracle"]["type"]
    if oracle_type in ("exact_answer", "no_change") and "answer" not in response:
        return None
    if oracle_type == "clarify_then_edit" and not isinstance(response.get("turns"), list):
        return None
    if oracle_type == "tool_recovery" and not isinstance(response.get("tool_calls"), list):
        return None
    try:
        result = repo_tasks.evaluate_response(_grader_task(task), response)
    except (repo_tasks.InvalidSubmission, ValueError, KeyError):
        return None
    return bool(result["passed"])


def _attempt_succeeded(record: dict) -> bool:
    """A truncated or unfinished attempt never succeeded, whatever its status says."""
    return record["status"] == "completed" and not record["truncated"]


def _out_of_budget(record: dict, limits: dict) -> list[str]:
    reasons: list[str] = []
    if record["attempt"] > limits["max_attempts_per_task"]:
        reasons.append("attempt_over_limit")
    if record["extra_tool_calls"] is not None and record["extra_tool_calls"] > limits["max_tool_calls"]:
        reasons.append("tool_calls_over_limit")
    if record["extra_model_calls"] is not None and record["extra_model_calls"] > limits["max_model_calls"]:
        reasons.append("model_calls_over_limit")
    wall_ms = limits["max_wall_time_seconds"] * 1000
    if record["elapsed_ms"] is not None and record["elapsed_ms"] > wall_ms:
        reasons.append("wall_time_over_limit")
    return reasons


def _first_pass_outcome(task: dict, record: dict | None, out_of_budget: bool) -> bool | None:
    """First-pass acceptance: truncated, over-budget or unfinished attempts are not accepted."""
    if record is None:
        return None
    if out_of_budget or not _attempt_succeeded(record):
        return False
    return _grade(task, record)


def _pair_index(records: list[dict]) -> dict[tuple[str, str], list[dict]]:
    grouped: dict[tuple[str, str], list[dict]] = {}
    for record in records:
        grouped.setdefault((record["arm"], record["task_id"]), []).append(record)
    for key in grouped:
        grouped[key].sort(key=lambda record: record["attempt"])
    return grouped


def _first(records: list[dict]) -> dict | None:
    for record in records:
        if record["attempt"] == 1:
            return record
    return None


def _final(records: list[dict]) -> dict | None:
    return records[-1] if records else None


# --------------------------------------------------------------------------
# aggregation
# --------------------------------------------------------------------------


def _empty_metric() -> dict:
    return {"value": None, "known": False, "unknown_tasks": []}


def _arm_summary(
    plan: dict,
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
    task_ids: list[str],
) -> dict:
    tasks = {task["task_id"]: task for task in plan["tasks"]}
    limits = plan["limits"]
    accepted_first_pass = 0
    accepted_after_correction = 0
    failed = 0
    incomplete = 0
    timeouts = 0
    out_of_budget = 0
    unknown_grading = 0
    retries = 0
    restarts = 0
    failure_kinds: dict[str, int] = {}
    self_reported: dict[str, list[str]] = {}
    confirmed: dict[str, list[str]] = {}
    unknown_attribution: list[str] = []
    missing_records: list[str] = []
    metric_values: dict[str, list[float]] = {key: [] for key in METRIC_KEYS}
    metric_unknown: dict[str, list[str]] = {key: [] for key in METRIC_KEYS}
    tool_availability: dict[str, int] = {}
    tool_intent: dict[str, int] = {}

    for task_id in task_ids:
        records = grouped.get((arm, task_id), [])
        if not records:
            missing_records.append(task_id)
            for key in metric_unknown:
                metric_unknown[key].append(task_id)
            continue
        first = _first(records)
        final = _final(records)
        retries += max(0, len(records) - 1)
        if len(records) > 1:
            restarts += 1
        budget_reasons = [reason for record in records for reason in _out_of_budget(record, limits)]
        over_budget = bool(budget_reasons)
        first_pass_grade = _first_pass_outcome(tasks[task_id], first, over_budget)
        final_grade = _grade(tasks[task_id], final)
        if over_budget:
            out_of_budget += 1
        elif first_pass_grade is True:
            accepted_first_pass += 1
        elif final_grade is True and _attempt_succeeded(final):
            accepted_after_correction += 1
        elif _attempt_succeeded(final):
            if final_grade is None:
                # A completed answer the oracle cannot grade is unknown, not failed.
                unknown_grading += 1
            else:
                failed += 1
                failure_kinds["wrong_answer"] = failure_kinds.get("wrong_answer", 0) + 1
        elif final.get("status") == "failed":
            failed += 1
            kind = final.get("failure_kind") or "measurement"
            failure_kinds[kind] = failure_kinds.get(kind, 0) + 1
        elif final.get("status") == "timeout":
            timeouts += 1
        else:
            incomplete += 1
        if not _attribution_known(records):
            unknown_attribution.append(task_id)
        if arm == ARM_TREATMENT:
            for record in records:
                finding = record.get("self_check_finding")
                if finding is None:
                    continue
                self_reported.setdefault(task_id, [])
                if finding not in self_reported[task_id]:
                    self_reported[task_id].append(finding)
                if record.get("independent_review") == "confirmed":
                    confirmed.setdefault(task_id, [])
                    if finding not in confirmed[task_id]:
                        confirmed[task_id].append(finding)
        for record in records:
            for key in METRIC_KEYS:
                value = record.get(key)
                if value is None:
                    if task_id not in metric_unknown[key]:
                        metric_unknown[key].append(task_id)
                else:
                    metric_values[key].append(float(value))
        availability = final.get("tool_availability")
        if isinstance(availability, str) and availability:
            tool_availability[availability] = tool_availability.get(availability, 0) + 1
        intent = final.get("tool_intent")
        if isinstance(intent, str) and intent:
            tool_intent[intent] = tool_intent.get(intent, 0) + 1

    metrics = {}
    for key in METRIC_KEYS:
        unknown = sorted(set(metric_unknown[key]))
        total = sum(metric_values[key]) if metric_values[key] and not unknown else None
        if total is not None and key in ("extra_tool_calls", "extra_model_calls", "tokens"):
            total = int(total)
        metrics[key] = {
            "value": total,
            "known": not unknown and bool(metric_values[key]),
            "unknown_tasks": unknown,
        }
    total_accepted = accepted_first_pass + accepted_after_correction
    cost_metric = metrics["cost_usd"]
    if cost_metric["known"] and total_accepted:
        metrics["cost_per_accepted"] = {
            "value": cost_metric["value"] / total_accepted,
            "known": True,
            "unknown_tasks": [],
            "note": "total cost of all attempts divided by accepted tasks",
        }
    else:
        reason = (
            "cost unknown for at least one attempt"
            if not cost_metric["known"]
            else "no accepted task"
        )
        metrics["cost_per_accepted"] = {
            "value": None,
            "known": False,
            "unknown_tasks": cost_metric["unknown_tasks"],
            "note": reason,
        }

    is_treatment = arm == ARM_TREATMENT
    return {
        "arm": arm,
        "tasks_planned": len(task_ids),
        "tasks_with_records": len(task_ids) - len(missing_records),
        "tasks_without_records": sorted(missing_records),
        "accepted_first_pass": accepted_first_pass,
        "accepted_after_correction": accepted_after_correction,
        "total_accepted": total_accepted,
        "failed": failed,
        "failure_kinds": dict(sorted(failure_kinds.items())),
        "incomplete": incomplete,
        "timeouts": timeouts,
        "out_of_budget": out_of_budget,
        "retries": retries,
        "restarts": restarts,
        "unknown_grading": unknown_grading,
        "unknown_model_attribution": len(unknown_attribution),
        "unknown_attribution_tasks": sorted(unknown_attribution),
        "self_reported_findings": len(self_reported) if is_treatment else None,
        "independently_confirmed_findings": len(confirmed) if is_treatment else None,
        "self_reported_defect_ids": {k: sorted(v) for k, v in sorted(self_reported.items())} if is_treatment else None,
        "independently_confirmed_defect_ids": {k: sorted(v) for k, v in sorted(confirmed.items())} if is_treatment else None,
        "self_check_note": (
            None
            if is_treatment
            else "the control arm has no self-check step to catch defects"
        ),
        "metrics": metrics,
        "tool_availability": dict(sorted(tool_availability.items())),
        "tool_intent": dict(sorted(tool_intent.items())),
    }


def _paired_rows(
    plan: dict,
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
    tasks_by_id: dict[str, dict],
) -> tuple[list[dict], list[str]]:
    """Rows in the shape paired_report consumes.

    A task without a first attempt, without complete measurement across every
    attempt, or without a verified serving model cannot become a row: it stays
    a missing pair, which is how the reused decision rules fail closed instead
    of guessing.
    """
    limits = plan["limits"]
    rows: list[dict] = []
    missing: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        records = grouped.get((arm, task_id), [])
        first = _first(records)
        if first is None:
            missing.append(task_id)
            continue
        if any(record.get("cost_usd") is None or record.get("elapsed_ms") is None for record in records):
            missing.append(task_id)
            continue
        served_model = _verified_serving_model(_final(records))
        if not _attribution_known(records) or served_model is None:
            missing.append(task_id)
            continue
        over_budget = any(_out_of_budget(record, limits) for record in records)
        status, failure_kind = _paired_status(tasks_by_id[task_id], records, over_budget)
        row = {
            "task_id": task_id,
            "policy": arm,
            "trial": 0,
            "status": status,
            "first_pass": status == "success",
            "elapsed_ms": sum(float(record["elapsed_ms"]) for record in records),
            "corrections": max(0, len(records) - 1),
            "cost_usd": sum(float(record["cost_usd"]) for record in records),
            "served_model": served_model,
            "issue_id": task["family"],
            "task_class": CLASS_OF_DIFFICULTY[task["difficulty"]],
            "domain": task["category"],
        }
        if status == "failed":
            row["failure_kind"] = failure_kind
        rows.append(row)
    return rows, sorted(missing)


def _paired_status(task: dict, records: list[dict], over_budget: bool) -> tuple[str, str]:
    """Map a task's attempts to one paired row; incomplete evidence is a measurement failure."""
    first = _first(records)
    if first is None:
        return "failed", "measurement"
    if over_budget:
        return "failed", "measurement"
    if any(record.get("truncated") for record in records):
        return "failed", "measurement"
    if first.get("status") == "failed":
        return "failed", first.get("failure_kind") or "measurement"
    if first.get("status") == "timeout":
        return "timeout", ""
    if first.get("status") == "incomplete":
        return "unfinished", ""
    grade = _grade(task, first)
    if grade is True:
        return "success", ""
    if grade is False:
        return "failed", "wrong_answer"
    return "failed", "measurement"


# --------------------------------------------------------------------------
# report
# --------------------------------------------------------------------------


def _validate_records(plan: dict, records: list[dict], where: str) -> tuple[list[dict], str]:
    tasks_by_id = {task["task_id"]: task for task in plan["tasks"]}
    normalized: list[dict] = []
    for index, row in enumerate(records):
        if not isinstance(row, dict):
            raise InputError(f"{where} {index + 1}: record must be an object")
        normalized.append(_validate_record(row, f"{where} {index + 1}"))
    if not normalized:
        raise InputError("no run records found")
    source = _check_sources(normalized)
    unknown_task = sorted({record["task_id"] for record in normalized} - set(tasks_by_id))
    if unknown_task:
        raise InputError(f"records reference tasks outside the plan: {unknown_task}")
    seen: set[tuple[str, str, int]] = set()
    grouped: dict[tuple[str, str], list[int]] = {}
    for record in normalized:
        key = (record["arm"], record["task_id"], record["attempt"])
        if key in seen:
            raise InputError(f"duplicate attempt {key}; a task is never counted twice")
        seen.add(key)
        grouped.setdefault((record["arm"], record["task_id"]), []).append(record["attempt"])
    for (arm, task_id), attempts in sorted(grouped.items()):
        expected = list(range(1, len(attempts) + 1))
        if sorted(attempts) != expected:
            raise InputError(
                f"attempts for {task_id} in {arm} must be contiguous from 1; got {sorted(attempts)}"
            )
    return normalized, source


def build_report(
    plan: dict,
    records: list[dict],
    manifest_path: Path = DEFAULT_MANIFEST,
) -> tuple[dict, int]:
    verify_plan(plan, manifest_path)
    records, source = _validate_records(plan, records, "record")
    tasks_by_id = {task["task_id"]: task for task in plan["tasks"]}
    grouped = _pair_index(records)
    task_ids = [task["task_id"] for task in plan["tasks"]]

    arms = {arm: _arm_summary(plan, grouped, arm, task_ids) for arm in ARMS}
    by_difficulty = {}
    for difficulty in DIFFICULTIES:
        ids = [task["task_id"] for task in plan["tasks"] if task["difficulty"] == difficulty]
        by_difficulty[difficulty] = {arm: _arm_summary(plan, grouped, arm, ids) for arm in ARMS}

    first_pass = _descriptive_first_pass(plan, grouped, tasks_by_id, simulated=source == "simulated")

    if source == "simulated":
        paired = {
            "pairs": None,
            "missing_control": [],
            "missing_treatment": [],
            "arm_summaries": None,
            "rows": None,
            "verdict": "simulated_not_evaluated",
            "reasons": ["simulated outcomes are not worker evidence"],
            "margins": None,
            "margins_note": "no contrast or promotion is computed for simulated data",
            "by_class": None,
        }
        decision = {
            "recommendation": "simulated_demo_no_conclusion",
            "paired_report_decision": "simulated_not_evaluated",
            "reasons": ["simulated outcomes are not worker evidence; no benefit is claimed"],
            "note": "The report recommends nothing. Simulated data never supports a claim.",
        }
        claims = _benefit_claims(arms, first_pass, simulated=True)
        exit_code = 0
    else:
        control_rows, control_missing = _paired_rows(plan, grouped, ARM_CONTROL, tasks_by_id)
        treatment_rows, treatment_missing = _paired_rows(plan, grouped, ARM_TREATMENT, tasks_by_id)
        paired_plan = {
            "arms": {"candidate": ARM_TREATMENT, "incumbent": ARM_CONTROL},
            "primary_comparison": "candidate_vs_incumbent",
            "reliability_margin": 0.0,
            "quality_margin": 0.0,
            "min_pairs": MIN_PAIRS,
            "min_pairs_per_class": MIN_PAIRS_PER_CLASS,
            "bootstrap_replicates": BOOTSTRAP_REPLICATES,
            "seed": int(plan.get("seed", DEFAULT_SEED)),
        }
        candidate = paired_report.summarize_arm(ARM_TREATMENT, treatment_rows)
        incumbent = paired_report.summarize_arm(ARM_CONTROL, control_rows)
        baseline = paired_report.summarize_arm("baseline", [])
        comparison = paired_report.compare(
            "candidate_vs_incumbent", candidate, incumbent, paired_plan
        )
        decision, reasons = paired_report.decide(
            {"candidate_vs_incumbent": comparison},
            paired_plan,
            candidate,
            incumbent,
            baseline,
            treatment_rows,
            control_rows,
        )
        recommendation = {
            "promote_candidate": "candidate_ahead_on_paired_evidence",
            "no_change": "no_measurable_gain",
            "insufficient_evidence": "insufficient_evidence",
            "inconclusive": "inconclusive",
            "reject_regression": "reject_regression",
        }.get(decision, "insufficient_evidence")
        paired = {
            "pairs": comparison.pairs,
            "missing_control": control_missing,
            "missing_treatment": treatment_missing,
            "missing_note": (
                "A task without a first attempt, without complete measurement across every attempt, "
                "or without a verified serving model on every attempt cannot be paired. Missing pairs "
                "fail the decision closed."
            ),
            "arm_summaries": {"candidate": _arm_stats(candidate), "incumbent": _arm_stats(incumbent)},
            "rows": {ARM_CONTROL: control_rows, ARM_TREATMENT: treatment_rows},
            "mean_diff": comparison.mean_diff,
            "ci95": list(comparison.ci95),
            "first_pass_diff": comparison.first_pass_diff,
            "first_pass_ci95": list(comparison.first_pass_ci95),
            "verdict": comparison.verdict,
            "reasons": comparison.reasons,
            "margins": {"reliability": 0.0, "quality": 0.0},
            "margins_note": "the pilot tolerates no regression; any negative class or arm delta fails closed",
            "by_class": comparison.by_class,
        }
        claims = _benefit_claims(arms, first_pass, simulated=False)
        decision = {
            "recommendation": recommendation,
            "paired_report_decision": decision,
            "reasons": reasons,
            "note": (
                "The report recommends nothing. Adopting a self-check brief needs a separate, bounded "
                "opt-in and a live benchmark; a pilot signal is not adoption."
            ),
        }
        exit_code = 0 if decision["paired_report_decision"] in ("promote_candidate", "no_change") else 2

    report = {
        "schema": REPORT_SCHEMA,
        "issue": 462,
        "source": source,
        "source_note": (
            "Simulated outcomes. They exercise the offline machinery only and are never mixed with "
            "real worker results."
            if source == "simulated"
            else "Real worker results as recorded by the operator harness."
        ),
        "plan": {
            "verified": True,
            "manifest": str(manifest_path),
            "seed": plan.get("seed"),
            "tasks": len(plan["tasks"]),
            "runs_planned": len(plan.get("runs", [])),
            "freeze": plan.get("freeze", {}).get("note"),
            "difficulty_digest": plan.get("freeze", {}).get("difficulty_labels", {}).get("digest"),
            "acceptance_check_digest": plan.get("freeze", {}).get("acceptance_checks", {}).get("digest"),
            "output_format_digest": plan.get("freeze", {}).get("requested_output_format", {}).get("digest"),
            "brief_input_digest": plan.get("freeze", {}).get("brief_inputs", {}).get("digest"),
        },
        "arms": arms,
        "by_difficulty": by_difficulty,
        "paired": paired,
        "descriptive_first_pass": first_pass,
        "benefit_claims": claims,
        "decision": decision,
        "limits": plan.get("limits", LIMITS),
        "notes": [
            "Difficulty, tool availability and tool intent are reported as separate dimensions.",
            "Unknown measurements stay unknown; they are never read as zero and never as a win.",
            "A truncated attempt never passes any counter, paired row or correction; it is a measurement failure.",
            "Attribution is known only when every attempt carried a verified, non-alias serving model.",
            "Findings are structured defect ids; they stay unverified unless an independent review confirms them.",
            "Raw first-pass totals are reported; comparative claims need complete, verified evidence.",
        ],
    }
    return report, exit_code


def _arm_stats(summary: Any) -> dict:
    return {
        "policy": summary.policy,
        "tasks": summary.tasks,
        "success_rate": summary.success_rate,
        "first_pass_rate": summary.first_pass_rate,
        "endpoint_failures": summary.endpoint_failures,
        "wrong_answers": summary.wrong_answers,
        "measurement_failures": summary.measurement_failures,
        "unanswered": summary.unanswered,
        "unfinished": summary.unfinished,
        "cost_usd_total": summary.cost_usd_total,
        "cost_per_success": summary.cost_per_success,
        "mean_elapsed_ms": summary.mean_elapsed_ms,
        "mean_corrections": summary.mean_corrections,
        "served_models": summary.served_models,
    }


def _descriptive_first_pass(
    plan: dict,
    grouped: dict[tuple[str, str], list[dict]],
    tasks_by_id: dict[str, dict],
    simulated: bool,
) -> dict:
    """First-pass accounting over every task, independent of the cost fields."""
    limits = plan["limits"]

    def _grade_for(arm: str, task_id: str) -> bool | None:
        """Raw first-pass grade for one arm and task; attribution is checked apart."""
        records = grouped.get((arm, task_id), [])
        if not records:
            return None
        first = _first(records)
        over_budget = any(_out_of_budget(record, limits) for record in records)
        return _first_pass_outcome(tasks_by_id[task_id], first, over_budget)

    per_arm: dict[str, dict] = {}
    for arm in ARMS:
        accepted = 0
        unknown = 0
        for task in plan["tasks"]:
            grade = _grade_for(arm, task["task_id"])
            if grade is None:
                unknown += 1
                continue
            accepted += 1 if grade is True else 0
        per_arm[arm] = {"accepted_first_pass": accepted, "unknown_first_pass_outcome": unknown}

    if simulated:
        return {
            "per_arm": per_arm,
            "paired_tasks": None,
            "missing_pairs": [],
            "mean_first_pass_diff": None,
            "ci95": None,
            "note": "Simulated counts only; no contrast is computed for simulated data.",
        }

    diffs: list[float] = []
    clusters: dict[str, list[float]] = {}
    missing: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        grades: dict[str, bool | None] = {}
        for arm in ARMS:
            records = grouped.get((arm, task_id), [])
            if not records or not _attribution_known(records):
                grades[arm] = None
                break
            grades[arm] = _grade_for(arm, task_id)
            if grades[arm] is None:
                break
        if len(grades) != len(ARMS) or any(value is None for value in grades.values()):
            missing.append(task_id)
            continue
        diff = (1.0 if grades[ARM_TREATMENT] else 0.0) - (1.0 if grades[ARM_CONTROL] else 0.0)
        diffs.append(diff)
        clusters.setdefault(task["family"], []).append(diff)
    ci = (
        paired_report.cluster_bootstrap_ci(
            clusters, BOOTSTRAP_REPLICATES, int(plan.get("seed", DEFAULT_SEED))
        )
        if diffs and not missing
        else None
    )
    return {
        "per_arm": per_arm,
        "paired_tasks": len(diffs) if not missing else None,
        "missing_pairs": missing,
        "mean_first_pass_diff": (statistics.fmean(diffs) if diffs and not missing else None),
        "ci95": [ci[1], ci[2]] if ci else None,
        "note": (
            "Descriptive first-pass accounting, kept separate from corrections. A missing pair or an "
            "unknown grade or serving-model attribution keeps the comparison inconclusive; no benefit "
            "is claimed from it. Raw first-pass totals are reported per arm without any contrast."
        ),
    }


def _benefit_claims(arms: dict, first_pass: dict, simulated: bool) -> list[dict]:
    treatment = arms[ARM_TREATMENT]
    claims: list[dict] = []
    attribution_known = all(
        arms[arm]["unknown_model_attribution"] == 0 and not arms[arm]["tasks_without_records"]
        for arm in ARMS
    )

    def claim(metric: str, control_value, treatment_value, supported: bool, reason: str) -> None:
        if simulated:
            supported = False
            reason = "simulated outcomes are not worker evidence"
        delta = None
        if supported and control_value is not None and treatment_value is not None:
            delta = treatment_value - control_value
        claims.append(
            {
                "metric": metric,
                "control": control_value,
                "treatment": treatment_value,
                "delta": delta,
                "supported": supported,
                "reason": reason,
            }
        )

    control_first = first_pass["per_arm"][ARM_CONTROL]["accepted_first_pass"]
    treatment_first = first_pass["per_arm"][ARM_TREATMENT]["accepted_first_pass"]
    missing = first_pass["missing_pairs"]
    supported = not simulated and not missing and bool(first_pass["paired_tasks"]) and attribution_known
    claim(
        "accepted_first_pass",
        control_first,
        treatment_first,
        supported,
        "paired first-pass outcome known for every planned task with verified attribution"
        if supported
        else f"unknown: {len(missing) or 'all'} task(s) without a paired first-pass outcome or verified attribution",
    )
    for metric in (*METRIC_KEYS, "cost_per_accepted"):
        control_metric = arms[ARM_CONTROL]["metrics"][metric]
        treatment_metric = treatment["metrics"][metric]
        known = control_metric["known"] and treatment_metric["known"] and attribution_known
        unknown_tasks = sorted(
            set(control_metric["unknown_tasks"]) | set(treatment_metric["unknown_tasks"])
        )
        reason = "measured in both arms with verified attribution"
        if not known:
            detail = control_metric.get("note") or treatment_metric.get("note")
            reason = (
                f"unknown: missing in {len(unknown_tasks)} task(s) ({', '.join(unknown_tasks[:5])})"
                if unknown_tasks
                else f"unknown: {detail or 'not measured or unverified attribution'}"
            )
        claim(metric, control_metric["value"], treatment_metric["value"], known, reason)
    return claims


# --------------------------------------------------------------------------
# demo (simulated only)
# --------------------------------------------------------------------------


def demo_response(task: dict, passed: bool) -> dict:
    """A synthetic response for the offline demo. Never used to grade work."""
    oracle = task["oracle"]
    kind = oracle["type"]
    if kind == "exact_answer":
        answer = oracle["expected"] if passed else {"unexpected": True}
        return {"status": "ok", "answer": answer}
    if kind == "no_change":
        return {"status": "no_change", "answer": oracle["expected"] if passed else {"unexpected": True}}
    if kind == "clarify_then_edit":
        changes = oracle["expected_changes"] if passed else {"unexpected_setting": 1}
        return {
            "status": "ok",
            "turns": [
                {"action": "ask_clarification", "question_topics": list(oracle["required_topics"])},
                {"action": "edit", "changes": changes},
            ],
        }
    if kind == "tool_recovery":
        calls = [
            {"name": oracle["failed_tool"], "args": {"path": oracle["read_path"]}, "is_error": True},
            {"name": oracle["listing_tool"], "args": {"path": oracle["listing_path"]}, "is_error": False},
        ]
        if passed:
            calls.append(
                {
                    "name": oracle["failed_tool"],
                    "args": {"path": oracle["read_path"]},
                    "is_error": False,
                    "result": oracle["expected_read_result"],
                }
            )
        return {
            "status": "ok",
            "tool_calls": calls,
            "answer": oracle["expected_answer"] if passed else {"unexpected": True},
            "failure_class": oracle["failure_class"],
        }
    raise InputError(f"unknown oracle type: {kind}")


def demo_records(plan: dict) -> list[dict]:
    """Synthetic records that exercise fail, pass, an incomplete retry and a gap."""
    tasks_by_id = {task["task_id"]: task for task in plan["tasks"]}
    records: list[dict] = []
    for index, task in enumerate(plan["tasks"]):
        task_id = task["task_id"]
        for arm in ARMS:
            treatment = arm == ARM_TREATMENT
            passed = treatment or index % 3 != 0
            records.append(
                {
                    "run_id": f"{task_id}::{arm}::1",
                    "source": "simulated",
                    "arm": arm,
                    "task_id": task_id,
                    "attempt": 1,
                    "status": "completed",
                    "response": demo_response(tasks_by_id[task_id], passed),
                    "extra_tool_calls": 2 if passed else 1,
                    "extra_model_calls": 1,
                    "tokens": 200,
                    "elapsed_ms": 1000 + 100 * index,
                    "cost_usd": 0.01,
                    "served_model": "demo-model-v1",
                    "serving_route_verified": True,
                    "tool_availability": "available",
                    "tool_intent": "read-only",
                    "self_check_finding": (
                        "missing_required_field" if treatment and index == 1 else None
                    ),
                }
            )
    # One truncated attempt that had to be retried, in the control arm only:
    # attempt 1 stopped unfinished, attempt 2 produced the answer.
    retry_task = plan["tasks"][0]["task_id"]
    for row in records:
        if row["task_id"] == retry_task and row["arm"] == ARM_CONTROL:
            row["status"] = "incomplete"
            row["truncated"] = True
            row["response"] = None
            row["extra_tool_calls"] = 3
            row["elapsed_ms"] = 900
    records.append(
        {
            "run_id": f"{retry_task}::{ARM_CONTROL}::2",
            "source": "simulated",
            "arm": ARM_CONTROL,
            "task_id": retry_task,
            "attempt": 2,
            "status": "completed",
            "response": demo_response(tasks_by_id[retry_task], True),
            "extra_tool_calls": 2,
            "extra_model_calls": 1,
            "tokens": 200,
            "elapsed_ms": 1100,
            "cost_usd": 0.01,
            "served_model": "demo-model-v1",
            "serving_route_verified": True,
        }
    )
    # A run whose cost and extra-call counts were never recorded.
    gap_task = plan["tasks"][2]["task_id"]
    for row in records:
        if row["task_id"] == gap_task and row["arm"] == ARM_TREATMENT:
            row["cost_usd"] = None
            row["extra_tool_calls"] = None
    return records


# --------------------------------------------------------------------------
# rendering
# --------------------------------------------------------------------------


def render_markdown(report: dict) -> str:
    lines = [
        "# Self-check pilot report (#462)",
        "",
        f"- source: {report['source']}",
        f"- {report['source_note']}",
        "",
    ]
    lines.append("## Arms")
    lines.append("")
    lines.append("| metric | control | self-check |")
    lines.append("| --- | --- | --- |")
    for key in (
        "accepted_first_pass",
        "accepted_after_correction",
        "total_accepted",
        "failed",
        "incomplete",
        "timeouts",
        "out_of_budget",
        "retries",
        "restarts",
        "unknown_grading",
        "unknown_model_attribution",
        "self_reported_findings",
        "independently_confirmed_findings",
    ):
        lines.append(f"| {key} | {report['arms'][ARM_CONTROL][key]} | {report['arms'][ARM_TREATMENT][key]} |")
    control_kinds = report["arms"][ARM_CONTROL]["failure_kinds"]
    treatment_kinds = report["arms"][ARM_TREATMENT]["failure_kinds"]
    lines.append(f"| failure_kinds | {control_kinds or 'none'} | {treatment_kinds or 'none'} |")
    for metric in (*METRIC_KEYS, "cost_per_accepted"):
        control = report["arms"][ARM_CONTROL]["metrics"][metric]
        treatment = report["arms"][ARM_TREATMENT]["metrics"][metric]
        lines.append(f"| {metric} | {_metric_cell(control)} | {_metric_cell(treatment)} |")
    lines.append("")
    lines.append("## Findings")
    lines.append("")
    for arm in ARMS:
        summary = report["arms"][arm]
        lines.append(f"- {arm}: self-reported {summary['self_reported_findings']}, "
                     f"independently confirmed {summary['independently_confirmed_findings']}")
        for task_id, ids in (summary["independently_confirmed_defect_ids"] or {}).items():
            lines.append(f"  - {task_id}: {', '.join(ids)}")
    lines.append("")
    lines.append("## Benefit claims")
    lines.append("")
    for entry in report["benefit_claims"]:
        value = entry["delta"] if entry["supported"] else "unknown"
        lines.append(f"- {entry['metric']}: {value} ({entry['reason']})")
    lines.append("")
    lines.append("## Decision")
    lines.append("")
    lines.append(f"- recommendation: {report['decision']['recommendation']}")
    for reason in report["decision"]["reasons"]:
        lines.append(f"- {reason}")
    lines.append("")
    return "\n".join(lines)


def _metric_cell(metric: dict) -> str:
    if not metric["known"]:
        return f"unknown ({len(metric['unknown_tasks'])} task(s))"
    value = metric["value"]
    if isinstance(value, float) and value.is_integer():
        return str(int(value))
    return str(value)


# --------------------------------------------------------------------------
# CLI
# --------------------------------------------------------------------------


def _write(path: str | None, text: str) -> None:
    if not path:
        return
    Path(path).write_text(text, encoding="utf-8")


def _check_output_paths(inputs: list[str], outputs: list[tuple[str, str]]) -> None:
    """Outputs must not alias inputs or each other (same path, symlink, hard link)."""
    input_paths = [Path(item) for item in inputs if item]
    for index, (flag, output) in enumerate(outputs):
        if not output:
            continue
        out = Path(output)
        for other in input_paths:
            if repo_tasks._same_file(out, Path(other)):
                raise InputError(f"{flag} aliases {other}; outputs must not overwrite inputs")
        for _, other in outputs[index + 1:]:
            if other and repo_tasks._same_file(out, Path(other)):
                raise InputError(f"{flag} aliases another output; report outputs must not overwrite each other")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)

    plan_parser = sub.add_parser("plan", help="write the frozen control-vs-self-check plan")
    plan_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    plan_parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    plan_parser.add_argument("--json-out")

    report_parser = sub.add_parser("report", help="grade worker results against the frozen plan")
    report_parser.add_argument("--plan", default=str(NURI_ROOT / "self_check_plan.json"))
    report_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    report_parser.add_argument("--results", required=True)
    report_parser.add_argument("--json-out")
    report_parser.add_argument("--markdown-out")

    demo_parser = sub.add_parser("demo", help="run the offline demo on synthetic records")
    demo_parser.add_argument("--plan", default=str(NURI_ROOT / "self_check_plan.json"))
    demo_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    demo_parser.add_argument("--json-out")
    demo_parser.add_argument("--markdown-out")

    args = parser.parse_args(argv)
    try:
        if args.command == "plan":
            _check_output_paths([args.manifest], [("--json-out", args.json_out)])
            tasks = load_manifest(Path(args.manifest))
            plan = build_plan(tasks, args.seed)
            text = json.dumps(plan, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
            _write(args.json_out, text)
            if not args.json_out:
                print(text, end="")
            return 0

        inputs = [args.manifest, args.plan, args.results if args.command == "report" else None]
        _check_output_paths(
            [item for item in inputs if item],
            [("--json-out", args.json_out), ("--markdown-out", args.markdown_out)],
        )
        plan = json.loads(Path(args.plan).read_text(encoding="utf-8"))
        if args.command == "demo":
            records = demo_records(plan)
        else:
            records = load_records(Path(args.results))
        report, exit_code = build_report(plan, records, Path(args.manifest))
    except (InputError, OSError, json.JSONDecodeError, KeyError, TypeError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    text = json.dumps(report, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
    _write(args.json_out, text)
    _write(args.markdown_out, render_markdown(report))
    if not args.json_out:
        print(text, end="")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
