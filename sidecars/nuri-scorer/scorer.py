"""Part 1 difficulty inference and Part 2 live-pool utility mapping.

Routing is learned and measured, never hand-tuned. A turn's difficulty comes
from the trained XGBoost model; every candidate's quality and cost come from
its measured profile in config/nuri-models.yaml (per-topic win rate, refusal
rate, served-turn latency, price). The only tunable is the quality-vs-cost
weight. Uncallable models are excluded by availability filtering, never by a
routing rule; collapse_warning is reported but never scored; refusal-only
models stay gated on the trained refusal-detector signal.
"""

from __future__ import annotations

import asyncio
import concurrent.futures
import math
import os
import re
import threading
import time
from collections import Counter, deque
from dataclasses import dataclass
from typing import Any, Mapping, Sequence

import httpx
import numpy as np
import xgboost as xgb

from artifacts import LoadedArtifact
from capability_table import ModelCapability, default_capability_table
from stage1 import EMBEDDING_DIM, FEATURE_NAMES, Stage1Features, extract_stage1

REASON_STAGE2 = "nuri_stage2_xgb"
REASON_FALLBACK = "nuri_fallback"
MIN_DIFFICULTY_ARTIFACT_VERSION = (0, 3, 0)

# The single documented routing weight. 0.5 prices a unit of measured quality
# and a unit of relative cost equally, 1.0 is quality-only, 0.0 is cost-only.
# The auto-improve loop tunes it from data; nothing else in this module is
# tunable.
QUALITY_COST_WEIGHT_ENV = "NURI_QUALITY_COST_WEIGHT"
DEFAULT_QUALITY_COST_WEIGHT = 0.5
# Only used when the trained model failed and the pool has no measured centre.
NEUTRAL_DIFFICULTY = 0.5
# Refusal-detector operating point for the refusal-only gate.
REFUSAL_MIN_CONFIDENCE_DEFAULT = 0.80
# Reporting only: collapse_warning never changes a score.
COLLAPSE_WARNING_SHARE = 0.80
ROUTE_WINDOW = 200
_TOKENS_PER_MILLION = 1_000_000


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


def difficulty_bands(table: Mapping[str, ModelCapability]) -> tuple[float, float]:
    """Terciles of the pool's measured difficulty centres.

    Difficulty labels and effort bands are read from the same measured data the
    score uses, so calibration moves them instead of leaving hard-coded cutoffs.
    """
    centers = sorted(
        float(entry.difficulty_center)
        for entry in table.values()
        if entry.difficulty_center is not None
    )
    if not centers:
        return 0.0, 1.0
    return centers[len(centers) // 3], centers[(2 * len(centers)) // 3]


def _bands_label(level: float, bands: tuple[float, float] | None) -> str:
    low, high = bands if bands is not None else (0.0, 1.0)
    if level < low:
        return EFFORT_LOW
    if level < high:
        return EFFORT_MEDIUM
    return EFFORT_HIGH


def policy_label(difficulty: float, bands: tuple[float, float] | None = None) -> str:
    return _bands_label(difficulty, bands)


def thinking_effort(
    difficulty: float, bands: tuple[float, float] | None = None
) -> str:
    """Map predicted difficulty onto the pool's measured effort bands."""
    try:
        level = float(difficulty)
    except (TypeError, ValueError, OverflowError):
        level = 0.0
    if not math.isfinite(level):
        level = 0.0
    return _bands_label(level, bands)


def _candidate_names(candidate: Mapping[str, Any]) -> tuple[str, ...]:
    return tuple(
        str(candidate.get(key) or "")
        for key in ("roster_id", "catalog_id", "upstream_id")
    )


def _canonical_name(names: Sequence[str], table: Mapping[str, ModelCapability]) -> str:
    """Resolve a candidate id to its configured pool entry, ignoring variant suffixes."""
    for name in names:
        if name in table:
            return name
    for name in names:
        base = name.split(":", 1)[0]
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
        # No measured profile yet: every measured field stays unknown and is
        # filled from the candidate pool, never from a tier prior.
        known = ModelCapability(model=identity, provider=provider, tier=tier)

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
            latency_ms=known.latency_ms,
            refusal_rate=known.refusal_rate,
            refusal_only=known.refusal_only,
        ),
        canonical or identity,
    )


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


def _pool_median(values: Sequence[float | None]) -> float | None:
    """Median of the measurements present; None when nothing was measured."""
    measured = sorted(value for value in values if value is not None)
    if not measured:
        return None
    middle = len(measured) // 2
    if len(measured) % 2:
        return measured[middle]
    return (measured[middle - 1] + measured[middle]) / 2.0


def measured_win_rate(capability: ModelCapability, domain: str) -> float | None:
    """Measured win rate for the turn's topic, else the measured overall rate."""
    if domain in capability.skills:
        return float(capability.skills[domain])
    if capability.overall_win_rate is not None:
        return float(capability.overall_win_rate)
    if capability.capability is not None:
        return float(capability.capability)
    return None


def _measured_latency(capability: ModelCapability) -> float | None:
    if capability.latency_ms is None or capability.latency_ms <= 0.0:
        return None
    return float(capability.latency_ms)


