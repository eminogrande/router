"""Typed ``endpoint_plan`` facts guard the same-model equal-cost endpoint swap.

Go owns the included/metered classification and sends it as ``endpoint_plan``
on every candidate. The scorer only consumes the fact: on an exact cost tie it
must not demote an included subscription arm onto a metered configured peer.
"""

from __future__ import annotations

from dataclasses import replace
from uuid import uuid4

from capability_table import ModelCapability
from scorer import score_candidates
from stage1 import extract_stage1

INCLUDED = "included_subscription"
METERED = "metered"


def capability(model: str, provider: str) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider=provider,
        tier="mid",
        capability=0.5,
        input_usd=1.0,
        output_usd=1.0,
        difficulty_center=0.5,
        skills={"coding": 0.8, "reasoning": 0.8, "tools": 0.8, "general": 0.8},
        overall_win_rate=0.8,
    )


def equal_cost_pair(
    model: str, chosen: str, configured: str, plans: tuple[str | None, str | None]
) -> list[dict[str, object]]:
    """Two bindings of one model, equal prices; the configured peer is second."""
    offered = []
    for provider, plan, suffix in ((chosen, plans[0], "chosen"), (configured, plans[1], "configured")):
        candidate: dict[str, object] = {
            "roster_id": model,
            "catalog_id": model,
            "provider": provider,
            "arm_id": f"arm-{suffix}",
            "input_usd_per_1m": 0.010,
            "output_usd_per_1m": 0.010,
        }
        if plan is not None:
            candidate["endpoint_plan"] = plan
        offered.append(candidate)
    return offered


def decide(model: str, configured: str, offered: list[dict[str, object]], **kwargs: object):
    table = {model: replace(capability(model, configured), provider=configured)}
    return score_candidates(
        0.5,
        extract_stage1({"estimated_input_tokens": 100}),
        offered,
        table=table,
        **kwargs,
    )


def test_equal_cost_tie_keeps_included_arm_over_metered_configured_peer() -> None:
    model, included, gateway = (uuid4().hex for _ in range(3))
    offered = equal_cost_pair(model, included, gateway, (INCLUDED, METERED))
    decision = decide(model, gateway, offered)
    assert decision.provider == included
    assert decision.selected_arm_id == "arm-chosen"


def test_equal_cost_tie_keeps_included_arm_when_peer_plan_is_unknown_or_absent() -> None:
    model, included, gateway = (uuid4().hex for _ in range(3))
    for peer_plan in (None, "unknown"):
        offered = equal_cost_pair(model, included, gateway, (INCLUDED, peer_plan))
        decision = decide(model, gateway, offered)
        assert decision.provider == included
        assert decision.selected_arm_id == "arm-chosen"


def test_metered_pair_keeps_configured_endpoint_tie_break() -> None:
    model, alternate, configured = (uuid4().hex for _ in range(3))
    offered = equal_cost_pair(model, alternate, configured, (METERED, METERED))
    decision = decide(model, configured, offered)
    assert decision.provider == configured
    assert decision.selected_arm_id == "arm-configured"


def test_absent_endpoint_plan_keeps_configured_endpoint_tie_break() -> None:
    model, alternate, configured = (uuid4().hex for _ in range(3))
    offered = equal_cost_pair(model, alternate, configured, (None, None))
    decision = decide(model, configured, offered)
    assert decision.provider == configured
    assert decision.selected_arm_id == "arm-configured"


def test_two_included_arms_keep_configured_endpoint_tie_break() -> None:
    model, alternate, configured = (uuid4().hex for _ in range(3))
    offered = equal_cost_pair(model, alternate, configured, (INCLUDED, INCLUDED))
    decision = decide(model, configured, offered)
    assert decision.provider == configured
    assert decision.selected_arm_id == "arm-configured"


def test_metered_arm_still_swaps_onto_included_configured_peer() -> None:
    model, metered, included = (uuid4().hex for _ in range(3))
    offered = equal_cost_pair(model, metered, included, (METERED, INCLUDED))
    decision = decide(model, included, offered)
    assert decision.provider == included
    assert decision.selected_arm_id == "arm-configured"


def test_forced_and_preferred_choices_are_untouched_by_the_plan_guard() -> None:
    model, included, gateway = (uuid4().hex for _ in range(3))
    other = uuid4().hex
    offered = equal_cost_pair(model, included, gateway, (INCLUDED, METERED))
    offered.append(
        {
            "roster_id": other,
            "catalog_id": other,
            "provider": gateway,
            "arm_id": "arm-forced",
            "endpoint_plan": METERED,
            "input_usd_per_1m": 0.010,
            "output_usd_per_1m": 0.010,
        }
    )
    forced = decide(model, gateway, offered, forced_model=other)
    assert forced.model == other
    assert forced.provider == gateway
    preferred = decide(model, gateway, offered[:2], preferred_models=[model])
    assert preferred.provider == included
    assert preferred.selected_arm_id == "arm-chosen"
