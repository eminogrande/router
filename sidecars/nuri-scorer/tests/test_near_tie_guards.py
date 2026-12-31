"""Measured-latency and sample-depth guards on price-only near-ties (#534).

`score_candidates` breaks a `ranking_quality` near tie (within
`routing.near_tie_band.width`) by lowest estimated cost. Two kinds of
candidate used to steal that tie from a solidly measured fast peer:

* a sluggish model whose tiny `speed_bonus` deficit fits inside the band, so
  its marginally higher quality made it the cheapest "near tie" although its
  measured p50 latency is a multiple of the peer's;
* a thin-sample model whose near-perfect skill comes from a handful of graded
  cases.

Both guards only narrow the set of candidates that may claim a price-only tie.
They never promote a candidate from outside the band, never drop a candidate
from the reported scores, and fall back to the unguarded band whenever the
guard would leave nothing to choose from. No model id is special-cased: the
tables below are synthetic and the live-pool test asserts membership only.
"""

from __future__ import annotations

from dataclasses import replace
from pathlib import Path

import pytest

from capability_table import (
    DEFAULT_ROUTING_PREFS,
    SKILL_DOMAINS,
    ModelCapability,
    load_capability_table,
    table_payload,
)
from scorer import (
    NEAR_TIE_MIN_SAMPLES,
    NEAR_TIE_SPEED_RATIO,
    score_candidates,
)
from stage1 import extract_stage1

FAST = "measured/fast"
SLUGGISH = "measured/sluggish"
THIN = "measured/thin"
# A medium, non-hard turn with every candidate centred on it. Under the
# dataclass defaults a medium turn's quality is 0.55 * skill + 0.45 * fit and
# the speed bonus is (1 - 0.5) * 0.12 * speed_score; a low turn blends
# `speed_bonus_easy_quality` throughput instead.
DIFFICULTY = 0.50
FEATURES = extract_stage1({"estimated_input_tokens": 1000})


def measured(
    model: str,
    *,
    skill: float,
    speed: float,
    price: float,
    samples: int | None = 50,
) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="balanced",
        capability=skill,
        input_usd=price,
        output_usd=price,
        difficulty_center=0.5,
        skills={domain: skill for domain in SKILL_DOMAINS},
        overall_win_rate=0.8,
        speed_score=speed,
        measured_samples=samples,
    )


def offered(*models: str) -> list[dict[str, object]]:
    return [
        {"roster_id": model, "catalog_id": model, "provider": "openrouter"}
        for model in models
    ]


def ranking_quality(skill: float, speed: float, difficulty: float = DIFFICULTY) -> float:
    prefs = DEFAULT_ROUTING_PREFS
    if difficulty < 0.45:
        quality = (
            (1 - prefs.speed_bonus_easy_quality) * skill
            + prefs.speed_bonus_easy_quality * speed
        )
    else:
        # Every candidate in these tables is centred on this difficulty: fit = 1.
        quality = 0.55 * skill + 0.45
    return quality + (1 - difficulty) * prefs.speed_bonus_weight * speed


def inside_band(first: float, second: float) -> bool:
    return abs(first - second) < DEFAULT_ROUTING_PREFS.near_tie_width


def fast_peer() -> ModelCapability:
    # A solidly measured fast peer: many graded cases, top speed, mid price.
    return measured(FAST, skill=0.90, speed=0.95, price=5.0)


def sluggish_peer() -> ModelCapability:
    # 0.40 / 0.95 relative speed is a measured p50 of ~2.4x the fast peer's,
    # yet it sits inside the 0.02 band of that peer and is far cheaper.
    assert 0.40 < 0.95 * NEAR_TIE_SPEED_RATIO
    assert inside_band(ranking_quality(0.93, 0.40), ranking_quality(0.90, 0.95))
    return measured(SLUGGISH, skill=0.93, speed=0.40, price=0.5)