def _measured_refusal_rate(capability: ModelCapability) -> float | None:
    if capability.refusal_rate is None:
        return None
    return min(1.0, max(0.0, float(capability.refusal_rate)))


def quality_cost_weight(value: float | None = None) -> float:
    """Resolve the single quality-vs-cost weight, clamped to [0, 1]."""
    if value is None:
        value = os.environ.get(QUALITY_COST_WEIGHT_ENV)
    if value is None or value == "":
        return DEFAULT_QUALITY_COST_WEIGHT
    try:
        parsed = float(value)
    except (TypeError, ValueError, OverflowError):
        return DEFAULT_QUALITY_COST_WEIGHT
    if not math.isfinite(parsed):
        return DEFAULT_QUALITY_COST_WEIGHT
    return min(1.0, max(0.0, parsed))


def _expected_output_tokens(request: Mapping[str, Any] | None) -> int:
    """Go's expected output size, else the previous turn's measured size."""
    if not isinstance(request, Mapping):
        return 0
    knobs = request.get("routing_knobs")
    knobs = knobs if isinstance(knobs, Mapping) else {}
    expected = knobs.get("expected_output_tokens")
    if isinstance(expected, int) and not isinstance(expected, bool) and expected >= 0:
        return expected
    prior = request.get("prior_output_tokens")
    if isinstance(prior, int) and not isinstance(prior, bool) and prior > 0:
        return prior
    return 0


def _candidate_cost(
    candidate: Mapping[str, Any],
    capability: ModelCapability,
    stage1: Stage1Features,
    request: Mapping[str, Any] | None,
) -> float:
    """Measured price of the turn: Go's effective estimate, or price x tokens."""
    effective = candidate.get("effective_estimated_cost_usd")
    if (
        isinstance(effective, (int, float))
        and not isinstance(effective, bool)
        and math.isfinite(float(effective))
    ):
        return max(0.0, float(effective))
    output_tokens = _expected_output_tokens(request)
    return (
        stage1.estimated_input_tokens * capability.input_usd
        + output_tokens * capability.output_usd
    ) / _TOKENS_PER_MILLION


def score_candidates(
    difficulty: float,
    stage1: Stage1Features,
    candidates: Sequence[Mapping[str, Any]],
    quality_price_bias: float | None = None,
    *,
    table: Mapping[str, ModelCapability] | None = None,
    reason: str = REASON_STAGE2,
    forced_model: str | None = None,
    preferred_models: Sequence[str] | None = None,
    task_domain: str | None = None,
    refusal_detected: bool = False,
    request: Mapping[str, Any] | None = None,
) -> ScoreDecision:
    """Rank candidates by trained difficulty x measured profile.

    Quality is measured topic win rate x (1 - measured refusal rate) x
    difficulty fit against the measured centre x measured relative speed.
    Cost is the measured turn price relative to the cheapest candidate.  The
    only weight is ``quality_price_bias`` (the quality-vs-cost weight); there
    is no near-tie band, provider pin, speed bonus or collapse penalty.
    """
    table = default_capability_table() if table is None else table
    resolved = [
        (candidate, *_candidate_capability(candidate, table))
        for candidate in normalize_candidates(candidates, table=table)
    ]
    resolved = [item for item in resolved if item[1].overall_win_rate != 0.0]
    if not resolved:
        raise ValueError("no eligible candidates after dropping zero-win models")
    if not refusal_detected:
        # Abliterated models must never win ordinary traffic, even when forced
        # or preferred: the trained refusal-detector signal is the only way in.
        resolved = [item for item in resolved if not item[1].refusal_only]
        if not resolved:
            raise ValueError(
                "no eligible candidates: refusal-only models need a refusal signal"
            )
    preferred = {model for model in (preferred_models or []) if model}
    if preferred:
        restricted = [
            item for item in resolved if preferred.intersection(_candidate_names(item[0]))
        ]
        if restricted:
            resolved = restricted
    elif not forced_model:
        # Restrict automatic routing to the configured pool whenever at least
        # one pool model is present in Go's candidate list. Membership comes
        # from config/nuri-models.yaml; the provider binding is not pinned.
        pool = [item for item in resolved if item[2]]
        if pool:
            resolved = pool
    if forced_model:
        forced = [
            item
            for item in resolved
            if forced_model in _candidate_names(item[0]) or forced_model == item[2]
        ]
        if not forced:
            raise ValueError("forced model is not an eligible candidate")
        resolved = forced

    difficulty = min(1.0, max(0.0, float(difficulty)))
    weight = quality_cost_weight(quality_price_bias)
    domain = (
        task_domain
        if task_domain in {"coding", "reasoning", "tools", "general"}
        else "tools"
        if stage1.has_tools or stage1.tool_call_count or stage1.consecutive_tool_errors
        else "general"
    )
    bands = difficulty_bands(table)

    normalized = [item[0] for item in resolved]
    capabilities = [item[1] for item in resolved]
    canonicals = [item[2] for item in resolved]
    identities = [capability.model for capability in capabilities]
    win_rates = [measured_win_rate(capability, domain) for capability in capabilities]
    refusal_rates = [_measured_refusal_rate(capability) for capability in capabilities]
    latencies = [_measured_latency(capability) for capability in capabilities]
    centers = [
        float(capability.difficulty_center)
        if capability.difficulty_center is not None
        else None
        for capability in capabilities
    ]
    costs = [
        _candidate_cost(candidate, capability, stage1, request)
        for candidate, capability in zip(normalized, capabilities)
    ]
    pool_win_rate = _pool_median(win_rates)
    pool_refusal_rate = _pool_median(refusal_rates)
    pool_latency = _pool_median(latencies)
    pool_center = _pool_median(centers)
    fastest = min((value for value in latencies if value is not None), default=None)
    cheapest = min(costs)

    scores: dict[str, float] = {}
    utilities: list[
        tuple[float, float, float, int, Mapping[str, Any], ModelCapability, str]
    ] = []
    for index, (candidate, capability) in enumerate(zip(normalized, capabilities)):
        win_rate = win_rates[index]
        if win_rate is None:
            win_rate = pool_win_rate if pool_win_rate is not None else 1.0
        refusal_rate = refusal_rates[index]
        if refusal_rate is None:
            refusal_rate = pool_refusal_rate if pool_refusal_rate is not None else 0.0
        latency = latencies[index] if latencies[index] is not None else pool_latency
        relative_speed = fastest / latency if fastest is not None and latency else 1.0
        center = centers[index] if centers[index] is not None else pool_center
        fit = 1.0 if center is None else max(0.0, 1.0 - abs(difficulty - center))
        quality = (
            min(1.0, max(0.0, win_rate))
            * (1.0 - refusal_rate)
            * fit
            * relative_speed
        )
        estimated_cost = costs[index]
        relative_cost = 1.0 - cheapest / estimated_cost if estimated_cost > 0.0 else 0.0
        raw_utility = weight * quality - (1.0 - weight) * relative_cost
        utility = min(1.0, max(0.0, raw_utility))
        scores[identities[index]] = utility
        utilities.append(
            (
                raw_utility,
                quality,
                estimated_cost,
                index,
                candidate,
                capability,
                canonicals[index],
            )
        )

    # Ranking keeps the signed utility so cost-only selection can separate a
    # cheap candidate from an expensive one instead of tying both at zero.
    chosen = max(
        utilities,
        key=lambda item: (item[0], item[1], -item[2], -item[3]),
    )
    _, quality, estimated_cost, _, candidate, capability, canonical = chosen
    utility = scores[capability.model]
    return ScoreDecision(
        model=canonical,
        selected_roster_id=capability.model,
        provider=capability.provider,
        difficulty=difficulty,
        score=utility,
        candidate_scores=scores,
        policy_label=policy_label(difficulty, bands),
        reason=reason,
        selected_arm_id=str(candidate.get("arm_id") or ""),
        domain=domain,
        quality_score=quality,
        estimated_cost_usd=estimated_cost,
        effort=thinking_effort(difficulty, bands),
    )


