#!/usr/bin/env python3
"""Offline tool-skill coverage check for the Nuri pool (#397).

Read-only. It makes no network call, runs no inference, and writes nothing but
its own two reports: no pool, catalog, skill or score is ever touched. It
answers one question the existing reports leave open: is the ``tools`` domain
actually measured, or merely absent?

It reuses the owners instead of re-deriving their rules:

* ``eval_model.coverage_sample`` -- the lifecycle's sample plan (every domain
  and difficulty band), with the tier round-robin kept as an explicit
  comparison. Default is the coverage plan at the lifecycle's limit.
* ``eval_model.prompt_domain`` / ``enabled_models`` / ``load_config`` -- domain
  labels and pool eligibility.
* ``stage1.extract_stage1`` -- the scorer's feature extractor, which separates
  declared tool schemas from observed tool calls and results.
* ``nuri_model_coverage.usable_report`` / ``domain_evidence`` -- the proof rules
  for a verified grade, and ``nuri_model_lifecycle.row_claims_complete_answer``
  (#421) -- the completed-answer rule a credited row must satisfy too.
* ``repo_tasks.load_tasks`` / ``evaluate_response`` -- the deterministic oracle
  that can verify a tool execution and a non-tool control offline.

A ``tools`` label is never execution evidence, and three prose grades are not
a verified execution. A numeric pool skill without a verified report stays
provisional; no skill at all is unmeasured, which is absent measurement and not
a 0% success rate. Missing grades and a missing prompt are two different gaps.

Exit codes: 0 coverage complete, 2 coverage gaps remain (reports still written),
1 input or usage error.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from collections import Counter
from pathlib import Path
from typing import Any, Mapping, Optional, Sequence

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
for _path in (HERE, ROOT / "scripts", ROOT / "sidecars" / "nuri-scorer"):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

import eval_model  # noqa: E402
import nuri_model_coverage as coverage  # noqa: E402
import repo_tasks  # noqa: E402
from eval_model import (  # noqa: E402
    DOMAINS,
    enabled_models,
    load_config,
    prompt_domain,
)
import latency  # noqa: E402
from latency import load_prompts  # noqa: E402
from stage1 import extract_stage1  # noqa: E402

SCHEMA = "nuri-tool-coverage-v1"
DEFAULT_PROMPTS = HERE / "holdout" / "prompts.jsonl"
DEFAULT_POOL = ROOT / "config" / "nuri-models.yaml"
DEFAULT_TASKS = HERE / "repo_tasks" / "tasks.json"
DEFAULT_LIMIT = 12
EVAL_MODEL_DEFAULT_LIMIT = 30  # eval_model.py CLI default
SAMPLE_MODES = ("coverage", "balanced")
TOOL_DOMAIN = "tools"
TOOL_ORACLE = "tool_recovery"
CONTROL_ORACLE = "no_change"
MAX_OUTPUT_TOKENS = 1024  # the evaluator's request cap
JUDGE_MAX_OUTPUT_TOKENS = 512  # the evaluator's judge request cap
JUDGE_COUNT = 3
AUTO_ROUTE = "weave-auto"


def sha256(path: Path) -> str:
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def _unit(value: Any) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    return float(value) if coverage.unit_score(value) else None


def tool_activity(prompt: Mapping[str, Any]) -> dict[str, Any]:
    """Split a tools label from observed tool activity with the scorer's extractor."""
    messages = [m for m in prompt.get("messages") or [] if isinstance(m, Mapping)]
    conversation = []
    for message in messages:
        content = message.get("content")
        row: dict[str, Any] = {
            "role": message.get("role"),
            "text": content if isinstance(content, str) else "",
        }
        for key in ("tool_calls", "tool_results"):
            if key in message:
                row[key] = message[key]
        conversation.append(row)
    features = extract_stage1(
        {
            "conversation_messages": conversation,
            "has_tools": bool(prompt.get("has_tools")),
            "turn_index": prompt.get("turn_index") or 0,
        }
    )
    observed = bool(features.tool_call_count or features.consecutive_tool_errors) or any(
        message.get("role") in {"tool", "tool_result"}
        or message.get("tool_calls")
        or message.get("tool_results")
        for message in messages
    )
    return {
        "labelled": prompt_domain(prompt) == TOOL_DOMAIN,
        "declared": bool(prompt.get("has_tools")),
        "observed": observed,
        "tool_call_count": features.tool_call_count,
        "consecutive_tool_errors": features.consecutive_tool_errors,
    }


