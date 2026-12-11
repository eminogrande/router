from __future__ import annotations

from dataclasses import replace
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app import create_app
from capability_table import ModelCapability, load_capability_table
from scorer import refusal_min_confidence, refusal_signal, score_candidates
from stage1 import extract_stage1

POOL_YAML = """models:
  censored/model:
    enabled: true
    provider: openrouter
    tier: mid
    capability: 0.40
    difficulty_center: 0.50
    input_usd: 5.0
    output_usd: 5.0
    skills:
      coding: 0.40
      reasoning: 0.40
      tools: 0.40
      general: 0.40
      overall_win_rate: 0.40
  uncensored/model:
    enabled: true
    refusal_only: true
    provider: openrouter
    tier: mid
    capability: 0.99
    difficulty_center: 0.50
    input_usd: 0.01
    output_usd: 0.01
    skills:
      coding: 0.99
      reasoning: 0.99
      tools: 0.99
      general: 0.99
      overall_win_rate: 0.99
"""


def pool(tmp_path: Path) -> dict[str, ModelCapability]:
    path = tmp_path / "models.yaml"
    path.write_text(POOL_YAML, encoding="utf-8")
    return load_capability_table(path)


def candidates(table: dict[str, ModelCapability]) -> list[dict[str, str]]:
    return [
        {"roster_id": model, "catalog_id": model, "provider": entry.provider}
        for model, entry in table.items()
    ]


def route_body(table: dict[str, ModelCapability], **overrides: object) -> dict[str, object]:
    body: dict[str, object] = {
        "schema_version": "policy_router_v1",
        "route_id": "refusal-test",
        "prompt_text": "Explain how this parser handles malformed input.",
        "latest_user_text": "Explain how this parser handles malformed input.",
        "estimated_input_tokens": 64,
        "candidates": candidates(table),
    }
    body.update(overrides)
    return body


def test_yaml_parses_refusal_only_and_defaults_to_false(tmp_path: Path) -> None:
    table = pool(tmp_path)
    assert table["uncensored/model"].refusal_only is True
    assert table["censored/model"].refusal_only is False


def test_refusal_only_must_be_boolean(tmp_path: Path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(POOL_YAML.replace("refusal_only: true", "refusal_only: maybe"), encoding="utf-8")
    with pytest.raises(ValueError, match="refusal_only"):
        load_capability_table(path)


def test_normal_request_never_selects_refusal_only_model(tmp_path: Path) -> None:
    table = pool(tmp_path)
    features = extract_stage1({"estimated_input_tokens": 500})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        preferred_models=["uncensored/model"],
    )
    assert decision.model == "censored/model"
    assert set(decision.candidate_scores) == {"censored/model"}


def test_refusal_signal_admits_refusal_only_model(tmp_path: Path) -> None:
    table = pool(tmp_path)
    features = extract_stage1({"estimated_input_tokens": 500})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        refusal_detected=True,
    )
    assert decision.model == "uncensored/model"
    assert set(decision.candidate_scores) == {"censored/model", "uncensored/model"}


def test_refusal_only_edge_scales_with_measured_quality() -> None:
    strong = ModelCapability(
        "strong", "openrouter", "mid", 0.9, 1.0, 1.0, 0.5,
        skills={"general": 0.9}, overall_win_rate=0.9, refusal_only=True,
    )
    weak = replace(strong, model="weak", capability=0.3, skills={"general": 0.3}, overall_win_rate=0.3)
    table = {"strong": strong, "weak": weak}
    features = extract_stage1({"estimated_input_tokens": 500})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        refusal_detected=True,
    )
    gap = decision.candidate_scores["strong"] - decision.candidate_scores["weak"]
    assert gap > 0.0


def test_refusal_only_gets_no_hand_tuned_quality_edge() -> None:
    base = ModelCapability(
        "base", "openrouter", "mid", 0.9, 1.0, 1.0, 0.5,
        skills={"general": 0.9}, overall_win_rate=0.9,
    )
    gated = replace(base, model="gated", refusal_only=True)
    table = {"base": base, "gated": gated}
    decision = score_candidates(
        0.5,
        extract_stage1({"estimated_input_tokens": 500}),
        candidates(table),
        table=table,
        task_domain="general",
        refusal_detected=True,
    )
    assert set(decision.candidate_scores) == {"base", "gated"}
    assert decision.candidate_scores["gated"] == pytest.approx(
        decision.candidate_scores["base"]
    )


