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
the decision fails closed (insufficient evidence or inconclusive), 1 input
error.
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

# paired_report works on two task classes; the pilot keeps three difficulty
# labels and maps them for the reuse only. The per-difficulty table in the
# report is always computed from the pilot's own labels.
CLASS_OF_DIFFICULTY = {"easy": "simple", "medium": "difficult", "hard": "difficult"}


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
        families.setdefault(task["family"], set()).add(task["variant"])
    for family, variants in sorted(families.items()):
        if variants != set(VARIANTS):
            raise InputError(f"family {family} must carry variants A and B")
    return tasks


def _acceptance_checks(task: dict) -> list[str]:
    """The acceptance check names for a task, read from the reused oracle."""
    result = repo_tasks.evaluate_response(task, {})
    return [check["name"] for check in result.get("checks", [])]


def _compose_brief(body: str, output_format: str, arm: str) -> str:
    brief = f"{body}\n\nRequested output format: {output_format}"
    if arm == ARM_TREATMENT:
        brief = f"{brief}\n\n{SELF_CHECK_INSTRUCTION}"
    return brief


def _brief(task: dict, arm: str) -> str:
    fixture = task["_fixture_data"]
    return _compose_brief(fixture["prompt"].strip(), fixture["output_format"].strip(), arm)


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
        control_brief = _compose_brief(prompt_body, output_format, ARM_CONTROL)
        treatment_brief = _compose_brief(prompt_body, output_format, ARM_TREATMENT)
        plan_tasks.append(
            {
                "task_id": task["id"],
                "family": task["family"],
                "variant": task["variant"],
                "difficulty": task["difficulty"],
                "category": task["category"],
                "fixture": task["fixture"],
                "required_behavior": task["required_behavior"],
                "failure_mode": task["failure_mode"],
                "prompt_body": prompt_body,
                "requested_output_format": output_format,
                "acceptance_checks": _acceptance_checks(task),
                "oracle_type": task["oracle"]["type"],
                "oracle": task["oracle"],
                "oracle_digest": _digest(task["oracle"]),
                "brief_diff_is_self_check_only": (
                    treatment_brief == f"{control_brief}\n\n{SELF_CHECK_INSTRUCTION}"
                ),
            }
        )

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

    return {
        "schema": PLAN_SCHEMA,
        "issue": 462,
        "provenance": "synthetic-authored-v1",
        "seed": seed,
        "arms": {"control": ARM_CONTROL, "treatment": ARM_TREATMENT},
        "self_check_instruction": SELF_CHECK_INSTRUCTION,
        "limits": LIMITS,
        "freeze": {
            "note": (
                "Frozen before assignment: the acceptance checks, the difficulty labels, the requested "
                "output format and the prompt bodies are digested here. Both arms run every task with "
                "the same checks and the same requested output format."
            ),
            "difficulty_labels": {"digest": _digest(difficulty_labels), "labels": difficulty_labels},
            "acceptance_checks": {"digest": _digest(acceptance_checks), "checks": acceptance_checks},
            "requested_output_format": {"digest": _digest(output_formats), "formats": output_formats},
            "prompt_bodies": {"digest": _digest(prompt_bodies), "bodies": prompt_bodies},
        },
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
                "alternates over the plan, so neither arm owns the early or the late slot."
            ),
        },
        "tasks": plan_tasks,
        "runs": runs,
        "notes": [
            "The treatment arm differs from the control arm by exactly one appended sentence.",
            "The requested output format is byte-identical in both arms and in every variant.",
            "This plan authorizes no live run, no serving change and no score update.",
        ],
    }


# --------------------------------------------------------------------------
# worker results
# --------------------------------------------------------------------------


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
        records.append(_validate_record(row, lineno))
    if not records:
        raise InputError("no run records found")
    sources = {record["source"] for record in records}
    if len(sources) > 1:
        raise InputError(
            "records mix simulated and worker results; simulated outcomes never join real worker evidence"
        )
    return records


