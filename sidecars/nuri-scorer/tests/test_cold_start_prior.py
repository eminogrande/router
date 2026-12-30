"""Conservative cold-start prior on high-difficulty turns (#513).

An offered model without a row in the pool table has no measured skills: its
tier-derived default capability is only a guess. Before #513 that guess was
generous enough that a free, fast, unmeasured custom endpoint outscored every
calibrated model on `high`-difficulty turns — outright, through the speed
bonus, or through the near-tie band picking the cheapest candidate.

These tests pin the repair and the invariants it must not break:

* on a high-difficulty turn a calibrated model beats an unmeasured newcomer,
  however cheap or fast the newcomer is;
* the newcomer is never dropped and still serves when it is the only route,
  on an easier turn, or when the measured candidates are weaker than its
  conservative prior (#197/#286: a new model earns its place by being tried);
* once the newcomer has a measured row it competes on those measurements
  alone, with no cold-start adjustment.

No model id is special-cased anywhere: the tables below are synthetic and the
live-pool test asserts membership, never a particular winner.
"""

from __future__ import annotations

from pathlib import Path

import pytest

from capability_table import SKILL_DOMAINS, ModelCapability, load_capability_table
from scorer import score_candidates
from stage1 import extract_stage1

STRONG = "measured/strong"
NEWCOMER = "custom/unmeasured-endpoint"
FEATURES = extract_stage1({"estimated_input_tokens": 1500})


def measured(
    model: str,
    *,
    skill: float,
    center: float,
    price: float = 1.0,
    speed: float = 0.5,
) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="frontier/hard",
        capability=skill,
        input_usd=price,
        output_usd=price,
        difficulty_center=center,
        skills={domain: skill for domain in SKILL_DOMAINS},
        overall_win_rate=0.5,
        speed_score=speed,
    )


def offered(*models: str) -> list[dict[str, object]]:
    return [
        {"roster_id": model, "catalog_id": model, "provider": "openrouter"}
        for model in models
    ]


def unmeasured(tier: str = "frontier") -> dict[str, object]:
    """A free custom endpoint with no row in the pool table."""
    return {
        "roster_id": NEWCOMER,
        "catalog_id": NEWCOMER,
        "provider": "custom",
        "capabilities": {"tier": tier},
        "effective_input_usd_per_1m": 0.0,
        "effective_output_usd_per_1m": 0.0,
    }


def strong_table() -> dict[str, ModelCapability]:
    # A calibrated model whose high-difficulty quality is only 0.0035 above the
    # frontier cold-start default: the newcomer used to sit inside the near-tie
    # band and win the turn on price alone.
    return {STRONG: measured(STRONG, skill=0.86, center=0.85, price=2.0, speed=0.45)}


@pytest.mark.parametrize("difficulty", [0.67, 0.80, 0.95])
def test_calibrated_model_beats_unmeasured_newcomer_on_hard_turns(
    difficulty: float,
) -> None:
    table = strong_table()
    decision = score_candidates(
        difficulty,
        FEATURES,
        [*offered(STRONG), unmeasured()],
        table=table,
        task_domain="reasoning",
    )
    assert decision.model == STRONG
    assert decision.provider == "openrouter"
    # The newcomer stays scored: it is ranked conservatively, never hidden.
    assert set(decision.candidate_scores) == {STRONG, NEWCOMER}
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]


def test_hard_media_turn_does_not_bypass_cold_start_prior() -> None:
    # Both candidates can read the image, but the free newcomer's lower
    # adjusted score must still lose to the calibrated model on a hard turn.
    candidates = [
        dict(
            unmeasured(),
            capabilities={"tier": "frontier", "supports_images": True},
        ),
        dict(offered(STRONG)[0], capabilities={"supports_images": True}),
    ]
    decision = score_candidates(
        0.95,
        extract_stage1({"has_images": True, "estimated_input_tokens": 1500}),
        candidates,
        table=strong_table(),
        task_domain="reasoning",
    )
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]
    assert decision.model == STRONG


