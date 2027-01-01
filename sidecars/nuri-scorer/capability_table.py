"""Refreshable capability, domain-skill, and price data for the live pool."""

from __future__ import annotations

import json
import math
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Mapping

import yaml

# The deterministic fallback's forced target. Like the Stage-1 rule targets it
# must be a model the open-only product offers, or an XGBoost failure silently
# degrades to the best eligible utility (#662). It matches Go's prod Compose
# ROUTER_POLICY_DEADLINE_DEFAULT_MODEL after #664.
DEFAULT_MODEL = "minimax/minimax-m3.1-flash"
SKILL_DOMAINS = ("coding", "reasoning", "tools", "general")


@dataclass(frozen=True)
class RoutingPrefs:
    """Operator-owned routing preferences, read from the `routing:` block.

    Every preference is off-able so its effect can be measured against a
    neutral baseline. Disabled means "this preference does not influence the
    decision at all", not "this preference is scaled to zero".
    """

    speed_bonus_enabled: bool = True
    speed_bonus_weight: float = 0.12
    # How much of an easy turn's quality score is throughput (vs. measured
    # skill). 0.65 is the historical blend; 0 leaves only the additive bonus.
    speed_bonus_easy_quality: float = 0.65
    near_tie_enabled: bool = True
    near_tie_width: float = 0.02
    escalation_enabled: bool = True
    escalation_threshold: int = 2
    anti_collapse_enabled: bool = True
    anti_collapse_max_share: float = 0.60
    anti_collapse_penalty: float = 0.50


DEFAULT_ROUTING_PREFS = RoutingPrefs()


@dataclass(frozen=True)
class ModelCapability:
    model: str
    provider: str
    tier: str
    capability: float
    input_usd: float
    output_usd: float
    difficulty_center: float
    skills: Mapping[str, float] = field(default_factory=dict)
    overall_win_rate: float | None = None
    speed_score: float = 0.5
    # Abliterated / uncensored models serve refusal turns only. The scorer
    # excludes them from every request that carries no refusal signal.
    refusal_only: bool = False
    # How many graded answers back `skills` (an evaluator fact, #534). None
    # means the pool file does not say: unknown is never treated as thin.
    measured_samples: int | None = None


class CapabilityTable(dict[str, ModelCapability]):
    """Keep explicit exclusions separate from models without measurements."""

    def __init__(self) -> None:
        super().__init__()
        self.disabled: set[str] = set()


_DEFAULTS = (
    ModelCapability("minimax/minimax-m4", "openrouter", "fast/balanced", 0.62, 0.80, 3.10, 0.20, speed_score=0.55),
    # The deterministic targets (stage1.GREETING_MODEL, DEFAULT_MODEL) must be
    # servable from the built-in table too, or they degrade on a bare local run
    # (#662).
    ModelCapability("minimax/minimax-m3.1-flash", "minimax", "high", 0.62, 0.15, 0.60, 0.20),
    ModelCapability("moonshotai/kimi-k3.1", "openrouter", "frontier/hard", 0.92, 2.00, 10.00, 0.85, speed_score=0.45),
    ModelCapability("z-ai/glm-5.4", "openrouter", "balanced/coding", 0.78, 1.00, 3.20, 0.55),
    ModelCapability("deepseek/deepseek-v4.1-flash", "openrouter", "fast", 0.58, 0.10, 0.50, 0.15, speed_score=0.95),
    ModelCapability("amazon/ergo-1.0", "openrouter", "high", 0.86, 0.50, 1.50, 0.72, speed_score=0.78),
)
# Pool models the pool file disables. They stay known so the scorer recognises
# them, but never rank, exactly as when the table is loaded from the file.
_DISABLED_DEFAULTS = (
    "tencent/hy4",
    "qwen/qwen4-35b-a3b",
    "thinkingmachines/inkling-2-small",
)


def default_capability_table() -> CapabilityTable:
    """The built-in pool, kept in step with `config/nuri-models.yaml`.

    It is used only when no `NURI_CAPABILITY_TABLE` is configured (local runs
    and tests). `tests/test_skill_ranking.py` pins that its enabled and
    disabled sets match the pool file.
    """
    table = CapabilityTable()
    table.update({entry.model: entry for entry in _DEFAULTS})
    table.disabled.update(_DISABLED_DEFAULTS)
    return table


def _finite(value: Any, name: str, *, minimum: float = 0.0, maximum: float | None = None) -> float:
    if isinstance(value, bool):
        raise ValueError(f"{name} must be numeric")
    try:
        number = float(value)
    except (TypeError, ValueError, OverflowError) as exc:
        raise ValueError(f"{name} must be numeric") from exc
    if not math.isfinite(number) or number < minimum or (maximum is not None and number > maximum):
        raise ValueError(f"{name} is outside its valid range")
    return number