def _validate_record(row: dict, lineno: int) -> dict:
    where = f"line {lineno}"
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
    for field in ("extra_tool_calls", "extra_model_calls"):
        record[field] = _optional_int(record.get(field), f"{where}: {field}")
    for field in ("elapsed_ms", "cost_usd"):
        value = _number(record.get(field))
        if value is not None and value < 0:
            raise InputError(f"{where}: {field} must be >= 0 or null")
        record[field] = value
    served_model = record.get("served_model")
    if served_model is not None and (not isinstance(served_model, str) or not served_model.strip()):
        raise InputError(f"{where}: served_model must be a nonempty string or null")
    response = record.get("response")
    if response is not None and not isinstance(response, dict):
        raise InputError(f"{where}: response must be an object or absent")
    record["source"] = source
    record["arm"] = arm
    record["task_id"] = task_id
    record["attempt"] = attempt
    record["status"] = status
    record["failure_kind"] = failure_kind
    record["truncated"] = bool(record.get("truncated"))
    record["run_id"] = record.get("run_id") or f"{task_id}::{arm}::{attempt}"
    return record


# --------------------------------------------------------------------------
# grading (reused #385 oracles)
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
    """Grade one record with the shared oracle. None means unknown grading."""
    response = record.get("response")
    if not isinstance(response, dict):
        return None
    try:
        result = repo_tasks.evaluate_response(_grader_task(task), response)
    except (repo_tasks.InvalidSubmission, ValueError, KeyError):
        return None
    return bool(result["passed"])


def _first_pass_outcome(task: dict, record: dict | None) -> bool | None:
    """First-pass acceptance: a truncated or failed attempt is not accepted."""
    if record is None:
        return None
    if record["status"] != "completed":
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


