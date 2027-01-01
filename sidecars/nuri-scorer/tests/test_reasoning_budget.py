"""Reasoning-token reserve and short-budget ranking (#533).

A candidate Go flags as `CapReasoning` spends output tokens on hidden
reasoning before it emits a visible answer, and the provider bills those
tokens at the output rate. Two consequences the scorer must model:

* every reasoning candidate is priced with a reserve for that hidden output,
  so a cheap-looking thinking model is not priced as if thinking were free;
* a caller's `max_tokens` ceiling that cannot hold that reserve plus the
  expected answer would be exhausted while thinking, ending in a length
  finish with no visible content. On such a turn the reasoning candidate must
  not beat a compatible route, while still serving when it is the only one
  offered or the cap is generous.

No model id is special-cased: the flag arrives on the candidate capabilities
Go sends from the catalog, and the candidates below are synthetic.
"""

from __future__ import annotations

import pytest
from fastapi.testclient import TestClient

from app import create_app
from capability_table import SKILL_DOMAINS, ModelCapability
from scorer import REASONING_RESERVE_TOKENS, score_candidates
from stage1 import extract_stage1

PLAIN = "test/plain"
THINKING = "test/thinking"
DIFFICULTY = 0.50
INPUT_TOKENS = 1000
INPUT_USD = 1.0
PLAIN_OUTPUT_USD = 2.0
# Cheaper output so price alone would pick the thinking candidate.
THINKING_OUTPUT_USD = 0.5
FEATURES = extract_stage1({"estimated_input_tokens": INPUT_TOKENS})


def measured(model: str, *, output_usd: float) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="balanced",
        capability=0.80,
        input_usd=INPUT_USD,
        output_usd=output_usd,
        difficulty_center=0.5,
        skills={domain: 0.80 for domain in SKILL_DOMAINS},
        overall_win_rate=0.8,
        speed_score=0.8,
        measured_samples=50,
    )


def candidate(
    model: str, *, supports_reasoning: bool = False, included: bool = False
) -> dict[str, object]:
    output_usd = THINKING_OUTPUT_USD if model == THINKING else PLAIN_OUTPUT_USD
    return {
        "roster_id": model,
        "catalog_id": model,
        "provider": "openrouter",
        "input_usd_per_1m": INPUT_USD,
        "output_usd_per_1m": output_usd,
        "capabilities": {
            "tier": "balanced",
            "supports_images": True,
            "supports_reasoning": supports_reasoning,
        },
        "endpoint_plan": "included_subscription" if included else "",
    }


def decide(
    *,
    expected_output_tokens: int = 512,
    max_tokens: int | None = None,
    candidates: list[dict[str, object]] | None = None,
):
    table = {
        PLAIN: measured(PLAIN, output_usd=PLAIN_OUTPUT_USD),
        THINKING: measured(THINKING, output_usd=THINKING_OUTPUT_USD),
    }
    return score_candidates(
        DIFFICULTY,
        FEATURES,
        candidates
        if candidates is not None
        else [candidate(PLAIN), candidate(THINKING, supports_reasoning=True)],
        table=table,
        expected_output_tokens=expected_output_tokens,
        max_tokens=max_tokens,
    )


def test_short_max_tokens_does_not_pick_a_thinking_model() -> None:
    decision = decide(expected_output_tokens=512, max_tokens=512)
    assert decision.model == PLAIN


def test_generous_max_tokens_keeps_thinking_model_selectable() -> None:
    decision = decide(expected_output_tokens=512, max_tokens=4096)
    assert decision.model == THINKING


@pytest.mark.parametrize("max_tokens", [None, 0, -5, True, "512", 512.0])
def test_missing_or_unusable_max_tokens_does_not_demote_thinking(
    max_tokens: object,
) -> None:
    decision = decide(expected_output_tokens=512, max_tokens=max_tokens)  # type: ignore[arg-type]
    assert decision.model == THINKING


def test_thinking_reserve_is_priced_at_the_output_rate() -> None:
    expected_tokens = 100
    reasoning = decide(
        expected_output_tokens=expected_tokens,
        max_tokens=None,
        candidates=[candidate(THINKING, supports_reasoning=True)],
    )
    assert reasoning.model == THINKING
    assert reasoning.estimated_cost_usd == pytest.approx(
        (
            INPUT_TOKENS * INPUT_USD
            + (expected_tokens + REASONING_RESERVE_TOKENS) * THINKING_OUTPUT_USD
        )
        / 1_000_000
    )

    plain = decide(
        expected_output_tokens=expected_tokens,
        max_tokens=None,
        candidates=[candidate(PLAIN)],
    )
    assert plain.model == PLAIN
    assert plain.estimated_cost_usd == pytest.approx(
        (INPUT_TOKENS * INPUT_USD + expected_tokens * PLAIN_OUTPUT_USD) / 1_000_000
    )


