#!/usr/bin/env python3
"""Explain Auto's frozen five-binding replay without network or score writes.

Run from the repository root with the scorer environment:

    sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --write-evidence
    sidecars/nuri-scorer/.venv/bin/python -m unittest discover -s bench/nuri/tests -p 'test_selection_audit.py'

The 300 frozen holdout prompts run before the eight Go tasks. Both use
``pref_ab.sidecar_request`` and the existing scorer functions directly. The
embedding mode is feature-only (no embedder). Catalog order, candidate order,
rolling route history and binding prices are fixed by the JSON manifest.

The offline selection is not proof of a served route. Grade counts, measurement
timestamps, latency, response identity and settings remain unknown unless an
input independently supplies them. A response alias is never enough to borrow
quality evidence across builds, providers or settings.
"""

from __future__ import annotations

import argparse
import json
from collections import Counter
from dataclasses import replace
from datetime import datetime, timezone
from hashlib import sha256
from pathlib import Path
from types import SimpleNamespace
from typing import Any, Mapping, Sequence

import yaml

from pref_ab import (
    DEFAULT_CONFIG,
    GO_TASKS,
    HOLDOUT,
    REASON_STAGE1,
    REASON_STAGE2,
    sidecar_request,
)
from latency import load_prompts

from artifacts import load_artifact
from capability_table import (
    SKILL_DOMAINS,
    CapabilityTable,
    ModelCapability,
    load_capability_table,
    load_routing_prefs,
)
from scorer import (
    COLLAPSE_CAP_MIN_POOL,
    COLLAPSE_MIN_ROUTES,
    COLLAPSE_SOFT_SHARE,
    COLLAPSE_SOFT_SLOPE,
    NEAR_TIE_MIN_SAMPLES,
    NEAR_TIE_SPEED_RATIO,
    NuriScorer,
    _candidate_capability,
    _cold_start_qualities,
    _price_tie_candidates,
    _quality_price_bias,
    _reads_media,
    _turn_quality,
    classify_task_domain,
    policy_label,
    refusal_signal,
    score_candidates,
)
from stage1 import deterministic_rule, extract_stage1

HERE = Path(__file__).resolve().parent
CATALOG = HERE / "selection_audit_catalog.json"
REPORT_MD = HERE / "SELECTION_AUDIT.md"


def _sha(path: Path) -> str:
    return sha256(path.read_bytes()).hexdigest()


def load_catalog(path: Path = CATALOG) -> dict[str, Any]:
    payload = json.loads(path.read_text(encoding="utf-8"))
    if payload.get("schema_version") != "nuri-model-catalog-v1":
        raise ValueError("unsupported frozen catalog schema")
    audit = payload.get("audit") or {}
    ids = audit.get("candidate_catalog_ids") or []
    if len(ids) != len(set(ids)) or not audit.get("binding_provider"):
        raise ValueError("audit manifest needs unique candidates and one binding provider")
    try:
        as_of = datetime.fromisoformat(str(audit["evidence_as_of"]).replace("Z", "+00:00"))
    except (KeyError, TypeError, ValueError) as exc:
        raise ValueError("audit manifest needs a fixed evidence_as_of timestamp") from exc
    if as_of.tzinfo is None:
        raise ValueError("evidence_as_of must include a timezone")
    return payload


def offered_bindings(
    catalog: Mapping[str, Any],
    *,
    credential_provider: str | None = None,
    availability: Mapping[tuple[str, str], bool] | None = None,
) -> tuple[list[dict[str, Any]], list[dict[str, Any]]]:
    """Offer only available, same-credential bindings from the frozen manifest.

    Eligibility stays outside the scorer, as in Go. A missing or unhealthy last
    route excludes only that binding, never every revision of the model.
    """
    audit = catalog["audit"]
    provider = audit["binding_provider"]
    credential = credential_provider or provider
    wanted = set(audit["candidate_catalog_ids"])
    availability = availability or {}
    candidates: list[dict[str, Any]] = []
    excluded: list[dict[str, Any]] = []
    seen: set[str] = set()
    for model in catalog["models"]:
        if model["id"] not in wanted:
            continue
        seen.add(model["id"])
        bindings = [b for b in model.get("bindings") or [] if b.get("provider") == provider]
        if not bindings:
            excluded.append({"catalog_id": model["id"], "reason": "never_offered_no_binding"})
            continue
        for binding in bindings:
            identity = (provider, str(binding["upstream_id"]))
            reason = None
            if credential != provider:
                reason = "wrong_credential"
            elif not availability.get(identity, binding.get("available", True)):
                reason = "unavailable"
            route = {
                "catalog_id": model["id"],
                "provider": provider,
                "upstream_id": binding["upstream_id"],
            }
            if reason:
                excluded.append({**route, "reason": reason})
                continue
            capabilities = dict(model.get("capabilities") or {})
            if "tier" in model:
                capabilities["tier"] = model["tier"]
            candidates.append(
                {
                    "roster_id": model["id"],
                    "catalog_id": model["id"],
                    "upstream_id": binding["upstream_id"],
                    "provider": provider,
                    "capabilities": capabilities,
                    "effective_input_usd_per_1m": binding["input_usd_per_1m"],
                    "effective_output_usd_per_1m": binding["output_usd_per_1m"],
                }
            )
    for catalog_id in audit["candidate_catalog_ids"]:
        if catalog_id not in seen:
            excluded.append({"catalog_id": catalog_id, "reason": "never_offered_absent_catalog_id"})
    candidates.sort(key=lambda c: audit["candidate_catalog_ids"].index(c["catalog_id"]))
    return candidates, excluded


