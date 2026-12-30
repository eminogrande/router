#!/usr/bin/env python3
"""Offline attribution of Auto worker tasks to router-reported serving routes (#405).

Standard library only. Reads one operator capture JSON and writes a report.
It never calls the network, runs inference, changes scores or routing.

Input schema (``nuri_auto_capture_v1``), synthetic example in
``auto_worker_capture_example.json``. Every label is a short printable scalar
(no whitespace, no nested values); the tool rejects anything else. A label
starts and ends with a letter or digit and may contain only letters, digits and
``. _ / : + @ -`` in between, so no markdown or HTML can enter the report.

- ``tasks[]``: one row per PR revision, oldest first. ``task_id`` (opaque local
  ID), ``requested`` (the alias the worker asked for, usually ``auto``),
  ``submission_revision``, ``checks`` (``{revision, suite, kind: test|
  ci_infrastructure|tool_failure|quota, result: pass|fail}``), ``fixes``
  (``{revision, by: fresh_worker|reviewer}``), ``elapsed_ms``, ``cost_usd``
  (null when unknown). Repeated rows for one ``(task_id, revision)`` must be
  identical (replay counts them once); a ``task_id`` may repeat only with the
  same ``requested`` and ``primary_*``. The row order is the submission order
  and the only order the report uses: revisions are opaque labels, so ``r10``
  comes after ``r2`` and a lexical sort would move it. The first row is the
  original revision, the last is the final one. One fix is counted once per
  distinct ``(revision, by)``, so a cumulative capture that repeats a later fix
  in an earlier row does not inflate ``fix_rounds``. Only a check with kind
  ``ci_infrastructure``, ``tool_failure`` or ``quota`` **and** ``result: fail``
  counts as an infra/tool/quota failure; a pass with one of those kinds is not
  a failure.
- ``primary_provider``/``primary_model`` (optional): the planned route from
  trusted correlated metadata. ``x-router-decision`` is a decision *reason*
  (``session_pin``, ``fallback``...), never a model, so without this field the
  initial selection is unknown.
- ``turns[]``: ``task_id``, ``submission_revision`` (a known task revision),
  ``turn`` (int, ``0..n-1`` per revision with no gap), the HTTP ``status``
  (integer; required for any serving credit), and the router response
  headers captured for that turn:
  ``decision`` (``x-router-decision``), ``model`` (``x-router-model``),
  ``provider`` (``x-router-provider``), ``switch_reason``
  (``x-router-switch-reason``), ``fallback_from`` (``x-router-fallback-from``,
  which may name a provider, so it is only a fallback signal), plus integer
  ``input_tokens``/``output_tokens``.

Rules that come from the router's own contract (docs/ENDPOINTS.md):

- ``x-router-model``/``x-router-provider`` are what the router says it
  dispatched. They are not provider attestation.
- A turn counts as served only when the HTTP status is an explicit 2xx and
  both headers are present. An absent status is ``unknown``, a non-2xx status
  is ``failed``. The model must not be the requested alias and must not be a
  routing model of the router's own catalog
  (``internal/router/routing_model.go``: ``weave-auto``, ``weave-auto-beta``,
  ``weave-auto-efficient``, the HMM/Qwen/decision classifiers) or a legacy
  alias (``auto``, ``router``, ``nuri-auto``); qualified
  (``402-router/weave-auto``) and case-folded forms count as the same alias.
  A routing model is a routing choice, never the identity that served a turn.
- Any failed or unknown turn, a revision without turns, or a gap in a
  revision's turn indices makes the whole task ``unknown``; it earns no
  single-model credit.
- ``switch_reason=fallback`` or any ``fallback_from`` value marks a fallback.
- Nothing here ranks models. Mixed-model tasks are reported apart from
  single-model ones and never compared per model.
- ``single_model`` means exactly one reported serving identity across the
  captured turns. It is never proof that the primary route was selected, and
  never proof that no fallback occurred: a rescue on the first turn may carry
  no ``x-router-switch-reason`` / ``x-router-fallback-from`` markers, so it is
  indistinguishable from an un-rescued primary turn. A rescue is never inferred
  from a model or provider name mismatching (or matching) the planned primary;
  only an explicit fallback marker on a turn moves attribution off
  ``single_model``. The planned primary remains unknown without trusted
  correlation.

Outcome rules (``_outcome``):

- The final revision needs an independent test pass. A local pass is never
  independent evidence.
- A failed independent check at the final revision is ``incorrect``, even when
  a CI/tool/quota failure is recorded as well: the result is wrong, the
  infrastructure noise does not hide it.
- A correction needs a fix **after** the last failed revision in submission
  order. A fix before the failure (or at the failing revision) corrects
  nothing, so the task stays ``incorrect``.
- A CI/tool/quota failure is ``ci_or_tool_failure``. Every validated check and
  fix stays in the report, so the infrastructure fact remains visible next to
  the verdict.

Run: python3 bench/nuri/auto_worker_report.py --capture <file> [--json]
"""

