from __future__ import annotations

import json
from pathlib import Path

import pytest
import yaml

from capability_table import (
    DEFAULT_ROUTING_PREFS,
    ModelCapability,
    RoutingPrefs,
    load_capability_table,
    load_routing_prefs,
    routing_prefs_payload,
)
from scorer import score_candidates
from stage1 import extract_stage1

ROOT = Path(__file__).resolve().parents[3]
CONFIG = ROOT / "config" / "nuri-models.yaml"
EVIDENCE = ROOT / "bench" / "nuri" / "evidence" / "pref_evidence.json"
TABLE = ROOT / "bench" / "nuri" / "evidence" / "pref_table.md"
DOCS = ROOT / "docs" / "NURI-ARCHITECTURE.md"


def _candidate(model: str) -> dict[str, object]:
    return {
        "roster_id": model,
        "catalog_id": model,
        "provider": "openrouter",
        "capabilities": {},
    }


def _table(*capabilities: ModelCapability) -> dict[str, ModelCapability]:
    return {capability.model: capability for capability in capabilities}


def _stage(errors: int = 0) -> object:
    return extract_stage1(
        {
            "prompt_text": "Fix the failing build.",
            "latest_user_text": "Fix the failing build.",
            "estimated_input_tokens": 64,
            "conversation_messages": [
                {"role": "tool", "tool_results": [{"is_error": True, "text": "build failed"}]}
                for _ in range(errors)
            ],
        }
    )


def _prefs(**overrides: object) -> RoutingPrefs:
    values = {
        "speed_bonus_enabled": False,
        "near_tie_enabled": False,
        "escalation_enabled": False,
        "anti_collapse_enabled": False,
    }
    values.update(overrides)
    return RoutingPrefs(**values)


def test_speed_bonus_prefers_the_faster_model_only_when_enabled() -> None:
    table = _table(
        ModelCapability(
            "fast", "openrouter", "fast", 0.80, 0.10, 0.20, 0.20,
            skills={"general": 0.80}, overall_win_rate=0.70, speed_score=0.95,
        ),
        ModelCapability(
            "slow", "openrouter", "balanced", 0.80, 0.10, 0.20, 0.20,
            skills={"general": 0.82}, overall_win_rate=0.70, speed_score=0.20,
        ),
    )
    candidates = [_candidate("fast"), _candidate("slow")]
    enabled = score_candidates(
        0.20,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        routing=_prefs(speed_bonus_enabled=True),
    )
    disabled = score_candidates(
        0.20,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        routing=_prefs(),
    )
    assert enabled.model == "fast"
    assert disabled.model == "slow"


def test_near_tie_band_saves_cost_only_when_enabled() -> None:
    table = _table(
        ModelCapability(
            "quality", "openrouter", "frontier", 0.90, 1.00, 5.00, 0.50,
            skills={"general": 0.90}, overall_win_rate=0.80,
        ),
        ModelCapability(
            "cheap", "openrouter", "balanced", 0.88, 0.10, 0.20, 0.50,
            skills={"general": 0.88}, overall_win_rate=0.80,
        ),
    )
    candidates = [_candidate("quality"), _candidate("cheap")]
    enabled = score_candidates(
        0.50,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        routing=_prefs(near_tie_enabled=True, near_tie_width=0.02),
    )
    disabled = score_candidates(
        0.50,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        routing=_prefs(),
    )
    assert enabled.model == "cheap"
    assert disabled.model == "quality"


def test_tool_error_escalation_overrides_forced_model_only_when_enabled() -> None:
    table = _table(
        ModelCapability(
            "recovery", "openrouter", "coding", 0.50, 0.20, 0.40, 0.50,
            skills={"coding": 0.95, "tools": 0.90}, overall_win_rate=0.80,
        ),
        ModelCapability(
            "forced", "openrouter", "frontier", 0.90, 0.20, 0.40, 0.50,
            skills={"coding": 0.60}, overall_win_rate=0.90,
        ),
    )
    candidates = [_candidate("recovery"), _candidate("forced")]
    enabled = score_candidates(
        0.50,
        _stage(errors=2),
        candidates,
        table=table,
        task_domain="coding",
        forced_model="forced",
        routing=_prefs(escalation_enabled=True, escalation_threshold=2),
    )
    disabled = score_candidates(
        0.50,
        _stage(errors=2),
        candidates,
        table=table,
        task_domain="coding",
        forced_model="forced",
        routing=_prefs(),
    )
    assert enabled.model == "recovery"
    assert disabled.model == "forced"


