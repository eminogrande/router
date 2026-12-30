"""Part 1 difficulty inference and Part 2 live-pool utility mapping."""

from __future__ import annotations

import asyncio
import concurrent.futures
import functools
import json
import math
import os
import re
import threading
import time
from collections import Counter, deque
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Container, FrozenSet, Mapping, Sequence

import httpx
import numpy as np

from artifacts import LoadedArtifact
from capability_table import (
    DEFAULT_MODEL,
    DEFAULT_ROUTING_PREFS,
    CapabilityTable,
    ModelCapability,
    RoutingPrefs,
    default_capability_table,
)
from stage1 import (
    EMBEDDING_DIM,
    FEATURE_NAMES,
    Stage1Features,
    deterministic_rule,
    extract_stage1,
)

REASON_STAGE1 = "nuri_stage1_rule"
REASON_STAGE2 = "nuri_stage2_xgb"
REASON_FALLBACK = "nuri_fallback_minimax"

# Anti-collapse dampener. The soft penalty below only bends scores, so a model
# whose utility leads by more than the penalty keeps winning and the pool
# collapses onto it. Past `anti_collapse.max_share` a model yields to a healthy
# peer outright, but only when the pool is wide enough that yielding cannot
# empty it. All of it is switched by `routing.anti_collapse.enabled`.
COLLAPSE_CAP_MIN_POOL = 3
COLLAPSE_MIN_ROUTES = 10
COLLAPSE_SOFT_SLOPE = 0.08
COLLAPSE_SOFT_SHARE = 0.65
# Wide pools also starve: a model can sit far above its fair share without ever
# reaching the cap, and its peers then get no traffic at all. The configured
# `anti_collapse.penalty` charges for the excess over an even split so the next
# healthy peer can win the turn.

# Abliterated / uncensored models are gated: they never compete unless the
# request carries a refusal signal. On a refusal turn they get a small edge
# proportional to their own measured quality, so the preference stays data-driven.
REFUSAL_ONLY_QUALITY_EDGE = 0.05
REFUSAL_MIN_CONFIDENCE_DEFAULT = 0.80

# Capability variants are distinct models after #352: a ``:vision`` sibling of a
# measured ``:text`` base is a separate candidate with its own price and its own
# (still unmeasured) profile. The shared identity contract lives in
# ``config/nuri-lifecycle.json`` next to ``nuri-models.yaml`` (#351, PR #374);
# the scorer container mounts ``./config`` at ``/config`` the same way it reads
# ``NURI_CAPABILITY_TABLE``. Tier suffixes such as ``:free`` are NOT variants:
# those still fold into the base, exactly as before.
_LIFECYCLE_ENV = "NURI_LIFECYCLE_POLICY"
_LIFECYCLE_DEFAULT = "/config/nuri-lifecycle.json"
_LIFECYCLE_FALLBACK: FrozenSet[str] = frozenset(
    {
        "text",
        "vision",
        "image",
        "images",
        "audio",
        "video",
        "multimodal",
        "omni",
        "embedding",
        "embeddings",
    }
)


@functools.lru_cache(maxsize=8)
def _capability_variants(path: str) -> FrozenSet[str]:
    """Read the capability-variant suffix list; fail closed to the known set.

    Missing, unreadable or malformed policy must never silently fold a
    capability variant back into its base, so an unreadable file falls back to
    the contract shipped with the scorer rather than to "no variants".
    """
    try:
        document = json.loads(Path(path).read_text(encoding="utf-8"))
        variants = document.get("capability_variants")
        if isinstance(variants, list) and variants:
            return frozenset(str(token).strip().lower() for token in variants if str(token).strip())
    except (OSError, ValueError, TypeError, AttributeError):
        pass
    return _LIFECYCLE_FALLBACK


def _variants() -> FrozenSet[str]:
    return _capability_variants(os.environ.get(_LIFECYCLE_ENV, _LIFECYCLE_DEFAULT))


def refusal_min_confidence() -> float:
    try:
        configured = float(
            os.environ.get(
                "NURI_REFUSAL_MIN_CONFIDENCE", str(REFUSAL_MIN_CONFIDENCE_DEFAULT)
            )
        )
    except (TypeError, ValueError, OverflowError):
        configured = REFUSAL_MIN_CONFIDENCE_DEFAULT
    if not math.isfinite(configured):
        configured = REFUSAL_MIN_CONFIDENCE_DEFAULT
    return min(1.0, max(0.0, configured))