def test_newcomer_speed_and_price_cannot_flip_a_hard_turn() -> None:
    # A near-tie plus a free endpoint must not decide a high-difficulty turn,
    # and a newcomer cannot buy the win with the medium-band speed bonus.
    table = strong_table()
    for difficulty in (0.67, 0.70):
        decision = score_candidates(
            difficulty,
            FEATURES,
            [unmeasured(), *offered(STRONG)],
            table=table,
            task_domain="coding",
        )
        assert decision.model == STRONG
        assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]


@pytest.mark.parametrize("difficulty", [0.20, 0.50, 0.95])
def test_sole_unmeasured_candidate_still_serves(difficulty: float) -> None:
    # Never-stop invariant: the conservative prior bends a ranking, it never
    # empties the candidate set.
    decision = score_candidates(
        difficulty, FEATURES, [unmeasured()], table=strong_table(), task_domain="coding"
    )
    assert decision.model == NEWCOMER
    assert decision.selected_roster_id == NEWCOMER
    assert decision.provider == "custom"
    assert set(decision.candidate_scores) == {NEWCOMER}


def test_only_unmeasured_candidates_still_pick_one_on_a_hard_turn() -> None:
    other = dict(unmeasured(), roster_id="custom/other", catalog_id="custom/other")
    decision = score_candidates(
        0.95,
        FEATURES,
        [unmeasured(), other],
        table=strong_table(),
        task_domain="coding",
    )
    assert decision.model in {NEWCOMER, "custom/other"}


@pytest.mark.parametrize("difficulty", [0.20, 0.50])
def test_easier_turns_still_let_the_newcomer_win(difficulty: float) -> None:
    decision = score_candidates(
        difficulty, FEATURES, [*offered(STRONG), unmeasured()], table=strong_table()
    )
    assert decision.model == NEWCOMER


def test_newcomer_still_beats_measured_models_weaker_than_its_prior() -> None:
    # #197: a newcomer earns its place by being tried. The prior is a floor,
    # not an exclusion, so weak measured models do not block it either.
    table = {"measured/weak": measured("measured/weak", skill=0.10, center=0.50)}
    decision = score_candidates(
        0.95,
        FEATURES,
        [*offered("measured/weak"), unmeasured()],
        table=table,
        task_domain="reasoning",
    )
    assert decision.model == NEWCOMER


def test_measured_newcomer_competes_on_its_measured_skills_only() -> None:
    table = strong_table()
    promoted = measured(NEWCOMER, skill=0.99, center=0.90, price=5.0)
    table[NEWCOMER] = promoted
    candidates = [
        *offered(STRONG),
        {
            "roster_id": NEWCOMER,
            "catalog_id": NEWCOMER,
            "provider": "custom",
            "capabilities": {"tier": "frontier"},
            "effective_input_usd_per_1m": 0.0,
            "effective_output_usd_per_1m": 0.0,
        },
    ]
    decision = score_candidates(
        0.90, FEATURES, candidates, table=table, task_domain="coding"
    )
    assert decision.model == NEWCOMER
    # With a measured row, adding calibrated rivals no longer changes its score.
    solo = score_candidates(
        0.90, FEATURES, candidates[1:], table=table, task_domain="coding"
    )
    assert decision.candidate_scores[NEWCOMER] == pytest.approx(solo.score)


def test_measured_weak_newcomer_loses_even_when_free() -> None:
    table = strong_table()
    table[NEWCOMER] = measured(NEWCOMER, skill=0.30, center=0.30, price=0.0)
    decision = score_candidates(
        0.90,
        FEATURES,
        [*offered(STRONG), unmeasured()],
        table=table,
        task_domain="coding",
    )
    assert decision.model == STRONG


@pytest.mark.parametrize("difficulty", [0.68, 0.85])
def test_live_pool_keeps_hard_turns_on_calibrated_models(difficulty: float) -> None:
    """The incident shape: a free unmeasured endpoint beside the whole pool."""
    pool = load_capability_table(
        Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    )
    candidates = [
        {"roster_id": model, "catalog_id": model, "provider": entry.provider}
        for model, entry in pool.items()
    ]
    decision = score_candidates(
        difficulty,
        FEATURES,
        [*candidates, unmeasured()],
        table=pool,
        task_domain="reasoning",
    )
    assert decision.model in pool
    assert NEWCOMER in decision.candidate_scores
    assert decision.candidate_scores[NEWCOMER] < max(
        score for model, score in decision.candidate_scores.items() if model in pool
    )