def plan_sample(
    prompts: Sequence[Mapping[str, Any]], limit: int, mode: str
) -> tuple[list[Mapping[str, Any]], dict[str, Any]]:
    """Select the primary sample and describe it. Coverage plan or tier round-robin."""
    if limit <= 0:
        raise ValueError("limit must be positive")
    if mode == "coverage":
        selected, plan = eval_model.coverage_sample(list(prompts), limit)
        return selected, plan
    if mode == "balanced":
        selected = latency.balanced_sample(list(prompts), limit)
        return selected, {
            "mode": "balanced",
            "limit": limit,
            "available": len(prompts),
            "selected_ids": [str(prompt["id"]) for prompt in selected],
            "selected_order": "tier round-robin",
            "complete": True,
            "shortfalls": [],
            "note": "explicit tier round-robin comparison",
        }
    raise ValueError("unknown sample mode: %s" % mode)


def summarize_sample(
    prompts: Sequence[Mapping[str, Any]], selected: Sequence[Mapping[str, Any]], plan: Mapping[str, Any]
) -> dict[str, Any]:
    activity = [tool_activity(prompt) for prompt in selected]
    domains = Counter(prompt_domain(prompt) for prompt in selected)
    return {
        "mode": plan.get("mode"),
        "limit": plan.get("limit"),
        "holdout_prompts": len(prompts),
        "sampled": len(selected),
        "domain_prompts": {domain: domains.get(domain, 0) for domain in DOMAINS},
        "tool_labelled": sum(1 for item in activity if item["labelled"]),
        "tool_declared": sum(1 for item in activity if item["declared"]),
        "tool_executable": sum(1 for item in activity if item["observed"]),
        "non_tool_control": len(selected) - sum(1 for item in activity if item["labelled"]),
        "selected_ids": sorted(str(prompt["id"]) for prompt in selected),
        "tool_prompt_ids": sorted(
            str(prompt["id"]) for prompt, item in zip(selected, activity) if item["labelled"]
        ),
        "complete": bool(plan.get("complete")),
        "shortfalls": list(plan.get("shortfalls") or []),
        "planned": plan.get("planned"),
        "unlabelled": plan.get("unlabelled"),
    }


def tools_row_census(reports: Sequence[Mapping[str, Any]]) -> dict[str, dict[str, int]]:
    """Count tools-domain rows and credited answers per model in usable reports.

    A credited answer is a row that came back without an error, with the exact
    requested identity (``selected_model == model``), with ``status == 200`` or
    no status claim, and with a completed answer by the coverage owner's own
    rule (``nuri_model_lifecycle.row_claims_complete_answer``, #421):
    ``finish_reason`` must be present and ``stop`` or ``end_turn``, and an
    ``answer_complete`` key, when present, must be exactly true. That matches
    the identity, status and completion checks
    ``nuri_model_coverage.valid_graded_row`` applies to a verified grade, so a
    row is never credited here and refused there on those grounds. Parity covers
    those grounds only: judge-verdict rejection (a low or missing median grade)
    still withholds the verified grade in ``valid_graded_row`` without
    uncrediting the answer here. A
    reroute, an absent, null, empty or padded identity, any other status
    (including 2xx), an absent, empty, null or non-completed ``finish_reason``
    (for example ``length``, ``content_filter`` or ``tool_calls``) and a
    contradicted completion claim are all refused. Absent status makes no
    claim and is accepted, as the coverage owner does.
    """
    census: dict[str, dict[str, int]] = {}
    for document in reports:
        if not coverage.usable_report(document):
            continue
        for row in document["results"]:
            if not isinstance(row, Mapping) or row.get("domain") != TOOL_DOMAIN:
                continue
            model = row.get("model")
            if not isinstance(model, str) or not model:
                continue
            state = census.setdefault(model, {"rows": 0, "credited": 0, "rejected": 0})
            state["rows"] += 1
            status = row.get("status", 200)
            status_ok = isinstance(status, int) and not isinstance(status, bool) and status == 200
            answered = (
                not row.get("error")
                and row.get("selected_model") == model
                and status_ok
                and coverage.actor.row_claims_complete_answer(row)
            )
            if answered:
                state["credited"] += 1
            else:
                state["rejected"] += 1
    return census