def _timestamp(value: Any) -> datetime:
    parsed = datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    return parsed.replace(tzinfo=timezone.utc) if parsed.tzinfo is None else parsed


def _freshness(measured_at: Any, stale_after_days: int, as_of: Any) -> str:
    if not measured_at:
        return "unknown"
    try:
        measured = _timestamp(measured_at)
    except (TypeError, ValueError):
        return "unknown"
    age = (_timestamp(as_of) - measured).days
    if age < 0:
        return "unknown"
    return "stale" if age > stale_after_days else "fresh"


def reconcile_alias(
    requested: Mapping[str, Any],
    observed: Mapping[str, Any],
    attestation: Mapping[str, Any] | None = None,
) -> dict[str, Any]:
    """Share evidence only for non-empty IDs with matching builds and settings."""
    def result(status: str, evidence: str, equivalent: bool = False) -> dict[str, Any]:
        return {
            "status": status,
            "equivalent": equivalent,
            "evidence": evidence,
        }
    provider = requested.get("provider")
    wire_id = requested.get("upstream_id")
    if not all(isinstance(v, str) and v for v in (provider, wire_id, observed.get("provider"), observed.get("upstream_id"))):
        return result("invalid_identity", "non_empty_provider_and_wire_id_required")
    if provider != observed["provider"]:
        return result("provider_conflict", "observed_provider_differs")
    for field in ("build_id", "settings_sha256"):
        if requested.get(field) and observed.get(field) and requested[field] != observed[field]:
            return result("observed_build_or_settings_conflict", field + "_differs")
    same_build_and_settings = all(
        isinstance(requested.get(field), str)
        and requested.get(field)
        and requested.get(field) == observed.get(field)
        for field in ("build_id", "settings_sha256")
    )
    if wire_id == observed["upstream_id"]:
        if same_build_and_settings:
            return result("verified_matching_wire_id", "matching_wire_id_build_and_settings", True)
        return result("matching_wire_id_unverified", "wire_id_alone_does_not_prove_equivalence")
    fields = ("provider", "requested_upstream_id", "observed_upstream_id", "build_id", "settings_sha256")
    if attestation and all(attestation.get(k) for k in fields):
        matches = (
            attestation.get("verified") is True
            and attestation["provider"] == provider
            and attestation["requested_upstream_id"] == wire_id
            and attestation["observed_upstream_id"] == observed["upstream_id"]
            and same_build_and_settings
            and all(attestation[k] == requested[k] for k in ("build_id", "settings_sha256"))
        )
        if matches:
            return result("verified_equivalent_alias", "provider_scoped_build_and_settings_attestation", True)
    return result("ambiguous_response_alias", "missing_verified_equivalent_build_and_settings")


def profile_diagnostic(
    candidate: Mapping[str, Any],
    table: Mapping[str, ModelCapability],
    domain: str,
    *,
    profile_metadata: Mapping[str, Mapping[str, Any]] | None = None,
    stale_after_days: int = 90,
    as_of: Any,
) -> dict[str, Any]:
    """Describe the exact value the scorer uses and what evidence is absent."""
    capability, profile_key = _candidate_capability(candidate, table)
    known = table.get(profile_key)
    metadata = (profile_metadata or {}).get(profile_key) or {}
    timestamps = metadata.get("measured_at")
    measured_at = timestamps.get(domain) if isinstance(timestamps, Mapping) else timestamps
    freshness = _freshness(measured_at, stale_after_days, as_of)
    skill = capability.skills.get(domain)
    learned = skill if skill is not None else capability.capability
    counts = metadata.get("grade_counts") or {}
    grade_count = counts.get(domain)
    valid_grade_count = isinstance(grade_count, int) and not isinstance(grade_count, bool) and grade_count > 0
    has_measurement_provenance = valid_grade_count and freshness in {"fresh", "stale"}
    verified = has_measurement_provenance and freshness == "fresh"
    if known is None:
        origin = "default"
    elif profile_key != str(candidate.get("roster_id") or ""):
        origin = "borrowed"
    elif skill is None:
        origin = "aggregate_fallback"
    elif has_measurement_provenance:
        origin = "measured"
    else:
        origin = "configured"
    state = "stale" if freshness == "stale" else "unverified" if origin in {"configured", "measured"} and not verified else origin
    return {
        "catalog_id": candidate.get("catalog_id"),
        "model_revision": candidate.get("upstream_id"),
        "binding": {"provider": candidate.get("provider"), "upstream_id": candidate.get("upstream_id")},
        "resolved_profile_key": profile_key,
        "domain": domain,
        "value": learned,
        "value_state": state,
        "value_origin": origin,
        "domain_skill_configured": skill is not None,
        "grade_count": grade_count,
        "freshness": freshness,
        "measured_at": measured_at,
        "source": {
            "model_revision": "frozen_catalog.bindings.upstream_id",
            "profile": "config/nuri-models.yaml" if known is not None else "scorer.tier_default",
            "domain": "config.skills." + domain if known is not None and skill is not None else "config.capability" if known is not None else "scorer.tier_default.capability",
            "grade_count": "profile_metadata.grade_counts" if grade_count is not None else None,
            "freshness": "profile_metadata.measured_at" if measured_at else None,
        },
        "missing_evidence": [
            name
            for name, absent in (
                ("measurement_provenance", not has_measurement_provenance),
                ("grade_count", grade_count is None),
                ("measurement_timestamp", not measured_at),
                ("served_binding_identity", True),
                ("inference_settings", not candidate.get("settings_sha256")),
            )
            if absent
        ],
    }