def test_anti_collapse_yields_an_over_cap_model_only_when_enabled() -> None:
    table = _table(
        ModelCapability(
            "dominant", "openrouter", "fast", 0.90, 0.20, 0.40, 0.20,
            skills={"general": 0.90}, overall_win_rate=0.90,
        ),
        ModelCapability(
            "peer-a", "openrouter", "fast", 0.85, 0.20, 0.40, 0.20,
            skills={"general": 0.85}, overall_win_rate=0.85,
        ),
        ModelCapability(
            "peer-b", "openrouter", "fast", 0.84, 0.20, 0.40, 0.20,
            skills={"general": 0.84}, overall_win_rate=0.84,
        ),
    )
    candidates = [_candidate(model) for model in table]
    share = {"dominant": 0.70, "peer-a": 0.20, "peer-b": 0.10}
    enabled = score_candidates(
        0.20,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        route_share=share,
        route_count=100,
        routing=_prefs(
            anti_collapse_enabled=True,
            anti_collapse_max_share=0.60,
            anti_collapse_penalty=0.50,
        ),
    )
    disabled = score_candidates(
        0.20,
        _stage(),
        candidates,
        table=table,
        task_domain="general",
        route_share=share,
        route_count=100,
        routing=_prefs(),
    )
    assert enabled.model == "peer-a"
    assert disabled.model == "dominant"


def test_missing_routing_block_keeps_shipped_defaults(tmp_path: Path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(yaml.safe_dump({"schema_version": "nuri_live_pool_v1", "models": {}}))
    assert load_routing_prefs(path) == DEFAULT_ROUTING_PREFS


def test_unknown_routing_flag_is_rejected(tmp_path: Path) -> None:
    path = tmp_path / "models.yaml"
    path.write_text(yaml.safe_dump({"routing": {"mystery": {"enabled": True}}}))
    with pytest.raises(ValueError, match="unknown routing preference"):
        load_routing_prefs(path)


def test_defaults_match_the_evidence_table() -> None:
    evidence = json.loads(EVIDENCE.read_text(encoding="utf-8"))
    defaults = evidence["defaults"]
    measured = routing_prefs_payload(load_routing_prefs(CONFIG))
    assert measured == defaults

    baseline = evidence["baseline"]
    for row in evidence["configs"]:
        metrics = row["metrics"]
        improved = (
            metrics["quality"] > baseline["quality"] + 1e-12
            or metrics["cost_usd"] < baseline["cost_usd"] - 1e-12
            or metrics["latency_ms"] < baseline["latency_ms"] - 1e-9
            or metrics["max_share"] < baseline["max_share"] - 1e-12
        )
        keep = improved and metrics["quality"] >= baseline["quality"] * 0.99
        assert row["keep"] is keep, row["name"]
    assert evidence["prompts"] == 308
    assert evidence["holdout_sha256"]

    # The documentation must carry the generated table verbatim, not a stale copy.
    assert TABLE.read_text(encoding="utf-8").strip() in DOCS.read_text(encoding="utf-8")


def test_config_and_evidence_are_the_same_object(tmp_path: Path) -> None:
    """Guards the loader path the app uses for hot reload."""
    table = load_capability_table(CONFIG)
    assert table
    path = tmp_path / "models.yaml"
    path.write_text(
        yaml.safe_dump(
            {
                "schema_version": "nuri_live_pool_v1",
                "routing": {
                    "speed_bonus": {"enabled": True, "weight": 0.2, "easy_quality": 0.1},
                    "near_tie_band": {"enabled": False, "width": 0.03},
                    "tool_error_escalation": {"enabled": False, "threshold": 3},
                    "anti_collapse": {"enabled": False, "max_share": 0.5, "penalty": 0.25},
                },
                "models": {},
            }
        )
    )
    prefs = load_routing_prefs(path)
    assert prefs == RoutingPrefs(
        speed_bonus_enabled=True,
        speed_bonus_weight=0.2,
        speed_bonus_easy_quality=0.1,
        near_tie_enabled=False,
        near_tie_width=0.03,
        escalation_enabled=False,
        escalation_threshold=3,
        anti_collapse_enabled=False,
        anti_collapse_max_share=0.5,
        anti_collapse_penalty=0.25,
    )