def snapshot_coverage(
    label: str,
    path: Path,
    verified: Mapping[str, Mapping[str, Any]],
    census: Mapping[str, Mapping[str, int]],
    sample: Mapping[str, Any],
) -> dict[str, Any]:
    """Account for one pool revision: measured, provisional, unmeasured, refusal-only."""
    config = load_config(Path(path))
    models = config.get("models") or {}
    enabled = set(enabled_models(config))
    rows = []
    for model in sorted(models):
        raw = models[model]
        if not isinstance(raw, Mapping):
            continue
        skills = raw.get("skills") if isinstance(raw.get("skills"), Mapping) else {}
        skill = _unit(skills.get(TOOL_DOMAIN))
        domain_skills = {domain: _unit(skills.get(domain)) for domain in DOMAINS}
        graded = int((verified.get(model) or {}).get(TOOL_DOMAIN, {}).get("graded", 0))
        credited = int((census.get(model) or {}).get("credited", 0))
        rows_seen = int((census.get(model) or {}).get("rows", 0))
        refused = int((census.get(model) or {}).get("rejected", 0))
        refusal_only = raw.get("refusal_only") is True
        serving = "enabled" if model in enabled else "disabled"
        if graded:
            evidence = "measured"
        elif skill is not None:
            evidence = "provisional"
        else:
            evidence = "unmeasured"
        reason = None
        if evidence != "measured":
            if serving == "disabled":
                reason = "disabled_in_pool"
            elif refusal_only:
                reason = "refusal_gated"
            elif not sample["tool_labelled"]:
                reason = "no_tool_prompt_in_sample"
            else:
                reason = "missing_grade_evidence"
        rows.append(
            {
                "model_id": model,
                "serving": serving,
                "refusal_only": refusal_only,
                "tools_skill": skill,
                "domain_skills": domain_skills,
                "tools_evidence": evidence,
                "tools_rows_seen": rows_seen,
                "tools_credited": credited,
                "tools_rejected": refused,
                "verified_tools_grades": graded,
                "execution_verified": False,
                "binding_attested": False,
                "tools_measurement": "verified" if graded else "deferred",
                "deferred_reason": reason,
            }
        )
    counts = Counter(row["tools_evidence"] for row in rows)
    enabled_rows = [row for row in rows if row["serving"] != "disabled"]
    enabled_counts = Counter(row["tools_evidence"] for row in enabled_rows)
    return {
        "label": label,
        "revision_sha256": sha256(path),
        "schema_version": config.get("schema_version"),
        "models": len(rows),
        "enabled": len(enabled_rows),
        "disabled": sum(1 for row in rows if row["serving"] == "disabled"),
        "refusal_only": sum(1 for row in rows if row["refusal_only"]),
        "tools_skill_present": sum(1 for row in rows if row["tools_skill"] is not None),
        "tools_skill_missing": sum(1 for row in rows if row["tools_skill"] is None),
        "measured": counts.get("measured", 0),
        "provisional": counts.get("provisional", 0),
        "unmeasured": counts.get("unmeasured", 0),
        "enabled_tools_skill_present": sum(1 for row in enabled_rows if row["tools_skill"] is not None),
        "enabled_tools_skill_missing": sum(1 for row in enabled_rows if row["tools_skill"] is None),
        "enabled_measured": enabled_counts.get("measured", 0),
        "enabled_provisional": enabled_counts.get("provisional", 0),
        "enabled_unmeasured": enabled_counts.get("unmeasured", 0),
        "enabled_domain_skill_present": {
            domain: sum(1 for row in enabled_rows if row["domain_skills"].get(domain) is not None)
            for domain in DOMAINS
        },
        "sampled": sample["sampled"],
        "tool_labelled": sample["tool_labelled"],
        "entries": rows,
    }