def _arm_summary(
    plan: dict,
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
    task_ids: list[str],
) -> dict:
    tasks = {task["task_id"]: task for task in plan["tasks"]}
    accepted_first_pass = 0
    accepted_after_correction = 0
    failed = 0
    incomplete = 0
    timeouts = 0
    unknown_grading = 0
    retries = 0
    findings_confirmed = 0
    findings_unconfirmed = 0
    unknown_attribution = 0
    missing_records: list[str] = []
    metric_values: dict[str, list[float]] = {"extra_tool_calls": [], "extra_model_calls": [], "elapsed_ms": [], "cost_usd": []}
    metric_unknown: dict[str, list[str]] = {key: [] for key in metric_values}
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
        first_pass_grade = _first_pass_outcome(tasks[task_id], first)
        final_grade = _grade(tasks[task_id], final)
        if first_pass_grade is True:
            accepted_first_pass += 1
        elif final_grade is True and final.get("status") == "completed":
            accepted_after_correction += 1
        elif final.get("status") == "incomplete" or final.get("truncated"):
            incomplete += 1
        elif final.get("status") == "timeout":
            timeouts += 1
        else:
            failed += 1
        if final_grade is None:
            unknown_grading += 1
        if final.get("served_model") in (None, ""):
            unknown_attribution += 1
        finding = final.get("self_check_finding")
        if isinstance(finding, str) and finding.strip():
            if final_grade is True:
                findings_confirmed += 1
            else:
                findings_unconfirmed += 1
        for key in metric_values:
            value = final.get(key)
            if value is None:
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
    for key, values in metric_values.items():
        unknown = sorted(set(metric_unknown[key]))
        total = sum(values) if values and not unknown else None
        if total is not None and key in ("extra_tool_calls", "extra_model_calls"):
            total = int(total)
        metrics[key] = {
            "value": total,
            "known": not unknown and bool(values),
            "unknown_tasks": unknown,
        }

    return {
        "arm": arm,
        "tasks_planned": len(task_ids),
        "tasks_with_records": len(task_ids) - len(missing_records),
        "tasks_without_records": sorted(missing_records),
        "accepted_first_pass": accepted_first_pass,
        "accepted_after_correction": accepted_after_correction,
        "failed": failed,
        "incomplete": incomplete,
        "timeouts": timeouts,
        "retries": retries,
        "unknown_grading": unknown_grading,
        "unknown_model_attribution": unknown_attribution,
        "self_check_findings_confirmed": findings_confirmed if arm == ARM_TREATMENT else None,
        "self_check_findings_unconfirmed": findings_unconfirmed if arm == ARM_TREATMENT else None,
        "self_check_findings_note": (
            None if arm == ARM_TREATMENT else "the control arm has no self-check step to catch defects"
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

    A task whose first attempt lacks a measurement (cost, elapsed time or a
    served model) cannot become a row: it stays a missing pair, which is how
    the reused decision rules fail closed instead of guessing.
    """
    rows: list[dict] = []
    missing: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        records = grouped.get((arm, task_id), [])
        first = _first(records)
        if first is None:
            missing.append(task_id)
            continue
        if first.get("cost_usd") is None or first.get("elapsed_ms") is None:
            missing.append(task_id)
            continue
        served_model = first.get("served_model")
        if not isinstance(served_model, str) or not served_model.strip():
            missing.append(task_id)
            continue
        grade = _grade(tasks_by_id[task_id], first)
        status, failure_kind = _paired_status(first, grade)
        row = {
            "task_id": task_id,
            "policy": arm,
            "trial": 0,
            "status": status,
            "first_pass": status == "success" and grade is True,
            "elapsed_ms": first["elapsed_ms"],
            "corrections": max(0, len(records) - 1),
            "cost_usd": first["cost_usd"],
            "served_model": served_model,
            "issue_id": task["family"],
            "task_class": CLASS_OF_DIFFICULTY[task["difficulty"]],
            "domain": task["category"],
        }
        if status == "failed":
            row["failure_kind"] = failure_kind
        rows.append(row)
    return rows, sorted(missing)


def _paired_status(record: dict, grade: bool | None) -> tuple[str, str]:
    status = record["status"]
    if status == "completed":
        if grade is True:
            return "success", ""
        if grade is False:
            return "failed", "wrong_answer"
        return "failed", "measurement"
    if status == "incomplete":
        return "unfinished", ""
    if status == "timeout":
        return "timeout", ""
    return "failed", record.get("failure_kind") or "measurement"


# --------------------------------------------------------------------------
# report
# --------------------------------------------------------------------------


def build_report(plan: dict, records: list[dict]) -> tuple[dict, int]:
    if plan.get("schema") != PLAN_SCHEMA:
        raise InputError(f"plan schema must be {PLAN_SCHEMA}")
    if not records:
        raise InputError("no run records found")
    source = records[0]["source"]
    sources = {record.get("source") for record in records}
    if sources - set(SOURCES):
        raise InputError(f"record source must be one of {list(SOURCES)}")
    if len(sources) > 1:
        raise InputError(
            "records mix simulated and worker results; simulated outcomes never join real worker evidence"
        )
    tasks_by_id = {task["task_id"]: task for task in plan["tasks"]}
    unknown_task = sorted({record["task_id"] for record in records} - set(tasks_by_id))
    if unknown_task:
        raise InputError(f"records reference tasks outside the plan: {unknown_task}")
    seen: set[tuple[str, str, int]] = set()
    for record in records:
        key = (record["arm"], record["task_id"], record["attempt"])
        if key in seen:
            raise InputError(f"duplicate attempt {key}; a task is never counted twice")
        seen.add(key)
    grouped = _pair_index(records)
    task_ids = [task["task_id"] for task in plan["tasks"]]

    arms = {arm: _arm_summary(plan, grouped, arm, task_ids) for arm in ARMS}
    by_difficulty = {}
    for difficulty in DIFFICULTIES:
        ids = [task["task_id"] for task in plan["tasks"] if task["difficulty"] == difficulty]
        by_difficulty[difficulty] = {arm: _arm_summary(plan, grouped, arm, ids) for arm in ARMS}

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

    first_pass = _descriptive_first_pass(plan, grouped, tasks_by_id)
    claims = _benefit_claims(arms, first_pass)

    if source == "simulated":
        recommendation = "simulated_demo_no_conclusion"
        reasons = ["simulated outcomes are not worker evidence; no benefit is claimed"] + reasons
    else:
        recommendation = {
            "promote_candidate": "candidate_ahead_on_paired_evidence",
            "no_change": "no_measurable_gain",
            "insufficient_evidence": "insufficient_evidence",
            "inconclusive": "inconclusive",
        }.get(decision, "insufficient_evidence")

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
            "seed": plan.get("seed"),
            "tasks": len(plan["tasks"]),
            "runs_planned": len(plan.get("runs", [])),
            "freeze": plan.get("freeze", {}).get("note"),
            "difficulty_digest": plan.get("freeze", {}).get("difficulty_labels", {}).get("digest"),
            "acceptance_check_digest": plan.get("freeze", {}).get("acceptance_checks", {}).get("digest"),
            "output_format_digest": plan.get("freeze", {}).get("requested_output_format", {}).get("digest"),
        },
        "arms": arms,
        "by_difficulty": by_difficulty,
        "paired": {
            "pairs": comparison.pairs,
            "missing_control": control_missing,
            "missing_treatment": treatment_missing,
            "missing_note": (
                "A task without a first attempt, or without cost, elapsed time and a served model, "
                "cannot be paired. Missing pairs fail the decision closed."
            ),
            "mean_diff": comparison.mean_diff,
            "ci95": list(comparison.ci95),
            "first_pass_diff": comparison.first_pass_diff,
            "first_pass_ci95": list(comparison.first_pass_ci95),
            "verdict": comparison.verdict,
            "reasons": comparison.reasons,
            "margins": {"reliability": 0.0, "quality": 0.0},
            "margins_note": "the pilot tolerates no regression; any negative class or arm delta fails closed",
            "by_class": comparison.by_class,
        },
        "descriptive_first_pass": first_pass,
        "benefit_claims": claims,
        "decision": {
            "recommendation": recommendation,
            "paired_report_decision": decision,
            "reasons": reasons,
            "note": (
                "The report recommends nothing. Adopting a self-check brief needs a separate, bounded "
                "opt-in and a live benchmark; a pilot signal is not adoption."
            ),
        },
        "limits": plan.get("limits", LIMITS),
        "notes": [
            "Difficulty, tool availability and tool intent are reported as separate dimensions.",
            "Unknown measurements stay unknown; they are never read as zero and never as a win.",
        ],
    }
    exit_code = 0 if decision in ("promote_candidate", "no_change") else 2
    if source == "simulated":
        exit_code = 0
    return report, exit_code


def _descriptive_first_pass(
    plan: dict, grouped: dict[tuple[str, str], list[dict]], tasks_by_id: dict[str, dict]
) -> dict:
    """First-pass accounting over every task, independent of the cost fields."""
    per_arm: dict[str, dict] = {}
    for arm in ARMS:
        accepted = 0
        unknown = 0
        for task in plan["tasks"]:
            task_id = task["task_id"]
            records = grouped.get((arm, task_id), [])
            first = _first(records)
            grade = _first_pass_outcome(tasks_by_id[task_id], first)
            if grade is None:
                unknown += 1
                continue
            accepted += 1 if grade is True else 0
        per_arm[arm] = {"accepted_first_pass": accepted, "unknown_first_pass_outcome": unknown}

    diffs: list[float] = []
    clusters: dict[str, list[float]] = {}
    missing: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        grades = {}
        for arm in ARMS:
            records = grouped.get((arm, task_id), [])
            first = _first(records)
            grades[arm] = _first_pass_outcome(tasks_by_id[task_id], first)
        if grades[ARM_CONTROL] is None or grades[ARM_TREATMENT] is None:
            missing.append(task_id)
            continue
        diff = (1.0 if grades[ARM_TREATMENT] else 0.0) - (1.0 if grades[ARM_CONTROL] else 0.0)
        diffs.append(diff)
        clusters.setdefault(task["family"], []).append(diff)
    ci = paired_report.cluster_bootstrap_ci(
        clusters, BOOTSTRAP_REPLICATES, int(plan.get("seed", DEFAULT_SEED))
    )
    return {
        "per_arm": per_arm,
        "paired_tasks": len(diffs),
        "missing_pairs": missing,
        "mean_first_pass_diff": (statistics.fmean(diffs) if diffs else None),
        "ci95": [ci[1], ci[2]] if diffs else None,
        "note": (
            "Descriptive accounting over the frozen plan. A missing pair or an unknown grade keeps the "
            "comparison inconclusive; no benefit is claimed from it."
        ),
    }


def _benefit_claims(arms: dict, first_pass: dict) -> list[dict]:
    control = arms[ARM_CONTROL]
    treatment = arms[ARM_TREATMENT]
    claims: list[dict] = []

    def claim(metric: str, control_value, treatment_value, supported: bool, reason: str) -> None:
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
    supported = not missing and first_pass["paired_tasks"] > 0
    claim(
        "accepted_first_pass",
        control_first,
        treatment_first,
        supported,
        "paired first-pass outcome known for every planned task"
        if supported
        else f"unknown: {len(missing)} task(s) without a paired first-pass outcome",
    )
    for metric in ("extra_tool_calls", "extra_model_calls", "elapsed_ms", "cost_usd"):
        control_metric = control["metrics"][metric]
        treatment_metric = treatment["metrics"][metric]
        known = control_metric["known"] and treatment_metric["known"]
        unknown_tasks = sorted(set(control_metric["unknown_tasks"]) | set(treatment_metric["unknown_tasks"]))
        claim(
            metric,
            control_metric["value"],
            treatment_metric["value"],
            known,
            "measured in both arms"
            if known
            else f"unknown: missing in {len(unknown_tasks)} task(s) ({', '.join(unknown_tasks[:5])})",
        )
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
            record = {
                "run_id": f"{task_id}::{arm}::1",
                "source": "simulated",
                "arm": arm,
                "task_id": task_id,
                "attempt": 1,
                "status": "completed",
                "response": demo_response(tasks_by_id[task_id], passed),
                "extra_tool_calls": 2 if passed else 1,
                "extra_model_calls": 1,
                "elapsed_ms": 1000 + 100 * index,
                "cost_usd": 0.01,
                "served_model": "demo-model-v1",
                "tool_availability": "available",
                "tool_intent": "read-only",
            }
            if treatment and index == 1:
                # A self-check that found a real defect before the answer.
                record["self_check_finding"] = "missing_required_field"
            records.append(record)
    # One truncated attempt that had to be retried, in the control arm only:
    # attempt 1 stopped unfinished, attempt 2 produced the answer.
    retry_task = plan["tasks"][0]["task_id"]
    for record in records:
        if record["task_id"] == retry_task and record["arm"] == ARM_CONTROL:
            record["status"] = "incomplete"
            record["truncated"] = True
            record["response"] = None
            record["extra_tool_calls"] = 3
            record["elapsed_ms"] = 900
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
            "elapsed_ms": 1100,
            "cost_usd": 0.01,
            "served_model": "demo-model-v1",
        }
    )
    # A run whose cost and extra-call counts were never recorded.
    gap_task = plan["tasks"][2]["task_id"]
    for record in records:
        if record["task_id"] == gap_task and record["arm"] == ARM_TREATMENT:
            record["cost_usd"] = None
            record["extra_tool_calls"] = None
    return records


# --------------------------------------------------------------------------
# rendering
# --------------------------------------------------------------------------


def render_markdown(report: dict) -> str:
    lines = ["# Self-check pilot report (#462)", "", f"- source: {report['source']}", f"- {report['source_note']}", ""]
    lines.append("## Arms")
    lines.append("")
    lines.append("| metric | control | self-check |")
    lines.append("| --- | --- | --- |")
    for key in (
        "accepted_first_pass",
        "accepted_after_correction",
        "failed",
        "incomplete",
        "retries",
        "unknown_grading",
        "unknown_model_attribution",
    ):
        lines.append(f"| {key} | {report['arms'][ARM_CONTROL][key]} | {report['arms'][ARM_TREATMENT][key]} |")
    for metric in ("extra_tool_calls", "extra_model_calls", "elapsed_ms", "cost_usd"):
        control = report["arms"][ARM_CONTROL]["metrics"][metric]
        treatment = report["arms"][ARM_TREATMENT]["metrics"][metric]
        lines.append(
            f"| {metric} | {_metric_cell(control)} | {_metric_cell(treatment)} |"
        )
    lines.append("")
    lines.append("## Benefit claims")
    lines.append("")
    for claim in report["benefit_claims"]:
        value = claim["delta"] if claim["supported"] else "unknown"
        lines.append(f"- {claim['metric']}: {value} ({claim['reason']})")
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


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="command", required=True)

    plan_parser = sub.add_parser("plan", help="write the frozen control-vs-self-check plan")
    plan_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    plan_parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    plan_parser.add_argument("--json-out")

    report_parser = sub.add_parser("report", help="grade worker results against the frozen plan")
    report_parser.add_argument("--plan", default=str(NURI_ROOT / "self_check_plan.json"))
    report_parser.add_argument("--results", required=True)
    report_parser.add_argument("--json-out")
    report_parser.add_argument("--markdown-out")

    demo_parser = sub.add_parser("demo", help="run the offline demo on synthetic records")
    demo_parser.add_argument("--plan", default=str(NURI_ROOT / "self_check_plan.json"))
    demo_parser.add_argument("--json-out")
    demo_parser.add_argument("--markdown-out")

    args = parser.parse_args(argv)
    try:
        if args.command == "plan":
            tasks = load_manifest(Path(args.manifest))
            plan = build_plan(tasks, args.seed)
            text = json.dumps(plan, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
            _write(args.json_out, text)
            if not args.json_out:
                print(text, end="")
            return 0

        plan = json.loads(Path(args.plan).read_text(encoding="utf-8"))
        if args.command == "demo":
            records = demo_records(plan)
        else:
            records = load_records(Path(args.results))
        report, exit_code = build_report(plan, records)
    except (InputError, OSError, json.JSONDecodeError, KeyError, ValueError) as exc:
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
