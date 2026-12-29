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
  reconcile   JSON stdout of ``scripts/nuri_model_lifecycle.py`` (or ``--report``)
  probe       per-binding probe results (#382; no producer yet)
  benchmark   JSON from ``bench/nuri/eval_model.py --output``
  simulate    ``baseline.py`` output or ``pref_ab.py --write-evidence`` JSON
  compare     any JSON holding ``current``, ``baseline`` and ``candidate`` metrics
              (input shape of ``bench/nuri/gates.promotion_gate``)
  publish     release record; must say ``dry_run: false`` and name a released
              version to count as pass

Exit codes: 0 every present step passed, 3 at least one step needs attention,
2 input error. A dry run, skipped step or stale report can never be PASS.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Dict, List, Mapping, Optional, Sequence

SCHEMA = "nuri-refresh-checklist-v1"
STEPS = ("discover", "normalize", "reconcile", "probe", "benchmark", "simulate", "compare", "publish")
STATES = ("pass", "review", "failed", "missing", "stale")
DEFAULT_MAX_AGE_HOURS = 24.0

NEXT_ACTION = {
    "missing": "Run the producing command listed in the docs and pass its output file.",
    "failed": "Fix the failing rows, rerun the producer, then rerun this checklist.",
    "review": "A person decides from the evidence; the checklist does not act.",
    "stale": "Regenerate the evidence and rerun; do not trust an old report for readiness.",
    "pass": "No action for this step.",
}


class InputError(Exception):
    """A file exists but cannot be read as the evidence its step needs."""


def parse_time(value: Any) -> Optional[datetime]:
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    return parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)


def age_hours(stamp: Optional[datetime], as_of: datetime) -> Optional[float]:
    if stamp is None:
        return None
    return round((as_of - stamp).total_seconds() / 3600.0, 3)


def stale_if_older(stamp: Any, as_of: datetime, max_age: float) -> Optional[Dict[str, Any]]:
    """Return the age block, or a stale result when the stamp is absent or too old."""
    parsed = parse_time(stamp)
    hours = age_hours(parsed, as_of)
    if hours is None or hours < 0 or hours > max_age:
        return {"state": "stale", "reason": "timestamp %r is missing, malformed, in the future or older than %gh"
                % (stamp, max_age), "age_hours": hours}
    return None


# --- per-step checks -------------------------------------------------------

def check_discovery(doc: Any, as_of: datetime, max_age: float) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or not str(doc.get("schema_version", "")).startswith("nuri-model-discovery-findings"):
        raise InputError("expected nuri-model-discovery-findings JSON")
    stale = stale_if_older(doc.get("generated_at"), as_of, max_age)
    if stale:
        return stale
    providers = doc.get("providers")
    if not isinstance(providers, list) or not providers:
        return {"state": "failed", "reason": "no providers in the snapshot"}
    bad = sorted(str(p.get("provider")) for p in providers if isinstance(p, Mapping) and p.get("status") != "listed")
    if bad:
        return {"state": "review", "reason": "listing not ok for: %s" % ", ".join(bad[:5]), "providers": len(providers)}
    return {"state": "pass", "providers": len(providers)}


def check_normalize(doc: Any) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-model-coverage-v1":
        raise InputError("expected nuri-model-coverage-v1 JSON")
    if doc.get("complete") is False:
        return {"state": "failed", "reason": "completeness check failed", "problems": doc.get("problems", [])[:5]}
    counts = doc.get("counts") or {}
    attention = {k: counts[k] for k in ("needs_review", "unpriced", "unknown_listing") if counts.get(k)}
    if attention:
        return {"state": "review", "reason": "offers need a decision: %s" % json.dumps(attention, sort_keys=True)}
    return {"state": "pass"}


def check_reconcile(doc: Any) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or not {"bound", "folded", "offered"} <= set(doc):
        raise InputError("expected lifecycle actor JSON summary (bound/folded/offered)")
    left = doc.get("left_for_a_person", 0)
    if left:
        return {"state": "review", "reason": "%d decision(s) left for a person" % left}
    return {"state": "pass", "bound": doc.get("bound"), "folded": doc.get("folded"), "offered": doc.get("offered")}


