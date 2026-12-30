#!/usr/bin/env python3
"""Offline, read-only step 4 of the model refresh: per-binding probe plan and
evidence verification (#382).

Catalog presence, a successful listing and a usable inference route are three
different claims. This tool takes the coverage report that
``scripts/nuri_model_coverage.py --endpoint-names`` wrote (the #375 snapshot)
and, for every offer that names a binding, emits one row keyed by the binding's
wire identity ``<provider>/<upstream id>``. It never calls a provider, never
edits the catalog or the pool and never reads request or response content.

Without ``--samples`` the output is a dry-run plan: every row is ``planned`` with
``verified_served: null``. A plan is never evidence; it can never report a
binding as served, unavailable or successful.

With ``--samples`` it verifies observation records written by some authorized
collector (none exists yet; see docs/NURI-BINDING-PROBE.md for the record
shape). Per binding, the latest record decides and earlier records are kept as
history. ``verified_served`` equals the requested binding string only when the
record proves the same provider served the same wire model id, or served a
different response id that a provider-scoped, operator-supplied build and
settings attestation ties to exactly that requested id (#420, #454). A wire name that
merely looks equivalent (``hf:x`` for ``x``, a folded id, an omitted build
suffix) is never inferred equal: the row says ``identity_mismatch``, keeps the
raw requested and observed ids and stays unverified. No suffix is stripped and
no model name is special-cased. Another provider answering is a ``fallback``:
a known rescue, not evidence for this binding.

The deployment scope is the coverage report's top-level ``offers`` only;
``global_only.offers`` never become probe targets or ``not_planned`` entries.

Results (one per binding):
  planned, served, unavailable, timeout, capacity, credential, entitlement,
  incompatible_request, empty_answer, fallback, identity_mismatch,
  missing_attribution, conflicting, stale, wrong_snapshot, invalid_record, no_sample

A report is ``complete`` only when every planned binding has a fresh record
that proves the exact identity. Any other row, any problem, an empty scope or
an incomplete coverage report means not complete. The listing is context only:
without a record a binding is ``no_sample`` whatever the listing says.

Only fixed vocabulary, sanitized timestamps and validated identity strings reach
a report; free text, nested values and malformed timestamps in a record never do.

Exit codes: 0 plan written, or every binding verified served; 2 evidence is
not complete (report still written); 1 input or usage error (``--help`` is 0).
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
from typing import Any, Dict, List, Optional, Sequence, Tuple

SCHEMA = "nuri-binding-evidence-v1"
COVERAGE_SCHEMA = "nuri-model-coverage-v1"
DEFAULT_MAX_AGE_HOURS = 24.0
RESULTS = (
    "planned", "served", "unavailable", "timeout", "capacity", "credential", "entitlement",
    "incompatible_request", "empty_answer", "fallback", "identity_mismatch", "missing_attribution",
    "conflicting", "stale", "wrong_snapshot", "invalid_record", "no_sample",
)
# Results a single record can name; the rest are decided across records.
RECORD_RESULTS = {"unavailable", "timeout", "capacity", "credential", "entitlement", "incompatible_request", "empty_answer"}
STATUS_RESULTS: Tuple[Tuple[Tuple[int, ...], str], ...] = (
    ((0,), "timeout"),
    ((401, 403), "credential"),
    ((402,), "entitlement"),
    ((404, 410), "unavailable"),
    ((429, 500, 502, 503, 504, 529), "capacity"),
)
# Reason strings are fixed vocabulary; sample free text never reaches a report.
REASONS = {
    "planned": "dry run: no observation, nothing was called",
    "served": "same provider served the requested wire model id",
    "alias_served": "same provider served a response id tied to the requested wire model id by an operator-supplied trusted build and settings attestation",
    "unavailable": "endpoint does not know the model",
    "timeout": "no response before the deadline",
    "capacity": "endpoint refused for capacity or overloaded",
    "credential": "endpoint rejected the credential",
    "entitlement": "endpoint requires payment or an entitlement",
    "incompatible_request": "endpoint rejected the request shape",
    "empty_answer": "http 200 without an explicit empty:false, or with a recorded error",
    "fallback": "a known rescue answered (another provider, or an explicit failover_used flag); not evidence for this binding",
    "identity_mismatch": "same provider returned a different response id; not proven to be the requested model, a namespace alias or a substitution",
    "missing_attribution": "http 200 without a recorded serving identity",
    "conflicting": "latest records disagree",
    "conflicting_proofs": "trusted attestations for this pair disagree",
    "stale": "record is missing a time, in the future or older than the limit",
    "wrong_snapshot": "record names a different discovery snapshot",
    "invalid_record": "record is malformed, flagged dry run or skipped, or names an unknown error class",
    "no_sample": "no observation for this binding",
}
PROBLEM_REASONS = {
    "unusable_record": "record names no usable binding",
    "unplanned_sample": "record names a binding the coverage report does not plan",
}


class InputError(Exception):
    """An input exists but is not the document this step needs."""


def parse_time(value: Any) -> Optional[datetime]:
    if not isinstance(value, str) or not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    return parsed if parsed.tzinfo else parsed.replace(tzinfo=timezone.utc)


def clean_time(value: Any) -> Optional[str]:
    """A timestamp only when it is a string that parses; nested or free text never reaches a report."""
    return value if isinstance(value, str) and parse_time(value) else None


def text(value: Any) -> Optional[str]:
    """A nonempty string or None; objects, arrays and blanks are never copied."""
    return value if isinstance(value, str) and value.strip() else None


def build_token(value: Any) -> Optional[str]:
    """A build id is a bounded safe token: [A-Za-z0-9._:-]{1,128}; anything else is None, never echoed."""
    return value if isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9._:-]{1,128}", value) else None


def sha256_hex(value: Any) -> Optional[str]:
    """A settings digest is exactly 64 lowercase hex characters; anything else is None, never echoed."""
    return value if isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value) else None


def record_claims(sample: Dict[str, Any]) -> List[Tuple[str, Any]]:
    """Every build id and settings digest the record itself attributes to the served response."""
    claims: List[Tuple[str, Any]] = []
    for source in (sample.get("attestation"), sample.get("served")):
        if isinstance(source, dict):
            for key in ("build_id", "settings_sha256"):
                if key in source:
                    claims.append((key, source[key]))
    return claims


def proof_identity(proof: Any) -> Optional[Tuple[str, str, str, str, str]]:
    """The clean identity of one trusted proof, or None when it is not a well-formed proof.

    Nothing from a malformed proof is ever echoed into a report.
    """
    if not isinstance(proof, dict) or proof.get("verified") is not True:
        return None
    provider = text(proof.get("provider"))
    requested_model = text(proof.get("requested_model"))
    observed_model = text(proof.get("observed_model"))
    build = build_token(proof.get("build_id"))
    settings = sha256_hex(proof.get("settings_sha256"))
    if not (provider and requested_model and observed_model and build and settings):
        return None
    return provider, requested_model, observed_model, build, settings


def failover_used(sample: Dict[str, Any]) -> Optional[bool]:
    """``failover_used``: None when absent, a bool when valid, False for a malformed flag (the record is invalid).

    True means a known rescue, even on the same provider: never credit alias or direct identity.
    """
    flag = sample.get("failover_used")
    if flag is None:
        return None
    return flag if type(flag) is bool else False


def invalid_failover_flag(sample: Dict[str, Any]) -> bool:
    return "failover_used" in sample and type(sample["failover_used"]) is not bool


def observed_identity(sample: Any) -> Dict[str, Optional[str]]:
    served = sample.get("served") if isinstance(sample, dict) and isinstance(sample.get("served"), dict) else None
    return {"provider": text(served.get("provider")) if served else None, "model": text(served.get("model")) if served else None}


def alias_evidence(proofs: Sequence[Any], requested: Dict[str, str], observed: Dict[str, Optional[str]],
                   sample: Dict[str, Any]) -> Tuple[Optional[Dict[str, str]], Optional[str]]:
    """Trusted alias proof for one exact requested/observed pair, or (None, None).

    ``proofs`` are operator-supplied attestations (``--attestations``), never a field of the
    untrusted sample. A proof must name the exact provider, requested id and observed id, carry a
    bounded build id and a 64-hex settings digest, and agree with every build id and digest the
    record attributes to the served response. Conflicting trusted proofs fail closed.

    Returns (evidence, reason). ``reason`` is set when the row must not be served.
    """
    identities = [proof_identity(p) for p in proofs]
    named = [i for i in identities if i and (i[0], i[1], i[2]) == (requested["provider"], requested["model"], observed["model"])]
    malformed = [p for p, i in zip(proofs, identities) if i is None and isinstance(p, dict)
                 and (text(p.get("provider")), text(p.get("requested_model")), text(p.get("observed_model"))) ==
                 (requested["provider"], requested["model"], observed["model"])]
    if malformed:
        # A malformed proof for this exact pair is a failed proof, never silently ignored.
        return None, "identity_mismatch"
    if not named:
        return None, "identity_mismatch"
    distinct = {(i[3], i[4]) for i in named}
    if len(distinct) > 1:
        # Two trusted proofs that disagree leave no winner.
        return None, "conflicting_proofs"
    build, settings = next(iter(distinct))
    for key, raw in record_claims(sample):
        clean = build_token(raw) if key == "build_id" else sha256_hex(raw)
        if clean is None or clean != (build if key == "build_id" else settings):
            # The record attributes a different (or unreadable) build or digest: reject the proof.
            return None, "identity_mismatch"
    return {"build_id": build, "settings_sha256": settings}, None


def iso_utc(moment: datetime) -> str:
    """UTC with a Z suffix, keeping fractional seconds."""
    return moment.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def same_file(a: Path, b: Path) -> bool:
    """Same resolved path, or the same inode (a hard link); a missing file aliases nothing."""
    try:
        return a.samefile(b)
    except OSError:
        return False


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def now_iso() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


# --- plan ------------------------------------------------------------------

def load_coverage(path: Path) -> Dict[str, Any]:
    doc = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(doc, dict) or doc.get("schema_version") != COVERAGE_SCHEMA:
        raise InputError("expected %s JSON from scripts/nuri_model_coverage.py" % COVERAGE_SCHEMA)
    rows = doc.get("offers")
    if not isinstance(rows, list) or not all(isinstance(row, dict) for row in rows):
        raise InputError("coverage report has no offers list")
    if doc.get("complete") is not True or doc.get("problems") != []:
        raise InputError("coverage report is incomplete or has problems; fix the #403 run first")
    # Only top-level offers are the deployment scope; global_only.offers are never targets.
    for row in rows:
        if row.get("binding") in (None, ""):
            continue
        if any(not isinstance(row.get(k), str) or not row[k].strip() for k in ("provider", "binding")):
            raise InputError("invalid binding or provider name; regenerate the coverage with --endpoint-names")
    if not any(row.get("binding") for row in rows):
        raise InputError("coverage report has no probe targets")
    inputs = doc.get("inputs")
    digest = inputs.get("findings_sha256") if isinstance(inputs, dict) else None
    if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise InputError("coverage report has no valid findings hash")
    return {"rows": rows, "findings_sha256": digest, "problems": []}


def plan(coverage: Dict[str, Any], generated_at: str) -> Dict[str, Any]:
    """One row per wire identity; offers folded into a binding share that row."""
    bindings: Dict[str, Dict[str, Any]] = {}
    skipped: List[Dict[str, Any]] = []
    for row in coverage["rows"]:
        binding_id = "%s/%s" % (row.get("provider"), row["binding"]) if row.get("binding") and row.get("provider") else ""
        if not binding_id:
            skipped.append({"endpoint": row.get("endpoint"), "upstream_id": row.get("upstream_id"),
                            "outcome": row.get("outcome"), "reason": row.get("reason", "")})
            continue
        entry = bindings.setdefault(binding_id, {
            "binding": binding_id,
            "requested": {"provider": row["provider"], "model": row["binding"],
                          "canonical_id": row.get("canonical_id", "")},
            "endpoint": row.get("endpoint"),
            "offers": [],
            "listing": [],
            "generated_at": generated_at,
            "result": "planned",
            "verified_served": None,
            "observed": None,
            "reason": REASONS["planned"],
            "latency_ms": None,
        })
        entry["offers"].append(row.get("upstream_id"))
        if row.get("outcome") and row.get("outcome") not in entry["listing"]:
            entry["listing"].append(row["outcome"])
    for entry in bindings.values():
        entry["listing"].sort()
    return {
        "schema_version": SCHEMA,
        "dry_run": True,
        "generated_at": generated_at,
        "snapshot": {"findings_sha256": coverage["findings_sha256"]},
        "coverage_problems": coverage["problems"],
        "verified_served": None,
        "counts": dict(Counter(row["result"] for row in bindings.values())),
        "not_planned": skipped,
        "bindings": [bindings[key] for key in sorted(bindings)],
    }


# --- evidence --------------------------------------------------------------

def invalid_record(sample: Any) -> bool:
    """Flags, unknown error classes and wrong shapes never earn credit."""
    if not isinstance(sample, dict) or not sample.get("binding") or not isinstance(sample.get("http"), int) \
            or isinstance(sample.get("http"), bool):
        return True
    latency = sample.get("latency_ms")
    if latency is not None and (type(latency) not in (int, float) or not 0 <= latency < math.inf):
        return True
    error_class = sample.get("error_class")
    if error_class not in (None, "") and (not isinstance(error_class, str) or error_class not in RECORD_RESULTS):
        return True
    return bool(sample.get("dry_run") or sample.get("skipped")) or invalid_failover_flag(sample)


def status_result(sample: Dict[str, Any]) -> str:
    if sample.get("error_class") in RECORD_RESULTS:
        return sample["error_class"]
    http = sample.get("http")
    for codes, result in STATUS_RESULTS:
        if http in codes:
            return result
    if http == 200:
        return "served"
    return "capacity" if isinstance(http, int) and http >= 500 else "incompatible_request"


def finish_invalid(sample: Any, binding: Dict[str, Any]) -> Dict[str, Any]:
    return {"binding": binding["binding"], "requested": binding["requested"], "endpoint": binding["endpoint"],
            "offers": binding["offers"], "listing": binding["listing"],
            "generated_at": clean_time(sample.get("generated_at")) if isinstance(sample, dict) else None,
            "result": "invalid_record", "verified_served": None, "observed": observed_identity(sample), "latency_ms": None,
            "reason": REASONS["invalid_record"]}


def judge(sample: Dict[str, Any], binding: Dict[str, Any], snapshot: Dict[str, Any],
          as_of: datetime, max_age: float, proofs: Sequence[Dict[str, Any]]) -> Dict[str, Any]:
    """Turn one observation record into a result without inferring identity from the response id."""
    if invalid_record(sample):
        return finish_invalid(sample, binding)
    requested = binding["requested"]
    observed = observed_identity(sample)
    row: Dict[str, Any] = {
        "binding": binding["binding"],
        "requested": requested,
        "endpoint": binding["endpoint"],
        "offers": binding["offers"],
        "listing": binding["listing"],
        "generated_at": clean_time(sample.get("generated_at")),
        "result": "planned",
        "verified_served": None,
        "observed": observed,
        "latency_ms": sample.get("latency_ms") if isinstance(sample.get("latency_ms"), (int, float)) else None,
    }

    def finish(result: str, reason: Optional[str] = None) -> Dict[str, Any]:
        row.update(result=result, reason=reason or REASONS[result])
        return row

    if snapshot.get("findings_sha256") and sample.get("snapshot_sha256") != snapshot["findings_sha256"]:
        return finish("wrong_snapshot")
    when = parse_time(sample.get("generated_at"))
    if when is None:
        return finish("stale", "record has no readable timestamp")
    hours = (as_of - when).total_seconds() / 3600.0
    if hours < 0 or hours > max_age:
        return finish("stale", "record is in the future or older than %gh" % max_age)

    result = status_result(sample)
    if result == "served":
        if sample.get("empty") is not False or sample.get("error"):
            return finish("empty_answer")
        if not observed or not observed["provider"] or not observed["model"]:
            return finish("missing_attribution")
        if failover_used(sample):
            return finish("fallback")
        if observed["provider"] != requested["provider"]:
            return finish("fallback")
        if observed["model"] == requested["model"]:
            row["verified_served"] = binding["binding"]
            return finish("served")
        evidence, problem = alias_evidence(proofs, requested, observed, sample)
        if problem == "conflicting_proofs":
            # Conflicting trusted proofs: no winner, and no observed identity to claim.
            row.update(observed=None)
            return finish("conflicting", REASONS["conflicting_proofs"])
        if evidence:
            row["verified_served"] = binding["binding"]
            row["alias_evidence"] = evidence
            return finish("served", REASONS["alias_served"])
        return finish("identity_mismatch")
    return finish(result)


def verify(coverage: Dict[str, Any], samples: Sequence[Dict[str, Any]], as_of: datetime, max_age: float,
           generated_at: str, attestations: Optional[Sequence[Any]] = None) -> Dict[str, Any]:
    planned = plan(coverage, generated_at)
    snapshot = dict(planned["snapshot"])
    by_binding: Dict[str, List[Dict[str, Any]]] = {}
    problems: List[Dict[str, Any]] = []
    for sample in samples:
        binding_id = sample.get("binding") if isinstance(sample, dict) else None
        if not text(binding_id):
            # Never echoed: a non-string or blank binding is not an identity.
            problems.append({"kind": "unusable_record", "binding": None, "reason": PROBLEM_REASONS["unusable_record"]})
            continue
        by_binding.setdefault(binding_id, []).append(sample)
    proofs = proofs_of(attestations)
    rows: List[Dict[str, Any]] = []
    for binding in planned["bindings"]:
        records = sorted(
            by_binding.get(binding["binding"], []),
            key=lambda s: (parse_time(s.get("generated_at")) or datetime.min.replace(tzinfo=timezone.utc), json.dumps(s, sort_keys=True)),
        )
        if not records:
            # The listing is context only; without a record nothing is known.
            rows.append({**binding, "result": "no_sample", "reason": REASONS["no_sample"], "source": None})
            continue
        judged = [judge(s, binding, snapshot, as_of, max_age, proofs) for s in records]
        row = judged[-1]
        row["source"] = "sample"
        row["samples"] = {"total": len(records), "history": [
            {"generated_at": j["generated_at"], "result": j["result"]} for j in judged[:-1]
        ][-5:]}
        latest_time = parse_time(records[-1].get("generated_at"))
        same_time = [j for s, j in zip(records, judged) if parse_time(s.get("generated_at")) == latest_time]
        if len({(j["result"], json.dumps(j["observed"], sort_keys=True), json.dumps(j.get("alias_evidence"), sort_keys=True)) for j in same_time}) > 1:
            # No winner among same-time records that disagree on outcome, observed identity or alias evidence.
            row.update(result="conflicting", verified_served=None, observed=None, latency_ms=None, reason=REASONS["conflicting"])
            row.pop("alias_evidence", None)
        rows.append(row)
    for key in sorted(set(by_binding) - {b["binding"] for b in planned["bindings"]}):
        problems.append({"kind": "unplanned_sample", "binding": key, "reason": PROBLEM_REASONS["unplanned_sample"]})
    counts = Counter(row["result"] for row in rows)
    complete = (not coverage["problems"] and not problems and bool(rows)
                and all(r["verified_served"] == r["binding"] for r in rows))
    return {
        "schema_version": SCHEMA,
        "dry_run": False,
        "generated_at": generated_at,
        "snapshot": snapshot,
        "max_age_hours": max_age,
        "as_of": iso_utc(as_of),
        "coverage_problems": coverage["problems"],
        "problems": problems,
        "not_planned": planned["not_planned"],
        "complete": complete,
        "counts": {result: counts.get(result, 0) for result in RESULTS},
        "bindings": rows,
    }


# --- output ----------------------------------------------------------------

def md(value: Any) -> str:
    """Keep one dynamic value inside one Markdown cell or list item.

    Line breaks become spaces and every pipe is escaped together with any
    backslashes already in front of it, so no value can open a cell or a row.
    """
    flattened = re.sub(r"[\r\n]+", " ", "null" if value is None else str(value))
    return re.sub(r"(\\*)\|", lambda m: "\\" * (2 * len(m.group(1)) + 1) + "|", flattened)


def render_markdown(report: Dict[str, Any]) -> str:
    lines = [
        "# Per-binding probe %s" % ("plan (dry run)" if report["dry_run"] else "evidence"),
        "",
        "Snapshot findings sha256: %s. Generated %s." % (md(report["snapshot"].get("findings_sha256")), md(report["generated_at"])),
    ]
    if report["dry_run"]:
        lines += ["", "**Dry run.** Nothing was called. No binding below is served, available or verified; "
                  "each row only names the exact identity a future authorized probe must request."]
    else:
        lines += ["", "Complete: %s. Verified served: %d of %d. Offline and read-only: a row proves at most "
                  "that one record showed the same provider serving the requested wire model id."
                  % ("PASS" if report["complete"] else "FAIL", sum(1 for r in report["bindings"] if r["verified_served"]), len(report["bindings"]))]
    lines += ["", "| Binding | Result | Verified served | Observed | Latency (ms) | Reason |", "| --- | --- | --- | --- | ---: | --- |"]
    for row in report["bindings"]:
        observed = row.get("observed") or {}
        observed_text = "%s/%s" % (observed.get("provider"), observed.get("model")) if observed else ""
        latency = "" if row.get("latency_ms") is None else "%.0f" % row["latency_ms"]
        lines.append("| `%s` | %s | %s | %s | %s | %s |" % tuple(md(v) for v in (
            row["binding"], row["result"], row["verified_served"], observed_text, latency, row["reason"])))
    if report["not_planned"]:
        lines += ["", "## Not planned (no binding to probe)", ""]
        for entry in report["not_planned"]:
            lines.append("- %s `%s`: %s — %s" % tuple(md(entry[k]) for k in ("endpoint", "upstream_id", "outcome", "reason")))
    for problem in report.get("problems") or []:
        lines.append("- %s on %s: %s" % tuple(md(v) for v in (
            problem["kind"], problem.get("binding") or problem.get("endpoint"), problem["reason"])))
    lines.append("")
    return "\n".join(lines)


def load_attestations(doc: Any) -> List[Dict[str, Any]]:
    """Operator-supplied alias proofs: ``{"attestations": [{...}, ...]}``; malformed input is an error, never evidence.

    ponytail: trust comes from the operator passing the file separately from the collector's samples;
    this tool does not verify the proof's origin.
    """
    if doc is None:
        return []
    if not isinstance(doc, dict) or not isinstance(doc.get("attestations"), list) or not all(isinstance(p, dict) for p in doc["attestations"]):
        raise InputError("expected a JSON object with an attestations list of objects")
    return doc["attestations"]


def proofs_of(doc: Any) -> List[Dict[str, Any]]:
    """The proof list a report is judged against: a list of proof objects, or nothing."""
    if doc is None:
        return []
    if not isinstance(doc, list) or not all(isinstance(p, dict) for p in doc):
        raise InputError("attestations must be a list of proof objects")
    return doc


def run(args: argparse.Namespace) -> int:
    coverage_path = Path(args.coverage).resolve()
    outputs = [Path(p).resolve() for p in (args.json_out, args.markdown_out) if p]
    samples_path = Path(args.samples).resolve() if args.samples else None
    attestations_path = Path(args.attestations).resolve() if args.attestations else None
    inputs = [p for p in (coverage_path, samples_path, attestations_path) if p]
    if len(set(outputs)) != len(outputs) or any(same_file(a, b) for i, a in enumerate(outputs) for b in inputs + outputs[i + 1:]):
        raise InputError("use distinct output paths that are not the inputs (also as hard links)")
    as_of = parse_time(args.as_of) if args.as_of is not None else datetime.now(timezone.utc)
    if as_of is None:
        raise InputError("--as-of must be an ISO-8601 timestamp")
    if args.generated_at is None:
        generated_at = now_iso()
    elif parse_time(args.generated_at):
        generated_at = args.generated_at
    else:
        raise InputError("--generated-at must be an ISO-8601 timestamp")
    if not (math.isfinite(args.max_age_hours) and args.max_age_hours > 0):
        raise InputError("--max-age-hours must be a positive finite number")
    coverage = load_coverage(coverage_path)
    attestations = json.loads(attestations_path.read_text(encoding="utf-8")) if attestations_path else None
    if samples_path is None:
        report = plan(coverage, generated_at)
        code = 0
    else:
        doc = json.loads(samples_path.read_text(encoding="utf-8"))
        samples = doc.get("samples") if isinstance(doc, dict) else None
        if not isinstance(samples, list):
            raise InputError("expected a JSON object with a samples list")
        if doc.get("dry_run") or doc.get("skipped"):
            raise InputError("samples envelope is flagged dry_run or skipped: it is not evidence")
        report = verify(coverage, samples, as_of, args.max_age_hours, generated_at, load_attestations(attestations))
        code = 0 if report["complete"] else 2
    report["inputs"] = {"coverage_sha256": sha256(coverage_path),
                        "samples_sha256": sha256(samples_path) if samples_path else None,
                        "attestations_sha256": sha256(attestations_path) if attestations_path else None}
    Path(args.json_out).write_text(json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n", encoding="utf-8")
    markdown = render_markdown(report)
    if args.markdown_out:
        Path(args.markdown_out).write_text(markdown, encoding="utf-8")
    else:
        sys.stdout.write(markdown)
    return code


class Parser(argparse.ArgumentParser):
    """A usage failure is an input error (exit 1), never argparse's exit 2."""

    def error(self, message: str) -> None:  # type: ignore[override]
        self.print_usage(sys.stderr)
        raise InputError(message)


def build_parser() -> argparse.ArgumentParser:
    parser = Parser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--coverage", required=True, help="coverage JSON from scripts/nuri_model_coverage.py --endpoint-names")
    parser.add_argument("--samples", help="observation records JSON; omit for a dry-run plan")
    parser.add_argument("--attestations", help="operator-supplied alias proofs JSON ({\"attestations\": [...]}, see docs); "
                                               "without it a different response id is always identity_mismatch")
    parser.add_argument("--as-of", help="ISO-8601 time to judge staleness against (default: now)")
    parser.add_argument("--max-age-hours", type=float, default=DEFAULT_MAX_AGE_HOURS)
    parser.add_argument("--generated-at", help="stamp for this report (default: now)")
    parser.add_argument("--json-out", required=True)
    parser.add_argument("--markdown-out", help="write the summary here (default: stdout)")
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    try:
        return run(build_parser().parse_args(argv))
    except (InputError, OSError, ValueError, KeyError, TypeError) as error:
        print("nuri-binding-probe:", error, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