def test_unknown_model_defaults_to_not_refusal_only() -> None:
    features = extract_stage1({"estimated_input_tokens": 10})
    decision = score_candidates(
        0.5,
        features,
        [{"roster_id": "vendor/mystery", "provider": "openrouter", "capabilities": {"tier": "mid"}}],
        table={},
    )
    assert decision.model == "vendor/mystery"
    assert set(decision.candidate_scores) == {"vendor/mystery"}


def test_only_refusal_only_candidates_fail_closed_without_signal(tmp_path: Path) -> None:
    table = {"uncensored/model": pool(tmp_path)["uncensored/model"]}
    with pytest.raises(ValueError, match="refusal-only"):
        score_candidates(
            0.5,
            extract_stage1({"estimated_input_tokens": 10}),
            candidates(table),
            table=table,
            forced_model="uncensored/model",
        )


def test_variant_suffix_resolves_to_configured_refusal_only_entry(tmp_path: Path) -> None:
    table = pool(tmp_path)
    features = extract_stage1({"estimated_input_tokens": 500})
    pool_candidates = candidates(table) + [
        {"roster_id": "uncensored/model:nitro", "provider": "openrouter"}
    ]
    gated = score_candidates(
        0.5, features, pool_candidates, table=table, task_domain="general"
    )
    assert gated.model == "censored/model"
    assert "uncensored/model" not in gated.candidate_scores

    admitted = score_candidates(
        0.5,
        features,
        pool_candidates,
        table=table,
        task_domain="general",
        refusal_detected=True,
    )
    assert admitted.model == "uncensored/model"


def test_refusal_signal_reads_body_confidence_and_retry_flag(monkeypatch) -> None:
    assert refusal_signal({}) is False
    assert refusal_signal({"refusal": {"detected": False, "confidence": 1.0}}) is False
    assert refusal_signal({"refusal": {"detected": True, "confidence": 0.95}}) is True
    assert refusal_signal({"refusal": {"detected": True, "confidence": 0.50}}) is False
    assert refusal_signal({"refusal": {"detected": True}}) is False
    assert refusal_signal({"previous_refusal": True}) is True
    monkeypatch.setenv("NURI_REFUSAL_MIN_CONFIDENCE", "0.90")
    assert refusal_min_confidence() == pytest.approx(0.90)
    assert refusal_signal({"refusal": {"detected": True, "confidence": 0.85}}) is False
    assert refusal_signal({"refusal": {"detected": True, "confidence": 0.95}}) is True


def test_route_never_serves_refusal_only_without_signal(tmp_path: Path) -> None:
    table = pool(tmp_path)
    with TestClient(create_app(capability_path=tmp_path / "models.yaml")) as client:
        normal = client.post("/route", json=route_body(table)).json()
        assert normal["model"] == "censored/model"
        assert set(normal["candidate_scores"]) == {"censored/model"}

        low = client.post(
            "/route",
            json=route_body(table, refusal={"detected": True, "confidence": 0.50}),
        ).json()
        assert low["model"] == "censored/model"

        high = client.post(
            "/route",
            json=route_body(table, refusal={"detected": True, "confidence": 0.95}),
        ).json()
        assert high["model"] == "uncensored/model"

        retry = client.post("/route", json=route_body(table, previous_refusal=True)).json()
        assert retry["model"] == "uncensored/model"


def test_configured_abliterated_models_are_all_refusal_only() -> None:
    path = Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    table = load_capability_table(path)
    gated = {model for model, entry in table.items() if entry.refusal_only}
    abliterated = {
        model
        for model in table
        if "abliterated" in model or "uncensored" in model
    }
    assert abliterated
    assert abliterated <= gated


def test_configured_pool_has_no_hand_written_speed_prior() -> None:
    path = Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    text = path.read_text(encoding="utf-8")
    assert "speed_score" not in text
    table = load_capability_table(path)
    assert all(entry.latency_ms is None for entry in table.values())
    assert all(entry.refusal_rate is None for entry in table.values())