def check_probe(doc: Any, as_of: datetime, max_age: float) -> Dict[str, Any]:
    # ponytail: no probe producer exists yet (#382); accept a bare list of
    # {binding, generated_at, verified_served, result} rows. Tighten when it lands.
    rows = doc.get("bindings") if isinstance(doc, Mapping) else doc
    if not isinstance(rows, list) or not rows:
        raise InputError("expected a list of per-binding probe results")
    stale = [r for r in rows if stale_if_older(r.get("generated_at"), as_of, max_age)]
    if stale and len(stale) == len(rows):
        return {"state": "stale", "reason": "every probe row is older than %gh" % max_age}
    failed = sorted(str(r.get("binding")) for r in rows if r.get("result") not in ("served", "unavailable"))
    unknown = sorted(str(r.get("binding")) for r in rows if r.get("verified_served") is None and r.get("result") == "served")
    if failed or unknown:
        return {"state": "review", "reason": "unattributed or non-terminal probe rows",
                "failed": failed[:5], "unattributed": unknown[:5]}
    if stale:
        return {"state": "review", "reason": "%d of %d probe rows are stale" % (len(stale), len(rows))}
    return {"state": "pass", "bindings": len(rows)}


def check_benchmark(doc: Any, as_of: datetime, max_age: float) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or doc.get("schema_version") != "nuri-model-evaluation-v1":
        raise InputError("expected nuri-model-evaluation-v1 JSON")
    if doc.get("dry_run") is not False:
        return {"state": "failed", "reason": "dry run: a mock evaluation cannot prove readiness"}
    stale = stale_if_older(doc.get("created_at"), as_of, max_age)
    if stale:
        return stale
    results = doc.get("results") or []
    errors = sum(1 for r in results if isinstance(r, Mapping) and r.get("error"))
    if errors:
        return {"state": "failed", "reason": "%d of %d evaluation rows errored" % (errors, len(results))}
    proof = doc.get("promotion_proof")
    if not isinstance(proof, Mapping) or proof.get("proved") is not True:
        return {"state": "review", "reason": "promotion not proved", "promotion_proof": proof}
    return {"state": "pass", "results": len(results)}


def check_simulate(doc: Any) -> Dict[str, Any]:
    if not isinstance(doc, Mapping):
        raise InputError("expected simulation JSON (baseline.py output or pref_ab evidence)")
    if doc.get("schema") == "nuri_pref_ab_v1" or doc.get("schema_version") == "nuri_pref_ab_v1":
        return {"state": "pass", "note": "preference A/B evidence; read bench/nuri/evidence/pref_table.md"}
    summary = doc.get("summary") if isinstance(doc.get("summary"), Mapping) else doc
    requests, errors = summary.get("requests"), summary.get("errors")
    if not isinstance(requests, int) or not isinstance(errors, int):
        raise InputError("expected baseline summary with integer requests and errors")
    if requests == 0:
        return {"state": "failed", "reason": "simulation made no requests"}
    if errors:
        return {"state": "failed", "reason": "%d of %d simulated requests errored" % (errors, requests)}
    return {"state": "pass", "requests": requests}


def check_compare(doc: Any) -> Dict[str, Any]:
    if not isinstance(doc, Mapping) or not {"current", "baseline", "candidate"} <= set(doc):
        raise InputError("expected JSON with current, baseline and candidate metrics")
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "bench" / "nuri"))
    try:
        import gates  # noqa: E402  the existing fail-closed gate, not a new scorer
    except ImportError as error:  # pragma: no cover - checkout layout problem
        raise InputError("cannot import bench/nuri/gates: %s" % error) from error
    passed = gates.promotion_gate(doc["candidate"], doc["current"], doc["baseline"], doc.get("max_p95_ms", 50.0))
    return {"state": "pass" if passed else "review",
            "reason": None if passed else "candidate does not beat current and baseline within the latency budget"}