def candidate_observations(
    request: Mapping[str, Any],
    features: Any,
    difficulty: float,
    reason: str,
    candidates: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    routing: Any,
    stats: Mapping[str, Any],
) -> list[Any | None]:
    """Reuse the scorer's own cost path, including its explicit token estimate."""
    observations = []
    for candidate in candidates:
        capability, _ = _candidate_capability(candidate, table)
        observed = score_candidates(
            difficulty,
            features,
            candidates,
            _quality_price_bias(request),
            table=table,
            reason=reason,
            forced_model=capability.model,
            preferred_models=request.get("preferred_models") or [],
            task_domain=classify_task_domain(request, features),
            route_share=stats["route_share"],
            route_count=stats["route_count"],
            refusal_detected=refusal_signal(request),
            routing=replace(routing, escalation_enabled=False),
        )
        if observed.selected_roster_id != capability.model or observed.provider != capability.provider:
            observed = None
        observations.append(observed)
    return observations


def ranking_qualities(
    candidates: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    observations: Sequence[Any | None],
    *,
    difficulty: float,
    domain: str,
    features: Any,
    routing: Any,
    refusal_detected: bool,
) -> tuple[list[bool], bool, bool, dict[int, float]]:
    """The scorer's own capped ranking inputs, mirrored for the whole pool.

    `score_candidates` ranks on the cold-start-capped quality plus the gated
    speed bonus, so the audit must explain those same values rather than an
    un-capped reconstruction. The prior anchors on the scorer-eligible
    candidates, the pool the scorer ranks. Returns the per-candidate
    cold-start flags, whether the prior is in force, whether the turn is
    hard, and the capped quality of each eligible candidate by index.
    """
    profiles = [_candidate_capability(candidate, table) for candidate in candidates]
    cold_start = [canonical not in table for _capability, canonical in profiles]
    escalate = routing.escalation_enabled and features.consecutive_tool_errors >= routing.escalation_threshold
    hard_turn = difficulty >= 0.70 or escalate
    raw = [
        _turn_quality(
            difficulty, domain, capability,
            hard_turn=hard_turn, routing=routing, refusal_detected=refusal_detected,
        )
        for capability, _canonical in profiles
    ]
    eligible = [i for i, observation in enumerate(observations) if observation is not None]
    capped, prior = _cold_start_qualities(
        [raw[i] for i in eligible],
        [cold_start[i] for i in eligible],
        conservative=escalate or policy_label(difficulty) in ("medium", "high"),
        routing=routing,
    )
    return cold_start, prior, hard_turn, dict(zip(eligible, capped))


def candidate_factors(
    candidate: Mapping[str, Any],
    table: Mapping[str, ModelCapability],
    *,
    domain: str,
    difficulty: float,
    decision: Any,
    observation: Any | None,
    estimated_input_tokens: int,
    features: Any,
    refusal_detected: bool,
    forced_model: str | None,
    preferred_models: Sequence[str],
    route_share: Mapping[str, float],
    route_count: int,
    eligible_count: int,
    routing: Any,
    cold_start: bool,
    cold_start_prior: bool,
    hard_turn: bool,
    capped_quality: float | None,
) -> dict[str, Any]:
    capability, canonical = _candidate_capability(candidate, table)
    identity = capability.model
    selected = decision.selected_roster_id == identity and decision.provider == capability.provider
    share = float(route_share.get(canonical, route_share.get(identity, 0.0)))
    speed_bonus = (
        (1.0 - difficulty) * routing.speed_bonus_weight * capability.speed_score
        if routing.speed_bonus_enabled and not hard_turn and not (cold_start_prior and cold_start)
        else 0.0
    )
    dampened = routing.anti_collapse_enabled and route_count >= COLLAPSE_MIN_ROUTES
    collapse_penalty = 0.0
    if dampened:
        collapse_penalty = COLLAPSE_SOFT_SLOPE * max(0.0, share - COLLAPSE_SOFT_SHARE)
        if eligible_count >= COLLAPSE_CAP_MIN_POOL:
            collapse_penalty += routing.anti_collapse_penalty * max(0.0, share - 1.0 / eligible_count)
    quality = _turn_quality(
        difficulty, domain, capability,
        hard_turn=hard_turn, routing=routing, refusal_detected=refusal_detected,
    )
    ranking_quality = (
        capped_quality + speed_bonus - collapse_penalty
        if observation is not None and capped_quality is not None
        else None
    )
    names = {str(candidate.get(key) or "") for key in ("roster_id", "catalog_id", "upstream_id")}
    preferred = set(preferred_models)
    exclusion = None
    if observation is None:
        if isinstance(table, CapabilityTable) and canonical in table.disabled:
            exclusion = "disabled by the capability table"
        elif capability.overall_win_rate == 0.0:
            exclusion = "zero overall win rate"
        elif capability.refusal_only and not refusal_detected:
            exclusion = "refusal-only without a refusal signal"
        elif features.has_images and not _reads_media(candidate):
            exclusion = "text-only binding on a media turn"
        elif preferred and not preferred.intersection(names | {canonical}):
            exclusion = "outside the caller-preferred subset"
        else:
            exclusion = "filtered before scorer ranking"
    return {
        "catalog_id": candidate.get("catalog_id"),
        "resolved_profile_key": canonical,
        "model_revision": candidate.get("upstream_id"),
        "binding": {"provider": capability.provider, "upstream_id": candidate.get("upstream_id")},
        "domain": domain,
        "score": decision.candidate_scores.get(identity),
        "quality_score": quality if observation is not None else None,
        "ranking_quality": ranking_quality,
        "difficulty_fit": max(0.0, 1.0 - abs(difficulty - capability.difficulty_center)),
        "difficulty_center": capability.difficulty_center,
        "speed_score": capability.speed_score,
        "measured_samples": capability.measured_samples,
        "cold_start": cold_start,
        "cold_start_prior": cold_start_prior,
        "hard_turn": hard_turn,
        "coding_skill": capability.skills.get("coding"),
        "tools_skill": capability.skills.get("tools"),
        "speed_bonus": speed_bonus,
        "collapse_penalty": collapse_penalty,
        "estimated_input_tokens": estimated_input_tokens,
        "estimated_output_tokens": 512,
        "estimated_cost_usd": observation.estimated_cost_usd if observation is not None else None,
        "cost_source": "scorer.score_candidates" if observation is not None else None,
        "near_tie_band": routing.near_tie_width if routing.near_tie_enabled else 0.0,
        "route_share_before": share,
        "over_diversity_cap": dampened and eligible_count >= COLLAPSE_CAP_MIN_POOL and share > routing.anti_collapse_max_share,
        "pin": forced_model or "none",
        "pin_matched": bool(forced_model and (forced_model in names or forced_model == canonical)),
        "scorer_eligible": observation is not None,
        "exclusion": exclusion,
        "outcome": "selected" if selected else "pending_explanation",
        "selection_reason": "",
    }


