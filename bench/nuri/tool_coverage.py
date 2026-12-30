#!/usr/bin/env python3
"""Offline tool-skill coverage check for the Nuri pool (#397).

Read-only. It makes no network call, runs no inference, and writes nothing but
its own two reports: no pool, catalog, skill or score is ever touched. It
answers one question the existing reports leave open: is the ``tools`` domain
actually measured, or merely absent?

It reuses the owners instead of re-deriving their rules:

* ``latency.load_prompts`` / ``latency.balanced_sample`` -- the frozen holdout
  and the evaluator's own sampler, so a short run here is the short run there.
* ``eval_model.prompt_domain`` / ``enabled_models`` / ``load_config`` -- domain
  labels and pool eligibility.
* ``stage1.extract_stage1`` -- the scorer's feature extractor, which separates
  declared tool schemas from observed tool calls and results.
* ``nuri_model_coverage.usable_report`` / ``domain_evidence`` -- the proof rules
  for a verified grade (one report, three distinct judges, median, exact
  ``selected_model``, no dry run, enough distinct prompts).
* ``repo_tasks.load_tasks`` / ``evaluate_response`` -- the deterministic oracle
  that can verify a tool execution and a non-tool control offline.

A ``tools`` label is never execution evidence. A numeric pool skill without a
verified report stays provisional; no skill at all stays unmeasured, which is
absent measurement and not a 0% success rate. Missing coverage is reported as
an explicit gap with a deferred reason, never as a fabricated score.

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
from latency import balanced_sample, load_prompts  # noqa: E402
from stage1 import extract_stage1  # noqa: E402

SCHEMA = "nuri-tool-coverage-v1"
DEFAULT_PROMPTS = HERE / "holdout" / "prompts.jsonl"
DEFAULT_POOL = ROOT / "config" / "nuri-models.yaml"
DEFAULT_TASKS = HERE / "repo_tasks" / "tasks.json"
DEFAULT_LIMIT = 30
TOOL_DOMAIN = "tools"
TOOL_ORACLE = "tool_recovery"
CONTROL_ORACLE = "no_change"
TIERS = ("low", "medium", "high")
MAX_OUTPUT_TOKENS = 1024  # the evaluator's own request cap
JUDGE_COUNT = 3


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


def sample_coverage(prompts: Sequence[Mapping[str, Any]], limit: int) -> dict[str, Any]:
    """Describe the evaluator's sample: labels, observed activity and the control."""
    selected = balanced_sample(list(prompts), limit)
    activity = [tool_activity(prompt) for prompt in selected]
    domains = Counter(prompt_domain(prompt) for prompt in selected)
    tiers = Counter(str(prompt.get("expected_tier")) for prompt in selected)
    labelled = sum(1 for item in activity if item["labelled"])
    return {
        "mode": "full" if limit >= len(prompts) else "short",
        "limit": limit,
        "holdout_prompts": len(prompts),
        "sampled": len(selected),
        "domain_prompts": {domain: domains.get(domain, 0) for domain in DOMAINS},
        "tier_prompts": {tier: tiers.get(tier, 0) for tier in TIERS},
        "tool_labelled": labelled,
        "tool_declared": sum(1 for item in activity if item["declared"]),
        "tool_executable": sum(1 for item in activity if item["observed"]),
        "non_tool_control": len(selected) - labelled,
        "tool_prompt_ids": sorted(
            str(prompt["id"]) for prompt, item in zip(selected, activity) if item["labelled"]
        ),
    }


