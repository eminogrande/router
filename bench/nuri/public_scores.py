#!/usr/bin/env python3
"""Compare public benchmark rankings with local skills and Auto choices, offline.

Imports dated public-score snapshots in a source-independent format, reconciles
them against a frozen catalog with the Go catalog's own identity rules, and emits
a deterministic per-domain report plus a testing priority list.

The report never writes skills, config or scores. A public leaderboard can
prioritize a local test; it cannot replace the test's result. Standard library
only; ``freeze`` additionally reads the scorer pool YAML.
"""

from __future__ import annotations

import argparse
import json
import math
import re
import sys
from collections import Counter
from datetime import date
from pathlib import Path
from typing import Any, Mapping, Optional, Sequence

SNAPSHOT_SCHEMA = "nuri-public-scores-v1"
VENDOR_REPORT_MARKER = "vendor-report-v1"
CATALOG_SCHEMA = "nuri-public-scores-catalog-v1"
EVIDENCE_SCHEMA = "nuri-local-evidence-v1"
REPORT_SCHEMA = "nuri-public-scores-report-v1"

EVIDENCE_KINDS = ("independent", "estimate", "vendor_report")
# Confidence is a label about the evidence, never about the model.
CONFIDENCE = {"independent": "medium", "estimate": "low", "vendor_report": "low"}
# Identity flags that stop a test until a human picks the build to test.
IDENTITY_REVIEW_FLAGS = frozenset(
    (
        "ambiguous_alias",
        "generic_alias",
        "variant_mismatch",
        "dated_variant",
        "incompatible_settings",
        "name_match",
        "revision_mismatch",
    )
)
# Rows carrying any of these stay listed as diagnostic leads but feed no rank,
# percentile, pairwise statistic or prior proposal.
EXCLUDED_FROM_STATS = IDENTITY_REVIEW_FLAGS | {"stale_evidence", "conflict", "settings_unknown", "invalid_score"}
SELECTION_RULE = "public_score comes from the newest comparable observation per build (then source name, then benchmark, metric and settings), never file order; every observation stays listed under public with its flags, same-label observations with a #n suffix"
TIER_ORDER = ("test_first", "test_next", "needs_review", "catalog_review", "monitor")
FLAG_HELP = {
    "unknown_build": "No catalog id resolves to this public name; nothing to test until catalogued.",
    "alias": "Matched through a rewrite stage, not by name; check the build.",
    "name_match": "The source id is unknown; matched on the display name through the catalog's rewrite rules. Confirm the build; not used for rank or priors.",
    "revision_mismatch": "The reported revision string is not part of the matched catalog id; evidence may describe another build.",
    "ambiguous_alias": "Several distinct catalog builds match; do not fold the score into any of them.",
    "generic_alias": "The matched id has dated sibling builds; the public score may describe any of them.",
    "variant_mismatch": "Reasoning/effort/other variant tokens differ between the public name and the catalog id.",
    "dated_variant": "Only a date or build number differs; evidence is for the other build.",
    "same_build_multiple_bindings": "One build behind several catalog bindings; skills stay per binding (#443).",
    "stale_evidence": "Snapshot older than --max-age-days at the report's as-of date.",
    "conflict": "Sources disagree by more than --conflict-margin points, or one study lists the build twice; excluded from ranking.",
    "duplicate_benchmark": "Another source reports the same underlying benchmark; not independent confirmation.",
    "incompatible_settings": "Sources used different harness, reasoning effort or budget; scores are not comparable.",
    "settings_unknown": "Harness, reasoning effort or budget not reported.",
    "estimate": "Source marks the figure as an estimate, not a test.",
    "vendor_report": "Self-reported by the vendor; not an independent test.",
    "invalid_score": "Score missing, non-finite or outside the declared scale; excluded from ranking.",
    "not_in_pool": "In the catalog but not in the scorer pool; add it before a local test.",
    "missing_public_score": "Eligible locally with no public evidence for this domain; stays available.",
    "pool_id_not_in_catalog": "Pool id absent from the frozen catalog dump.",
}
SETTING_FIELDS = ("harness", "reasoning_effort", "budget")

# Port of internal/router/catalog/model_id_rules.go (ModelIDCandidateStages). The
# parity test compares every frozen catalog id with the Go dump; re-dump and fix
# this when the Go rules change. ponytail: a port so the report needs no toolchain.
_CANDIDATE_STAGES = (
    (),
    ((r"^[^/]*/", ""),),
    (
        (r"[ \t\n\v\f\r]*\([^)]*\)$", ""),
        (r"[ \t\n\v\f\r]+", "-"),
        (r"^cursor-", ""),
        (r"^([a-z0-9-]+\.|)anthropic\.", ""),
        (r"-v[0-9]+(:[0-9]+|)$", ""),
        (r"(\[[^\]]*\]|-1m)$", ""),
    ),
    ((r":[a-z-]+$", ""),),
    ((r"-fast$", ""),),
    ((r"(-thinking|)(-(extra-high|xhigh|high|medium|low|max|none)|)(-thinking|)$", ""),),
    (
        (r"(-|@)20[0-9]{6}$", ""),
        (r"-20[0-9]{2}-[0-9]{2}-[0-9]{2}$", ""),
        (r"^(deepseek)-(.*)-0731$", r"\1-\2"),
    ),
    ((r"-(codex|review)$", ""), (r"-20[0-9]{2}-[0-9]{2}-[0-9]{2}$", "")),
    (
        (r"^(claude-[a-z]+-[0-9]+)\.([0-9]+)$", r"\1-\2"),
        (r"^claude-([0-9]+)\.([0-9]+)-([a-z]+)$", r"claude-\3-\1-\2"),
        (r"^claude-([0-9]+)-([a-z]+)$", r"claude-\2-\1"),
    ),
)
_TRIM = " \t\n\v\f\r"
_REMOVE = "\u200b"