from __future__ import annotations

import argparse
import json
import math
import re
import sys
from collections import Counter
from pathlib import Path
from typing import Any, Mapping, Sequence

SCHEMA = "nuri_auto_capture_v1"
REPORT_SCHEMA = "nuri_auto_worker_report_v3"
CHECK_KINDS = ("test", "ci_infrastructure", "tool_failure", "quota")
FAILURE_KINDS = frozenset(CHECK_KINDS[1:])
FIX_BY = ("fresh_worker", "reviewer")
MAX_ITEMS = 100_000
MAX_LABEL = 128
LABEL_RE = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9._/:+@-]*[A-Za-z0-9])?")
EVIDENCE = "router_reported_dispatch"
TURN_FIELDS = ("decision", "model", "provider", "switch_reason", "fallback_from", "status",
               "input_tokens", "output_tokens")

# The router's own routing models (internal/router/routing_model.go). Every one of them
# is a routing choice, never the identity that served a turn, so none of them may earn
# serving credit or be reported as the planned primary route. The names are read from
# the Go source so a new routing model is rejected without a second edit here.
ROUTING_MODEL_SOURCE = Path(__file__).resolve().parents[2] / "internal/router/routing_model.go"
ROUTING_MODEL_RE = re.compile(r'^\s*Model\w+\s+RoutingModel\s*=\s*"([^"]+)"', re.MULTILINE)
# Fallback for a checkout without the Go source; the test pins both lists together.
FALLBACK_ROUTING_MODELS = (
    "weave-auto", "weave-auto-efficient", "weave-auto-beta",
    "weave-hmm-20261019-0001v1", "weave-hmm-beta",
    "weave-qwen-20261008-0001v2", "weave-decision-model-20261019-0001v1",
)
# Names the router no longer lists but that still name a routing choice.
LEGACY_AUTO_ALIASES = ("auto", "router", "nuri-auto")


def routing_model_names() -> frozenset[str]:
    """The router's routing-model names, read from internal/router/routing_model.go."""
    try:
        source = ROUTING_MODEL_SOURCE.read_text(encoding="utf-8")
    except OSError:
        return frozenset(FALLBACK_ROUTING_MODELS)
    return frozenset(ROUTING_MODEL_RE.findall(source))


AUTO_ALIASES = frozenset(name.lower() for name in routing_model_names()) | frozenset(LEGACY_AUTO_ALIASES)


class InvalidCapture(ValueError):
    pass


def _label(value: Any) -> bool:
    return isinstance(value, str) and len(value) <= MAX_LABEL and LABEL_RE.fullmatch(value) is not None


def _number(value: Any, label: str, where: str, integer: bool = False) -> int | float | None:
    if value is None:
        return None
    ok = isinstance(value, int) if integer else isinstance(value, (int, float)) and math.isfinite(value)
    if isinstance(value, bool) or not ok or value < 0:
        raise InvalidCapture(f"{where}: {label} must be null or a finite number >= 0" + (", integer" if integer else ""))
    return value


