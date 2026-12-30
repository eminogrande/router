#!/usr/bin/env python3
"""Offline independent pre-merge review and judge-calibration verification (#435).

Standard library only; makes no network calls and writes nothing except the
two report files passed on the command line. It verifies manually imported
structured reviews from independent external sessions (for example Codex and
Antigravity) against a target revision, task version and rubric version, and
calibrates judges on a small blinded set with executable ground truth.

The operator assembles review bundles by hand from independent sessions. This
module never sends session data or patches anywhere and never imports session
content: it only reads the structured JSON the operator supplies.

Review rules:
- A review must carry reviewer identity, independence, exact revision, task
  and rubric versions, decision and evidence.
- Self-review (same identity or same tool family), non-independent reviews and
  reviewers served through Auto (including rescue) are rejected; identity,
  family and duplicate matching is case-insensitive.
- Revisions must be exact 40-character hexadecimal commit ids.
- Stale revisions, version mismatches and duplicate reviewers are rejected.
- Findings must carry a defect category and evidence; malformed findings are
  dropped and stay visible. Repeated comments collapse to one defect.
- Missing expected reviewers abstain and stay visible; the gate never clears
  on absent evidence.

Calibration rules:
- A case's ground truth comes from a reproducible test and outranks any judge
  vote or adjudication.
- Judge disagreement requires an operator adjudication; unadjudicated
  disagreement blocks clearance. Adjudications need a non-empty rationale and
  an adjudicator distinct from the author and every reviewer.
- Strict-format failures, false passes and false failures are reported by
  domain with sample counts.

Report decisions: "cleared", "blocked" or "abstain".
Exit codes: 0 cleared, 2 blocked or abstain (fail-closed), 1 input error.

See docs/NURI-PRE-MERGE-REVIEW.md for the schema, operator steps and rollback.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
from collections.abc import Mapping, Sequence
from pathlib import Path
from typing import Any

SCHEMA = "nuri_pre_merge_review_v1"
CALIBRATION_SCHEMA = "nuri_judge_calibration_v1"
REPORT_SCHEMA = "nuri_pre_merge_review_report_v1"
MAX_BYTES = 1 << 20
MAX_ITEMS = 100
MAX_CASES = 500
DECISIONS = frozenset({"approve", "request_changes", "reject", "abstain"})
CASE_KINDS = frozenset({"executable_ground_truth", "plausible_incorrect", "strict_format_failure"})
VERDICTS = frozenset({"pass", "fail", "abstain"})
STATUSES = frozenset({"open", "withdrawn"})
SHA_RE = re.compile(r"[0-9a-fA-F]{40}")
AUTO_TOKEN = "auto"
AUTO_SPLIT = re.compile(r"[^a-z0-9]+")
META_FIELDS = (
    "reviewer_id",
    "reviewer_family",
    "revision",
    "task_version",
    "rubric_version",
    "decision",
)


class ReviewInputError(ValueError):
    """Invalid or unreadable review/calibration input."""


def _nonempty(value: Any) -> bool:
    return isinstance(value, str) and bool(value.strip())


def _reject_constant(value: str):
    raise ReviewInputError(f"invalid JSON constant: {value}")


def _read_json(path: Path, label: str) -> Any:
    path = Path(path)
    try:
        with path.open("rb") as handle:
            raw = handle.read(MAX_BYTES + 1)
    except OSError as exc:
        raise ReviewInputError(f"cannot read {label}: {exc.strerror or exc}") from exc
    if len(raw) > MAX_BYTES:
        raise ReviewInputError(f"{label} exceeds size limit")
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ReviewInputError(f"{label} is not UTF-8") from exc
    try:
        return json.loads(text, parse_constant=_reject_constant)
    except ReviewInputError:
        raise
    except (json.JSONDecodeError, ValueError, RecursionError) as exc:
        message = exc.msg if isinstance(exc, json.JSONDecodeError) else str(exc)
        raise ReviewInputError(f"{label} is not valid JSON: {message}") from exc


def load_bundle(path: Path) -> dict:
    data = _read_json(path, "review bundle")
    if not isinstance(data, dict):
        raise ReviewInputError("review bundle must be an object")
    return data


def load_calibration(path: Path) -> dict:
    data = _read_json(path, "judge calibration")
    if not isinstance(data, dict):
        raise ReviewInputError("judge calibration must be an object")
    return data


def _served_tokens(served_by: str) -> list[str]:
    return [token for token in AUTO_SPLIT.split(served_by.strip().casefold()) if token]


def _is_auto(served_by: Any) -> bool:
    if not isinstance(served_by, str) or not served_by.strip():
        return True
    return AUTO_TOKEN in _served_tokens(served_by)


def _canonical_revision(value: Any, label: str) -> str:
    if not isinstance(value, str) or not SHA_RE.fullmatch(value):
        raise ReviewInputError(f"{label} must be an exact 40-character hexadecimal commit id")
    return value.lower()


def _validate_policy(source: Mapping[str, Any]) -> dict:
    opt_out = source.get("opt_out", False)
    if not isinstance(opt_out, bool):
        raise ReviewInputError("opt_out must be a boolean")
    retention_days = source.get("retention_days")
    if retention_days is not None and (
        not isinstance(retention_days, int) or isinstance(retention_days, bool) or retention_days < 0
    ):
        raise ReviewInputError("retention_days must be a non-negative integer")
    deletion = source.get("deletion")
    if deletion is None:
        deletion = {"policy": None, "requested": []}
    elif isinstance(deletion, dict):
        policy = deletion.get("policy")
        if policy is not None and not isinstance(policy, str):
            raise ReviewInputError("deletion policy must be a string")
        requested = deletion.get("requested", [])
        if not isinstance(requested, list) or not all(isinstance(item, str) for item in requested):
            raise ReviewInputError("deletion requested must be a list of strings")
        deletion = {"policy": policy, "requested": list(requested)}
    else:
        raise ReviewInputError("deletion must be an object")
    return {"opt_out": opt_out, "retention_days": retention_days, "deletion": deletion}


def _validate_finding(raw: Any) -> dict | None:
    if not isinstance(raw, Mapping):
        return None
    category = raw.get("defect_category")
    evidence = raw.get("evidence")
    if not _nonempty(category) or not _nonempty(evidence):
        return None
    status = raw.get("status", "open")
    if status not in STATUSES:
        return None
    infra = raw.get("infrastructure_failure", False)
    if not isinstance(infra, bool):
        return None
    finding_id = raw.get("finding_id")
    if finding_id is not None and not _nonempty(finding_id):
        return None
    regression_ref = raw.get("regression_ref")
    fix_ref = raw.get("fix_ref")
    withdraws = raw.get("withdraws")
    for value in (regression_ref, fix_ref, withdraws):
        if value is not None and not _nonempty(value):
            return None
    return {
        "finding_id": finding_id.strip() if isinstance(finding_id, str) else None,
        "defect_category": category.strip(),
        "evidence": evidence.strip(),
        "infrastructure_failure": infra,
        "regression_ref": regression_ref.strip() if isinstance(regression_ref, str) else None,
        "fix_ref": fix_ref.strip() if isinstance(fix_ref, str) else None,
        "status": status,
        "withdraws": withdraws.strip() if isinstance(withdraws, str) else None,
    }


def _validate_target(bundle: Mapping[str, Any]) -> dict:
    target = bundle.get("target")
    if not isinstance(target, Mapping):
        raise ReviewInputError("bundle target must be an object")
    for field in ("task_id", "task_version", "rubric_version"):
        if not _nonempty(target.get(field)):
            raise ReviewInputError(f"bundle target missing {field}")
    revision = _canonical_revision(target.get("revision"), "bundle target revision")
    author = bundle.get("author")
    if not isinstance(author, Mapping) or not _nonempty(author.get("identity")):
        raise ReviewInputError("bundle author missing identity")
    family = author.get("family", "")
    if not isinstance(family, str):
        raise ReviewInputError("bundle author family must be a string")
    return {
        "revision": revision,
        "task_id": target["task_id"].strip(),
        "task_version": target["task_version"].strip(),
        "rubric_version": target["rubric_version"].strip(),
        "author_identity": author["identity"].strip(),
        "author_family": family.strip(),
    }


def _served_reason(served_by: Any, target: Mapping[str, Any]) -> str | None:
    if _is_auto(served_by):
        return "auto_fallback"
    normalized = served_by.strip().casefold()
    if normalized == target["author_identity"].casefold():
        return "self_review"
    author_family = target["author_family"].casefold()
    if author_family and normalized == author_family:
        return "not_independent"
    return None


def _rejection_reason(entry: Mapping[str, Any], target: Mapping[str, Any]) -> str | None:
    for field_name in META_FIELDS:
        if not _nonempty(entry.get(field_name)):
            return "missing_metadata"
    if not _nonempty(entry.get("evidence")):
        return "missing_evidence"
    decision = entry["decision"].strip()
    if decision not in DECISIONS:
        return "missing_metadata"
    revision = _canonical_revision(entry["revision"], "review revision")
    if entry["reviewer_id"].strip().casefold() == target["author_identity"].casefold():
        return "self_review"
    if entry.get("independent") is not True:
        return "not_independent"
    author_family = target["author_family"].casefold()
    if author_family and entry["reviewer_family"].strip().casefold() == author_family:
        return "not_independent"
    served_reason = _served_reason(entry.get("served_by"), target)
    if served_reason:
        return served_reason
    if revision != target["revision"]:
        return "stale_revision"
    if entry["task_version"].strip() != target["task_version"]:
        return "version_mismatch"
    if entry["rubric_version"].strip() != target["rubric_version"]:
        return "version_mismatch"
    return None


def validate_reviews(bundle: Mapping[str, Any]) -> dict:
    if not isinstance(bundle, Mapping) or bundle.get("schema") != SCHEMA:
        raise ReviewInputError(f"review bundle must declare schema {SCHEMA}")
    target = _validate_target(bundle)
    policy = _validate_policy(bundle)
    raw_reviews = bundle.get("reviews")
    if not isinstance(raw_reviews, list) or len(raw_reviews) > MAX_ITEMS:
        raise ReviewInputError("reviews must be a bounded list")
    raw_expected = bundle.get("expected_reviewers", [])
    if not isinstance(raw_expected, list) or not all(_nonempty(item) for item in raw_expected):
        raise ReviewInputError("expected_reviewers must be a list of non-empty strings")

    accepted: list[dict] = []
    rejected: list[dict] = []
    abstains: list[dict] = []
    rejected_findings: list[dict] = []
    seen_reviewers: set[tuple[str, str]] = set()
    accepted_ids: set[str] = set()
    abstained_ids: set[str] = set()

    for index, entry in enumerate(raw_reviews):
        if not isinstance(entry, Mapping):
            rejected.append({"index": index, "reviewer_id": None, "reason": "missing_metadata"})
            continue
        reviewer_id = entry.get("reviewer_id")
        reviewer_label = reviewer_id.strip() if _nonempty(reviewer_id) else None
        reason = _rejection_reason(entry, target)
        if reason is not None:
            rejected.append({"index": index, "reviewer_id": reviewer_label, "reason": reason})
            continue
        decision = entry["decision"].strip()
        if decision == "abstain":
            abstains.append({"reviewer_id": reviewer_label, "reason": "reviewer_abstained"})
            abstained_ids.add(reviewer_label.casefold())
            continue
        revision = _canonical_revision(entry["revision"], "review revision")
        key = (reviewer_label.casefold(), revision)
        if key in seen_reviewers:
            rejected.append({"index": index, "reviewer_id": reviewer_label, "reason": "duplicate"})
            continue
        seen_reviewers.add(key)
        accepted_ids.add(reviewer_label.casefold())
        valid_findings: list[dict] = []
        raw_findings = entry.get("findings", [])
        if not isinstance(raw_findings, list) or len(raw_findings) > MAX_ITEMS:
            rejected_findings.append({"index": index, "reviewer_id": reviewer_label, "reason": "invalid_findings"})
            raw_findings = []
        for finding_index, raw_finding in enumerate(raw_findings):
            finding = _validate_finding(raw_finding)
            if finding is None:
                rejected_findings.append(
                    {"index": index, "reviewer_id": reviewer_label, "finding_index": finding_index,
                     "reason": "missing_category_or_evidence"}
                )
                continue
            valid_findings.append(finding)
        accepted.append(
            {
                "index": index,
                "reviewer_id": reviewer_label,
                "reviewer_family": entry["reviewer_family"].strip(),
                "served_by": entry["served_by"].strip(),
                "revision": revision,
                "task_version": entry["task_version"].strip(),
                "rubric_version": entry["rubric_version"].strip(),
                "decision": decision,
                "evidence": entry["evidence"].strip(),
                "findings": valid_findings,
            }
        )

    missing_expected = False
    for expected_id in raw_expected:
        expected = expected_id.strip()
        if expected.casefold() in abstained_ids:
            missing_expected = True
            continue
        if expected.casefold() not in accepted_ids:
            missing_expected = True
            abstains.append({"reviewer_id": expected, "reason": "missing_reviewer"})
    if not accepted:
        decision = "abstain"
    elif any(item["decision"] in ("request_changes", "reject") for item in accepted):
        decision = "changes_requested"
    elif missing_expected:
        decision = "abstain"
    else:
        decision = "cleared"
    return {
        "schema": SCHEMA,
        "target": target,
        "policy": policy,
        "accepted": accepted,
        "rejected": rejected,
        "abstains": abstains,
        "rejected_findings": rejected_findings,
        "decision": decision,
    }


def _fingerprint(finding: Mapping[str, Any]) -> str:
    payload = json.dumps(
        [
            finding["defect_category"].lower(),
            finding["evidence"].strip().lower(),
            finding.get("regression_ref") or "",
        ],
        sort_keys=True,
    )
    return hashlib.sha256(payload.encode("utf-8")).hexdigest()


def attach_findings(validation: Mapping[str, Any], bundle: Mapping[str, Any] | None = None) -> dict:
    if bundle is not None:
        source = bundle
    else:
        stored = validation.get("policy") if isinstance(validation, Mapping) else None
        if not isinstance(stored, Mapping):
            raise ReviewInputError("attach_findings needs a bundle or a validation carrying policy")
        source = stored
    policy = _validate_policy(source)
    target = validation["target"]
    base = {
        "revision": target["revision"],
        "task_id": target["task_id"],
        "task_version": target["task_version"],
        "rubric_version": target["rubric_version"],
        "opt_out": policy["opt_out"],
        "retention_days": policy["retention_days"],
        "deletion": policy["deletion"],
        "findings": [],
        "withdrawn": [],
        "deleted": [],
        "rejected_findings": list(validation.get("rejected_findings", [])),
        "counts": {
            "open": 0,
            "withdrawn": 0,
            "deleted": 0,
            "repeats_collapsed": 0,
            "infrastructure_failures": 0,
            "product_defects": 0,
        },
    }
    if policy["opt_out"]:
        base["opt_out_suppressed"] = sum(len(review.get("findings", [])) for review in validation["accepted"])
        return base

    by_fingerprint: dict[str, dict] = {}
    withdrawal_targets: list[tuple[str, str]] = []
    for review_entry in validation["accepted"]:
        reviewer_id = review_entry["reviewer_id"]
        for finding in review_entry.get("findings", []):
            fp = _fingerprint(finding)
            if finding.get("withdraws"):
                withdrawal_targets.append((finding["withdraws"], reviewer_id))
            if finding["status"] == "withdrawn":
                existing = by_fingerprint.get(fp)
                if existing is not None:
                    if existing["status"] == "open":
                        existing["status"] = "withdrawn"
                        existing["withdrawn_by"] = reviewer_id
                    continue
                finding_id = finding["finding_id"] or f"f-{fp[:12]}"
                item = dict(finding)
                item["finding_id"] = finding_id
                item["task_id"] = target["task_id"]
                item["revision"] = target["revision"]
                item["reviewer_id"] = reviewer_id
                item["reviewer_family"] = review_entry["reviewer_family"]
                item["repeats"] = 1
                item["status"] = "withdrawn"
                item["withdrawn_by"] = reviewer_id
                by_fingerprint[fp] = item
                continue
            existing = by_fingerprint.get(fp)
            if existing is not None:
                existing["repeats"] += 1
                existing["infrastructure_failure"] = (
                    existing["infrastructure_failure"] and finding["infrastructure_failure"]
                )
                if existing["status"] == "open":
                    base["counts"]["repeats_collapsed"] += 1
                continue
            finding_id = finding["finding_id"] or f"f-{fp[:12]}"
            item = dict(finding)
            item["finding_id"] = finding_id
            item["task_id"] = target["task_id"]
            item["revision"] = target["revision"]
            item["reviewer_id"] = reviewer_id
            item["reviewer_family"] = review_entry["reviewer_family"]
            item["repeats"] = 1
            item.pop("withdraws", None)
            by_fingerprint[fp] = item

    for target_id, reviewer_id in withdrawal_targets:
        for item in by_fingerprint.values():
            if item["finding_id"] == target_id and item["status"] == "open":
                item["status"] = "withdrawn"
                item["withdrawn_by"] = reviewer_id

    deletion_refs = set(policy["deletion"]["requested"])
    open_items: list[dict] = []
    withdrawn_items: list[dict] = []
    deleted_items: list[dict] = []
    for item in by_fingerprint.values():
        item.pop("withdraws", None)
        if item["finding_id"] in deletion_refs or f"finding:{item['finding_id']}" in deletion_refs:
            deleted_items.append(item)
        elif item["status"] == "withdrawn":
            withdrawn_items.append(item)
        else:
            open_items.append(item)

    open_items.sort(key=lambda item: item["finding_id"])
    withdrawn_items.sort(key=lambda item: item["finding_id"])
    deleted_items.sort(key=lambda item: item["finding_id"])
    base["findings"] = open_items
    base["withdrawn"] = withdrawn_items
    base["deleted"] = deleted_items
    base["counts"].update(
        {
            "open": len(open_items),
            "withdrawn": len(withdrawn_items),
            "deleted": len(deleted_items),
            "infrastructure_failures": sum(1 for item in open_items if item["infrastructure_failure"]),
            "product_defects": sum(1 for item in open_items if not item["infrastructure_failure"]),
        }
    )
    return base


def _judge_domain_entry() -> dict:
    return {"samples": 0, "agreed": 0, "agreement_rate": 0.0, "false_passes": 0, "false_failures": 0}


def calibrate_judges(
    data: Mapping[str, Any],
    *,
    author_identity: str | None = None,
    reviewer_ids: Sequence[str] | None = None,
) -> dict:
    if not isinstance(data, Mapping) or data.get("schema") != CALIBRATION_SCHEMA:
        raise ReviewInputError(f"calibration must declare schema {CALIBRATION_SCHEMA}")
    raw_judges = data.get("judges")
    if (
        not isinstance(raw_judges, list)
        or not raw_judges
        or len(raw_judges) > MAX_ITEMS
        or not all(_nonempty(item) for item in raw_judges)
    ):
        raise ReviewInputError("judges must be a non-empty bounded list of strings")
    judges = [item.strip() for item in raw_judges]
    if len(set(judges)) != len(judges):
        raise ReviewInputError("judges must be unique")
    rubric_version = data.get("rubric_version")
    if not _nonempty(rubric_version):
        raise ReviewInputError("calibration rubric_version must be a non-empty string")
    raw_cases = data.get("cases")
    if not isinstance(raw_cases, list) or len(raw_cases) > MAX_CASES:
        raise ReviewInputError("cases must be a bounded list")
    raw_adjudications = data.get("adjudications", [])
    if not isinstance(raw_adjudications, list) or len(raw_adjudications) > MAX_CASES:
        raise ReviewInputError("adjudications must be a bounded list")

    adjudications: dict[str, dict] = {}
    adjudicator_norms: set[str] = set()
    author_norm = (author_identity or "").strip().casefold()
    for item in reviewer_ids or ():
        if isinstance(item, str) and item.strip():
            adjudicator_norms.add(item.strip().casefold())
    for entry in raw_adjudications:
        if not isinstance(entry, Mapping):
            raise ReviewInputError("adjudication must be an object")
        case_id = entry.get("case_id")
        adjudicator = entry.get("adjudicator_id")
        decision = entry.get("decision")
        rationale = entry.get("rationale")
        if not _nonempty(case_id) or not _nonempty(adjudicator) or decision not in ("pass", "fail"):
            raise ReviewInputError("adjudication needs case_id, adjudicator_id and pass/fail decision")
        if not isinstance(rationale, str) or not rationale.strip():
            raise ReviewInputError("adjudication rationale must be a non-empty string")
        normalized_case = case_id.strip()
        if normalized_case in adjudications:
            raise ReviewInputError(f"duplicate adjudication for case: {normalized_case}")
        adjudicator_norm = adjudicator.strip().casefold()
        if author_norm and adjudicator_norm == author_norm:
            raise ReviewInputError("adjudicator must not match the review author identity")
        if adjudicator_norm in adjudicator_norms:
            raise ReviewInputError("adjudicator must not match a reviewer identity")
        adjudications[normalized_case] = {
            "adjudicator_id": adjudicator.strip(),
            "decision": decision,
            "rationale": rationale.strip(),
        }

    judge_stats = {
        jid: {
            "samples": 0,
            "agreed": 0,
            "agreement_rate": 0.0,
            "false_passes": 0,
            "false_failures": 0,
            "abstains": 0,
            "strict_format_failures": 0,
            "disagreements": 0,
            "by_domain": {},
        }
        for jid in judges
    }
    domain_stats: dict[str, dict] = {}
    cases_report: list[dict] = []
    adjudication_required: list[str] = []
    adjudication_conflicts: list[str] = []
    seen_cases: set[str] = set()

    for raw_case in raw_cases:
        if not isinstance(raw_case, Mapping):
            raise ReviewInputError("case must be an object")
        case_id = raw_case.get("case_id")
        domain = raw_case.get("domain")
        kind = raw_case.get("kind")
        ground_truth = raw_case.get("ground_truth")
        if not _nonempty(case_id):
            raise ReviewInputError("case missing case_id")
        if case_id.strip() in seen_cases:
            raise ReviewInputError(f"duplicate case_id: {case_id}")
        seen_cases.add(case_id.strip())
        if not _nonempty(domain):
            raise ReviewInputError(f"case {case_id} missing domain")
        if kind not in CASE_KINDS:
            raise ReviewInputError(f"case {case_id} has unknown kind")
        if ground_truth not in ("pass", "fail"):
            raise ReviewInputError(f"case {case_id} ground_truth must be pass or fail")
        if kind in ("executable_ground_truth", "plausible_incorrect") and not _nonempty(raw_case.get("test_ref")):
            raise ReviewInputError(f"case {case_id} needs a reproducible test_ref")
        raw_verdicts = raw_case.get("judge_verdicts", {})
        if not isinstance(raw_verdicts, Mapping):
            raise ReviewInputError(f"case {case_id} judge_verdicts must be an object")

        domain_entry = domain_stats.setdefault(
            domain.strip(),
            {"samples": 0, "disagreements": 0, "false_passes": 0, "false_failures": 0, "strict_format_failures": 0},
        )
        domain_entry["samples"] += 1

        participating: dict[str, str] = {}
        per_judge: dict[str, str] = {}
        for jid in judges:
            raw_verdict = raw_verdicts.get(jid, "abstain")
            verdict = raw_verdict if raw_verdict in VERDICTS else "strict_format_failure"
            per_judge[jid] = str(verdict)
            stats = judge_stats[jid]
            if verdict == "strict_format_failure":
                stats["strict_format_failures"] += 1
                domain_entry["strict_format_failures"] += 1
            elif verdict == "abstain":
                stats["abstains"] += 1
            else:
                participating[jid] = verdict
                stats["samples"] += 1
                judge_domain = stats["by_domain"].setdefault(domain.strip(), _judge_domain_entry())
                judge_domain["samples"] += 1
                if verdict == ground_truth:
                    stats["agreed"] += 1
                    judge_domain["agreed"] += 1
                elif verdict == "pass":
                    stats["false_passes"] += 1
                    judge_domain["false_passes"] += 1
                    domain_entry["false_passes"] += 1
                else:
                    stats["false_failures"] += 1
                    judge_domain["false_failures"] += 1
                    domain_entry["false_failures"] += 1

        disagreement = len(set(participating.values())) > 1
        if disagreement:
            domain_entry["disagreements"] += 1
            for jid, verdict in participating.items():
                others = {value for other, value in participating.items() if other != jid}
                if any(value != verdict for value in others):
                    judge_stats[jid]["disagreements"] += 1
        adjudication = adjudications.get(case_id.strip())
        adjudicated = adjudication is not None
        if disagreement and not adjudicated:
            adjudication_required.append(case_id.strip())
        if adjudicated and adjudication["decision"] != ground_truth:
            adjudication_conflicts.append(case_id.strip())
        cases_report.append(
            {
                "case_id": case_id.strip(),
                "domain": domain.strip(),
                "kind": kind,
                "ground_truth": ground_truth,
                "effective_decision": ground_truth,
                "test_ref": str(raw_case.get("test_ref") or "").strip() or None,
                "verdicts": per_judge,
                "disagreement": disagreement,
                "adjudicated": adjudicated,
                "adjudication": adjudication,
            }
        )

    for stats in judge_stats.values():
        if stats["samples"]:
            stats["agreement_rate"] = stats["agreed"] / stats["samples"]
        for domain_entry in stats["by_domain"].values():
            if domain_entry["samples"]:
                domain_entry["agreement_rate"] = domain_entry["agreed"] / domain_entry["samples"]

    for case_id in adjudications:
        if case_id not in seen_cases:
            raise ReviewInputError(f"adjudication references unknown case: {case_id}")

    uncalibrated = [jid for jid in judges if judge_stats[jid]["samples"] == 0]
    totals = {
        "cases": len(cases_report),
        "disagreements": sum(1 for case in cases_report if case["disagreement"]),
        "strict_format_failures": sum(stats["strict_format_failures"] for stats in judge_stats.values()),
        "false_passes": sum(stats["false_passes"] for stats in judge_stats.values()),
        "false_failures": sum(stats["false_failures"] for stats in judge_stats.values()),
        "adjudication_required": len(adjudication_required),
    }
    return {
        "schema": CALIBRATION_SCHEMA,
        "rubric_version": rubric_version.strip() if isinstance(rubric_version, str) else None,
        "judges": judge_stats,
        "domains": domain_stats,
        "cases": cases_report,
        "adjudication_required": adjudication_required,
        "adjudication_conflicts": adjudication_conflicts,
        "uncalibrated_judges": uncalibrated,
        "totals": totals,
    }


def build_report(bundle: Mapping[str, Any], calibration: Mapping[str, Any] | None = None) -> dict:
    validation = validate_reviews(bundle)
    findings = attach_findings(validation, bundle)
    reviewer_ids = []
    for entry in bundle.get("reviews", []):
        if isinstance(entry, Mapping) and _nonempty(entry.get("reviewer_id")):
            reviewer_ids.append(entry["reviewer_id"].strip())
    for expected_id in bundle.get("expected_reviewers", []):
        if isinstance(expected_id, str) and expected_id.strip():
            reviewer_ids.append(expected_id.strip())
    calibration_report = (
        calibrate_judges(
            calibration,
            author_identity=validation["target"]["author_identity"],
            reviewer_ids=reviewer_ids,
        )
        if calibration is not None
        else None
    )
    target = validation["target"]
    blocking_reasons: list[str] = []
    if validation["decision"] == "changes_requested":
        blocking_reasons.append("review_requested_changes")
    if findings["counts"]["product_defects"] > 0:
        blocking_reasons.append("open_product_defects")
    if calibration_report is not None:
        cal_version = calibration_report.get("rubric_version")
        if cal_version is not None and cal_version != target["rubric_version"]:
            blocking_reasons.append("stale_calibration")
        for jid in calibration_report["uncalibrated_judges"]:
            blocking_reasons.append(f"uncalibrated_judge:{jid}")
        for case_id in calibration_report["adjudication_required"]:
            blocking_reasons.append(f"judge_disagreement_unadjudicated:{case_id}")
        for case_id in calibration_report["adjudication_conflicts"]:
            blocking_reasons.append(f"adjudication_conflict:{case_id}")

    if not validation["accepted"]:
        decision = "abstain"
    elif blocking_reasons:
        decision = "blocked"
    elif validation["decision"] == "abstain":
        decision = "abstain"
    else:
        decision = "cleared"

    return {
        "schema": REPORT_SCHEMA,
        "target": {
            "revision": target["revision"],
            "task_id": target["task_id"],
            "task_version": target["task_version"],
            "rubric_version": target["rubric_version"],
        },
        "decision": decision,
        "blocking_reasons": blocking_reasons,
        "visible_abstains": validation["abstains"],
        "review": validation,
        "findings": findings,
        "calibration": calibration_report,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    target = report["target"]
    lines = [
        "# Independent pre-merge review report",
        "",
        f"- Decision: `{report['decision']}`",
        f"- Revision: `{target['revision']}`",
        f"- Task: `{target['task_id']}` (task `{target['task_version']}`, rubric `{target['rubric_version']}`)",
        f"- Accepted reviews: {len(report['review']['accepted'])}",
        f"- Rejected reviews: {len(report['review']['rejected'])}",
        f"- Visible abstains: {len(report['visible_abstains'])}",
        "",
    ]
    if report["blocking_reasons"]:
        lines.append("## Blocking reasons")
        lines.append("")
        lines.extend(f"- {reason}" for reason in report["blocking_reasons"])
        lines.append("")
    if report["visible_abstains"]:
        lines.append("## Visible abstains")
        lines.append("")
        for item in report["visible_abstains"]:
            lines.append(f"- `{item['reviewer_id']}`: {item['reason']}")
        lines.append("")
    if report["review"]["rejected"]:
        lines.append("## Rejected reviews")
        lines.append("")
        for item in report["review"]["rejected"]:
            lines.append(f"- `{item['reviewer_id']}`: {item['reason']}")
        lines.append("")
    findings = report["findings"]
    lines.append("## Validated findings")
    lines.append("")
    lines.append(
        f"open={findings['counts']['open']} withdrawn={findings['counts']['withdrawn']} "
        f"infrastructure={findings['counts']['infrastructure_failures']} "
        f"product={findings['counts']['product_defects']} repeats_collapsed={findings['counts']['repeats_collapsed']}"
    )
    lines.append("")
    if findings.get("opt_out"):
        lines.append("- Operator opted out: no findings are attached.")
        lines.append("")
    lines.append(
        f"- Retention days: {findings['retention_days'] if findings['retention_days'] is not None else 'unspecified'}; "
        f"deletion policy: {findings['deletion']['policy'] or 'unspecified'}"
    )
    lines.append("")
    calibration_report = report.get("calibration")
    if calibration_report is not None:
        lines.append("## Judge calibration")
        lines.append("")
        lines.append("| Domain | Samples | Disagreements | False passes | False failures | Strict format |")
        lines.append("|---|---|---|---|---|---|")
        for domain, entry in sorted(calibration_report["domains"].items()):
            lines.append(
                f"| {domain} | {entry['samples']} | {entry['disagreements']} | {entry['false_passes']} | "
                f"{entry['false_failures']} | {entry['strict_format_failures']} |"
            )
        lines.append("")
        for jid, stats in sorted(calibration_report["judges"].items()):
            lines.append(
                f"- `{jid}`: samples={stats['samples']} agreement={stats['agreement_rate']:.3f} "
                f"false_passes={stats['false_passes']} false_failures={stats['false_failures']} "
                f"strict_format_failures={stats['strict_format_failures']}"
            )
        lines.append("")
        if calibration_report["adjudication_required"]:
            lines.append("Adjudication required: " + ", ".join(calibration_report["adjudication_required"]))
            lines.append("")
    return "\n".join(lines).rstrip() + "\n"


def _write_text(path: Path, text: str) -> None:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def _paths_equivalent(left: Path, right: Path) -> bool:
    left = Path(left)
    right = Path(right)
    try:
        if left.exists() and right.exists():
            return os.path.samefile(left, right)
    except OSError:
        pass
    return left.resolve() == right.resolve()


def _check_output_paths(args: argparse.Namespace) -> str | None:
    labeled = [
        ("--review-bundle", args.review_bundle),
        ("--calibration", args.calibration),
        ("--json-out", args.json_out),
        ("--markdown-out", args.markdown_out),
    ]
    paths = [(label, Path(value)) for label, value in labeled if value is not None]
    for i in range(len(paths)):
        for j in range(i + 1, len(paths)):
            label_i, path_i = paths[i]
            label_j, path_j = paths[j]
            if _paths_equivalent(path_i, path_j):
                return f"{label_i} and {label_j} resolve to the same path; refusing to write"
    return None


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--review-bundle", required=True, type=Path)
    parser.add_argument("--calibration", type=Path)
    parser.add_argument("--json-out", type=Path)
    parser.add_argument("--markdown-out", type=Path)
    args = parser.parse_args(argv)
    collision = _check_output_paths(args)
    if collision is not None:
        print(f"error: {collision}", file=sys.stderr)
        return 1
    try:
        bundle = load_bundle(args.review_bundle)
        calibration = load_calibration(args.calibration) if args.calibration else None
        report = build_report(bundle, calibration)
    except ReviewInputError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    encoded = json.dumps(report, indent=2, sort_keys=True) + "\n"
    if args.json_out:
        _write_text(args.json_out, encoded)
    else:
        sys.stdout.write(encoded)
    if args.markdown_out:
        _write_text(args.markdown_out, render_markdown(report))
    return 0 if report["decision"] == "cleared" else 2


if __name__ == "__main__":
    raise SystemExit(main())
