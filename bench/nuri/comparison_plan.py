#!/usr/bin/env python3
"""Offline #387 comparison plan: matched Auto vs pinned open, with Weave replay.

Plans one controlled comparison window before any live run: it freezes the
90% Auto / 10% pinned included open routing allocation, a balanced
deterministic task panel over the #437 easy/medium/hard difficulty bands, a
matched 10% Weave replay stratified by band, identical prompts, budgets and
trial indices across arms, randomized arm order, and the evidence fields that
must be preserved (failures, unknown serving identity, costs, retries,
latency). It emits a plan that reuses ``paired_report.py``'s predeclared plan
schema, so a later operator-assembled trial JSONL can be passed to
``paired_report.py`` unchanged.

Standard library only. Reads the frozen synthetic holdout inventory (never
prompt text is copied into the plan, only a canonical prompt hash), verifies
its manifest as an independent integrity check, reuses ``public_scores.py``
compatibility criteria, and writes nothing except the requested plan files.
No network call, no secret, no actual session, no live inference, no client
install, no deploy and no serving or payment change.

Planning readiness and supported conclusions are separate. A plan is ready to
run when the inventory manifest is verified, nothing is truncated or missing
and prompts/budgets are frozen (exit 0); structural blockers set
``comparison_plan.planning.ready_to_run`` false and exit 2 while still writing
the plan. A plan is never promotable: ``conclusion.supported`` is false until
actual live matched evidence meets every predeclared floor for primary and
matched Weave replay comparisons, which ``paired_report.validate_evidence``
checks from distinct matched tasks in trial rows. ``planned_support`` shows
whether the planned panel would meet the floors if executed in full (the
default 30-task panel with 3 replayed tasks is underpowered for a Weave
verdict). Input errors exit 1.

Run with the system interpreter:
    python3 bench/nuri/comparison_plan.py \
        --baseline-model <preselected-pinned-open-model> \
        --window-id 2026-w50 --judge-version judge-v1 --harness-version harness-v1 \
        --json-out /tmp/comparison_plan.json --markdown-out /tmp/comparison_plan.md
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import sys
from collections import Counter
from pathlib import Path
from typing import Any, Mapping, Sequence

try:
    from . import paired_report, public_scores
except ImportError:  # Direct execution: python3 bench/nuri/comparison_plan.py
    import paired_report
    import public_scores

ROOT = Path(__file__).resolve().parent
REPO_ROOT = ROOT.parents[1]
DEFAULT_TASKS = ROOT / "holdout" / "prompts.jsonl"
DEFAULT_MANIFEST = ROOT / "holdout" / "manifest.json"

COMPARISON_PLAN_SCHEMA = "nuri_comparison_plan_v1"
MANIFEST_SCHEMA = "nuri-holdout-manifest-v1"

# Difficulty bands shared with scripts/nuri_model_lifecycle.py and
# bench/nuri/eval_model.py (#437). "medium" is the lifecycle's "mid" band.
BANDS = (("easy", 0.0, 0.45), ("medium", 0.45, 0.70), ("hard", 0.70, 1.0))
BAND_ORDER = ("easy", "medium", "hard")
TASK_CLASS_BY_BAND = {"easy": "simple", "medium": "simple", "hard": "difficult"}

# Same category -> domain map as eval_model.CATEGORY_DOMAINS (#437 domains).
CATEGORY_DOMAINS = {
    "quick_edit": "coding",
    "bug_fix": "coding",
    "api_wiring": "coding",
    "sql_query": "coding",
    "test_writing": "coding",
    "multi_step_refactor": "coding",
    "concurrency_debugging": "coding",
    "tool_session": "tools",
    "distributed_systems_design": "reasoning",
    "security_audit": "reasoning",
}
DEFAULT_DOMAIN = "general"

AUTO_ARM_CANDIDATE = "auto-candidate"
AUTO_ARM_INCUMBENT = "auto-current"
NON_PINNED_BASELINE_NAMES = {"auto", "weave-auto", "unknown"}

DEFAULT_PANEL_SIZE = 30
DEFAULT_TRIALS = 2
DEFAULT_AUTO_SHARE = 0.9
DEFAULT_PINNED_SHARE = 0.1
DEFAULT_REPLAY_SHARE = 0.1
DEFAULT_STOPPING_RULE = "one frozen window; no interim peeking; decision only at window close"

MAX_PANEL = 200
MAX_TRIALS_PER_TASK = 20
MAX_INVENTORY_ROWS = 5000
MAX_EXCLUDED_RECORDED = 100
MAX_REPLAY = MAX_PANEL

# A batch smaller than these floors flags uncertainty and cannot promote.
MIN_PAIRS_FLOOR = 4
MIN_PAIRS_PER_CLASS_FLOOR = 2
MIN_PAIRS_PER_BAND = 2
MIN_REPLAY_PER_BAND = 1

# Evidence the operator harness must preserve in the later trial JSONL.
EVIDENCE_FIELDS = (
    "task_id",
    "policy",
    "trial",
    "panel",
    "evidence_source",
    "status",
    "first_pass",
    "failure_kind",
    "elapsed_ms",
    "corrections",
    "cost_usd",
    "served_model",
    "issue_id",
    "task_class",
    "domain",
    "window_id",
    "judge_version",
    "harness_version",
)
FAILURE_KINDS = ("provider", "quota", "wrong_answer", "measurement")
# Planning never reads actual sessions or credentials from an inventory row.
DISALLOWED_FIELDS = frozenset(
    (
        "session_id",
        "session",
        "transcript",
        "api_key",
        "apikey",
        "authorization",
        "bearer",
        "cookie",
        "password",
        "secret",
        "provider_key",
        "access_token",
        "messages_redacted",
    )
)


def _finite(value: object) -> float | None:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def _nonempty_str(value: object) -> bool:
    return isinstance(value, str) and bool(value.strip())


def _display_path(path: Path) -> str:
    try:
        return str(path.resolve().relative_to(REPO_ROOT))
    except ValueError:
        return path.name


def _rank(seed: int, tag: str, task_id: str) -> str:
    return hashlib.sha256(f"{seed}:{tag}:{task_id}".encode("utf-8")).hexdigest()


def _band_of(value: object) -> str | None:
    difficulty = _finite(value)
    if difficulty is None or difficulty < 0.0 or difficulty > 1.0:
        return None
    if difficulty < BANDS[1][1]:
        return "easy"
    if difficulty < BANDS[2][1]:
        return "medium"
    return "hard"


def _prompt_sha256(messages: object) -> str | None:
    if not isinstance(messages, list) or not messages:
        return None
    canonical = json.dumps(messages, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


def _canonical_row(row: Mapping[str, Any]) -> str:
    return json.dumps(row, sort_keys=True, default=str)


def _rotate(order: Sequence[str], seed: int) -> list[str]:
    if not order:
        return []
    offset = abs(seed) % len(order)
    return list(order[offset:]) + list(order[:offset])


def allocate_balanced(total: int, capacities: Mapping[str, int], order: Sequence[str]) -> dict[str, int]:
    """Deterministic balanced quota allocation over ``order``.

    Every key gets a fair share of ``total`` (counts differ by at most one)
    subject to its capacity; the rotation of ``order`` is applied by the
    caller through the seed so remainders rotate with the seed. Returns zero
    for every key in ``order`` when no capacity is left.
    """
    result = {key: 0 for key in order}
    target = max(0, min(total, sum(max(0, capacities.get(key, 0)) for key in order)))
    while sum(result.values()) < target:
        open_keys = [key for key in order if result[key] < max(0, capacities.get(key, 0))]
        if not open_keys:
            break
        key = min(open_keys, key=lambda k: (result[k], order.index(k)))
        result[key] += 1
    return result


def _load_inventory(
    path: Path,
) -> tuple[list[dict[str, Any]], dict[str, int], int, list[dict[str, Any]]]:
    """Read inventory rows, excluding rows with missing evidence.

    Returns (usable rows, count of excluded reasons, total rows, excluded
    entries). A malformed row, conflicting duplicate id or disallowed
    credential/session field fails closed with ``ValueError``.
    """
    all_lines = [line for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
    total_lines = len(all_lines)
    lines = all_lines[:MAX_INVENTORY_ROWS]
    usable: list[dict[str, Any]] = []
    seen: dict[str, str] = {}
    excluded_reasons: Counter[str] = Counter()
    excluded: list[dict[str, Any]] = []
    for lineno, line in enumerate(lines, start=1):
        try:
            row = json.loads(line)
        except json.JSONDecodeError as exc:
            raise ValueError(f"line {lineno}: invalid JSON ({exc})") from exc
        if not isinstance(row, dict):
            raise ValueError(f"line {lineno}: inventory row must be an object")
        disallowed = sorted(DISALLOWED_FIELDS & {str(key).lower() for key in row})
        if disallowed:
            raise ValueError(
                f"line {lineno}: inventory must not carry secrets or actual sessions ({', '.join(disallowed)})"
            )
        task_id = row.get("id")
        task_id = task_id.strip() if isinstance(task_id, str) else ""
        reasons: list[str] = []
        if not task_id:
            reasons.append("missing_id")
        if not _nonempty_str(row.get("category")):
            reasons.append("missing_category")
        if _band_of(row.get("target_difficulty")) is None:
            reasons.append("missing_difficulty")
        if _prompt_sha256(row.get("messages")) is None:
            reasons.append("missing_prompt")
        if reasons:
            for reason in reasons:
                excluded_reasons[reason] += 1
            if len(excluded) < MAX_EXCLUDED_RECORDED:
                excluded.append({"line": lineno, "task_id": task_id, "reasons": reasons})
            continue
        canonical = _canonical_row(row)
        if task_id in seen:
            if seen[task_id] != canonical:
                raise ValueError(f"line {lineno}: conflicting duplicate prompt id {task_id!r}")
            continue
        seen[task_id] = canonical
        usable.append(row)
    return usable, dict(sorted(excluded_reasons.items())), total_lines, excluded


def _verify_manifest(path: Path, tasks_bytes: bytes, rows_read: int) -> dict[str, Any]:
    manifest = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(manifest, dict) or manifest.get("schema_version") != MANIFEST_SCHEMA:
        raise ValueError(f"manifest schema_version must be {MANIFEST_SCHEMA}")
    if manifest.get("frozen") is not True:
        raise ValueError("manifest must declare frozen: true")
    if not _nonempty_str(manifest.get("provenance")):
        raise ValueError("manifest must declare a nonempty provenance")
    digest = hashlib.sha256(tasks_bytes).hexdigest()
    if manifest.get("sha256") != digest:
        raise ValueError("manifest sha256 does not match the tasks file")
    if manifest.get("count") != rows_read:
        raise ValueError("manifest count does not match the tasks file row count")
    return {
        "path": _display_path(path),
        "schema_version": MANIFEST_SCHEMA,
        "sha256": digest,
        "count": rows_read,
        "provenance": manifest["provenance"],
        "verified": True,
    }


def _public_benchmark_compatibility() -> dict[str, Any]:
    """Public-score compatibility criteria, reusing public_scores constants."""
    return {
        "applies_to": "pinned open model preselection and context only; never substitutes for paired held-out evidence",
        "comparable_settings": list(public_scores.SETTING_FIELDS),
        "evidence_kinds": {kind: public_scores.CONFIDENCE[kind] for kind in public_scores.EVIDENCE_KINDS},
        "identity_review_flags": sorted(public_scores.IDENTITY_REVIEW_FLAGS),
        "excluded_from_stats": sorted(public_scores.EXCLUDED_FROM_STATS),
        "rules": [
            "A public score may prioritize which pinned open model to test; it never replaces paired held-out evidence.",
            "Two observations compare only with the same harness, reasoning_effort and budget.",
            "A build with any identity-review flag, stale evidence, conflict, incompatible settings or invalid score never ranks, seeds or justifies the baseline choice.",
            "Vendor reports and estimates are low-confidence leads, not independent evidence.",
            "Missing served build identity is flagged and blocks a comparable claim.",
        ],
    }


def _evidence_block() -> dict[str, Any]:
    return {
        "fields": list(EVIDENCE_FIELDS),
        "failure_kinds": list(FAILURE_KINDS),
        "preserve": {
            "failures": "Keep status (success, failed, timeout, unserved, unfinished) and failure_kind (provider, quota, wrong_answer, measurement) verbatim; terminal failures stay failures.",
            "unknown_serving_identity": "Record served_model verbatim; placeholder identities (\"unknown\", \"unknown-model\", \"n/a\", \"none\", ...) are preserved and fail closed (inconclusive, no promotion).",
            "costs": "Record cost_usd per trial; null means unknown, is never imputed to 0 and never treated as cheaper; unverified billing fails closed for every gating arm, baseline included.",
            "retries": "corrections is the correction/retry round count per trial; first_pass requires zero corrections.",
            "latency": "elapsed_ms is end-to-end trial latency including retries, excluding judge time.",
        },
        "unknown_serving_identity": "blocks_promotion",
        "unknown_cost": "blocks_promotion",
        "retries_and_latency": "preserved_per_trial",
    }


def _arms(baseline_model: str) -> dict[str, str]:
    return {
        "candidate": AUTO_ARM_CANDIDATE,
        "incumbent": AUTO_ARM_INCUMBENT,
        "baseline": baseline_model,
    }


def _primary_quotas(panel_size: int, available: Mapping[str, int], seed: int) -> dict[str, int]:
    capacity = {band: available.get(band, 0) for band in BAND_ORDER}
    return allocate_balanced(panel_size, capacity, _rotate(BAND_ORDER, seed))


def _select_primary(
    usable: Sequence[Mapping[str, Any]],
    quotas: Mapping[str, int],
    seed: int,
) -> list[dict[str, Any]]:
    by_band: dict[str, list[Mapping[str, Any]]] = {band: [] for band in BAND_ORDER}
    for row in usable:
        band = _band_of(row.get("target_difficulty"))
        if band is not None:
            by_band[band].append(row)
    chosen: list[Mapping[str, Any]] = []
    for band in BAND_ORDER:
        ranked = sorted(
            by_band[band],
            key=lambda row: (_rank(seed, f"primary:{band}", str(row["id"]).strip()), str(row["id"])),
        )
        chosen.extend(ranked[: quotas.get(band, 0)])
    chosen.sort(key=lambda row: (_rank(seed, "order", str(row["id"]).strip()), str(row["id"])))
    return [dict(row) for row in chosen]


def _select_replay(
    selected: Sequence[Mapping[str, Any]],
    share: float,
    seed: int,
) -> tuple[list[Mapping[str, Any]], int]:
    total = int(math.floor(share * len(selected) + 0.5))
    total = max(0, min(total, MAX_REPLAY, len(selected)))
    by_band: dict[str, list[Mapping[str, Any]]] = {band: [] for band in BAND_ORDER}
    for row in selected:
        band = _band_of(row.get("target_difficulty"))
        if band is not None:
            by_band[band].append(row)
    capacities = {band: len(by_band[band]) for band in BAND_ORDER}
    quotas = allocate_balanced(total, capacities, _rotate(BAND_ORDER, seed))
    chosen: list[Mapping[str, Any]] = []
    for band in BAND_ORDER:
        ranked = sorted(
            by_band[band],
            key=lambda row: (_rank(seed, f"replay:{band}", str(row["id"]).strip()), str(row["id"])),
        )
        chosen.extend(ranked[: quotas.get(band, 0)])
    chosen.sort(key=lambda row: (_rank(seed, "replay-order", str(row["id"]).strip()), str(row["id"])))
    return chosen, total


def _assign_live_arms(
    selected: Sequence[Mapping[str, Any]],
    pinned_share: float,
    seed: int,
) -> dict[str, str]:
    total_pinned = int(math.floor(pinned_share * len(selected) + 0.5))
    total_pinned = max(0, min(total_pinned, len(selected)))
    by_band: dict[str, list[Mapping[str, Any]]] = {band: [] for band in BAND_ORDER}
    for row in selected:
        band = _band_of(row.get("target_difficulty"))
        if band is not None:
            by_band[band].append(row)
    quotas = allocate_balanced(
        total_pinned,
        {band: len(by_band[band]) for band in BAND_ORDER},
        _rotate(BAND_ORDER, seed),
    )
    assignments: dict[str, str] = {}
    for band in BAND_ORDER:
        ranked = sorted(
            by_band[band],
            key=lambda row: (_rank(seed, f"pinned:{band}", str(row["id"]).strip()), str(row["id"])),
        )
        pinned_ids = {str(row["id"]).strip() for row in ranked[: quotas.get(band, 0)]}
        for row in by_band[band]:
            task_id = str(row["id"]).strip()
            assignments[task_id] = "pinned_included_open" if task_id in pinned_ids else "auto"
    return assignments


def _task_entry(
    row: Mapping[str, Any],
    arms: Mapping[str, str],
    trials: int,
    seed: int,
    live_arm: str,
) -> dict[str, Any]:
    task_id = str(row["id"]).strip()
    band = _band_of(row.get("target_difficulty"))
    category = str(row["category"]).strip()
    arm_order = [
        sorted(
            arms.values(),
            key=lambda arm: (_rank(seed, f"arm-order:{trial}", f"{task_id}:{arm}"), arm),
        )
        for trial in range(trials)
    ]
    return {
        "task_id": task_id,
        "band": band,
        "task_class": TASK_CLASS_BY_BAND[str(band)],
        "domain": CATEGORY_DOMAINS.get(category, DEFAULT_DOMAIN),
        "category": category,
        "issue_id": f"category:{category}",
        "difficulty": round(float(row["target_difficulty"]), 6),
        "prompt_sha256": _prompt_sha256(row.get("messages")),
        "trial_indices": list(range(trials)),
        "arm_order": arm_order,
        "live_arm": live_arm,
    }


def _planned_support(
    tasks: Sequence[Mapping[str, Any]],
    *,
    min_pairs: int,
    min_pairs_per_class: int,
    min_pairs_per_band: int,
) -> dict[str, Any]:
    """Whether a planned panel would meet every floor if executed in full.

    Counts distinct planned tasks, never trials. This is a planning projection
    only; an actual conclusion still needs live matched evidence validated by
    paired_report.validate_evidence.
    """
    band_counts = Counter(str(task["band"]) for task in tasks)
    class_counts = Counter(str(task["task_class"]) for task in tasks)
    shortfalls: list[str] = []
    if len(tasks) < min_pairs:
        shortfalls.append("too_few_distinct_tasks")
    for band in BAND_ORDER:
        if band_counts.get(band, 0) < min_pairs_per_band:
            shortfalls.append(f"band_underpowered:{band}")
    for task_class in sorted(paired_report.TASK_CLASSES):
        if class_counts.get(task_class, 0) < min_pairs_per_class:
            shortfalls.append(f"class_underpowered:{task_class}")
    return {
        "sufficient": not shortfalls,
        "distinct_tasks": len(tasks),
        "by_band": {band: band_counts.get(band, 0) for band in BAND_ORDER},
        "by_class": {task_class: class_counts.get(task_class, 0) for task_class in sorted(paired_report.TASK_CLASSES)},
        "shortfalls": shortfalls,
    }


def _call_plan(
    arms: Mapping[str, str],
    primary_tasks: Sequence[Mapping[str, Any]],
    replay_tasks: Sequence[Mapping[str, Any]],
    trials: int,
    baseline_model: str,
    auto_share: float,
    pinned_share: float,
) -> dict[str, Any]:
    """Separate actual planned live calls per route from offline combinations."""
    arm_names = [arms["candidate"], arms["incumbent"], arms["baseline"]]
    primary_tasks_n = len(primary_tasks)
    replay_tasks_n = len(replay_tasks)
    primary_per_arm = {arm: primary_tasks_n * trials for arm in arm_names}
    replay_per_arm = {arm: replay_tasks_n * trials for arm in arm_names}
    live_auto_tasks = sum(1 for task in primary_tasks if task.get("live_arm") == "auto")
    live_pinned_tasks = sum(1 for task in primary_tasks if task.get("live_arm") == "pinned_included_open")
    primary_live = (live_auto_tasks + live_pinned_tasks) * trials
    replay_live = replay_tasks_n * trials * 2
    return {
        "offline_combinations": {
            "definition": "planned paired control cells (distinct task x trial x declared arm); offline evaluation only, not live calls",
            "primary": {"per_arm": primary_per_arm, "total": sum(primary_per_arm.values())},
            "weave_replay": {"per_arm": replay_per_arm, "total": sum(replay_per_arm.values())},
            "total": sum(primary_per_arm.values()) + sum(replay_per_arm.values()),
        },
        "planned_live_calls": {
            "definition": "calls the later controlled live run would issue under the frozen 90/10 allocation and matched replay",
            "primary": {
                "auto": {
                    "share": auto_share,
                    "tasks": live_auto_tasks,
                    "trials_per_task": trials,
                    "calls": live_auto_tasks * trials,
                },
                "pinned_included_open": {
                    "share": pinned_share,
                    "model": baseline_model,
                    "tasks": live_pinned_tasks,
                    "trials_per_task": trials,
                    "calls": live_pinned_tasks * trials,
                },
                "total": primary_live,
            },
            "weave_replay": {
                "matched": True,
                "tasks": replay_tasks_n,
                "trials_per_task": trials,
                "per_arm": {
                    "auto": replay_tasks_n * trials,
                    "pinned_included_open": replay_tasks_n * trials,
                },
                "total": replay_live,
            },
            "total": primary_live + replay_live,
            "note": "Matched replay issues each replay task under both Auto and pinned included open; offline combinations count every declared policy arm per task/trial and are never live calls.",
        },
    }


def build_plan(
    *,
    tasks: Path,
    manifest: Path | None,
    panel_size: int,
    trials: int,
    seed: int,
    baseline_model: str,
    window_id: str,
    judge_version: str,
    harness_version: str,
    stopping_rule: str,
    primary_comparison: str,
    auto_share: float,
    pinned_share: float,
    replay_share: float,
    reliability_margin: float,
    quality_margin: float,
    bootstrap_replicates: int,
    min_pairs: int,
    min_pairs_per_class: int,
    min_pairs_per_band: int,
    policy_revision: str,
    model_build: str,
    provider_availability: str,
    pricing_mode: str,
    max_output_tokens: int,
    max_tool_calls: int,
    timeout_ms: int,
    retry_limit: int,
) -> tuple[dict[str, Any], int]:
    """Build the #387 comparison plan. Returns (plan, exit_code)."""
    if panel_size < 1:
        raise ValueError("panel_size must be >= 1")
    if not 1 <= trials <= MAX_TRIALS_PER_TASK:
        raise ValueError(f"trials must be in [1, {MAX_TRIALS_PER_TASK}]")
    for name, share in (("auto_share", auto_share), ("pinned_share", pinned_share)):
        number = _finite(share)
        if number is None or not 0.0 <= number <= 1.0:
            raise ValueError(f"{name} must be a finite number in [0, 1]")
    replay_number = _finite(replay_share)
    if replay_number is None or not 0.0 < replay_number <= 1.0:
        raise ValueError("replay_share must be a finite number in (0, 1]")
    if abs(auto_share + pinned_share - 1.0) > 1e-9:
        raise ValueError("auto_share + pinned_share must equal 1")
    if not _nonempty_str(baseline_model) or baseline_model.strip().lower() in NON_PINNED_BASELINE_NAMES:
        raise ValueError("baseline_model must be a pinned open model, not Auto or unknown")
    if baseline_model in (AUTO_ARM_CANDIDATE, AUTO_ARM_INCUMBENT):
        raise ValueError("baseline_model must differ from the Auto arm policy names")
    for name, value in (
        ("window_id", window_id),
        ("judge_version", judge_version),
        ("harness_version", harness_version),
        ("stopping_rule", stopping_rule),
        ("policy_revision", policy_revision),
        ("model_build", model_build),
        ("provider_availability", provider_availability),
        ("pricing_mode", pricing_mode),
    ):
        if not _nonempty_str(value):
            raise ValueError(f"{name} must be a nonempty string")
    if primary_comparison not in paired_report.COMPARISONS:
        raise ValueError(f"primary_comparison must be one of {paired_report.COMPARISONS}")
    if min_pairs < MIN_PAIRS_FLOOR:
        raise ValueError(f"min_pairs must be >= {MIN_PAIRS_FLOOR}")
    if min_pairs_per_class < MIN_PAIRS_PER_CLASS_FLOOR:
        raise ValueError(f"min_pairs_per_class must be >= {MIN_PAIRS_PER_CLASS_FLOOR}")
    if min_pairs_per_band < MIN_PAIRS_PER_BAND:
        raise ValueError(f"min_pairs_per_band must be >= {MIN_PAIRS_PER_BAND}")
    if not 200 <= bootstrap_replicates <= paired_report.MAX_REPLICATES:
        raise ValueError(f"bootstrap_replicates must be in [200, {paired_report.MAX_REPLICATES}]")
    for name, margin in (("reliability_margin", reliability_margin), ("quality_margin", quality_margin)):
        number = _finite(margin)
        if number is None or not 0.0 <= number <= 1.0:
            raise ValueError(f"{name} must be a finite number in [0, 1]")
    for name, value in (
        ("max_output_tokens", max_output_tokens),
        ("timeout_ms", timeout_ms),
    ):
        if isinstance(value, bool) or not isinstance(value, int) or value < 1:
            raise ValueError(f"{name} must be an integer >= 1")
    for name, value in (("max_tool_calls", max_tool_calls), ("retry_limit", retry_limit)):
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            raise ValueError(f"{name} must be an integer >= 0")

    tasks_bytes = tasks.read_bytes()
    total_lines = len([line for line in tasks_bytes.decode("utf-8").splitlines() if line.strip()])
    if manifest is not None:
        manifest_block = _verify_manifest(manifest, tasks_bytes, total_lines)
    else:
        manifest_block = {"path": None, "verified": False}
    usable, excluded_reasons, rows_read, excluded = _load_inventory(tasks)
    inventory_truncated = rows_read > MAX_INVENTORY_ROWS

    available: dict[str, int] = {band: 0 for band in BAND_ORDER}
    for row in usable:
        band = _band_of(row.get("target_difficulty"))
        if band is not None:
            available[band] += 1
    labelled_total = sum(available.values())
    requested = panel_size
    capped = min(panel_size, MAX_PANEL)
    quotas = _primary_quotas(capped, available, seed)
    selected_rows = _select_primary(usable, quotas, seed)
    selected_total = len(selected_rows)
    truncated = capped != requested or selected_total < capped

    arms = _arms(baseline_model)
    live_arms = _assign_live_arms(selected_rows, pinned_share, seed)
    primary_tasks = [
        _task_entry(row, arms, trials, seed, live_arms.get(str(row["id"]).strip(), "auto"))
        for row in selected_rows
    ]
    by_id = {entry["task_id"]: entry for entry in primary_tasks}
    replay_rows, replay_target = _select_replay(selected_rows, replay_share, seed)
    replay_tasks = [dict(by_id[str(row["id"]).strip()]) for row in replay_rows]

    band_counts = Counter(entry["band"] for entry in primary_tasks)
    class_counts = Counter(entry["task_class"] for entry in primary_tasks)
    replay_band_counts = Counter(entry["band"] for entry in replay_tasks)
    live_counts = Counter(entry["live_arm"] for entry in primary_tasks)

    planning_blocking: list[str] = []
    if manifest_block.get("verified") is not True:
        planning_blocking.append("inventory_manifest_unverified")
    if inventory_truncated:
        planning_blocking.append("inventory_rows_truncated")
    if truncated:
        planning_blocking.append("panel_truncated")
    if excluded_reasons:
        planning_blocking.append("missing_inventory_evidence")
    if selected_total == 0:
        planning_blocking.append("no_tasks_selected")
    if selected_total > 1 and pinned_share > 0 and live_counts.get("pinned_included_open", 0) == 0:
        planning_blocking.append("pinned_assignment_shortfall")
    ready_to_run = not planning_blocking
    planned_support = {
        "primary": _planned_support(
            primary_tasks,
            min_pairs=min_pairs,
            min_pairs_per_class=min_pairs_per_class,
            min_pairs_per_band=min_pairs_per_band,
        ),
        "weave_replay": _planned_support(
            replay_tasks,
            min_pairs=min_pairs,
            min_pairs_per_class=min_pairs_per_class,
            min_pairs_per_band=max(min_pairs_per_band, MIN_REPLAY_PER_BAND),
        ),
    }

    prompt_set_sha256 = hashlib.sha256(
        "\n".join(
            f"{entry['task_id']}:{entry['prompt_sha256']}" for entry in sorted(primary_tasks, key=lambda e: e["task_id"])
        ).encode("utf-8")
    ).hexdigest()

    comparison_plan = {
        "schema": COMPARISON_PLAN_SCHEMA,
        "issue": 387,
        "allocation": {
            "auto": auto_share,
            "pinned_included_open": pinned_share,
            "sum": round(auto_share + pinned_share, 12),
            "applied": {
                "auto": live_counts.get("auto", 0),
                "pinned_included_open": live_counts.get("pinned_included_open", 0),
            },
            "rule": "deterministic seeded, band-balanced 90/10 live assignment; every primary task is paired across all arms offline",
        },
        "bands": {name: [low, high] for name, low, high in BANDS},
        "task_class_by_band": dict(TASK_CLASS_BY_BAND),
        "prompt_set_sha256": prompt_set_sha256,
        "inventory": {
            "path": _display_path(tasks),
            "sha256": hashlib.sha256(tasks_bytes).hexdigest(),
            "rows_read": rows_read,
            "available": labelled_total,
            "truncated": inventory_truncated,
            "manifest": manifest_block,
            "independent_check": "manifest sha256, count, frozen flag and provenance verified"
            if manifest_block.get("verified") is True
            else "manifest not verified; comparison cannot be promoted",
            "excluded": excluded,
            "excluded_reasons": excluded_reasons,
        },
        "primary": {
            "requested": requested,
            "max_panel": MAX_PANEL,
            "selected": selected_total,
            "trials_per_task": trials,
            "trial_indices": list(range(trials)),
            "truncated": truncated,
            "bands": {
                band: {"available": available[band], "selected": band_counts.get(band, 0)}
                for band in BAND_ORDER
            },
            "classes": {task_class: class_counts.get(task_class, 0) for task_class in sorted(paired_report.TASK_CLASSES)},
            "tasks": primary_tasks,
        },
        "weave_replay": {
            "client": "weave",
            "matched": True,
            "share": replay_share,
            "target": replay_target,
            "selected": len(replay_tasks),
            "stratified_by": "band",
            "bands": {band: replay_band_counts.get(band, 0) for band in BAND_ORDER},
            "matched_arms": sorted(arms.values()),
            "tasks": replay_tasks,
            "note": "Matched replay reuses the primary task prompt hash, budgets and trial indices; every arm runs the same replay prompt.",
        },
        "budget": {
            "max_output_tokens": max_output_tokens,
            "max_tool_calls": max_tool_calls,
            "timeout_ms": timeout_ms,
            "retry_limit": retry_limit,
            "stopping_rule": stopping_rule,
            "equal_across_arms": True,
            "equal_prompts": True,
        },
        "evidence": _evidence_block(),
        "public_benchmark_compatibility": _public_benchmark_compatibility(),
        "planning": {
            "ready_to_run": ready_to_run,
            "blocking": planning_blocking,
            "note": "A ready-to-run plan has a verified inventory, an untruncated panel and frozen prompts/budgets. Readiness is not evidence and never promotes.",
        },
        "conclusion": {
            "supported": False,
            "reason": "Offline plan only: no actual matched evidence has been recorded. paired_report validates distinct live matched tasks per comparison against every predeclared floor for primary and matched Weave replay evidence, and requires every planned task to be matched in the actual rows.",
            "planned_support": planned_support,
        },
        "call_plan": _call_plan(
            arms, primary_tasks, replay_tasks, trials, baseline_model, auto_share, pinned_share
        ),
        "promotion": {
            "allowed": False,
            "required": {
                "min_pairs": min_pairs,
                "min_pairs_per_class": min_pairs_per_class,
                "min_pairs_per_band": min_pairs_per_band,
                "min_replay_per_band": MIN_REPLAY_PER_BAND,
                "requires_all_bands": True,
                "requires_known_serving_identity": True,
                "requires_verified_costs": True,
                "requires_verified_manifest": True,
                "requires_live_distinct_matched_tasks": True,
                "requires_live_weave_replay": True,
            },
            "note": "A plan itself never promotes; promotion needs live, distinct matched tasks per comparison meeting every floor for primary and matched Weave replay evidence, with every planned task matched in the actual rows. Missing, synthetic-only or underpowered Weave evidence never promotes.",
        },
        "live_run": {
            "approval_required": True,
            "budget_required": True,
            "note": "Offline planning only: no live run, inference, spend, client install, deploy or serving change happens here; a later controlled live run needs approval and a budget before executing this plan.",
        },
    }

    plan: dict[str, Any] = {
        "schema": paired_report.PLAN_SCHEMA,
        "window_id": window_id,
        "judge_version": judge_version,
        "harness_version": harness_version,
        "baseline_model": baseline_model,
        "stopping_rule": stopping_rule,
        "primary_comparison": primary_comparison,
        "arms": arms,
        "freeze": {
            "policy": policy_revision,
            "model_build": model_build,
            "provider_availability": provider_availability,
            "pricing_mode": pricing_mode,
            "prompt_set_sha256": prompt_set_sha256,
            "inventory_sha256": hashlib.sha256(tasks_bytes).hexdigest(),
            "plan_schema": COMPARISON_PLAN_SCHEMA,
            "bench_issue": 387,
        },
        "reliability_margin": reliability_margin,
        "quality_margin": quality_margin,
        "min_pairs": min_pairs,
        "min_pairs_per_class": min_pairs_per_class,
        "bootstrap_replicates": bootstrap_replicates,
        "seed": seed,
        "comparison_plan": comparison_plan,
    }
    paired_report.validate_plan(plan)
    return plan, 0 if ready_to_run else 2


