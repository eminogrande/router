#!/usr/bin/env python3
"""Offline, read-only checklist for the model catalog refresh (#388).

One command reads the evidence files that the existing tools already wrote,
one per refresh step, and reports pass / review / failed / missing / stale per
step plus a short operator summary. It composes producers; it never runs
discovery, probes, benchmarks, scoring or publishing itself, makes no network
call and writes nothing but its two reports.

Steps and the file each expects (all optional; an absent file is ``missing``):

  discover    findings JSON from ``cmd/model-discovery --json``
  normalize   coverage JSON from ``scripts/nuri_model_coverage.py --json-out``
              (no timestamp of its own; fresh only while linked to --discover)
  reconcile   JSON stdout of ``scripts/nuri_model_lifecycle.py`` (undated)
  probe       per-binding evidence from scripts/nuri_binding_probe.py (#382)
  benchmark   JSON from ``bench/nuri/eval_model.py --output``
  simulate    ``bench/nuri/baseline.py`` output
  compare     any JSON holding ``current``, ``baseline`` and ``candidate`` metrics
              (input shape of ``bench/nuri/gates.promotion_gate``; undated)
  publish     release record; must name a released version, say ``dry_run: false``
              and carry a release date

Exit codes: 0 all eight steps passed, 3 at least one step needs attention,
2 input error. A dry run, skipped step or stale report can never be PASS.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import re
import sys
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Dict, List, Mapping, Optional, Sequence, Tuple

SCHEMA = "nuri-refresh-checklist-v1"
STEPS = ("discover", "normalize", "reconcile", "probe", "benchmark", "simulate", "compare", "publish")
STATES = ("pass", "review", "failed", "missing", "stale")
DEFAULT_MAX_AGE_HOURS = 24.0

NEXT_ACTION = {
    "missing": "Run the producing command listed in the docs and pass its output file.",
    "failed": "Fix the failing rows, rerun the producer, then rerun this checklist.",
    "review": "Review the flagged rows before proceeding.",
    "stale": "Regenerate the evidence and rerun; do not trust an old report for readiness.",
    "pass": "No action for this step.",
}

Inputs = Dict[str, Tuple[str, Any]]  # step -> (sha256 of the file, parsed document)


class InputError(Exception):
    """A file exists but cannot be read as the evidence its step needs."""


def parse_time(value: Any) -> Optional[datetime]:
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    return (parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)).astimezone(timezone.utc)


def age_hours(stamp: Any, as_of: datetime) -> Optional[float]:
    parsed = parse_time(stamp)
    return None if parsed is None else (as_of - parsed).total_seconds() / 3600.0


def is_stale(hours: Optional[float], max_age: float) -> bool:
    return hours is None or hours < 0 or hours > max_age


def stale_block(stamp: Any, hours: Optional[float], max_age: float) -> Dict[str, Any]:
    if hours is None:
        return {"state": "stale", "reason": "timestamp %r is missing or malformed" % (stamp,), "age_hours": None}
    return {"state": "stale", "reason": "timestamp %r is in the future or older than %gh" % (stamp, max_age),
            "age_hours": hours}


def is_int(value: Any) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


def name(value: Any) -> str:
    return value.strip() if isinstance(value, str) else ""


def skipped(doc: Mapping[str, Any]) -> bool:
    return bool(doc.get("dry_run") or doc.get("skipped") or name(doc.get("status")).lower() in {"dry_run", "skipped"})


def _finite(value: Any) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def _pr_blockage(pr: Any) -> Tuple[bool, Optional[str], Dict[str, Any]]:
    """Judge an operator-supplied lifecycle PR block (from ``gh pr view``).

    Fail closed: only a merged PR, or an open PR that is not a draft, is
    mergeable, has passing checks and needs no review, is clear. Anything else
    (including an unreadable block) is blockage a person must resolve.
    """
    if not isinstance(pr, Mapping):
        return True, "lifecycle pull_request block is unreadable", {}
    state = name(pr.get("state")).lower()
    detail: Dict[str, Any] = {"number": pr.get("number"), "state": state or None}
    if state == "merged":
        return False, None, detail
    if state == "closed":
        return True, "lifecycle PR closed without merging", detail
    if state != "open":
        return True, "lifecycle PR state unknown", detail
    if pr.get("draft") is not False:
        # Only an explicit boolean False is a clear draft state; absent, None and
        # truthy look-alikes ("true", 1, ...) all fail closed to review.
        return True, ("lifecycle PR is a draft" if pr.get("draft") is True
                      else "lifecycle PR draft state not explicitly false"), detail
    mergeable = name(pr.get("mergeable")).lower()
    if mergeable == "conflicting":
        return True, "lifecycle PR has merge conflicts", detail
    checks = name(pr.get("checks")).lower()
    if checks == "failing":
        return True, "lifecycle PR checks are failing", detail
    if pr.get("review_required") is True:
        return True, "lifecycle PR needs review", detail
    if mergeable != "mergeable":
        return True, "lifecycle PR mergeability unknown", detail
    if checks != "passing":
        return True, "lifecycle PR checks not passing (%s)" % (checks or "unknown"), detail
    if pr.get("review_required") is not False:
        return True, "lifecycle PR review state unknown", detail
    return False, None, detail


def _valid_alias_evidence(row: Mapping[str, Any]) -> bool:
    """Alias evidence only on a served row with the producer's exact field shapes."""
    if row.get("result") != "served":
        return False
    evidence = row.get("alias_evidence")
    if not isinstance(evidence, Mapping):
        return False
    build_id, digest = evidence.get("build_id"), evidence.get("settings_sha256")
    return (isinstance(build_id, str) and re.fullmatch(r"[A-Za-z0-9._:-]{1,128}", build_id) is not None
            and isinstance(digest, str) and re.fullmatch(r"[0-9a-f]{64}", digest) is not None)


