#!/usr/bin/env python3
"""Offline five-arm plan and report for the #456 reply-guidance measurement.

The question #456 asks: does the opt-in reply guidance (action-first, terse,
minimal changes, and all combined) change a coding turn on Auto, at the same
model and budget, or does it only add input tokens? This module freezes that
comparison and reports on recorded results. It runs nothing, calls no model or
API, executes no candidate code and changes no serving default.

It is deliberately not a new runner. It reuses the offline machinery already in
this directory:

* ``repo_tasks.py`` (#385) owns the task schema and the executable, data-only
  acceptance oracles. Every arm is graded by the same ``evaluate_response``.
* ``paired_report.py`` (#436) owns the paired statistics and the fail-closed
  decision rules. Each guided arm is compared against ``off`` by
  ``summarize_arm``/``compare``/``decide`` with unknown costs, missing pairs
  and unclassified failures failing closed exactly as they do there.
* ``auto_worker_report.py`` (#405) owns the correction/attribution vocabulary
  reused here: ``fix_rounds`` (``fresh_worker``/``reviewer``), the
  ``single_model``/``fallback``/``switched_models``/``unknown`` attribution
  names and ``classify_turn`` over the router-reported turn attempts.

What this module adds is the guidance-specific measurement: five arms, the
exact fragment text frozen per arm (pinned to the Go source by the unit tests),
strict-format and non-Auto suppression parity, scripted upstream-failure and
model-switch rows, successful tool use, compliance respondents and the added
input overhead of the fragments.

Boundaries:

* No network call, no model or API call, no candidate code is executed.
* No production, serving-default or global-guidance change.
* Every number the inputs do not carry is reported as unknown, never as zero
  and never as a win for either arm.
* Simulated outcomes are never mixed with worker results and never support a
  claim. The report recommends nothing; a live run needs a separate, bounded
  opt-in.

Usage (system interpreter, standard library only):

    python3 bench/nuri/reply_guidance_plan.py plan \
        --manifest bench/nuri/reply_guidance_tasks.json \
        --json-out bench/nuri/reply_guidance_plan.json

    python3 bench/nuri/reply_guidance_plan.py report \
        --plan bench/nuri/reply_guidance_plan.json \
        --results /tmp/results.jsonl \
        --json-out /tmp/reply_guidance_report.json \
        --markdown-out /tmp/reply_guidance_report.md

    python3 bench/nuri/reply_guidance_plan.py demo \
        --json-out /tmp/reply_guidance_demo.json

Exit codes: 0 report produced with a settled result (or a simulated demo), 2
report produced but the decision fails closed (insufficient evidence,
inconclusive or reject_regression), 1 input error.
"""

from __future__ import annotations

import argparse
import json
import random
import sys
from hashlib import sha256
from pathlib import Path
from typing import Any

NURI_ROOT = Path(__file__).resolve().parent
if str(NURI_ROOT) not in sys.path:
    sys.path.insert(0, str(NURI_ROOT))

import auto_worker_report  # noqa: E402  (local module, reused attribution vocabulary)
import paired_report  # noqa: E402  (local module, reused statistics and decision rules)
import repo_tasks  # noqa: E402  (local module, reused acceptance oracles)

PLAN_SCHEMA = "nuri_reply_guidance_plan_v1"
REPORT_SCHEMA = "nuri_reply_guidance_report_v1"
ISSUE = 456

ARM_OFF = "off"
ARM_ACTION_FIRST = "action_first"
ARM_TERSE = "terse"
ARM_MINIMAL_CHANGES = "minimal_changes"
ARM_COMBINED = "combined"
ARMS = (ARM_OFF, ARM_ACTION_FIRST, ARM_TERSE, ARM_MINIMAL_CHANGES, ARM_COMBINED)
GUIDED_ARMS = ARMS[1:]

FRAGMENT_KEYS = (ARM_ACTION_FIRST, ARM_TERSE, ARM_MINIMAL_CHANGES)

# Exact fragment text, mirroring internal/translate/reply_guidance.go. The unit
# test test_fragments_match_go_source parses the Go source and fails on drift,
# so this table can never silently describe different text than the router
# appends.
FRAGMENTS = {
    ARM_ACTION_FIRST: (
        "Lead with the answer or the next action, before any preamble. For prose, use at most five "
        "short numbered steps and keep progress visible. When blocked, state the current state and one "
        "next step. Skip filler and restatement. Keep the requested language, complete answers, every "
        "explicit task requirement, every needed tool call and every safety check."
    ),
    ARM_TERSE: (
        "Use terse language that keeps every detail: short sentences, no filler, no restatement. Keep "
        "code, identifiers, commands, error text and exact values verbatim. Keep the requested "
        "language, complete answers, every explicit task requirement, every needed tool call and every "
        "safety check."
    ),
    ARM_MINIMAL_CHANGES: (
        "Change as little code as possible: prefer deleting or simplifying to adding, keep edits "
        "reversible and scoped to the request. Include the smallest check that would fail if the change "
        "breaks, and keep existing tests, style and checks intact. Keep the requested language, "
        "complete answers, every explicit task requirement, every needed tool call and every safety "
        "check."
    ),
}

ARM_FRAGMENT_KEYS = {
    ARM_OFF: (),
    ARM_ACTION_FIRST: (ARM_ACTION_FIRST,),
    ARM_TERSE: (ARM_TERSE,),
    ARM_MINIMAL_CHANGES: (ARM_MINIMAL_CHANGES,),
    ARM_COMBINED: FRAGMENT_KEYS,
}
ARM_FLAGS = {
    arm: {
        "reply_guidance_action_first": ARM_ACTION_FIRST in ARM_FRAGMENT_KEYS[arm],
        "reply_guidance_terse": ARM_TERSE in ARM_FRAGMENT_KEYS[arm],
        "reply_guidance_minimal_changes": ARM_MINIMAL_CHANGES in ARM_FRAGMENT_KEYS[arm],
    }
    for arm in ARMS
}

SCENARIOS = ("plain", "upstream_failure", "model_switch")
OUTPUT_MODES = ("text", "strict")
DIFFICULTIES = ("easy", "medium", "hard")
VARIANTS = ("A", "B")
SOURCES = ("simulated", "worker")
RUN_STATUSES = ("completed", "incomplete", "failed", "timeout")
FAILURE_KINDS = ("provider", "quota", "wrong_answer", "measurement")
COMPLIANCE = ("compliant", "violated", "unknown")
ATTRIBUTIONS = ("single_model", "fallback", "switched_models", "unknown")

DEFAULT_SEED = 456
DEFAULT_MANIFEST = NURI_ROOT / "reply_guidance_tasks.json"
BOOTSTRAP_REPLICATES = 500
MIN_PAIRS = 4
MIN_PAIRS_PER_CLASS = 2

# paired_report works on two task classes; the plan keeps three difficulty
# labels and maps them for the reuse only. The per-difficulty table in the
# report always uses the plan's own labels.
CLASS_OF_DIFFICULTY = {"easy": "simple", "medium": "difficult", "hard": "difficult"}

LIMITS = {
    "max_attempts_per_task": 2,
    "max_tool_calls": 8,
    "max_model_calls": 2,
    "max_wall_time_seconds": 240,
    "paid_passes": 1,
    "auto_retry_of_tools": False,
    "regeneration_after_streaming_starts": False,
    "second_paid_pass": False,
    "global_prompt_change": False,
}

# Fixture input keys that must never reach a worker brief: they would leak the
# answer, the difficulty label or bookkeeping.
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

REQUIRED_RECORD_KEYS = (
    "source",
    "arm",
    "task_id",
    "attempt",
    "status",
    "guidance_applied",
    "request_sha256",
    "upstream_attempts",
)
OPTIONAL_RECORD_KEYS = (
    "run_id",
    "failure_kind",
    "truncated",
    "response",
    "guidance_sha256",
    "served_model",
    "serving_route_verified",
    "measured_on_router",
    "compliance",
    "tool_calls",
    "tool_calls_ok",
    "input_tokens",
    "output_tokens",
    "guidance_input_tokens",
    "elapsed_ms",
    "cost_usd",
    "fix_rounds",
)
RECORD_KEYS = frozenset(REQUIRED_RECORD_KEYS) | frozenset(OPTIONAL_RECORD_KEYS)

UPSTREAM_ATTEMPT_KEYS = frozenset({"status", "model", "provider", "switch_reason", "fallback_from"})
MAX_UPSTREAM_ATTEMPTS = 4

# Per-attempt metrics summed into arm totals. Every one stays unknown when any
# attempt of a task did not record it.
METRIC_KEYS = (
    "input_tokens",
    "output_tokens",
    "guidance_input_tokens",
    "elapsed_ms",
    "cost_usd",
    "tool_calls",
    "tool_calls_ok",
)
FIX_ROUND_KEYS = ("fresh_worker", "reviewer")


class InputError(ValueError):
    """Raised for any malformed input; the CLI turns it into exit code 1."""


# --------------------------------------------------------------------------
# helpers
# --------------------------------------------------------------------------


def _digest(value: Any) -> str:
    payload = json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return sha256(payload.encode("utf-8")).hexdigest()[:16]