class InputError(ValueError):
    """A fixture or argument is malformed; the message names the fix."""


def _need(condition: object, message: str) -> None:
    if not condition:
        raise InputError(message)


def _number(value: object) -> Optional[float]:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def _day(value: object) -> date:
    try:
        return date.fromisoformat(str(value)[:10])
    except ValueError as exc:
        raise InputError("not a YYYY-MM-DD date: %r" % (value,)) from exc


def model_id_candidates(raw: str) -> list[str]:
    """Return the catalog's candidate ids for ``raw``, one per rewrite stage."""
    text = raw.strip(_TRIM).replace(_REMOVE, "")
    model = "".join(chr(ord(ch) + 32) if "A" <= ch <= "Z" else ch for ch in text)
    out: list[str] = []
    for stage in _CANDIDATE_STAGES:
        for pattern, replacement in stage:
            model = re.sub(pattern, replacement, model)
        out.append(model)
    return out


# --- importers -----------------------------------------------------------------


def import_vendor_report(raw: Mapping[str, Any]) -> dict[str, Any]:
    """Normalize a vendor's own results table (``vendor-report-v1``) to the snapshot format."""
    _need(isinstance(raw, Mapping), "vendor report must be a JSON object")
    rows = raw.get("results")
    _need(isinstance(rows, list) and rows, "vendor report needs a non-empty results list")
    benchmark = str(raw.get("benchmark") or "unspecified")
    components = raw.get("components") or [benchmark]
    _need(isinstance(components, list), "vendor report components must be a list")
    entries = []
    for row in rows:
        _need(isinstance(row, Mapping) and isinstance(row.get("model"), str), "each result needs a model name")
        entries.append(
            {
                "name": row["model"],
                "model_id": row["model"],
                "revision": row.get("revision"),
                "openness": row.get("openness", "unknown"),
                "evidence": "vendor_report",
                "score": row.get("pass_rate"),
                "reported_rank": row.get("rank"),
                "harness": row.get("harness", raw.get("harness")),
                "reasoning_effort": row.get("reasoning_effort", raw.get("reasoning_effort")),
                "budget": row.get("budget", raw.get("budget")),
                "coverage": row.get("coverage"),
                "citation": raw.get("citation"),
            }
        )
    scale = [0.0, 1.0] if raw.get("scale") == "fraction" else [0.0, 100.0]
    return {
        "schema_version": SNAPSHOT_SCHEMA,
        "source": {
            "name": str(raw.get("vendor") or "vendor"),
            "url": raw.get("url"),
            "retrieved_at": raw.get("published"),
            "kind": "vendor_report",
        },
        "task": {
            "domain": str(raw.get("domain") or "coding"),
            "benchmark": benchmark,
            "components": [str(component) for component in components],
            "harness": raw.get("harness"),
        },
        "metric": {
            "name": str(raw.get("metric") or "pass rate"),
            "direction": str(raw.get("direction") or "higher"),
            "scale": scale,
        },
        "entries": entries,
    }


def load_snapshot(path: Path) -> dict[str, Any]:
    """Read one snapshot in either supported format and validate it."""
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise InputError("%s: %s" % (path.name, exc)) from exc
    _need(isinstance(raw, Mapping), "%s: snapshot must be a JSON object" % path.name)
    if raw.get("report") == VENDOR_REPORT_MARKER:
        raw = import_vendor_report(raw)
    return validate_snapshot(raw, path.name)


def validate_snapshot(snap: Mapping[str, Any], label: str = "snapshot") -> dict[str, Any]:
    _need(snap.get("schema_version") == SNAPSHOT_SCHEMA, "%s: unsupported schema_version %r" % (label, snap.get("schema_version")))
    source = snap.get("source")
    _need(isinstance(source, Mapping), "%s: source must be an object" % label)
    for key in ("name", "url", "retrieved_at", "kind"):
        _need(isinstance(source.get(key), str) and source[key], "%s: source.%s is required" % (label, key))
    _day(source["retrieved_at"])
    task = snap.get("task")
    _need(isinstance(task, Mapping) and isinstance(task.get("domain"), str) and task["domain"], "%s: task.domain is required" % label)
    _need(isinstance(task.get("benchmark"), str) and task["benchmark"], "%s: task.benchmark is required" % label)
    components = task.get("components")
    _need(isinstance(components, list) and all(isinstance(c, str) and c for c in components), "%s: task.components must list the underlying benchmarks by name" % label)
    metric = snap.get("metric")
    _need(isinstance(metric, Mapping), "%s: metric must be an object" % label)
    _need(metric.get("direction") in ("higher", "lower"), "%s: metric.direction must be higher or lower" % label)
    _need(isinstance(metric.get("name"), str) and metric["name"], "%s: metric.name must be a non-empty string" % label)
    scale = metric.get("scale")
    _need(
        isinstance(scale, list) and len(scale) == 2 and all(_number(x) is not None for x in scale) and scale[0] < scale[1],
        "%s: metric.scale must be [min, max]" % label,
    )
    entries = snap.get("entries")
    _need(isinstance(entries, list) and entries, "%s: entries must be a non-empty list" % label)
    seen = set()
    for entry in entries:
        _need(isinstance(entry, Mapping), "%s: each entry must be an object" % label)
        _need(isinstance(entry.get("name"), str) and isinstance(entry.get("model_id"), str), "%s: entry needs name and model_id" % label)
        _need(entry.get("evidence") in EVIDENCE_KINDS, "%s: %s evidence must be one of %s" % (label, entry["model_id"], EVIDENCE_KINDS))
        for key in ("openness", "revision", "citation", *SETTING_FIELDS, "coverage"):
            _need(key in entry, "%s: %s must carry %s (null when unknown)" % (label, entry["model_id"], key))
        _need(isinstance(entry.get("citation"), (str, type(None))), "%s: %s citation must be a string or null" % (label, entry["model_id"]))
        _need(
            all(entry.get(field) is None or isinstance(entry[field], (str, int, float, bool)) for field in SETTING_FIELDS),
            "%s: %s harness, reasoning_effort and budget must be scalar or null" % (label, entry["model_id"]),
        )
        key = (entry["model_id"], *(_settings_key(entry)))
        _need(key not in seen, "%s: duplicate entry for %s with the same settings" % (label, entry["model_id"]))
        seen.add(key)
    return snap


