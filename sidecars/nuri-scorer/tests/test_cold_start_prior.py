"""Conservative cold-start prior on medium- and high-difficulty turns (#513, #534).

An offered model without a row in the pool table has no measured skills: its
tier-derived default capability is only a guess. Before #513 that guess was
generous enough that a free, fast, unmeasured custom endpoint outscored every
calibrated model on `high`-difficulty turns — outright, through the speed
bonus, or through the near-tie band picking the cheapest candidate. #534
extends the same prior to the `medium` band, where the newcomer's optimistic
tier prior and speed bonus let it sit inside the near-tie band of a measured
model and win medium turns on price alone.

These tests pin the repair and the invariants it must not break:

* on a medium- or high-difficulty turn a calibrated model beats an unmeasured
  newcomer, however cheap or fast the newcomer is;
* `low` turns stay open to exploration: the newcomer still wins an easy turn;
* the newcomer is never dropped and still serves when it is the only route,
  when nothing measured is on offer, or when the measured candidates are
  weaker than its conservative prior (#197/#286: a new model earns its place
  by being tried);
* once the newcomer has a measured row it competes on those measurements
  alone, with no cold-start adjustment.

No model id is special-cased anywhere: the tables below are synthetic and the
live-pool test asserts membership, never a particular winner.
"""

from __future__ import annotations

from pathlib import Path

from dataclasses import replace

import pytest

from capability_table import (
    DEFAULT_ROUTING_PREFS,
    SKILL_DOMAINS,
    ModelCapability,
    load_capability_table,
)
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


@pytest.mark.parametrize("difficulty", [0.34, 0.50, 0.66])
def test_medium_turns_cap_the_newcomer_below_the_measured_model(
    difficulty: float,
) -> None:
    # #534: before the extension the newcomer's tier prior plus its speed
    # bonus kept it inside the near-tie band of the calibrated model, and its
    # free price then won the medium turn.
    table = strong_table()
    decision = score_candidates(
        difficulty,
        FEATURES,
        [*offered(STRONG), unmeasured()],
        table=table,
        task_domain="reasoning",
    )
    assert decision.policy_label == "medium"
    assert decision.model == STRONG
    assert set(decision.candidate_scores) == {STRONG, NEWCOMER}
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]


def test_medium_prior_starts_at_the_policy_band_boundary() -> None:
    # 0.34 is the `medium` band: just below it the newcomer still wins the
    # price tie, at it the conservative prior takes over.
    low = score_candidates(
        0.3399, FEATURES, [*offered(STRONG), unmeasured()], table=strong_table()
    )
    assert low.policy_label == "low"
    assert low.model == NEWCOMER
    medium = score_candidates(
        0.34, FEATURES, [*offered(STRONG), unmeasured()], table=strong_table()
    )
    assert medium.policy_label == "medium"
    assert medium.model == STRONG


def test_medium_media_turn_does_not_bypass_cold_start_prior() -> None:
    # Both candidates can read the image, but the free newcomer's lower
    # adjusted score must still lose to the calibrated model on a medium turn.
    candidates = [
        dict(
            unmeasured(),
            capabilities={"tier": "frontier", "supports_images": True},
        ),
        dict(offered(STRONG)[0], capabilities={"supports_images": True}),
    ]
    decision = score_candidates(
        0.50,
        extract_stage1({"has_images": True, "estimated_input_tokens": 1500}),
        candidates,
        table=strong_table(),
        task_domain="reasoning",
    )
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]
    assert decision.model == STRONG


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


def test_medium_media_turn_keeps_cheapest_media_choice_among_measured() -> None:
    # #534 review: one unmeasured newcomer puts the turn under the cold-start
    # prior, but that must not switch off cheapest-media selection among the
    # measured image-capable candidates. The cheap measured model sits far
    # outside the ranking band, so only the media policy can pick it.
    cheap = "measured/cheap"
    table = dict(strong_table())
    table[cheap] = measured(cheap, skill=0.55, center=0.30, price=0.01, speed=0.5)
    candidates = [
        dict(unmeasured(), capabilities={"tier": "frontier", "supports_images": True}),
        dict(offered(STRONG)[0], capabilities={"supports_images": True}),
        dict(offered(cheap)[0], capabilities={"supports_images": True}),
    ]
    decision = score_candidates(
        0.50,
        extract_stage1({"has_images": True, "estimated_input_tokens": 1500}),
        candidates,
        table=table,
        task_domain="reasoning",
    )
    assert decision.model == cheap
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]
    assert set(decision.candidate_scores) == {NEWCOMER, STRONG, cheap}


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


@pytest.mark.parametrize("difficulty", [0.20, 0.30])
def test_low_turns_stay_open_to_the_newcomer(difficulty: float) -> None:
    # #534 keeps `low` turns explorable: no prior, so the free newcomer still
    # wins the price tie against the calibrated model.
    decision = score_candidates(
        difficulty, FEATURES, [*offered(STRONG), unmeasured()], table=strong_table()
    )
    assert decision.policy_label == "low"
    assert decision.model == NEWCOMER


@pytest.mark.parametrize("difficulty", [0.20, 0.50])
def test_tool_error_escalation_keeps_the_prior(difficulty: float) -> None:
    # Escalations were already high-stakes under #513; an escalating turn must
    # keep capping the newcomer's reported utility. 0.20 isolates the
    # `escalate or` arm (a low band is otherwise open); 0.50 is the medium
    # band, where #534 applies the prior even without the escalation.
    stage1 = extract_stage1(
        {"estimated_input_tokens": 1500, "consecutive_tool_errors": 2}
    )
    assert stage1.consecutive_tool_errors >= 2
    decision = score_candidates(
        difficulty,
        stage1,
        [*offered(STRONG), unmeasured()],
        table=strong_table(),
        task_domain="coding",
        routing=replace(DEFAULT_ROUTING_PREFS, escalation_enabled=True),
    )
    assert decision.model == STRONG
    assert decision.candidate_scores[NEWCOMER] < decision.candidate_scores[STRONG]


def test_medium_turn_with_only_unmeasured_candidates_picks_one() -> None:
    # Zero measured candidates on offer: the prior has nothing to anchor to
    # and every route stays eligible with its unadjusted score.
    other = dict(unmeasured(), roster_id="custom/other", catalog_id="custom/other")
    adjusted = score_candidates(
        0.50, FEATURES, [unmeasured(), other], table=strong_table(), task_domain="coding"
    )
    solo = score_candidates(
        0.50, FEATURES, [unmeasured()], table=strong_table(), task_domain="coding"
    )
    assert adjusted.model in {NEWCOMER, "custom/other"}
    assert adjusted.candidate_scores[NEWCOMER] == pytest.approx(solo.score)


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