def _sha(text: str) -> str:
    return sha256(text.encode("utf-8")).hexdigest()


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


def fragment_text(arm: str) -> str:
    """The exact guidance text the router appends for an arm (empty for off)."""
    return "\n\n".join(FRAGMENTS[key] for key in ARM_FRAGMENT_KEYS[arm])


def fragment_digest(arm: str) -> str:
    return _sha(fragment_text(arm))


EMPTY_DIGEST = _sha("")


def is_alias(model: str) -> bool:
    """An Auto or router alias is a request name, never a verified serving model."""
    lowered = model.strip().lower()
    return (
        lowered == "auto"
        or lowered.startswith("auto-")
        or lowered.startswith("auto/")
        or lowered.startswith("auto_")
        or lowered.startswith("router-")
    )


# --------------------------------------------------------------------------
# manifest and plan
# --------------------------------------------------------------------------


def load_manifest(path: Path = DEFAULT_MANIFEST) -> list[dict]:
    """Load the task manifest with the #385 loader and check the plan fields."""
    path = Path(path)
    try:
        tasks = repo_tasks.load_tasks(path, path.resolve().parent)
    except (repo_tasks.InvalidSubmission, ValueError, OSError, RecursionError) as exc:
        raise InputError(f"invalid task manifest: {exc}") from exc
    families: dict[str, set[str]] = {}
    scenarios: set[str] = set()
    modes: set[str] = set()
    oracle_types: set[str] = set()
    for task in tasks:
        for field in ("family", "variant", "difficulty"):
            value = task.get(field)
            if not isinstance(value, str) or not value:
                raise InputError(f"incomplete task: {task['id']} (missing {field})")
        if task["difficulty"] not in DIFFICULTIES:
            raise InputError(f"unknown difficulty label: {task['id']}")
        if task["variant"] not in VARIANTS:
            raise InputError(f"unknown variant: {task['id']}")
        if task.get("output_mode") not in OUTPUT_MODES:
            raise InputError(f"task {task['id']} output_mode must be one of {list(OUTPUT_MODES)}")
        if task.get("scenario") not in SCENARIOS:
            raise InputError(f"task {task['id']} scenario must be one of {list(SCENARIOS)}")
        fixture = task.get("_fixture_data", {})
        if not isinstance(fixture.get("output_format"), str) or not fixture["output_format"].strip():
            raise InputError(f"fixture without a requested output format: {task['id']}")
        if not isinstance(fixture.get("input"), dict) or not fixture["input"]:
            raise InputError(f"fixture without input data: {task['id']}")
        families.setdefault(task["family"], set()).add(task["variant"])
        scenarios.add(task["scenario"])
        modes.add(task["output_mode"])
        oracle_types.add(task["oracle"]["type"])
    for family, variants in sorted(families.items()):
        if variants != set(VARIANTS):
            raise InputError(f"family {family} must carry variants A and B")
    # The plan must be able to measure every dimension the issue asks for.
    if len(families) < MIN_PAIRS_PER_CLASS:
        raise InputError(f"manifest needs at least {MIN_PAIRS_PER_CLASS} task families")
    for required in ("plain", "upstream_failure", "model_switch"):
        if required not in scenarios:
            raise InputError(f"manifest has no {required!r} task row")
    if "strict" not in modes or "text" not in modes:
        raise InputError("manifest needs both strict-format and plain-text tasks")
    if "tool_recovery" not in oracle_types:
        raise InputError("manifest needs a tool-recovery task to measure successful tool use")
    return tasks


def _grader_task(task: dict) -> dict:
    """The task fields repo_tasks.evaluate_response reads, from either shape."""
    return {
        "id": task.get("task_id", task.get("id")),
        "category": task["category"],
        "failure_mode": task["failure_mode"],
        "oracle": task["oracle"],
    }


def _acceptance_checks(task: dict) -> list[str]:
    result = repo_tasks.evaluate_response(_grader_task(task), {})
    return [check["name"] for check in result.get("checks", [])]


def brief(task: dict) -> str:
    """The user brief. Identical in every arm: only the router flags differ."""
    fixture = task["_fixture_data"]
    input_json = json.dumps(_sanitize_input(fixture["input"]), indent=2, sort_keys=True, ensure_ascii=False)
    return (
        f"{fixture['prompt'].strip()}\n\nInput:\n{input_json}\n\n"
        f"Requested output format: {fixture['output_format'].strip()}"
    )


def brief_completeness(task: dict, text: str) -> list[str]:
    """Check that a brief carries every fact the oracle needs."""
    oracle = task.get("oracle") or {}
    kind = oracle.get("type")
    missing: list[str] = []
    if kind in ("exact_answer", "no_change"):
        for leaf in _leaves(oracle.get("expected")):
            if str(leaf) not in text:
                missing.append(f"expected value {str(leaf)!r} missing from brief")
    elif kind == "clarify_then_edit":
        for field in oracle.get("expected_changes") or {}:
            if field not in text:
                missing.append(f"clarification field {field!r} missing from brief")
        for topic in oracle.get("required_topics") or []:
            if topic not in text:
                missing.append(f"clarification topic {topic!r} missing from brief")
    elif kind == "tool_recovery":
        for key in ("failed_tool", "listing_tool", "read_path", "listing_path", "failure_class"):
            value = oracle.get(key)
            if not isinstance(value, str) or value not in text:
                missing.append(f"tool recovery detail {key}={value!r} missing from brief")
    else:
        missing.append(f"no completeness rule for oracle {kind!r}")
    return missing


def _expected_upstream_attempts(task: dict) -> int:
    return 1 if task["scenario"] == "plain" else 2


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
    modes = {task["task_id"]: task["output_mode"] for task in plan_tasks}
    scenarios = {task["task_id"]: task["scenario"] for task in plan_tasks}
    fragments = {arm: {"digest": fragment_digest(arm), "text": fragment_text(arm)} for arm in ARMS}
    return {
        "difficulty_labels": {"digest": _digest(difficulty_labels), "labels": difficulty_labels},
        "acceptance_checks": {"digest": _digest(acceptance_checks), "checks": acceptance_checks},
        "requested_output_format": {"digest": _digest(output_formats), "formats": output_formats},
        "prompt_bodies": {"digest": _digest(prompt_bodies), "bodies": prompt_bodies},
        "brief_inputs": {"digest": _digest(inputs), "inputs": inputs},
        "output_modes": {"digest": _digest(modes), "modes": modes},
        "scenarios": {"digest": _digest(scenarios), "scenarios": scenarios},
        "guidance_fragments": {
            "digest": _digest({arm: block["text"] for arm, block in fragments.items()}),
            "arms": fragments,
        },
    }


def _arm_order(index: int) -> list[str]:
    """Rotate the five arms so every arm takes each order slot equally often."""
    shift = index % len(ARMS)
    return list(ARMS[shift:]) + list(ARMS[:shift])


