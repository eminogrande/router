#!/usr/bin/env python3
"""Select, freeze and validate a reproducible three-judge panel. Standard library only, offline.

Selection ranks judges from a dated evidence registry; no model or provider name
lives in this module. ``select`` freezes a manifest for one run, ``verify``
re-checks a frozen manifest, and ``validate`` unblinds pair grades, verifies the
served identity and abstains whenever quorum is incomplete.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import statistics
from collections.abc import Mapping, Sequence
from datetime import date, timedelta
from pathlib import Path
from typing import Any

SCHEMA = "nuri-judge-manifest-v1"
SHAPES = ("open-3", "open-2-external-1")
QUORUM = 3
MIN_ANCHOR_ACCURACY = 0.8
MIN_ANCHOR_COUNT = 20
MAX_EVIDENCE_AGE_DAYS = 180
MAX_AVAILABILITY_AGE = timedelta(days=7)
MAX_SPREAD = 0.4
REFERENCE_TOLERANCE = 0.1
DEFAULT_EVIDENCE = Path(__file__).resolve().parent / "judges" / "evidence.example.json"


def _canonical(payload: Any) -> str:
    return json.dumps(payload, sort_keys=True, separators=(",", ":"), allow_nan=False)


def _sha256(payload: Any) -> str:
    return hashlib.sha256(_canonical(payload).encode("utf-8")).hexdigest()


def _day(value: object) -> date | None:
    try:
        return date.fromisoformat(value) if isinstance(value, str) else None
    except ValueError:
        return None


def _number(value: object) -> float | None:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if number == number and abs(number) != float("inf") else None


def family_groups(correlated: Sequence[Sequence[str]]) -> dict[str, str]:
    """Map every family to one group name; declared correlated families share a group."""
    groups: dict[str, str] = {}

    def find(name: str) -> str:
        while groups.get(name, name) != name:
            name = groups[name]
        return name

    for pair in correlated:
        names = sorted(find(str(member)) for member in pair)
        for name in names[1:]:
            groups[name] = names[0]
    return groups


def eligibility(entry: Mapping[str, Any], at: date) -> list[str]:
    """Return the reasons a judge is ineligible; an empty list means eligible."""
    reasons = []
    attribution = entry.get("attribution") or {}
    if not entry.get("id") or not entry.get("version") or not entry.get("family"):
        reasons.append("identity-missing")
    if attribution.get("verified") is not True or not attribution.get("publisher") or not attribution.get("license"):
        reasons.append("attribution-unverified")
    if entry.get("external"):
        if not isinstance(entry.get("authorized"), Mapping) or not entry["authorized"].get("by"):
            reasons.append("external-unauthorized")
    elif attribution.get("weights_open") is not True:
        reasons.append("weights-not-open")
    evidence = entry.get("evidence") or {}
    evidence_day = _day(evidence.get("date"))
    if evidence_day is None or not evidence.get("source"):
        reasons.append("evidence-missing")
    elif at - evidence_day > timedelta(days=MAX_EVIDENCE_AGE_DAYS):
        reasons.append("evidence-stale")
    anchors = entry.get("anchors") or {}
    anchor_day, accuracy = _day(anchors.get("date")), _number(anchors.get("accuracy"))
    if anchor_day is None or at - anchor_day > timedelta(days=MAX_EVIDENCE_AGE_DAYS):
        reasons.append("anchors-stale")
    if accuracy is None or accuracy < MIN_ANCHOR_ACCURACY:
        reasons.append("anchor-accuracy-below-min")
    if not isinstance(anchors.get("count"), int) or anchors["count"] < MIN_ANCHOR_COUNT:
        reasons.append("anchor-count-below-min")
    availability = entry.get("availability") or {}
    available_day = _day(availability.get("verified_on"))
    if availability.get("ok") is not True or available_day is None:
        reasons.append("availability-unverified")
    elif at - available_day > MAX_AVAILABILITY_AGE:
        reasons.append("availability-stale")
    return reasons


def rank_judges(evidence: Mapping[str, Any], at: date) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Rank eligible judges deterministically and record why each omitted judge dropped out.

    Order: higher anchor accuracy, higher external coding score, newer evidence, lower
    reference disagreement, then judge id ascending. Later keys only matter on ties.
    """
    groups = family_groups(evidence.get("correlated_families") or [])
    eligible, omitted = [], []
    for entry in evidence.get("judges") or []:
        reasons = eligibility(entry, at)
        if reasons:
            omitted.append({"id": entry.get("id"), "reasons": reasons})
            continue
        anchor = entry["anchors"]
        eligible.append(
            {
                "id": entry["id"],
                "version": entry["version"],
                "family": entry["family"],
                "group": groups.get(entry["family"], entry["family"]),
                "external": bool(entry.get("external")),
                "accuracy": float(anchor["accuracy"]),
                "key": (
                    -float(anchor["accuracy"]),
                    -float(entry["evidence"]["coding_score"]),
                    -date.fromisoformat(str(entry["evidence"]["date"])).toordinal(),  # newer first
                    float(entry.get("reference_disagreement", 1.0)),
                    entry["id"],
                ),
            }
        )
    eligible.sort(key=lambda item: item.pop("key"))
    return eligible, omitted


