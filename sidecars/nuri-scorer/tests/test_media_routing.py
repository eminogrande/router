from __future__ import annotations

from fastapi.testclient import TestClient
import pytest

from app import create_app
from capability_table import ModelCapability
from scorer import score_candidates
from stage1 import extract_stage1


def capability(model: str, *, price: float, skill: float = 0.8) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="mid",
        capability=0.5,
        input_usd=price,
        output_usd=price,
        difficulty_center=0.5,
        skills={"general": skill, "coding": skill, "tools": skill, "reasoning": skill},
        overall_win_rate=0.8,
    )


def candidate(model: str, *, supports_images: bool = True) -> dict[str, object]:
    return {
        "roster_id": model,
        "catalog_id": model,
        "provider": "openrouter",
        "capabilities": {"supports_images": supports_images},
    }


def unmeasured_candidate(model: str, *, price: float = 0.0) -> dict[str, object]:
    return {
        "roster_id": model,
        "catalog_id": model,
        "provider": "custom",
        "capabilities": {"tier": "frontier", "supports_images": True},
        "effective_input_usd_per_1m": price,
        "effective_output_usd_per_1m": price,
    }


def media_features() -> object:
    return extract_stage1({"has_images": True, "estimated_input_tokens": 100})


def test_media_turn_never_picks_a_text_only_model() -> None:
    table = {
        "text-only": capability("text-only", price=0.01),
        "vision": capability("vision", price=5.0),
    }
    decision = score_candidates(
        0.9,
        media_features(),
        [candidate("text-only", supports_images=False), candidate("vision")],
        table=table,
        task_domain="general",
    )
    assert decision.model == "vision"
    assert set(decision.candidate_scores) == {"vision"}


def test_media_turn_prefers_the_cheapest_image_capable_model() -> None:
    table = {
        "cheap": capability("cheap", price=0.01, skill=0.6),
        "pricey": capability("pricey", price=5.0, skill=0.99),
    }
    decision = score_candidates(
        0.9,
        media_features(),
        [candidate("pricey"), candidate("cheap")],
        table=table,
        task_domain="general",
    )
    assert decision.model == "cheap"


def test_easy_media_turn_keeps_the_cheapest_unmeasured_newcomer() -> None:
    table = {"measured/strong": capability("measured/strong", price=5.0, skill=0.99)}
    decision = score_candidates(
        0.2,
        media_features(),
        [candidate("measured/strong"), unmeasured_candidate("custom/free")],
        table=table,
        task_domain="general",
    )
    assert decision.model == "custom/free"


def test_all_unmeasured_hard_media_turn_keeps_cheapest_media_choice() -> None:
    table = {"measured/unrelated": capability("measured/unrelated", price=1.0)}
    decision = score_candidates(
        0.95,
        media_features(),
        [
            unmeasured_candidate("custom/pricey", price=5.0),
            unmeasured_candidate("custom/free"),
        ],
        table=table,
        task_domain="general",
    )
    assert decision.model == "custom/free"


def test_media_turn_skips_an_over_cap_cheap_model_for_the_cheapest_healthy_one() -> None:
    table = {
        "cheap": capability("cheap", price=0.01),
        "mid": capability("mid", price=1.0),
        "pricey": capability("pricey", price=5.0),
    }
    decision = score_candidates(
        0.9,
        media_features(),
        [candidate("pricey"), candidate("mid"), candidate("cheap")],
        table=table,
        task_domain="general",
        route_share={"cheap": 0.90, "mid": 0.05, "pricey": 0.05},
        route_count=100,
    )
    assert decision.model == "mid"


def test_text_turn_keeps_the_quality_ranking() -> None:
    table = {
        "cheap": capability("cheap", price=0.01, skill=0.6),
        "pricey": capability("pricey", price=5.0, skill=0.99),
    }
    decision = score_candidates(
        0.9,
        extract_stage1({"estimated_input_tokens": 100}),
        [candidate("pricey"), candidate("cheap", supports_images=False)],
        table=table,
        task_domain="general",
    )
    assert decision.model == "pricey"


def test_media_turn_fails_closed_when_every_candidate_is_text_only() -> None:
    table = {"text-only": capability("text-only", price=0.01)}
    with pytest.raises(ValueError, match="text-only"):
        score_candidates(
            0.9,
            media_features(),
            [candidate("text-only", supports_images=False)],
            table=table,
            task_domain="general",
        )


def test_route_endpoint_serves_media_turn_from_an_image_capable_model() -> None:
    with TestClient(create_app()) as client:
        body = client.post(
            "/route",
            json={
                "schema_version": "policy_router_v1",
                "route_id": "media-route-test",
                "latest_user_text": "Describe this screenshot.",
                "estimated_input_tokens": 64,
                "has_images": True,
                "candidates": [
                    candidate("text-only", supports_images=False),
                    candidate("minimax/minimax-m4"),
                ],
            },
        ).json()
    assert body["model"] == "minimax/minimax-m4"