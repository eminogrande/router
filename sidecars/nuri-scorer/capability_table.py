"""Refreshable capability, domain-skill, and price data for the live pool.

The schema carries only learned or measured fields. ``capability``,
``difficulty_center`` and ``skills`` are fitted by
training/calibrate_live_pool.py; ``overall_win_rate`` comes from the
head-to-head measurement loop; ``latency_ms`` and ``refusal_rate`` come from
observed served turns. A missing measurement stays ``None`` and the scorer
fills it from the pool's measured median, never from a hand-written prior.
Models with ``enabled: false`` are dropped: callability is availability
filtering, not a routing preference.
"""

from __future__ import annotations

import json
import math
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Mapping

import yaml

SKILL_DOMAINS = ("coding", "reasoning", "tools", "general")
REPO_CONFIG_PATH = Path(__file__).resolve().parents[2] / "config" / "nuri-models.yaml"
CONTAINER_CONFIG_PATH = Path("/config/nuri-models.yaml")


@dataclass(frozen=True)
class ModelCapability:
    model: str
    provider: str
    tier: str
    capability: float | None = None
    input_usd: float = 0.0
    output_usd: float = 0.0
    difficulty_center: float | None = None
    skills: Mapping[str, float] = field(default_factory=dict)
    overall_win_rate: float | None = None
    latency_ms: float | None = None
    refusal_rate: float | None = None
    # Abliterated / uncensored models serve refusal turns only. The scorer
    # excludes them from every request that carries no refusal signal.
    refusal_only: bool = False


def default_capability_table() -> dict[str, ModelCapability]:
    """Return the shipped pool from config/nuri-models.yaml.

    The measurement loop rewrites that file, so the scorer's defaults move with
    the measurements instead of a second copy of the numbers in this module.
    """
    for path in (REPO_CONFIG_PATH, CONTAINER_CONFIG_PATH):
        if path.is_file():
            return load_capability_table(path)
    return {}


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


def _optional_finite(raw: Any, name: str, *, maximum: float | None = None) -> float | None:
    if raw is None:
        return None
    return _finite(raw, name, maximum=maximum)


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
    table: dict[str, ModelCapability] = {}
    for model, raw in raw_models.items():
        if not isinstance(model, str) or not model or not isinstance(raw, Mapping):
            raise ValueError("invalid capability table entry")
        if raw.get("enabled") is False:
            continue
        skills, overall = _skills(raw, model)
        entry = ModelCapability(
            model=model,
            provider=str(raw.get("provider") or "openrouter"),
            tier=str(raw.get("tier") or "balanced"),
            capability=_optional_finite(raw.get("capability"), f"{model}.capability", maximum=1.0),
            input_usd=_finite(raw.get("input_usd"), f"{model}.input_usd"),
            output_usd=_finite(raw.get("output_usd"), f"{model}.output_usd"),
            difficulty_center=_optional_finite(raw.get("difficulty_center"), f"{model}.difficulty_center", maximum=1.0),
            skills=skills,
            overall_win_rate=overall,
            latency_ms=_optional_finite(raw.get("latency_ms"), f"{model}.latency_ms"),
            refusal_rate=_optional_finite(raw.get("refusal_rate"), f"{model}.refusal_rate", maximum=1.0),
            refusal_only=_boolean(raw.get("refusal_only", False), f"{model}.refusal_only"),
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
            "latency_ms": entry.latency_ms,
            "refusal_rate": entry.refusal_rate,
            "refusal_only": entry.refusal_only,
        }
        if entry.skills or entry.overall_win_rate is not None:
            payload["skills"] = {domain: entry.skills[domain] for domain in SKILL_DOMAINS if domain in entry.skills}
            if entry.overall_win_rate is not None:
                payload["skills"]["overall_win_rate"] = entry.overall_win_rate
        models[model] = payload
    return {"schema_version": "nuri_live_pool_v1", "models": models}