def snapshot_differences(
    baseline: Mapping[str, Any], other: Mapping[str, Any]
) -> dict[str, Any]:
    """Compare two pool revisions by revision, domain evidence and sample count."""
    before = {row["model_id"]: row for row in baseline["entries"]}
    after = {row["model_id"]: row for row in other["entries"]}
    changed = {
        model: {"from": before[model]["tools_evidence"], "to": after[model]["tools_evidence"]}
        for model in sorted(set(before) & set(after))
        if before[model]["tools_evidence"] != after[model]["tools_evidence"]
    }
    skills_changed = {}
    for model in sorted(set(before) & set(after)):
        for domain in DOMAINS:
            old = before[model]["domain_skills"].get(domain)
            new = after[model]["domain_skills"].get(domain)
            if old != new:
                skills_changed.setdefault(model, {})[domain] = {"from": old, "to": new}
    return {
        "label": other["label"],
        "revision_matches": baseline["revision_sha256"] == other["revision_sha256"],
        "sample_matches": baseline["sampled"] == other["sampled"],
        "added_models": sorted(set(after) - set(before)),
        "removed_models": sorted(set(before) - set(after)),
        "tools_evidence_changed": changed,
        "domain_skills_changed": skills_changed,
    }


def pilot_coverage(
    tasks_path: Path, submission_path: Optional[Path], enabled: Sequence[str], refusal_only: Sequence[str]
) -> dict[str, Any]:
    """Verify executable tool tasks and the non-tool control with the existing oracle.

    Execution proof and serving proof are different facts. The oracle proves a
    tool execution happened; binding proof stays with the binding probe. An
    operator-supplied served model is a claim, never serving attestation.
    """
    tasks = repo_tasks.load_tasks(Path(tasks_path))
    tool_tasks = [task for task in tasks if task["oracle"]["type"] == TOOL_ORACLE]
    control_tasks = [task for task in tasks if task["oracle"]["type"] == CONTROL_ORACLE]
    report: dict[str, Any] = {
        "manifest_sha256": sha256(tasks_path),
        "tasks": len(tasks),
        "executable_tool_tasks": len(tool_tasks),
        "non_tool_control_tasks": len(control_tasks),
        "submission": submission_path is not None,
        "verified_executions": None,
        "successful_tool_calls": None,
        "control_verified": None,
        "execution_verified": False,
        "binding_attested": False,
        "binding_attestation": "unknown",
        "binding_probe": "scripts/nuri_binding_probe.py",
        "claimed_served_model": None,
        "serving_attribution": "operator_claim_not_router_attestation",
        "tool_task_win": {"verified": False, "reasons": []},
    }
    if submission_path is None:
        report["tool_task_win"]["reasons"] = ["no_submission"]
        return report
    submission = repo_tasks.load_submission(Path(submission_path))
    responses = submission.get("responses") or {}
    results = {
        task["id"]: repo_tasks.evaluate_response(task, responses.get(task["id"]))
        for task in tool_tasks + control_tasks
    }
    passed_tools = [task for task in tool_tasks if results[task["id"]]["passed"]]
    report["verified_executions"] = len(passed_tools)
    report["successful_tool_calls"] = sum(
        1
        for task in passed_tools
        for call in (responses.get(task["id"]) or {}).get("tool_calls") or []
        if isinstance(call, Mapping) and call.get("is_error") is False
    )
    report["control_verified"] = bool(control_tasks) and all(
        results[task["id"]]["passed"] for task in control_tasks
    )
    metadata = submission.get("metadata")
    claimed = metadata.get("served_model") if isinstance(metadata, Mapping) else None
    report["claimed_served_model"] = claimed if isinstance(claimed, str) and claimed else None
    report["execution_verified"] = bool(
        tool_tasks
        and report["verified_executions"] == len(tool_tasks)
        and report["control_verified"]
    )
    reasons = []
    if not tool_tasks:
        reasons.append("no_executable_tool_task")
    elif not report["execution_verified"]:
        reasons.append("tool_task_not_oracle_verified")
    if report["claimed_served_model"] is None:
        reasons.append("no_served_model_claim")
    elif report["claimed_served_model"] not in set(enabled):
        reasons.append("claimed_model_not_enabled")
    elif report["claimed_served_model"] in set(refusal_only):
        reasons.append("claimed_model_refusal_only")
    report["tool_task_win"] = {"verified": not reasons, "reasons": reasons}
    return report


