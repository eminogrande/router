"""Refreshable capability, domain-skill, and price data for the live pool."""

from __future__ import annotations

import json
import math
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Mapping

import yaml

DEFAULT_MODEL = "minimax/minimax-m4"
SKILL_DOMAINS = ("coding", "reasoning", "tools", "general")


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
    # Exception-only models stay out of ordinary routing and need an explicit
    # exception signal before they can be selected.
    exception_only: bool = False


@dataclass(frozen=True)
class PaceGuardConfig:
    enabled: bool = False


@dataclass(frozen=True)
class ExceptionPathConfig:
    pace_guard: PaceGuardConfig = field(default_factory=PaceGuardConfig)
    min_failures: int = 3


_DEFAULTS = (
    ModelCapability("minimax/minimax-m4", "openrouter", "fast/balanced", 0.62, 0.80, 3.10, 0.20, speed_score=0.55),
    ModelCapability("moonshotai/kimi-k3.1", "openrouter", "frontier/hard", 0.92, 2.00, 10.00, 0.85, speed_score=0.45),
    ModelCapability("z-ai/glm-5.4", "openrouter", "balanced/coding", 0.78, 1.00, 3.20, 0.55),
    ModelCapability("deepseek/deepseek-v4.1-flash", "openrouter", "fast", 0.58, 0.10, 0.50, 0.15, speed_score=0.95),
    ModelCapability("amazon/ergo-1.0", "openrouter", "high", 0.86, 0.50, 1.50, 0.72, speed_score=0.78),
    ModelCapability("tencent/hy4", "openrouter", "high", 0.84, 0.40, 1.20, 0.68),
    ModelCapability("qwen/qwen4-35b-a3b", "openrouter", "mid", 0.70, 0.15, 0.60, 0.42),
    ModelCapability("thinkingmachines/inkling-2-small", "openrouter", "mid", 0.68, 0.30, 0.90, 0.38, speed_score=0.80),
)


def default_capability_table() -> dict[str, ModelCapability]:
    return {entry.model: entry for entry in _DEFAULTS}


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


def _read_payload(path: str | Path) -> Any:
    source = Path(path)
    with source.open("r", encoding="utf-8") as handle:
        if source.suffix.lower() == ".json":
            return json.load(handle)
        return yaml.safe_load(handle)


def load_exception_path_config(path: str | Path | None = None) -> ExceptionPathConfig:
    if path is None:
        return ExceptionPathConfig()
    payload = _read_payload(path)
    raw = payload.get("exception_path") if isinstance(payload, Mapping) else None
    if raw is None:
        return ExceptionPathConfig()
    if not isinstance(raw, Mapping):
        raise ValueError("exception_path must be a mapping")
    raw_pace = raw.get("pace_guard") or {}
    if not isinstance(raw_pace, Mapping):
        raise ValueError("exception_path.pace_guard must be a mapping")
    pace_guard = PaceGuardConfig(
        enabled=_boolean(raw_pace.get("enabled", False), "exception_path.pace_guard.enabled")
    )
    raw_failures = raw.get("min_failures", 3)
    if isinstance(raw_failures, bool):
        raise ValueError("exception_path.min_failures must be an integer")
    try:
        min_failures = int(raw_failures)
    except (TypeError, ValueError, OverflowError) as exc:
        raise ValueError("exception_path.min_failures must be an integer") from exc
    if min_failures < 1:
        raise ValueError("exception_path.min_failures must be at least 1")
    return ExceptionPathConfig(pace_guard=pace_guard, min_failures=min_failures)


def load_capability_table(path: str | Path | None = None) -> dict[str, ModelCapability]:
    if path is None:
        return default_capability_table()
    payload = _read_payload(path)
    raw_models = payload.get("models") if isinstance(payload, Mapping) else payload
    if isinstance(raw_models, list):
        raw_models = {entry.get("model"): entry for entry in raw_models if isinstance(entry, Mapping)}
    if not isinstance(raw_models, Mapping) or not raw_models:
        raise ValueError("capability table must contain a non-empty models mapping")
    table: dict[str, ModelCapability] = {}
    for model, raw in raw_models.items():
        if not isinstance(model, str) or not model or not isinstance(raw, Mapping):
            raise ValueError("invalid capability table entry")
        if raw.get("enabled") is False:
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
            exception_only=_boolean(raw.get("exception_only", False), f"{model}.exception_only"),
        )
        table[model] = entry
    if not table:
        raise ValueError("capability table must have at least one enabled model")
    return table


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
            "exception_only": entry.exception_only,
        }
        if entry.skills or entry.overall_win_rate is not None:
            payload["skills"] = {domain: entry.skills[domain] for domain in SKILL_DOMAINS if domain in entry.skills}
            if entry.overall_win_rate is not None:
                payload["skills"]["overall_win_rate"] = entry.overall_win_rate
        models[model] = payload
    return {"schema_version": "nuri_live_pool_v1", "models": models}