def _quality_price_bias(request: Mapping[str, Any]) -> float | None:
    """Read the installation quality-vs-cost weight; None lets the scorer default."""
    value = request.get("quality_bias")
    knobs = request.get("routing_knobs")
    if value is None and isinstance(knobs, Mapping):
        value = knobs.get("quality_bias")
    try:
        return float(value) if value is not None else None
    except (TypeError, ValueError, OverflowError):
        return None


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
    ):
        match = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)", str(artifact.artifact_id))
        version = tuple(int(part) for part in match.groups()) if match else (0, 0, 0)
        if version < MIN_DIFFICULTY_ARTIFACT_VERSION:
            raise ValueError("nuri scorer requires XGBoost difficulty artifact v0.3.0+")
        self.xgb = XGBoostScorer(artifact)
        self.artifact = artifact
        self.table = table or default_capability_table()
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
        self._route_history: deque[str] = deque(maxlen=ROUTE_WINDOW)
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
            "route_window": ROUTE_WINDOW,
            "route_share": shares,
            # Report-only: measured concentration for operators and the
            # auto-improve loop. It never feeds a routing score.
            "collapse_warning": any(share > COLLAPSE_WARNING_SHARE for share in shares.values()),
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
            refusal_detected=refusal_signal(request),
            request=request,
        )

    def _fallback(
        self, request: Mapping[str, Any], features: Stage1Features
    ) -> ScoreDecision:
        """Degrade without a hand-written difficulty or a pinned model.

        The fallback difficulty is the pool's measured median difficulty
        centre, so the same measured-profile ranking still chooses the model.
        """
        difficulty = _pool_median(
            [
                float(entry.difficulty_center)
                if entry.difficulty_center is not None
                else None
                for entry in self.table.values()
            ]
        )
        if difficulty is None:
            difficulty = NEUTRAL_DIFFICULTY
        return self._decision(request, features, difficulty, REASON_FALLBACK)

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
        # Every turn goes through the trained difficulty model: there is no
        # deterministic shortcut that picks a model or a difficulty band.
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
                # An embedder failure still runs the trained model on
                # feature-only inputs; no hand-written fallback policy.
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