def test_only_a_thinking_route_still_serves_a_short_budget() -> None:
    decision = decide(
        expected_output_tokens=512,
        max_tokens=512,
        candidates=[candidate(THINKING, supports_reasoning=True)],
    )
    assert decision.model == THINKING


def route_request(
    *,
    candidates: list[dict[str, object]],
    routing_knobs: dict[str, object],
    debug_enabled: bool = True,
) -> dict[str, object]:
    return {
        "schema_version": "policy_router_v1",
        "route_id": "route-test",
        "prompt_text": "Compare two routes for the same job.",
        "latest_user_text": "Compare two routes for the same job.",
        "estimated_input_tokens": INPUT_TOKENS,
        "turn_index": 1,
        "has_tools": False,
        "has_images": False,
        "candidates": candidates,
        "routing_knobs": routing_knobs,
        "debug_enabled": debug_enabled,
    }


@pytest.fixture(scope="module")
def client():
    with TestClient(create_app()) as test_client:
        yield test_client


def test_route_reads_max_tokens_from_routing_knobs(client: TestClient) -> None:
    short = client.post(
        "/route",
        json=route_request(
            candidates=[candidate(PLAIN), candidate(THINKING, supports_reasoning=True)],
            routing_knobs={"expected_output_tokens": 512, "max_tokens": 512},
        ),
    ).json()
    assert short["model"] == PLAIN

    generous = client.post(
        "/route",
        json=route_request(
            candidates=[candidate(PLAIN), candidate(THINKING, supports_reasoning=True)],
            routing_knobs={"expected_output_tokens": 512, "max_tokens": 4096},
        ),
    ).json()
    assert generous["model"] == THINKING


def test_route_prices_thinking_reserve_after_explicit_override(
    client: TestClient,
) -> None:
    body = client.post(
        "/route",
        json=route_request(
            candidates=[candidate(THINKING, supports_reasoning=True)],
            routing_knobs={"expected_output_tokens": 10, "max_tokens": 4096},
        ),
    ).json()
    expected = (
        INPUT_TOKENS * INPUT_USD
        + (10 + REASONING_RESERVE_TOKENS) * THINKING_OUTPUT_USD
    ) / 1_000_000
    assert body["model"] == THINKING
    assert body["debug"]["estimated_cost_usd"] == pytest.approx(expected)


# Included-subscription protection on a starved reasoning reserve (#615, #387).
# Go classifies a route as `included_subscription`; the scorer reads the fact.
# A starved reasoning route yields to a compatible one, but an included route
# must not yield to a metered peer: that trades a subscription turn for a
# metered one before the equal-cost swap guard below ever runs. It yields only
# to a compatible included route, and still serves when none is offered.


def test_starved_included_route_does_not_yield_to_a_metered_route() -> None:
    decision = decide(
        expected_output_tokens=512,
        max_tokens=512,
        candidates=[
            candidate(THINKING, supports_reasoning=True, included=True),
            candidate(PLAIN),
        ],
    )
    assert decision.model == THINKING


def test_starved_included_route_yields_to_a_compatible_included_route() -> None:
    decision = decide(
        expected_output_tokens=512,
        max_tokens=512,
        candidates=[
            candidate(THINKING, supports_reasoning=True, included=True),
            candidate(PLAIN, included=True),
        ],
    )
    assert decision.model == PLAIN


def test_starved_metered_route_still_yields_to_any_compatible_route() -> None:
    decision = decide(
        expected_output_tokens=512,
        max_tokens=512,
        candidates=[
            candidate(THINKING, supports_reasoning=True),
            candidate(PLAIN, included=True),
        ],
    )
    assert decision.model == PLAIN


def test_starved_included_route_stays_selectable_without_an_included_peer(
    client: TestClient,
) -> None:
    body = client.post(
        "/route",
        json=route_request(
            candidates=[
                candidate(THINKING, supports_reasoning=True, included=True),
                candidate(PLAIN),
            ],
            routing_knobs={"expected_output_tokens": 512, "max_tokens": 512},
        ),
    ).json()
    assert body["model"] == THINKING