def normalized_score(entry: Mapping[str, Any], metric: Mapping[str, Any]) -> tuple[Optional[float], bool]:
    """Return (score on a 0..100 higher-is-better scale, invalid?)."""
    score = _number(entry.get("score"))
    lo, hi = metric["scale"]
    if score is None or not lo <= score <= hi:
        return None, True
    points = (score - lo) / (hi - lo) * 100.0
    return round(100.0 - points if metric["direction"] == "lower" else points, 4), False


# --- frozen inputs -------------------------------------------------------------


def load_catalog(path: Path) -> dict[str, Any]:
    try:
        catalog = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise InputError("%s: %s" % (path.name, exc)) from exc
    _need(isinstance(catalog, Mapping) and catalog.get("schema_version") == CATALOG_SCHEMA, "%s: not a %s file" % (path.name, CATALOG_SCHEMA))
    ids = catalog.get("catalog_ids")
    _need(isinstance(ids, list) and ids and all(isinstance(i, str) for i in ids), "%s: catalog_ids must be a non-empty string list" % path.name)
    pool = catalog.get("pool")
    _need(isinstance(pool, Mapping), "%s: pool must be an object" % path.name)
    for model_id, raw in pool.items():
        _need(isinstance(raw, Mapping) and isinstance(raw.get("skills", {}), Mapping), "%s: pool entry %s is malformed" % (path.name, model_id))
    return {**catalog, "file": path.name}


def load_local_evidence(path: Path) -> dict[str, Any]:
    try:
        evidence = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise InputError("%s: %s" % (path.name, exc)) from exc
    _need(isinstance(evidence, Mapping) and evidence.get("schema_version") == EVIDENCE_SCHEMA, "%s: not a %s file" % (path.name, EVIDENCE_SCHEMA))
    _need(isinstance(evidence.get("models"), Mapping), "%s: models must be an object" % path.name)
    return evidence


# --- identity ------------------------------------------------------------------


def identity_index(catalog: Mapping[str, Any]) -> tuple[dict[str, list[str]], dict[str, str]]:
    """Map every catalog candidate string to the ids producing it, plus each id's stripped form."""
    index: dict[str, set[str]] = {}
    stripped: dict[str, str] = {}
    for model_id in catalog["catalog_ids"]:
        forms = model_id_candidates(model_id)
        stripped[model_id] = forms[1] if len(forms) > 1 else forms[0]
        for form in forms:
            index.setdefault(form, set()).add(model_id)
    return {form: sorted(ids) for form, ids in index.items()}, stripped


def _first_hit(candidates: Sequence[str], index: Mapping[str, Sequence[str]]) -> tuple[Optional[int], Optional[str], list[str]]:
    for number, form in enumerate(candidates):
        hits = list(index.get(form, ()))
        if hits:
            return number, form, hits
    return None, None, []


def resolve_identity(
    model_id: str,
    name: Optional[str],
    index: Mapping[str, Sequence[str]],
    stripped: Mapping[str, str],
    revision: Optional[str] = None,
) -> dict[str, Any]:
    """Resolve a public id against the catalog and flag every reason the match may not transfer.

    The source's exact id is tried first; a display name is tried only when the id is
    unknown, and that match is flagged so the build gets confirmed. A reported revision
    must appear in every matched catalog id."""
    own = model_id_candidates(model_id)
    stage, candidate, hits = _first_hit(own, index)
    via = "id"
    if not hits and name:
        own = model_id_candidates(name)
        stage, candidate, hits = _first_hit(own, index)
        via = "name"
    if not hits:
        return {"kind": "unknown_build", "via": None, "stage": None, "candidate": None, "matches": [], "flags": ["unknown_build"]}
    flags = {"name_match"} if via == "name" else set()
    if model_id in hits:
        kind = "exact"
    elif any(match.split("/", 1)[-1] == candidate for match in hits):
        kind = "provider_qualified"
    else:
        kind = "alias"
    if len(hits) > 1:
        builds = {stripped[match] for match in hits}
        flags.add("same_build_multiple_bindings" if len(builds) == 1 else "ambiguous_alias")
    for match in hits:
        base = stripped[match]
        if any(other != match and stripped[other].startswith(base + "-") and stripped[other][len(base) + 1 :].isdigit() for other in stripped):
            flags.add("generic_alias")
    differing = set(re.split(r"[-/.]", own[1])) ^ set(re.split(r"[-/.]", stripped[hits[0]]))
    if differing:
        flags.add("dated_variant" if all(token.isdigit() for token in differing) else "variant_mismatch")
    if revision and any(not re.search(r"(?<![a-z0-9])%s(?![a-z0-9])" % re.escape(str(revision).lower()), match.lower()) for match in hits):
        flags.add("revision_mismatch")
    return {"kind": kind, "via": via, "stage": stage, "candidate": candidate, "matches": hits, "flags": sorted(flags)}


# --- comparison ----------------------------------------------------------------