def render_markdown(plan: Mapping[str, Any]) -> str:
    cp = plan["comparison_plan"]
    lines = [
        "# Offline #387 comparison plan",
        "",
        f"Window: `{plan['window_id']}` — judge `{plan['judge_version']}`, harness `{plan['harness_version']}`, seed `{plan['seed']}`",
        f"Pinned open baseline: `{plan['baseline_model']}`",
        f"Planning ready to run: **{'yes' if cp['planning']['ready_to_run'] else 'no'}**"
        + (f" (blocking: {', '.join(cp['planning']['blocking'])})" if cp["planning"]["blocking"] else ""),
        "Conclusion supported: **no** (plan only; actual live matched evidence is required)",
        "Promotable: **no** (a plan never promotes)",
        "",
        "## Allocation",
        "",
        f"Live mix: Auto {cp['allocation']['auto']:.0%} / pinned included open {cp['allocation']['pinned_included_open']:.0%} "
        f"(assigned {cp['allocation']['applied']['auto']} auto, {cp['allocation']['applied']['pinned_included_open']} pinned).",
        "",
        "All primary tasks run paired across every arm with identical prompts, budgets and trial indices; arm order is seeded per task and trial.",
        "",
        "## Primary panel",
        "",
        f"Requested {cp['primary']['requested']}, selected {cp['primary']['selected']} (max {cp['primary']['max_panel']}), "
        f"{cp['primary']['trials_per_task']} trial(s) per task per arm.",
        "",
        "| band | available | selected | replay |",
        "|---|---:|---:|---:|",
    ]
    for band in BAND_ORDER:
        band_info = cp["primary"]["bands"][band]
        lines.append(
            f"| {band} | {band_info['available']} | {band_info['selected']} | {cp['weave_replay']['bands'].get(band, 0)} |"
        )
    lines += [
        "",
        f"Matched Weave replay: {cp['weave_replay']['selected']} task(s) "
        f"(target {cp['weave_replay']['target']}, share {cp['weave_replay']['share']:.0%}), stratified by band, paired across arms.",
        "",
        "## Planned support vs floors",
        "",
        "Distinct planned tasks per scope (trials are not counted); actual evidence is validated separately by paired_report.",
        "",
        "| scope | distinct tasks | sufficient | shortfalls |",
        "|---|---:|---|---|",
    ]
    for scope in ("primary", "weave_replay"):
        support = cp["conclusion"]["planned_support"][scope]
        lines.append(
            f"| {scope} | {support['distinct_tasks']} | {'yes' if support['sufficient'] else 'no'} "
            f"| {', '.join(support['shortfalls']) or '—'} |"
        )
    calls = cp["call_plan"]
    lines += [
        "",
        "## Calls",
        "",
        f"Offline paired combinations: {calls['offline_combinations']['total']} "
        f"(primary {calls['offline_combinations']['primary']['total']}, replay {calls['offline_combinations']['weave_replay']['total']}); not live calls.",
        f"Planned live calls: {calls['planned_live_calls']['total']} "
        f"(primary auto {calls['planned_live_calls']['primary']['auto']['calls']}, "
        f"pinned {calls['planned_live_calls']['primary']['pinned_included_open']['calls']}, "
        f"matched replay {calls['planned_live_calls']['weave_replay']['total']}).",
        "",
        "## Fidelity and compatibility",
        "",
        "- Preserve failures, unknown serving identity (\"unknown\" fails closed), null costs (never imputed), corrections and elapsed_ms.",
        "- Public benchmark criteria: comparable observations need the same harness, reasoning_effort and budget; flagged or excluded builds never seed a baseline.",
        "- This planner makes no network call, live inference, spend, deploy or serving change. A later live run needs approval and a budget.",
        "",
    ]
    return "\n".join(lines)