def calibration_plan(
    baseline: Mapping[str, Any],
    config: Mapping[str, Any],
    pilot: Mapping[str, Any],
    selected_tool_prompts: Sequence[Mapping[str, Any]],
    sample_limit: int,
    sample_mode: str = "coverage",
) -> dict[str, Any]:
    """Dry-run plan, request budget and acceptance criteria. Authorizes nothing."""
    tool_prompts = list(selected_tool_prompts)
    targets = []
    for row in baseline["entries"]:
        if row["serving"] == "disabled" or row["refusal_only"]:
            continue
        targets.append(
            {
                "model_id": row["model_id"],
                "evidence": row["tools_evidence"],
                "prose_grades": row["verified_tools_grades"],
                "execution_verified": bool(
                    pilot["execution_verified"]
                    and pilot["claimed_served_model"] == row["model_id"]
                ),
                "binding_attested": False,
            }
        )
    models = config.get("models") or {}
    per_model = len(tool_prompts)
    routes_per_run = 2  # the target and the appended Auto route in each eval_model.py run
    runs = len(targets)  # one eval_model.py invocation per target
    target_requests = per_model * runs
    auto_requests = per_model * runs  # eval_model.py appends the Auto route to every target run
    answers = target_requests + auto_requests
    judge_requests = JUDGE_COUNT * answers
    prompt_tokens = sum(eval_model._input_tokens(prompt) for prompt in tool_prompts) * routes_per_run * runs
    upper_bound = 0.0
    for target in targets:
        raw = models.get(target["model_id"]) or {}
        for prompt in tool_prompts:
            upper_bound += eval_model._cost(raw, eval_model._input_tokens(prompt), MAX_OUTPUT_TOKENS)
    if per_model and runs:
        operator_action = (
            "Separately authorize the spend, then run bench/nuri/eval_model.py --model <target_id> --sample %s --limit %d once per target, one run per target with that target's ID (%d run(s)), and re-run this check with --evaluation-report. "
            "eval_model.py requires --model or --all-enabled; use per-target --model runs, not --all-enabled, because --all-enabled evaluates every enabled model in one run and the Auto budget here counts one appended Auto route per target run. "
            "Each run appends the Auto route, so Auto answers, judge requests and tokens are counted once per target run. "
            "eval_model.py defaults to --limit %d; pass --limit %d so its %d tool prompt(s) match this budget. "
            "This budget sizes the tool-relevant answers only; binding proof belongs to the probe, not this check."
        ) % (sample_mode, sample_limit, runs, EVAL_MODEL_DEFAULT_LIMIT, sample_limit, per_model)
    elif per_model:
        operator_action = (
            "The pool has no enabled, non-refusal-only target, so no eval_model.py run is prescribed and this budget sizes nothing; "
            "enable or add a target, then separately authorize the spend."
        )
    else:
        operator_action = (
            "The %s sample at --limit %d contains no tools prompt, so this budget is empty and sizes nothing; "
            "the tier round-robin is a comparison plan, not a tools plan. Use --sample coverage --limit %d "
            "(or --full) to select tool prompts and size the budget, then separately authorize the spend."
        ) % (sample_mode, sample_limit, EVAL_MODEL_DEFAULT_LIMIT)
    return {
        "dry_run": True,
        "authorized": False,
        "spend_usd": 0.0,
        "targets": targets,
        "tool_prompts_per_model": per_model,
        "budget": {
            "sample_limit": sample_limit,
            "sample_mode": sample_mode,
            "answers": answers,
            "target_requests": target_requests,
            "auto_requests": auto_requests,
            "judge_requests": judge_requests,
            "total_requests": answers * (1 + JUDGE_COUNT),
            "tokens": {
                "prompt_tokens": prompt_tokens,
                "max_output_tokens_per_answer": MAX_OUTPUT_TOKENS,
                "judge_max_output_tokens": JUDGE_MAX_OUTPUT_TOKENS,
                "max_output_tokens_total": answers * MAX_OUTPUT_TOKENS,
            },
            "target_upper_bound_usd": round(upper_bound, 6),
            "unknown": {
                "judge_cost_usd": None,
                "auto_cost_usd": None,
                "retry_count": 0,
                "retry_amplification": None,
                "rate_limit_backoff": None,
            },
            "note": "target_upper_bound_usd prices the tool prompts on the target routes only, even though each eval_model.py run executes the full sample and the non-tool target requests of the same runs are not priced. One eval_model.py run per target with --model <target_id> (not --all-enabled), each appending the Auto route. Judge and auto routes cost unknown. Retries are not in the evaluator, so retry amplification is unknown.",
        },
        "acceptance_criteria": [
            "one report grades at least %d distinct tools prompts for the exact model ID" % coverage.actor.MIN_SAMPLES,
            "three distinct nonempty judges, median grade, selected_model equal to the requested ID",
            "selected_model equal to the requested ID, status 200 or absent, no dry run, no error and a completed answer by the coverage owner's rule (finish_reason stop or end_turn, answer_complete true when present) on every credited row",
            "one oracle-verified tool execution and a passing non-tool control, and a binding attestation from the binding probe",
            "never overwrite a prior skill on insufficient evidence (#392)",
        ],
        "operator_action": operator_action,
    }