def _rank(entries: Sequence[Mapping[str, Any]]) -> None:
    """Assign competition ranks (1, 1, 3) in place by normalized score, ties by id.

    Runs after every flag is known: entries excluded so far (unknown settings, stale,
    invalid, identity review) leave the group first, then a build listed twice among
    the rest is a conflicting duplicate and every copy is excluded."""
    ordered = sorted((e for e in entries if e["score"] is not None and not e["flags"] & (EXCLUDED_FROM_STATS | {"unknown_build"})), key=lambda e: (-e["score"], e["entry"]["model_id"]))
    copies = Counter(e["build"] for e in ordered)
    for entry in ordered:
        if copies[entry["build"]] > 1:
            entry["flags"].add("conflict")
    ordered = [e for e in ordered if "conflict" not in e["flags"]]
    for entry in ordered:
        entry["rank"] = 1 + sum(1 for other in ordered if other["score"] > entry["score"])
        entry["below"] = sum(1 for other in ordered if other["score"] < entry["score"])
        entry["group_size"] = len(ordered)


def _tau(pairs: Sequence[tuple[float, float]]) -> dict[str, Any]:
    """Kendall tau-a: ties count in the denominator as non-concordant."""
    concordant = discordant = 0
    for i in range(len(pairs)):
        for j in range(i + 1, len(pairs)):
            x = (pairs[i][0] - pairs[j][0]) * (pairs[i][1] - pairs[j][1])
            concordant += x > 0
            discordant += x < 0
    total = len(pairs) * (len(pairs) - 1) // 2
    return {
        "models": len(pairs),
        "pairs": total,
        "concordant": concordant,
        "discordant": discordant,
        "tau": round((concordant - discordant) / total, 4) if total else None,
    }


def _settings_key(entry: Mapping[str, Any]) -> tuple[Any, Any, Any]:
    return tuple(entry.get(field) for field in SETTING_FIELDS)


def _study_key(snap: Mapping[str, Any], entry: Mapping[str, Any]) -> tuple[str, ...]:
    """One source, date, domain, benchmark, metric and settings: the only rows a rank is defined over."""
    task, metric = snap["task"], snap["metric"]
    return (
        snap["source"]["name"],
        snap["source"]["retrieved_at"],
        task["domain"],
        str(task.get("benchmark")),
        metric["name"],
        metric["direction"],
        json.dumps(metric["scale"]),
        json.dumps(sorted(map(str, task["components"]))),
        json.dumps(_settings_key(entry)),
    )


def _grouped_tau(rows: Sequence[Mapping[str, Any]], field: str) -> dict[str, Any]:
    """Kendall tau-a over public points, computed per study; two studies never form one pair.

    With more than one study the aggregate tau is None and the per-study counts
    are summed; no pair spans two studies."""
    groups: dict[tuple[str, ...], list[tuple[float, float]]] = {}
    for row in rows:
        if _number(row[field]) is not None:
            groups.setdefault(tuple(row["public_study"]), []).append((row["public_score"], row[field]))
    per_group = [
        {"source": key[0], "retrieved_at": key[1], "benchmark": key[3], "settings": json.loads(key[8]), **_tau(pairs)}
        for key, pairs in sorted(groups.items())
    ]
    result = {name: sum(group[name] for group in per_group) for name in ("models", "pairs", "concordant", "discordant")}
    result["tau"] = per_group[0]["tau"] if len(per_group) == 1 else None
    result["groups"] = len(groups)
    result["per_group"] = per_group
    return result


