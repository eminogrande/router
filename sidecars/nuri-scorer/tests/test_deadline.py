from __future__ import annotations

import asyncio
import time

import httpx

from artifacts import load_artifact
from capability_table import ModelCapability
from scorer import REASON_FALLBACK, REASON_STAGE2, NuriScorer


def request() -> dict[str, object]:
    return {
        "schema_version": "policy_router_v1",
        "route_id": "deadline-test",
        "prompt_text": "Analyse this non-trivial concurrency bug in detail.",
        "latest_user_text": "Analyse this non-trivial concurrency bug in detail.",
        "estimated_input_tokens": 100,
        "candidates": [
            {"roster_id": "minimax/minimax-m4", "provider": "openrouter"},
            {"roster_id": "z-ai/glm-5.4", "provider": "openrouter"},
        ],
    }


def test_slow_embedder_uses_feature_only_xgboost() -> None:
    async def scenario() -> tuple[float, object]:
        async def slow_embed(_: httpx.Request) -> httpx.Response:
            await asyncio.sleep(0.2)
            return httpx.Response(200, json={"embedding": [0.0] * 512})

        transport = httpx.MockTransport(slow_embed)
        async with httpx.AsyncClient(transport=transport) as client:
            service = NuriScorer(
                load_artifact(), http_client=client, embedder_url="http://embedder/embed"
            )
            try:
                started = time.perf_counter()
                outcome = await service.route(request())
                return time.perf_counter() - started, outcome
            finally:
                service.close()

    elapsed, outcome = asyncio.run(scenario())
    assert elapsed < 0.240
    assert outcome.route_ms < 240
    assert outcome.embedder_status == "unavailable"
    assert outcome.decision.reason == REASON_STAGE2
    assert outcome.decision.model in {"minimax/minimax-m4", "z-ai/glm-5.4"}


def test_slow_regressor_is_cut_off_and_falls_back() -> None:
    class SlowScorer:
        def predict_difficulty(self, embedding, features) -> float:
            time.sleep(0.2)
            return 0.9

    table = {
        "other/model": ModelCapability(
            model="other/model",
            provider="openrouter",
            tier="mid",
            capability=0.7,
            input_usd=0.1,
            output_usd=0.1,
            difficulty_center=0.4,
            skills={"general": 0.7},
            overall_win_rate=0.7,
        )
    }

    async def scenario() -> tuple[float, object]:
        service = NuriScorer(load_artifact(), table=table, route_deadline_ms=20)
        service.xgb = SlowScorer()
        try:
            started = time.perf_counter()
            payload = request()
            payload["candidates"] = [
                {"roster_id": "other/model", "catalog_id": "other/model", "provider": "openrouter"}
            ]
            outcome = await service.route(payload)
            return time.perf_counter() - started, outcome
        finally:
            service.close()

    elapsed, outcome = asyncio.run(scenario())
    assert elapsed < 0.050
    assert outcome.decision.reason == REASON_FALLBACK
    # Fallback no longer pins a default model: the measured pool decides.
    assert outcome.decision.model == "other/model"


def test_malformed_embedding_uses_feature_only_xgboost() -> None:
    async def scenario() -> object:
        transport = httpx.MockTransport(
            lambda _: httpx.Response(200, json={"embedding": [0.1, 0.2]})
        )
        async with httpx.AsyncClient(transport=transport) as client:
            service = NuriScorer(
                load_artifact(), http_client=client, embedder_url="http://embedder/embed"
            )
            try:
                return await service.route(request())
            finally:
                service.close()

    outcome = asyncio.run(scenario())
    assert outcome.route_ms < 240
    assert outcome.embedder_status == "unavailable"
    assert outcome.decision.reason == REASON_STAGE2


def test_route_budget_and_embed_timeout_are_configurable(monkeypatch) -> None:
    monkeypatch.setenv("NURI_ROUTE_BUDGET_MS", "260")
    monkeypatch.setenv("NURI_EMBED_TIMEOUT_MS", "190")
    service = NuriScorer(load_artifact())
    try:
        assert service.route_deadline_ms == 260
        assert service.embed_timeout_ms == 190
    finally:
        service.close()


def test_default_route_budget_and_embed_timeout(monkeypatch) -> None:
    monkeypatch.delenv("NURI_ROUTE_BUDGET_MS", raising=False)
    monkeypatch.delenv("NURI_EMBED_TIMEOUT_MS", raising=False)
    service = NuriScorer(load_artifact())
    try:
        assert service.route_deadline_ms == 240
        assert service.embed_timeout_ms == 180
    finally:
        service.close()