def _boolean(value: Any, name: str) -> bool:
    if not isinstance(value, bool):
        raise ValueError(f"{name} must be a boolean")
    return value


def _count(value: Any, name: str) -> int:
    """A sample count is a plain integer of graded answers, never a guess."""
    if isinstance(value, bool) or not isinstance(value, int) or value < 1:
        raise ValueError(f"{name} must be an integer >= 1")
    return value


def _skills(raw: Mapping[str, Any], model: str) -> tuple[dict[str, float], float | None]:
    raw_skills = raw.get("skills") or {}
    if not isinstance(raw_skills, Mapping):
        raise ValueError(f"{model}.skills must be a mapping")
    skills = {
        domain: _finite(raw_skills[domain], f"{model}.skills.{domain}", maximum=1.0)
        for domain in SKILL_DOMAINS
        if domain in raw_skills
    }
    raw_overall = raw_skills.get("overall_win_rate", raw.get("overall_win_rate"))
    overall = (
        _finite(raw_overall, f"{model}.skills.overall_win_rate", maximum=1.0)
        if raw_overall is not None
        else None
    )
    return skills, overall


def load_capability_table(path: str | Path | None = None) -> dict[str, ModelCapability]:
    if path is None:
        return default_capability_table()
    source = Path(path)
    with source.open("r", encoding="utf-8") as handle:
        if source.suffix.lower() == ".json":
            payload = json.load(handle)
        else:
            payload = yaml.safe_load(handle)
    raw_models = payload.get("models") if isinstance(payload, Mapping) else payload
    if isinstance(raw_models, list):
        raw_models = {entry.get("model"): entry for entry in raw_models if isinstance(entry, Mapping)}
    if not isinstance(raw_models, Mapping) or not raw_models:
        raise ValueError("capability table must contain a non-empty models mapping")
    table = CapabilityTable()
    for model, raw in raw_models.items():
        if not isinstance(model, str) or not model or not isinstance(raw, Mapping):
            raise ValueError("invalid capability table entry")
        if raw.get("enabled") is False:
            table.disabled.add(model)
            continue
        center_default = next((entry.difficulty_center for entry in _DEFAULTS if entry.model == model), 0.55)
        skills, overall = _skills(raw, model)
        entry = ModelCapability(
            model=model,
            provider=str(raw.get("provider") or "openrouter"),
            tier=str(raw.get("tier") or "balanced"),
            capability=_finite(raw.get("capability"), f"{model}.capability", maximum=1.0),
            input_usd=_finite(raw.get("input_usd"), f"{model}.input_usd"),
            output_usd=_finite(raw.get("output_usd"), f"{model}.output_usd"),
            difficulty_center=_finite(raw.get("difficulty_center", center_default), f"{model}.difficulty_center", maximum=1.0),
            skills=skills,
            overall_win_rate=overall,
            speed_score=_finite(raw.get("speed_score", 0.5), f"{model}.speed_score", maximum=1.0),
            refusal_only=_boolean(raw.get("refusal_only", False), f"{model}.refusal_only"),
            measured_samples=(
                _count(raw["measured_samples"], f"{model}.measured_samples")
                if raw.get("measured_samples") is not None
                else None
            ),
        )
        table[model] = entry
    if not table:
        raise ValueError("capability table must have at least one enabled model")
    return table


def _unit(value: Any, name: str, *, minimum: float = 0.0, maximum: float = 1.0) -> float:
    return _finite(value, name, minimum=minimum, maximum=maximum)


_ROUTING_FIELDS: dict[str, tuple[str, ...]] = {
    "speed_bonus": ("enabled", "weight", "easy_quality"),
    "near_tie_band": ("enabled", "width"),
    "tool_error_escalation": ("enabled", "threshold"),
    "anti_collapse": ("enabled", "max_share", "penalty"),
}


def routing_prefs_payload(prefs: RoutingPrefs) -> dict[str, Any]:
    return {
        "speed_bonus": {
            "enabled": prefs.speed_bonus_enabled,
            "weight": prefs.speed_bonus_weight,
            "easy_quality": prefs.speed_bonus_easy_quality,
        },
        "near_tie_band": {
            "enabled": prefs.near_tie_enabled,
            "width": prefs.near_tie_width,
        },
        "tool_error_escalation": {
            "enabled": prefs.escalation_enabled,
            "threshold": prefs.escalation_threshold,
        },
        "anti_collapse": {
            "enabled": prefs.anti_collapse_enabled,
            "max_share": prefs.anti_collapse_max_share,
            "penalty": prefs.anti_collapse_penalty,
        },
    }