def reconcile(
    snapshots: Sequence[Mapping[str, Any]],
    unavailable: Sequence[Mapping[str, str]],
    catalog: Mapping[str, Any],
    evidence: Mapping[str, Any],
    as_of: date,
    settings: Mapping[str, Any],
) -> dict[str, Any]:
    index, stripped = identity_index(catalog)
    pool = catalog["pool"]
    local = evidence.get("models") or {}

    # Flatten every public entry with its resolution, score and flags.
    flat: list[dict[str, Any]] = []
    for snap in snapshots:
        source = snap["source"]
        stale = (as_of - _day(source["retrieved_at"])).days > settings["max_age_days"]
        for entry in snap["entries"]:
            score, invalid = normalized_score(entry, snap["metric"])
            identity = resolve_identity(entry["model_id"], entry.get("name"), index, stripped, entry.get("revision"))
            flags = set(identity["flags"])
            if invalid:
                flags.add("invalid_score")
            if stale:
                flags.add("stale_evidence")
            if entry["evidence"] != "independent":
                flags.add(entry["evidence"])
            if any(entry.get(field) is None for field in SETTING_FIELDS):
                flags.add("settings_unknown")
            flat.append(
                {
                    "source": source["name"],
                    "source_kind": source["kind"],
                    "retrieved_at": source["retrieved_at"],
                    "domain": snap["task"]["domain"],
                    "components": list(snap["task"]["components"]),
                    "study": _study_key(snap, entry),
                    "build": stripped[identity["matches"][0]] if identity["matches"] else None,
                    "entry": entry,
                    "score": score,
                    "rank": None,
                    "identity": identity,
                    "flags": flags,
                }
            )

    # Cross-source checks per build key: conflicts, settings, duplicate benchmarks.
    # Observations already excluded (stale, invalid, identity review, unknown settings)
    # stay out, so they flag no valid observation and form no pair.
    groups: dict[tuple[str, str], list[dict[str, Any]]] = {}
    for item in flat:
        if item["build"] is not None and not item["flags"] & EXCLUDED_FROM_STATS:
            groups.setdefault((item["domain"], item["build"]), []).append(item)
    cross_source = []
    for (domain, key), items in sorted(groups.items()):
        for i, first in enumerate(items):
            for second in items[i + 1 :]:
                # Scores are compared only within one benchmark: different studies,
                # dates or sources never form a pair.
                shared = sorted(set(first["components"]) & set(second["components"]))
                if first["source"] == second["source"] or not (shared or first["study"][3] == second["study"][3]):
                    continue
                record = {"domain": domain, "build": key, "sources": sorted((first["source"], second["source"]))}
                record["retrieved_at"] = {e["source"]: e["retrieved_at"] for e in (first, second)}
                record["settings"] = {e["source"]: dict(zip(SETTING_FIELDS, _settings_key(e["entry"]))) for e in (first, second)}
                record["shared_components"] = shared
                # ponytail: undeclared components cannot show independence.
                record["independent"] = None if not first["components"] or not second["components"] else not shared
                if shared:
                    first["flags"].add("duplicate_benchmark")
                    second["flags"].add("duplicate_benchmark")
                if _settings_key(first["entry"]) != _settings_key(second["entry"]) and all(
                    a is not None and b is not None for a, b in zip(_settings_key(first["entry"]), _settings_key(second["entry"]))
                ):
                    first["flags"].add("incompatible_settings")
                    second["flags"].add("incompatible_settings")
                    record["settings_conflict"] = True
                # A difference needs one benchmark: same name, components, metric and
                # scale. Shared components alone stay a diagnostic, never a pair.
                record["comparable"] = first["study"][3:8] == second["study"][3:8] and not record.get("settings_conflict")
                if record["comparable"]:
                    record["scores"] = {first["source"]: first["score"], second["source"]: second["score"]}
                    record["difference"] = round(abs(first["score"] - second["score"]), 4)
                    if record["difference"] > settings["conflict_margin"]:
                        first["flags"].add("conflict")
                        second["flags"].add("conflict")
                        record["conflict"] = True
                cross_source.append(record)

    # Ranks within one study, after every flag above is known.
    by_study: dict[tuple[str, ...], list[dict[str, Any]]] = {}
    for item in flat:
        by_study.setdefault(item["study"], []).append(item)
    for entries in by_study.values():
        _rank(entries)

    # Rows per domain: every pool model stays listed even with no public evidence.
    # Pool skill keys that are not overall summaries are domains.
    domains = sorted(
        {item["domain"] for item in flat}
        | {d for raw in pool.values() for d in raw.get("skills", {}) if not d.startswith("overall_")}
        | {d for raw in local.values() for d in raw.get("domains", {})}
    )
    per_model: dict[str, dict[str, list[dict[str, Any]]]] = {}
    unknown_builds = []
    for item in flat:
        if item["identity"]["kind"] == "unknown_build":
            unknown_builds.append(item)
            continue
        for match in item["identity"]["matches"]:
            per_model.setdefault(match, {}).setdefault(item["domain"], []).append(item)
    unknown_builds.sort(key=lambda e: (e["domain"], e["source"], e["entry"]["model_id"]))

    domain_reports = {}
    for domain in domains:
        rows = []
        for model_id in sorted(set(pool) | set(per_model)):
            in_pool = model_id in pool
            raw = pool.get(model_id, {})
            skills = raw.get("skills", {})
            skill = _number(skills.get(domain))
            items = per_model.get(model_id, {}).get(domain, [])
            # One usable observation per build: newest, then source and study. Never file order.
            usable = [e for e in items if e["score"] is not None and e["rank"] is not None and not e["flags"] & EXCLUDED_FROM_STATS]
            chosen = min(usable, key=lambda e: (-int(e["retrieved_at"].replace("-", "")[:8]), e["source"], e["study"]), default=None)
            # Excluded observations stay under `public` with their flags; they do not taint the build.
            flags = set()
            for item in usable or items:
                flags |= set(item["flags"])
            if in_pool and not items:
                flags.add("missing_public_score")
            if not in_pool:
                flags.add("not_in_pool")
            if in_pool and model_id not in stripped:
                flags.add("pool_id_not_in_catalog")
            local_row = (local.get(model_id) or {}).get("domains", {}).get(domain, {})
            verified = local_row.get("verified_outcomes") or {}
            public = {}
            labels: dict[str, int] = {}
            for item in sorted(items, key=lambda e: (e["source"], e["retrieved_at"], e["study"], e["entry"]["model_id"])):
                # Several studies of one source keep separate keys; a tie on source, date and
                # benchmark (differing settings) gets a #n suffix in sorted order. None overwrites another.
                label = item["source"] if sum(1 for e in items if e["source"] == item["source"]) == 1 else "%s (%s, %s)" % (item["source"], item["retrieved_at"], item["study"][3])
                labels[label] = labels.get(label, 0) + 1
                if labels[label] > 1:
                    label = "%s #%d" % (label, labels[label])
                public[label] = {
                    "score": item["score"],
                    "rank": item["rank"],
                    "flags": sorted(item["flags"]),
                    "evidence": item["entry"]["evidence"],
                    "confidence": CONFIDENCE[item["entry"]["evidence"]],
                    "revision": item["entry"].get("revision"),
                    "settings": {field: item["entry"].get(field) for field in SETTING_FIELDS},
                }
            rows.append(
                {
                    "model_id": model_id,
                    "in_pool": in_pool,
                    "enabled": raw.get("enabled") if in_pool else None,
                    "binding": (local.get(model_id) or {}).get("binding"),
                    "public": public,
                    "public_score": chosen["score"] if chosen else None,
                    "public_rank": chosen["rank"] if chosen else None,
                    "public_source": chosen["source"] if chosen else None,
                    "public_study": list(chosen["study"]) if chosen else None,
                    "public_percentile": round(chosen["below"] / chosen["group_size"], 4) if chosen else None,
                    "public_identity": chosen["identity"] if chosen else None,
                    "local_skill": skill,
                    # Numeric pool skills are provisional until a verified offline report exists
                    # (docs/NURI-MODEL-COVERAGE.md); absent skills use the scorer's tier default.
                    "local_provenance": "measured" if verified.get("graded") else "provisional" if skill is not None else "default" if in_pool else "unknown",
                    "eligible": local_row.get("eligible"),
                    "fresh_selections": local_row.get("fresh_selections"),
                    "sticky_repeats": local_row.get("sticky_repeats"),
                    "verified_graded": verified.get("graded"),
                    "verified_mean_quality": _number(verified.get("mean_quality")),
                    "flags": sorted(flags),
                }
            )
        scored = [r for r in rows if r["public_score"] is not None]
        skill_vs_verified = [(r["local_skill"], r["verified_mean_quality"]) for r in rows if r["local_skill"] is not None and r["verified_mean_quality"] is not None]
        domain_reports[domain] = {
            "rows": rows,
            "pairwise": {
                "public_score_vs_local_skill": _grouped_tau(scored, "local_skill"),
                "public_score_vs_fresh_selections": _grouped_tau(scored, "fresh_selections"),
                "local_skill_vs_verified_quality": _tau(skill_vs_verified),
                "note": "Kendall tau-a within one study (source, date, benchmark, metric, settings); with several studies the aggregate tau is null and per_group counts instead. Public points are not local probabilities and selection frequency is not correctness; a disagreement is a question, not a verdict.",
            },
            "cross_source": [r for r in cross_source if r["domain"] == domain],
        }

    priority, proposals = _priority(domain_reports, settings)
    return {
        "schema_version": REPORT_SCHEMA,
        "as_of": as_of.isoformat(),
        "settings": dict(settings),
        "selection_rule": SELECTION_RULE,
        "inputs": {
            "snapshots": [
                {
                    "name": snap["source"]["name"],
                    "url": snap["source"]["url"],
                    "kind": snap["source"]["kind"],
                    "retrieved_at": snap["source"]["retrieved_at"],
                    "domain": snap["task"]["domain"],
                    "benchmark": snap["task"]["benchmark"],
                    "components": list(snap["task"]["components"]),
                    "entries": len(snap["entries"]),
                }
                for snap in snapshots
            ],
            "unavailable": sorted(unavailable, key=lambda u: (u["source"], u["file"])),
            "catalog": {
                "file": catalog.get("file", "catalog_frozen.json"),
                "frozen_at": catalog.get("frozen_at"),
                "router_commit": catalog.get("router_commit"),
                "catalog_ids": len(catalog["catalog_ids"]),
                "pool_models": len(pool),
            },
            "local_evidence": {"provenance": evidence.get("provenance"), "as_of": evidence.get("as_of"), "models": len(local)},
        },
        "eligible_routes": {
            "pool_models": len(pool),
            "enabled": sum(1 for raw in pool.values() if raw.get("enabled") is not False),
            "hidden_by_this_report": 0,
            "note": "Eligibility is Go's decision. This report lists every pool model in every domain and removes none.",
        },
        "flag_help": FLAG_HELP,
        "domains": domain_reports,
        "unknown_builds": [
            {
                "domain": item["domain"],
                "source": item["source"],
                "model_id": item["entry"]["model_id"],
                "name": item["entry"]["name"],
                "score": item["score"],
                "flags": sorted(item["flags"]),
            }
            for item in unknown_builds
        ],
        "priority": priority,
        "proposals": proposals,
        "proposal_policy": "Rank-based starting priors are UNVALIDATED. Compare any prior with the current defaults on unseen tasks (#436, bench/nuri/eval_model.py) before adoption. This tool writes nothing but its own report.",
    }


