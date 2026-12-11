"""Part 1 difficulty inference and Part 2 live-pool utility mapping."""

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
from capability_table import (
    DEFAULT_MODEL,
    ExceptionPathConfig,
    ModelCapability,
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
# collapses onto it. Past this share a model yields to a healthy peer outright,
# but only when the pool is wide enough that yielding cannot empty it.
COLLAPSE_SHARE_CAP = 0.60
COLLAPSE_CAP_MIN_POOL = 3
COLLAPSE_MIN_ROUTES = 10
# Wide pools also starve: a model can sit far above its fair share without ever
# reaching the cap, and its peers then get no traffic at all. This slope charges
# for the excess over an even split so the next healthy peer can win the turn.
COLLAPSE_FAIR_SLOPE = 0.50

# Abliterated / uncensored models are gated: they never compete unless the
# request carries a refusal signal. On a refusal turn they get a small edge
# proportional to their own measured quality, so the preference stays data-driven.
REFUSAL_ONLY_QUALITY_EDGE = 0.05
REFUSAL_MIN_CONFIDENCE_DEFAULT = 0.80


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
EFFORT_XHIGH = "xhigh"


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


def _flag(value: Any) -> bool:
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)) and math.isfinite(value):
        return value != 0
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "on", "active", "triggered"}
    return False


def _reaches_failure_threshold(value: Any, minimum: int) -> bool:
    if isinstance(value, bool) or value is None:
        return False
    try:
        count = float(value)
    except (TypeError, ValueError, OverflowError):
        return False
    return math.isfinite(count) and count >= minimum


def exception_path_signal(
    request: Mapping[str, Any], stage1: Stage1Features, min_failures: int = 3
) -> bool:
    try:
        threshold = max(1, int(min_failures))
    except (TypeError, ValueError, OverflowError):
        threshold = 3
    for key in (
        "exception_path",
        "exception",
        "exception_signal",
        "is_exception",
        "exception_triggered",
        "exception_path_triggered",
    ):
        value = request.get(key)
        if _flag(value):
            return True
        if not isinstance(value, Mapping):
            continue
        if key == "exception":
            if value.get("stuck") is True and _reaches_failure_threshold(
                value.get("consecutive_failures"), threshold
            ):
                return True
            continue
        if any(_flag(value.get(name)) for name in ("active", "triggered", "signal")):
            return True
        if key == "exception_path":
            for count_key in ("failure_count", "consecutive_failures", "failures", "count"):
                if count_key in value and _reaches_failure_threshold(value[count_key], threshold):
                    return True
    for key in (
        "failure_count",
        "consecutive_failures",
        "failed_turns",
        "exception_failures",
        "previous_failures",
        "previous_attempts_failed",
    ):
        if key in request and _reaches_failure_threshold(request[key], threshold):
            return True
    return stage1.consecutive_tool_errors >= threshold


def exception_min_failures() -> int:
    try:
        configured = int(os.environ.get("NURI_EXCEPTION_MIN_FAILURES", "3"))
    except (TypeError, ValueError, OverflowError):
        configured = 3
    return max(1, configured)


def exception_signal(
    request: Mapping[str, Any], min_failures: int | None = None
) -> bool:
    threshold = exception_min_failures() if min_failures is None else max(1, int(min_failures))
    payload = request.get("exception")
    if isinstance(payload, Mapping) and payload.get("stuck") is True:
        return _reaches_failure_threshold(
            payload.get("consecutive_failures"), threshold
        )
    return _reaches_failure_threshold(
        request.get("previous_attempts_failed"), threshold
    )


def thinking_effort(
    difficulty: float,
    stage1: Stage1Features,
    exception_only: bool = False,
) -> str:
    """Map predicted difficulty and exception evidence to a thinking-effort level."""
    try:
        level = float(difficulty)
    except (TypeError, ValueError, OverflowError):
        level = 0.0
    if not math.isfinite(level):
        level = 0.0
    if exception_only:
        if level >= 0.70 or stage1.consecutive_tool_errors >= 2:
            return EFFORT_XHIGH
        return EFFORT_MEDIUM
    if stage1.consecutive_tool_errors >= 2:
        return EFFORT_HIGH
    if level < 0.35:
        return EFFORT_LOW
    if level < 0.70:
        return EFFORT_MEDIUM
    return EFFORT_HIGH


def exception_thinking_effort(
    difficulty: float, stage1: Stage1Features, exception_signal: bool = True
) -> str:
    return thinking_effort(difficulty, stage1, exception_only=exception_signal)


def _candidate_names(candidate: Mapping[str, Any]) -> tuple[str, ...]:
    return tuple(
        str(candidate.get(key) or "")
        for key in ("roster_id", "catalog_id", "upstream_id")
    )