def thin_peer() -> ModelCapability:
    # Near-perfect skill from three graded cases: inside the band, cheaper.
    assert NEAR_TIE_MIN_SAMPLES > 3
    assert inside_band(ranking_quality(0.91, 0.95), ranking_quality(0.90, 0.95))
    return measured(THIN, skill=0.91, speed=0.95, price=0.5, samples=3)


def decide(table: dict[str, ModelCapability], *models: str):
    return score_candidates(
        DIFFICULTY, FEATURES, offered(*models), table=table, task_domain="coding"
    )


def test_a_sluggish_candidate_cannot_steal_a_price_near_tie() -> None:
    table = {FAST: fast_peer(), SLUGGISH: sluggish_peer()}
    decision = decide(table, SLUGGISH, FAST)
    assert decision.model == FAST
    # Ranked, not dropped: the sluggish peer keeps its own score.
    assert set(decision.candidate_scores) == {FAST, SLUGGISH}


def test_a_thin_sample_candidate_cannot_steal_a_price_near_tie() -> None:
    table = {FAST: fast_peer(), THIN: thin_peer()}
    decision = decide(table, THIN, FAST)
    assert decision.model == FAST
    assert set(decision.candidate_scores) == {FAST, THIN}


def test_a_solid_cheap_peer_still_claims_the_tie() -> None:
    # The guard changes nothing for a well-measured peer inside the speed
    # ratio: cheapest still wins, exactly the historical rule.
    solid = measured(THIN, skill=0.91, speed=0.80, price=0.5, samples=NEAR_TIE_MIN_SAMPLES)
    assert 0.80 >= 0.95 * NEAR_TIE_SPEED_RATIO
    assert inside_band(ranking_quality(0.91, 0.80), ranking_quality(0.90, 0.95))
    table = {FAST: fast_peer(), THIN: solid}
    assert decide(table, THIN, FAST).model == THIN


def test_the_sample_guard_starts_above_the_minimum() -> None:
    # Exactly `NEAR_TIE_MIN_SAMPLES` graded cases is solid, one less is thin.
    for samples, expected in ((NEAR_TIE_MIN_SAMPLES, THIN), (NEAR_TIE_MIN_SAMPLES - 1, FAST)):
        peer = measured(THIN, skill=0.91, speed=0.95, price=0.5, samples=samples)
        table = {FAST: fast_peer(), THIN: peer}
        assert decide(table, THIN, FAST).model == expected, samples


def test_a_candidate_without_sample_metadata_still_claims_the_tie() -> None:
    # No sample count in the table is "unknown", never "thin".
    unknown = replace(thin_peer(), measured_samples=None)
    table = {FAST: fast_peer(), THIN: unknown}
    assert decide(table, THIN, FAST).model == THIN


def test_a_peer_at_the_speed_ratio_still_claims_the_tie() -> None:
    # Exactly at the ratio is not sluggish; only strictly below is.
    at_ratio = replace(sluggish_peer(), speed_score=0.95 * NEAR_TIE_SPEED_RATIO)
    below = replace(sluggish_peer(), speed_score=0.95 * NEAR_TIE_SPEED_RATIO - 1e-6)
    table = {FAST: fast_peer(), SLUGGISH: at_ratio}
    assert decide(table, SLUGGISH, FAST).model == SLUGGISH
    table = {FAST: fast_peer(), SLUGGISH: below}
    assert decide(table, SLUGGISH, FAST).model == FAST


def test_guards_fall_back_to_the_unguarded_band_instead_of_nothing() -> None:
    # Each guard excludes one member: the fast peer is thin-sample and the
    # solid peer is sluggish. An empty guarded band must not raise or drop
    # anyone; the tie is decided as without the guards, cheapest first.
    table = {
        FAST: replace(fast_peer(), measured_samples=2),
        SLUGGISH: sluggish_peer(),
    }
    decision = decide(table, SLUGGISH, FAST)
    assert decision.model == SLUGGISH
    assert set(decision.candidate_scores) == {FAST, SLUGGISH}