def _selected_vs_served(rows: Sequence[Any]) -> Dict[str, Any]:
    """Compare the selected (requested) binding with the actually served identity.

    Rows that never served anything (``unavailable``) or whose record is ``stale``
    are not selected-vs-served mismatches. For producer rows carrying a
    requested/observed pair, that pair decides: matched only when the observed
    identity equals the request, or when a trusted ``alias_evidence`` attestation
    covers the difference. A ``verified_served`` claim never overrides a
    disagreeing (or absent) observed identity. ``mismatched_total`` reports every
    real mismatch so the bounded display list can never hide one.
    """
    matched = 0
    mismatched: List[Dict[str, Any]] = []
    for row in rows:
        if not isinstance(row, Mapping):
            continue
        if row.get("result") in ("unavailable", "stale"):
            continue  # nothing was served, or the record is stale: not a mismatch
        binding = name(row.get("binding"))
        verified = row.get("verified_served")
        has_pair = isinstance(row.get("requested"), Mapping) or isinstance(row.get("observed"), Mapping)
        requested = row.get("requested") if isinstance(row.get("requested"), Mapping) else {}
        observed = row.get("observed") if isinstance(row.get("observed"), Mapping) else {}
        req_provider, req_model = name(requested.get("provider")), name(requested.get("model"))
        obs_provider, obs_model = name(observed.get("provider")), name(observed.get("model"))
        selected = "%s/%s" % (req_provider, req_model) if req_provider and req_model else binding
        if obs_provider and obs_model:
            served: Optional[str] = "%s/%s" % (obs_provider, obs_model)
        elif isinstance(verified, str) and verified:
            served = verified
        else:
            served = None
        if has_pair:
            # The requested/observed pair is the source of truth, never verified_served.
            is_match = _valid_alias_evidence(row) or (bool(req_provider and req_model)
                                                      and obs_provider == req_provider and obs_model == req_model)
        else:
            # Bare rows without identities keep the exact verified_served attribution.
            is_match = (row.get("result") == "served" and bool(binding)
                        and isinstance(verified, str) and verified == binding)
        if is_match:
            matched += 1
            continue
        mismatched.append({"binding": binding, "selected": selected, "served": served, "result": row.get("result")})
    return {"matched": matched, "mismatched": sorted(mismatched, key=lambda m: m["binding"])[:5],
            "mismatched_total": len(mismatched)}


def _compare_changes(doc: Mapping[str, Any]) -> Dict[str, Any]:
    """Report the candidate's change from baseline and current for each scored metric."""
    changes: Dict[str, Any] = {}
    for metric in ("quality_cost_score", "p95_ms"):
        values = {}
        for side in ("candidate", "baseline", "current"):
            bag = doc.get(side)
            number = _finite(bag.get(metric)) if isinstance(bag, Mapping) else None
            if number is not None:
                values[side] = round(number, 6)
        if "candidate" in values and "baseline" in values:
            values["vs_baseline"] = round(values["candidate"] - values["baseline"], 6)
        if "candidate" in values and "current" in values:
            values["vs_current"] = round(values["candidate"] - values["current"], 6)
        if values:
            changes[metric] = values
    return changes