def _check_row(row: Any, where: str, by: str) -> dict[str, Any]:
    if not isinstance(row, dict) or not _label(row.get("revision")):
        raise InvalidCapture(f"{where}: every {by} row needs a revision label")
    enum, field = (CHECK_KINDS, "kind") if by == "check" else (FIX_BY, "by")
    value = row.get(field)
    if value not in enum:
        raise InvalidCapture(f"{where}: {field} must be one of {', '.join(enum)}")
    if by == "check" and (not _label(row.get("suite")) or row.get("result") not in ("pass", "fail")):
        raise InvalidCapture(f"{where}: check needs a suite label and result pass|fail")
    return {"revision": row["revision"], field: value, **({"suite": row["suite"], "result": row["result"]} if by == "check" else {})}


def _task_row(task: Any, where: str) -> dict[str, Any]:
    if not isinstance(task, dict) or not all(_label(task.get(k)) for k in ("task_id", "requested", "submission_revision")):
        raise InvalidCapture(f"{where}: task_id, requested and submission_revision labels are required")
    row: dict[str, Any] = {k: task[k] for k in ("task_id", "requested", "submission_revision")}
    for key in ("primary_provider", "primary_model"):
        if task.get(key) is not None and not _label(task[key]):
            raise InvalidCapture(f"{where}: {key} must be a label or null")
        row[key] = task.get(key)
    for key in ("elapsed_ms", "cost_usd"):
        row[key] = _number(task.get(key), key, where)
    for key, by in (("checks", "check"), ("fixes", "fix")):
        rows = task.get(key)
        if rows is None:
            rows = []
        if not isinstance(rows, list):
            raise InvalidCapture(f"{where}: {key} must be a list")
        row[key] = [_check_row(r, f"{where}.{key}[{i}]", by) for i, r in enumerate(rows)]
    return row


def _turn_row(turn: Any, where: str) -> dict[str, Any]:
    if not isinstance(turn, dict) or not _label(turn.get("task_id")) or not _label(turn.get("submission_revision")):
        raise InvalidCapture(f"{where}: task_id and submission_revision labels are required")
    if isinstance(turn.get("turn"), bool) or not isinstance(turn.get("turn"), int) or turn["turn"] < 0:
        raise InvalidCapture(f"{where}: turn must be an integer >= 0")
    row = {k: turn.get(k) for k in ("task_id", "submission_revision", "turn")}
    status = turn.get("status")
    if status is not None and (isinstance(status, bool) or not isinstance(status, int) or not 100 <= status <= 599):
        raise InvalidCapture(f"{where}: status must be null or an integer HTTP status")
    row["status"] = status
    for key in ("input_tokens", "output_tokens"):
        row[key] = _number(turn.get(key), key, where, integer=True)
    for key in ("decision", "model", "provider", "switch_reason", "fallback_from"):
        value = turn.get(key)
        if value is not None and not _label(value):
            raise InvalidCapture(f"{where}: {key} must be a label or null")
        row[key] = value
    return row


def load_capture(path: Path) -> dict[str, list[dict[str, Any]]]:
    """Parse and validate the capture. Returns {"tasks": [...], "turns": [...]}."""
    data = json.loads(path.read_text(encoding="utf-8"))
    try:
        return load_capture_from(data)
    except InvalidCapture as exc:
        raise InvalidCapture(f"{path.name}: {exc}") from exc