def test_an_all_thin_band_still_picks_the_cheapest() -> None:
    table = {
        FAST: replace(fast_peer(), measured_samples=1),
        THIN: thin_peer(),
    }
    decision = decide(table, FAST, THIN)
    assert decision.model == THIN
    assert set(decision.candidate_scores) == {FAST, THIN}


def test_a_band_of_one_is_never_narrowed() -> None:
    # The fast peer is outside the band, so the sluggish winner is the band's
    # own fastest member and nothing is left to compare against.
    weak_fast = measured(FAST, skill=0.80, speed=0.95, price=5.0)
    assert not inside_band(ranking_quality(0.93, 0.40), ranking_quality(0.80, 0.95))
    table = {FAST: weak_fast, SLUGGISH: sluggish_peer()}
    assert decide(table, FAST, SLUGGISH).model == SLUGGISH


def test_the_latency_guard_never_demotes_the_band_top() -> None:
    # A sluggish candidate that leads the band on quality is not stealing a
    # tie: it stays eligible to win it, however cheap it is.
    leader = measured(SLUGGISH, skill=0.97, speed=0.40, price=0.5)
    assert ranking_quality(0.97, 0.40) > ranking_quality(0.90, 0.95)
    assert inside_band(ranking_quality(0.97, 0.40), ranking_quality(0.90, 0.95))
    table = {FAST: fast_peer(), SLUGGISH: leader}
    assert decide(table, SLUGGISH, FAST).model == SLUGGISH


def test_the_latency_guard_leaves_hard_turns_alone() -> None:
    # Hard turns carry no speed bonus: the scorer does not price throughput
    # there, so the latency guard stays out of the way as well. On a medium
    # turn the same two profiles are separated by the guard.
    fast = measured(FAST, skill=0.95, speed=0.95, price=5.0)
    slow = measured(SLUGGISH, skill=0.90, speed=0.40, price=0.5)
    table = {FAST: fast, SLUGGISH: slow}
    hard = score_candidates(
        0.80, FEATURES, offered(SLUGGISH, FAST), table=table, task_domain="coding"
    )
    assert hard.policy_label == "high"
    assert hard.model == SLUGGISH
    assert decide(table, SLUGGISH, FAST).model == FAST


def test_the_latency_guard_follows_the_speed_bonus_setting() -> None:
    # With throughput pricing switched off the scorer adds no speed bonus, so
    # the latency guard must stay out of the way too: the cheaper, slower peer
    # inside the band claims the tie. The sample guard is about the reliability
    # of the quality estimate, so it still applies with the bonus disabled.
    fast = measured(FAST, skill=0.93, speed=0.95, price=5.0)
    slow = measured(SLUGGISH, skill=0.90, speed=0.40, price=0.5)
    prefs = replace(DEFAULT_ROUTING_PREFS, speed_bonus_enabled=False)

    def quality(skill: float) -> float:
        return 0.55 * skill + 0.45  # fit = 1: every profile is centred here

    assert inside_band(quality(0.93), quality(0.90))
    assert quality(0.93) > quality(0.90)
    assert 0.40 < 0.95 * NEAR_TIE_SPEED_RATIO
    table = {FAST: fast, SLUGGISH: slow}
    open_tie = score_candidates(
        DIFFICULTY,
        FEATURES,
        offered(SLUGGISH, FAST),
        table=table,
        task_domain="coding",
        routing=prefs,
    )
    assert open_tie.model == SLUGGISH
    assert set(open_tie.candidate_scores) == {FAST, SLUGGISH}
    # A thin sample still cannot steal the tie with throughput pricing off.
    thin = replace(slow, measured_samples=NEAR_TIE_MIN_SAMPLES - 1)
    guarded = score_candidates(
        DIFFICULTY,
        FEATURES,
        offered(SLUGGISH, FAST),
        table={FAST: fast, SLUGGISH: thin},
        task_domain="coding",
        routing=prefs,
    )
    assert guarded.model == FAST
    assert set(guarded.candidate_scores) == {FAST, SLUGGISH}