def _check_output_paths(args: argparse.Namespace) -> None:
    outputs = [(flag, p) for flag, p in (("--json-out", args.json_out), ("--markdown-out", args.markdown_out)) if p is not None]
    inputs = [args.tasks] + ([args.manifest] if args.manifest is not None else [])
    for i, (flag, out) in enumerate(outputs):
        for other in inputs + [p for _, p in outputs[i + 1 :]]:
            if out.resolve() == other.resolve() or (out.exists() and other.exists() and os.path.samefile(out, other)):
                raise ValueError(f"{flag} aliases {other}; plan outputs must not overwrite inputs or each other")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Offline #387 comparison plan (Auto vs pinned open, matched Weave replay).")
    parser.add_argument("--tasks", type=Path, default=DEFAULT_TASKS, help="synthetic task inventory JSONL")
    parser.add_argument("--manifest", type=Path, default=None, help="frozen inventory manifest (defaults to the holdout manifest)")
    parser.add_argument("--panel-size", type=int, default=DEFAULT_PANEL_SIZE)
    parser.add_argument("--trials", type=int, default=DEFAULT_TRIALS)
    parser.add_argument("--seed", type=int, default=387)
    parser.add_argument("--baseline-model", required=True, help="preselected pinned included open model")
    parser.add_argument("--window-id", required=True)
    parser.add_argument("--judge-version", required=True)
    parser.add_argument("--harness-version", required=True)
    parser.add_argument("--stopping-rule", default=DEFAULT_STOPPING_RULE)
    parser.add_argument("--primary-comparison", default="candidate_vs_incumbent", choices=paired_report.COMPARISONS)
    parser.add_argument("--auto-share", type=float, default=DEFAULT_AUTO_SHARE)
    parser.add_argument("--pinned-share", type=float, default=DEFAULT_PINNED_SHARE)
    parser.add_argument("--replay-share", type=float, default=DEFAULT_REPLAY_SHARE)
    parser.add_argument("--reliability-margin", type=float, default=0.05)
    parser.add_argument("--quality-margin", type=float, default=0.05)
    parser.add_argument("--bootstrap-replicates", type=int, default=200)
    parser.add_argument("--min-pairs", type=int, default=MIN_PAIRS_FLOOR)
    parser.add_argument("--min-pairs-per-class", type=int, default=MIN_PAIRS_PER_CLASS_FLOOR)
    parser.add_argument("--min-pairs-per-band", type=int, default=MIN_PAIRS_PER_BAND)
    parser.add_argument("--policy-revision", default="unfrozen")
    parser.add_argument("--model-build", default="unfrozen")
    parser.add_argument("--provider-availability", default="unfrozen")
    parser.add_argument("--pricing-mode", default="included-first")
    parser.add_argument("--max-output-tokens", type=int, default=1024)
    parser.add_argument("--max-tool-calls", type=int, default=8)
    parser.add_argument("--timeout-ms", type=int, default=120000)
    parser.add_argument("--retry-limit", type=int, default=0)
    parser.add_argument("--json-out", type=Path, help="write the JSON plan here")
    parser.add_argument("--markdown-out", type=Path, help="write the Markdown summary here")
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        _check_output_paths(args)
        manifest = args.manifest
        if manifest is None and args.tasks.resolve() == DEFAULT_TASKS.resolve() and DEFAULT_MANIFEST.is_file():
            manifest = DEFAULT_MANIFEST
        plan, exit_code = build_plan(
            tasks=args.tasks,
            manifest=manifest,
            panel_size=args.panel_size,
            trials=args.trials,
            seed=args.seed,
            baseline_model=args.baseline_model,
            window_id=args.window_id,
            judge_version=args.judge_version,
            harness_version=args.harness_version,
            stopping_rule=args.stopping_rule,
            primary_comparison=args.primary_comparison,
            auto_share=args.auto_share,
            pinned_share=args.pinned_share,
            replay_share=args.replay_share,
            reliability_margin=args.reliability_margin,
            quality_margin=args.quality_margin,
            bootstrap_replicates=args.bootstrap_replicates,
            min_pairs=args.min_pairs,
            min_pairs_per_class=args.min_pairs_per_class,
            min_pairs_per_band=args.min_pairs_per_band,
            policy_revision=args.policy_revision,
            model_build=args.model_build,
            provider_availability=args.provider_availability,
            pricing_mode=args.pricing_mode,
            max_output_tokens=args.max_output_tokens,
            max_tool_calls=args.max_tool_calls,
            timeout_ms=args.timeout_ms,
            retry_limit=args.retry_limit,
        )
    except (ValueError, OSError) as exc:
        print(f"input error: {exc}", file=sys.stderr)
        return 1
    markdown = render_markdown(plan)
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(plan, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    print(markdown, end="")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