def refusal_signal(request: Mapping[str, Any]) -> bool:
    """True when this turn carries a usable refusal signal. Fails closed."""
    if request.get("previous_refusal") is True:
        return True
    payload = request.get("refusal")
    if not isinstance(payload, Mapping) or payload.get("detected") is not True:
        return False
    try:
        confidence = float(payload.get("confidence"))
    except (TypeError, ValueError, OverflowError):
        return False
    if not math.isfinite(confidence):
        return False
    return confidence >= refusal_min_confidence()

EFFORT_LOW = "low"
EFFORT_MEDIUM = "medium"
EFFORT_HIGH = "high"


@dataclass(frozen=True)
class ScoreDecision:
    model: str
    selected_roster_id: str
    provider: str
    difficulty: float
    score: float
    candidate_scores: dict[str, float]
    policy_label: str
    reason: str
    selected_arm_id: str = ""
    domain: str = "general"
    quality_score: float = 0.0
    estimated_cost_usd: float = 0.0
    effort: str = EFFORT_MEDIUM


@dataclass(frozen=True)
class RouteOutcome:
    decision: ScoreDecision
    stage1: Stage1Features
    embed_ms: float
    select_ms: float
    route_ms: float
    embedder_status: str


class XGBoostScorer:
    """Model-agnostic difficulty regression with a feature-only fallback."""

    def __init__(self, artifact: LoadedArtifact):
        self.artifact = artifact

    def predict_difficulty(
        self, embedding: Sequence[float] | None, stage1: Stage1Features
    ) -> float:
        available = embedding is not None
        if available:
            vector = np.asarray(embedding, dtype=np.float32)
            if vector.shape != (EMBEDDING_DIM,) or not np.isfinite(vector).all():
                raise ValueError("embedder must return 512 finite values")
        else:
            vector = np.zeros(EMBEDDING_DIM, dtype=np.float32)
        features = np.asarray(
            vector.tolist() + stage1.numeric_features(available), dtype=np.float32
        ).reshape(1, -1)
        if features.shape[1] != len(FEATURE_NAMES):
            raise ValueError("difficulty feature count mismatch")
        if hasattr(self.artifact.model, "inplace_predict"):
            prediction = float(self.artifact.model.inplace_predict(features)[0])
        else:
            prediction = float(self.artifact.model.predict(features)[0])
        if not math.isfinite(prediction):
            raise ValueError("difficulty regressor returned a non-finite value")
        return min(1.0, max(0.0, prediction))


def policy_label(difficulty: float) -> str:
    if difficulty < 0.34:
        return "low"
    if difficulty < 0.67:
        return "medium"
    return "high"


def thinking_effort(difficulty: float, stage1: Stage1Features) -> str:
    """Map predicted difficulty and Stage 1 signals to a thinking-effort level."""
    if stage1.consecutive_tool_errors >= 2:
        return EFFORT_HIGH
    try:
        level = float(difficulty)
    except (TypeError, ValueError, OverflowError):
        level = 0.0
    if not math.isfinite(level):
        level = 0.0
    if level < 0.35:
        return EFFORT_LOW
    if level < 0.70:
        return EFFORT_MEDIUM
    return EFFORT_HIGH


def _candidate_names(candidate: Mapping[str, Any]) -> tuple[str, ...]:
    return tuple(
        str(candidate.get(key) or "")
        for key in ("roster_id", "catalog_id", "upstream_id")
    )


def _canonical_name(names: Sequence[str], table: Container[str]) -> str:
    """Resolve a candidate id to its configured pool entry.

    An exact id always wins. A *tier* suffix (``acme/large:free``) folds into
    the base id, because the suffix only labels a price tier of the same model.
    A *capability-variant* suffix (``acme/large:vision``) never folds: after
    #352 that id is a distinct candidate, and an unmeasured variant falls
    through to the #197 cold-start default instead of inheriting the base's
    measured profile. An explicitly disabled variant id is still returned
    verbatim by the exact-match loop, so explicit restrictions keep working.
    """
    for name in names:
        if name in table:
            return name
    variants = _variants()
    for name in names:
        # Walk tier suffixes away from the right, stopping at the first
        # capability variant: ``acme/large:vision:free`` folds to
        # ``acme/large:vision`` and never to ``acme/large``.
        base = name
        while ":" in base:
            parent, _, suffix = base.rpartition(":")
            if not parent or suffix.lower() in variants:
                break
            base = parent
            if base in table:
                return base
    return ""