def test_an_unmeasured_newcomer_ranks_on_its_default_speed_and_no_samples() -> None:
    # An unmeasured route carries the default speed score and no sample count,
    # neither of which is a measurement. On a low turn (no cold-start prior)
    # it still wins a price tie against a measured peer in its band.
    newcomer = {
        "roster_id": "custom/new",
        "catalog_id": "custom/new",
        "provider": "custom",
        "capabilities": {"tier": "frontier"},
        "effective_input_usd_per_1m": 0.0,
        "effective_output_usd_per_1m": 0.0,
    }
    peer = measured(FAST, skill=0.45, speed=0.70, price=5.0)
    newcomer_rank = ranking_quality(0.85, 0.5, difficulty=0.30)
    assert inside_band(newcomer_rank, ranking_quality(0.45, 0.70, difficulty=0.30))
    decision = score_candidates(
        0.30, FEATURES, [*offered(FAST), newcomer], table={FAST: peer}, task_domain="coding"
    )
    assert decision.model == "custom/new"


def test_sample_count_is_optional_in_the_pool_file(tmp_path: Path) -> None:
    path = tmp_path / "pool.yaml"
    path.write_text(
        """
schema_version: nuri_live_pool_v1
models:
  vendor/with-count:
    provider: openrouter
    tier: balanced
    capability: 0.8
    difficulty_center: 0.5
    speed_score: 0.9
    input_usd: 1.0
    output_usd: 2.0
    measured_samples: 7
    skills:
      coding: 0.8
  vendor/without-count:
    provider: openrouter
    tier: balanced
    capability: 0.8
    difficulty_center: 0.5
    speed_score: 0.9
    input_usd: 1.0
    output_usd: 2.0
""",
        encoding="utf-8",
    )
    table = load_capability_table(path)
    assert table["vendor/with-count"].measured_samples == 7
    assert table["vendor/without-count"].measured_samples is None
    payload = table_payload(table)["models"]
    assert payload["vendor/with-count"]["measured_samples"] == 7
    assert "measured_samples" not in payload["vendor/without-count"]


@pytest.mark.parametrize("value", ["'3'", "2.5", "0", "-1", "true", "many"])
def test_sample_count_must_be_a_count_not_a_guess(tmp_path: Path, value: str) -> None:
    path = tmp_path / "pool.yaml"
    path.write_text(
        """
schema_version: nuri_live_pool_v1
models:
  vendor/bad:
    provider: openrouter
    tier: balanced
    capability: 0.8
    difficulty_center: 0.5
    speed_score: 0.9
    input_usd: 1.0
    output_usd: 2.0
    measured_samples: %s
"""
        % value,
        encoding="utf-8",
    )
    with pytest.raises(ValueError, match="measured_samples"):
        load_capability_table(path)


def test_live_pool_decisions_stay_inside_the_offered_pool() -> None:
    """The incident shape: the whole live pool on medium turns."""
    pool = load_capability_table(
        Path(__file__).resolve().parents[3] / "config" / "nuri-models.yaml"
    )
    candidates = [
        {"roster_id": model, "catalog_id": model, "provider": entry.provider}
        for model, entry in pool.items()
        if not entry.refusal_only
    ]
    offered_ids = {str(candidate["catalog_id"]) for candidate in candidates}
    for domain in ("coding", "reasoning", "tools", "general"):
        for difficulty in (0.34, 0.50, 0.66):
            decision = score_candidates(
                difficulty, FEATURES, candidates, table=pool, task_domain=domain
            )
            assert decision.model in pool
            assert set(decision.candidate_scores) >= offered_ids