def explain_candidates(factors: list[dict[str, Any]], features: Any, routing: Any) -> None:
    selected = next(row for row in factors if row["outcome"] == "selected")
    eligible = [row for row in factors if row["scorer_eligible"]]
    under_cap = [row for row in eligible if not row["over_diversity_cap"]]
    selectable = under_cap or eligible
    top_rank = max(row["ranking_quality"] for row in selectable)
    band = selected["near_tie_band"]
    near_ties = [row for row in selectable if row["ranking_quality"] >= top_rank - band - 1e-12]
    # The same guarded tie set the scorer picks from (#534): a thin-sample or
    # far slower candidate inside the band loses to the guard, not to price.
    position = {id(row): i for i, row in enumerate(selectable)}
    caps = [
        SimpleNamespace(speed_score=row["speed_score"], measured_samples=row["measured_samples"])
        for row in selectable
    ]
    tie_items = [
        (0.0, 0.0, row["estimated_cost_usd"] or 0.0, position[id(row)], {}, caps[position[id(row)]], "")
        for row in near_ties
    ]
    guarded = _price_tie_candidates(
        tie_items,
        cold_start=[row["cold_start"] for row in selectable],
        ranking_quality=[row["ranking_quality"] for row in selectable],
        hard_turn=selectable[0]["hard_turn"],
        speed_bonus_enabled=routing.speed_bonus_enabled,
    )
    guarded_ids = {id(selectable[item[3]]) for item in guarded}
    prior = selected["cold_start_prior"]
    measured_selectable = [row for row in selectable if not row["cold_start"]]
    # Mirror the scorer (scorer.py `selectable`): the escalation branch only
    # needs a coding/tools skill among the candidates that can actually be
    # chosen, so an over-cap row's skill must not switch the branch on.
    has_escalation_skill = any(
        row["coding_skill"] is not None or row["tools_skill"] is not None
        for row in selectable
    )
    if routing.escalation_enabled and features.consecutive_tool_errors >= routing.escalation_threshold and has_escalation_skill:
        branch = "escalation"
    elif selected["pin_matched"]:
        branch = "pin"
    elif features.has_images:
        branch = "media"
    else:
        branch = "ranking"
    for row in factors:
        if not row["scorer_eligible"]:
            row["outcome"] = "excluded_by_scorer"
            row["selection_reason"] = "excluded: " + row["exclusion"]
        elif row is selected:
            if branch == "pin":
                reason = f"selected: deterministic rule pinned {row['pin']}"
            elif branch == "media":
                reason = f"selected: lowest media-eligible cost at ${row['estimated_cost_usd']:.8f}"
            elif branch == "escalation":
                reason = "selected: tool-error escalation prioritized coding/tools skill"
            else:
                reason = (
                    f"selected: lowest cost ${row['estimated_cost_usd']:.8f} among "
                    f"{len(guarded)} candidate(s) in the {band:.3f} near-tie band; "
                    f"ranking quality {row['ranking_quality']:.6f}, top {top_rank:.6f}"
                )
            row["selection_reason"] = reason
        elif branch == "pin":
            row["outcome"] = "not_selected_due_to_pin"
            row["selection_reason"] = f"not selected: deterministic rule pinned {selected['catalog_id']}"
        elif branch == "media":
            if prior and row["cold_start"] and measured_selectable:
                row["outcome"] = "not_selected_due_to_cold_start_prior"
                row["selection_reason"] = "not selected: the cold-start prior kept this unmeasured newcomer behind the measured media candidates"
            else:
                row["outcome"] = "not_selected_due_to_media_cost"
                row["selection_reason"] = f"not selected: media policy chose ${selected['estimated_cost_usd']:.8f} over ${row['estimated_cost_usd']:.8f}"
        elif branch == "escalation":
            row["outcome"] = "not_selected_due_to_escalation"
            row["selection_reason"] = "not selected: tool-error escalation chose another coding/tools skill"
        elif row["over_diversity_cap"] and under_cap:
            row["outcome"] = "excluded_by_diversity_cap"
            row["selection_reason"] = f"excluded from selection: route share {row['route_share_before']:.3f} exceeded the {routing.anti_collapse_max_share:.3f} diversity cap"
        elif row in near_ties:
            if id(row) not in guarded_ids:
                row["outcome"] = "lost_near_tie_guard"
                samples = row["measured_samples"]
                if samples is not None and samples < NEAR_TIE_MIN_SAMPLES:
                    row["selection_reason"] = f"lost near-tie guard: only {samples} graded sample(s) (< {NEAR_TIE_MIN_SAMPLES}) back the quality estimate"
                else:
                    row["selection_reason"] = f"lost near-tie guard: measured speed {row['speed_score']:.3f} is below {NEAR_TIE_SPEED_RATIO:.3f} of the band's fastest measured peer"
            elif selected["estimated_cost_usd"] < row["estimated_cost_usd"]:
                row["outcome"] = "lost_near_tie_cost"
                row["selection_reason"] = f"lost near-tie cost: ${row['estimated_cost_usd']:.8f} versus selected ${selected['estimated_cost_usd']:.8f}; ranking quality {row['ranking_quality']:.6f}"
            else:
                # Equal cost in the tie: the tie-break is ranking quality.
                row["outcome"] = "lost_near_tie_ranking"
                reason = (
                    f"lost near-tie ranking: tied at cost ${row['estimated_cost_usd']:.8f}, "
                    f"ranking quality {row['ranking_quality']:.6f} below selected {selected['ranking_quality']:.6f}"
                )
                if prior and row["cold_start"]:
                    reason += "; the cold-start prior capped this unmeasured newcomer below the measured pool"
                row["selection_reason"] = reason
        else:
            row["outcome"] = "lost_ranking"
            reason = f"lost ranking: quality {row['ranking_quality']:.6f} was {top_rank - row['ranking_quality']:.6f} below the top, outside the {band:.3f} near-tie band"
            if prior and row["cold_start"]:
                reason += "; the cold-start prior capped this unmeasured newcomer below the measured pool"
            row["selection_reason"] = reason