def select_panel(
    evidence: Mapping[str, Any],
    at: date,
    shape: str,
    prompt_version: str,
    rubric_version: str,
    reference_panel: str,
) -> dict[str, Any]:
    """Build the frozen manifest for one run from the ranked eligible judges."""
    if shape not in SHAPES:
        raise ValueError("shape must be one of " + ", ".join(SHAPES))
    ranked, omitted = rank_judges(evidence, at)
    wanted = 3 if shape == "open-3" else 2
    chosen: list[dict[str, Any]] = []

    def take(external: bool, count: int) -> None:
        for judge in ranked:
            if len(chosen) >= count or judge in chosen:
                continue
            if judge["external"] == external and all(judge["group"] != other["group"] for other in chosen):
                chosen.append(judge)

    take(external=False, count=wanted)
    if shape == "open-2-external-1":
        take(external=True, count=QUORUM)
    reserve = next(
        (
            judge
            for judge in ranked
            if judge not in chosen
            and not judge["external"]
            and all(judge["group"] != other["group"] for other in chosen)
        ),
        None,
    )
    reasons = {entry["id"]: entry["reasons"] for entry in omitted}
    for judge in ranked:
        if judge not in chosen and judge is not reserve:
            keeper = next((other["id"] for other in chosen if other["group"] == judge["group"]), None)
            reasons.setdefault(judge["id"], ["family-conflict:" + keeper] if keeper else ["not-selected"])
    # ponytail: a lower-ranked judge never displaces a chosen one for a conflicting family
    judges = [
        {key: judge[key] for key in ("id", "version", "family", "group", "external", "accuracy")} for judge in chosen
    ]
    manifest = {
        "schema_version": SCHEMA,
        "frozen": True,
        "run_date": at.isoformat(),
        "shape": shape,
        "prompt_version": prompt_version,
        "rubric_version": rubric_version,
        "reference_panel": reference_panel,
        "evidence_sha256": _sha256(evidence),
        "judges": judges,
        "reserve": reserve
        and {key: reserve[key] for key in ("id", "version", "family", "group", "external", "accuracy")},
        "omitted": [{"id": judge_id, "reasons": why} for judge_id, why in sorted(reasons.items())],
        "complete": len(judges) == QUORUM,
    }
    manifest["manifest_sha256"] = _sha256(manifest)
    return manifest


def verify_manifest(manifest: Mapping[str, Any]) -> list[str]:
    """Return every problem a frozen manifest has; an empty list means it is usable."""
    body = {key: value for key, value in manifest.items() if key != "manifest_sha256"}
    problems = []
    if manifest.get("schema_version") != SCHEMA or manifest.get("frozen") is not True:
        problems.append("not-frozen")
    if manifest.get("manifest_sha256") != _sha256(body):
        problems.append("hash-mismatch")
    if manifest.get("shape") not in SHAPES:
        problems.append("shape-unknown")
    judges = manifest.get("judges") or []
    ids = [judge.get("id") for judge in judges]
    if len(ids) != len(set(ids)):
        problems.append("duplicate-judge")
    groups = [judge.get("group") for judge in judges]
    if len(groups) != len(set(groups)):
        problems.append("family-conflict")
    if len(judges) != QUORUM:
        problems.append("quorum-incomplete")
    if manifest.get("shape") == "open-2-external-1" and sum(bool(judge.get("external")) for judge in judges) != 1:
        problems.append("external-judge-missing")
    reserve = manifest.get("reserve")
    if reserve and (reserve.get("id") in ids or reserve.get("group") in groups):
        problems.append("reserve-conflicts")
    return problems


