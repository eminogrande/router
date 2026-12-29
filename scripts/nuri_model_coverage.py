#!/usr/bin/env python3
"""Offline, read-only coverage report for a model discovery snapshot (#375).

Reads the findings JSON that ``cmd/model-discovery --json`` writes, the optional
catalog JSON that ``cmd/model-discovery --catalog-json`` writes, and the checkout
the lifecycle actor reads (generated catalog file, pool file, provider constants,
lifecycle policy). It accounts for every configured endpoint and every distinct
(endpoint, upstream id) offer with exactly one primary outcome, then emits
deterministic JSON plus a short Markdown summary. It never writes the catalog,
the pool or any serving configuration, and it makes no network call.

Identity, folding and price rules stay in their owner: this script imports
``nuri_model_lifecycle`` and runs its ``plan`` on an in-memory copy of the
checkout state, so the outcomes here are the lifecycle actor's own decisions.

Outcomes (one per offer):
  measured              bound and the pool row carries verified skills
  awaiting_measurement  bound (or planned by the actor) but not measured yet
  verified_fold         a same-model id the actor folds into an existing binding
  unpriced              no published price and no same-provider price to inherit
  needs_review          ambiguous ids, unconfirmed drops, conflicts, a person decides
  disabled              endpoint listed under skip_providers in the lifecycle policy
  policy_skipped        curated endpoint or no Go provider constant
  unavailable           the endpoint dropped the id (confirmed by a second listing)
  unknown_listing       the endpoint's listing failed or is absent: unknown, never deletion

Listed, eligible (a pool row exists) and verified served (skills measured) are
separate facts on every offer. An unavailable listing is unknown, never evidence
of deletion; last good catalog data is preserved untouched (#162). Endpoints get
safe opaque labels (``endpoint-01`` ... assigned in sorted provider order);
``--endpoint-names`` adds the provider key for local operator use.

Exit codes: 0 complete, 2 completeness check failed (reports still written),
1 input or usage error.
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import sys
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_model_lifecycle as actor  # noqa: E402

SCHEMA = "nuri-model-coverage-v1"

OUTCOMES = (
    "measured",
    "awaiting_measurement",
    "verified_fold",
    "unpriced",
    "needs_review",
    "disabled",
    "policy_skipped",
    "unavailable",
    "unknown_listing",
)


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def collect_offers(
    findings: Dict[str, Any], catalog: Optional[Dict[str, Any]], pool: actor.Pool
) -> Tuple[Dict[str, Dict[str, Any]], List[str], List[Dict[str, Any]]]:
    """Every distinct (endpoint, upstream id) with its raw rows, plus conflicts.

    Repeated identical rows (repeated pages) collapse; rows that disagree about
    the same id are conflicts, never silently merged.
    """
    offers: Dict[Tuple[str, str], Dict[str, Any]] = {}
    problems: List[Dict[str, Any]] = []
    listed_endpoints = {p["provider"] for p in findings["providers"] if p.get("status") == "listed"}

    def add(endpoint: str, upstream: str, row: Dict[str, Any]) -> None:
        offer = offers.setdefault((endpoint, upstream), {"rows": []})
        if row not in offer["rows"]:
            offer["rows"].append(row)

    for provider in findings["providers"]:
        name = provider["provider"]
        for entry in provider.get("known") or []:
            add(name, entry["upstream_id"], {"kind": "known", "model_id": entry["model_id"], "tier": entry.get("tier") or ""})
        for entry in provider.get("unbound") or []:
            add(name, entry["id"], {"kind": "unbound", "entry": entry})
        for entry in provider.get("dropped") or []:
            add(name, entry["upstream_id"], {"kind": "dropped", "model_id": entry["model_id"]})
    if catalog:
        for model in catalog["models"]:
            for binding in model.get("bindings") or []:
                add(binding["provider"], binding.get("upstream_id") or model["id"],
                    {"kind": "catalog", "model_id": model["id"]})
    pool_providers = {pool.field(model_id, "provider") for model_id in pool.model_ids()}
    endpoint_names = sorted(
        {name for name, _ in offers}
        | {p["provider"] for p in findings["providers"]}
        | {name for name in pool_providers if name}
    )
    for (endpoint, upstream), offer in sorted(offers.items()):
        kinds = {row["kind"] for row in offer["rows"]}
        conflict = ""
        if "known" in kinds and "unbound" in kinds:
            conflict = "the same id is both a bound model and an unbound offer"
        elif "known" in kinds and "dropped" in kinds:
            conflict = "the same id is both listed and dropped"
        elif len({json.dumps(row["entry"], sort_keys=True) for row in offer["rows"] if row["kind"] == "unbound"}) > 1:
            conflict = "repeated rows disagree about price or nearest model"
        elif len({row["model_id"] for row in offer["rows"] if row["kind"] in ("known", "catalog")}) > 1:
            conflict = "rows bind the id to different catalog models"
        offer["conflict"] = conflict
        offer["listed"] = endpoint in listed_endpoints and bool(kinds & {"known", "unbound"})
        if conflict:
            problems.append({"kind": "conflicting_rows", "endpoint": endpoint, "upstream_id": upstream, "reason": conflict})
    return offers, endpoint_names, problems


def coverage(
    findings: Dict[str, Any],
    confirmation: Optional[Dict[str, Any]],
    catalog: Optional[Dict[str, Any]],
    root: Path,
    input_hashes: Dict[str, Any],
    endpoint_names: bool = False,
) -> Dict[str, Any]:
    constants = actor.provider_constants(root)
    state = actor.parse_generated((root / actor.GENERATED_PATH).read_text(encoding="utf-8"))
    pool_text = (root / actor.POOL_PATH).read_text(encoding="utf-8")
    policy = actor.load_policy(root)

    offers, names, problems = collect_offers(findings, catalog, actor.Pool(pool_text))
    labels = {name: "endpoint-%02d" % (i + 1) for i, name in enumerate(names)}

    # The lifecycle actor's own decisions, on an in-memory copy: nothing is written.
    saved = (actor.SKIP_PROVIDERS, actor.CURATED_PROVIDERS)
    actor.SKIP_PROVIDERS = tuple(policy["skip_providers"])
    actor.CURATED_PROVIDERS = tuple(policy["curated_providers"])
    try:
        result = actor.plan(
            findings, confirmation, copy.deepcopy(state), actor.Pool(pool_text), constants, (), catalog
        )
    finally:
        actor.SKIP_PROVIDERS, actor.CURATED_PROVIDERS = saved

    pool = actor.Pool(pool_text)
    knowledge = actor.catalog_knowledge(catalog, state, findings, actor.Pool(pool_text), constants)
    advertised = [o["id"] for p in findings["providers"] for o in p.get("unbound") or []] + [
        b["upstream_id"] for p in findings["providers"] for b in p.get("known") or []
    ]
    identities = actor.Identities(advertised, list(knowledge))
    provider_status = {p["provider"]: p for p in findings["providers"]}
    provider_skip: Dict[str, str] = {}
    for entry in result["skipped"]:
        if "model" not in entry:
            provider_skip[entry["provider"]] = entry["reason"]

    def measured(model_id: str) -> bool:
        block = pool.block(model_id) if model_id else None
        return bool(block) and any(line.strip().startswith("skills:") for line in block)

    def assign(endpoint: str, upstream: str, **fields: Any) -> None:
        offer = offers.get((endpoint, upstream))
        if offer is None or offer.get("outcome") or offer.get("conflict"):
            return
        offer.update(fields)

    for entry in result["folded"]:
        for upstream in entry["upstream_ids"]:
            assign(entry["provider"], upstream, outcome="verified_fold", canonical_id=entry["model_id"],
                   binding=entry["bound_upstream_id"], price_source="none", reason="same-model id folded into a bound upstream")
    for entry in result["bind"]:
        outcome = "measured" if measured(entry["model_id"]) else "awaiting_measurement"
        for upstream in sorted(set(entry.get("folded_ids") or []) | {entry["upstream_id"]}):
            assign(entry["provider"], upstream, outcome=outcome, canonical_id=entry["model_id"],
                   binding=entry["upstream_id"], price_source=entry.get("price_source", "published"),
                   reason="bound by the lifecycle plan" + ("; price inherited from %s" % entry["estimated_from"] if entry.get("estimated_from") else ""))
    for entry in result["retire"]:
        assign(entry["provider"], entry["upstream_id"], outcome="unavailable", canonical_id=entry["model_id"],
               binding="", price_source="none", reason="dropped by the endpoint and confirmed by a second listing")

    for (endpoint, upstream), offer in sorted(offers.items()):
        if offer.get("outcome"):
            continue
        known = next((row for row in offer["rows"] if row["kind"] in ("known", "catalog")), None)
        canonical = known["model_id"] if known else ""
        if offer["conflict"]:
            offer.update(outcome="needs_review", canonical_id=canonical, binding="", price_source="none", reason=offer["conflict"])
            continue
        status = provider_status.get(endpoint, {}).get("status")
        if endpoint in policy["skip_providers"]:
            offer.update(outcome="disabled", canonical_id=canonical, binding="", price_source="none",
                         reason="config/nuri-lifecycle.json lists the endpoint under skip_providers")
            continue
        if endpoint in provider_skip and status == "listed":
            offer.update(outcome="policy_skipped", canonical_id=canonical, binding="", price_source="none", reason=provider_skip[endpoint])
            continue
        if status != "listed":
            reason = "listing %s: unknown, not evidence of deletion" % (status or "absent from the snapshot")
            offer.update(outcome="unknown_listing", canonical_id=canonical, binding=upstream if known else "", price_source="none", reason=reason)
            continue
        skipped = next((entry for entry in result["skipped"]
                        if entry.get("provider") == endpoint and entry.get("model")
                        and (entry["model"] in (upstream, canonical)
                             or identities.key(entry["model"], endpoint) == identities.key(upstream, endpoint))), None)
        if skipped:
            outcome = "unpriced" if skipped["reason"].startswith("no published price") else "needs_review"
            offer.update(outcome=outcome, canonical_id=canonical, binding="", price_source="none", reason=skipped["reason"])
            continue
        if any(row["kind"] == "dropped" for row in offer["rows"]):
            offer.update(outcome="needs_review", canonical_id=canonical, binding="", price_source="none",
                         reason="dropped by the endpoint; a second listing must confirm it")
            continue
        if known and any(row["kind"] == "known" for row in offer["rows"]):
            offer.update(outcome="measured" if measured(canonical) else "awaiting_measurement",
                         canonical_id=canonical, binding=upstream, price_source="published", reason="already bound in the catalog")
            continue
        offer.update(outcome="needs_review", canonical_id=canonical, binding="", price_source="none",
                     reason="no lifecycle decision covers this offer")

    for name in names:
        if name not in provider_status:
            problems.append({"kind": "endpoint_absent", "endpoint": name,
                             "reason": "configured in the catalog or pool but absent from the discovery snapshot"})
    rows = []
    for (endpoint, upstream), offer in sorted(offers.items()):
        if not offer.get("outcome"):
            problems.append({"kind": "missing_outcome", "endpoint": endpoint, "upstream_id": upstream,
                             "reason": "no primary outcome was assigned"})
            offer.update(outcome="needs_review", canonical_id="", binding="", price_source="none", reason="missing outcome")
        canonical = offer.get("canonical_id", "")
        row = {
            "endpoint": labels[endpoint],
            "upstream_id": upstream,
            "outcome": offer["outcome"],
            "canonical_id": canonical,
            "binding": offer.get("binding", ""),
            "price_source": offer.get("price_source", "none"),
            "listed": offer["listed"],
            "eligible": pool.block(canonical) is not None if canonical else False,
            "verified_served": measured(canonical),
            "reason": offer.get("reason", ""),
        }
        if endpoint_names:
            row["provider"] = endpoint
        rows.append(row)

    endpoints = []
    for name in names:
        entry = provider_status.get(name)
        row = {
            "endpoint": labels[name],
            "listing": entry.get("status") if entry else "absent_from_snapshot",
            "offers": sum(1 for (e, _u) in offers if e == name),
        }
        if entry and entry.get("error_class"):
            row["error_class"] = entry["error_class"]
        if entry and entry.get("status_code"):
            row["status_code"] = entry["status_code"]
        if endpoint_names:
            row["provider"] = name
        endpoints.append(row)

    for endpoint, upstream in missing_outcomes(rows, [(labels[e], u) for e, u in offers]):
        problems.append({"kind": "missing_outcome", "endpoint": labels[endpoint], "upstream_id": upstream,
                         "reason": "no primary outcome was assigned"})
    counts = {outcome: sum(1 for row in rows if row["outcome"] == outcome) for outcome in OUTCOMES}
    return {
        "schema_version": SCHEMA,
        "inputs": input_hashes,
        "complete": not problems,
        "problems": [{**p, "endpoint": labels.get(p["endpoint"], p["endpoint"])} for p in problems],
        "endpoints": endpoints,
        "counts": counts,
        "offers": rows,
    }


def missing_outcomes(rows: Sequence[Dict[str, Any]], expected: Sequence[Tuple[str, str]]) -> List[Tuple[str, str]]:
    """Every distinct (endpoint, upstream id) must carry exactly one known primary outcome."""
    seen = {(row["endpoint"], row["upstream_id"]) for row in rows if row.get("outcome") in OUTCOMES}
    return sorted(set(expected) - seen)


def render_markdown(report: Dict[str, Any]) -> str:
    lines = [
        "# Model discovery coverage",
        "",
        "Completeness: %s. Every configured endpoint has a listing result; every distinct"
        " (endpoint, upstream id) offer carries exactly one outcome. Read-only: nothing was"
        " bound, enabled, retired or written to the catalog or pool."
        % ("PASS" if report["complete"] else "FAIL"),
        "",
        "| Endpoint | Listing | Offers |",
        "| --- | --- | ---: |",
    ]
    for entry in report["endpoints"]:
        lines.append("| %s | %s | %d |" % (entry["endpoint"], entry["listing"], entry["offers"]))
    lines += ["", "| Outcome | Offers |", "| --- | ---: |"]
    for outcome, count in report["counts"].items():
        if count:
            lines.append("| %s | %d |" % (outcome, count))
    if report["problems"]:
        lines += ["", "## Completeness problems", ""]
        for problem in report["problems"]:
            lines.append("- %s on %s%s: %s" % (
                problem["kind"], problem["endpoint"],
                " `%s`" % problem["upstream_id"] if problem.get("upstream_id") else "",
                problem["reason"]))
    review = [row for row in report["offers"] if row["outcome"] in ("needs_review", "unpriced", "unknown_listing")]
    if review:
        lines += ["", "## Needs attention", ""]
        for row in review:
            lines.append("- %s `%s`: %s — %s" % (row["endpoint"], row["upstream_id"], row["outcome"], row["reason"]))
    lines += [
        "",
        "Listed, eligible and verified served are separate facts per offer in the JSON."
        " An unavailable listing is unknown, never evidence of deletion; last good data is preserved.",
        "",
    ]
    return "\n".join(lines)


def run(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    findings_path = Path(args.findings)
    findings = actor.load_findings(findings_path)
    catalog = actor.load_catalog(Path(args.catalog)) if args.catalog else None
    confirmation = actor.load_findings(Path(args.confirmation)) if args.confirmation else None
    inputs = {
        "findings_generated_at": findings.get("generated_at", ""),
        "findings_sha256": sha256(findings_path),
        "catalog_sha256": sha256(Path(args.catalog)) if args.catalog else None,
        "confirmation_sha256": sha256(Path(args.confirmation)) if args.confirmation else None,
    }
    report = coverage(findings, confirmation, catalog, root, inputs, args.endpoint_names)
    text = json.dumps(report, indent=2, sort_keys=True) + "\n"
    markdown = render_markdown(report)
    Path(args.json_out).write_text(text, encoding="utf-8")
    if args.markdown_out:
        Path(args.markdown_out).write_text(markdown, encoding="utf-8")
    else:
        sys.stdout.write(markdown)
    return 0 if report["complete"] else 2


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    parser.add_argument("--findings", required=True, help="findings JSON written by cmd/model-discovery --json")
    parser.add_argument("--catalog", help="catalog JSON written by cmd/model-discovery --catalog-json")
    parser.add_argument("--confirmation", help="second findings JSON; a drop must appear in both to count as unavailable")
    parser.add_argument("--json-out", required=True, help="write the deterministic JSON report here")
    parser.add_argument("--markdown-out", help="write the Markdown summary here (default: stdout)")
    parser.add_argument("--endpoint-names", action="store_true", help="include provider keys beside the opaque endpoint labels")
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return run(args)
    except (actor.ActorError, OSError, ValueError, KeyError) as error:
        print("nuri-model-coverage:", error, file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