class AccountingLedger:
    """One synthetic accounting row per replayed turn, keyed by prompt ID."""

    def __init__(self) -> None:
        self.rows: list[dict[str, Any]] = []
        self._seen: set[str] = set()

    def record(self, prompt_id: str, decision: Any, binding: Mapping[str, Any]) -> None:
        if prompt_id in self._seen:
            raise ValueError(f"duplicate accounting for {prompt_id}")
        self._seen.add(prompt_id)
        self.rows.append(
            {
                "prompt_id": prompt_id,
                "selected_roster_id": decision.selected_roster_id,
                "provider": binding.get("provider", decision.provider),
                "upstream_id": binding["upstream_id"],
                "count": 1,
            }
        )


def replay(
    prompts: Sequence[Mapping[str, Any]],
    candidates: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    routing: Any,
    artifact: Any,
) -> dict[str, Any]:
    service = NuriScorer(artifact, table=table, routing=routing)
    ledger = AccountingLedger()
    rows: list[dict[str, Any]] = []
    for record in prompts:
        request = sidecar_request(record)
        request["candidates"] = list(candidates)
        features = extract_stage1(request)
        rule = deterministic_rule(request, features)
        if rule is not None:
            difficulty, reason, forced = rule.difficulty, REASON_STAGE1, rule.target_model
        else:
            difficulty, reason, forced = service.xgb.predict_difficulty(None, features), REASON_STAGE2, None
        stats = service.routing_stats()
        decision = service._decision(request, features, difficulty, reason, forced)
        # ScoreDecision is frozen; attach the request estimate only for the
        # explanation object, leaving the production decision untouched.
        explained = replace(decision, estimated_cost_usd=decision.estimated_cost_usd)
        object.__setattr__(explained, "estimated_input_tokens", features.estimated_input_tokens)
        service.record_route(decision.model)
        chosen = next(c for c in candidates if c["roster_id"] == decision.selected_roster_id and c["provider"] == decision.provider)
        ledger.record(str(record["id"]), decision, chosen)
        observations = candidate_observations(
            request, features, difficulty, reason, candidates, table, routing, stats
        )
        cold_start, cold_start_prior, hard_turn, capped = ranking_qualities(
            candidates, table, observations, difficulty=difficulty,
            domain=decision.domain, features=features, routing=routing,
            refusal_detected=refusal_signal(request),
        )
        factors = [
            candidate_factors(
                c,
                table,
                domain=decision.domain,
                difficulty=difficulty,
                decision=explained,
                observation=observation,
                estimated_input_tokens=features.estimated_input_tokens,
                features=features,
                refusal_detected=refusal_signal(request),
                forced_model=forced,
                preferred_models=request.get("preferred_models") or [],
                route_share=stats["route_share"],
                route_count=stats["route_count"],
                eligible_count=sum(item is not None for item in observations),
                routing=routing,
                cold_start=cold_start[i],
                cold_start_prior=cold_start_prior,
                hard_turn=hard_turn,
                capped_quality=capped.get(i),
            )
            for i, (c, observation) in enumerate(zip(candidates, observations))
        ]
        # Explain on the shipped path, not only from tests (#534 review): every
        # evaluated turn, baseline and sensitivity alike, leaves with a concrete
        # outcome and selection_reason for each candidate.
        explain_candidates(factors, features, routing)
        rows.append(
            {
                "prompt_id": record["id"],
                "source": "go_tasks" if str(record["id"]).startswith("go-") else "holdout",
                "domain": decision.domain,
                "difficulty": difficulty,
                "decision_reason": reason,
                "initial_choice": decision.model,
                "selected_roster_id": decision.selected_roster_id,
                "planned_binding": {"provider": decision.provider, "upstream_id": chosen["upstream_id"]},
                "actual_serving_route": None,
                "route_observation": "unknown_offline",
                "candidates": factors,
            }
        )
    service.close()
    return {"decisions": rows, "accounting": ledger.rows}


