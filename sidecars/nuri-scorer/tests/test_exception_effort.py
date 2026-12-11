from __future__ import annotations

from pathlib import Path

import pytest
import yaml
from fastapi.testclient import TestClient

from app import create_app
from capability_table import (
    load_capability_table,
    load_exception_path_config,
)
from scorer import (
    exception_min_failures,
    exception_path_signal,
    exception_signal,
    exception_thinking_effort,
    score_candidates,
    thinking_effort,
)
from stage1 import extract_stage1

ROOT = Path(__file__).resolve().parents[3]

EXCEPTION_CONFIG = """
exception_path:
  pace_guard:
    enabled: false
  min_failures: 3
models:
  ordinary/model:
    enabled: true
    provider: openai
    tier: mid
    capability: 0.60
    difficulty_center: 0.50
    input_usd: 1.0
    output_usd: 2.0
    skills:
      coding: 0.60
      reasoning: 0.60
      tools: 0.60
      general: 0.60
      overall_win_rate: 0.60
  gpt-6.3-astra:
    enabled: true
    exception_only: true
    provider: openai
    tier: frontier/hard
    capability: 0.99
    difficulty_center: 0.90
    input_usd: 8.0
    output_usd: 40.0
    skills:
      coding: 0.99
      reasoning: 0.99
      tools: 0.99
      general: 0.99
      overall_win_rate: 0.99
"""


def write_config(tmp_path: Path) -> Path:
    path = tmp_path / "models.yaml"
    path.write_text(EXCEPTION_CONFIG, encoding="utf-8")
    return path


def candidates(table):
    return [
        {"roster_id": model, "catalog_id": model, "provider": entry.provider}
        for model, entry in table.items()
    ]


def test_exception_path_config_defaults_pace_guard_off(tmp_path: Path) -> None:
    config = load_exception_path_config(write_config(tmp_path))
    assert config.pace_guard.enabled is False
    assert config.min_failures == 3
    assert load_exception_path_config().pace_guard.enabled is False


def test_only_gpt_63_is_enabled_for_codex_exceptions() -> None:
    path = ROOT / "config" / "nuri-models.yaml"
    payload = yaml.safe_load(path.read_text(encoding="utf-8"))
    codex = {
        model: entry
        for model, entry in payload["models"].items()
        if model.startswith("gpt-")
    }
    enabled = {model for model, entry in codex.items() if entry.get("enabled") is True}
    assert enabled == {"gpt-6.3-astra"}
    assert codex["gpt-6.3-astra"]["exception_only"] is True
    assert payload["exception_path"] == {
        "pace_guard": {"enabled": False},
        "min_failures": 3,
    }
    table = load_capability_table(path)
    assert table["gpt-6.3-astra"].exception_only is True


@pytest.mark.parametrize(
    ("difficulty", "expected"),
    [(0.0, "medium"), (0.50, "medium"), (0.699, "medium"), (0.70, "xhigh"), (1.0, "xhigh")],
)
def test_exception_effort_is_medium_or_xhigh(difficulty: float, expected: str) -> None:
    features = extract_stage1({})
    assert exception_thinking_effort(difficulty, features) == expected
    assert thinking_effort(difficulty, features, exception_only=True) == expected


def test_exception_signal_waits_for_three_failures() -> None:
    two = extract_stage1(
        {
            "conversation_messages": [
                {"role": "tool", "text": "tool error: first"},
                {"role": "tool", "text": "tool error: second"},
            ]
        }
    )
    three = extract_stage1(
        {
            "conversation_messages": [
                {"role": "tool", "text": "tool error: first"},
                {"role": "tool", "text": "tool error: second"},
                {"role": "tool", "text": "tool error: third"},
            ]
        }
    )
    assert exception_path_signal({}, two, min_failures=3) is False
    assert exception_path_signal({}, three, min_failures=3) is True
    assert exception_path_signal({"exception_path": True}, two, min_failures=3) is True
    assert exception_path_signal({"previous_attempts_failed": 3}, two) is True
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 3}}) is True
    assert exception_signal({"exception": {"stuck": False, "consecutive_failures": 9}}) is False
    assert exception_signal({"exception": {"stuck": True, "consecutive_failures": 2}}) is False


def test_exception_signal_env_threshold(monkeypatch) -> None:
    monkeypatch.setenv("NURI_EXCEPTION_MIN_FAILURES", "5")
    assert exception_min_failures() == 5
    assert exception_signal({"previous_attempts_failed": 3}) is False
    assert exception_signal({"previous_attempts_failed": 5}) is True
    monkeypatch.setenv("NURI_EXCEPTION_MIN_FAILURES", "not-a-number")
    assert exception_min_failures() == 3


def test_exception_only_model_needs_the_signal(tmp_path: Path) -> None:
    table = load_capability_table(write_config(tmp_path))
    features = extract_stage1({"estimated_input_tokens": 500})
    ordinary = score_candidates(
        0.5,
        features,
        candidates(table),
        table=table,
        task_domain="general",
    )
    assert ordinary.model == "ordinary/model"

    exceptional = score_candidates(
        0.9,
        features,
        candidates(table),
        table=table,
        task_domain="general",
        exception_detected=True,
    )
    assert exceptional.model == "gpt-6.3-astra"
    assert exceptional.effort == "xhigh"


def test_route_response_reports_xhigh_for_exception_model(tmp_path: Path) -> None:
    path = write_config(tmp_path)
    with TestClient(create_app(capability_path=path)) as client:
        body = client.post(
            "/route",
            json={
                "schema_version": "policy_router_v1",
                "route_id": "exception-effort",
                "latest_user_text": "Recover the failed deployment",
                "estimated_input_tokens": 64,
                "candidate_models": ["gpt-6.3-astra"],
                "candidate_providers": {"gpt-6.3-astra": "openai"},
                "has_tools": True,
                "conversation_messages": [
                    {"role": "tool", "text": "tool error: first"},
                    {"role": "tool", "text": "tool error: second"},
                    {"role": "tool", "text": "tool error: third"},
                ],
            },
        ).json()
    assert body["model"] == "gpt-6.3-astra"
    assert body["effort"] == "xhigh"