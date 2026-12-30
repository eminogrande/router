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
  measured              an explicit offline evaluation report proves the exact
                        canonical model ID graded on >=3 unique prompts with
                        three valid judge scores each, an explicit
                        complete-answer claim, no failed or malformed judge
                        verdicts, exact selected_model,
                        no dry run and no score-only summary claims
  provisional           bound (or planned) with numeric skill scores in the pool
                        but no verified evaluation report (copied estimates)
  unknown               bound (or planned) with no skill scores and no verified
                        evaluation report
  verified_fold         a same-model id the actor folds into an existing binding
  unpriced              no published price and no same-provider price to inherit
  needs_review          ambiguous ids, unconfirmed drops, conflicts, a person decides
  disabled              disabled model or endpoint listed under skip_providers
  policy_skipped        curated endpoint or no Go provider constant
  unavailable           the endpoint dropped the id (confirmed by a second listing)
  unknown_listing       the endpoint's listing failed or is absent: unknown, never deletion

Listing, eligibility and verified service are
separate facts on every offer. An unavailable listing is unknown, never evidence
of deletion; last good catalog data is preserved untouched (#162). Endpoints get
safe opaque labels (``endpoint-01`` ... assigned in sorted provider order);
``--endpoint-names`` adds the provider key for local operator use.

``--expected-endpoints`` lets the offline operator supply an independent list of
configured endpoints. Deployment completeness then covers those expected
endpoints plus any discovered endpoint (unexpected ones are flagged for review);
global-only catalog or pool endpoints and their conflicts stay visible in a
separate ``global_only`` section without failing deployment completeness. A
missing expected endpoint fails; empty or malformed scope lists are rejected.
Without ``--expected-endpoints`` the strict full-inventory default is unchanged.

Optional ``--evaluation-report FILE`` (repeatable) supplies explicit offline
``bench/nuri/eval_model.py`` reports. A report is evidence only when it is not a
dry run and its per-prompt ``results`` rows actually carry the exact requested
and selected model ID, three valid judge scores and a valid grade. Summary
``models`` scores alone never count. Evaluation reports prove a model revision
was graded, never that a specific endpoint or binding serves it; binding proof
stays with ``nuri_binding_probe.py --samples``.

``evaluation_plan`` lists each active, listed, bound, enabled canonical model
whose evidence is provisional or unknown, deduplicated with folded aliases and
separate builds retained, and flags ``refusal_only`` pool rows.

Exit codes: 0 complete, 2 completeness check failed (reports still written),
1 input or usage error.
"""

from __future__ import annotations

import argparse
import copy
import hashlib
import json
import math
import re
import sys
from collections import Counter
from datetime import datetime
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_model_lifecycle as actor  # noqa: E402

SCHEMA = "nuri-model-coverage-v1"
EVALUATION_SCHEMA = "nuri-model-evaluation-v1"
ENDPOINT_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_.-]*$")

OUTCOMES = (
    "measured",
    "provisional",
    "unknown",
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


FAILED_REPORT_STATUSES = {
    "incomplete", "failed", "error", "partial", "cancelled", "canceled", "aborted", "timeout",
    "timed_out", "running",
}
COMPLETE_REPORT_STATUSES = {"complete", "completed", "ok", "success", "succeeded", "passed"}


def unit_score(value: Any) -> bool:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return False
    try:
        return math.isfinite(value) and 0.0 <= value <= 1.0
    except (OverflowError, ValueError, TypeError):
        return False


def attributable_rows(rows: Sequence[Any]) -> bool:
    """Every result row must name the model it belongs to.

    A row that is null, not an object, or without a nonempty model string is
    unattributable: the whole report is rejected instead of counting its other
    rows as proof.
    """
    for row in rows:
        if not isinstance(row, dict):
            return False
        model = row.get("model")
        if not isinstance(model, str) or not model.strip():
            return False
    return True


def usable_report(document: Any) -> bool:
    """A report envelope must explicitly exclude dry runs, incomplete states and bad judge panels."""
    if not isinstance(document, dict) or document.get("schema_version") != EVALUATION_SCHEMA:
        return False
    if document.get("dry_run") is not False:
        return False
    if "complete" in document and document.get("complete") is not True:
        return False
    if document.get("incomplete") is True or document.get("failed") is True:
        return False
    if "status" in document:
        status = document.get("status")
        if not isinstance(status, str):
            return False
        token = status.strip().lower()
        if token in FAILED_REPORT_STATUSES or token not in COMPLETE_REPORT_STATUSES:
            return False
    judges = document.get("judge_models")
    if not isinstance(judges, list) or len(judges) != 3:
        return False
    if any(not isinstance(judge, str) or not judge.strip() for judge in judges):
        return False
    if len({judge.strip() for judge in judges}) != 3:
        return False
    rows = document.get("results")
    if not isinstance(rows, list) or not rows:
        return False
    return attributable_rows(rows)


def valid_graded_row(row: Dict[str, Any], model: str) -> bool:
    if row.get("selected_model") != model or row.get("error"):
        return False
    # #421: a row must explicitly claim a normally terminated answer to count
    # as graded evidence. An explicit null, a non-stop reason and a legacy row
    # that omits both completion keys claim nothing and prove nothing.
    if not actor.row_claims_complete_answer(row):
        return False
    # #421 final review: a failed or malformed judge verdict record is
    # incomplete evidence too; the row never proves a model as measured.
    if actor.row_judge_failed(row):
        return False
    scores = row.get("judge_scores")
    if not isinstance(scores, list) or len(scores) != 3 or not all(unit_score(score) for score in scores):
        return False
    if not unit_score(row.get("quality")):
        return False
    prompt = row.get("id")
    return isinstance(prompt, str) and bool(prompt)


def domain_evidence(reports: Sequence[Dict[str, Any]]) -> Dict[str, Any]:
    """Describe complete domain samples for review. Never combine runs or publish scores."""
    result: Dict[str, Any] = {}
    seen = set()
    for report in reports:
        if not usable_report(report):
            continue
        groups: Dict[Tuple[str, str], list] = {}
        for row in report["results"]:
            model, domain = row["model"], row.get("domain")
            if domain in ("general", "coding", "reasoning", "tools"):
                groups.setdefault((model, domain), []).append(row)
        for key, rows in groups.items():
            model, domain = key
            if key in seen:
                result.get(model, {}).pop(domain, None)
                continue
            seen.add(key)
            if len(rows) < actor.MIN_SAMPLES or model in {j.strip() for j in report["judge_models"]}:
                continue
            if not all(valid_graded_row(r, model)
                       and r.get("status", 200) == 200
                       and r["quality"] == sorted(r["judge_scores"])[1] for r in rows):
                continue
            if len({r["id"].strip() for r in rows if r["id"].strip()}) != len(rows):
                continue
            result.setdefault(model, {})[domain] = {
                "graded": len(rows),
                "mean": round(math.fsum(r["quality"] for r in rows) / len(rows), 6),
            }
    return {model: values for model, values in result.items() if values}


def evaluation_evidence(reports: Sequence[Dict[str, Any]]) -> Tuple[set, Counter]:
    """Return proved model IDs and remaining failed/ungraded row counts.

    At least ``MIN_SAMPLES`` unique valid prompts must be graded for the exact
    model inside ONE usable report; prompts from unlike runs are never pooled.
    Aggregate ``models`` summaries are score-only claims and never count. A
    report with some failed or ungraded rows may still prove a model on three
    valid prompts, but those remaining rows are counted for plan review.
    """
    proved: set = set()
    review: Counter = Counter()
    for document in reports:
        if not usable_report(document):
            continue
        per_model: Dict[str, Dict[str, Any]] = {}
        for row in document["results"]:
            if not isinstance(row, dict):
                continue
            model = row.get("model")
            if not isinstance(model, str) or not model:
                continue
            state = per_model.setdefault(model, {"prompts": set(), "bad": 0})
            if valid_graded_row(row, model):
                state["prompts"].add(row["id"])
            else:
                state["bad"] += 1
        for model, state in per_model.items():
            if len(state["prompts"]) >= actor.MIN_SAMPLES:
                proved.add(model)
            if state["bad"]:
                review[model] += state["bad"]
    return proved, review


def validate_expected_endpoints(names: Sequence[Any], source: Any) -> List[str]:
    if not isinstance(names, list) or not names:
        raise ValueError("%s must list at least one expected endpoint" % source)
    ordered: List[str] = []
    for name in names:
        if not isinstance(name, str) or not ENDPOINT_RE.fullmatch(name):
            raise ValueError("%s contains an invalid endpoint: %r" % (source, name))
        if name in ordered:
            raise ValueError("%s lists duplicate endpoint: %s" % (source, name))
        ordered.append(name)
    return sorted(ordered)


def load_expected_endpoints(path: Path) -> List[str]:
    """Read an independent operator list of expected configured endpoints."""
    text = path.read_text(encoding="utf-8")
    stripped = text.strip()
    if stripped.startswith("["):
        try:
            document = json.loads(stripped)
        except ValueError as error:
            raise ValueError("invalid expected endpoints JSON in %s: %s" % (path, error))
        return validate_expected_endpoints(document, path)
    names = [
        line.strip()
        for line in text.splitlines()
        if line.strip() and not line.lstrip().startswith("#")
    ]
    return validate_expected_endpoints(names, path)


def normalize(findings: Dict[str, Any]) -> Dict[str, Any]:
    """Combine repeated pages before planning and give the actor a stable order."""
    pages: Dict[str, List[Dict[str, Any]]] = {}
    for page in findings["providers"]:
        pages.setdefault(page["provider"], []).append(page)
    providers = []
    for name, group in sorted(pages.items()):
        statuses = {(p.get("status"), p.get("error_class"), p.get("status_code")) for p in group}
        entry = {"provider": name, "status": "conflict"}
        if len(statuses) == 1 and group[0].get("status"):
            entry = dict(group[0])
        for kind in ("known", "unbound", "dropped"):
            rows = {json.dumps(r, sort_keys=True): r for page in group for r in page.get(kind) or []}
            entry[kind] = [rows[key] for key in sorted(rows)]
        providers.append(entry)
    return {**findings, "providers": providers}


def collect_offers(
    findings: Dict[str, Any], catalog: Optional[Dict[str, Any]], pool: actor.Pool
) -> Tuple[Dict[Tuple[str, str], Dict[str, Any]], List[str], List[Dict[str, Any]]]:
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
        if provider.get("status") == "conflict":
            problems.append({"kind": "conflicting_listing", "endpoint": name,
                             "reason": "missing or contradictory listing status"})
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
        elif "dropped" in kinds and kinds & {"known", "unbound"}:
            conflict = "the same id is both listed and dropped"
        elif len({json.dumps(row["entry"], sort_keys=True) for row in offer["rows"] if row["kind"] == "unbound"}) > 1:
            conflict = "repeated rows disagree about price or nearest model"
        elif len({row["model_id"] for row in offer["rows"] if "model_id" in row}) > 1:
            conflict = "rows bind the id to different catalog models"
        elif "catalog" in kinds and endpoint in listed_endpoints and not kinds & {"known", "dropped"}:
            conflict = "listed endpoint omitted a catalog binding from both known and dropped"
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
    expected_endpoints: Optional[Sequence[str]] = None,
    evaluation_reports: Optional[Sequence[Dict[str, Any]]] = None,
) -> Dict[str, Any]:
    expected = (
        validate_expected_endpoints(list(expected_endpoints), "expected endpoints")
        if expected_endpoints is not None
        else None
    )
    discovered = {entry["provider"] for entry in findings["providers"]}
    deployment_scope = (set(expected) | discovered) if expected is not None else None
    constants = actor.provider_constants(root)
    state = actor.parse_generated((root / actor.GENERATED_PATH).read_text(encoding="utf-8"))
    pool_text = (root / actor.POOL_PATH).read_text(encoding="utf-8")
    policy = actor.load_policy(root)

    pool = actor.Pool(pool_text)
    findings = normalize(findings)
    offers, names, problems = collect_offers(findings, catalog, pool)
    if expected is not None:
        names = sorted(set(names) | set(expected))
    if confirmation:
        try:
            first = datetime.fromisoformat(findings["generated_at"].replace("Z", "+00:00"))
            second = datetime.fromisoformat(confirmation["generated_at"].replace("Z", "+00:00"))
            later = second > first
        except (KeyError, ValueError, TypeError, AttributeError):
            later = False
        if not later:
            problems.append({"kind": "invalid_confirmation", "endpoint": "snapshot",
                             "reason": "confirmation must come from a later discovery run"})
            confirmation = None
    if confirmation:
        confirmation = normalize(confirmation)
        _, _, errors = collect_offers(confirmation, None, pool)
        if errors:
            # Contradictory evidence must never confirm a removal.
            problems.extend({**err, "reason": "confirmation: " + err["reason"]} for err in errors)
            names = sorted(set(names) | {err["endpoint"] for err in errors})
            confirmation = None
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

    proofs, evaluation_review = evaluation_evidence(evaluation_reports or ())
    domains = domain_evidence(evaluation_reports or ())

    def has_skills(model_id: str) -> bool:
        block = pool.block(model_id) if model_id else None
        in_skills = False
        for line in block or []:
            field = line.partition("#")[0].rstrip()
            if not field:
                continue
            if not field.startswith("      "):
                in_skills = field == "    skills:"
            elif in_skills:
                domain, _, value = field.strip().partition(":")
                if domain in actor.SKILL_ORDER:
                    try:
                        if 0 <= float(value) <= 1:
                            return True
                    except ValueError:
                        continue
        return False

    def evidence(model_id: str) -> str:
        if model_id and model_id in proofs:
            return "measured"
        return "provisional" if has_skills(model_id) else "unknown"

    def assign(endpoint: str, upstream: str, **fields: Any) -> None:
        offer = offers.get((endpoint, upstream))
        if offer is None or offer.get("conflict"):
            return
        if offer.get("outcome"):
            offer["conflict"] = "multiple lifecycle decisions for one offer"
            problems.append({"kind": "conflicting_rows", "endpoint": endpoint,
                             "upstream_id": upstream, "reason": offer["conflict"]})
            offer.pop("outcome")
            return
        offer.update(fields)

    for entry in result["folded"]:
        for upstream in entry["upstream_ids"]:
            assign(entry["provider"], upstream, outcome="verified_fold", canonical_id=entry["model_id"],
                   binding=entry["bound_upstream_id"], price_source="none", reason="same-model id folded into a bound upstream")
    for entry in result["bind"]:
        outcome = evidence(entry["model_id"])
        for upstream in sorted(set(entry.get("folded_ids") or []) | {entry["upstream_id"]}):
            assign(entry["provider"], upstream, outcome=outcome, canonical_id=entry["model_id"],
                   binding=entry["upstream_id"], planned=True, price_source=entry.get("price_source", "published"),
                   reason="proposed binding in the lifecycle plan")
    for entry in result["retire"]:
        assign(entry["provider"], entry["upstream_id"], outcome="unavailable", canonical_id=entry["model_id"],
               binding="", price_source="none", reason="dropped by the endpoint and confirmed by a second listing")

    for (endpoint, upstream), offer in sorted(offers.items()):
        if offer.get("outcome"):
            continue
        known = next((row for row in offer["rows"] if "model_id" in row), None)
        canonical = known["model_id"] if known else ""
        if offer["conflict"]:
            offer.update(outcome="needs_review", canonical_id="", binding="", planned=False, price_source="none", reason=offer["conflict"])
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
            offer.update(outcome=evidence(canonical),
                         canonical_id=canonical, binding=upstream, price_source="catalog", reason="already bound in the catalog")
            continue
        # Leave uncovered offers for the completeness check below.

    if expected is not None:
        for name in expected:
            if name not in provider_status:
                problems.append({"kind": "endpoint_absent", "endpoint": name,
                                 "reason": "expected configured endpoint is absent from the discovery snapshot"})
    else:
        for name in names:
            if name not in provider_status:
                problems.append({"kind": "endpoint_absent", "endpoint": name,
                                 "reason": "configured in the catalog or pool but absent from the discovery snapshot"})
    row_entries: List[Tuple[str, Dict[str, Any]]] = []
    plan_sources: Dict[str, Dict[Tuple[str, str], bool]] = {}
    for (endpoint, upstream), offer in sorted(offers.items()):
        if not offer.get("outcome"):
            problems.append({"kind": "missing_outcome", "endpoint": endpoint, "upstream_id": upstream,
                             "reason": "no primary outcome was assigned"})
            offer.update(outcome="needs_review", canonical_id="", binding="", price_source="none", reason="missing outcome")
        canonical = offer.get("canonical_id", "")
        enabled = pool.field(canonical, "enabled") if canonical else None
        disabled = enabled is not None and enabled.partition("#")[0].strip().lower() == "false"
        if disabled and offer["outcome"] in ("measured", "provisional", "unknown", "verified_fold"):
            offer.update(outcome="disabled", reason="canonical model disabled in the scorer pool")
        if canonical and offer["listed"] and offer.get("binding") and offer["outcome"] in (
            "measured", "provisional", "unknown", "verified_fold"
        ):
            plan_sources.setdefault(canonical, {})[(endpoint, upstream)] = bool(offer.get("planned", False))
        namespace, sep, suffix = canonical.partition("/")
        if not endpoint_names and sep and namespace in labels:
            canonical = labels[namespace] + "/" + suffix
        row = {
            "endpoint": labels[endpoint],
            "upstream_id": upstream,
            "outcome": offer["outcome"],
            "canonical_id": canonical,
            "binding": offer.get("binding", ""),
            "price_source": offer.get("price_source", "none"),
            "listed": offer["listed"],
            "planned": offer.get("planned", False),
            "eligible": False if disabled or offer["outcome"] == "unavailable" else None,
            "verified_served": None,
            "reason": offer.get("reason", ""),
        }
        if offer["outcome"] == "measured" and offer.get("canonical_id") in domains:
            row["domain_evidence"] = domains[offer["canonical_id"]]
        if endpoint_names:
            row["provider"] = endpoint
        row_entries.append((endpoint, row))
    rows = [row for _endpoint, row in row_entries]

    def display(canonical: str) -> str:
        namespace, sep, suffix = canonical.partition("/")
        if not endpoint_names and sep and namespace in labels:
            return labels[namespace] + "/" + suffix
        return canonical

    def refusal_only(model_id: str) -> bool:
        value = pool.field(model_id, "refusal_only") if model_id else None
        return bool(value and value.partition("#")[0].strip().lower() == "true")

    def make_plan(scope_endpoints: Optional[set]) -> List[Dict[str, Any]]:
        items: List[Dict[str, Any]] = []
        for canonical in sorted(plan_sources):
            state = evidence(canonical)
            review_count = evaluation_review.get(canonical, 0)
            if state == "measured" and not review_count:
                continue
            sources = plan_sources[canonical]
            if scope_endpoints is not None:
                sources = {pair: planned for pair, planned in sources.items() if pair[0] in scope_endpoints}
            if not sources:
                continue
            item: Dict[str, Any] = {
                "model_id": display(canonical),
                "evidence": state,
                "refusal_only": refusal_only(canonical),
                "binding_planned": all(sources.values()),
                "upstream_ids": sorted({upstream for _endpoint, upstream in sources}),
            }
            if review_count:
                item["review"] = "%d failed or ungraded result(s) remain in the evaluation report" % review_count
            items.append(item)
        return sorted(items, key=lambda item: (item["model_id"], item["upstream_ids"]))

    endpoint_entries: List[Tuple[str, Dict[str, Any]]] = []
    for name in names:
        entry = provider_status.get(name)
        row = {
            "endpoint": labels[name],
            "listing": entry.get("status") if entry else "absent_from_snapshot",
            "offers": sum(1 for (e, _u) in offers if e == name),
        }
        if expected is not None and name in deployment_scope:
            row["expected"] = name in expected
            if name not in expected:
                row["review"] = "discovered endpoint is not in the expected configured endpoints"
        if entry and entry.get("error_class"):
            row["error_class"] = entry["error_class"]
        if entry and entry.get("status_code"):
            row["status_code"] = entry["status_code"]
        if endpoint_names:
            row["provider"] = name
        endpoint_entries.append((name, row))
    endpoints = [row for _name, row in endpoint_entries]

    for endpoint, upstream in missing_outcomes(rows, [(labels[e], u) for e, u in offers]):
        problems.append({"kind": "missing_outcome", "endpoint": endpoint, "upstream_id": upstream,
                         "reason": "expected exactly one primary outcome"})

    if expected is None:
        counts = {outcome: sum(1 for row in rows if row["outcome"] == outcome) for outcome in OUTCOMES}
        return {
            "schema_version": SCHEMA,
            "inputs": input_hashes,
            "complete": not problems,
            "problems": [{**p, "endpoint": labels.get(p["endpoint"], p["endpoint"])} for p in problems],
            "endpoints": endpoints,
            "counts": counts,
            "offers": rows,
            "evaluation_plan": make_plan(None),
        }

    label_to_name = {label: name for name, label in labels.items()}

    def in_deployment(problem: Dict[str, Any]) -> bool:
        endpoint = problem.get("endpoint")
        if endpoint == "snapshot" or endpoint in deployment_scope:
            return True
        return label_to_name.get(endpoint) in deployment_scope

    def render_problems(items: Sequence[Dict[str, Any]]) -> List[Dict[str, Any]]:
        return [{**p, "endpoint": labels.get(p["endpoint"], p["endpoint"])} for p in items]

    deployment_problems = [p for p in problems if in_deployment(p)]
    global_problems = [p for p in problems if not in_deployment(p)]
    deployment_rows = [row for endpoint, row in row_entries if endpoint in deployment_scope]
    global_rows = [row for endpoint, row in row_entries if endpoint not in deployment_scope]
    deployment_endpoints = [row for name, row in endpoint_entries if name in deployment_scope]
    global_endpoints = [row for name, row in endpoint_entries if name not in deployment_scope]
    deployment_counts = {outcome: sum(1 for row in deployment_rows if row["outcome"] == outcome)
                         for outcome in OUTCOMES}
    global_counts = {outcome: sum(1 for row in global_rows if row["outcome"] == outcome)
                     for outcome in OUTCOMES}
    expected_names = sorted(expected)
    unexpected_names = sorted(discovered - set(expected))
    global_names = sorted(set(names) - deployment_scope)
    scope = {
        "mode": "expected_endpoints",
        "expected_endpoints": [labels[name] for name in expected_names],
        "unexpected_endpoints": [labels[name] for name in unexpected_names],
        "global_only_endpoints": [labels[name] for name in global_names],
    }
    if endpoint_names:
        scope["expected_providers"] = expected_names
        scope["unexpected_providers"] = unexpected_names
        scope["global_only_providers"] = global_names
    return {
        "schema_version": SCHEMA,
        "inputs": input_hashes,
        "scope": scope,
        "complete": not deployment_problems,
        "problems": render_problems(deployment_problems),
        "endpoints": deployment_endpoints,
        "counts": deployment_counts,
        "offers": deployment_rows,
        "evaluation_plan": make_plan(deployment_scope),
        "global_only": {
            "endpoints": global_endpoints,
            "problems": render_problems(global_problems),
            "counts": global_counts,
            "offers": global_rows,
        },
    }


def missing_outcomes(rows: Sequence[Dict[str, Any]], expected: Sequence[Tuple[str, str]]) -> List[Tuple[str, str]]:
    """Every distinct (endpoint, upstream id) must carry exactly one known primary outcome."""
    seen = Counter((row["endpoint"], row["upstream_id"]) for row in rows if row.get("outcome") in OUTCOMES)
    return sorted(key for key in set(expected) if seen[key] != 1)


def render_markdown(report: Dict[str, Any]) -> str:
    listed = [row for row in report["offers"] if row["listed"]]
    by_endpoint = Counter(row["endpoint"] for row in listed)
    by_outcome = Counter(row["outcome"] for row in listed)
    lines = [
        "# Model discovery coverage",
        "",
        "Completeness: %s. This offline check makes no changes and does not verify live service."
        % ("PASS" if report["complete"] else "FAIL"),
        "",
        "Unconfirmed rows include missing IDs and failed listings. Keep the last known bindings until reviewed.",
        "",
        "| Endpoint | Listing | Advertised | Unconfirmed |",
        "| --- | --- | ---: | ---: |",
    ]
    for entry in report["endpoints"]:
        count = by_endpoint[entry["endpoint"]]
        lines.append("| %s | %s | %d | %d |" % (entry["endpoint"], entry["listing"], count, entry["offers"] - count))
    lines.append("| **Total** | | **%d** | **%d** |" % (len(listed), len(report["offers"]) - len(listed)))
    lines += ["", "| Outcome | Advertised | Unconfirmed |", "| --- | ---: | ---: |"]
    for outcome, count in report["counts"].items():
        if count:
            lines.append("| %s | %d | %d |" % (outcome, by_outcome[outcome], count - by_outcome[outcome]))
    if report["problems"]:
        lines += ["", "## Completeness problems", ""]
        for problem in report["problems"]:
            lines.append("- %s on %s%s: %s" % (
                problem["kind"], problem["endpoint"],
                " `%s`" % problem["upstream_id"] if problem.get("upstream_id") else "",
                problem["reason"]))
    unexpected = [entry for entry in report["endpoints"] if entry.get("expected") is False]
    if unexpected:
        lines += ["", "## Unexpected endpoint review", ""]
        for entry in unexpected:
            lines.append("- %s: discovered endpoint is not in the expected configured endpoints; its offers are still accounted for."
                         % entry["endpoint"])
    review = [row for row in report["offers"] if row["outcome"] in ("needs_review", "unpriced", "unknown_listing")]
    if review:
        lines += ["", "## Needs attention", ""]
        for row in review:
            lines.append("- %s `%s`: %s — %s" % (row["endpoint"], row["upstream_id"], row["outcome"], row["reason"]))
    global_only = report.get("global_only")
    if global_only:
        lines += ["", "## Global-only diagnostics", ""]
        for entry in global_only["endpoints"]:
            lines.append("- %s: listing %s, %d catalog rows outside deployment scope"
                         % (entry["endpoint"], entry["listing"], entry["offers"]))
        if global_only["problems"]:
            lines += ["", "### Global-only problems", ""]
            for problem in global_only["problems"]:
                lines.append("- %s on %s%s: %s" % (
                    problem["kind"], problem["endpoint"],
                    " `%s`" % problem["upstream_id"] if problem.get("upstream_id") else "",
                    problem["reason"]))
    plan = report.get("evaluation_plan") or []
    lines += ["", "## Incremental evaluation plan", ""]
    if report.get("complete") is False:
        lines += [
            "Coverage has completeness problems; this plan and its evidence do not certify all active models.",
            "",
        ]
    if plan:
        lines += [
            "Offline targets only: running an evaluation is a separate operator action."
            " A graded report proves the model revision, not that an endpoint serves it.",
            "Planned-only entries are proposed bindings, not active serving targets; failed or ungraded"
            " results remain marked for review.",
            "",
            "| Model | Evidence | Binding | Refusal only | Offered IDs | Review |",
            "| --- | --- | --- | --- | --- | --- |",
        ]
        for item in plan:
            lines.append("| `%s` | %s | %s | %s | %s | %s |" % (
                item["model_id"], item["evidence"],
                "planned (unbound)" if item.get("binding_planned") else "bound",
                "yes" if item["refusal_only"] else "no",
                ", ".join("`%s`" % upstream for upstream in item["upstream_ids"]),
                item.get("review", "")))
    else:
        eligible = [row for row in report["offers"]
                    if row.get("listed") and row.get("binding")
                    and row.get("outcome") in ("measured", "provisional", "unknown", "verified_fold")]
        if not eligible:
            lines.append("No eligible active listed bound canonical models to evaluate.")
        elif report.get("complete") is False:
            lines.append("Coverage has completeness problems; this report does not certify that every active model is verified.")
        else:
            lines.append("Every eligible active listed bound canonical model has verified evaluation evidence.")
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
    scope_path = Path(args.expected_endpoints).resolve() if args.expected_endpoints else None
    outputs = [Path(path).resolve() for path in (args.json_out, args.markdown_out) if path]
    report_paths = [Path(path) for path in (args.evaluation_report or [])]
    protected = {Path(path).resolve() for path in (args.findings, args.catalog, args.confirmation) if path}
    protected.update(path.resolve() for path in report_paths)
    if scope_path is not None:
        protected.add(scope_path)
    protected.update((root / path).resolve() for path in (actor.POOL_PATH, actor.POLICY_PATH, actor.GENERATED_PATH))
    protected.update(path.resolve() for path in (root / "internal/providers").glob("*.go"))
    # Resolve symlinks above and check existing files for hard links before either write.
    for output in outputs:
        if output in protected or (output.exists() and any(p.exists() and output.samefile(p) for p in protected)):
            raise ValueError("use distinct report paths separate from all inputs")
        protected.add(output)
    findings = actor.load_findings(findings_path)
    catalog = actor.load_catalog(Path(args.catalog)) if args.catalog else None
    confirmation = actor.load_findings(Path(args.confirmation)) if args.confirmation else None
    evaluation_reports = []
    for report_path in report_paths:
        try:
            evaluation_reports.append(json.loads(report_path.read_text(encoding="utf-8")))
        except ValueError as error:
            raise ValueError("invalid evaluation report JSON in %s: %s" % (report_path, error))
    expected = load_expected_endpoints(scope_path) if scope_path is not None else None
    inputs = {
        "findings_sha256": sha256(findings_path),
        "catalog_sha256": sha256(Path(args.catalog)) if args.catalog else None,
        "confirmation_sha256": sha256(Path(args.confirmation)) if args.confirmation else None,
    }
    if scope_path is not None:
        inputs["expected_endpoints_sha256"] = sha256(scope_path)
    if report_paths:
        inputs["evaluation_reports_sha256"] = sorted(sha256(path) for path in report_paths)
    report = coverage(findings, confirmation, catalog, root, inputs, args.endpoint_names,
                      expected_endpoints=expected, evaluation_reports=evaluation_reports)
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
    parser.add_argument("--expected-endpoints",
                        help="operator list of expected configured endpoints (JSON array or one key per line); scopes deployment completeness, rejects empty/bad lists")
    parser.add_argument("--json-out", required=True, help="write the deterministic JSON report here")
    parser.add_argument("--markdown-out", help="write the Markdown summary here (default: stdout)")
    parser.add_argument("--evaluation-report", action="append",
                        help="explicit offline eval_model.py JSON report(s) that may prove verified measurements; repeatable, never a dry run")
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