def with_sensitivity_value(
    table: Mapping[str, ModelCapability], candidates: Sequence[Mapping[str, Any]], audit: Mapping[str, Any]
) -> Mapping[str, ModelCapability]:
    """In-memory sensitivity only; never persisted as an automatic score."""
    target = audit["sensitivity_catalog_id"]
    domain = audit["sensitivity_domain"]
    candidate = next(c for c in candidates if c["catalog_id"] == target)
    capability, profile_key = _candidate_capability(candidate, table)
    capability = replace(capability, skills={**capability.skills, domain: float(audit["sensitivity_value"])})
    updated = CapabilityTable()
    updated.update(table)
    if isinstance(table, CapabilityTable):
        updated.disabled.update(table.disabled)
    updated[profile_key] = capability
    return updated


def evaluation_queue(profiles: Sequence[Mapping[str, Any]]) -> list[dict[str, Any]]:
    """Deduplicate work by revision, binding, domain and missing evidence."""
    queued: dict[tuple[Any, ...], dict[str, Any]] = {}
    for profile in profiles:
        missing_domain = profile["value_origin"] in {"default", "borrowed", "aggregate_fallback"}
        unverified = profile["value_state"] in {"unverified", "stale"}
        if not missing_domain and not unverified:
            continue
        reasons = []
        if missing_domain:
            reasons.append("missing_domain_skill")
        if profile["grade_count"] is None:
            reasons.append("grade_count_unavailable")
        elif not isinstance(profile["grade_count"], int) or isinstance(profile["grade_count"], bool) or profile["grade_count"] <= 0:
            reasons.append("grade_count_invalid")
        if profile["freshness"] in {"unknown", "stale"}:
            reasons.append("freshness_" + profile["freshness"])
        binding = profile["binding"]
        key = (profile["catalog_id"], binding["provider"], binding["upstream_id"], profile["domain"])
        row = queued.setdefault(
            key,
            {
                "catalog_id": profile["catalog_id"],
                "model_revision": profile["model_revision"],
                "binding": binding,
                "domain": profile["domain"],
                "reasons": [],
                "proposed_action": "measure_domain_skill" if missing_domain else "verify_existing_quality_evidence",
                "share_quality_evidence": False,
                "availability": "unknown_offline",
                "latency": None,
                "billing_and_capability_limits": "remain_per_binding",
            },
        )
        row["reasons"] = sorted(set(row["reasons"]) | set(reasons))
    return sorted(queued.values(), key=lambda r: (r["catalog_id"], r["domain"], r["binding"]["provider"], r["model_revision"]))


def _wins(rows: Sequence[Mapping[str, Any]], source: str | None = None) -> dict[str, dict[str, int]]:
    counts = Counter((r["initial_choice"], r["domain"]) for r in rows if source is None or r["source"] == source)
    result: dict[str, dict[str, int]] = {}
    for (model, domain), count in sorted(counts.items()):
        result.setdefault(model, {})[domain] = count
    return result