def panel_for(manifest: Mapping[str, Any], candidate_family: str) -> tuple[list[dict[str, Any]], list[str]]:
    """Return the judges who may grade a candidate and the ids the reserve replaced.

    A judge never grades its own family. The reserve, an open judge, may replace a
    conflicted open judge; a conflicted external judge leaves the panel incomplete.
    """
    judges, replaced = [], []
    use_reserve = False
    for judge in manifest.get("judges") or []:
        if judge.get("group") == candidate_family or judge.get("family") == candidate_family:
            replaced.append(judge["id"])
            use_reserve = use_reserve or not judge.get("external")
            continue
        judges.append(judge)
    if use_reserve and manifest.get("reserve"):
        judges.append(manifest["reserve"])
    return judges, replaced


def blind_order(sample_id: str, prompt_version: str) -> dict[str, str]:
    """Map the blind labels A and B to candidate and reference deterministically per sample."""
    digest = hashlib.sha256(f"{prompt_version}:{sample_id}".encode()).digest()
    first, second = ("candidate", "reference") if digest[0] % 2 == 0 else ("reference", "candidate")
    return {"A": first, "B": second}


def unblind(order: Mapping[str, str], scores: Mapping[str, Any]) -> dict[str, float]:
    """Turn ``{"A": x, "B": y}`` into ``{"candidate": a, "reference": b}``; drop invalid scores."""
    return {
        name: value
        for label, name in order.items()
        if (value := _number(scores.get(label))) is not None and 0.0 <= value <= 1.0
    }


def validate_grades(manifest: Mapping[str, Any], record: Mapping[str, Any]) -> dict[str, Any]:
    """Unblind one sample's grades, verify served identity, and abstain without quorum."""
    problems = verify_manifest(manifest)
    if problems:
        return {
            "sample_id": record.get("sample_id"),
            "status": "abstain",
            "score": None,
            "flags": ["panel-incomplete"] + problems,
            "requires_review": True,
            "raw_grades": record.get("grades"),
        }
    expected, replaced = panel_for(manifest, record.get("candidate_family"))
    flags = ["reserve-replaced:" + ",".join(replaced)] if replaced else []
    order = blind_order(str(record.get("sample_id")), manifest["prompt_version"])
    values: dict[str, float] = {}
    for grade in record.get("grades") or []:
        judge = grade.get("judge")
        if judge not in {entry["id"] for entry in expected}:
            flags.append(f"unexpected-judge:{judge}")
            continue
        if judge in values:
            flags.append(f"duplicate-grade:{judge}")
            continue
        if grade.get("served") != judge:
            flags.append(f"substitution:{judge}")
            continue
        scores = unblind(order, grade.get("scores") or {})
        if "candidate" not in scores or "reference" not in scores:
            flags.append(f"invalid-grade:{judge}")
            continue
        values[judge] = scores["candidate"]
    for judge in expected:
        if judge["id"] not in values:
            flags.append(f"outage:{judge['id']}")
    if len(values) < QUORUM:
        flags.append("quorum-incomplete")
        return _result(record, "abstain", None, flags, order, True)
    scores = [values[judge["id"]] for judge in expected]
    spread = max(scores) - min(scores)
    if spread > MAX_SPREAD:
        flags.append(f"divergent:{spread:.2f}")
    review = manifest["shape"] == "open-3" or any(
        flag.split(":")[0] in {"divergent", "reserve-replaced"} for flag in flags
    )
    return _result(record, "review" if review else "ok", statistics.median(scores), flags, order, review)


def _result(record, status, score, flags, order, review) -> dict[str, Any]:
    return {
        "sample_id": record.get("sample_id"),
        "domain": record.get("domain"),
        "status": status,
        "score": score,
        "flags": flags,
        "requires_review": review,
        "order": dict(order),
        "raw_grades": record.get("grades"),
    }