def _candidate_capability(
    candidate: Mapping[str, Any], table: Mapping[str, ModelCapability]
) -> tuple[ModelCapability, str]:
    names = _candidate_names(candidate)
    canonical = _canonical_name(names, table)
    known = table.get(canonical)
    identity = next((name for name in names if name), "")
    provider = str(candidate.get("provider") or (known.provider if known else "openrouter"))
    raw_capabilities = (
        candidate.get("capabilities")
        if isinstance(candidate.get("capabilities"), Mapping)
        else {}
    )
    tier = str(raw_capabilities.get("tier") or (known.tier if known else "balanced"))
    if known is None:
        lowered = tier.lower()
        capability = (
            0.85
            if any(word in lowered for word in ("frontier", "hard", "maximum"))
            else 0.76
            if any(word in lowered for word in ("balanced", "coding", "medium"))
            else 0.62
        )
        center = 0.85 if capability >= 0.85 else 0.55 if capability >= 0.76 else 0.20
        known = ModelCapability(identity, provider, tier, capability, 0.80, 3.10, center)

    def price(*keys: str, default: float) -> float:
        for key in keys:
            try:
                value = float(candidate.get(key))
                if math.isfinite(value) and value >= 0:
                    return value
            except (TypeError, ValueError, OverflowError):
                pass
        return default

    return (
        ModelCapability(
            model=identity,
            provider=provider,
            tier=tier,
            capability=known.capability,
            input_usd=price(
                "effective_input_usd_per_1m", "input_usd_per_1m", default=known.input_usd
            ),
            output_usd=price(
                "effective_output_usd_per_1m",
                "output_usd_per_1m",
                default=known.output_usd,
            ),
            difficulty_center=known.difficulty_center,
            skills=known.skills,
            overall_win_rate=known.overall_win_rate,
            speed_score=known.speed_score,
            refusal_only=known.refusal_only,
        ),
        canonical or identity,
    )


def _reads_media(candidate: Mapping[str, Any]) -> bool:
    """A candidate Go flags text-only cannot read images, audio or documents."""
    capabilities = candidate.get("capabilities")
    if not isinstance(capabilities, Mapping):
        return True
    return capabilities.get("supports_images") is not False


def normalize_candidates(
    candidates: Sequence[Mapping[str, Any]] | None,
    candidate_models: Sequence[str] | None = None,
    candidate_providers: Mapping[str, str] | None = None,
    table: Mapping[str, ModelCapability] | None = None,
) -> list[dict[str, Any]]:
    table = table or default_capability_table()
    if candidates:
        normalized = [
            dict(candidate)
            for candidate in candidates
            if isinstance(candidate, Mapping) and any(_candidate_names(candidate))
        ]
        if not normalized:
            raise ValueError("candidates contains no resolvable model identity")
        return normalized
    if candidate_models:
        return [
            {
                "roster_id": model,
                "catalog_id": model,
                "provider": (candidate_providers or {}).get(
                    model, table[model].provider if model in table else "openrouter"
                ),
            }
            for model in candidate_models
            if isinstance(model, str) and model
        ]
    return [
        {"roster_id": model, "catalog_id": model, "provider": capability.provider}
        for model, capability in table.items()
    ]


_CODING_DOMAIN = re.compile(
    r"(?:```|\bcode\b|\bcoding\b|\bdebug\b|\bbug\b|\brefactor\b|\bfunction\b|"
    r"\bpython\b|\bgo\b|\brust\b|\bjavascript\b|\btypescript\b|\bsql\b|\bapi\b|\btest(?:s|ing)?\b)",
    re.IGNORECASE,
)
_REASONING_DOMAIN = re.compile(
    r"(?:\breason(?:ing)?\b|\bprove\b|\banaly[sz]e\b|\bdesign\b|\btrade-?offs?\b|"
    r"\boptimi[sz]e\b|\bsecurity audit\b|\bdistributed systems?\b)",
    re.IGNORECASE,
)