def _priority(domain_reports: Mapping[str, Any], settings: Mapping[str, Any]) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Rank matched models for local testing. Deterministic: tier, public rank, domain, id."""
    items = []
    for domain, report in domain_reports.items():
        for row in report["rows"]:
            rank = row["public_rank"]
            flags = set(row["flags"])
            review = sorted(flags & IDENTITY_REVIEW_FLAGS)
            if review:
                tier, reason = "needs_review", "resolve identity first: " + ", ".join(review)
            elif rank is None:
                if row["in_pool"] and row["local_provenance"] == "measured":
                    continue
                # A public model outside the pool stays in the queue even unranked (unknown settings).
                tier, reason = "catalog_review", (
                    "public %s score not ranked (%s); catalogue and add to the pool before testing" % (domain, ", ".join(row["flags"]) or "no usable source")
                    if not row["in_pool"]
                    else "no public %s score; local evidence is %s" % (domain, row["local_provenance"])
                )
            elif not row["in_pool"]:
                tier, reason = "test_first", "publicly ranked, not in the scorer pool; add before testing"
            elif rank <= settings["top_rank"] and row["local_provenance"] == "default":
                tier, reason = "test_first", "public rank %d, no local %s skill" % (rank, domain)
            elif rank <= settings["top_rank"]:
                tier, reason = "test_next", "public rank %d, local %s evidence is %s" % (rank, domain, row["local_provenance"])
            else:
                tier, reason = "monitor", "ranked outside the top %d" % settings["top_rank"]
            items.append(
                {
                    "tier": tier,
                    "domain": domain,
                    "public_rank": rank,
                    "public_source": row["public_source"],
                    "public_score": row["public_score"],
                    "public_percentile": row["public_percentile"],
                    "model_id": row["model_id"],
                    "local_skill": row["local_skill"],
                    "local_provenance": row["local_provenance"],
                    "fresh_selections": row["fresh_selections"],
                    "verified_graded": row["verified_graded"],
                    "reason": reason,
                    "flags": row["flags"],
                }
            )
    items.sort(key=lambda i: (TIER_ORDER.index(i["tier"]), i["public_rank"] if i["public_rank"] is not None else 10**9, i["domain"], i["model_id"]))
    proposals = [
        {
            "domain": i["domain"],
            "model_id": i["model_id"],
            "proposed_starting_skill": i["public_percentile"],
            "public_source": i["public_source"],
            "current_default": "scorer tier default (not read here)",
            "adopt": False,
            "requires": "holdout comparison against current defaults on unseen tasks before any change",
        }
        for i in items
        if i["tier"] == "test_first" and i["local_provenance"] == "default"
    ]
    return items, proposals


# --- output --------------------------------------------------------------------


def _fmt(value: Any, digits: int = 1) -> str:
    if value is None:
        return "–"
    if isinstance(value, float):
        return ("%." + str(digits) + "f") % value
    return str(value)


def render_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        "# Public scores vs local skills (%s)" % report["as_of"],
        "",
        "Offline comparison of public benchmark rankings with the scorer pool's local skills and replay choices. "
        "Public points are not local probabilities; selection frequency is not correctness. A high public rank with few "
        "selections asks for a local test, never a forced win. Nothing here writes skills, config or scores.",
        "",
        "## Inputs",
        "",
        "| Source | Kind | Retrieved | Domain | Benchmark | Entries |",
        "| --- | --- | --- | --- | --- | ---: |",
    ]
    for snap in report["inputs"]["snapshots"]:
        lines.append("| [%s](%s) | %s | %s | %s | %s (%s) | %d |" % (snap["name"], snap["url"], snap["kind"], snap["retrieved_at"], snap["domain"], snap["benchmark"], ", ".join(snap["components"]) or "none declared", snap["entries"]))
    catalog = report["inputs"]["catalog"]
    lines += [
        "",
        "Frozen catalog `%s` (%s ids, %d pool models, router %s, frozen %s); local evidence `%s` as of %s."
        % (catalog["file"], catalog["catalog_ids"], catalog["pool_models"], catalog["router_commit"], catalog["frozen_at"], report["inputs"]["local_evidence"]["provenance"], report["inputs"]["local_evidence"]["as_of"]),
    ]
    if report["inputs"]["unavailable"]:
        lines += ["", "**Unavailable sources** (listed, not guessed): " + "; ".join("%s: %s" % (u["source"], u["error"]) for u in report["inputs"]["unavailable"])]
    lines += ["", "Settings: top rank ≤ %d, staleness > %d days, conflict margin > %s points. All %d pool models remain listed in every domain; none is hidden."
              % (report["settings"]["top_rank"], report["settings"]["max_age_days"], report["settings"]["conflict_margin"], report["eligible_routes"]["pool_models"])]
    for domain, domain_report in report["domains"].items():
        lines += ["", "## Domain: %s" % domain, "", "| Model | Public score (source) | Rank | Local skill | Eligible | Fresh sel | Sticky | Verified | Flags |", "| --- | --- | ---: | --- | ---: | ---: | ---: | --- | --- |"]
        for row in domain_report["rows"]:
            verified = "–" if row["verified_graded"] is None else "n=%s, %s" % (row["verified_graded"], _fmt(row["verified_mean_quality"], 2))
            skill = _fmt(row["local_skill"], 3) if row["local_skill"] is not None else "default"
            if not row["in_pool"]:
                skill = "not in pool"
            lines.append(
                "| `%s` | %s | %s | %s (%s) | %s | %s | %s | %s | %s |"
                % (
                    row["model_id"],
                _fmt(row["public_score"]) + (" (%s)" % row["public_source"] if row["public_source"] else ""),
                row["public_rank"] if row["public_rank"] is not None else "–",
                skill,
                row["local_provenance"],
                _fmt(row["eligible"], 0),
                _fmt(row["fresh_selections"], 0),
                _fmt(row["sticky_repeats"], 0),
                verified,
                ", ".join(row["flags"]) or "–",
                )
            )
        pairwise = domain_report["pairwise"]
        lines += ["", "Pairwise agreement (Kendall tau-a within one study): public vs local skill %s (n=%s models); public vs fresh selections %s (n=%s); local skill vs verified quality %s (n=%s)."
                  % (_fmt(pairwise["public_score_vs_local_skill"]["tau"], 2), pairwise["public_score_vs_local_skill"]["models"], _fmt(pairwise["public_score_vs_fresh_selections"]["tau"], 2), pairwise["public_score_vs_fresh_selections"]["models"], _fmt(pairwise["local_skill_vs_verified_quality"]["tau"], 2), pairwise["local_skill_vs_verified_quality"]["models"])]
        for group in pairwise["public_score_vs_local_skill"]["per_group"]:
            lines.append("- Study %s (%s, %s): public vs local skill tau %s, n=%s models, %s pairs" % (group["source"], group["retrieved_at"], group["benchmark"], _fmt(group["tau"], 2), group["models"], group["pairs"]))
        for record in domain_report["cross_source"]:
            independence = "independent" if record["independent"] else "not independent, share %s" % ", ".join(record["shared_components"]) if record["independent"] is False else "independence unknown, components not declared"
            lines.append("- Sources %s on `%s`: %s, %s" % (" vs ".join(record["sources"]), record["build"], ("differ by %s points" % _fmt(record["difference"])) if "difference" in record else "not comparable (settings or benchmark differ)", independence))
    if report["unknown_builds"]:
        lines += ["", "## Unknown builds", "", "| Source | Public name | Domain | Score | Flags |", "| --- | --- | --- | ---: | --- |"]
        for item in report["unknown_builds"]:
            lines.append("| %s | %s (`%s`) | %s | %s | %s |" % (item["source"], item["name"], item["model_id"], item["domain"], _fmt(item["score"]), ", ".join(item["flags"]) or "–"))
    lines += ["", "## Testing priority", "", "| Tier | Domain | Model | Public rank | Local | Reason |", "| --- | --- | --- | ---: | --- | --- |"]
    for item in report["priority"][:25]:
        rank = "\u2013" if item["public_rank"] is None else "%d (%s)" % (item["public_rank"], item["public_source"])
        lines.append("| %s | %s | `%s` | %s | %s (%s) | %s |" % (item["tier"], item["domain"], item["model_id"], rank, _fmt(item["local_skill"], 3) if item["local_skill"] is not None else "default", item["local_provenance"], item["reason"]))
    lines += ["", "%d proposals for an unvalidated rank-based starting prior; none is adopted (`adopt: false`). Compare on unseen tasks (#436) before any change." % len(report["proposals"]), ""]
    return "\n".join(lines)


def write_report(report: Mapping[str, Any], out: Path) -> list[str]:
    out.mkdir(parents=True, exist_ok=True)
    written = []
    for name, text in (
        ("report.json", json.dumps(report, sort_keys=True, indent=2) + "\n"),
        ("report.md", render_markdown(report)),
        ("priority.json", json.dumps({"as_of": report["as_of"], "priority": report["priority"], "proposals": report["proposals"], "policy": report["proposal_policy"]}, sort_keys=True, indent=2) + "\n"),
    ):
        (out / name).write_text(text, encoding="utf-8")
        written.append(name)
    return written


# --- freeze --------------------------------------------------------------------


def freeze(catalog_dump: Path, pool_path: Path, out: Path, frozen_at: str, router_commit: str) -> dict[str, Any]:
    """Write the frozen catalog fixture from a Go id/candidate dump plus the scorer pool YAML."""
    import hashlib

    import yaml  # only the freeze step needs the pool format

    dump = json.loads(catalog_dump.read_text(encoding="utf-8"))
    _need(isinstance(dump.get("catalog_ids"), list) and isinstance(dump.get("identity_candidates"), Mapping), "catalog dump is malformed")
    for model_id in dump["catalog_ids"]:
        _need(model_id_candidates(model_id) == list(dump["identity_candidates"][model_id]), "identity rule port drifted from Go for %s; fix _CANDIDATE_STAGES" % model_id)
    pool_raw = yaml.safe_load(pool_path.read_text(encoding="utf-8")) or {}
    models = pool_raw.get("models") or {}
    _need(isinstance(models, Mapping) and models, "pool config has no models")
    pool = {}
    for model_id, raw in sorted(models.items()):
        _need(isinstance(raw, Mapping), "pool entry %s is malformed" % model_id)
        skills = {d: v for d, v in (raw.get("skills") or {}).items() if _number(v) is not None}
        pool[model_id] = {
            "enabled": raw.get("enabled", True),
            "provider": raw.get("provider"),
            "tier": raw.get("tier"),
            "capability": _number(raw.get("capability")),
            "difficulty_center": _number(raw.get("difficulty_center")),
            "speed_score": _number(raw.get("speed_score")),
            "refusal_only": bool(raw.get("refusal_only", False)),
            "skills": skills,
        }
    frozen = {
        "schema_version": CATALOG_SCHEMA,
        "frozen_at": frozen_at,
        "router_commit": router_commit,
        "catalog_ids": sorted(dump["catalog_ids"]),
        "pool_source": "config/nuri-models.yaml",
        "pool_sha256": hashlib.sha256(pool_path.read_bytes()).hexdigest(),
        "pool": pool,
    }
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(frozen, sort_keys=True, indent=2) + "\n", encoding="utf-8")
    return frozen


# --- cli -----------------------------------------------------------------------


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    report = sub.add_parser("report", help="compare snapshots with the frozen catalog and pool")
    report.add_argument("--snapshot", action="append", default=[], required=True, type=Path, help="dated snapshot; format auto-detected")
    report.add_argument("--catalog", required=True, type=Path)
    report.add_argument("--local-evidence", required=True, type=Path)
    report.add_argument("--out", required=True, type=Path, help="directory for report.json, report.md, priority.json")
    report.add_argument("--as-of", help="report date (default: newest snapshot date)")
    report.add_argument("--max-age-days", type=int, default=90)
    report.add_argument("--conflict-margin", type=float, default=5.0)
    report.add_argument("--top-rank", type=int, default=10)
    frz = sub.add_parser("freeze", help="write the frozen catalog fixture from a Go dump and the pool YAML")
    frz.add_argument("--catalog-dump", required=True, type=Path)
    frz.add_argument("--pool", required=True, type=Path)
    frz.add_argument("--out", required=True, type=Path)
    frz.add_argument("--frozen-at", required=True)
    frz.add_argument("--router-commit", required=True)
    args = parser.parse_args(argv)

    if args.command == "freeze":
        try:
            frozen = freeze(args.catalog_dump, args.pool, args.out, args.frozen_at, args.router_commit)
        except (OSError, InputError, json.JSONDecodeError) as exc:
            print("freeze failed: %s" % exc, file=sys.stderr)
            return 2
        print(json.dumps({"frozen": args.out.name, "catalog_ids": len(frozen["catalog_ids"]), "pool_models": len(frozen["pool"])}))
        return 0

    if args.command == "report":
        try:
            if args.as_of:
                _day(args.as_of)
        except InputError as exc:
            print("--as-of: %s" % exc, file=sys.stderr)
            return 2
    if (args.out / "nuri-models.yaml").exists():
        print("refusing --out: it holds the scorer pool config; the report never writes there", file=sys.stderr)
        return 2
    try:
        catalog = load_catalog(args.catalog)
        evidence = load_local_evidence(args.local_evidence)
    except InputError as exc:
        print("fatal: %s" % exc, file=sys.stderr)
        return 2
    snapshots, unavailable = [], []
    for path in args.snapshot:
        try:
            snapshots.append(load_snapshot(path))
        except InputError as exc:
            unavailable.append({"file": path.name, "source": path.stem, "error": str(exc)})
    if snapshots:
        as_of = _day(args.as_of) if args.as_of else max(_day(s["source"]["retrieved_at"]) for s in snapshots)
    else:
        as_of = _day(args.as_of) if args.as_of else date.today()
    settings = {"max_age_days": args.max_age_days, "conflict_margin": args.conflict_margin, "top_rank": args.top_rank}
    report_ = reconcile(snapshots, unavailable, catalog, evidence, as_of, settings)
    written = write_report(report_, args.out)
    print(json.dumps({"as_of": as_of.isoformat(), "written": written, "priority": {t: sum(1 for i in report_["priority"] if i["tier"] == t) for t in TIER_ORDER}, "unavailable": len(unavailable)}, sort_keys=True))
    return 3 if unavailable else 0


if __name__ == "__main__":
    raise SystemExit(main())