def load_capture_from(data: Any) -> dict[str, list[dict[str, Any]]]:
    """Validate an already parsed capture object, deduplicating replayed rows."""
    if not isinstance(data, dict) or data.get("schema") != SCHEMA:
        raise InvalidCapture(f"capture schema must be {SCHEMA!r}")
    tasks, turns = data.get("tasks"), data.get("turns")
    if not isinstance(tasks, list) or not isinstance(turns, list):
        raise InvalidCapture("tasks and turns must be lists")
    if len(tasks) > MAX_ITEMS or len(turns) > MAX_ITEMS:
        raise InvalidCapture(f"more than {MAX_ITEMS} tasks or turns")
    errors: list[str] = []
    history: dict[tuple[str, str], dict[str, Any]] = {}
    static: dict[str, dict[str, Any]] = {}
    revisions: dict[str, list[str]] = {}
    for i, task in enumerate(tasks):
        where = f"tasks[{i}]"
        try:
            row = _task_row(task, where)
        except InvalidCapture as exc:
            errors.append(str(exc))
            continue
        tid, rev = row["task_id"], row["submission_revision"]
        identity = {k: row[k] for k in ("requested", "primary_provider", "primary_model")}
        if static.setdefault(tid, identity) != identity:
            errors.append(f"{where}: task {tid} repeated with a conflicting requested or primary route")
            continue
        if history.setdefault((tid, rev), row) != row:
            errors.append(f"{where}: conflicting history for task {tid} revision {rev}")
            continue
        if rev not in revisions.setdefault(tid, []):
            revisions[tid].append(rev)
    known_turns: dict[tuple[str, str, int], dict[str, Any]] = {}
    for i, turn in enumerate(turns):
        where = f"turns[{i}]"
        try:
            row = _turn_row(turn, where)
        except InvalidCapture as exc:
            errors.append(str(exc))
            continue
        tid, rev = row["task_id"], row["submission_revision"]
        if tid not in revisions or rev not in revisions[tid]:
            errors.append(f"{where}: turn references an unknown task or revision")
            continue
        if known_turns.setdefault((tid, rev, row["turn"]), row) != row:
            errors.append(f"{where}: conflicting turn {tid} {rev} #{row['turn']}")
    for (tid, rev), row in history.items():
        for kind in ("checks", "fixes"):
            if any(r["revision"] not in revisions[tid] for r in row[kind]):
                errors.append(f"task {tid} revision {rev}: {kind} reference an unknown revision")
    if errors:
        raise InvalidCapture("; ".join(errors[:20]) + (f" (+{len(errors) - 20} more)" if len(errors) > 20 else ""))
    return {"tasks": list(history.values()), "turns": list(known_turns.values())}


def _alias(model: Any, requested: str) -> bool:
    """A routing alias is never a served model: routing models, legacy aliases, the request."""
    if not _label(model):
        return True
    name = model.rsplit("/", 1)[-1].lower()
    return name in AUTO_ALIASES or model.lower() == requested.lower()


def classify_turn(turn: Mapping[str, Any], requested: str) -> dict[str, Any]:
    """Attribution facts for one turn. Only x-router-model/provider on an explicit 2xx turn counts."""
    status = turn.get("status")
    if status is None:
        return {"served": None, "state": "unknown"}  # absent status is not evidence of success
    if not 200 <= status < 300:
        return {"served": None, "state": "failed"}
    model, provider = turn.get("model"), turn.get("provider")
    if _alias(model, requested) or not _label(provider):
        return {"served": None, "state": "unknown"}
    fallback = turn.get("switch_reason") == "fallback" or _label(turn.get("fallback_from"))
    return {"served": {"model": model, "provider": provider}, "state": "fallback" if fallback else "served"}


def _outcome(checks: Sequence[Mapping[str, Any]], fixes: Sequence[Mapping[str, Any]],
             final_revision: str, order: Mapping[str, int]) -> str:
    """Credit needs an independent test pass at the final revision and a fix after the last failure.

    ``order`` maps a revision to its position in the task's submission order. It is never
    a lexical sort: revisions are opaque labels, so ``r10`` comes after ``r2``.
    """
    independent = [c for c in checks if c["kind"] == "test" and c["suite"] != "local"]
    final = [c for c in independent if c["revision"] == final_revision]
    failed = sorted({c["revision"] for c in independent if c["result"] == "fail"},
                    key=lambda rev: order.get(rev, 0))
    last_failed = failed[-1] if failed else None
    # A fix only counts when it lands after the failure it addresses.
    qualifying = [f for f in fixes if last_failed is None
                  or order.get(f["revision"], -1) > order.get(last_failed, -1)]
    if any(c["result"] == "fail" for c in final):
        return "incorrect"  # the final independent test failed, whatever else was recorded
    if last_failed is not None and not qualifying:
        return "incorrect"  # a failed independent check with no fix after it
    if any(c["kind"] in FAILURE_KINDS and c["result"] == "fail" for c in checks):
        return "ci_or_tool_failure"  # the infrastructure failed, the result is unknown
    if not final:
        return "unknown"  # missing final independent test
    if qualifying and any(f["by"] == "reviewer" for f in qualifying):
        return "corrected_by_reviewer"
    if qualifying:
        return "corrected_by_fresh_worker"
    return "passed_uncorrected"