def load_routing_prefs(path: str | Path | None = None) -> RoutingPrefs:
    """Parse the `routing:` block. A missing block keeps the shipped defaults."""
    if path is None:
        return DEFAULT_ROUTING_PREFS
    source = Path(path)
    with source.open("r", encoding="utf-8") as handle:
        if source.suffix.lower() == ".json":
            payload = json.load(handle)
        else:
            payload = yaml.safe_load(handle)
    block = payload.get("routing") if isinstance(payload, Mapping) else None
    if block is None:
        return DEFAULT_ROUTING_PREFS
    if not isinstance(block, Mapping):
        raise ValueError("routing must be a mapping")
    unknown = set(block) - set(_ROUTING_FIELDS)
    if unknown:
        raise ValueError(f"unknown routing preference: {sorted(unknown)[0]}")
    values: dict[str, Any] = {}
    for flag, keys in _ROUTING_FIELDS.items():
        raw = block.get(flag)
        if raw is None:
            continue
        if not isinstance(raw, Mapping):
            raise ValueError(f"routing.{flag} must be a mapping")
        stray = set(raw) - set(keys)
        if stray:
            raise ValueError(f"unknown routing.{flag} key: {sorted(stray)[0]}")
        if "enabled" in raw:
            values[f"{flag}.enabled"] = _boolean(raw["enabled"], f"routing.{flag}.enabled")
        if flag == "speed_bonus" and "weight" in raw:
            values["speed_bonus.weight"] = _unit(raw["weight"], "routing.speed_bonus.weight")
        if flag == "speed_bonus" and "easy_quality" in raw:
            values["speed_bonus.easy_quality"] = _unit(
                raw["easy_quality"], "routing.speed_bonus.easy_quality"
            )
        if flag == "near_tie_band" and "width" in raw:
            values["near_tie_band.width"] = _unit(raw["width"], "routing.near_tie_band.width")
        if flag == "tool_error_escalation" and "threshold" in raw:
            threshold = raw["threshold"]
            if isinstance(threshold, bool) or not isinstance(threshold, int) or threshold < 1:
                raise ValueError("routing.tool_error_escalation.threshold must be an integer >= 1")
            values["tool_error_escalation.threshold"] = threshold
        if flag == "anti_collapse" and "max_share" in raw:
            values["anti_collapse.max_share"] = _unit(
                raw["max_share"], "routing.anti_collapse.max_share", minimum=0.01
            )
        if flag == "anti_collapse" and "penalty" in raw:
            values["anti_collapse.penalty"] = _unit(raw["penalty"], "routing.anti_collapse.penalty")
    return _prefs_from_values(values)


def _prefs_from_values(values: Mapping[str, Any]) -> RoutingPrefs:
    return RoutingPrefs(
        speed_bonus_enabled=bool(values.get("speed_bonus.enabled", DEFAULT_ROUTING_PREFS.speed_bonus_enabled)),
        speed_bonus_weight=float(values.get("speed_bonus.weight", DEFAULT_ROUTING_PREFS.speed_bonus_weight)),
        speed_bonus_easy_quality=float(
            values.get("speed_bonus.easy_quality", DEFAULT_ROUTING_PREFS.speed_bonus_easy_quality)
        ),
        near_tie_enabled=bool(values.get("near_tie_band.enabled", DEFAULT_ROUTING_PREFS.near_tie_enabled)),
        near_tie_width=float(values.get("near_tie_band.width", DEFAULT_ROUTING_PREFS.near_tie_width)),
        escalation_enabled=bool(values.get("tool_error_escalation.enabled", DEFAULT_ROUTING_PREFS.escalation_enabled)),
        escalation_threshold=int(values.get("tool_error_escalation.threshold", DEFAULT_ROUTING_PREFS.escalation_threshold)),
        anti_collapse_enabled=bool(values.get("anti_collapse.enabled", DEFAULT_ROUTING_PREFS.anti_collapse_enabled)),
        anti_collapse_max_share=float(values.get("anti_collapse.max_share", DEFAULT_ROUTING_PREFS.anti_collapse_max_share)),
        anti_collapse_penalty=float(values.get("anti_collapse.penalty", DEFAULT_ROUTING_PREFS.anti_collapse_penalty)),
    )


def table_payload(table: Mapping[str, ModelCapability]) -> dict[str, Any]:
    models: dict[str, dict[str, Any]] = {}
    for model, entry in sorted(table.items()):
        payload: dict[str, Any] = {
            "provider": entry.provider,
            "tier": entry.tier,
            "capability": entry.capability,
            "input_usd": entry.input_usd,
            "output_usd": entry.output_usd,
            "difficulty_center": entry.difficulty_center,
            "speed_score": entry.speed_score,
            "refusal_only": entry.refusal_only,
        }
        if entry.measured_samples is not None:
            payload["measured_samples"] = entry.measured_samples
        if entry.skills or entry.overall_win_rate is not None:
            payload["skills"] = {domain: entry.skills[domain] for domain in SKILL_DOMAINS if domain in entry.skills}
            if entry.overall_win_rate is not None:
                payload["skills"]["overall_win_rate"] = entry.overall_win_rate
        models[model] = payload
    return {"schema_version": "nuri_live_pool_v1", "models": models}