def summarize(manifest: Mapping[str, Any], records: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    """Record versions, per-domain judge agreement and changes against the fixed reference panel."""
    results = [validate_grades(manifest, record) for record in records]
    by_domain: dict[str, list[list[float]]] = {}
    reference: list[float] = []
    changed = 0
    for record, result in zip(records, results, strict=False):
        if result["status"] == "abstain":
            continue
        order = result["order"]
        judge_scores = [
            unblind(order, grade.get("scores") or {})["candidate"]
            for grade in record.get("grades") or []
            if grade.get("judge") in {entry["id"] for entry in panel_for(manifest, record.get("candidate_family"))[0]}
            and grade.get("served") == grade.get("judge")
        ]
        by_domain.setdefault(str(record.get("domain")), []).append(judge_scores)
        reference_score = _number(record.get("reference_score"))
        if reference_score is not None and result["score"] is not None:
            reference.append(abs(result["score"] - reference_score))
            changed += abs(result["score"] - reference_score) > REFERENCE_TOLERANCE
    agreement = {
        domain: round(statistics.fmean(pairwise(values) for values in groups), 4)
        for domain, groups in sorted(by_domain.items())
    }
    return {
        "schema_version": SCHEMA,
        "manifest_sha256": manifest.get("manifest_sha256"),
        "prompt_version": manifest.get("prompt_version"),
        "rubric_version": manifest.get("rubric_version"),
        "panel_version": manifest.get("manifest_sha256"),
        "reference_panel": manifest.get("reference_panel"),
        "samples": len(results),
        "abstained": sum(result["status"] == "abstain" for result in results),
        "needs_review": sum(result["requires_review"] for result in results),
        "agreement_by_domain": agreement,
        "reference_delta": {
            "samples": len(reference),
            "mean_abs_diff": round(statistics.fmean(reference), 4) if reference else None,
            "changed": changed,
        },
        "results": results,
    }


def pairwise(values: Sequence[float]) -> float:
    return (
        statistics.fmean(abs(a - b) for index, a in enumerate(values) for b in values[index + 1 :])
        if len(values) > 1
        else 0.0
    )


def _load(path: Path) -> Any:
    return json.loads(path.read_text(encoding="utf-8"))


def _jsonl(path: Path) -> list[dict[str, Any]]:
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    select = commands.add_parser("select", help="rank eligible judges and freeze a manifest")
    select.add_argument("--evidence", type=Path, default=DEFAULT_EVIDENCE)
    select.add_argument(
        "--at", type=date.fromisoformat, default=date.today, help="run date; evidence ages are measured to this day"
    )
    select.add_argument("--shape", choices=SHAPES, default="open-2-external-1")
    select.add_argument("--prompt-version", default="synthetic-nuri-v1")
    select.add_argument("--rubric-version", default="nuri-rubric-v1")
    select.add_argument("--reference-panel", default="nuri-reference-panel-v1")
    select.add_argument("--out", type=Path, required=True)
    verify = commands.add_parser("verify", help="re-check a frozen manifest")
    verify.add_argument("--manifest", type=Path, required=True)
    validate = commands.add_parser("validate", help="unblind grades and abstain without quorum")
    validate.add_argument("--manifest", type=Path, required=True)
    validate.add_argument("--grades", type=Path, required=True, help="JSONL; one sample per line")
    args = parser.parse_args(argv)
    try:
        if args.command == "select":
            manifest = select_panel(
                _load(args.evidence),
                args.at,
                args.shape,
                args.prompt_version,
                args.rubric_version,
                args.reference_panel,
            )
            args.out.parent.mkdir(parents=True, exist_ok=True)
            args.out.write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8")
            print(
                json.dumps(
                    {
                        "manifest": str(args.out),
                        "complete": manifest["complete"],
                        "judges": [j["id"] for j in manifest["judges"]],
                    }
                )
            )
            return 0 if manifest["complete"] else 1
        if args.command == "verify":
            problems = verify_manifest(_load(args.manifest))
            print(json.dumps({"problems": problems}))
            return 1 if problems else 0
        summary = summarize(_load(args.manifest), _jsonl(args.grades))
        print(json.dumps(summary, indent=2, sort_keys=True))
        return 1 if summary["abstained"] else 0
    except (OSError, ValueError, KeyError, TypeError) as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    raise SystemExit(main())