def _sum(values: Sequence[Any]) -> int | float | None:
    return sum(values) if values and all(v is not None for v in values) else None


def attribute_task(rows: Sequence[Mapping[str, Any]], turns: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    first = rows[0]
    requested = first["requested"]
    order = {r["submission_revision"]: i for i, r in enumerate(rows)}
    ordered = sorted(turns, key=lambda t: (order[t["submission_revision"]], t["turn"]))
    facts = {(t["submission_revision"], t["turn"]): classify_turn(t, requested) for t in ordered}
    served = sorted({(f["served"]["provider"], f["served"]["model"]) for f in facts.values() if f["served"]})
    indices: dict[str, list[int]] = {rev: [] for rev in order}
    for t in ordered:
        indices[t["submission_revision"]].append(t["turn"])
    # Any failed or unverified turn, a revision without turns or a gap in a revision's turn indices
    # hides who wrote the task: the attribution is unknown, never a single-model credit.
    reason = next((r for r in (
        "revision_without_turns" if any(not v for v in indices.values()) else None,
        "turn_index_gap" if any(v != list(range(len(v))) for v in indices.values()) else None,
        next((f"{f['state']}_turn" for f in facts.values() if f["state"] in ("failed", "unknown")), None),
    ) if r), None)
    if reason:
        attribution = "unknown"
    elif "fallback" in {f["state"] for f in facts.values()}:
        attribution = "fallback"
    else:
        attribution = "switched_models" if len(served) > 1 else "single_model"
    checks = sorted((c for r in rows for c in r["checks"]),
                    key=lambda c: (order.get(c["revision"], 0), c["suite"], c["kind"]))
    # Cumulative history repeats one fix in every later row; one fix counts once.
    fixes = sorted({(f["revision"], f["by"]): f for f in (f for r in rows for f in r["fixes"])}.values(),
                   key=lambda f: (order.get(f["revision"], 0), f["by"]))
    final_revision = rows[-1]["submission_revision"]
    primary_model, primary_provider = first["primary_model"], first["primary_provider"]
    primary = {"provider": primary_provider, "model": primary_model} \
        if _label(primary_model) and _label(primary_provider) and not _alias(primary_model, requested) else None
    turn_facts: dict[str, dict[str, Any]] = {}
    for t in ordered:
        fact = {k: t[k] for k in TURN_FIELDS if t[k] is not None}
        turn_facts.setdefault(t["submission_revision"], {})[str(t["turn"])] = {**fact, **facts[(t["submission_revision"], t["turn"])]}
    return {
        "task_id": first["task_id"],
        "requested": requested,
        "original_revision": first["submission_revision"],
        "final_revision": final_revision,
        "initial_selection": primary,
        "decision_reason": ordered[0].get("decision") if ordered else None,
        "verified_serving": [{"provider": p, "model": m} for p, m in served],
        "attribution": attribution,
        "unknown_reason": reason,
        "evidence": EVIDENCE,
        "outcome": _outcome(checks, fixes, final_revision, order),
        "checks": [dict(c) for c in checks],
        "fixes": [dict(f) for f in fixes],
        "fix_rounds": {"fresh_worker": sum(1 for f in fixes if f["by"] == "fresh_worker"),
                       "reviewer": sum(1 for f in fixes if f["by"] == "reviewer")},
        "turns": len(ordered),
        "turn_facts": turn_facts,
        "elapsed_ms": _sum([r["elapsed_ms"] for r in rows]),
        "cost_usd": _sum([r["cost_usd"] for r in rows]),
        "tokens": {"input": _sum([t.get("input_tokens") for t in ordered]), "output": _sum([t.get("output_tokens") for t in ordered])},
    }


def build_report(capture: Mapping[str, Any]) -> dict[str, Any]:
    by_task: dict[str, list[dict[str, Any]]] = {}
    for row in capture["tasks"]:
        by_task.setdefault(row["task_id"], []).append(row)
    by_turn: dict[str, list[dict[str, Any]]] = {}
    for turn in capture["turns"]:
        by_turn.setdefault(turn["task_id"], []).append(turn)
    rows = [attribute_task(r, by_turn.get(tid, [])) for tid, r in by_task.items()]
    groups = {"single_model": [r for r in rows if r["attribution"] == "single_model"],
              "mixed_model": [r for r in rows if r["attribution"] in ("switched_models", "fallback")],
              "unknown_attribution": [r for r in rows if r["attribution"] == "unknown"]}
    known_costs = [r["cost_usd"] for r in rows if r["cost_usd"] is not None]
    return {
        "schema": REPORT_SCHEMA,
        "tasks": len(rows),
        "by_attribution": dict(Counter(r["attribution"] for r in rows)),
        **{k: {"tasks": len(g), "outcomes": dict(Counter(r["outcome"] for r in g))} for k, g in groups.items()},
        "cost_known_tasks": len(known_costs),
        "cost_usd_known_sum": round(sum(known_costs), 6) if known_costs else None,
        "evidence": EVIDENCE,
        "ranking": None,
        "note": "No ranking. Routes are the router's own report of what it dispatched (x-router-* response headers), "
                "not provider attestation. A failed turn, a turn without an explicit 2xx status, a revision without "
                "turns or a gap in turn indices earns no single-model credit.",
        "rows": rows,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    out = ["# Auto worker outcome report (#405)", "",
           f"Tasks: {report['tasks']}. Attribution: {json.dumps(report['by_attribution'], sort_keys=True)}.", "",
           "| Group | Tasks | Outcomes |", "|---|---:|---|"]
    for key, label in (("single_model", "Single router-reported model"), ("mixed_model", "Switched or fallback"),
                       ("unknown_attribution", "Unknown")):
        out.append(f"| {key} | {report[key]['tasks']} | {json.dumps(report[key]['outcomes'], sort_keys=True)} |")
    out += ["", "| Task | Requested | Primary | Original | Final | Decision | Reported serving | Attribution | Outcome |"
            " Fixes (worker/reviewer) | Cost USD |", "|---|---|---|---|---|---|---|---|---|---|---:|"]
    for r in report["rows"]:
        served = ", ".join(f"{s['provider']}/{s['model']}" for s in r["verified_serving"]) or "unknown"
        primary = f"{r['initial_selection']['provider']}/{r['initial_selection']['model']}" if r["initial_selection"] else "unknown"
        cost = "unknown" if r["cost_usd"] is None else f"{r['cost_usd']:.4f}"
        out.append(f"| {r['task_id']} | {r['requested']} | {primary} | {r['original_revision']} | {r['final_revision']} | "
                   f"{r['decision_reason'] or 'unknown'} | {served} | {r['attribution']} | {r['outcome']} | "
                   f"{r['fix_rounds']['fresh_worker']}/{r['fix_rounds']['reviewer']} | {cost} |")
    out += ["", report["note"], ""]
    return "\n".join(out)


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--capture", type=Path, required=True)
    parser.add_argument("--json", action="store_true", help="write the full report as JSON to stdout")
    args = parser.parse_args(argv)
    try:
        report = build_report(load_capture(args.capture))
    except InvalidCapture as exc:
        print(f"invalid capture: {exc}", file=sys.stderr)
        return 1
    if args.json:
        json.dump(report, sys.stdout, indent=2, sort_keys=True)
        sys.stdout.write("\n")
    else:
        print(render_markdown(report))
    return 0


if __name__ == "__main__":
    sys.exit(main())
