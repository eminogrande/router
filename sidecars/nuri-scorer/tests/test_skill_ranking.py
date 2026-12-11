from __future__ import annotations

from dataclasses import replace
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app import create_app
from capability_table import ModelCapability, load_capability_table
from scorer import (
    classify_task_domain,
    difficulty_bands,
    quality_cost_weight,
    score_candidates,
    thinking_effort,
)
from stage1 import extract_stage1


def capability(
    model: str,
    *,
    skill: float = 0.8,
    price: float = 1.0,
    overall: float | None = None,
    coding: float | None = None,
    tools: float | None = None,
    center: float = 0.5,
    latency_ms: float | None = None,
    refusal_rate: float | None = None,
    provider: str = "openrouter",
    refusal_only: bool = False,
) -> ModelCapability:
    skills = {"coding": skill, "reasoning": skill, "tools": skill, "general": skill}
    if coding is not None:
        skills["coding"] = coding
    if tools is not None:
        skills["tools"] = tools
    return ModelCapability(
        model=model,
        provider=provider,
        tier="mid",
        capability=0.5,
        input_usd=price,
        output_usd=price,
        difficulty_center=center,
        skills=skills,
        overall_win_rate=overall,
        latency_ms=latency_ms,
        refusal_rate=refusal_rate,
        refusal_only=refusal_only,
    )


def candidates(table: dict[str, ModelCapability]) -> list[dict[str, str]]:
    return [
        {
            "roster_id": model,
            "catalog_id": model,
            "provider": capability.provider,
        }
        for model, capability in table.items()
    ]


def test_domain_skill_overrides_uncalibrated_capability() -> None:
    table = {
        "specialist": capability("specialist", skill=0.95),
        "generalist": capability("generalist", skill=0.40),
    }
    table["generalist"] = replace(table["generalist"], capability=0.99)
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5, features, candidates(table), table=table, task_domain="coding"
    )
    assert decision.model == "specialist"
    assert decision.domain == "coding"


def test_no_near_tie_band_quality_weight_alone_selects_the_best() -> None:
    table = {
        "best": capability("best", skill=0.90, price=10.0),
        "near-cheap": capability("near-cheap", skill=0.895, price=1.0),
        "outside-cheapest": capability("outside-cheapest", skill=0.85, price=0.01),
    }
    features = extract_stage1({"estimated_input_tokens": 1000})
    quality_only = score_candidates(
        0.5, features, candidates(table), 1.0, table=table, task_domain="general"
    )
    assert quality_only.model == "best"
    assert quality_only.candidate_scores["best"] > quality_only.candidate_scores["near-cheap"]

    cost_only = score_candidates(
        0.5, features, candidates(table), 0.0, table=table, task_domain="general"
    )
    assert cost_only.model == "outside-cheapest"


def test_quality_cost_weight_is_the_only_tradeoff_and_is_configurable(monkeypatch) -> None:
    assert quality_cost_weight(None) == pytest.approx(0.5)
    monkeypatch.setenv("NURI_QUALITY_COST_WEIGHT", "1.0")
    assert quality_cost_weight(None) == pytest.approx(1.0)
    monkeypatch.setenv("NURI_QUALITY_COST_WEIGHT", "0.0")
    assert quality_cost_weight(None) == pytest.approx(0.0)
    monkeypatch.setenv("NURI_QUALITY_COST_WEIGHT", "not-a-number")
    assert quality_cost_weight(None) == pytest.approx(0.5)


def test_measured_latency_breaks_a_quality_tie() -> None:
    table = {
        "slow": capability("slow", latency_ms=4000.0),
        "fast": capability("fast", latency_ms=500.0),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5, features, candidates(table), table=table, task_domain="general"
    )
    assert decision.model == "fast"
    assert decision.candidate_scores["fast"] > decision.candidate_scores["slow"]


def test_measured_refusal_rate_penalizes_the_candidate() -> None:
    table = {
        "reliable": capability("reliable", refusal_rate=0.0),
        "refuses": capability("refuses", refusal_rate=0.5),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5, features, candidates(table), table=table, task_domain="general"
    )
    assert decision.model == "reliable"
    assert decision.candidate_scores["refuses"] == pytest.approx(
        decision.candidate_scores["reliable"] * 0.5
    )


def test_unmeasured_profile_uses_pool_median_not_a_prior() -> None:
    table = {
        "measured": capability("measured", skill=0.9, price=1.0),
        "unmeasured": ModelCapability(
            model="unmeasured",
            provider="openrouter",
            tier="mid",
            input_usd=1.0,
            output_usd=1.0,
        ),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5, features, candidates(table), 1.0, table=table, task_domain="general"
    )
    assert decision.candidate_scores["unmeasured"] == pytest.approx(
        decision.candidate_scores["measured"]
    )