def classify_task_domain(request: Mapping[str, Any], stage1: Stage1Features) -> str:
    """Classify locally from Stage 1 signals, without another model call."""
    explicit = str(request.get("task_domain") or request.get("domain") or "").lower()
    if explicit in {"coding", "reasoning", "tools", "general"}:
        return explicit
    if stage1.has_tools or stage1.tool_call_count or stage1.consecutive_tool_errors:
        return "tools"
    latest = request.get("latest_user_text")
    prompt = request.get("prompt_text")
    text = str(latest or prompt or "")
    if _CODING_DOMAIN.search(text):
        return "coding"
    if _REASONING_DOMAIN.search(text):
        return "reasoning"
    return "general"


def score_candidates(
    difficulty: float,
    stage1: Stage1Features,
    candidates: Sequence[Mapping[str, Any]],
    quality_price_bias: float = 0.5,
    *,
    table: Mapping[str, ModelCapability] | None = None,
    reason: str = REASON_STAGE2,
    forced_model: str | None = None,
    preferred_models: Sequence[str] | None = None,
    task_domain: str | None = None,
    route_share: Mapping[str, float] | None = None,
    route_count: int = 0,
    refusal_detected: bool = False,
    routing: RoutingPrefs | None = None,
) -> ScoreDecision:
    """Rank by difficulty-fit skill and speed, then save cost inside near-ties.

    A media turn (`stage1.has_images`) drops text-only candidates and is served
    by the cheapest healthy candidate that can read the attachment.

    `routing` carries the operator preferences from `config/nuri-models.yaml`.
    Each one can be switched off, in which case it leaves the decision untouched.

    Candidate set rule: the scorer ranks exactly what Go offers and adds
    nothing. It does not restrict ranking to the pool table. Go owns pool
    discipline and already filters candidates before calling the sidecar, and
    a model that is on offer but not yet in the table is an untrained newcomer:
    it keeps its roster identity, gets a tier-derived default capability and
    can win its place by being tried. The only ids dropped here are the ones
    the pool file explicitly disables, zero-winners, text-only routes on a
    media turn and refusal-only routes without a refusal signal.
    """
    routing = routing or DEFAULT_ROUTING_PREFS
    table = table or default_capability_table()
    normalized = normalize_candidates(candidates, table=table)
    if isinstance(table, CapabilityTable) and table.disabled:
        configured_ids = table.keys() | table.disabled
        normalized = [
            candidate for candidate in normalized
            if _canonical_name(_candidate_names(candidate), configured_ids) not in table.disabled
        ]
        if not normalized:
            raise ValueError("no eligible candidates after dropping disabled models")
    normalized = [
        candidate
        for candidate in normalized
        if _candidate_capability(candidate, table)[0].overall_win_rate != 0.0
    ]
    if not normalized:
        raise ValueError("no eligible candidates after dropping zero-win models")
    if stage1.has_images:
        normalized = [candidate for candidate in normalized if _reads_media(candidate)]
        if not normalized:
            raise ValueError(
                "no eligible candidates: every candidate is text-only for this media turn"
            )
    if not refusal_detected:
        # Abliterated models must never win ordinary traffic, even when forced
        # or preferred: an explicit refusal signal is the only way in.
        normalized = [
            candidate
            for candidate in normalized
            if not _candidate_capability(candidate, table)[0].refusal_only
        ]
        if not normalized:
            raise ValueError(
                "no eligible candidates: refusal-only models need a refusal signal"
            )
    preferred = {model for model in (preferred_models or []) if model}
    if preferred:
        preferred_candidates = [
            candidate
            for candidate in normalized
            if preferred.intersection(_candidate_names(candidate))
        ]
        if preferred_candidates:
            normalized = preferred_candidates
    difficulty = min(1.0, max(0.0, float(difficulty)))
    try:
        bias = float(quality_price_bias)
    except (TypeError, ValueError, OverflowError):
        bias = 0.5
    bias = min(1.0, max(0.0, bias)) if math.isfinite(bias) else 0.5
    quality_weight = 0.65 + 0.30 * bias
    domain = (
        task_domain
        if task_domain in {"coding", "reasoning", "tools", "general"}
        else "tools"
        if stage1.has_tools or stage1.tool_call_count or stage1.consecutive_tool_errors
        else "general"
    )
    scores: dict[str, float] = {}
    ranking_quality: list[float] = []
    over_cap: list[bool] = []
    pool_wide = len(normalized) >= COLLAPSE_CAP_MIN_POOL
    fair_share = 1.0 / len(normalized) if pool_wide else 0.0
    utilities: list[
        tuple[float, float, float, int, Mapping[str, Any], ModelCapability, str]
    ] = []
    escalate = (
        routing.escalation_enabled
        and stage1.consecutive_tool_errors >= routing.escalation_threshold
    )
    hard_turn = difficulty >= 0.70 or escalate
    for index, candidate in enumerate(normalized):
        capability, canonical = _candidate_capability(candidate, table)
        identity = capability.model
        fit = max(0.0, 1.0 - abs(difficulty - capability.difficulty_center))
        skill = capability.skills.get(domain)
        learned_quality = skill if skill is not None else capability.capability
        if hard_turn:
            # On hard turns, a high center marks frontier suitability; closeness
            # would incorrectly favor mid-tier models at the high-band boundary.
            quality = 0.35 * learned_quality + 0.65 * capability.difficulty_center
        elif difficulty < 0.45 and routing.speed_bonus_enabled:
            # Straightforward turns value throughput over frontier headroom.
            quality = (
                (1.0 - routing.speed_bonus_easy_quality) * learned_quality
                + routing.speed_bonus_easy_quality * capability.speed_score
            )
        else:
            quality = 0.55 * learned_quality + 0.45 * fit
        if refusal_detected and capability.refusal_only:
            quality += REFUSAL_ONLY_QUALITY_EDGE * learned_quality
        estimated_output_tokens = 512
        estimated_cost = (
            stage1.estimated_input_tokens * capability.input_usd
            + estimated_output_tokens * capability.output_usd
        ) / 1_000_000
        cost = min(1.0, math.log1p(estimated_cost * 1000) / math.log1p(25))
        speed_bonus = (
            (1.0 - difficulty) * routing.speed_bonus_weight * capability.speed_score
            if routing.speed_bonus_enabled and not hard_turn
            else 0.0
        )
        try:
            share = float(
                (route_share or {}).get(
                    canonical, (route_share or {}).get(identity, 0.0)
                )
            )
        except (TypeError, ValueError, OverflowError):
            share = 0.0
        share = min(1.0, max(0.0, share)) if math.isfinite(share) else 0.0
        collapse_penalty = 0.0
        dampened = routing.anti_collapse_enabled and route_count >= COLLAPSE_MIN_ROUTES
        if dampened:
            collapse_penalty = COLLAPSE_SOFT_SLOPE * max(0.0, share - COLLAPSE_SOFT_SHARE)
            if pool_wide:
                collapse_penalty += routing.anti_collapse_penalty * max(
                    0.0, share - fair_share
                )
        over_cap.append(
            dampened and pool_wide and share > routing.anti_collapse_max_share
        )
        utility = min(
            1.0,
            max(
                0.0,
                quality_weight * quality
                - (1.0 - quality_weight) * cost
                + speed_bonus
                - collapse_penalty,
            ),
        )
        scores[identity] = max(scores.get(identity, 0.0), utility)
        ranking_quality.append(quality + speed_bonus - collapse_penalty)
        utilities.append(
            (utility, quality, estimated_cost, index, candidate, capability, canonical)
        )

    # An over-cap model stays scored for observability but must yield selection.
    selectable = utilities
    if any(over_cap):
        under_cap = [item for item in utilities if not over_cap[item[3]]]
        if under_cap:
            selectable = under_cap

    chosen = None
    if escalate and any(
        item[5].skills.get("coding") is not None or item[5].skills.get("tools") is not None
        for item in selectable
    ):
        chosen = max(
            selectable,
            key=lambda item: (
                max(item[5].skills.get("coding", 0.0), item[5].skills.get("tools", 0.0)),
                item[1],
                -item[2],
                -item[3],
            ),
        )
    elif forced_model:
        forced = [
            item
            for item in utilities
            if forced_model in _candidate_names(item[4]) or forced_model == item[6]
        ]
        if forced:
            chosen = forced[0]
    if chosen is None and stage1.has_images:
        chosen = min(
            selectable,
            key=lambda item: (item[2], -ranking_quality[item[3]], item[3]),
        )
    if chosen is None:
        top_rank = max(ranking_quality[item[3]] for item in selectable)
        band = routing.near_tie_width if routing.near_tie_enabled else 0.0
        near_ties = [
            item
            for item in selectable
            if ranking_quality[item[3]] >= top_rank - band - 1e-12
        ]
        chosen = min(
            near_ties,
            key=lambda item: (item[2], -ranking_quality[item[3]], item[3]),
        )

    utility, quality, estimated_cost, _, candidate, capability, canonical = chosen
    configured = table.get(canonical)
    if not (forced_model or preferred) and configured and capability.provider != configured.provider:
        for _, _, cost, _, endpoint, peer, model in selectable:
            if (
                model == canonical
                and peer.model == capability.model
                and peer.provider == configured.provider
                and cost == estimated_cost
            ):
                candidate, capability = endpoint, peer
                break
    return ScoreDecision(
        model=canonical,
        selected_roster_id=capability.model,
        provider=capability.provider,
        difficulty=difficulty,
        score=utility,
        candidate_scores=scores,
        policy_label=policy_label(difficulty),
        reason=reason,
        selected_arm_id=str(candidate.get("arm_id") or ""),
        domain=domain,
        quality_score=quality,
        estimated_cost_usd=estimated_cost,
        effort=thinking_effort(difficulty, stage1),
    )


