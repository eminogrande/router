"""Regression: the scorer must price a turn with its expected output length.

Issue #210: `scorer.py` priced every candidate with a hardcoded 512 output
tokens, so a turn whose answer was short was charged as if it were long. Auto
then compared the wrong costs and could pick the route that costs more.

The rates below reproduce the issue's example: two interchangeable models, one
with the cheap output and one with the cheap input, at 1,000 input tokens.
"""

from __future__ import annotations

import pytest
from fastapi.testclient import TestClient

from app import create_app

INPUT_TOKENS = 1000
# $1.00 per 1M input and $0.10 per 1M output: $0.001001 for 1,000 in + 10 out.
LOW_OUTPUT_PRICE = "test/model-low-output-price"
# $0.14 per 1M input and $1.00 per 1M output: $0.000150 for 1,000 in + 10 out.
HIGH_OUTPUT_PRICE = "test/model-high-output-price"
RATES = {
    LOW_OUTPUT_PRICE: {"input_usd_per_1m": 1.00, "output_usd_per_1m": 0.10},
    HIGH_OUTPUT_PRICE: {"input_usd_per_1m": 0.14, "output_usd_per_1m": 1.00},
}
# The documented fallback for a turn whose output length Go cannot supply.
FALLBACK_OUTPUT_TOKENS = 512


def candidate(model: str, roster_id: str | None = None) -> dict[str, object]:
    identity = roster_id or model
    return {
        "roster_id": identity,
        "catalog_id": identity,
        "provider": "openrouter",
        "capabilities": {"tier": "balanced"},
        **RATES[model],
    }


def route_request(
    *,
    candidates: list[dict[str, object]] | None = None,
    routing_knobs: dict[str, object] | None = None,
) -> dict[str, object]:
    request: dict[str, object] = {
        "schema_version": "policy_router_v1",
        "route_id": "route-test",
        "prompt_text": "Compare two routes for the same job.",
        "latest_user_text": "Compare two routes for the same job.",
        "estimated_input_tokens": INPUT_TOKENS,
        "turn_index": 1,
        "has_tools": False,
        "has_images": False,
        "candidates": candidates
        if candidates is not None
        else [candidate(LOW_OUTPUT_PRICE), candidate(HIGH_OUTPUT_PRICE)],
        "debug_enabled": True,
    }
    if routing_knobs is not None:
        request["routing_knobs"] = routing_knobs
    return request


@pytest.fixture(scope="module")
def client():
    with TestClient(create_app()) as test_client:
        yield test_client


def test_short_reply_prices_the_supplied_output_length(client: TestClient) -> None:
    body = client.post(
        "/route",
        json=route_request(routing_knobs={"expected_output_tokens": 10}),
    ).json()
    assert body["model"] == HIGH_OUTPUT_PRICE
    # 1,000 in at $0.14/1M plus 10 out at $1.00/1M.
    assert body["debug"]["estimated_cost_usd"] == pytest.approx(0.000150)


def test_long_reply_prices_the_supplied_output_length(client: TestClient) -> None:
    body = client.post(
        "/route",
        json=route_request(routing_knobs={"expected_output_tokens": 2000}),
    ).json()
    # A fixed guess of 512 must not pick the route that costs more.
    assert body["model"] == LOW_OUTPUT_PRICE
    # 1,000 in at $1.00/1M plus 2,000 out at $0.10/1M.
    assert body["debug"]["estimated_cost_usd"] == pytest.approx(0.001200)


def test_swapped_ids_and_order_pick_the_same_prices(client: TestClient) -> None:
    swapped = [
        candidate(HIGH_OUTPUT_PRICE, roster_id="test/model-swapped-a"),
        candidate(LOW_OUTPUT_PRICE, roster_id="test/model-swapped-b"),
    ]
    short = client.post(
        "/route",
        json=route_request(
            candidates=swapped, routing_knobs={"expected_output_tokens": 10}
        ),
    ).json()
    long = client.post(
        "/route",
        json=route_request(
            candidates=swapped, routing_knobs={"expected_output_tokens": 2000}
        ),
    ).json()
    assert short["model"] == "test/model-swapped-a"
    assert short["debug"]["estimated_cost_usd"] == pytest.approx(0.000150)
    assert long["model"] == "test/model-swapped-b"
    assert long["debug"]["estimated_cost_usd"] == pytest.approx(0.001200)


@pytest.mark.parametrize(
    "routing_knobs",
    [
        pytest.param(None, id="absent"),
        pytest.param({}, id="empty"),
        pytest.param({"expected_output_tokens": None}, id="null"),
        pytest.param({"expected_output_tokens": "10"}, id="string"),
        pytest.param({"expected_output_tokens": 10.0}, id="float"),
        pytest.param({"expected_output_tokens": True}, id="bool-true"),
        pytest.param({"expected_output_tokens": False}, id="bool-false"),
        pytest.param({"expected_output_tokens": -5}, id="negative"),
    ],
)
def test_unusable_output_length_falls_back_to_512(
    client: TestClient, routing_knobs: dict[str, object] | None
) -> None:
    body = client.post(
        "/route",
        json=route_request(
            candidates=[candidate(LOW_OUTPUT_PRICE)], routing_knobs=routing_knobs
        ),
    ).json()
    expected = (
        INPUT_TOKENS * RATES[LOW_OUTPUT_PRICE]["input_usd_per_1m"]
        + FALLBACK_OUTPUT_TOKENS * RATES[LOW_OUTPUT_PRICE]["output_usd_per_1m"]
    ) / 1_000_000
    assert body["debug"]["estimated_cost_usd"] == pytest.approx(expected)


def test_zero_output_length_is_used_as_given(client: TestClient) -> None:
    body = client.post(
        "/route",
        json=route_request(
            candidates=[candidate(LOW_OUTPUT_PRICE)],
            routing_knobs={"expected_output_tokens": 0},
        ),
    ).json()
    expected = (
        INPUT_TOKENS * RATES[LOW_OUTPUT_PRICE]["input_usd_per_1m"] / 1_000_000
    )
    assert body["debug"]["estimated_cost_usd"] == pytest.approx(expected)