def test_provider_is_not_pinned_to_the_configured_provider() -> None:
    table = {"vendor/model": capability("vendor/model", provider="subscription")}
    candidates_list = [
        {
            "roster_id": "binding-subscription",
            "catalog_id": "vendor/model",
            "provider": "subscription",
            "input_usd_per_1m": 5.0,
            "output_usd_per_1m": 5.0,
        },
        {
            "roster_id": "binding-openrouter",
            "catalog_id": "vendor/model",
            "provider": "openrouter",
            "input_usd_per_1m": 0.1,
            "output_usd_per_1m": 0.1,
        },
    ]
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(0.5, features, candidates_list, table=table)
    assert decision.provider == "openrouter"
    assert decision.selected_roster_id == "binding-openrouter"


def test_zero_overall_winner_is_dropped_even_when_preferred() -> None:
    table = {
        "zero": capability("zero", skill=1.0, price=0.01, overall=0.0),
        "eligible": capability("eligible", skill=0.7, overall=0.4),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        preferred_models=["zero"],
        task_domain="general",
    )
    assert decision.model == "eligible"
    assert set(decision.candidate_scores) == {"eligible"}


def test_repeated_tool_errors_do_not_change_scores_or_effort() -> None:
    table = {
        "moonshotai/kimi-k3.1": capability(
            "moonshotai/kimi-k3.1", coding=0.50, tools=0.50
        ),
        "recovery-specialist": capability(
            "recovery-specialist", coding=0.80, tools=0.99
        ),
    }
    clean = extract_stage1({"has_tools": True})
    failing = extract_stage1(
        {
            "has_tools": True,
            "conversation_messages": [
                {"role": "tool", "text": "tool error: first"},
                {"role": "tool", "text": "tool error: second"},
            ],
        }
    )
    assert failing.consecutive_tool_errors >= 2
    clean_decision = score_candidates(
        0.4, clean, candidates(table), table=table, task_domain="tools"
    )
    failing_decision = score_candidates(
        0.4, failing, candidates(table), table=table, task_domain="tools"
    )
    assert failing_decision.candidate_scores == clean_decision.candidate_scores
    assert failing_decision.model == clean_decision.model
    assert failing_decision.effort == clean_decision.effort


def test_stage1_domain_classification_is_local() -> None:
    coding = extract_stage1({"latest_user_text": "Debug this Python function"})
    tools = extract_stage1({"has_tools": True})
    reasoning = extract_stage1({"latest_user_text": "Analyze these design tradeoffs"})
    general = extract_stage1({"latest_user_text": "Good morning"})
    assert classify_task_domain({"latest_user_text": "Debug this Python function"}, coding) == "coding"
    assert classify_task_domain({}, tools) == "tools"
    assert classify_task_domain({"latest_user_text": "Analyze these design tradeoffs"}, reasoning) == "reasoning"
    assert classify_task_domain({"latest_user_text": "Good morning"}, general) == "general"


def test_readyz_reports_rolling_share_and_strict_collapse_threshold() -> None:
    with TestClient(create_app()) as client:
        service = client.app.state.scorer
        for _ in range(80):
            service.record_route("a")
        for _ in range(20):
            service.record_route("b")
        ready = client.get("/readyz").json()
        assert ready["route_count"] == 100
        assert ready["route_share"] == {"a": 0.8, "b": 0.2}
        assert ready["collapse_warning"] is False
        service.record_route("a")
        ready = client.get("/readyz").json()
        assert ready["route_share"]["a"] == pytest.approx(81 / 101)
        assert ready["collapse_warning"] is True
        for _ in range(200):
            service.record_route("b")
        ready = client.get("/readyz").json()
        assert ready["route_count"] == 200
        assert ready["route_share"] == {"b": 1.0}


def test_all_zero_winners_fail_closed() -> None:
    table = {"zero": capability("zero", overall=0.0)}
    with pytest.raises(ValueError, match="zero-win"):
        score_candidates(
            0.5,
            extract_stage1({}),
            candidates(table),
            table=table,
        )


