from __future__ import annotations

from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app import create_app
from capability_table import ModelCapability, load_capability_table
from scorer import exception_min_failures, exception_signal, score_candidates
from stage1 import extract_stage1

POOL_YAML = """models:
  ordinary/model:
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
  openai/gpt-5.6-luna:
    enabled: true
    exception_only: true
    provider: openai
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
        "route_id": "exception-test",
        "prompt_text": "Explain how this parser handles malformed input.",
        "latest_user_text": "Explain how this parser handles malformed input.",
        "estimated_input_tokens": 64,
        "candidates": candidates(table),
    }
    body.update(overrides)
    return body


def test_yaml_parses_exception_only_and_defaults_to_false(tmp_path: Path) -> None:
    table = pool(tmp_path)
    assert table["openai/gpt-5.6-luna"].exception_only is True
    assert table["ordinary/model"].exception_only is False


def test_exception_only_must_be_boolean(tmp_path: Path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(
        POOL_YAML.replace("exception_only: true", "exception_only: maybe"), encoding="utf-8"
    )
    with pytest.raises(ValueError, match="exception_only"):
        load_capability_table(path)


def test_normal_request_never_selects_exception_only_model(tmp_path: Path) -> None:
    table = pool(tmp_path)
    features = extract_stage1({"estimated_input_tokens": 500})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        preferred_models=["openai/gpt-5.6-luna"],
    )
    assert decision.model == "ordinary/model"
    assert set(decision.candidate_scores) == {"ordinary/model"}


def test_stuck_signal_with_three_failures_admits_exception_only_model(tmp_path: Path) -> None:
    table = pool(tmp_path)
    features = extract_stage1({"estimated_input_tokens": 500})
    decision = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        exception_detected=True,
    )
    assert decision.model == "openai/gpt-5.6-luna"
    assert set(decision.candidate_scores) == {"ordinary/model", "openai/gpt-5.6-luna"}


def test_signal_with_two_failures_does_not_admit_exception_only_model(tmp_path: Path) -> None:
    table = pool(tmp_path)
    with TestClient(create_app(capability_path=tmp_path / "models.yaml")) as client:
        body = client.post(
            "/route",
            json=route_body(
                table, exception={"stuck": True, "consecutive_failures": 2}
            ),
        ).json()
    assert body["model"] == "ordinary/model"
    assert set(body["candidate_scores"]) == {"ordinary/model"}


def test_unknown_model_defaults_to_not_exception_only() -> None:
    features = extract_stage1({"estimated_input_tokens": 10})
    decision = score_candidates(
        0.5,
        features,
        [{"roster_id": "vendor/mystery", "provider": "openrouter", "capabilities": {"tier": "mid"}}],
        table={},
    )
    assert decision.model == "vendor/mystery"
    assert set(decision.candidate_scores) == {"vendor/mystery"}


def test_only_exception_only_candidates_fail_closed_without_signal(tmp_path: Path) -> None:
    table = {"openai/gpt-5.6-luna": pool(tmp_path)["openai/gpt-5.6-luna"]}
    with pytest.raises(ValueError, match="exception-only"):
        score_candidates(
            0.5,
            extract_stage1({"estimated_input_tokens": 10}),
            candidates(table),
            table=table,
            forced_model="openai/gpt-5.6-luna",
        )


def test_exception_signal_reads_body_and_retry_flag(monkeypatch) -> None:
    assert exception_signal({}) is False
    assert exception_signal({"exception": {"stuck": False, "consecutive_failures": 9}}) is False
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 3}}) is True
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 2}}) is False
    assert exception_signal({"exception": {"stuck": True}}) is False
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": "3"}}) is True
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": True}}) is False
    assert exception_signal({"previous_attempts_failed": 3}) is True
    assert exception_signal({"previous_attempts_failed": 2}) is False
    assert exception_signal({"previous_attempts_failed": -1}) is False
    monkeypatch.setenv("NURI_EXCEPTION_MIN_FAILURES", "5")
    assert exception_min_failures() == 5
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 3}}) is False
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 5}}) is True
    monkeypatch.setenv("NURI_EXCEPTION_MIN_FAILURES", "not-a-number")
    assert exception_min_failures() == 3


def test_route_never_serves_exception_only_without_signal(tmp_path: Path) -> None:
    table = pool(tmp_path)
    with TestClient(create_app(capability_path=tmp_path / "models.yaml")) as client:
        normal = client.post("/route", json=route_body(table)).json()
        assert normal["model"] == "ordinary/model"
        assert set(normal["candidate_scores"]) == {"ordinary/model"}

        low = client.post(
            "/route",
            json=route_body(table, exception={"stuck": True, "consecutive_failures": 2}),
        ).json()
        assert low["model"] == "ordinary/model"

        stuck = client.post(
            "/route",
            json=route_body(table, exception={"stuck": True, "consecutive_failures": 3}),
        ).json()
        assert stuck["model"] == "openai/gpt-5.6-luna"

        retry = client.post(
            "/route", json=route_body(table, previous_attempts_failed=3)
        ).json()
        assert retry["model"] == "openai/gpt-5.6-luna"


def test_configured_codex_models_are_all_exception_only() -> None:
    path = Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    table = load_capability_table(path)
    gated = {model for model, entry in table.items() if entry.exception_only}
    codex_catalog = {
        "gpt-5.6-luna",
        "gpt-5.6-terra",
        "gpt-5.6-sol",
        "gpt-6-luna",
        "gpt-6-sol",
        "gpt-6.1-sol",
        "gpt-6.2-sol",
        "gpt-6.1-terra",
    }
    assert codex_catalog <= {model.removeprefix("openai/") for model in gated}
    for model in codex_catalog:
        assert table[model].exception_only is True
        assert table[f"openai/{model}"].exception_only is True
    # Nothing else is exception-only, and no entry is both gated.
    assert all(model.removeprefix("openai/") in codex_catalog for model in gated)
    assert not any(entry.refusal_only and entry.exception_only for entry in table.values())