def missing_coverage(
    sample: Mapping[str, Any], snapshots: Sequence[Mapping[str, Any]], pilot: Mapping[str, Any]
) -> list[dict[str, Any]]:
    """Explicit gaps for the weekly report; absent measurement is never a score."""
    gaps: list[dict[str, Any]] = []
    if not sample["tool_labelled"]:
        gaps.append({"code": "no_tool_prompt_in_sample", "detail": "the %s sample contains no tool-domain prompt" % sample["mode"]})
    if not sample["tool_executable"]:
        gaps.append({"code": "no_executable_tool_task", "detail": "no sampled prompt carries observed tool calls or results"})
    for snapshot in snapshots:
        if snapshot["enabled_unmeasured"]:
            gaps.append({"code": "tools_skill_missing", "detail": "%s: %d of %d enabled entries have no tools skill" % (snapshot["label"], snapshot["enabled_unmeasured"], snapshot["enabled"])})
        if snapshot["enabled_provisional"]:
            gaps.append({"code": "tools_skill_provisional", "detail": "%s: %d enabled entries carry a tools skill without a verified report" % (snapshot["label"], snapshot["enabled_provisional"])})
        if not snapshot["enabled_measured"]:
            gaps.append({"code": "no_verified_tools_grade", "detail": "%s: no enabled entry has a verified tools grade" % snapshot["label"]})
    if pilot["verified_executions"] is None:
        gaps.append({"code": "no_execution_evidence", "detail": "no pilot submission was supplied, so executions are unknown"})
    elif not pilot["verified_executions"]:
        gaps.append({"code": "no_verified_execution", "detail": "no executable tool task passed its oracle"})
    if not pilot["tool_task_win"]["verified"]:
        gaps.append({"code": "tool_task_win_unverified", "detail": ", ".join(pilot["tool_task_win"]["reasons"])})
    return gaps