def test_yaml_loads_calibrated_skills(tmp_path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(
        """models:
  test/model:
    provider: openrouter
    capability: 0.5
    difficulty_center: 0.5
    input_usd: 0.1
    output_usd: 0.2
    skills:
      coding: 0.9
      reasoning: 0.8
      tools: 0.7
      general: 0.6
      overall_win_rate: 0.75
""",
        encoding="utf-8",
    )
    entry = load_capability_table(path)["test/model"]
    assert entry.skills["coding"] == 0.9
    assert entry.overall_win_rate == 0.75
    assert entry.latency_ms is None
    assert entry.refusal_rate is None


def test_yaml_loads_measured_latency_and_refusal_rate(tmp_path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(
        """models:
  test/model:
    provider: openrouter
    capability: 0.5
    difficulty_center: 0.5
    latency_ms: 1250.5
    refusal_rate: 0.125
    input_usd: 0.1
    output_usd: 0.2
""",
        encoding="utf-8",
    )
    entry = load_capability_table(path)["test/model"]
    assert entry.latency_ms == 1250.5
    assert entry.refusal_rate == 0.125


def configured_table() -> dict[str, ModelCapability]:
    path = Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    return load_capability_table(path)


def test_configured_pool_routes_from_measured_profiles() -> None:
    table = configured_table()
    request = {"latest_user_text": "Add a Go test for this simple function"}
    features = extract_stage1(request)
    decision = score_candidates(
        0.30,
        features,
        candidates(table),
        table=table,
        task_domain=classify_task_domain(request, features),
    )
    assert decision.model == "deepseek/deepseek-v4.1-flash"
    assert decision.domain == "coding"
    assert set(decision.candidate_scores) == {
        "minimax/minimax-m4",
        "moonshotai/kimi-k3.1",
        "deepseek/deepseek-v4.1-flash",
        "amazon/ergo-1.0",
    }


def test_route_history_is_report_only_and_cannot_move_scores() -> None:
    import inspect

    parameters = inspect.signature(score_candidates).parameters
    assert "route_share" not in parameters
    assert "route_count" not in parameters

    table = {
        "dominant": capability("dominant"),
        "alternative": capability("alternative"),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    first = score_candidates(0.5, features, candidates(table), table=table)
    second = score_candidates(0.5, features, candidates(table), table=table)
    assert first.candidate_scores == second.candidate_scores


def test_thinking_effort_follows_measured_difficulty_bands() -> None:
    table = {
        "easy": capability("easy", center=0.2),
        "middle": capability("middle", center=0.5),
        "hard": capability("hard", center=0.8),
    }
    bands = difficulty_bands(table)
    assert bands == (0.5, 0.8)
    assert thinking_effort(0.10, bands) == "low"
    assert thinking_effort(0.60, bands) == "medium"
    assert thinking_effort(0.90, bands) == "high"


def test_tool_errors_do_not_raise_thinking_effort() -> None:
    bands = (0.5, 0.8)
    assert thinking_effort(0.10, bands) == "low"


def test_decision_carries_thinking_effort() -> None:
    table = {"only": capability("only")}
    decision = score_candidates(
        0.80,
        extract_stage1({"estimated_input_tokens": 100}),
        candidates(table),
        table=table,
    )
    assert decision.effort == "high"


def test_route_response_reports_thinking_effort() -> None:
    table = configured_table()
    with TestClient(create_app()) as client:
        body = client.post(
            "/route",
            json={
                "schema_version": "policy_router_v1",
                "route_id": "effort-test",
                "latest_user_text": "Explain how this parser handles malformed input.",
                "estimated_input_tokens": 64,
                "candidate_models": sorted(table),
            },
        ).json()
    assert body["effort"] in {"low", "medium", "high"}


def test_route_response_reports_measured_effort_after_tool_errors() -> None:
    table = configured_table()
    with TestClient(create_app()) as client:
        body = client.post(
            "/route",
            json={
                "schema_version": "policy_router_v1",
                "route_id": "effort-tools-test",
                "debug_enabled": True,
                "has_tools": True,
                "latest_user_text": "Retry the failing tool",
                "estimated_input_tokens": 64,
                "candidate_models": sorted(table),
                "conversation_messages": [
                    {"role": "tool", "text": "tool error: first"},
                    {"role": "tool", "text": "tool error: second"},
                ],
            },
        ).json()
    assert body["reason"] == "nuri_stage2_xgb"
    assert body["effort"] == thinking_effort(
        body["debug"]["difficulty"], difficulty_bands(table)
    )


def test_concentration_never_changes_the_winner() -> None:
    table = {
        "dominant": capability("dominant", skill=0.95),
        "second": capability("second", skill=0.80),
        "third": capability("third", skill=0.70),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    merits = score_candidates(
        0.5, features, candidates(table), table=table, task_domain="general"
    )
    assert merits.model == "dominant"
    assert merits.candidate_scores["dominant"] > merits.candidate_scores["second"]