def _comparability_problems(doc: Mapping[str, Any]) -> List[str]:
    """The three sides must be measured on the same basis to be comparable.

    ``holdout_sha256`` resolves per side (the side's own value, else the shared
    top-level one) and all three sides must resolve to the same digest; absent
    evidence is never assumed comparable. ``tasks`` and ``judge_models`` are
    optional, but a present-but-malformed value (a string where an integer or a
    list belongs) is a problem, never silently dropped, and values that disagree
    are a problem too.
    """
    bags = [doc.get(side) if isinstance(doc.get(side), Mapping) else {}
            for side in ("current", "baseline", "candidate")]

    def resolve(key: str) -> List[Any]:
        # Side value first, else the shared top-level value; None when absent everywhere.
        return [bag[key] if bag.get(key) is not None else doc.get(key) for bag in bags]

    problems = []
    holdouts = [name(value) for value in resolve("holdout_sha256")]
    if not all(holdouts):
        problems.append("no holdout evidence")
    elif len(set(holdouts)) > 1:
        problems.append("holdout differs")

    tasks = [value for value in resolve("tasks") if value is not None]
    if any(not is_int(value) or value < 0 for value in tasks):
        problems.append("task count malformed")
    elif len(set(tasks)) > 1:
        problems.append("task count differs")

    judges = [value for value in resolve("judge_models") if value is not None]
    if any(not isinstance(value, list) or not value
           or any(not isinstance(entry, str) or not entry.strip() for entry in value) for value in judges):
        problems.append("judge panel malformed")
    elif len({tuple(sorted(value)) for value in judges}) > 1:
        problems.append("judge panel differs")
    return problems


# --- per-step checks -------------------------------------------------------
# Every check returns {state, reason?, age_hours?, ...detail}. Only exact,
# positively attributed, fresh, non-dry-run evidence reaches "pass".