def _quality_price_bias(request: Mapping[str, Any]) -> float:
    value = request.get("quality_bias")
    knobs = request.get("routing_knobs")
    if value is None and isinstance(knobs, Mapping):
        value = knobs.get("quality_bias")
    try:
        return float(value) if value is not None else 0.5
    except (TypeError, ValueError, OverflowError):
        return 0.5


def _embedding_from_payload(payload: Any) -> Sequence[float]:
    if isinstance(payload, Mapping):
        vector = payload.get("embedding")
        if vector is None and isinstance(payload.get("embeddings"), list):
            vectors = payload["embeddings"]
            vector = vectors[0] if len(vectors) == 1 else None
        if vector is None and isinstance(payload.get("data"), list):
            data = payload["data"]
            vector = data[0].get("embedding") if len(data) == 1 and isinstance(data[0], Mapping) else None
        if isinstance(vector, list):
            validated = np.asarray(vector, dtype=np.float32)
            if validated.shape != (EMBEDDING_DIM,) or not np.isfinite(validated).all():
                raise ValueError("embedder must return 512 finite values")
            return validated.tolist()
    raise ValueError("embedder response has no single embedding")


class NuriScorer:
    """Async request pipeline with strict embed and total-route deadlines."""

    def __init__(
        self,
        artifact: LoadedArtifact,
        *,
        table: Mapping[str, ModelCapability] | None = None,
        http_client: httpx.AsyncClient | None = None,
        embedder_url: str | None = None,
        embed_timeout_ms: float | None = None,
        route_deadline_ms: float | None = None,
        routing: RoutingPrefs | None = None,
    ):
        self.xgb = XGBoostScorer(artifact)
        self.artifact = artifact
        self.table = table or default_capability_table()
        self.routing = routing or DEFAULT_ROUTING_PREFS
        self.http_client = http_client
        self.embedder_url = (
            embedder_url if embedder_url is not None else os.environ.get("NURI_EMBEDDER_URL", "")
        ).strip()
        self.embed_timeout_ms = (
            float(embed_timeout_ms)
            if embed_timeout_ms is not None
            else float(os.environ.get("NURI_EMBED_TIMEOUT_MS", "180"))
        )
        configured_deadline = (
            float(route_deadline_ms)
            if route_deadline_ms is not None
            else float(os.environ.get("NURI_ROUTE_BUDGET_MS", "240"))
        )
        # Reserve time for serialization and Go's own fallback within its sidecar deadline.
        self.route_deadline_ms = max(5.0, configured_deadline)
        self.embed_timeout_ms = max(1.0, self.embed_timeout_ms)
        self._executor = concurrent.futures.ThreadPoolExecutor(
            max_workers=1, thread_name_prefix="nuri-xgb"
        )
        self._route_history: deque[str] = deque(maxlen=200)
        self._route_lock = threading.Lock()

    def record_route(self, model: str) -> None:
        if model:
            with self._route_lock:
                self._route_history.append(model)

    def routing_stats(self) -> dict[str, Any]:
        with self._route_lock:
            history = tuple(self._route_history)
        counts = Counter(history)
        total = len(history)
        shares = {model: count / total for model, count in sorted(counts.items())}
        return {
            "route_count": total,
            "route_window": 200,
            "route_share": shares,
            "collapse_warning": any(share > 0.80 for share in shares.values()),
        }

    def close(self) -> None:
        self._executor.shutdown(wait=False, cancel_futures=True)

    async def _embed(self, text: str, timeout_s: float) -> Sequence[float]:
        if self.http_client is None or not self.embedder_url:
            raise ValueError("embedder is disabled")
        response = await self.http_client.post(
            self.embedder_url,
            json={"text": text},
            timeout=timeout_s,
        )
        response.raise_for_status()
        return _embedding_from_payload(response.json())

    def _remaining_s(self, started: float) -> float:
        return self.route_deadline_ms / 1000 - (time.perf_counter() - started)

    def _decision(
        self,
        request: Mapping[str, Any],
        features: Stage1Features,
        difficulty: float,
        reason: str,
        forced_model: str | None = None,
    ) -> ScoreDecision:
        candidates = request.get("candidates") or normalize_candidates(
            None,
            request.get("candidate_models") or [],
            request.get("candidate_providers") or {},
            self.table,
        )
        routing = self.routing_stats()
        return score_candidates(
            difficulty,
            features,
            candidates,
            _quality_price_bias(request),
            table=self.table,
            reason=reason,
            forced_model=forced_model,
            preferred_models=request.get("preferred_models") or [],
            task_domain=classify_task_domain(request, features),
            route_share=routing["route_share"],
            route_count=routing["route_count"],
            refusal_detected=refusal_signal(request),
            routing=self.routing,
        )

    def _fallback(
        self, request: Mapping[str, Any], features: Stage1Features
    ) -> ScoreDecision:
        difficulty = min(
            1.0,
            0.20
            + 0.15 * float(features.has_tools)
            + 0.20 * float(features.has_images)
            + min(0.35, features.estimated_input_tokens / 10000),
        )
        return self._decision(
            request, features, difficulty, REASON_FALLBACK, DEFAULT_MODEL
        )

    def _outcome(
        self,
        decision: ScoreDecision,
        features: Stage1Features,
        started: float,
        select_started: float,
        embed_ms: float,
        embedder_status: str,
    ) -> RouteOutcome:
        self.record_route(decision.model)
        now = time.perf_counter()
        return RouteOutcome(
            decision=decision,
            stage1=features,
            embed_ms=embed_ms,
            select_ms=(now - select_started) * 1000,
            route_ms=(now - started) * 1000,
            embedder_status=embedder_status,
        )

    async def route(self, request: Mapping[str, Any]) -> RouteOutcome:
        started = time.perf_counter()
        features = extract_stage1(request)
        rule = deterministic_rule(request, features)
        if rule is not None:
            decision = self._decision(
                request, features, rule.difficulty, REASON_STAGE1, rule.target_model
            )
            return self._outcome(
                decision, features, started, started, 0.0, "not_needed"
            )

        embedding: Sequence[float] | None = None
        embedder_status = "disabled"
        embed_ms = 0.0
        remaining = self._remaining_s(started)
        if self.http_client is not None and self.embedder_url and remaining > 0.009:
            embedder_status = "pending"
            embed_started = time.perf_counter()
            timeout_s = min(self.embed_timeout_ms / 1000, remaining - 0.008)
            text = str(request.get("latest_user_text") or request.get("prompt_text") or "")
            try:
                embedding = await asyncio.wait_for(
                    self._embed(text, timeout_s), timeout=timeout_s
                )
                embedder_status = "ok"
            except (asyncio.TimeoutError, httpx.HTTPError, ValueError):
                embedding = None
                embedder_status = "unavailable"
            embed_ms = (time.perf_counter() - embed_started) * 1000

        select_started = time.perf_counter()
        remaining = self._remaining_s(started)
        try:
            if embedder_status == "unavailable":
                # An embedder failure must not force MiniMax: feature-only inference
                # preserves skill-, speed-, and cost-aware candidate selection.
                difficulty = self.xgb.predict_difficulty(None, features)
            else:
                loop = asyncio.get_running_loop()
                difficulty = await asyncio.wait_for(
                    loop.run_in_executor(
                        self._executor, self.xgb.predict_difficulty, embedding, features
                    ),
                    timeout=remaining - 0.003,
                )
            decision = self._decision(request, features, difficulty, REASON_STAGE2)
        except Exception:
            # XGBoost or feature failures degrade to the bounded deterministic policy.
            decision = self._fallback(request, features)
        return self._outcome(
            decision, features, started, select_started, embed_ms, embedder_status
        )