def build_report(
    prompts_path: Path,
    pools: Sequence[tuple[str, Path]],
    report_paths: Sequence[Path],
    tasks_path: Path,
    submission_path: Optional[Path],
    limit: Optional[int],
    sample_mode: str = "coverage",
) -> dict[str, Any]:
    prompts = load_prompts(Path(prompts_path))
    reports = [json.loads(Path(path).read_text(encoding="utf-8")) for path in report_paths]
    if limit is None:
        limit = len(prompts)
    if limit <= 0:
        raise ValueError("limit must be positive")
    selected, plan = plan_sample(prompts, limit, sample_mode)
    comparison_mode = "balanced" if sample_mode == "coverage" else "coverage"
    comparison_selected, comparison_plan = plan_sample(prompts, limit, comparison_mode)
    sample = summarize_sample(prompts, selected, plan)
    comparison = summarize_sample(prompts, comparison_selected, comparison_plan)
    verified = coverage.domain_evidence(list(reports))
    census = tools_row_census(list(reports))
    config = load_config(Path(pools[0][1]))
    baseline_models = config.get("models") or {}
    enabled = [model for model, raw in baseline_models.items() if isinstance(raw, Mapping) and raw.get("enabled") is not False]
    refusal_only = [
        model for model, raw in baseline_models.items() if isinstance(raw, Mapping) and raw.get("refusal_only") is True
    ]
    pilot = pilot_coverage(tasks_path, submission_path, enabled, refusal_only)
    snapshots = [
        snapshot_coverage(label, path, verified, census, sample) for label, path in pools
    ]
    for snapshot in snapshots:
        for row in snapshot["entries"]:
            row["execution_verified"] = bool(
                pilot["execution_verified"] and pilot["claimed_served_model"] == row["model_id"]
            )
            row["binding_attested"] = False
    baseline = snapshots[0]
    selected_tool_prompts = [prompt for prompt in selected if prompt_domain(prompt) == TOOL_DOMAIN]
    plan_calibration = calibration_plan(
        baseline, config, pilot, selected_tool_prompts, limit, sample_mode
    )
    gaps = missing_coverage(sample, snapshots, pilot)
    return {
        "schema_version": SCHEMA,
        "read_only": True,
        "network": False,
        "score_writes": False,
        "inputs": {
            "prompts_sha256": sha256(prompts_path),
            "evaluation_reports_sha256": sorted(sha256(Path(path)) for path in report_paths),
        },
        "sample": sample,
        "comparison": comparison,
        "snapshots": snapshots,
        "snapshot_differences": [snapshot_differences(baseline, other) for other in snapshots[1:]],
        "pilot": pilot,
        "calibration_plan": plan_calibration,
        "missing_coverage": gaps,
        "coverage_complete": not gaps,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    sample = report["sample"]
    comparison = report["comparison"]
    lines = [
        "# Nuri tool-skill coverage",
        "",
        "Offline and read-only. A tools label is not execution evidence; absent measurement is not a 0% success rate.",
        "",
        "Sample: %s, %d of %d prompts, %d tool-labelled, %d executable, %d non-tool control (%s, complete %s)."
        % (sample["mode"], sample["sampled"], sample["holdout_prompts"], sample["tool_labelled"], sample["tool_executable"], sample["non_tool_control"], ", ".join(sample["shortfalls"]) or "no shortfalls", sample["complete"]),
        "Comparison: %s, %d prompts, %d tool-labelled, %d executable."
        % (comparison["mode"], comparison["sampled"], comparison["tool_labelled"], comparison["tool_executable"]),
        "",
        "| Snapshot | Revision | Models | Enabled | Refusal-only | Tools skill | Measured | Provisional | Unmeasured |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for snapshot in report["snapshots"]:
        lines.append(
            "| %s | %s | %d | %d | %d | %d | %d | %d | %d |"
            % (
                snapshot["label"],
                snapshot["revision_sha256"][:12],
                snapshot["models"],
                snapshot["enabled"],
                snapshot["refusal_only"],
                snapshot["tools_skill_present"],
                snapshot["measured"],
                snapshot["provisional"],
                snapshot["unmeasured"],
            )
        )
    pilot = report["pilot"]
    baseline_entries = report["snapshots"][0]["entries"]
    credited = sum(row["tools_credited"] for row in baseline_entries)
    graded = sum(row["verified_tools_grades"] for row in baseline_entries)
    lines += [
        "",
        "Credited answers are not verified grades: %d credited tools rows, %d verified grades, %d rejected."
        % (credited, graded, sum(row["tools_rejected"] for row in baseline_entries)),
        "",
        "Pilot: %d executable tool tasks, %d control tasks, verified executions %s, control verified %s, win verified %s."
        % (
            pilot["executable_tool_tasks"],
            pilot["non_tool_control_tasks"],
            "unknown" if pilot["verified_executions"] is None else pilot["verified_executions"],
            "unknown" if pilot["control_verified"] is None else pilot["control_verified"],
            pilot["tool_task_win"]["verified"],
        ),
        "Binding attestation: %s. The claimed served model is operator metadata (%s), never router attestation."
        % (pilot["binding_attestation"], pilot["serving_attribution"]),
        "",
        "## Missing coverage",
        "",
    ]
    if report["missing_coverage"]:
        lines += ["- `%s`: %s" % (gap["code"], gap["detail"]) for gap in report["missing_coverage"]]
    else:
        lines.append("- none")
    plan = report["calibration_plan"]
    lines += [
        "",
        "## Calibration (dry run, not authorized)",
        "",
        "%d targets, %d tool prompts each, %d answers, %d requests, tool-prompt target upper bound $%.6f. %s"
        % (
            len(plan["targets"]),
            plan["tool_prompts_per_model"],
            plan["budget"]["answers"],
            plan["budget"]["total_requests"],
            plan["budget"]["target_upper_bound_usd"],
            plan["operator_action"],
        ),
        "",
    ]
    return "\n".join(lines)


class _Parser(argparse.ArgumentParser):
    """Argument errors exit 1 (the input or usage error code); ``--help`` keeps exit 0."""

    def error(self, message: str) -> None:
        self.print_usage(sys.stderr)
        self.exit(1, "%s: error: %s\n" % (self.prog, message))


def build_parser() -> argparse.ArgumentParser:
    parser = _Parser(description=__doc__)
    parser.add_argument("--prompts", type=Path, default=DEFAULT_PROMPTS)
    parser.add_argument("--pool", action="append", default=None, metavar="LABEL=PATH", help="repeatable; first is the baseline (default checkout=config/nuri-models.yaml)")
    parser.add_argument("--evaluation-report", action="append", default=None, metavar="PATH", help="repeatable offline eval_model.py report")
    parser.add_argument("--tasks", type=Path, default=DEFAULT_TASKS)
    parser.add_argument("--submission", type=Path, help="offline repo_tasks submission JSON")
    parser.add_argument("--sample", choices=SAMPLE_MODES, default="coverage", help="coverage: the lifecycle's sample plan (default); balanced: tier round-robin")
    sample_group = parser.add_mutually_exclusive_group()
    sample_group.add_argument("--limit", type=int, default=DEFAULT_LIMIT)
    sample_group.add_argument("--full", action="store_true", help="use the whole frozen holdout")
    parser.add_argument("--json-out", type=Path)
    parser.add_argument("--markdown-out", type=Path)
    return parser


def _pools(values: Optional[Sequence[str]]) -> list[tuple[str, Path]]:
    if not values:
        return [("checkout", DEFAULT_POOL)]
    pools = []
    for value in values:
        label, separator, path = value.partition("=")
        if not separator or not label.strip() or not path.strip():
            raise ValueError("--pool needs LABEL=PATH")
        pools.append((label.strip(), Path(path.strip())))
    if len({label for label, _ in pools}) != len(pools):
        raise ValueError("--pool labels must be unique")
    return pools


def _same_file(left: Path, right: Path) -> bool:
    if left.resolve() == right.resolve():
        return True
    return left.exists() and right.exists() and left.samefile(right)


def _check_output_paths(
    inputs: Sequence[Optional[Path]], outputs: Sequence[tuple[str, Optional[Path]]]
) -> None:
    """Refuse a report path that aliases an input or the other report (#468).

    Resolved paths catch ``dir/../name`` aliases; ``Path.samefile`` catches
    symlinks and hard links. Overwriting an earlier report at the same output
    path stays allowed.
    """
    written: list[tuple[str, Path]] = []
    for flag, out in outputs:
        if out is None:
            continue
        for source in inputs:
            if source is not None and _same_file(out, Path(source)):
                raise ValueError(f"{flag} aliases an input file: {out}")
        for other_flag, other in written:
            if _same_file(out, other):
                raise ValueError(f"{flag} aliases {other_flag}: {out}")
        written.append((flag, out))


def run(args: argparse.Namespace) -> int:
    pools = _pools(args.pool)
    limit = None if args.full else args.limit
    inputs = [
        args.prompts,
        args.tasks,
        args.submission,
        *(args.evaluation_report or []),
        *(path for _, path in pools),
    ]
    _check_output_paths(inputs, [("--json-out", args.json_out), ("--markdown-out", args.markdown_out)])
    report = build_report(
        args.prompts, pools, list(args.evaluation_report or []), args.tasks, args.submission, limit, args.sample
    )
    rendered = json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n"
    markdown = render_markdown(report)
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(rendered, encoding="utf-8")
    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    else:
        print(markdown)
    return 0 if report["coverage_complete"] else 2


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return run(args)
    except (OSError, ValueError, json.JSONDecodeError, repo_tasks.InvalidSubmission) as exc:
        print("tool coverage: %s" % exc, file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