def _candidate_exception_only(
    candidate: Mapping[str, Any], default: bool = False
) -> bool:
    value = candidate.get("exception_only")
    if value is None:
        capabilities = candidate.get("capabilities")
        if isinstance(capabilities, Mapping):
            value = capabilities.get("exception_only")
    if value is None:
        return default
    return _flag(value)


def _canonical_name(names: Sequence[str], table: Mapping[str, ModelCapability]) -> str:
    """Resolve a candidate id to its configured pool entry, ignoring variant suffixes."""
    for name in names:
        if name in table:
            return name
    for name in names:
        if name.startswith("openai/") and name.removeprefix("openai/") in table:
            return name.removeprefix("openai/")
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
            exception_only=_candidate_exception_only(candidate, known.exception_only),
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
    exception_signal: bool = False,
    exception_path: bool | None = None,
    exception_detected: bool | None = None,
) -> ScoreDecision:
    """Rank by difficulty-fit skill and speed, then save cost inside near-ties."""
    table = table or default_capability_table()
    if exception_path is not None:
        exception_signal = _flag(exception_path)
    if exception_detected is not None:
        exception_signal = _flag(exception_detected)
    exception_signal = _flag(exception_signal)
    normalized = normalize_candidates(candidates, table=table)
    normalized = [
        candidate
        for candidate in normalized
        if _candidate_capability(candidate, table)[0].overall_win_rate != 0.0
    ]
    if not normalized:
        raise ValueError("no eligible candidates after dropping zero-win models")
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
    if not exception_signal:
        normalized = [
            candidate
            for candidate in normalized
            if not _candidate_capability(candidate, table)[0].exception_only
        ]
        if not normalized:
            raise ValueError(
                "no eligible candidates: exception-only models need an exception signal"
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
    elif not forced_model:
        # Restrict automatic routing to our configured open-model pool whenever
        # at least one pool model is present in Go's candidate list.
        pool_candidates = [
            candidate
            for candidate in normalized
            if _canonical_name(_candidate_names(candidate), table)
        ]
        if pool_candidates:
            # Prefer the exact provider configured in nuri-models.yaml (e.g. CodeFast
            # subscription or MiniMax M Plan) over pay-per-token OpenRouter fallbacks.
            preferred_provider_candidates = []
            for candidate in pool_candidates:
                canonical = _canonical_name(_candidate_names(candidate), table)
                want_provider = table[canonical].provider if canonical else ""
                if not want_provider or str(candidate.get("provider") or "") == want_provider:
                    preferred_provider_candidates.append(candidate)
            normalized = preferred_provider_candidates or pool_candidates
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
    hard_turn = difficulty >= 0.70 or stage1.consecutive_tool_errors >= 2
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
        elif difficulty < 0.45:
            # Straightforward turns value throughput over frontier headroom.
            quality = 0.35 * learned_quality + 0.65 * capability.speed_score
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
            (1.0 - difficulty) * 0.12 * capability.speed_score
            if not hard_turn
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
        collapse_penalty = (
            0.08 * max(0.0, share - 0.65) if route_count >= COLLAPSE_MIN_ROUTES else 0.0
        )
        if route_count >= COLLAPSE_MIN_ROUTES and pool_wide:
            collapse_penalty += COLLAPSE_FAIR_SLOPE * max(0.0, share - fair_share)
        over_cap.append(
            route_count >= COLLAPSE_MIN_ROUTES
            and pool_wide
            and share > COLLAPSE_SHARE_CAP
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
        scores[identity] = utility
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
    if stage1.consecutive_tool_errors >= 2 and any(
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
    if chosen is None:
        top_rank = max(ranking_quality[item[3]] for item in selectable)
        near_ties = [
            item
            for item in selectable
            if ranking_quality[item[3]] >= top_rank - 0.02 - 1e-12
        ]
        chosen = min(
            near_ties,
            key=lambda item: (item[2], -ranking_quality[item[3]], item[3]),
        )

    utility, quality, estimated_cost, _, candidate, capability, canonical = chosen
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
        effort=thinking_effort(
            difficulty,
            stage1,
            exception_only=capability.exception_only and exception_signal,
        ),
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
        exception_path: ExceptionPathConfig | None = None,
    ):
        self.xgb = XGBoostScorer(artifact)
        self.exception_path = exception_path or ExceptionPathConfig()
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
        threshold = (
            exception_min_failures()
            if os.environ.get("NURI_EXCEPTION_MIN_FAILURES") is not None
            else self.exception_path.min_failures
        )
        exception_active = exception_path_signal(
            request, features, threshold
        ) or exception_signal(request, threshold)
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
            exception_signal=exception_active,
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