def build_report(catalog_path: Path = CATALOG, config_path: Path = DEFAULT_CONFIG) -> dict[str, Any]:
    catalog = load_catalog(catalog_path)
    as_of = datetime.fromisoformat(catalog["audit"]["evidence_as_of"].replace("Z", "+00:00"))
    raw_config = yaml.safe_load(config_path.read_text(encoding="utf-8"))
    table = load_capability_table(config_path)
    routing = load_routing_prefs(config_path)
    candidates, excluded = offered_bindings(catalog)
    holdout = list(load_prompts(HOLDOUT))
    go_tasks = list(load_prompts(GO_TASKS))
    prompts = [*holdout, *go_tasks]
    artifact = load_artifact()
    baseline = replay(prompts, candidates, table, routing, artifact)
    sensitivity_table = with_sensitivity_value(table, candidates, catalog["audit"])
    sensitivity = replay(prompts, candidates, sensitivity_table, routing, artifact)
    profiles = [profile_diagnostic(c, table, d, as_of=as_of) for c in candidates for d in SKILL_DOMAINS]
    domains = Counter(r["domain"] for r in baseline["decisions"] if r["source"] == "holdout")
    go_domains = Counter(r["domain"] for r in baseline["decisions"] if r["source"] == "go_tasks")
    target = catalog["audit"]["sensitivity_catalog_id"]
    changed = [
        {"prompt_id": old["prompt_id"], "from": old["initial_choice"], "to": new["initial_choice"]}
        for old, new in zip(baseline["decisions"], sensitivity["decisions"], strict=True)
        if old["initial_choice"] != new["initial_choice"]
    ]
    target_candidate = next(c for c in candidates if c["catalog_id"] == target)
    absent_tier = {**target_candidate, "roster_id": "synthetic/no-tier", "catalog_id": "synthetic/no-tier", "upstream_id": "new-build-no-tier", "capabilities": {}}
    new_endpoint = {**absent_tier, "roster_id": "synthetic/new-endpoint", "catalog_id": "synthetic/new-endpoint", "upstream_id": "new-build-unknown", "capabilities": {"tier": "unknown"}}
    requested = {"provider": target_candidate["provider"], "upstream_id": target_candidate["upstream_id"], "settings_sha256": "synthetic-settings-v1"}
    ambiguous_observed = {"provider": target_candidate["provider"], "upstream_id": "deepseek-v4.1-flash"}
    verified_observed = {
        "provider": "synthetic",
        "upstream_id": "hf:deepseek-ai/DeepSeek-V4.1-Flash-1214",
        "build_id": "deepseek-v4.1-flash-1214",
        "settings_sha256": "synthetic-settings-v1",
    }
    verified_requested = {
        "provider": "synthetic",
        "upstream_id": "deepseek-ai/DeepSeek-V4.1-Flash-1214",
        "build_id": "deepseek-v4.1-flash-1214",
        "settings_sha256": "synthetic-settings-v1",
    }
    attestation = {
        "verified": True,
        "provider": "synthetic",
        "requested_upstream_id": verified_requested["upstream_id"],
        "observed_upstream_id": verified_observed["upstream_id"],
        "build_id": "deepseek-v4.1-flash-1214",
        "settings_sha256": "synthetic-settings-v1",
        "synthetic": True,
    }
    identity_probes = {
        "two_revisions": [candidates[0]["upstream_id"], target_candidate["upstream_id"]],
        "ambiguous_response_alias": reconcile_alias(requested, ambiguous_observed),
        "verified_equivalent_alias": {**reconcile_alias(verified_requested, verified_observed, attestation), "synthetic": True},
        "missing_domain": profile_diagnostic(target_candidate, table, "tools", as_of=as_of),
        "absent_tier": profile_diagnostic(absent_tier, table, "coding", as_of=as_of),
        "explicitly_unknown_tier": profile_diagnostic(new_endpoint, table, "coding", as_of=as_of),
        "new_endpoint_no_profile": profile_diagnostic(new_endpoint, table, "reasoning", as_of=as_of),
    }
    baseline_rows = baseline["decisions"]
    sensitivity_rows = sensitivity["decisions"]
    return {
        "schema": "nuri_selection_audit_v1",
        "release": catalog["audit"]["release"],
        "inputs": {
            "catalog_sha256": _sha(catalog_path),
            "config_sha256": _sha(config_path),
            "holdout_sha256": _sha(HOLDOUT),
            "go_tasks_sha256": _sha(GO_TASKS),
            "prompt_order": "300_holdout_then_8_go_tasks",
            "candidate_order": [c["catalog_id"] for c in candidates],
            "embedding_mode": "feature_only_no_embedder",
            "live_calls": False,
        },
        "classification": {"holdout": dict(sorted(domains.items())), "go_tasks": dict(sorted(go_domains.items())), "schema_only_tools_precede_text": True},
        "candidate_profiles": profiles,
        "excluded_bindings": excluded,
        "identity_probes": identity_probes,
        "baseline": {
            "wins_by_domain": _wins(baseline_rows),
            "holdout_wins_by_domain": _wins(baseline_rows, "holdout"),
            "go_task_wins_by_domain": _wins(baseline_rows, "go_tasks"),
            "decisions": baseline_rows,
            "accounting": baseline["accounting"],
        },
        "sensitivity": {
            "catalog_id": target,
            "domain": catalog["audit"]["sensitivity_domain"],
            "in_memory_value": catalog["audit"]["sensitivity_value"],
            "automatic_score_write": False,
            "wins_by_domain": _wins(sensitivity_rows),
            "target_baseline_wins": _wins(baseline_rows).get(target, {}),
            "target_override_wins": _wins(sensitivity_rows).get(target, {}),
            "changed_winners": changed,
        },
        "evaluation_queue": evaluation_queue(profiles),
        "missing_evidence": [
            "No valid grade counts or measurement timestamps are stored in the frozen pool; freshness and grade_count are unknown, not stale.",
            "No offline input verifies the actual served response identity or inference settings; planned binding is not actual serving route.",
            "No measured latency is available for these bindings; speed_score is a profile input, not a new latency observation.",
            "No verified evidence permits sharing the synthetic dated build's coding score with the unmeasured catalog revision.",
        ],
        "limitations": [
            "Offline scorer replay demonstrates selection sensitivity, not answer quality or live traffic.",
            "Domain labels come from the current classifier; schema-only tools are classified before text. See #442 for classification effects.",
            "The sensitivity substitution changes memory only and does not justify a score.",
        ],
        "config_comment": str((raw_config.get("models") or {}).get(target, {}).get("comment", "")) or None,
    }


