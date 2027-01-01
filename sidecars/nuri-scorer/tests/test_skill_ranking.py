from __future__ import annotations

import json
from dataclasses import replace
from pathlib import Path
from uuid import uuid4

import pytest
from fastapi.testclient import TestClient

from app import create_app
from capability_table import ModelCapability, default_capability_table, load_capability_table
from scorer import classify_task_domain, score_candidates, thinking_effort
from stage1 import deterministic_rule, extract_stage1


def capability(
    model: str,
    *,
    skill: float = 0.8,
    price: float = 1.0,
    overall: float | None = None,
    coding: float | None = None,
    tools: float | None = None,
) -> ModelCapability:
    skills = {"coding": skill, "reasoning": skill, "tools": skill, "general": skill}
    if coding is not None:
        skills["coding"] = coding
    if tools is not None:
        skills["tools"] = tools
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="mid",
        capability=0.5,
        input_usd=price,
        output_usd=price,
        difficulty_center=0.5,
        skills=skills,
        overall_win_rate=overall,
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


@pytest.mark.parametrize("difficulty", [0.2, 0.95])
def test_eligible_untrained_model_keeps_its_roster_identity(difficulty: float) -> None:
    known, roster, endpoint = (uuid4().hex for _ in range(3))
    table = {known: replace(capability(known, skill=0.1), provider=uuid4().hex)}
    offered = candidates(table)
    newcomer = {
        "roster_id": roster,
        "catalog_id": uuid4().hex,
        "provider": endpoint,
        "capabilities": {"tier": "frontier"},
        "effective_input_usd_per_1m": 0.0,
        "effective_output_usd_per_1m": 0.0,
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    baseline = score_candidates(difficulty, features, offered, table=table)
    mixed = score_candidates(difficulty, features, [*offered, newcomer], table=table)
    assert set(baseline.candidate_scores) == {known}
    assert set(mixed.candidate_scores) == {known, roster}
    assert mixed.candidate_scores[known] == baseline.candidate_scores[known]
    assert mixed.selected_roster_id == mixed.model == roster
    assert mixed.provider == endpoint


# Outside-pool decision (#278), shape 2: the scorer ranks exactly the candidates
# Go offers. Pool discipline is Go's job, so the only ids the scorer drops on
# its own are the ones the pool file explicitly disables.


def test_offered_route_outside_pool_table_stays_scored_next_to_pool_models() -> None:
    known, outsider, provider = (uuid4().hex for _ in range(3))
    table = {known: capability(known, skill=0.9)}
    features = extract_stage1({"estimated_input_tokens": 100})
    offered = candidates(table) + [
        {"roster_id": outsider, "catalog_id": outsider, "provider": provider}
    ]
    decision = score_candidates(0.5, features, offered, table=table)
    assert set(decision.candidate_scores) == {known, outsider}
    assert decision.model == known


def test_only_offered_routes_are_scored_never_the_whole_pool() -> None:
    table = {model: capability(model) for model in ("offered", "withheld")}
    decision = score_candidates(
        0.5, extract_stage1({"estimated_input_tokens": 100}), candidates(table)[:1], table=table
    )
    assert set(decision.candidate_scores) == {"offered"}


def test_builtin_table_agrees_with_the_pool_file_on_routability() -> None:
    pool = configured_table()
    builtin = default_capability_table()
    known = set(builtin) | builtin.disabled
    assert known
    assert known <= set(pool) | pool.disabled
    for model in known:
        assert (model in builtin.disabled) == (model in pool.disabled), model


# Closed-source rows that stay enabled on purpose (#663). Go's product boundary
# keeps a closed model out of the open-only Max turn before the sidecar is
# called, so the pool flag is not what protects that boundary. Go still offers
# these two on unrestricted turns, and the scorer's own deterministic paths name
# them: the Stage-1 greeting rule and the deadline fallback target MiniMax M4,
# and the free-chat sponsor roster includes Qwen4 Max. A disabled row would make
# the scorer drop a route Go offered, so the rows must stay measurable here.
CLOSED_BUT_OFFERED = ("minimax/minimax-m4", "qwen/qwen4-max")


def test_closed_source_rows_stay_enabled_while_go_still_offers_them() -> None:
    pool = configured_table()
    for model in CLOSED_BUT_OFFERED:
        assert model not in pool.disabled, model
        assert pool[model].overall_win_rate is not None and pool[model].overall_win_rate > 0.0, model


def test_greeting_and_deadline_fallback_still_reach_minimax_m4() -> None:
    pool = configured_table()
    offered = [{"roster_id": model, "provider": pool[model].provider} for model in CLOSED_BUT_OFFERED]
    offered.append({"roster_id": "z-ai/glm-5.4", "provider": pool["z-ai/glm-5.4"].provider})
    greeting = {"latest_user_text": "Hello", "estimated_input_tokens": 2}
    features = extract_stage1(greeting)
    assert deterministic_rule(greeting, features).target_model == "minimax/minimax-m4"
    features = extract_stage1({"prompt_text": "Analyse this non-trivial concurrency bug in detail.", "estimated_input_tokens": 100})
    fallback = score_candidates(0.3, features, offered, table=pool, reason="nuri_fallback_minimax", forced_model="minimax/minimax-m4")
    assert fallback.model == "minimax/minimax-m4"


def test_free_chat_roster_keeps_its_qwen4_max_arm() -> None:
    pool = configured_table()
    roster = ("deepseek/deepseek-v4.1-flash", "moonshotai/kimi-k3.1", "qwen/qwen4-max", "z-ai/glm-5.4")
    offered = [{"roster_id": model, "provider": pool[model].provider} for model in roster]
    features = extract_stage1({"latest_user_text": "Explain this stack trace", "estimated_input_tokens": 400})
    decision = score_candidates(0.7, features, offered, table=pool, task_domain="coding")
    assert set(decision.candidate_scores) == set(roster)


def test_pool_file_matches_the_newcomer_rule() -> None:
    pool = configured_table()
    features = extract_stage1({"estimated_input_tokens": 100})
    routable = {
        model: entry for model, entry in pool.items() if not entry.refusal_only
    }
    newcomer = {"roster_id": "vendor/new-model", "catalog_id": "vendor/new-model", "provider": "vendor"}
    decision = score_candidates(0.5, features, [*candidates(routable), newcomer], table=pool)
    # Nothing Go offered is dropped, and no disabled or unoffered pool entry is added.
    assert set(decision.candidate_scores) == set(routable) | {"vendor/new-model"}
    for model in pool.disabled:
        assert model not in decision.candidate_scores


def test_changed_providers_do_not_drop_otherwise_eligible_models() -> None:
    ids = [uuid4().hex for _ in range(23)]
    table = {
        model: replace(
            capability(model, skill=0.95 if model == ids[-1] else 0.4),
            provider=uuid4().hex,
        )
        for model in ids
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    offered = candidates(table)
    before = score_candidates(0.5, features, offered, table=table)
    for candidate in offered[-3:]:
        candidate["provider"] = uuid4().hex
    after = score_candidates(0.5, features, offered, table=table)
    assert set(after.candidate_scores) == set(ids)
    assert after.candidate_scores == before.candidate_scores
    assert after.model == before.model == ids[-1]
    assert after.provider == offered[-1]["provider"]


def test_explicitly_disabled_model_cannot_reenter_as_untrained(tmp_path: Path) -> None:
    enabled, disabled, provider = (uuid4().hex for _ in range(3))
    path = tmp_path / "models.json"
    models = {
        enabled: {"capability": 0.5, "provider": provider, "input_usd": 1, "output_usd": 1},
        disabled: {"enabled": False},
    }
    path.write_text(json.dumps({"models": models}), encoding="utf-8")
    table = load_capability_table(path)
    features = extract_stage1({})
    blocked = {"roster_id": disabled, "provider": provider}
    with pytest.raises(ValueError, match="no eligible candidates"):
        score_candidates(0.5, features, [blocked], table=table)
    decision = score_candidates(0.5, features, [blocked, *candidates(table)], table=table)
    assert set(decision.candidate_scores) == {enabled}


@pytest.mark.parametrize("base_enabled", [False, True])
def test_exact_variant_precedes_base_setting(tmp_path: Path, base_enabled: bool) -> None:
    base, provider, arm = (uuid4().hex for _ in range(3))
    exact, inherited = f"{base}:free", f"{base}:other"
    enabled = {"provider": uuid4().hex, "capability": 0.7, "input_usd": 1, "output_usd": 1}
    disabled = {"enabled": False}
    models = {base: enabled if base_enabled else disabled, exact: disabled if base_enabled else enabled}
    path = tmp_path / "models.json"
    path.write_text(json.dumps({"models": models}), encoding="utf-8")
    offered = [
        {"roster_id": model, "provider": provider, "arm_id": arm + model}
        for model in (exact, inherited)
    ]
    decision = score_candidates(0.5, extract_stage1({}), offered, table=load_capability_table(path))
    expected = inherited if base_enabled else exact
    assert set(decision.candidate_scores) == {expected}
    assert decision.selected_roster_id == expected
    assert decision.selected_arm_id == arm + expected
    assert decision.provider == provider


def test_configured_endpoint_breaks_only_same_model_price_ties() -> None:
    model, configured, alternate = (uuid4().hex for _ in range(3))
    table = {model: replace(capability(model), provider=configured)}
    original = candidates(table)[0]
    other = dict(original, provider=alternate)
    features = extract_stage1({"estimated_input_tokens": 100})
    assert score_candidates(0.5, features, [other, original], table=table).provider == configured
    free = dict(other, input_usd_per_1m=0.0, output_usd_per_1m=0.0)
    for offered in ([original, free], [free, original]):
        decision = score_candidates(0.5, features, offered, table=table)
        assert decision.provider == alternate
        assert decision.candidate_scores[model] == decision.score


def test_near_tie_two_percent_selects_cheapest_only_inside_band() -> None:
    table = {
        "best": capability("best", skill=0.90, price=10.0),
        "near-cheap": capability("near-cheap", skill=0.895, price=1.0),
        "outside-cheapest": capability("outside-cheapest", skill=0.85, price=0.01),
    }
    features = extract_stage1({"estimated_input_tokens": 1000})
    decision = score_candidates(
        0.5, features, candidates(table), table=table, task_domain="general"
    )
    assert decision.model == "near-cheap"
    assert decision.quality_score == pytest.approx(0.55 * 0.895 + 0.45)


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


def test_repeated_tool_errors_escalate_to_highest_calibrated_skill() -> None:
    table = {
        "moonshotai/kimi-k3.1": capability(
            "moonshotai/kimi-k3.1", coding=0.50, tools=0.50
        ),
        "recovery-specialist": capability(
            "recovery-specialist", coding=0.80, tools=0.99
        ),
    }
    features = extract_stage1(
        {
            "has_tools": True,
            "conversation_messages": [
                {"role": "tool", "text": "tool error: first"},
                {"role": "tool", "text": "tool error: second"},
            ],
        }
    )
    decision = score_candidates(
        1.0,
        features,
        candidates(table),
        table=table,
        forced_model="moonshotai/kimi-k3.1",
        task_domain="tools",
    )
    assert decision.model == "recovery-specialist"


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
    assert entry.speed_score == 0.5


def configured_table() -> dict[str, ModelCapability]:
    path = Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    return load_capability_table(path)


def test_low_difficulty_coding_prefers_measured_fastest_model() -> None:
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
    assert decision.model == "z-ai/glm-5.4"


def test_high_difficulty_architecture_prefers_frontier_model() -> None:
    table = configured_table()
    request = {
        "latest_user_text": "Design a distributed architecture and analyze its consistency tradeoffs"
    }
    features = extract_stage1(request)
    decision = score_candidates(
        0.85,
        features,
        candidates(table),
        table=table,
        task_domain=classify_task_domain(request, features),
    )
    assert decision.model in {"moonshotai/kimi-k3.1", "minimax/minimax-m4", "qwen/qwen4-max"}


def test_rolling_share_dampens_dominant_model() -> None:
    table = {
        "dominant": capability("dominant"),
        "alternative": capability("alternative"),
    }
    features = extract_stage1({"estimated_input_tokens": 100})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        route_share={"dominant": 0.72, "alternative": 0.28},
        route_count=100,
    )
    assert decision.model == "alternative"
    assert decision.candidate_scores["dominant"] == pytest.approx(
        decision.candidate_scores["alternative"] - 0.08 * (0.72 - 0.65)
    )


@pytest.mark.parametrize(
    ("difficulty", "expected"),
    [
        (0.0, "low"),
        (0.3499, "low"),
        (0.35, "medium"),
        (0.69, "medium"),
        (0.70, "high"),
        (1.0, "high"),
    ],
)
def test_thinking_effort_follows_difficulty_bands(difficulty: float, expected: str) -> None:
    assert thinking_effort(difficulty, extract_stage1({})) == expected


def test_repeated_tool_errors_force_high_thinking_effort() -> None:
    features = extract_stage1(
        {
            "has_tools": True,
            "conversation_messages": [
                {"role": "tool", "text": "tool error: first"},
                {"role": "tool", "text": "tool error: second"},
            ],
        }
    )
    assert features.consecutive_tool_errors >= 2
    assert thinking_effort(0.10, features) == "high"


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


def test_route_response_reports_high_effort_after_tool_errors() -> None:
    table = configured_table()
    with TestClient(create_app()) as client:
        body = client.post(
            "/route",
            json={
                "schema_version": "policy_router_v1",
                "route_id": "effort-tools-test",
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
    assert body["effort"] == "high"


def test_over_cap_model_yields_to_healthy_peer() -> None:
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

    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        route_share={"dominant": 0.70, "second": 0.20, "third": 0.10},
        route_count=100,
    )
    assert decision.model != "dominant"
    # The dampened model stays visible so operators can still see why it lost.
    assert decision.candidate_scores["dominant"] > 0.0
