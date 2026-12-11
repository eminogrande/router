"""Part 1 difficulty inference and Part 2 live-pool utility mapping."""

from __future__ import annotations

import asyncio
import concurrent.futures
import math
import os
import time
from dataclasses import dataclass
from typing import Any, Mapping, Sequence

import httpx
import numpy as np
import xgboost as xgb

from artifacts import LoadedArtifact
from capability_table import DEFAULT_MODEL, ModelCapability, default_capability_table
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


def _candidate_names(candidate: Mapping[str, Any]) -> tuple[str, ...]:
    return tuple(
        str(candidate.get(key) or "")
        for key in ("roster_id", "catalog_id", "upstream_id")
    )


def _candidate_capability(
    candidate: Mapping[str, Any], table: Mapping[str, ModelCapability]
) -> tuple[ModelCapability, str]:
    names = _candidate_names(candidate)
    canonical = next((name for name in names if name in table), "")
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
                if math.isfinite(value) and value > 0:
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
) -> ScoreDecision:
    """Choose only from Go's candidates, using bounded quality/cost utility."""
    table = table or default_capability_table()
    normalized = normalize_candidates(candidates, table=table)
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
            if any(name in table for name in _candidate_names(candidate))
        ]
        if pool_candidates:
            # Prefer the exact provider configured in nuri-models.yaml (e.g. CodeFast
            # subscription or MiniMax M Plan) over pay-per-token OpenRouter fallbacks.
            preferred_provider_candidates = []
            for candidate in pool_candidates:
                canonical = next((n for n in _candidate_names(candidate) if n in table), "")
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
    scores: dict[str, float] = {}
    utilities: list[tuple[float, int, Mapping[str, Any], ModelCapability, str]] = []
    for index, candidate in enumerate(normalized):
        capability, canonical = _candidate_capability(candidate, table)
        identity = capability.model
        fit = max(0.0, 1.0 - abs(difficulty - capability.difficulty_center))
        quality = 0.55 * capability.capability + 0.45 * fit
        estimated_output_tokens = 512
        estimated_cost = (
            stage1.estimated_input_tokens * capability.input_usd
            + estimated_output_tokens * capability.output_usd
        ) / 1_000_000
        cost = min(1.0, math.log1p(estimated_cost * 1000) / math.log1p(25))
        utility = min(
            1.0, max(0.0, quality_weight * quality - (1.0 - quality_weight) * cost)
        )
        scores[identity] = utility
        utilities.append((utility, index, candidate, capability, canonical))
    chosen = max(utilities, key=lambda item: (item[0], -item[1]))
    if forced_model:
        forced = [
            item
            for item in utilities
            if forced_model in _candidate_names(item[2]) or forced_model == item[4]
        ]
        if forced:
            chosen = forced[0]
    utility, _, candidate, capability, canonical = chosen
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
    ):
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
            else float(os.environ.get("NURI_EMBED_TIMEOUT_MS", "35"))
        )
        configured_deadline = (
            float(route_deadline_ms)
            if route_deadline_ms is not None
            else float(os.environ.get("NURI_ROUTE_DEADLINE_MS", "45"))
        )
        # Reserve time for serialization and Go's own fallback below the 50 ms contract.
        self.route_deadline_ms = min(49.0, max(5.0, configured_deadline))
        self.embed_timeout_ms = min(35.0, max(1.0, self.embed_timeout_ms))
        self._executor = concurrent.futures.ThreadPoolExecutor(
            max_workers=1, thread_name_prefix="nuri-xgb"
        )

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
        if remaining <= 0.004:
            decision = self._fallback(request, features)
            return self._outcome(
                decision, features, started, select_started, embed_ms, embedder_status
            )
        try:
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