def check_discovery(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-model-discovery-findings-v1":
        raise InputError("expected nuri-model-discovery-findings JSON")
    age = age_hours(doc.get("generated_at"), as_of)
    if is_stale(age, max_age):
        return stale_block(doc.get("generated_at"), age, max_age)
    providers = doc.get("providers")
    if not isinstance(providers, list) or not providers:
        return {"state": "failed", "reason": "no providers in the snapshot", "age_hours": age}
    rows = [p for p in providers if isinstance(p, Mapping)]
    unnamed = len(providers) - len(rows) + sum(1 for p in rows if not name(p.get("provider")))
    not_listed = sorted(str(p.get("provider")) for p in rows
                        if name(p.get("provider")) and (p.get("status") != "listed" or skipped(p)))
    if unnamed or not_listed:
        return {"state": "review", "age_hours": age, "providers": len(providers),
                "reason": "listing not ok for: %s%s" % (
                    ", ".join(not_listed[:5]) or "none",
                    "; %d row(s) without a provider id" % unnamed if unnamed else "")}
    return {"state": "pass", "age_hours": age, "providers": len(providers),
            "unbound": sum(len(p.get("unbound") or []) for p in rows),
            "dropped": sum(len(p.get("dropped") or []) for p in rows)}


ATTENTION_OUTCOMES = ("needs_review", "unpriced", "unknown_listing")
INVENTORY_OUTCOMES = ("measured", "provisional", "unknown", "verified_fold", "awaiting_measurement")


def check_normalize(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-model-coverage-v1":
        raise InputError("expected nuri-model-coverage-v1 JSON")
    if not isinstance(doc.get("complete"), bool) or not isinstance(doc.get("counts"), Mapping):
        raise InputError("coverage JSON without a boolean complete and a counts object")
    # The producer writes no timestamp. Freshness is the discovery snapshot's,
    # and only while inputs.findings_sha256 names the supplied --discover file.
    discovery, sha = inputs.get("discover"), (doc.get("inputs") or {}).get("findings_sha256")
    if not discovery or not sha or sha != discovery[0]:
        return {"state": "review", "age_hours": None,
                "reason": "not linked to the supplied discovery snapshot (inputs.findings_sha256); freshness unknown"}
    snapshot = discovery[1].get("generated_at") if isinstance(discovery[1], Mapping) else None
    age = age_hours(snapshot, as_of)
    if is_stale(age, max_age):
        stale = stale_block(snapshot, age, max_age)
        stale["reason"] = "discovery snapshot behind the coverage report: " + stale["reason"]
        return stale
    counts = doc["counts"]
    if doc["complete"] is False:
        kinds = sorted({str(p.get("kind")) for p in doc.get("problems") or [] if isinstance(p, Mapping)})
        return {"state": "failed", "age_hours": age, "reason": "completeness check failed: %s" % ", ".join(kinds[:5])}
    offers, endpoints = doc.get("offers"), doc.get("endpoints")
    if not isinstance(offers, list) or not offers or not isinstance(endpoints, list) or not endpoints:
        raise InputError("coverage needs endpoint and offer rows")
    identities = {(name(r.get("endpoint")), name(r.get("upstream_id"))) for r in offers}
    if len(identities) != len(offers) or any(not e or not m for e, m in identities):
        raise InputError("duplicate or unnamed endpoint/model pair")
    totals = {r["endpoint"]: r["offers"] for r in endpoints}
    if (len(totals) != len(endpoints) or not all(is_int(n) and n >= 0 for n in totals.values())
            or Counter(r["endpoint"] for r in offers) != Counter(totals)
            or not all(is_int(n) and n >= 0 for n in counts.values())
            or Counter(r["outcome"] for r in offers) != Counter(counts)):
        raise InputError("coverage counts disagree with individual offers")
    attention = {k: counts[k] for k in ATTENTION_OUTCOMES if counts.get(k)}
    scope = doc.get("scope") if isinstance(doc.get("scope"), Mapping) else {}
    unexpected = [str(e) for e in scope.get("unexpected_endpoints") or []]
    not_listed = sorted(str(e.get("endpoint")) for e in doc.get("endpoints") or []
                        if isinstance(e, Mapping) and e.get("listing") != "listed")
    if attention or unexpected or not_listed:
        return {"state": "review", "age_hours": age, "attention": attention, "unexpected_endpoints": unexpected,
                "not_listed": not_listed[:5],
                "reason": ", ".join(f"{n} {k}" for k, n in attention.items()).replace("needs_review", "need review")
                or "endpoints need a decision"}
    return {"state": "pass", "age_hours": age, "inventory": {k: counts.get(k, 0) for k in INVENTORY_OUTCOMES}}


def check_reconcile(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or not {"bound", "folded", "offered", "left_for_a_person"} <= set(doc):
        raise InputError("expected lifecycle actor JSON summary (bound/folded/offered/left_for_a_person)")
    counts = {k: doc[k] for k in ("bound", "folded", "offered", "left_for_a_person")}
    if not all(is_int(v) and v >= 0 for v in counts.values()):
        raise InputError("lifecycle summary counts must be non-negative integers")
    # Optional activity counters are validated strictly: a present-but-malformed
    # value (a string like "2") is never silently ignored, PR block or not.
    for key in ("retired", "pool_rows_removed"):
        if key in doc and not (is_int(doc[key]) and doc[key] >= 0):
            raise InputError("lifecycle %s must be a non-negative integer" % key)
    age = age_hours(doc.get("generated_at"), as_of)  # the stdout summary carries no time; an old report does
    if doc.get("generated_at") is not None and is_stale(age, max_age):
        return stale_block(doc["generated_at"], age, max_age)
    if counts["left_for_a_person"]:
        return {"state": "review", "age_hours": age, "reason": "%d decision(s) left for a person" % counts["left_for_a_person"]}
    # A lifecycle run that changed the catalog opens one pull request; its blockage
    # must be visible. No activity means no PR is expected.
    pr = doc.get("pull_request")
    pr_detail: Dict[str, Any] = {}
    if pr is None:
        activity = counts["bound"] + counts["folded"] + counts["offered"]
        for key in ("retired", "pool_rows_removed"):
            if is_int(doc.get(key)):
                activity += doc[key]
        if activity:
            return {"state": "review", "age_hours": age, "reason": "lifecycle PR state not supplied; blockage unknown"}
    else:
        blocked, reason, pr_detail = _pr_blockage(pr)
        if blocked:
            return {"state": "review", "age_hours": age, "reason": reason, "pull_request": pr_detail}
    if age is None:
        return {"state": "review", "reason": "undated lifecycle summary, freshness unknown"}
    result = {"state": "pass", "age_hours": age}
    if pr_detail:
        result["pull_request"] = pr_detail
    return result


def check_probe(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    # Bare rows still provide diagnostics, but cannot prove deployment coverage.
    rows = doc.get("bindings") if isinstance(doc, Mapping) and "bindings" in doc else doc
    if not isinstance(rows, list) or not rows:
        raise InputError("expected a list of per-binding probe results")
    if any(not isinstance(r, Mapping) or skipped(r) for r in rows):
        raise InputError("malformed, dry-run or skipped probe row")
    # Selected (requested) binding against the identity that actually served it.
    selected_vs_served = _selected_vs_served(rows)
    ages = [age_hours(r.get("generated_at"), as_of) for r in rows]
    stale_rows = sum(1 for h in ages if is_stale(h, max_age))
    if stale_rows == len(rows):
        return {"state": "stale", "age_hours": None, "reason": "every probe row is undated, stale or in the future",
                "selected_vs_served": selected_vs_served}
    served = [r for r in rows if r.get("result") == "served"]
    unavailable = sum(1 for r in rows if r.get("result") == "unavailable")
    if not served and unavailable == len(rows):
        return {"state": "failed", "age_hours": None, "reason": "every probe row is unavailable",
                "selected_vs_served": selected_vs_served}
    fresh_age = max(h for h in ages if not is_stale(h, max_age))
    # A served row is attributed only when verified_served is the exact requested binding.
    unattributed = sorted(str(r.get("binding")) for r in served
                          if not (isinstance(r.get("verified_served"), str) and r["verified_served"]
                                  and name(r.get("binding")) and r["verified_served"] == r.get("binding")))
    other = sorted(str(r.get("binding")) for r in rows if r.get("result") not in ("served", "unavailable"))
    if unattributed or other:
        return {"state": "review", "age_hours": fresh_age, "reason": "unattributed or non-terminal probe rows",
                "unattributed": unattributed[:5], "other": other[:5], "selected_vs_served": selected_vs_served}
    if unavailable or stale_rows:
        return {"state": "review", "age_hours": fresh_age, "reason": "%d of %d probe rows unavailable, %d stale"
                % (unavailable, len(rows), stale_rows), "selected_vs_served": selected_vs_served}
    if (not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-binding-evidence-v1"
            or doc.get("dry_run") is not False or doc.get("complete") is not True
            or doc.get("problems") or doc.get("coverage_problems")):
        return {"state": "review", "age_hours": fresh_age, "reason": "incomplete probe evidence",
                "selected_vs_served": selected_vs_served}
    discovery, coverage = inputs.get("discover"), inputs.get("normalize")
    if (not discovery or not coverage or doc.get("snapshot", {}).get("findings_sha256") != discovery[0]
            or doc.get("inputs", {}).get("coverage_sha256") != coverage[0]
            or coverage[1].get("inputs", {}).get("findings_sha256") != discovery[0]):
        return {"state": "review", "age_hours": fresh_age, "reason": "probe evidence belongs to another inventory",
                "selected_vs_served": selected_vs_served}
    # Only deployment offers can establish the requested scope. Folded aliases share a binding.
    expected = {f"{offer['provider']}/{offer['binding']}" for offer in coverage[1]["offers"] if offer.get("binding")}
    if len(rows) != len(expected) or {r["binding"] for r in rows} != expected:
        return {"state": "review", "age_hours": fresh_age, "reason": "probe rows do not match deployment bindings",
                "selected_vs_served": selected_vs_served}
    if selected_vs_served["mismatched_total"]:
        # Every row here is a fresh served row, so a mismatch is a row that was not
        # served as selected. It never passes.
        return {"state": "review", "age_hours": fresh_age,
                "reason": "%d probe row(s) were not served as selected" % selected_vs_served["mismatched_total"],
                "selected_vs_served": selected_vs_served}
    return {"state": "pass", "age_hours": fresh_age, "bindings": len(rows), "selected_vs_served": selected_vs_served}


def check_benchmark(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-model-evaluation-v1":
        raise InputError("expected nuri-model-evaluation-v1 JSON")
    if doc.get("dry_run") is not False:
        return {"state": "failed", "reason": "dry run: a mock evaluation cannot prove readiness"}
    age = age_hours(doc.get("created_at"), as_of)
    if is_stale(age, max_age):
        return stale_block(doc.get("created_at"), age, max_age)
    results = doc.get("results")
    if not isinstance(results, list) or not results or not all(isinstance(r, Mapping) for r in results):
        return {"state": "failed", "age_hours": age, "reason": "no evaluation rows: nothing was measured"}
    errors = sum(1 for r in results if r.get("error"))
    if errors:
        return {"state": "failed", "age_hours": age, "reason": "%d of %d evaluation rows errored" % (errors, len(results))}
    judges = doc.get("judge_models")
    if not isinstance(judges, list) or len(judges) != 3 or len({name(j) for j in judges if name(j)}) != 3:
        raise InputError("expected three distinct judge IDs")
    for row in results:
        scores = row.get("judge_scores")
        if (skipped(row) or not name(row.get("model")) or not isinstance(scores, list) or len(scores) != len(judges)
                or not all(type(score) in (float, int) and 0 <= score <= 1 for score in scores)):
            raise InputError("each measured model answer needs a score in [0, 1] from every judge")
    proof = doc.get("promotion_proof") if isinstance(doc.get("promotion_proof"), Mapping) else {}
    if proof.get("promotion_passed") is not True or proof.get("anti_collapse_passed") is not True:
        return {"state": "review", "age_hours": age, "reason": "promotion not proved", "promotion_proof": proof}
    return {"state": "pass", "age_hours": age, "results": len(results)}


def check_simulate(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping):
        raise InputError("expected nuri-baseline-v1 JSON from bench/nuri/baseline.py")
    if doc.get("schema") == "nuri_pref_ab_v1":
        return {"state": "review", "reason": "preference A/B evidence is not a request simulation and carries no timestamp"}
    if doc.get("schema_version") != "nuri-baseline-v1" or not isinstance(doc.get("summary"), Mapping):
        raise InputError("expected nuri-baseline-v1 JSON from bench/nuri/baseline.py")
    if doc.get("target") != "router":
        return {"state": "review", "reason": "simulation did not target the router"}
    age = age_hours(doc.get("created_at"), as_of)
    if is_stale(age, max_age):
        return stale_block(doc.get("created_at"), age, max_age)
    requests, errors = doc["summary"].get("requests"), doc["summary"].get("errors")
    if not is_int(requests) or not is_int(errors) or requests < 0 or errors < 0:
        raise InputError("baseline summary needs non-negative integer requests and errors")
    if requests == 0:
        return {"state": "failed", "age_hours": age, "reason": "simulation made no requests"}
    if errors:
        return {"state": "failed", "age_hours": age, "reason": "%d of %d simulated requests errored" % (errors, requests)}
    results = doc.get("results")
    if (not isinstance(results, list) or len(results) != requests or doc["summary"].get("succeeded") != requests
            or any(not isinstance(r, Mapping) or skipped(r) or r.get("error") is not None
                   or not name(r.get("model")) for r in results)):
        raise InputError("router replay needs one successful model result per request")
    return {"state": "pass", "age_hours": age, "requests": requests}


def check_compare(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or not {"current", "baseline", "candidate"} <= set(doc):
        raise InputError("expected JSON with current, baseline and candidate metrics")
    age = age_hours(doc.get("generated_at"), as_of)
    if doc.get("generated_at") is not None and is_stale(age, max_age):
        return stale_block(doc["generated_at"], age, max_age)
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "bench" / "nuri"))
    try:
        import gates  # noqa: E402  the existing fail-closed gate, not a new scorer
    except ImportError as error:  # pragma: no cover - checkout layout problem
        raise InputError("cannot import bench/nuri/gates: %s" % error) from error
    finally:
        sys.path.pop(0)
    try:  # the gate fails closed on NaN, infinity and missing values
        passed = gates.promotion_gate(doc["candidate"], doc["current"], doc["baseline"], doc.get("max_p95_ms", 50.0))
    except (TypeError, ValueError) as error:
        raise InputError("metrics rejected by the gate: %s" % error) from error
    changes = _compare_changes(doc)
    if not passed:
        return {"state": "review", "age_hours": age,
                "reason": "candidate does not beat current and baseline within the latency budget", "changes": changes}
    problems = _comparability_problems(doc)
    if problems:
        return {"state": "review", "age_hours": age, "reason": "comparison not comparable: %s" % ", ".join(problems),
                "changes": changes, "comparability_problems": problems}
    if age is None:
        return {"state": "review", "reason": "undated comparison, freshness unknown", "changes": changes}
    return {"state": "pass", "age_hours": age, "changes": changes}


def check_publish(doc: Any, as_of: datetime, max_age: float, inputs: Inputs) -> Dict[str, Any]:
    if not isinstance(doc, Mapping):
        raise InputError("expected a release record object")
    version = name(doc.get("version")) or name(doc.get("tag"))
    if doc.get("dry_run") is not False or not version:
        return {"state": "failed", "reason": "no released version: dry runs and plans are not a release"}
    stamp = doc.get("released_at") or doc.get("date")
    if stamp is None:
        return {"state": "review", "age_hours": None, "reason": "undated release record: freshness unknown"}
    if name(doc.get("status")).lower() != "released":
        raise InputError("expected an explicit released status")
    age = age_hours(stamp, as_of)
    if is_stale(age, max_age):
        return stale_block(stamp, age, max_age)
    return {"state": "pass", "age_hours": age, "version": version}


CHECKS = {
    "discover": check_discovery, "normalize": check_normalize, "reconcile": check_reconcile,
    "probe": check_probe, "benchmark": check_benchmark, "simulate": check_simulate,
    "compare": check_compare, "publish": check_publish,
}


# --- composition ----------------------------------------------------------

def read(path: Optional[Path]) -> Tuple[Optional[str], Any, Optional[str]]:
    """Return (sha256, document, error): (None, None, None) when no file was supplied or it is absent."""
    if path is None or not path.is_file():
        return None, None, None
    data = path.read_bytes()
    sha = hashlib.sha256(data).hexdigest()
    try:
        return sha, json.loads(data), None
    except ValueError as error:
        return sha, None, "invalid JSON: %s" % error


def evaluate(steps: Mapping[str, Any], paths: Mapping[str, Path], as_of: datetime, max_age: float) -> Dict[str, Any]:
    loaded = {step: read(paths.get(step)) for step in STEPS}
    inputs = {step: (sha, doc) for step, (sha, doc, _) in loaded.items() if sha and doc is not None}
    rows: List[Dict[str, Any]] = []
    for step in STEPS:
        path = paths.get(step)
        sha, doc, error = loaded[step]
        row: Dict[str, Any] = {"step": step, "state": "missing", "input": str(path) if path else None,
                               "sha256": sha, "age_hours": None, "reason": None, "detail": {}}
        result: Optional[Dict[str, Any]] = None
        if path is not None and sha is None:
            row["reason"] = "file not found"
        elif error:
            result = {"state": "failed", "reason": error}
        elif isinstance(doc, Mapping) and skipped(doc):
            result = {"state": "failed", "reason": "dry run or skipped step"}
        elif sha is not None:
            try:
                result = steps[step](doc, as_of, max_age, inputs)
            except InputError as err:
                result = {"state": "failed", "reason": str(err)}
            except (ValueError, AttributeError, TypeError, KeyError) as err:
                result = {"state": "failed", "reason": "unreadable evidence: %s" % err}
        if result is not None:
            row["age_hours"] = result.get("age_hours")
            row["state"] = result["state"]
            row["reason"] = result.get("reason")
            row["detail"] = {k: v for k, v in result.items() if k not in ("state", "reason", "age_hours")}
        row["next_action"] = NEXT_ACTION[row["state"]]
        rows.append(row)
    present = [r for r in rows if r["state"] != "missing"]
    overall = "missing" if not present else ("pass" if all(r["state"] == "pass" for r in rows) else
                                              "review" if all(r["state"] in ("pass", "review") for r in rows) else "failed")
    return {
        "schema_version": SCHEMA,
        "as_of": as_of.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "max_age_hours": max_age,
        "overall": overall,
        "verified_served": None,
        "release_ready": False,
        "counts": {state: sum(1 for r in rows if r["state"] == state) for state in STATES},
        "steps": rows,
    }


def _fmt(value: Any) -> str:
    return ("%g" % value) if isinstance(value, (int, float)) and not isinstance(value, bool) else str(value)


def step_findings(row: Mapping[str, Any]) -> str:
    """One line of findings for a step, in the operator's language."""
    detail = row.get("detail") or {}
    step = row["step"]
    if step == "probe":
        mismatched = (detail.get("selected_vs_served") or {}).get("mismatched") or []
        suffix = ""
        if mismatched:
            shown = "; ".join("%s: selected %s, served %s" % (
                m.get("binding"), m.get("selected"), m.get("served") or "nothing") for m in mismatched[:2])
            suffix = (" (%s)" % shown) if row["reason"] else shown
        if row["reason"]:
            return row["reason"] + suffix
        if row["state"] == "pass":
            matched = (detail.get("selected_vs_served") or {}).get("matched", 0)
            return "%d bindings selected and served as selected" % matched
        return suffix
    if row["reason"]:
        return row["reason"]
    if step == "discover" and row["state"] == "pass":
        return "{providers} providers listed, {unbound} unbound, {dropped} dropped".format(**detail)
    if step == "reconcile" and row["state"] == "pass":
        pr = detail.get("pull_request") or {}
        if pr:
            return "lifecycle PR #%s %s, not blocked" % (pr.get("number"), pr.get("state"))
        return "no lifecycle activity, no pull request expected"
    if step == "compare" and row["state"] == "pass":
        changes = detail.get("changes") or {}
        score = changes.get("quality_cost_score") or {}
        if "vs_baseline" in score:
            parts = ["candidate %s vs baseline %s" % (_fmt(score.get("candidate")), _fmt(score.get("baseline")))]
            parts.append("%+g vs baseline" % score["vs_baseline"])
            if "vs_current" in score:
                parts.append("%+g vs current" % score["vs_current"])
            return ", ".join(parts)
    return ""


def render_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        "# Model refresh checklist",
        "",
        "As of %s. Overall: **%s**. Offline and read-only: nothing here proves live readiness, "
        "verified service or a release." % (report["as_of"], report["overall"].upper()),
        "",
        "| Step | State | Age (h) | Findings | Next action |",
        "| --- | --- | ---: | --- | --- |",
    ]
    for row in report["steps"]:
        age = "%.1f" % row["age_hours"] if row["age_hours"] is not None else ""
        lines.append("| %s | %s | %s | %s | %s |" % (
            row["step"], row["state"], age, step_findings(row),
            row["next_action"] if row["state"] != "pass" else ""))
    counts = report["counts"]
    lines += ["", "pass %d, review %d, failed %d, missing %d, stale %d."
              % tuple(counts[s] for s in STATES), ""]
    return "\n".join(lines)


def run(args: argparse.Namespace) -> int:
    as_of = args.as_of or datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    parsed = parse_time(as_of)
    if parsed is None:
        raise InputError("--as-of must be an ISO-8601 timestamp")
    if not isinstance(args.max_age_hours, float) or not math.isfinite(args.max_age_hours) or args.max_age_hours <= 0:
        raise InputError("--max-age-hours must be a finite positive number")
    paths = {step: (Path(getattr(args, step)).resolve() if getattr(args, step) else None) for step in STEPS}
    outputs = [Path(p).resolve() for p in (args.json_out, args.markdown_out) if p]
    protected = {p for p in paths.values() if p is not None}
    # Resolve symlinks above and check existing files for hard links before either write.
    for output in outputs:
        if output in protected or (output.exists() and any(p.exists() and output.samefile(p) for p in protected)):
            raise InputError("use distinct report paths separate from all inputs")
        protected.add(output)
    report = evaluate(CHECKS, paths, parsed, args.max_age_hours)
    if args.markdown_out:
        Path(args.markdown_out).write_text(render_markdown(report) + "\n", encoding="utf-8")
    Path(args.json_out).write_text(json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n", encoding="utf-8")
    if not args.markdown_out:
        sys.stdout.write(render_markdown(report))
    return 0 if report["overall"] == "pass" else 3


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--as-of", help="explicit ISO-8601 time to judge staleness against (default: now)")
    parser.add_argument("--max-age-hours", type=float, default=DEFAULT_MAX_AGE_HOURS,
                        help="evidence older than this is stale (default: %(default)s)")
    parser.add_argument("--json-out", required=True)
    parser.add_argument("--markdown-out", help="write the summary here (default: stdout)")
    for step in STEPS:
        parser.add_argument("--%s" % step, help="evidence file for the %s step" % step)
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return run(args)
    except (InputError, OSError) as error:
        print("nuri-refresh-checklist:", error, file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
