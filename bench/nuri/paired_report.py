#!/usr/bin/env python3
"""Offline paired evidence report for Auto vs a fixed open baseline (#436).

Standard library only. Reads an operator-assembled trial JSONL (task_id,
policy, trial, status, first_pass, elapsed_ms, corrections, cost_usd (null
when unknown), served_model, issue_id, task_class, domain, window_id,
judge_version, harness_version) and a predeclared plan that freezes the window, judge,
harness and decision margins before any outcome is viewed. The #385 pilot
(bench/nuri/repo_tasks.py, PR #445) consumes submission JSON and emits
aggregate reports; it does not emit this trial JSONL. Operators assemble
trial rows from their own harness runs. docs/NURI-PAIRED-REPORT.md documents
the schema, the offline rerun and the decision rules.

Arms: candidate Auto, incumbent Auto, one preselected strong fixed open
model, and an optional upstream arm (descriptive only, never gates a
decision). Outcomes are paired by task_id; only tasks present in both arms of
a comparison enter its statistics. Missing pairs are reported and block any
conclusion they could change. The 95% interval is a percentile cluster
bootstrap resampling whole issues, so repeated runs of one task family never
count as independent evidence.

Decision order is reliability first, then quality, then price/speed.
Every comparison gates the decision, not only the primary one, and every
task class with paired evidence must be sufficient and free of regressions.
Three paired gates run on every comparison and class: success reliability
(reliability_margin), first-pass non-regression (quality_margin) and
availability — the paired unanswered (timeout, unserved, or failed with a
provider/quota refusal) rate, gated separately from correctness so a
success-rate gain never hides new endpoint failures.
Regressions beyond the predeclared margin are rejected; a quality upgrade
needs a positive gain whose interval excludes zero; a cheaper or faster
route on simple tasks is allowed only when simple-task quality is
demonstrably within the preset margin. When a comparison still has missing
pairs (one-sided tasks or mismatched trial sets), promotion fails closed even
when the worst-case check passes: a
missing task could overturn a class conclusion. Measurement failures leave
grading unknown and fail closed. Global promotion requires paired evidence
in every task class. Unknown costs stay unknown and are never treated as
expensive.
Insufficient support, inconclusive gates and unverified billing fail closed
and retain current routing. The report recommends; it never activates, deploys or
schedules anything, makes no network call and writes nothing but its two
report files.

Run with the system interpreter:
    python3 bench/nuri/paired_report.py \
        --trials bench/nuri/paired_example_trials.jsonl \
        --plan bench/nuri/paired_example_plan.json \
        --json-out /tmp/paired_report.json --markdown-out /tmp/paired_report.md

Exit codes: 0 settled recommendation (promote_candidate or no_change),
2 fail-closed (insufficient_evidence, inconclusive or reject_regression;
report still written, current routing retained), 1 input error.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import random
import statistics
import sys
from dataclasses import dataclass, field
from hashlib import sha256
from pathlib import Path
from typing import Any, Mapping, Sequence

PLAN_SCHEMA = "nuri_paired_plan_v1"
REPORT_SCHEMA = "nuri_paired_report_v1"
STATUSES = {"success", "failed", "timeout", "unserved", "unfinished"}
FAILURE_KINDS = {"provider", "quota", "wrong_answer", "measurement"}
TASK_CLASSES = {"simple", "difficult"}
COMPARISONS = ("candidate_vs_incumbent", "candidate_vs_baseline")
EPS = 1e-9
MAX_REPLICATES = 10000
MAX_TRIALS = 100000


def _finite(value: object) -> float | None:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def _nonempty_str(value: object) -> bool:
    return isinstance(value, str) and bool(value.strip())


def load_plan(path: Path) -> dict[str, Any]:
    """Parse and validate the predeclared plan; fail closed on any defect."""
    return validate_plan(json.loads(path.read_text(encoding="utf-8")))


def validate_plan(plan: Any) -> dict[str, Any]:
    """Validate an already-parsed plan object; fail closed on any defect."""
    if not isinstance(plan, dict) or plan.get("schema") != PLAN_SCHEMA:
        raise ValueError(f"plan schema must be {PLAN_SCHEMA}")
    errors: list[str] = []
    for key in ("window_id", "judge_version", "harness_version", "baseline_model", "stopping_rule"):
        if not _nonempty_str(plan.get(key)):
            errors.append(f"plan.{key} must be a nonempty string")
    arms = plan.get("arms")
    if not isinstance(arms, dict):
        errors.append("plan.arms must be an object")
        arms = {}
    for role in ("candidate", "incumbent", "baseline"):
        if not _nonempty_str(arms.get(role)):
            errors.append(f"plan.arms.{role} must be a nonempty policy name")
    if "upstream" in arms and not _nonempty_str(arms.get("upstream")):
        errors.append("plan.arms.upstream must be a nonempty policy name when present")
    names = [arms.get(role) for role in ("candidate", "incumbent", "baseline", "upstream") if arms.get(role)]
    if len(names) != len(set(names)):
        errors.append("plan.arms policy names must be distinct")
    if plan.get("primary_comparison") not in COMPARISONS:
        errors.append(f"plan.primary_comparison must be one of {COMPARISONS}")
    if not isinstance(plan.get("freeze"), dict) or not plan.get("freeze"):
        errors.append("plan.freeze must be a nonempty object recording the frozen window")
    for key in ("reliability_margin", "quality_margin"):
        margin = _finite(plan.get(key))
        if margin is None or not 0.0 <= margin <= 1.0:
            errors.append(f"plan.{key} must be a finite number in [0, 1]")
    min_pairs = plan.get("min_pairs")
    if isinstance(min_pairs, bool) or not isinstance(min_pairs, int) or min_pairs < 2:
        errors.append("plan.min_pairs must be an integer >= 2")
    per_class = plan.get("min_pairs_per_class")
    if isinstance(per_class, bool) or not isinstance(per_class, int) or per_class < 1:
        errors.append("plan.min_pairs_per_class must be an integer >= 1")
    replicates = plan.get("bootstrap_replicates")
    if isinstance(replicates, bool) or not isinstance(replicates, int) or not 200 <= replicates <= MAX_REPLICATES:
        errors.append(f"plan.bootstrap_replicates must be an integer in [200, {MAX_REPLICATES}]")
    seed = plan.get("seed")
    if isinstance(seed, bool) or not isinstance(seed, int):
        errors.append("plan.seed must be an integer")
    if errors:
        raise ValueError("; ".join(errors))
    return plan


def load_trials(path: Path, plan: Mapping[str, Any]) -> list[dict[str, Any]]:
    """Parse worker trial JSONL and validate every row against the plan."""
    arms = plan["arms"]
    policies = {arms[role] for role in ("candidate", "incumbent", "baseline", "upstream") if arms.get(role)}
    trials: list[dict[str, Any]] = []
    errors: list[str] = []
    seen: set[tuple[str, str, int]] = set()
    meta: dict[str, tuple[str, str, str]] = {}
    for lineno, line in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        if not line.strip():
            continue
        if len(trials) >= MAX_TRIALS:
            errors.append(f"line {lineno}: more than {MAX_TRIALS} trials")
            break
        try:
            row = json.loads(line)
        except json.JSONDecodeError as exc:
            errors.append(f"line {lineno}: invalid JSON ({exc})")
            continue
        if not isinstance(row, dict):
            errors.append(f"line {lineno}: trial must be an object")
            continue
        where = f"line {lineno}"
        task_id, policy = row.get("task_id"), row.get("policy")
        if not _nonempty_str(task_id) or not _nonempty_str(policy):
            errors.append(f"{where}: task_id and policy must be nonempty strings")
            continue
        if policy not in policies:
            errors.append(f"{where}: policy {policy!r} is not a declared arm")
        trial = row.get("trial")
        if isinstance(trial, bool) or not isinstance(trial, int) or trial < 0:
            errors.append(f"{where}: trial must be an integer >= 0")
            continue
        key = (task_id, policy, trial)
        if key in seen:
            errors.append(f"{where}: duplicate trial {key}")
        seen.add(key)
        status = row.get("status")
        if status not in STATUSES:
            errors.append(f"{where}: status must be one of {sorted(STATUSES)}")
        first_pass = row.get("first_pass")
        if not isinstance(first_pass, bool):
            errors.append(f"{where}: first_pass must be a boolean")
        corrections = row.get("corrections")
        if isinstance(corrections, bool) or not isinstance(corrections, int) or corrections < 0:
            errors.append(f"{where}: corrections must be an integer >= 0")
        elapsed = _finite(row.get("elapsed_ms"))
        if elapsed is None or elapsed < 0:
            errors.append(f"{where}: elapsed_ms must be a finite number >= 0")
        # cost_usd may be null: the run could not measure or verify billing.
        # The unknown value is preserved as null, never imputed to 0.
        if "cost_usd" not in row:
            errors.append(f"{where}: cost_usd must be a finite number >= 0 or null when unknown")
        elif row.get("cost_usd") is not None:
            cost = _finite(row.get("cost_usd"))
            if cost is None or cost < 0:
                errors.append(f"{where}: cost_usd must be a finite number >= 0 or null when unknown")
        if not _nonempty_str(row.get("served_model")):
            errors.append(f"{where}: served_model must be a nonempty string")
        for key_name in ("issue_id", "domain"):
            if not _nonempty_str(row.get(key_name)):
                errors.append(f"{where}: {key_name} must be a nonempty string")
        if row.get("task_class") not in TASK_CLASSES:
            errors.append(f"{where}: task_class must be one of {sorted(TASK_CLASSES)}")
        if row.get("window_id") != plan["window_id"]:
            errors.append(f"{where}: window_id does not match the frozen plan window")
        if row.get("judge_version") != plan["judge_version"]:
            errors.append(f"{where}: judge_version does not match the frozen plan judge")
        if row.get("harness_version") != plan["harness_version"]:
            errors.append(f"{where}: harness_version does not match the frozen plan harness")
        if status == "failed" and row.get("failure_kind") not in FAILURE_KINDS:
            errors.append(f"{where}: failed trials need failure_kind in {sorted(FAILURE_KINDS)}")
        if status == "success" and "failure_kind" in row:
            errors.append(f"{where}: failure_kind is only valid on failed trials")
        if status != "success" and first_pass is True:
            errors.append(f"{where}: first_pass requires status success")
        if first_pass is True and corrections != 0:
            errors.append(f"{where}: first_pass requires zero corrections")
        if policy == arms.get("baseline") and row.get("served_model") != plan["baseline_model"]:
            errors.append(f"{where}: baseline arm served {row.get('served_model')!r}, not the preselected model")
        identity = (row.get("issue_id"), row.get("task_class"), row.get("domain"))
        if task_id in meta and meta[task_id] != identity:
            errors.append(f"{where}: task {task_id} has inconsistent issue_id/task_class/domain across arms")
        meta[task_id] = identity
        trials.append(row)
    if errors:
        raise ValueError("; ".join(errors[:20]) + (f" (+{len(errors) - 20} more)" if len(errors) > 20 else ""))
    if not trials:
        raise ValueError("no trials found")
    return trials


def _unanswered(row: Mapping[str, Any]) -> bool:
    """A trial the endpoint never answered: terminal timeout/unserved, or a
    failed trial refused by provider/quota. Wrong answers are answered."""
    return row["status"] in {"timeout", "unserved"} or (
        row["status"] == "failed" and row.get("failure_kind") in {"provider", "quota"}
    )


def _unknown_identity(row: Mapping[str, Any]) -> bool:
    """A trial whose served model is the literal placeholder "unknown"."""
    served = row.get("served_model")
    return isinstance(served, str) and served.strip().lower() == "unknown"


@dataclass
class ArmSummary:
    policy: str
    tasks: int
    trials: int
    success_rate: float
    first_pass_rate: float
    endpoint_failures: int
    wrong_answers: int
    measurement_failures: int
    unanswered: int
    unfinished: int
    cost_usd_total: float | None
    cost_per_success: float | None
    mean_elapsed_ms: float
    mean_corrections: float
    served_models: list[str]
    unknown_cost_trials: int = 0
    unknown_serving_identity: int = 0
    outcomes: dict[str, dict[str, Any]] = field(default_factory=dict)


def summarize_arm(policy: str, rows: Sequence[Mapping[str, Any]]) -> ArmSummary:
    if not rows:
        return ArmSummary(
            policy=policy, tasks=0, trials=0, success_rate=0.0, first_pass_rate=0.0,
            endpoint_failures=0, wrong_answers=0, measurement_failures=0, unanswered=0,
            unfinished=0, cost_usd_total=0.0, cost_per_success=None, mean_elapsed_ms=0.0,
            mean_corrections=0.0, served_models=[], unknown_cost_trials=0, unknown_serving_identity=0,
        )
    by_task: dict[str, list[Mapping[str, Any]]] = {}
    for row in rows:
        by_task.setdefault(row["task_id"], []).append(row)
    outcomes: dict[str, dict[str, Any]] = {}
    for task_id, task_rows in sorted(by_task.items()):
        known_costs = [r["cost_usd"] for r in task_rows if r["cost_usd"] is not None]
        outcomes[task_id] = {
            "issue_id": task_rows[0]["issue_id"],
            "task_class": task_rows[0]["task_class"],
            "domain": task_rows[0]["domain"],
            "success": statistics.fmean(1.0 if r["status"] == "success" else 0.0 for r in task_rows),
            "first_pass": statistics.fmean(1.0 if r["first_pass"] else 0.0 for r in task_rows),
            "unanswered": statistics.fmean(1.0 if _unanswered(r) else 0.0 for r in task_rows),
            "cost": statistics.fmean(known_costs) if len(known_costs) == len(task_rows) else None,
            "elapsed": statistics.fmean(r["elapsed_ms"] for r in task_rows),
            "corrections": statistics.fmean(r["corrections"] for r in task_rows),
            "trials": len(task_rows),
            "trial_ids": sorted(r["trial"] for r in task_rows),
            "served_models": sorted({r["served_model"] for r in task_rows}),
        }
    endpoint = sum(1 for r in rows if _unanswered(r))
    successes = sum(1 for r in rows if r["status"] == "success")
    unknown_costs = sum(1 for r in rows if r["cost_usd"] is None)
    cost_total = None if unknown_costs else sum(r["cost_usd"] for r in rows)
    return ArmSummary(
        policy=policy,
        tasks=len(outcomes),
        trials=len(rows),
        success_rate=statistics.fmean(o["success"] for o in outcomes.values()),
        first_pass_rate=statistics.fmean(o["first_pass"] for o in outcomes.values()),
        endpoint_failures=endpoint,
        wrong_answers=sum(1 for r in rows if r.get("failure_kind") == "wrong_answer"),
        measurement_failures=sum(1 for r in rows if r.get("failure_kind") == "measurement"),
        unanswered=sum(1 for r in rows if _unanswered(r)),
        unfinished=sum(1 for r in rows if r["status"] == "unfinished"),
        cost_usd_total=cost_total,
        cost_per_success=cost_total / successes if cost_total is not None and successes else None,
        mean_elapsed_ms=statistics.fmean(r["elapsed_ms"] for r in rows),
        mean_corrections=statistics.fmean(r["corrections"] for r in rows),
        served_models=sorted({r["served_model"] for r in rows}),
        unknown_cost_trials=unknown_costs,
        unknown_serving_identity=sum(1 for r in rows if _unknown_identity(r)),
        outcomes=outcomes,
    )


def cluster_bootstrap_ci(
    clusters: Mapping[str, Sequence[float]], replicates: int, seed: int
) -> tuple[float, float, float]:
    """Point mean and percentile 95% CI, resampling whole issue clusters."""
    groups = list(clusters.values())
    flat = [d for group in groups for d in group]
    if not flat:
        return 0.0, 0.0, 0.0
    point = statistics.fmean(flat)
    if len(groups) < 2:
        return point, point, point
    rng = random.Random(seed)
    means = []
    for _ in range(replicates):
        sample = [groups[rng.randrange(len(groups))] for _ in range(len(groups))]
        means.append(statistics.fmean(d for group in sample for d in group))
    means.sort()
    lo = means[int(0.025 * (replicates - 1))]
    hi = means[int(0.975 * (replicates - 1))]
    return point, lo, hi


def _clusters(outcomes_a: Mapping[str, Any], outcomes_b: Mapping[str, Any], pairs: Sequence[str], key: str) -> dict[str, list[float]]:
    clusters: dict[str, list[float]] = {}
    for task_id in pairs:
        diff = outcomes_a[task_id][key] - outcomes_b[task_id][key]
        clusters.setdefault(outcomes_a[task_id]["issue_id"], []).append(diff)
    return clusters


def _reliability_verdict(ci: tuple[float, float], margin: float) -> str:
    _, lo, hi = ci
    if hi < -margin:
        return "reject_regression"
    if lo < -margin:
        return "inconclusive"
    return "pass_reliability"


_SEVERITY = {"pass_reliability": 0, "inconclusive": 1, "reject_regression": 2}
# (label, diff key, CI key, margin key) for the per-class gates in decide().
_CLASS_GATES = (
    ("reliability", "mean_diff", "ci95", "reliability_margin"),
    ("first-pass quality", "first_pass_diff", "first_pass_ci95", "quality_margin"),
    ("availability", "availability_diff", "availability_ci95", "reliability_margin"),
)


@dataclass
class Comparison:
    name: str
    pairs: int
    missing: list[str]
    trial_mismatch: list[str]
    wins: int
    losses: int
    ties: int
    mean_diff: float
    ci95: tuple[float, float]
    first_pass_diff: float
    first_pass_ci95: tuple[float, float]
    availability_diff: float
    availability_ci95: tuple[float, float]
    by_class: dict[str, dict[str, Any]]
    verdict: str
    reasons: list[str]


def compare(
    name: str,
    arm_a: ArmSummary,
    arm_b: ArmSummary,
    plan: Mapping[str, Any],
) -> Comparison:
    """Paired comparison of arm A against arm B on identical task/trial sets.

    A task is paired only when both arms ran the same trial indices for it;
    one-sided tasks and tasks with mismatched trial sets are missing pairs
    and enter the fail-closed sensitivity check.
    """
    shared = set(arm_a.outcomes) & set(arm_b.outcomes)
    trial_mismatch = sorted(
        t for t in shared if arm_a.outcomes[t]["trial_ids"] != arm_b.outcomes[t]["trial_ids"]
    )
    pairs = sorted(shared - set(trial_mismatch))
    missing = sorted((set(arm_a.outcomes) ^ set(arm_b.outcomes)) | set(trial_mismatch))
    clusters = _clusters(arm_a.outcomes, arm_b.outcomes, pairs, "success")
    fp_clusters = _clusters(arm_a.outcomes, arm_b.outcomes, pairs, "first_pass")
    # Availability improvement: control unanswered minus candidate unanswered,
    # so positive means the candidate left fewer tasks unanswered.
    av_clusters = _clusters(arm_b.outcomes, arm_a.outcomes, pairs, "unanswered")
    mean_diff, lo, hi = cluster_bootstrap_ci(clusters, plan["bootstrap_replicates"], plan["seed"])
    fp_diff, fp_lo, fp_hi = cluster_bootstrap_ci(fp_clusters, plan["bootstrap_replicates"], plan["seed"] + 1)
    av_diff, av_lo, av_hi = cluster_bootstrap_ci(av_clusters, plan["bootstrap_replicates"], plan["seed"] + 3)
    gates = (
        ("reliability", clusters, (mean_diff, lo, hi), plan["reliability_margin"]),
        ("first-pass quality", fp_clusters, (fp_diff, fp_lo, fp_hi), plan["quality_margin"]),
        ("availability", av_clusters, (av_diff, av_lo, av_hi), plan["reliability_margin"]),
    )
    diffs = [d for group in clusters.values() for d in group]
    wins = sum(1 for d in diffs if d > EPS)
    losses = sum(1 for d in diffs if d < -EPS)
    reasons: list[str] = []
    if trial_mismatch:
        reasons.append(f"trial sets differ across arms for {len(trial_mismatch)} tasks; excluded from pairing")
    if len(pairs) < plan["min_pairs"]:
        verdict = "insufficient"
        reasons.append(f"only {len(pairs)} paired tasks, need {plan['min_pairs']}")
    elif len(clusters) < 2:
        verdict = "insufficient"
        reasons.append("a single issue cluster cannot estimate sampling variance")
    else:
        verdict = "pass_reliability"
        for label, _gate_clusters, ci, margin in gates:
            gate_verdict = _reliability_verdict(ci, margin)
            if _SEVERITY[gate_verdict] > _SEVERITY[verdict]:
                verdict = gate_verdict
            if gate_verdict == "reject_regression":
                reasons.append(f"{label} regression beyond the predeclared margin")
            elif gate_verdict == "inconclusive":
                reasons.append(f"{label} interval crosses the predeclared margin")
        # Fail closed: missing pairs that could change any gate block it.
        if missing and len(pairs) + len(missing) >= plan["min_pairs"]:
            for label, gate_clusters, ci, margin in gates:
                gate_verdict = _reliability_verdict(ci, margin)
                blocked = False
                for sign, sign_label in ((-1.0, "all losses"), (+1.0, "all wins")):
                    augmented = {k: list(v) for k, v in gate_clusters.items()}
                    for i, task_id in enumerate(missing):
                        augmented[f"missing-{i}"] = [sign]
                    worst = _reliability_verdict(
                        cluster_bootstrap_ci(augmented, plan["bootstrap_replicates"], plan["seed"]),
                        margin,
                    )
                    if worst != gate_verdict:
                        verdict = "insufficient"
                        reasons.append(f"missing pairs could change the decision ({label} gate, {sign_label} case)")
                        blocked = True
                        break
                if blocked:
                    break
    by_class: dict[str, dict[str, Any]] = {}
    for task_class in sorted(TASK_CLASSES):
        class_pairs = [t for t in pairs if arm_a.outcomes[t]["task_class"] == task_class]
        class_clusters = _clusters(arm_a.outcomes, arm_b.outcomes, class_pairs, "success")
        class_fp = _clusters(arm_a.outcomes, arm_b.outcomes, class_pairs, "first_pass")
        class_av = _clusters(arm_b.outcomes, arm_a.outcomes, class_pairs, "unanswered")
        c_diff, c_lo, c_hi = cluster_bootstrap_ci(class_clusters, plan["bootstrap_replicates"], plan["seed"] + 2)
        f_diff, f_lo, f_hi = cluster_bootstrap_ci(class_fp, plan["bootstrap_replicates"], plan["seed"] + 4)
        a_diff, a_lo, a_hi = cluster_bootstrap_ci(class_av, plan["bootstrap_replicates"], plan["seed"] + 5)
        by_class[task_class] = {
            "pairs": len(class_pairs),
            "mean_diff": c_diff,
            "ci95": [c_lo, c_hi],
            "first_pass_diff": f_diff,
            "first_pass_ci95": [f_lo, f_hi],
            "availability_diff": a_diff,
            "availability_ci95": [a_lo, a_hi],
            "sufficient": len(class_pairs) >= plan["min_pairs_per_class"] and len(class_clusters) >= 2,
        }
    return Comparison(
        name=name,
        pairs=len(pairs),
        missing=missing,
        trial_mismatch=trial_mismatch,
        wins=wins,
        losses=losses,
        ties=len(diffs) - wins - losses,
        mean_diff=mean_diff,
        ci95=(lo, hi),
        first_pass_diff=fp_diff,
        first_pass_ci95=(fp_lo, fp_hi),
        availability_diff=av_diff,
        availability_ci95=(av_lo, av_hi),
        by_class=by_class,
        verdict=verdict,
        reasons=reasons,
    )


def _class_cost_elapsed(rows: Sequence[Mapping[str, Any]], task_class: str) -> tuple[float | None, float]:
    class_rows = [r for r in rows if r["task_class"] == task_class]
    if not class_rows:
        return None, 0.0
    successes = sum(1 for r in class_rows if r["status"] == "success")
    if any(r["cost_usd"] is None for r in class_rows) or not successes:
        cost = None
    else:
        cost = sum(r["cost_usd"] for r in class_rows) / successes
    return cost, statistics.fmean(r["elapsed_ms"] for r in class_rows)


def decide(
    comparisons: Mapping[str, Comparison],
    plan: Mapping[str, Any],
    cand_summary: ArmSummary,
    inc_summary: ArmSummary,
    base_summary: ArmSummary,
    candidate_rows: Sequence[Mapping[str, Any]],
    incumbent_rows: Sequence[Mapping[str, Any]],
) -> tuple[str, list[str]]:
    """Reliability first, then quality, then price/speed. Never activates.

    Fail closed: every comparison and every task class with paired evidence
    gates the decision on success, first-pass quality and availability;
    measurement failures leave grading unknown, global promotion needs every
    task class, any missing pair blocks promotion, and unknown costs stay
    unknown.
    """
    reasons: list[str] = []
    for comp in comparisons.values():
        reasons.extend(f"{comp.name}: {r}" for r in comp.reasons)
    for role, summary in (("candidate", cand_summary), ("incumbent", inc_summary), ("baseline", base_summary)):
        if summary.measurement_failures:
            reasons.append(
                f"{role} arm has {summary.measurement_failures} measurement failures; unknown grading cannot support a decision"
            )
            return "inconclusive", reasons
    for role, summary in (("candidate", cand_summary), ("incumbent", inc_summary), ("baseline", base_summary)):
        if summary.unknown_serving_identity:
            reasons.append(
                f"{role} arm has {summary.unknown_serving_identity} trials with unknown served model identity; fail closed"
            )
            return "inconclusive", reasons
    if any(c.verdict == "insufficient" for c in comparisons.values()):
        return "insufficient_evidence", reasons
    if any(c.verdict == "reject_regression" for c in comparisons.values()):
        return "reject_regression", reasons
    if any(c.verdict == "inconclusive" for c in comparisons.values()):
        reasons.append("inconclusive reliability on a comparison; retaining current routing")
        return "inconclusive", reasons
    for comp in comparisons.values():
        for task_class, stats in sorted(comp.by_class.items()):
            if stats["pairs"] == 0:
                continue
            where = f"{comp.name}: {task_class} tasks"
            if not stats["sufficient"]:
                reasons.append(f"{where} lack support for a class-level conclusion")
                return "inconclusive", reasons
            for label, diff_key, ci_key, margin_key in _CLASS_GATES:
                class_verdict = _reliability_verdict((stats[diff_key], *stats[ci_key]), plan[margin_key])
                if class_verdict == "reject_regression":
                    reasons.append(f"{where} regress beyond the predeclared {label} margin")
                    return "reject_regression", reasons
                if class_verdict == "inconclusive":
                    reasons.append(f"{where} have inconclusive {label}; retaining current routing")
                    return "inconclusive", reasons
    if cand_summary.cost_per_success is None or inc_summary.cost_per_success is None:
        reasons.append("cost per success unknown for candidate or incumbent; billing unverified")
        return "inconclusive", reasons
    primary = comparisons[plan["primary_comparison"]]
    if primary.ci95[0] <= 0.0:
        reasons.append("no positive quality gain: primary interval includes zero")
        return "no_change", reasons
    cand_cost, cand_elapsed = _class_cost_elapsed(candidate_rows, "simple")
    inc_cost, inc_elapsed = _class_cost_elapsed(incumbent_rows, "simple")
    if cand_cost is None or inc_cost is None:
        reasons.append("simple-task cost per success unknown; no cheaper-route claim is made")
    cheaper = cand_cost is not None and inc_cost is not None and cand_cost < inc_cost - EPS
    faster = cand_elapsed < inc_elapsed - EPS
    if cheaper or faster:
        simple = primary.by_class["simple"]
        if not simple["sufficient"] or simple["ci95"][0] < -plan["quality_margin"]:
            reasons.append("cheaper/faster on simple tasks but simple-task quality is not demonstrably within margin")
            return "no_change", reasons
    for comp in comparisons.values():
        for task_class in sorted(TASK_CLASSES):
            if comp.by_class[task_class]["pairs"] == 0:
                reasons.append(f"{comp.name}: no paired {task_class} tasks; global promotion requires every task class")
                return "insufficient_evidence", reasons
    # Conservative backstop beyond the worst-case check: a missing pair can
    # overturn a class conclusion (e.g. a missing difficult task restored as
    # a timeout), so no promotion while any comparison has missing pairs.
    for comp in comparisons.values():
        if comp.missing:
            reasons.append(
                f"{comp.name}: {len(comp.missing)} missing pairs (one-sided tasks or mismatched trials); "
                "a missing task could overturn a class conclusion, so promotion fails closed"
            )
            return "insufficient_evidence", reasons
    reasons.append("reliability, availability and first-pass quality hold and the primary quality gain excludes zero")
    return "promote_candidate", reasons


def _route_changes(cand: ArmSummary, inc: ArmSummary) -> list[dict[str, Any]]:
    """Paired tasks whose served models differ between candidate and incumbent."""
    changes = []
    for task_id in sorted(set(cand.outcomes) & set(inc.outcomes)):
        a, b = cand.outcomes[task_id], inc.outcomes[task_id]
        if a["trial_ids"] != b["trial_ids"] or a["served_models"] == b["served_models"]:
            continue
        changes.append(
            {
                "task_id": task_id,
                "task_class": a["task_class"],
                "candidate_models": a["served_models"],
                "incumbent_models": b["served_models"],
                "success_diff": a["success"] - b["success"],
            }
        )
    return changes


def build_report(trials_path: Path, plan_path: Path) -> tuple[dict[str, Any], int]:
    plan = load_plan(plan_path)
    trials = load_trials(trials_path, plan)
    arms = plan["arms"]
    rows_by_policy: dict[str, list[dict[str, Any]]] = {}
    for row in trials:
        rows_by_policy.setdefault(row["policy"], []).append(row)
    summaries: dict[str, ArmSummary] = {}
    for role in ("candidate", "incumbent", "baseline", "upstream"):
        policy = arms.get(role)
        if policy:
            summaries[role] = summarize_arm(policy, rows_by_policy.get(policy, []))
    for role in ("candidate", "incumbent", "baseline"):
        if summaries[role].tasks == 0:
            raise ValueError(f"arm {role} ({arms[role]}) has no trials")
    comparisons = {
        "candidate_vs_incumbent": compare("candidate_vs_incumbent", summaries["candidate"], summaries["incumbent"], plan),
        "candidate_vs_baseline": compare("candidate_vs_baseline", summaries["candidate"], summaries["baseline"], plan),
    }
    decision, reasons = decide(
        comparisons,
        plan,
        summaries["candidate"],
        summaries["incumbent"],
        summaries["baseline"],
        rows_by_policy.get(arms["candidate"], []),
        rows_by_policy.get(arms["incumbent"], []),
    )
    report = {
        "schema": REPORT_SCHEMA,
        "inputs": {
            "trials_sha256": sha256(trials_path.read_bytes()).hexdigest(),
            "plan_sha256": sha256(plan_path.read_bytes()).hexdigest(),
        },
        "plan": plan,
        "arms": {
            role: {
                "policy": s.policy,
                "tasks": s.tasks,
                "trials": s.trials,
                "success_rate": s.success_rate,
                "first_pass_rate": s.first_pass_rate,
                "endpoint_failures": s.endpoint_failures,
                "wrong_answers": s.wrong_answers,
                "measurement_failures": s.measurement_failures,
                "unanswered": s.unanswered,
                "unfinished": s.unfinished,
                "cost_usd_total": s.cost_usd_total,
                "cost_per_success": s.cost_per_success,
                "unknown_cost_trials": s.unknown_cost_trials,
                "unknown_serving_identity": s.unknown_serving_identity,
                "mean_elapsed_ms": s.mean_elapsed_ms,
                "mean_corrections": s.mean_corrections,
                "served_models": s.served_models,
            }
            for role, s in summaries.items()
        },
        "comparisons": {
            name: {
                "pairs": c.pairs,
                "missing_pairs": c.missing,
                "trial_mismatch_tasks": c.trial_mismatch,
                "wins": c.wins,
                "losses": c.losses,
                "ties": c.ties,
                "mean_success_diff": c.mean_diff,
                "ci95": list(c.ci95),
                "mean_first_pass_diff": c.first_pass_diff,
                "first_pass_ci95": list(c.first_pass_ci95),
                "mean_availability_diff": c.availability_diff,
                "availability_ci95": list(c.availability_ci95),
                "by_class": c.by_class,
                "verdict": c.verdict,
                "reasons": c.reasons,
            }
            for name, c in comparisons.items()
        },
        "decision": decision,
        "reasons": reasons,
        "route_changes": _route_changes(summaries["candidate"], summaries["incumbent"]),
        "limitations": [
            "Offline paired evidence only; a replay of selection cannot establish the quality of unseen answers.",
            "The upstream arm is descriptive and never gates the decision.",
            "A recommendation is not a promotion: weekly review, holdout checks, a bounded rollout plan and rollback are still required.",
            "Trial rows are operator-assembled; the #385 pilot (repo_tasks.py) emits aggregate reports, not this JSONL.",
            "Unknown costs (cost_usd null) stay unknown and fail closed; no cheaper-route claim is made without verified billing.",
            "A served_model of \"unknown\" is preserved and fails closed as unknown serving identity.",
            "Route changes list which paired tasks changed served model; the why needs routing decision traces this input does not carry.",
        ],
    }
    exit_code = 0 if decision in {"promote_candidate", "no_change"} else 2
    return report, exit_code


def render_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        "# Paired Auto evidence report",
        "",
        f"Decision: **{report['decision']}**",
        "",
        "| arm | policy | tasks | success | first pass | endpoint fail | wrong answer | unanswered | $/success | mean ms |",
        "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for role, arm in report["arms"].items():
        cps = f"{arm['cost_per_success']:.4f}" if arm["cost_per_success"] is not None else "—"
        lines.append(
            f"| {role} | {arm['policy']} | {arm['tasks']} | {arm['success_rate']:.3f} | {arm['first_pass_rate']:.3f} "
            f"| {arm['endpoint_failures']} | {arm['wrong_answers']} | {arm['unanswered']} | {cps} | {arm['mean_elapsed_ms']:.0f} |"
        )
    lines += [
        "",
        "| comparison | pairs | missing | W/L/T | Δ success | 95% CI | Δ first pass | 95% CI | Δ availability | 95% CI | verdict |",
        "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|",
    ]
    for name, comp in report["comparisons"].items():
        lo, hi = comp["ci95"]
        flo, fhi = comp["first_pass_ci95"]
        alo, ahi = comp["availability_ci95"]
        lines.append(
            f"| {name} | {comp['pairs']} | {len(comp['missing_pairs'])} | {comp['wins']}/{comp['losses']}/{comp['ties']} "
            f"| {comp['mean_success_diff']:+.3f} | [{lo:+.3f}, {hi:+.3f}] | {comp['mean_first_pass_diff']:+.3f} "
            f"| [{flo:+.3f}, {fhi:+.3f}] | {comp['mean_availability_diff']:+.3f} | [{alo:+.3f}, {ahi:+.3f}] | {comp['verdict']} |"
        )
    lines += ["", "Reasons:"]
    lines += [f"- {reason}" for reason in report["reasons"]]
    if report.get("route_changes"):
        lines += ["", "Route changes (candidate vs incumbent):"]
        lines += [
            f"- {c['task_id']} ({c['task_class']}): {', '.join(c['incumbent_models'])} -> {', '.join(c['candidate_models'])}, Δ success {c['success_diff']:+.3f}"
            for c in report["route_changes"]
        ]
    lines += ["", "Limitations:"]
    lines += [f"- {limit}" for limit in report["limitations"]]
    return "\n".join(lines) + "\n"


def _check_output_paths(args: argparse.Namespace) -> None:
    """Outputs must not alias inputs or each other (same path, symlink, hard link)."""
    outputs = [(flag, p) for flag, p in (("--json-out", args.json_out), ("--markdown-out", args.markdown_out)) if p is not None]
    for i, (flag, out) in enumerate(outputs):
        for other in [args.trials, args.plan] + [p for _, p in outputs[i + 1:]]:
            if out.resolve() == other.resolve() or (out.exists() and other.exists() and os.path.samefile(out, other)):
                raise ValueError(f"{flag} aliases {other}; report outputs must not overwrite inputs or each other")


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Offline paired Auto vs fixed-baseline evidence report (#436).")
    parser.add_argument("--trials", type=Path, required=True, help="operator-assembled trial JSONL (docs/NURI-PAIRED-REPORT.md)")
    parser.add_argument("--plan", type=Path, required=True, help="predeclared plan JSON")
    parser.add_argument("--json-out", type=Path, help="write the JSON evidence report here")
    parser.add_argument("--markdown-out", type=Path, help="write the Markdown summary here")
    args = parser.parse_args(argv)
    try:
        _check_output_paths(args)
        report, exit_code = build_report(args.trials, args.plan)
    except (ValueError, OSError) as exc:
        print(f"input error: {exc}", file=sys.stderr)
        return 1
    markdown = render_markdown(report)
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    print(markdown, end="")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