def check_publish(doc: Any, as_of: datetime, max_age: float) -> Dict[str, Any]:
    if not isinstance(doc, Mapping):
        raise InputError("expected a release record object")
    if doc.get("dry_run") is not False or not doc.get("version"):
        return {"state": "failed", "reason": "no released version: dry runs and plans are not a release"}
    stale = stale_if_older(doc.get("released_at"), as_of, max_age)
    if stale:
        return stale
    return {"state": "pass", "version": doc.get("version")}


# --- composition ----------------------------------------------------------

def evaluate(steps: Mapping[str, Any], paths: Mapping[str, Path], as_of: datetime, max_age: float) -> Dict[str, Any]:
    rows: List[Dict[str, Any]] = []
    for step in STEPS:
        path = paths.get(step)
        row: Dict[str, Any] = {"step": step, "state": "missing", "input": str(path) if path else None,
                               "sha256": None, "age_hours": None, "reason": None, "detail": {}}
        if path is not None:
            data = path.read_bytes()
            row["sha256"] = hashlib.sha256(data).hexdigest()
            try:
                doc = json.loads(data)
                result = steps[step](doc, as_of, max_age) if step in TIMED else steps[step](doc)
            except InputError as error:
                result = {"state": "failed", "reason": str(error)}
            except (ValueError, AttributeError, TypeError) as error:
                result = {"state": "failed", "reason": "unreadable evidence: %s" % error}
            if "age_hours" in result:
                row["age_hours"], result = result["age_hours"], {k: v for k, v in result.items() if k != "age_hours"}
            row["state"] = result["state"]
            row["reason"] = result.get("reason")
            row["detail"] = {k: v for k, v in result.items() if k not in ("state", "reason")}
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


TIMED = {"discover", "probe", "benchmark", "publish"}


def render_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        "# Model refresh checklist",
        "",
        "As of %s. Overall: **%s**. Offline and read-only: nothing here proves live readiness, "
        "verified service or a release." % (report["as_of"], report["overall"].upper()),
        "",
        "| Step | State | Age (h) | Reason | Next action |",
        "| --- | --- | ---: | --- | --- |",
    ]
    for row in report["steps"]:
        age = "%.1f" % row["age_hours"] if row["age_hours"] is not None else ""
        lines.append("| %s | %s | %s | %s | %s |" % (
            row["step"], row["state"], age, row["reason"] or "", row["next_action"] if row["state"] != "pass" else ""))
    counts = report["counts"]
    lines += ["", "pass %d, review %d, failed %d, missing %d, stale %d."
              % tuple(counts[s] for s in STATES), ""]
    return "\n".join(lines)


def run(args: argparse.Namespace) -> int:
    as_of = args.as_of or datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    parsed = parse_time(as_of)
    if parsed is None:
        raise InputError("--as-of must be an ISO-8601 timestamp")
    paths = {step: (Path(getattr(args, step)).resolve() if getattr(args, step) else None) for step in STEPS}
    outputs = [Path(p).resolve() for p in (args.json_out, args.markdown_out) if p]
    if len(set(outputs)) != len(outputs) or set(outputs) & set(p for p in paths.values() if p):
        raise InputError("use distinct output paths separate from every input")
    report = evaluate(CHECKS, paths, parsed, args.max_age_hours)
    if args.markdown_out:
        Path(args.markdown_out).write_text(render_markdown(report) + "\n", encoding="utf-8")
    Path(args.json_out).write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if not args.markdown_out:
        sys.stdout.write(render_markdown(report))
    return 0 if report["overall"] == "pass" else 3


CHECKS = {
    "discover": check_discovery, "normalize": check_normalize, "reconcile": check_reconcile,
    "probe": check_probe, "benchmark": check_benchmark, "simulate": check_simulate,
    "compare": check_compare, "publish": check_publish,
}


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