def render_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        "# Auto selection and missing-domain audit",
        "",
        "Created: 2026-12-30",
        "Last edited: 2026-12-30",
        "",
        "## Reproduce",
        "",
        "```sh",
        "sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --write-evidence",
        "sidecars/nuri-scorer/.venv/bin/python bench/nuri/selection_audit.py --json > bench/nuri/evidence/selection_audit.json",
        "sidecars/nuri-scorer/.venv/bin/python -m pytest -q bench/nuri/tests/test_selection_audit.py",
        "```",
        "",
        "Offline, feature-only embeddings; 300 frozen holdout prompts then eight Go tasks; no live route was observed.",
        "`--json` writes the full report, including every per-turn candidate factor, to stdout; the redirected JSON remains untracked.",
        "Decision rows and `baseline.accounting` are simulated replay bookkeeping, not serving or credential evidence. `planned_binding` is not an actual serving route, and no credentials or live inference are used.",
        "",
        "## Domain classification",
        "",
        f"Holdout: `{json.dumps(report['classification']['holdout'], sort_keys=True)}`. Go tasks: `{json.dumps(report['classification']['go_tasks'], sort_keys=True)}`.",
        "Schema-only tool definitions produce `tools` before coding text is examined. #442 owns classifier changes.",
        "",
        "## Candidate evidence",
        "",
        "| catalog ID | revision | binding | profile | domain | value | state | grades | freshness |",
        "|---|---|---|---|---|---:|---|---:|---|",
    ]
    for p in report["candidate_profiles"]:
        lines.append(f"| {p['catalog_id']} | {p['model_revision']} | {p['binding']['provider']} | {p['resolved_profile_key']} | {p['domain']} | {p['value']:.6f} | {p['value_state']} | {p['grade_count'] if p['grade_count'] is not None else 'unknown'} | {p['freshness']} |")
    lines.extend(["", "## Baseline wins by domain", ""])
    lines.extend([
        "Replayed on 2026-12-30 with #534 (conservative cold-start prior extended to the `medium` band,",
        "plus measured-latency / sample-depth guards on price-only near-ties). The guards change no baseline",
        "winner on this pool; the medium-band prior does. The pre-#534 replay is recorded in git history.",
        "Per-turn `selection_reason` values mirror the scorer's capped ranking quality, cold-start prior and",
        "guarded near-tie set: a prior-capped newcomer is explained as losing ranking, and a candidate the",
        "sample-depth or measured-latency guard excludes from the price tie as losing to that guard.",
        "",
        "| model | domains |",
        "|---|---|",
    ])
    for model, domains in report["baseline"]["wins_by_domain"].items():
        lines.append(f"| {model} | `{json.dumps(domains, sort_keys=True)}` |")
    target = report["sensitivity"]["catalog_id"]
    lines.extend([
        "",
        "## In-memory sensitivity",
        "",
        f"Target `{target}` baseline wins: `{json.dumps(report['sensitivity']['target_baseline_wins'], sort_keys=True)}` (was `{{\"reasoning\": 24}}` before #534).",
        "The target has no pool row, and all 24 frozen reasoning turns sit at difficulty 0.425-0.43 (medium band), so the",
        "extended cold-start prior caps the unmeasured revision below the measured pool rows on 22 of them.",
        f"With coding substituted as 1.0 only in memory: `{json.dumps(report['sensitivity']['target_override_wins'], sort_keys=True)}` (unchanged: the target then",
        "carries a measured value, so no cold-start prior applies).",
        f"Changed winners: {len(report['sensitivity']['changed_winners'])}. This is sensitivity, not a calibrated score.",
        "",
        "## Identity probes",
        "",
        f"Two revisions: `{report['identity_probes']['two_revisions']}`.",
        f"Ambiguous response alias: `{report['identity_probes']['ambiguous_response_alias']['status']}`; no sharing.",
        f"Verified equivalent synthetic alias: `{report['identity_probes']['verified_equivalent_alias']['status']}`; provider, build and settings attested.",
        f"Absent tier default: {report['identity_probes']['absent_tier']['value']:.3f}; explicitly unknown/new endpoint default: {report['identity_probes']['explicitly_unknown_tier']['value']:.3f}.",
        "",
        "## Incremental evaluation queue",
        "",
        "| catalog ID | revision | domain | reasons | action |",
        "|---|---|---|---|---|",
    ])
    for q in report["evaluation_queue"]:
        lines.append(f"| {q['catalog_id']} | {q['model_revision']} | {q['domain']} | {', '.join(q['reasons'])} | {q['proposed_action']} |")
    lines.extend(["", "## Missing evidence and limitations", ""])
    lines.extend(f"- {item}" for item in [*report["missing_evidence"], *report["limitations"]])
    lines.append("")
    return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--catalog", type=Path, default=CATALOG)
    parser.add_argument("--config", type=Path, default=DEFAULT_CONFIG)
    parser.add_argument("--write-evidence", action="store_true")
    parser.add_argument("--json", action="store_true", help="write the full audit report to stdout")
    args = parser.parse_args()
    report = build_report(args.catalog, args.config)
    if args.write_evidence:
        REPORT_MD.write_text(render_markdown(report), encoding="utf-8")
    if args.json:
        print(json.dumps(report, indent=2, sort_keys=True))
        return 0
    target = report["sensitivity"]["catalog_id"]
    print(json.dumps({
        "prompts": len(report["baseline"]["decisions"]),
        "classification": report["classification"],
        "target": target,
        "baseline_wins": report["sensitivity"]["target_baseline_wins"],
        "sensitivity_wins": report["sensitivity"]["target_override_wins"],
        "changed_winners": len(report["sensitivity"]["changed_winners"]),
        "queue": len(report["evaluation_queue"]),
    }, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
