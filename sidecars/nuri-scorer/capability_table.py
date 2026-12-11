"""Refreshable capability and price data for the live open-model pool."""

from __future__ import annotations

import json
import math
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Mapping

import yaml

DEFAULT_MODEL = "minimax/minimax-m4"


@dataclass(frozen=True)
class ModelCapability:
    model: str
    provider: str
    tier: str
    capability: float
    input_usd: float
    output_usd: float
    difficulty_center: float


_DEFAULTS = (
    ModelCapability("minimax/minimax-m4", "openrouter", "fast/balanced", 0.62, 0.80, 3.10, 0.20),
    ModelCapability("z-ai/glm-5.4", "openrouter", "balanced/coding", 0.78, 1.00, 3.20, 0.55),
    ModelCapability("moonshotai/kimi-k3.1", "openrouter", "frontier/hard", 0.92, 2.00, 10.00, 0.85),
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
        center_default = next((entry.difficulty_center for entry in _DEFAULTS if entry.model == model), 0.55)
        entry = ModelCapability(
            model=model,
            provider=str(raw.get("provider") or "openrouter"),
            tier=str(raw.get("tier") or "balanced"),
            capability=_finite(raw.get("capability"), f"{model}.capability", maximum=1.0),
            input_usd=_finite(raw.get("input_usd"), f"{model}.input_usd"),
            output_usd=_finite(raw.get("output_usd"), f"{model}.output_usd"),
            difficulty_center=_finite(raw.get("difficulty_center", center_default), f"{model}.difficulty_center", maximum=1.0),
        )
        table[model] = entry
    if not table:
        raise ValueError("capability table must have at least one enabled model")
    return table


def table_payload(table: Mapping[str, ModelCapability]) -> dict[str, Any]:
    return {
        "schema_version": "nuri_live_pool_v1",
        "models": {
            model: {
                "provider": entry.provider,
                "tier": entry.tier,
                "capability": entry.capability,
                "input_usd": entry.input_usd,
                "output_usd": entry.output_usd,
                "difficulty_center": entry.difficulty_center,
            }
            for model, entry in sorted(table.items())
        },
    }