def tools_row_census(reports: Sequence[Mapping[str, Any]]) -> dict[str, dict[str, int]]:
    """Count tools-domain rows and successful answers per model in usable reports.

    A successful answer is a row that came back without an error and an explicit
    2xx status. It is not a grade: the strict grade rules stay with the
    coverage owner and are reported separately.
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
            state = census.setdefault(model, {"rows": 0, "answered": 0})
            state["rows"] += 1
            status = row.get("status")
            if not row.get("error") and isinstance(status, int) and 200 <= status < 300:
                state["answered"] += 1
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
        rows_seen = int((census.get(model) or {}).get("rows", 0))
        answered = int((census.get(model) or {}).get("answered", 0))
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
                reason = "sample_has_no_tool_prompt"
            elif not sample["tool_executable"]:
                reason = "no_executable_tool_task"
            else:
                reason = "no_verified_tools_grade"
        rows.append(
            {
                "model_id": model,
                "serving": serving,
                "refusal_only": refusal_only,
                "tools_skill": skill,
                "domain_skills": domain_skills,
                "tools_evidence": evidence,
                "tools_rows_seen": rows_seen,
                "tools_answered": answered,
                "verified_tools_grades": graded,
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
    """Verify executable tool tasks and the non-tool control with the existing oracle."""
    tasks = repo_tasks.load_tasks(Path(tasks_path))
    tool_tasks = [task for task in tasks if task["oracle"]["type"] == TOOL_ORACLE]
    control_tasks = [task for task in tasks if task["oracle"]["type"] == CONTROL_ORACLE]
    report: dict[str, Any] = {
        "manifest_sha256": sha256(tasks_path),
        "tasks": len(tasks),
        "tool_labelled_tasks": sum(1 for task in tasks if task["category"] == TOOL_ORACLE),
        "executable_tool_tasks": len(tool_tasks),
        "non_tool_control_tasks": len(control_tasks),
        "submission": submission_path is not None,
        "verified_executions": None,
        "successful_tool_calls": None,
        "control_verified": None,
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
    reasons = []
    if not tool_tasks:
        reasons.append("no_executable_tool_task")
    elif len(passed_tools) != len(tool_tasks):
        reasons.append("tool_task_not_oracle_verified")
    if not report["control_verified"]:
        reasons.append("non_tool_control_not_verified")
    if report["claimed_served_model"] is None:
        reasons.append("no_served_model_claim")
    elif report["claimed_served_model"] not in set(enabled):
        reasons.append("claimed_model_not_enabled")
    elif report["claimed_served_model"] in set(refusal_only):
        reasons.append("claimed_model_refusal_only")
    report["tool_task_win"] = {"verified": not reasons, "reasons": reasons}
    return report


def calibration_plan(
    prompts: Sequence[Mapping[str, Any]],
    baseline: Mapping[str, Any],
    config: Mapping[str, Any],
) -> dict[str, Any]:
    """Dry-run plan, request budget and acceptance criteria. Authorizes nothing."""
    tool_prompts = [prompt for prompt in prompts if prompt_domain(prompt) == TOOL_DOMAIN]
    targets = [
        row["model_id"]
        for row in baseline["entries"]
        if row["serving"] != "disabled"
        and not row["refusal_only"]
        and row["tools_evidence"] != "measured"
    ]
    models = config.get("models") or {}
    per_model = len(tool_prompts)
    upper_bound = 0.0
    for model in targets:
        raw = models.get(model) or {}
        for prompt in tool_prompts:
            # The evaluator's own accounting, so the bound matches its request shape.
            upper_bound += eval_model._cost(
                raw, eval_model._input_tokens(prompt), MAX_OUTPUT_TOKENS
            )
    return {
        "dry_run": True,
        "authorized": False,
        "spend_usd": 0.0,
        "targets": targets,
        "tool_prompts_per_model": per_model,
        "budget": {
            "models": len(targets),
            "target_requests": per_model * len(targets),
            "judge_requests": JUDGE_COUNT * per_model * len(targets),
            "auto_requests": per_model,
            "total_requests": per_model * len(targets) * (1 + JUDGE_COUNT) + per_model,
            "max_output_tokens": MAX_OUTPUT_TOKENS,
            "target_upper_bound_usd": round(upper_bound, 6),
            "judge_and_auto_usd": None,
            "note": "Upper bound for the target routes only; judge and auto routes are priced separately.",
        },
        "acceptance_criteria": [
            "one report grades at least %d distinct tools prompts for the exact model ID" % coverage.actor.MIN_SAMPLES,
            "three distinct nonempty judges, median grade, selected_model equal to the requested ID",
            "no dry run, no error, explicit 2xx status and a stop finish on every counted row",
            "at least one oracle-verified tool execution and a passing non-tool control",
            "never overwrite a prior skill on insufficient evidence (#392)",
        ],
        "operator_action": "Separately authorize the spend, then run bench/nuri/eval_model.py on the full holdout tool subset and re-run this check with --evaluation-report.",
    }


def missing_coverage(
    sample: Mapping[str, Any], snapshots: Sequence[Mapping[str, Any]], pilot: Mapping[str, Any]
) -> list[dict[str, Any]]:
    """Explicit gaps for the weekly report; absent measurement is never a score."""
    gaps: list[dict[str, Any]] = []
    if not sample["tool_labelled"]:
        gaps.append({"code": "sample_has_no_tool_prompt", "detail": "the %s sample contains no tool-domain prompt" % sample["mode"]})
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
) -> dict[str, Any]:
    prompts = load_prompts(Path(prompts_path))
    reports = [json.loads(Path(path).read_text(encoding="utf-8")) for path in report_paths]
    if limit is None:
        limit = len(prompts)
    if limit <= 0:
        raise ValueError("limit must be positive")
    sample = sample_coverage(prompts, limit)
    verified = coverage.domain_evidence(list(reports))
    census = tools_row_census(list(reports))
    snapshots = [
        snapshot_coverage(label, path, verified, census, sample) for label, path in pools
    ]
    baseline = snapshots[0]
    config = load_config(Path(pools[0][1]))
    enabled = [row["model_id"] for row in baseline["entries"] if row["serving"] == "enabled"]
    refusal_only = [row["model_id"] for row in baseline["entries"] if row["refusal_only"]]
    pilot = pilot_coverage(tasks_path, submission_path, enabled, refusal_only)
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
        "snapshots": snapshots,
        "snapshot_differences": [snapshot_differences(baseline, other) for other in snapshots[1:]],
        "pilot": pilot,
        "calibration_plan": calibration_plan(prompts, baseline, config),
        "missing_coverage": gaps,
        "coverage_complete": not gaps,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    sample = report["sample"]
    lines = [
        "# Nuri tool-skill coverage",
        "",
        "Offline and read-only. A tools label is not execution evidence; absent measurement is not a 0% success rate.",
        "",
        "Sample: %s, %d of %d prompts, %d tool-labelled, %d executable, %d non-tool control."
        % (sample["mode"], sample["sampled"], sample["holdout_prompts"], sample["tool_labelled"], sample["tool_executable"], sample["non_tool_control"]),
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
    answered = sum(row["tools_answered"] for row in baseline_entries)
    graded = sum(row["verified_tools_grades"] for row in baseline_entries)
    lines += [
        "",
        "Successful answers are not verified grades: %d answered tools rows, %d verified grades."
        % (answered, graded),
        "",
        "Pilot: %d executable tool tasks, %d control tasks, verified executions %s, control verified %s, win verified %s."
        % (
            pilot["executable_tool_tasks"],
            pilot["non_tool_control_tasks"],
            "unknown" if pilot["verified_executions"] is None else pilot["verified_executions"],
            "unknown" if pilot["control_verified"] is None else pilot["control_verified"],
            pilot["tool_task_win"]["verified"],
        ),
        "The claimed served model is operator metadata (%s), not router attestation."
        % pilot["serving_attribution"],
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
        "%d targets, %d tool prompts each, %d requests, target upper bound $%.6f. %s"
        % (plan["budget"]["models"], plan["tool_prompts_per_model"], plan["budget"]["total_requests"], plan["budget"]["target_upper_bound_usd"], plan["operator_action"]),
        "",
    ]
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--prompts", type=Path, default=DEFAULT_PROMPTS)
    parser.add_argument("--pool", action="append", default=None, metavar="LABEL=PATH", help="repeatable; first is the baseline (default checkout=config/nuri-models.yaml)")
    parser.add_argument("--evaluation-report", action="append", default=None, metavar="PATH", help="repeatable offline eval_model.py report")
    parser.add_argument("--tasks", type=Path, default=DEFAULT_TASKS)
    parser.add_argument("--submission", type=Path, help="offline repo_tasks submission JSON")
    sample = parser.add_mutually_exclusive_group()
    sample.add_argument("--limit", type=int, default=DEFAULT_LIMIT)
    sample.add_argument("--full", action="store_true", help="use the whole frozen holdout")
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


def run(args: argparse.Namespace) -> int:
    pools = _pools(args.pool)
    limit = None if args.full else args.limit
    report = build_report(
        args.prompts, pools, list(args.evaluation_report or []), args.tasks, args.submission, limit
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