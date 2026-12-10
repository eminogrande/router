"""Fail-closed promotion gates for Nuri policy candidates (stdlib only)."""

from __future__ import annotations

import math
from typing import Mapping, Optional


def _finite_number(value: object) -> Optional[float]:
    """Return a finite float, or None for missing and malformed metrics."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    number = float(value)
    return number if math.isfinite(number) else None


def promotion_gate(
    candidate_metrics: Mapping[str, object],
    current_metrics: Mapping[str, object],
    weave_baseline_metrics: Mapping[str, object],
    max_p95_ms: float = 50.0,
) -> bool:
    """Return whether a candidate may replace the current policy.

    Each metrics mapping must contain a finite ``quality_cost_score``; the
    candidate must also contain a finite, non-negative ``p95_ms``. A candidate
    passes only with a strictly higher score than both comparison policies and
    candidate p95 latency strictly below ``max_p95_ms``. Missing, non-numeric,
    negative-latency, NaN, and infinite values fail closed.
    """
    candidate_score = _finite_number(candidate_metrics.get("quality_cost_score"))
    current_score = _finite_number(current_metrics.get("quality_cost_score"))
    baseline_score = _finite_number(weave_baseline_metrics.get("quality_cost_score"))
    candidate_p95 = _finite_number(candidate_metrics.get("p95_ms"))
    latency_limit = _finite_number(max_p95_ms)

    if candidate_p95 is None or candidate_p95 < 0 or latency_limit is None or latency_limit < 0:
        return False
    if candidate_score is None or current_score is None or baseline_score is None:
        return False
    return candidate_score > current_score and candidate_score > baseline_score and candidate_p95 < latency_limit