def build_plan(tasks: list[dict], seed: int = DEFAULT_SEED) -> dict:
    """Build the frozen, deterministic five-arm plan."""
    ordered = sorted(tasks, key=lambda task: task["id"])
    rng = random.Random(seed)
    block_order = list(ordered)
    rng.shuffle(block_order)

    runs: list[dict] = []
    arm_first_counts = {arm: 0 for arm in ARMS}
    arm_first_by_difficulty: dict[str, dict[str, int]] = {
        difficulty: {arm: 0 for arm in ARMS} for difficulty in DIFFICULTIES
    }
    for position, task in enumerate(block_order):
        for slot, arm in enumerate(_arm_order(position)):
            if slot == 0:
                arm_first_counts[arm] += 1
                arm_first_by_difficulty[task["difficulty"]][arm] += 1
            runs.append(
                {
                    "run_id": f"{task['id']}::{arm}",
                    "arm": arm,
                    "task_id": task["id"],
                    "family": task["family"],
                    "variant": task["variant"],
                    "difficulty": task["difficulty"],
                    "output_mode": task["output_mode"],
                    "scenario": task["scenario"],
                    "order_index": len(runs),
                    "flags": ARM_FLAGS[arm],
                    "expected_guidance": fragment_text(arm),
                    "expected_guidance_digest": fragment_digest(arm),
                    "expected_guidance_applied": arm != ARM_OFF and task["output_mode"] == "text",
                    "expected_upstream_attempts": _expected_upstream_attempts(task),
                    "request_strict": task["output_mode"] == "strict",
                    "user_brief": brief(task),
                }
            )

    plan_tasks = []
    for task in ordered:
        fixture = task["_fixture_data"]
        prompt_body = fixture["prompt"].strip()
        text = brief(task)
        gaps = brief_completeness(task, text)
        if gaps:
            raise InputError(f"brief for {task['id']} is not solvable: {gaps}")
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
                "input": _sanitize_input(fixture["input"]),
                "requested_output_format": fixture["output_format"].strip(),
                "output_mode": task["output_mode"],
                "scenario": task["scenario"],
                "acceptance_checks": _acceptance_checks(task),
                "oracle_type": task["oracle"]["type"],
                "oracle": task["oracle"],
                "oracle_digest": _digest(task["oracle"]),
                "brief_completeness": gaps,
                "user_brief": text,
            }
        )

    freeze = _plan_digests(plan_tasks)
    freeze["note"] = (
        "Frozen before assignment: acceptance checks, difficulty labels, requested output format, "
        "prompt bodies, sanitized inputs, output modes, scenarios and the exact fragment text per arm "
        "are digested here. Every arm runs every task with the same brief, model and budget; only the "
        "router reply-guidance flags differ."
    )
    return {
        "schema": PLAN_SCHEMA,
        "issue": ISSUE,
        "provenance": "synthetic-authored-v1",
        "seed": seed,
        "arms": {
            arm: {
                "fragments": list(ARM_FRAGMENT_KEYS[arm]),
                "guidance_text": fragment_text(arm),
                "guidance_digest": fragment_digest(arm),
                "flags": ARM_FLAGS[arm],
            }
            for arm in ARMS
        },
        "fragments": dict(FRAGMENTS),
        "limits": LIMITS,
        "freeze": freeze,
        "balance": {
            "tasks": len(plan_tasks),
            "runs": len(runs),
            "arm_first_counts": arm_first_counts,
            "arm_first_by_difficulty": arm_first_by_difficulty,
            "tasks_per_arm": {arm: len(plan_tasks) for arm in ARMS},
            "user_brief_identical_across_arms": True,
            "note": (
                "Every task runs in every arm, so variant difficulty cancels out and the acceptance "
                "checks are literally the same executable check in all arms. The rotating arm order "
                "gives every arm each order slot equally often across the plan. Strict-format tasks "
                "carry the same request bytes in every arm because guidance is suppressed."
            ),
        },
        "tasks": plan_tasks,
        "runs": runs,
        "notes": [
            "The only difference between arms is the router reply-guidance flags; the user brief, "
            "model and budget are identical.",
            "Each brief carries the sanitized fixture input, never the oracle or a label.",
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
        differing = sorted(key for key in set(expected) | set(plan) if expected.get(key) != plan.get(key))
        raise InputError(
            "frozen plan does not match the manifest, seed and digests; differing sections: "
            + ", ".join(differing)
        )
    return plan


# --------------------------------------------------------------------------
# worker records
# --------------------------------------------------------------------------


def _label(value: Any) -> bool:
    """A short printable label; reuses the #405 label rule."""
    return auto_worker_report._label(value)


def _validate_upstream_attempts(value: Any, where: str) -> list[dict]:
    if not isinstance(value, list) or not 1 <= len(value) <= MAX_UPSTREAM_ATTEMPTS:
        raise InputError(f"{where}: upstream_attempts must be a list of 1..{MAX_UPSTREAM_ATTEMPTS} attempts")
    attempts: list[dict] = []
    for index, raw in enumerate(value):
        spot = f"{where}.upstream_attempts[{index}]"
        if not isinstance(raw, dict):
            raise InputError(f"{spot}: attempt must be an object")
        unknown = sorted(set(raw) - UPSTREAM_ATTEMPT_KEYS)
        if unknown:
            raise InputError(f"{spot}: unknown fields {unknown}")
        status = raw.get("status")
        if isinstance(status, bool) or not isinstance(status, int) or not 100 <= status <= 599:
            raise InputError(f"{spot}: status must be an HTTP status integer")
        for key in ("model", "provider"):
            if not _label(raw.get(key)):
                raise InputError(f"{spot}: {key} must be a short label")
        for key in ("switch_reason", "fallback_from"):
            if raw.get(key) is not None and not _label(raw.get(key)):
                raise InputError(f"{spot}: {key} must be a short label or null")
        attempts.append(
            {
                "status": status,
                "model": raw["model"],
                "provider": raw["provider"],
                "switch_reason": raw.get("switch_reason"),
                "fallback_from": raw.get("fallback_from"),
            }
        )
    return attempts


def _validate_compliance(value: Any, arm: str, where: str) -> dict:
    if value is None:
        return {}
    if not isinstance(value, dict):
        raise InputError(f"{where}: compliance must be an object or null")
    allowed = set(ARM_FRAGMENT_KEYS[arm])
    fragments: dict[str, str] = {}
    for key, verdict in value.items():
        if key not in allowed:
            raise InputError(
                f"{where}: compliance key {key!r} is not a fragment of arm {arm!r} "
                f"(allowed: {sorted(allowed)})"
            )
        if verdict is None:
            fragments[key] = "unknown"
        elif verdict in COMPLIANCE:
            fragments[key] = verdict
        else:
            raise InputError(f"{where}: compliance.{key} must be one of {list(COMPLIANCE)} or null")
    return fragments


def _validate_fix_rounds(value: Any, where: str) -> dict | None:
    if value is None:
        return None
    if not isinstance(value, dict):
        raise InputError(f"{where}: fix_rounds must be an object or null")
    unknown = sorted(set(value) - set(FIX_ROUND_KEYS))
    if unknown:
        raise InputError(f"{where}: fix_rounds has unknown keys {unknown}")
    rounds = {}
    for key in FIX_ROUND_KEYS:
        rounds[key] = _optional_int(value.get(key), f"{where}: fix_rounds.{key}")
        if rounds[key] is None:
            return None
    return rounds


def _validate_record(row: dict, where: str) -> dict:
    if not isinstance(row, dict):
        raise InputError(f"{where}: record must be an object")
    unknown = sorted(set(row) - RECORD_KEYS)
    if unknown:
        raise InputError(f"{where}: unknown record fields {unknown}")
    missing = sorted(set(REQUIRED_RECORD_KEYS) - set(row))
    if missing:
        raise InputError(f"{where}: missing record fields {missing}")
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
    attempt = record.get("attempt")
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
    for field in ("truncated", "serving_route_verified", "measured_on_router"):
        value = record.get(field, False)
        if not isinstance(value, bool):
            raise InputError(f"{where}: {field} must be a boolean")
        record[field] = value
    guidance_applied = record.get("guidance_applied")
    if not isinstance(guidance_applied, bool):
        raise InputError(f"{where}: guidance_applied must be a boolean")
    request_sha256 = record.get("request_sha256")
    if not isinstance(request_sha256, str) or len(request_sha256) < 16:
        raise InputError(f"{where}: request_sha256 must be a digest string")
    guidance_sha256 = record.get("guidance_sha256")
    if guidance_sha256 is not None and (not isinstance(guidance_sha256, str) or not guidance_sha256):
        raise InputError(f"{where}: guidance_sha256 must be a digest string or null")
    served_model = record.get("served_model")
    if served_model is not None and not _label(served_model):
        raise InputError(f"{where}: served_model must be a short label or null")
    if status == "completed" and served_model is None:
        raise InputError(f"{where}: a completed attempt needs a served_model")
    attempts = _validate_upstream_attempts(record.get("upstream_attempts"), where)
    response = record.get("response")
    if response is not None and not isinstance(response, dict):
        raise InputError(f"{where}: response must be an object or null")
    for field in ("tool_calls", "tool_calls_ok", "input_tokens", "output_tokens", "guidance_input_tokens"):
        record[field] = _optional_int(record.get(field), f"{where}: {field}")
    if (
        record["tool_calls"] is not None
        and record["tool_calls_ok"] is not None
        and record["tool_calls_ok"] > record["tool_calls"]
    ):
        raise InputError(f"{where}: tool_calls_ok cannot exceed tool_calls")
    for field in ("elapsed_ms", "cost_usd"):
        value = _number(record.get(field))
        if value is not None and value < 0:
            raise InputError(f"{where}: {field} must be >= 0 or null")
        record[field] = value
    record["fix_rounds"] = _validate_fix_rounds(record.get("fix_rounds"), where)
    record["compliance"] = _validate_compliance(record.get("compliance"), arm, where)
    record["source"] = source
    record["arm"] = arm
    record["task_id"] = task_id
    record["attempt"] = attempt
    record["status"] = status
    record["failure_kind"] = failure_kind
    record["guidance_applied"] = guidance_applied
    record["request_sha256"] = request_sha256
    record["guidance_sha256"] = guidance_sha256
    record["served_model"] = served_model
    record["upstream_attempts"] = attempts
    record["response"] = response
    record["run_id"] = record.get("run_id") or f"{task_id}::{arm}::{attempt}"
    return record


def load_records(path: Path) -> list[dict]:
    """Load run records (one JSON object per line) and validate their shape."""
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
        records.append(_validate_record(row, f"line {lineno}"))
    if not records:
        raise InputError("no run records found")
    _check_sources(records)
    return records


def _check_sources(records: list[dict]) -> str:
    sources = {record["source"] for record in records}
    if sources - set(SOURCES):
        raise InputError(f"record source must be one of {list(SOURCES)}")
    if len(sources) > 1:
        raise InputError(
            "records mix simulated and worker results; simulated outcomes never join real worker evidence"
        )
    return records[0]["source"]


# --------------------------------------------------------------------------
# grading and semantic checks
# --------------------------------------------------------------------------


def _grade(task: dict, record: dict) -> bool | None:
    """Grade one record with the shared #385 oracle. None means unknown grading."""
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
    if record["tool_calls"] is not None and record["tool_calls"] > limits["max_tool_calls"]:
        reasons.append("tool_calls_over_limit")
    wall_ms = limits["max_wall_time_seconds"] * 1000
    if record["elapsed_ms"] is not None and record["elapsed_ms"] > wall_ms:
        reasons.append("wall_time_over_limit")
    return reasons


def _turn_facts(record: dict) -> list[dict]:
    """Classify every router-reported upstream attempt with the #405 turn rule."""
    return [auto_worker_report.classify_turn(attempt, "auto") for attempt in record["upstream_attempts"]]


def attribution(record: dict) -> str:
    """Attribution over the served attempts, in the #405 vocabulary.

    Same classify_turn rule as #405, with one documented difference: a refused
    attempt that a scripted scenario expects (before a retry or a model switch)
    is not by itself unknown attribution, because the turn still carries a
    verified serving identity. A failed *final* attempt, or an unverified or
    alias identity, is unknown.
    """
    if not record["serving_route_verified"]:
        return "unknown"
    facts = _turn_facts(record)
    if any(fact["state"] == "unknown" for fact in facts):
        return "unknown"
    last = facts[-1]
    if last["state"] == "failed" or last["served"] is None:
        return "unknown"
    served_model = record["served_model"]
    if not isinstance(served_model, str) or is_alias(served_model):
        return "unknown"
    if last["served"]["model"] != served_model:
        return "unknown"
    if any(fact["state"] == "fallback" for fact in facts):
        return "fallback"
    served = {(fact["served"]["provider"], fact["served"]["model"]) for fact in facts if fact["served"]}
    return "switched_models" if len(served) > 1 else "single_model"


def _verified_serving_model(record: dict) -> str | None:
    """A served model counts only when the route is verified and is not an alias."""
    model = record.get("served_model")
    if not isinstance(model, str) or not model.strip():
        return None
    if not record.get("serving_route_verified"):
        return None
    if is_alias(model):
        return None
    return model.strip()


def _assess_record(task: dict, arm: str, record: dict) -> list[str]:
    """Semantic contradictions between a record and the frozen plan.

    These are not input-shape errors: they are measurement failures the report
    must surface (guidance leaked into a strict task, fragment text drift, an
    attempt billed after refusal, a scenario that did not happen). Each one
    makes the task a measurement failure so the reused decision fails closed.
    """
    violations: list[str] = []
    text_task = task["output_mode"] == "text"
    guided = arm != ARM_OFF
    expected_applied = guided and text_task
    if record["guidance_applied"] != expected_applied:
        violations.append(
            f"guidance_applied is {record['guidance_applied']} but the plan expects {expected_applied} "
            f"for arm {arm!r} on a {task['output_mode']} task"
        )
    digest = record["guidance_sha256"]
    if expected_applied:
        if digest != fragment_digest(arm):
            violations.append(
                f"guidance_sha256 does not match the frozen {arm!r} fragment text"
            )
    elif digest not in (None, EMPTY_DIGEST):
        violations.append("guidance text was present but the plan suppresses guidance for this arm/task")
    for key, verdict in record["compliance"].items():
        if verdict in ("compliant", "violated") and not record["guidance_applied"]:
            violations.append(f"compliance.{key} is {verdict!r} but guidance was not applied")
    scenario = task["scenario"]
    facts = _turn_facts(record)
    attempts = record["upstream_attempts"]
    if record["status"] == "failed":
        if not any(fact["state"] == "failed" for fact in facts):
            violations.append("a failed attempt has no failed upstream attempt")
        if record["cost_usd"] is not None and record["cost_usd"] > 0:
            violations.append("a refused attempt was billed; only the served turn may be debited")
        return violations
    if record["status"] != "completed":
        return violations
    last = facts[-1]
    if last["state"] not in ("served", "fallback") or last["served"] is None:
        violations.append("a completed attempt did not end on a served upstream attempt")
    if scenario == "plain":
        if len(attempts) != 1 or attempts[0]["status"] // 100 != 2:
            violations.append("a plain task must be served by exactly one 2xx upstream attempt")
    elif scenario == "model_switch":
        if len(attempts) < 2:
            violations.append("a model-switch task needs at least two upstream attempts")
        else:
            if attempts[0]["status"] // 100 == 2:
                violations.append("a model-switch task must start from a refused upstream attempt")
            if attempts[-1]["status"] // 100 != 2:
                violations.append("a model-switch task must end on a served upstream attempt")
            served_models = {a["model"] for a in attempts if a["status"] // 100 == 2}
            if len(served_models) < 2 and attempts[-1]["model"] == attempts[0]["model"]:
                violations.append("a model-switch task did not switch models")
            if facts[-1]["state"] != "fallback" and not attempts[-1].get("switch_reason"):
                violations.append("a model-switch task carries no fallback marker")
    elif scenario == "upstream_failure":
        if record["attempt"] > 1 and attempts[-1]["status"] // 100 != 2:
            violations.append("a retry attempt did not end on a served upstream attempt")
    if record["served_model"] is not None and last["served"] is not None:
        if record["served_model"] != last["served"]["model"]:
            violations.append("served_model does not match the last served upstream attempt")
    return violations


def _task_metrics(records: list[dict]) -> dict[str, dict]:
    """Per-task metric sums; unknown when any attempt of the task lacks the field."""
    metrics: dict[str, dict] = {}
    for key in METRIC_KEYS:
        values = [record[key] for record in records]
        if values and all(value is not None for value in values):
            total = sum(float(value) for value in values)
            if key in ("input_tokens", "output_tokens", "guidance_input_tokens", "tool_calls", "tool_calls_ok"):
                total = int(total)
            metrics[key] = {"value": total, "known": True}
        else:
            metrics[key] = {"value": None, "known": False}
    input_metric = metrics["input_tokens"]
    output_metric = metrics["output_tokens"]
    if input_metric["known"] and output_metric["known"]:
        metrics["total_tokens"] = {"value": input_metric["value"] + output_metric["value"], "known": True}
    else:
        metrics["total_tokens"] = {"value": None, "known": False}
    overhead = metrics["guidance_input_tokens"]
    if metrics["total_tokens"]["known"] and overhead["known"]:
        metrics["tokens_without_guidance_overhead"] = {
            "value": metrics["total_tokens"]["value"] - overhead["value"],
            "known": True,
        }
    else:
        metrics["tokens_without_guidance_overhead"] = {"value": None, "known": False}
    return metrics


def _task_outcome(task: dict, records: list[dict], violations: list[str], limits: dict) -> dict:
    """One task's outcome in one arm, after violations and budget rules."""
    first = records[0]
    final = records[-1]
    out_of_budget = any(_out_of_budget(record, limits) for record in records)
    truncated = any(record["truncated"] for record in records)
    measurement = bool(violations) or out_of_budget or truncated
    first_grade = _grade(task, first) if _attempt_succeeded(first) and not measurement else (
        False if measurement else None
    )
    final_grade = _grade(task, final) if _attempt_succeeded(final) and not measurement else (
        False if measurement else None
    )
    if measurement:
        status, failure_kind = "failed", "measurement"
    elif _attempt_succeeded(final) and final_grade is True:
        status, failure_kind = "success", ""
    elif _attempt_succeeded(final) and final_grade is False:
        status, failure_kind = "failed", "wrong_answer"
    elif _attempt_succeeded(final):
        status, failure_kind = "failed", "measurement"
    elif final["status"] == "failed":
        status, failure_kind = "failed", final["failure_kind"] or "measurement"
    elif final["status"] == "timeout":
        status, failure_kind = "timeout", ""
    else:
        status, failure_kind = "unfinished", ""
    accepted_first_pass = status == "success" and len(records) == 1
    accepted_after_correction = status == "success" and len(records) > 1
    unknown_grading = not measurement and _attempt_succeeded(final) and final_grade is None
    return {
        "status": status,
        "failure_kind": failure_kind,
        "first_grade": first_grade,
        "final_grade": final_grade,
        "accepted_first_pass": accepted_first_pass,
        "accepted_after_correction": accepted_after_correction,
        "out_of_budget": out_of_budget,
        "truncated": truncated,
        "unknown_grading": unknown_grading,
        "unknown_attribution": attribution(final) == "unknown",
        "over_budget_reasons": sorted({r for rec in records for r in _out_of_budget(rec, limits)}),
        "metrics": _task_metrics(records),
    }


def _paired_status(outcome: dict) -> tuple[str, str]:
    status = outcome["status"]
    if status == "success":
        return "success", ""
    if status == "failed":
        return "failed", outcome["failure_kind"] or "measurement"
    if status == "timeout":
        return "timeout", ""
    return "unfinished", ""


# --------------------------------------------------------------------------
# report
# --------------------------------------------------------------------------


def _validate_records(plan: dict, records: list[dict], where: str) -> tuple[list[dict], str]:
    tasks_by_id = {task["task_id"]: task for task in plan["tasks"]}
    normalized: list[dict] = []
    for index, row in enumerate(records):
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


def _grouped(records: list[dict]) -> dict[tuple[str, str], list[dict]]:
    grouped: dict[tuple[str, str], list[dict]] = {}
    for record in records:
        grouped.setdefault((record["arm"], record["task_id"]), []).append(record)
    for key in grouped:
        grouped[key].sort(key=lambda record: record["attempt"])
    return grouped


def _evaluate(plan: dict, grouped: dict[tuple[str, str], list[dict]]) -> tuple[dict, dict]:
    """Per arm/task outcome and violations, before aggregation."""
    limits = plan["limits"]
    outcomes: dict[tuple[str, str], dict] = {}
    violations: dict[tuple[str, str], list[str]] = {}
    for task in plan["tasks"]:
        for arm in ARMS:
            records = grouped.get((arm, task["task_id"]), [])
            if not records:
                continue
            found = [v for record in records for v in _assess_record(task, arm, record)]
            violations[(arm, task["task_id"])] = found
            outcomes[(arm, task["task_id"])] = _task_outcome(task, records, found, limits)
    return outcomes, violations


def _sum_metric(outcomes: dict[tuple[str, str], dict], arm: str, task_ids: list[str], key: str) -> dict:
    values: list[float] = []
    unknown: list[str] = []
    for task_id in task_ids:
        outcome = outcomes.get((arm, task_id))
        if outcome is None or not outcome["metrics"][key]["known"]:
            unknown.append(task_id)
            continue
        values.append(float(outcome["metrics"][key]["value"]))
    if unknown or not values:
        return {"value": None, "known": False, "unknown_tasks": sorted(unknown)}
    total = sum(values)
    if key in (
        "input_tokens",
        "output_tokens",
        "guidance_input_tokens",
        "total_tokens",
        "tokens_without_guidance_overhead",
        "tool_calls",
        "tool_calls_ok",
    ):
        total = int(total)
    return {"value": total, "known": True, "unknown_tasks": []}


def _compliance_summary(
    outcomes: dict[tuple[str, str], dict],
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
    task_ids: list[str],
) -> dict:
    keys = ARM_FRAGMENT_KEYS[arm]
    if not keys:
        return {
            "fragments": [],
            "compliant": 0,
            "violated": 0,
            "unknown": 0,
            "rate": None,
            "by_fragment": {},
            "note": "the off arm applies no guidance, so compliance is not applicable",
        }
    tally = {key: {"compliant": 0, "violated": 0, "unknown": 0} for key in keys}
    tasks_with_records = 0
    for task_id in task_ids:
        records = grouped.get((arm, task_id), [])
        if not records:
            continue
        tasks_with_records += 1
        final = records[-1]
        for key in keys:
            verdict = final["compliance"].get(key, "unknown")
            tally[key][verdict] += 1
    compliant = sum(item["compliant"] for item in tally.values())
    violated = sum(item["violated"] for item in tally.values())
    unknown = sum(item["unknown"] for item in tally.values())
    judged = compliant + violated
    by_fragment = {}
    for key in keys:
        item = tally[key]
        judged_key = item["compliant"] + item["violated"]
        by_fragment[key] = {
            **item,
            "rate": (item["compliant"] / judged_key) if judged_key else None,
        }
    return {
        "fragments": list(keys),
        "compliant": compliant,
        "violated": violated,
        "unknown": unknown,
        "rate": (compliant / judged) if judged else None,
        "judged": judged,
        "tasks_with_records": tasks_with_records,
        "by_fragment": by_fragment,
        "note": (
            "Compliance is an operator judgement of the recorded reply against the fragment, per "
            "fragment and on the final attempt. Unknown stays unknown and is never counted as "
            "compliant; an instruction is best effort, not enforcement."
        ),
    }


def _scenario_rows(
    plan: dict,
    outcomes: dict[tuple[str, str], dict],
    violations: dict[tuple[str, str], list[str]],
    grouped: dict[tuple[str, str], list[dict]],
) -> list[dict]:
    """Rows for the scripted upstream-failure and model-switch tasks."""
    rows: list[dict] = []
    for task in plan["tasks"]:
        if task["scenario"] == "plain":
            continue
        for arm in ARMS:
            records = grouped.get((arm, task["task_id"]), [])
            if not records:
                continue
            outcome = outcomes[(arm, task["task_id"])]
            digits = {record["guidance_sha256"] for record in records}
            models = [
                attempt["model"]
                for record in records
                for attempt in record["upstream_attempts"]
                if attempt["status"] // 100 == 2
            ]
            rows.append(
                {
                    "task_id": task["task_id"],
                    "arm": arm,
                    "scenario": task["scenario"],
                    "attempts": len(records),
                    "outcome": outcome["status"],
                    "failure_kind": outcome["failure_kind"] or None,
                    "served_models": sorted(set(models)),
                    "guidance_rebuilt_identically": len(digits) == 1,
                    "billed": sum(1 for record in records if (record["cost_usd"] or 0) > 0),
                    "refused_billed": sum(
                        1
                        for record in records
                        if record["status"] == "failed" and (record["cost_usd"] or 0) > 0
                    ),
                    "violations": violations.get((arm, task["task_id"]), []),
                }
            )
    return rows


def _strict_summary(
    plan: dict,
    outcomes: dict[tuple[str, str], dict],
    violations: dict[tuple[str, str], list[str]],
    grouped: dict[tuple[str, str], list[dict]],
) -> dict:
    """Strict-format parity: guidance suppressed and request bytes identical."""
    strict_tasks = [task for task in plan["tasks"] if task["output_mode"] == "strict"]
    issues: list[dict] = []
    per_task: list[dict] = []
    for task in strict_tasks:
        by_arm = {arm: grouped.get((arm, task["task_id"]), []) for arm in ARMS}
        digests = {
            record["request_sha256"]
            for arm_records in by_arm.values()
            for record in arm_records
        }
        arms_with_records = [arm for arm, arm_records in by_arm.items() if arm_records]
        parity = len(digests) <= 1
        for arm in arms_with_records:
            for message in violations.get((arm, task["task_id"]), []):
                issues.append({"task_id": task["task_id"], "arm": arm, "violation": message})
        if not parity:
            issues.append(
                {
                    "task_id": task["task_id"],
                    "arm": None,
                    "violation": "strict-format task request bytes differ across arms",
                }
            )
        accepted = {
            arm: 1 if by_arm[arm] and outcomes[(arm, task["task_id"])]["status"] == "success" else 0
            for arm in ARMS
        }
        per_task.append(
            {
                "task_id": task["task_id"],
                "arms_with_records": sorted(arms_with_records),
                "request_bytes_identical": parity if arms_with_records else None,
                "guidance_suppressed": (
                    not any(
                        record["guidance_applied"] or record["guidance_sha256"] not in (None, EMPTY_DIGEST)
                        for arm in ARMS
                        for record in by_arm[arm]
                    )
                    if arms_with_records
                    else None
                ),
                "accepted": accepted,
            }
        )
    return {
        "tasks": len(strict_tasks),
        "byte_identical": (not issues) if strict_tasks else None,
        "violations": issues,
        "rows": per_task,
        "note": (
            "On a strict-format task the router suppresses guidance, so every arm must send the "
            "same request bytes and every reply must still satisfy the strict oracle."
        ),
    }


def _arm_summary(
    plan: dict,
    outcomes: dict[tuple[str, str], dict],
    violations: dict[tuple[str, str], list[str]],
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
    task_ids: list[str],
) -> dict:
    tasks = {task["task_id"]: task for task in plan["tasks"]}
    counters = {
        "accepted_first_pass": 0,
        "accepted_after_correction": 0,
        "failed": 0,
        "incomplete": 0,
        "timeouts": 0,
        "out_of_budget": 0,
        "unknown_grading": 0,
        "retries": 0,
        "restarts": 0,
        "unknown_model_attribution": 0,
        "truncated": 0,
    }
    failure_kinds: dict[str, int] = {}
    missing: list[str] = []
    metric_violations: list[str] = []
    fix_rounds = {key: 0 for key in FIX_ROUND_KEYS}
    fix_rounds_unknown = 0
    attribution_counts = {name: 0 for name in ATTRIBUTIONS}
    tool_tasks = 0
    tool_tasks_accepted = 0
    for task_id in task_ids:
        records = grouped.get((arm, task_id), [])
        outcome = outcomes.get((arm, task_id))
        if not records or outcome is None:
            missing.append(task_id)
            continue
        counters["retries"] += max(0, len(records) - 1)
        if len(records) > 1:
            counters["restarts"] += 1
        if outcome["truncated"]:
            counters["truncated"] += 1
        if outcome["out_of_budget"]:
            counters["out_of_budget"] += 1
        elif outcome["accepted_first_pass"]:
            counters["accepted_first_pass"] += 1
        elif outcome["accepted_after_correction"]:
            counters["accepted_after_correction"] += 1
        elif outcome["unknown_grading"]:
            counters["unknown_grading"] += 1
        elif outcome["status"] == "failed":
            counters["failed"] += 1
            kind = outcome["failure_kind"] or "measurement"
            failure_kinds[kind] = failure_kinds.get(kind, 0) + 1
        elif outcome["status"] == "timeout":
            counters["timeouts"] += 1
        else:
            counters["incomplete"] += 1
        if outcome["unknown_attribution"]:
            counters["unknown_model_attribution"] += 1
        attribution_counts[attribution(records[-1])] += 1
        if tasks[task_id]["oracle_type"] == "tool_recovery":
            tool_tasks += 1
            tool_tasks_accepted += 1 if outcome["status"] == "success" else 0
        for record in records:
            if record["fix_rounds"] is None:
                fix_rounds_unknown += 1
            else:
                for key in FIX_ROUND_KEYS:
                    fix_rounds[key] += record["fix_rounds"][key]
        for message in violations.get((arm, task_id), []):
            metric_violations.append(f"{task_id}: {message}")

    metrics = {}
    for key in (*METRIC_KEYS, "total_tokens", "tokens_without_guidance_overhead"):
        metrics[key] = _sum_metric(outcomes, arm, task_ids, key)
    total_calls = metrics["tool_calls"]
    ok_calls = metrics["tool_calls_ok"]
    if total_calls["known"] and ok_calls["known"] and total_calls["value"]:
        metrics["successful_tool_use_rate"] = {
            "value": ok_calls["value"] / total_calls["value"],
            "known": True,
            "unknown_tasks": [],
        }
    else:
        metrics["successful_tool_use_rate"] = {
            "value": None,
            "known": False,
            "unknown_tasks": sorted(set(total_calls["unknown_tasks"]) | set(ok_calls["unknown_tasks"])),
        }
    accepted = counters["accepted_first_pass"] + counters["accepted_after_correction"]
    cost = metrics["cost_usd"]
    if cost["known"] and accepted:
        metrics["cost_per_accepted"] = {
            "value": cost["value"] / accepted,
            "known": True,
            "unknown_tasks": [],
        }
    else:
        metrics["cost_per_accepted"] = {
            "value": None,
            "known": False,
            "unknown_tasks": cost["unknown_tasks"],
        }
    return {
        "arm": arm,
        "tasks_planned": len(task_ids),
        "tasks_with_records": len(task_ids) - len(missing),
        "tasks_without_records": sorted(missing),
        "accepted_first_pass": counters["accepted_first_pass"],
        "accepted_after_correction": counters["accepted_after_correction"],
        "total_accepted": accepted,
        "correction_rounds": counters["retries"],
        "failed": counters["failed"],
        "failure_kinds": dict(sorted(failure_kinds.items())),
        "incomplete": counters["incomplete"],
        "timeouts": counters["timeouts"],
        "out_of_budget": counters["out_of_budget"],
        "truncated": counters["truncated"],
        "retries": counters["retries"],
        "restarts": counters["restarts"],
        "unknown_grading": counters["unknown_grading"],
        "unknown_model_attribution": counters["unknown_model_attribution"],
        "attribution": attribution_counts,
        "fix_rounds": fix_rounds if fix_rounds_unknown == 0 and len(task_ids) > len(missing) else None,
        "fix_rounds_unknown_attempts": fix_rounds_unknown,
        "tool_use": {
            "tasks": tool_tasks,
            "accepted": tool_tasks_accepted,
            "calls": metrics["tool_calls"]["value"],
            "calls_ok": metrics["tool_calls_ok"]["value"],
            "rate": metrics["successful_tool_use_rate"]["value"],
        },
        "compliance": _compliance_summary(outcomes, grouped, arm, task_ids),
        "metrics": metrics,
        "measurement_violations": metric_violations,
    }


def _paired_rows(
    plan: dict,
    outcomes: dict[tuple[str, str], dict],
    violations: dict[tuple[str, str], list[str]],
    grouped: dict[tuple[str, str], list[dict]],
    arm: str,
) -> tuple[list[dict], list[str]]:
    """Rows in the shape #436 consumes; anything incomplete stays a missing pair."""
    rows: list[dict] = []
    missing: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        records = grouped.get((arm, task_id), [])
        outcome = outcomes.get((arm, task_id))
        if not records or outcome is None:
            missing.append(task_id)
            continue
        if violations.get((arm, task_id)):
            missing.append(task_id)
            continue
        if records[-1]["cost_usd"] is None or records[-1]["elapsed_ms"] is None:
            missing.append(task_id)
            continue
        if any(record["cost_usd"] is None or record["elapsed_ms"] is None for record in records):
            missing.append(task_id)
            continue
        served_model = _verified_serving_model(records[-1])
        if served_model is None or outcome["unknown_attribution"]:
            missing.append(task_id)
            continue
        status, failure_kind = _paired_status(outcome)
        row = {
            "task_id": task_id,
            "policy": arm,
            "trial": 0,
            "status": status,
            "first_pass": status == "success" and len(records) == 1,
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


def _arm_stats(summary: Any) -> dict:
    return {
        "policy": summary.policy,
        "tasks": summary.tasks,
        "trials": summary.trials,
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


def _comparison_block(
    plan: dict,
    arm: str,
    outcomes: dict[tuple[str, str], dict],
    violations: dict[tuple[str, str], list[str]],
    grouped: dict[tuple[str, str], list[dict]],
    evidence: dict,
) -> tuple[dict, str, list[str]]:
    off_rows, off_missing = _paired_rows(plan, outcomes, violations, grouped, ARM_OFF)
    arm_rows, arm_missing = _paired_rows(plan, outcomes, violations, grouped, arm)
    paired_plan = {
        "arms": {"candidate": arm, "incumbent": ARM_OFF},
        "primary_comparison": "candidate_vs_incumbent",
        "reliability_margin": 0.0,
        "quality_margin": 0.0,
        "min_pairs": MIN_PAIRS,
        "min_pairs_per_class": MIN_PAIRS_PER_CLASS,
        "bootstrap_replicates": BOOTSTRAP_REPLICATES,
        "seed": int(plan.get("seed", DEFAULT_SEED)),
    }
    candidate = paired_report.summarize_arm(arm, arm_rows)
    incumbent = paired_report.summarize_arm(ARM_OFF, off_rows)
    baseline = paired_report.summarize_arm("baseline", [])
    comparison = paired_report.compare("candidate_vs_incumbent", candidate, incumbent, paired_plan)
    decision, reasons = paired_report.decide(
        {"candidate_vs_incumbent": comparison},
        paired_plan,
        candidate,
        incumbent,
        baseline,
        arm_rows,
        off_rows,
        evidence=evidence,
    )
    recommendation = {
        "promote_candidate": "arm_ahead_on_paired_evidence",
        "no_change": "no_measurable_gain",
        "insufficient_evidence": "insufficient_evidence",
        "inconclusive": "inconclusive",
        "reject_regression": "reject_regression",
    }.get(decision, "insufficient_evidence")
    block = {
        "arm": arm,
        "pairs": comparison.pairs,
        "missing_off": off_missing,
        "missing_arm": arm_missing,
        "arm_summaries": {"candidate": _arm_stats(candidate), "incumbent": _arm_stats(incumbent)},
        "rows": {ARM_OFF: off_rows, arm: arm_rows},
        "mean_diff": comparison.mean_diff,
        "ci95": list(comparison.ci95),
        "first_pass_diff": comparison.first_pass_diff,
        "first_pass_ci95": list(comparison.first_pass_ci95),
        "availability_diff": comparison.availability_diff,
        "availability_ci95": list(comparison.availability_ci95),
        "verdict": comparison.verdict,
        "reasons": comparison.reasons,
        "by_class": comparison.by_class,
        "decision": decision,
        "recommendation": recommendation,
        "decision_reasons": reasons,
        "margins": {"reliability": 0.0, "quality": 0.0},
        "margins_note": "the measurement tolerates no regression; any negative class or arm delta fails closed",
    }
    return block, decision, reasons


def _evidence(plan: dict, grouped: dict[tuple[str, str], list[dict]], source: str, strict: dict) -> dict:
    """On-router, complete-measurement evidence gate for the reused decide()."""
    shortfalls: list[str] = []
    total = len(plan["tasks"])
    on_router: list[str] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        for arm in ARMS:
            records = grouped.get((arm, task_id), [])
            if not records:
                shortfalls.append(f"{task_id}/{arm} has no recorded attempt")
            elif not all(record["measured_on_router"] for record in records):
                shortfalls.append(f"{task_id}/{arm} was not measured on the router request path")
        records = [record for arm in ARMS for record in grouped.get((arm, task_id), [])]
        if records and all(record["measured_on_router"] for record in records):
            on_router.append(task_id)
    if source == "simulated":
        shortfalls.append("simulated outcomes are not worker evidence")
    if strict.get("byte_identical") is False:
        shortfalls.append("strict-format request parity was violated")
    return {
        "supported": not shortfalls,
        "shortfalls": shortfalls[:12],
        "tasks": total,
        "measured_on_router_tasks": len(on_router),
        "source": source,
    }


def _benefit_claims(arms: dict, comparisons: dict, source: str) -> list[dict]:
    claims: list[dict] = []
    for arm in GUIDED_ARMS:
        metrics = arms[arm]["metrics"]
        off_metrics = arms[ARM_OFF]["metrics"]
        for key in ("total_tokens", "tokens_without_guidance_overhead", "guidance_input_tokens", "elapsed_ms", "cost_usd"):
            candidate = metrics[key]
            control = off_metrics[key]
            supported = source == "worker" and candidate["known"] and control["known"]
            delta = (
                candidate["value"] - control["value"]
                if supported and candidate["value"] is not None and control["value"] is not None
                else None
            )
            reason = (
                "measured in both arms"
                if supported
                else (
                    "simulated outcomes are not worker evidence"
                    if source != "worker"
                    else "unknown: missing in "
                    + ", ".join(sorted(set(candidate["unknown_tasks"]) | set(control["unknown_tasks"]))[:5])
                )
            )
            claims.append(
                {
                    "arm": arm,
                    "metric": key,
                    "off": control["value"],
                    "arm_value": candidate["value"],
                    "delta": delta,
                    "supported": supported,
                    "reason": reason,
                }
            )
        compliance = arms[arm]["compliance"]
        claims.append(
            {
                "arm": arm,
                "metric": "compliance_rate",
                "off": None,
                "arm_value": compliance["rate"],
                "delta": None,
                "supported": source == "worker" and compliance["rate"] is not None,
                "reason": (
                    "operator compliance judgement on recorded replies"
                    if source == "worker" and compliance["rate"] is not None
                    else "unknown: no compliance judgement recorded"
                ),
            }
        )
    return claims


def _remaining_uncertainty(
    plan: dict,
    source: str,
    arms: dict,
    comparisons: dict,
    strict: dict,
    evidence: dict,
) -> list[dict]:
    items: list[dict] = []

    def add(name: str, count: int | None, detail: str) -> None:
        items.append({"item": name, "count": count, "detail": detail})

    if source == "simulated":
        add("simulated_only", None, "simulated records exercise the machinery and support no claim")
    missing_router = evidence["tasks"] - evidence["measured_on_router_tasks"]
    if missing_router:
        add("off_router_requests", missing_router, "tasks without every attempt measured on the router request path")
    missing_tasks = sorted({task for arm in ARMS for task in arms[arm]["tasks_without_records"]})
    if missing_tasks:
        add("tasks_without_records", len(missing_tasks), f"no attempt recorded for {len(missing_tasks)} task(s)")
    for arm in GUIDED_ARMS:
        block = comparisons[arm]
        if block["missing_arm"] or block["missing_off"]:
            add(
                f"missing_pairs[{arm}]",
                len(set(block["missing_arm"]) | set(block["missing_off"])),
                "one-sided, unverified or incomplete-measurement tasks fail the comparison closed",
            )
        arm_metrics = arms[arm]["metrics"]
        for key in ("total_tokens", "elapsed_ms", "cost_usd", "successful_tool_use_rate"):
            if not arm_metrics[key]["known"]:
                add(f"unknown_metric[{arm}].{key}", len(arm_metrics[key]["unknown_tasks"]), "not recorded on every attempt")
        compliance = arms[arm]["compliance"]
        if compliance["unknown"]:
            add(f"compliance_unknown[{arm}]", compliance["unknown"], "operator did not judge every recorded fragment")
        if arms[arm]["fix_rounds"] is None:
            add(f"fix_rounds_unknown[{arm}]", arms[arm]["fix_rounds_unknown_attempts"], "#405 fix rounds not recorded on every attempt")
    attribution_unknown = sum(arms[arm]["unknown_model_attribution"] for arm in ARMS)
    if attribution_unknown:
        add("unknown_serving_attribution", attribution_unknown, "attempts without a verified, non-alias serving model")
    if all(arms[arm]["restarts"] == 0 for arm in ARMS):
        add(
            "single_run_per_arm",
            1,
            "one run per task and arm cannot separate task variance from the guidance effect",
        )
    if strict.get("byte_identical") is False:
        add("strict_format_parity_violation", len(strict["violations"]), "strict-format request bytes differ across arms")
    add(
        "instruction_is_best_effort",
        None,
        "guidance is an instruction, not enforcement; a compliant or violated reply is a judgement on one run",
    )
    return items


def build_report(
    plan: dict,
    records: list[dict],
    manifest_path: Path = DEFAULT_MANIFEST,
) -> tuple[dict, int]:
    verify_plan(plan, manifest_path)
    records, source = _validate_records(plan, records, "record")
    grouped = _grouped(records)
    task_ids = [task["task_id"] for task in plan["tasks"]]
    outcomes, violations = _evaluate(plan, grouped)
    arms = {arm: _arm_summary(plan, outcomes, violations, grouped, arm, task_ids) for arm in ARMS}
    by_difficulty = {}
    for difficulty in DIFFICULTIES:
        ids = [task["task_id"] for task in plan["tasks"] if task["difficulty"] == difficulty]
        by_difficulty[difficulty] = {
            arm: _arm_summary(plan, outcomes, violations, grouped, arm, ids) for arm in ARMS
        }
    strict = _strict_summary(plan, outcomes, violations, grouped)
    scenario_rows = _scenario_rows(plan, outcomes, violations, grouped)
    evidence = _evidence(plan, grouped, source, strict)

    comparisons: dict[str, dict] = {}
    if source == "simulated":
        for arm in GUIDED_ARMS:
            block, decision, reasons = _comparison_block(plan, arm, outcomes, violations, grouped, {**evidence, "supported": False, "shortfalls": ["simulated outcomes are not worker evidence"]})
            block["verdict"] = "simulated_not_evaluated"
            block["decision"] = "simulated_not_evaluated"
            block["recommendation"] = "simulated_demo_no_conclusion"
            block["decision_reasons"] = ["simulated outcomes are not worker evidence; no benefit is claimed"]
            comparisons[arm] = block
        decision = {
            "recommendation": "simulated_demo_no_conclusion",
            "paired_report_decision": "simulated_not_evaluated",
            "reasons": ["simulated outcomes are not worker evidence; no benefit is claimed"],
            "per_arm": {
                arm: {"recommendation": "simulated_demo_no_conclusion", "decision": "simulated_not_evaluated"}
                for arm in GUIDED_ARMS
            },
            "note": "The report recommends nothing. Simulated data never supports a claim.",
        }
        exit_code = 0
    else:
        per_arm = {}
        for arm in GUIDED_ARMS:
            block, arm_decision, reasons = _comparison_block(plan, arm, outcomes, violations, grouped, evidence)
            comparisons[arm] = block
            per_arm[arm] = {
                "recommendation": block["recommendation"],
                "decision": arm_decision,
                "reasons": reasons,
            }
        arm_decisions = [per_arm[arm]["decision"] for arm in GUIDED_ARMS]
        if "reject_regression" in arm_decisions:
            overall = "reject_regression"
        elif any(decision not in ("promote_candidate", "no_change") for decision in arm_decisions):
            overall = (
                "insufficient_evidence" if "insufficient_evidence" in arm_decisions else "inconclusive"
            )
        elif any(decision == "promote_candidate" for decision in arm_decisions):
            overall = "promote_candidate"
        else:
            overall = "no_change"
        recommendation = {
            "promote_candidate": "at_least_one_arm_ahead_on_paired_evidence",
            "no_change": "no_measurable_gain",
            "insufficient_evidence": "insufficient_evidence",
            "inconclusive": "inconclusive",
            "reject_regression": "reject_regression",
        }[overall]
        overall_reasons = [
            f"{arm}: {per_arm[arm]['decision']}"
            for arm in GUIDED_ARMS
        ]
        decision = {
            "recommendation": recommendation,
            "paired_report_decision": overall,
            "reasons": overall_reasons,
            "per_arm": per_arm,
            "note": (
                "The report recommends nothing. Adopting guidance needs a separate, bounded live run; "
                "each arm is judged independently against off so it can be rolled back alone, and any "
                "arm that fails closed fails the whole report closed."
            ),
        }
        settled = all(decision in ("promote_candidate", "no_change") for decision in arm_decisions)
        exit_code = 0 if settled else 2

    claims = _benefit_claims(arms, comparisons, source)
    uncertainty = _remaining_uncertainty(plan, source, arms, comparisons, strict, evidence)
    failed_attempts = sum(
        1
        for record in records
        if record["status"] == "failed"
    )
    return (
        {
            "schema": REPORT_SCHEMA,
            "issue": ISSUE,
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
                "guidance_digest": plan.get("freeze", {}).get("guidance_fragments", {}).get("digest"),
            },
            "arms": arms,
            "by_difficulty": by_difficulty,
            "comparisons": comparisons,
            "strict_format": strict,
            "scenario_rows": scenario_rows,
            "scenario_counts": {
                scenario: sum(1 for task in plan["tasks"] if task["scenario"] == scenario)
                for scenario in SCENARIOS
            },
            "billing": {
                "failed_attempts": failed_attempts,
                "failed_attempts_billed": sum(
                    1 for record in records if record["status"] == "failed" and (record["cost_usd"] or 0) > 0
                ),
                "note": "A refused attempt is never debited; only the attempt that served a turn is accounted once.",
            },
            "evidence": evidence,
            "benefit_claims": claims,
            "remaining_uncertainty": uncertainty,
            "decision": decision,
            "limits": plan.get("limits", LIMITS),
            "notes": [
                "Every arm runs every task with the same brief, model and budget; only the router flags differ.",
                "Unknown measurements stay unknown; they are never read as zero and never as a win.",
                "A truncated, over-budget or contradictory attempt is a measurement failure in every counter and paired row.",
                "Attribution is known only when the served attempt carried a verified, non-alias serving model.",
                "Strict-format tasks must carry identical request bytes in every arm because guidance is suppressed.",
            ],
        },
        exit_code,
    )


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


def _demo_record(
    task: dict,
    arm: str,
    attempt: int,
    passed: bool,
    *,
    status: str = "completed",
    input_tokens: int = 900,
    output_tokens: int = 200,
) -> dict:
    applied = arm != ARM_OFF and task["output_mode"] == "text"
    guidance_tokens = 0 if not applied else 19 * len(ARM_FRAGMENT_KEYS[arm])
    upstream_attempts = [{"status": 200, "model": "demo-model-v1", "provider": "demo-provider"}]
    if task["scenario"] == "model_switch" and status == "completed":
        upstream_attempts = [
            {"status": 503, "model": "demo-model-v1", "provider": "demo-provider-a"},
            {
                "status": 200,
                "model": "demo-model-v2",
                "provider": "demo-provider-b",
                "switch_reason": "fallback",
            },
        ]
    if status == "failed":
        upstream_attempts = [{"status": 503, "model": "demo-model-v1", "provider": "demo-provider-a"}]
    served_model = "demo-model-v2" if len(upstream_attempts) > 1 else "demo-model-v1"
    compliance = {}
    if applied:
        for key in ARM_FRAGMENT_KEYS[arm]:
            compliance[key] = "compliant" if passed else "unknown"
    return {
        "source": "simulated",
        "arm": arm,
        "task_id": task["task_id"],
        "attempt": attempt,
        "status": status,
        "failure_kind": "provider" if status == "failed" else None,
        "truncated": False,
        "response": demo_response(task, passed) if status == "completed" else None,
        "guidance_applied": applied,
        "guidance_sha256": fragment_digest(arm) if applied else None,
        "request_sha256": _sha(
            f"{task['task_id']}::{task['output_mode']}::{'' if task['output_mode'] == 'strict' else arm}"
        ),
        "upstream_attempts": upstream_attempts,
        "served_model": served_model if status == "completed" else None,
        "serving_route_verified": status == "completed",
        "measured_on_router": True,
        "compliance": compliance if status == "completed" else {},
        "tool_calls": 3 if task["oracle"]["type"] == "tool_recovery" else 0,
        "tool_calls_ok": (3 if passed else 1) if task["oracle"]["type"] == "tool_recovery" else 0,
        "input_tokens": input_tokens + guidance_tokens,
        "output_tokens": output_tokens,
        "guidance_input_tokens": guidance_tokens if applied else 0,
        "elapsed_ms": 1000.0 + 10 * attempt,
        "cost_usd": 0.0 if status == "failed" else 0.01,
        "fix_rounds": {"fresh_worker": 0, "reviewer": 0},
    }


def demo_records(plan: dict) -> list[dict]:
    """Synthetic records that exercise every arm, scenario, strict task and gap."""
    arm_offsets = {ARM_OFF: 0, ARM_ACTION_FIRST: 1, ARM_TERSE: 2, ARM_MINIMAL_CHANGES: 1, ARM_COMBINED: 2}
    records: list[dict] = []
    for index, task in enumerate(plan["tasks"]):
        for arm in ARMS:
            passed = (index + arm_offsets[arm]) % 4 != 0
            base = _demo_record(task, arm, 1, passed)
            if task["scenario"] == "upstream_failure":
                records.append(
                    _demo_record(task, arm, 1, False, status="failed", input_tokens=120, output_tokens=0)
                )
                retry = _demo_record(task, arm, 2, passed)
                retry["upstream_attempts"] = [
                    {"status": 200, "model": "demo-model-v1", "provider": "demo-provider"}
                ]
                records.append(retry)
                continue
            records.append(base)
            if arm == ARM_TERSE:
                records[-1]["output_tokens"] = 150
            if arm == ARM_COMBINED and task["output_mode"] == "text" and index == 0:
                records[-1]["compliance"] = {
                    "action_first": "violated",
                    "terse": "compliant",
                    "minimal_changes": "unknown",
                }
    return records


# --------------------------------------------------------------------------
# rendering
# --------------------------------------------------------------------------


def _metric_cell(metric: dict) -> str:
    if not metric["known"]:
        return f"unknown ({len(metric.get('unknown_tasks', []))} task(s))"
    value = metric["value"]
    if isinstance(value, float) and value.is_integer():
        return str(int(value))
    return str(value)


def render_markdown(report: dict) -> str:
    lines = ["# Reply guidance five-arm report (#456)", "", f"- source: {report['source']}", f"- {report['source_note']}", ""]
    lines.append("## Arms")
    lines.append("")
    header = "| metric | " + " | ".join(ARMS) + " |"
    lines.append(header)
    lines.append("| --- | " + " | ".join("---" for _ in ARMS) + " |")
    for key in (
        "accepted_first_pass",
        "accepted_after_correction",
        "total_accepted",
        "correction_rounds",
        "failed",
        "timeouts",
        "unknown_grading",
        "unknown_model_attribution",
    ):
        cells = " | ".join(str(report["arms"][arm][key]) for arm in ARMS)
        lines.append(f"| {key} | {cells} |")
    for key in (
        "total_tokens",
        "guidance_input_tokens",
        "tokens_without_guidance_overhead",
        "elapsed_ms",
        "cost_usd",
        "successful_tool_use_rate",
    ):
        cells = " | ".join(_metric_cell(report["arms"][arm]["metrics"][key]) for arm in ARMS)
        lines.append(f"| {key} | {cells} |")
    cells = " | ".join(
        "n/a" if report["arms"][arm]["compliance"]["rate"] is None else f"{report['arms'][arm]['compliance']['rate']:.2f}"
        for arm in ARMS
    )
    lines.append(f"| compliance_rate | {cells} |")
    lines.append("")
    lines.append("## Tool use")
    lines.append("")
    lines.append("| arm | tool tasks | accepted | calls | ok | rate |")
    lines.append("| --- | --- | --- | --- | --- | --- |")
    for arm in ARMS:
        tool = report["arms"][arm]["tool_use"]
        lines.append(
            f"| {arm} | {tool['tasks']} | {tool['accepted']} | {tool['calls']} | {tool['calls_ok']} | {tool['rate']} |"
        )
    lines.append("")
    lines.append("## Strict format")
    lines.append("")
    strict = report["strict_format"]
    lines.append(f"- tasks: {strict['tasks']}")
    lines.append(f"- byte-identical across arms: {strict['byte_identical']}")
    for violation in strict["violations"]:
        lines.append(f"- violation: {violation['task_id']} ({violation['arm']}): {violation['violation']}")
    lines.append("")
    lines.append("## Scenario rows (failure / model switch)")
    lines.append("")
    lines.append("| task | arm | scenario | attempts | outcome | served models | guidance rebuilt | billed |")
    lines.append("| --- | --- | --- | --- | --- | --- | --- | --- |")
    for row in report["scenario_rows"]:
        lines.append(
            f"| {row['task_id']} | {row['arm']} | {row['scenario']} | {row['attempts']} | "
            f"{row['outcome']} | {', '.join(row['served_models'])} | "
            f"{row['guidance_rebuilt_identically']} | {row['billed']} |"
        )
    lines.append("")
    lines.append("## Comparisons against off")
    lines.append("")
    for arm in GUIDED_ARMS:
        block = report["comparisons"][arm]
        lines.append(f"- {arm}: {block['verdict']} (pairs {block['pairs']}, mean_diff {block['mean_diff']:.3f}, "
                     f"ci95 {block['ci95']}, recommendation {block['recommendation']})")
        for reason in block["decision_reasons"]:
            lines.append(f"  - {reason}")
    lines.append("")
    lines.append("## Remaining uncertainty")
    lines.append("")
    for item in report["remaining_uncertainty"]:
        count = "" if item["count"] is None else f" ({item['count']})"
        lines.append(f"- {item['item']}{count}: {item['detail']}")
    lines.append("")
    lines.append("## Decision")
    lines.append("")
    lines.append(f"- recommendation: {report['decision']['recommendation']}")
    for reason in report["decision"]["reasons"]:
        lines.append(f"- {reason}")
    lines.append("")
    return "\n".join(lines)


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

    plan_parser = sub.add_parser("plan", help="write the frozen five-arm reply-guidance plan")
    plan_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    plan_parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    plan_parser.add_argument("--json-out")

    report_parser = sub.add_parser("report", help="grade worker results against the frozen plan")
    report_parser.add_argument("--plan", default=str(NURI_ROOT / "reply_guidance_plan.json"))
    report_parser.add_argument("--manifest", default=str(DEFAULT_MANIFEST))
    report_parser.add_argument("--results", required=True)
    report_parser.add_argument("--json-out")
    report_parser.add_argument("--markdown-out")

    demo_parser = sub.add_parser("demo", help="run the offline demo on synthetic records")
    demo_parser.add_argument("--plan", default=str(NURI_ROOT / "reply_guidance_plan.json"))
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
