from __future__ import annotations

import re
from pathlib import Path

SIDECAR_ROOT = Path(__file__).resolve().parents[1]

# Hand-tuned values deleted from the scorer: speed bonus, near-tie band,
# anti-collapse penalty and pivot, difficulty/tier cutoffs, quality edges,
# cost-log normalisation and the fixed output-token estimate.
REMOVED_LITERALS = {
    0.12,
    0.02,
    0.65,
    0.08,
    0.45,
    0.70,
    0.35,
    0.30,
    0.55,
    0.34,
    0.67,
    0.60,
    0.85,
    0.76,
    0.62,
    0.20,
    0.05,
    1000.0,
}

REMOVED_NAMES = (
    "deterministic_rule",
    "speed_bonus",
    "speed_score",
    "collapse_penalty",
    "near_ties",
    "hard_turn",
    "over_cap",
    "COLLAPSE_SHARE_CAP",
    "COLLAPSE_CAP_MIN_POOL",
    "COLLAPSE_FAIR_SLOPE",
    "REFUSAL_ONLY_QUALITY_EDGE",
    "REASON_STAGE1",
)


def _float_literals(source: str) -> set[float]:
    return {
        float(match)
        for match in re.findall(r"(?<![\w.])\d+\.\d+(?![\w.])", source)
    }


def test_scorer_source_has_no_removed_hand_tuned_literals() -> None:
    source = (SIDECAR_ROOT / "scorer.py").read_text(encoding="utf-8")
    assert REMOVED_LITERALS.isdisjoint(_float_literals(source))


def test_scorer_source_has_no_removed_mechanism_names() -> None:
    source = (SIDECAR_ROOT / "scorer.py").read_text(encoding="utf-8")
    for name in REMOVED_NAMES:
        assert name not in source


def test_capability_table_has_no_in_code_model_priors() -> None:
    source = (SIDECAR_ROOT / "capability_table.py").read_text(encoding="utf-8")
    assert "_DEFAULTS" not in source
    assert "speed_score" not in source