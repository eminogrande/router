"""Per-session collapse guard (#615).

The global rolling window cannot see one agent session talking to a single
model for its whole life: with many installations sharing the pool, the
global share of the dominant model stays far below the dampener thresholds
while each session still self-loops. These tests pin the session-scoped
guard that closes that gap without moving a session onto a weaker model.
"""

from __future__ import annotations

import threading
from collections import Counter, OrderedDict, deque

import pytest

from scorer import (
    COLLAPSE_MIN_ROUTES,
    NEAR_TIE_MIN_SAMPLES,
    NEAR_TIE_SPEED_RATIO,
    SESSION_ROUTE_LIMIT,
    SESSION_ROUTE_WINDOW,
    NuriScorer,
    score_candidates,
)
from capability_table import ModelCapability
from stage1 import extract_stage1


def _capability(
    model: str,
    skill: float,
    *,
    speed: float = 0.5,
    samples: int | None = 50,
) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="high",
        capability=skill,
        input_usd=1.0,
        output_usd=1.0,
        difficulty_center=0.5,
        speed_score=speed,
        skills={name: skill for name in ("coding", "reasoning", "tools", "general")},
        overall_win_rate=skill,
        measured_samples=samples,
    )


# `lead` is the measured incumbent: 50 graded cases, fast. `peer` is an
# equal-tier route whose quality sits inside the near-tie band, exactly the
# shape that made the dominant model win the score and the tie-break in the
# audited traffic.
# `weak` is clearly inferior and must never receive a turn for diversity.
def _pool(peer_skill: float = 0.895) -> dict[str, ModelCapability]:
    return {
        "lead": _capability("lead", 0.90),
        "peer": _capability("peer", peer_skill),
        "weak": _capability("weak", 0.60),
    }


def _candidates(table: dict[str, ModelCapability]) -> list[dict[str, str]]:
    return [
        {"roster_id": model, "catalog_id": model, "provider": "openrouter"}
        for model in table
    ]


def _service() -> NuriScorer:
    service = NuriScorer.__new__(NuriScorer)
    service._route_history = deque(maxlen=200)
    service._session_history = OrderedDict()
    service._route_lock = threading.Lock()
    return service


def _drive(
    service: NuriScorer,
    table: dict[str, ModelCapability],
    *,
    turns: int,
    difficulty: float = 0.5,
    session: str = "session-a",
    dilute_global_window: bool = True,
    **overrides,
) -> Counter:
    """Serve `turns` requests of one session and count the served models."""
    features = extract_stage1({"estimated_input_tokens": 100})
    served: Counter = Counter()
    for _ in range(turns):
        routing = service.routing_stats()
        session_routing = service.routing_stats(session_id=session)
        decision = score_candidates(
            difficulty,
            features,
            _candidates(table),
            0.5,
            table=table,
            task_domain="general",
            route_share=routing["route_share"],
            route_count=routing["route_count"],
            session_share=session_routing["route_share"],
            session_route_count=session_routing["route_count"],
            **overrides,
        )
        service.record_route(decision.model, session_id=session)
        if dilute_global_window:
            # Other installations and rescue routes spread the global window,
            # which is why the global share stays near a third in production.
            for other in ("other-a", "other-b"):
                service.record_route(other)
        served[decision.model] += 1
    return served


def test_repeated_session_is_diversified_not_self_looped() -> None:
    table = _pool()
    served = _drive(_service(), table, turns=40)
    # Without the guard the incumbent wins every turn (a 100% self-loop).
    assert served["lead"] < 40, served
    # The turns go to the banded equal-tier peer, never to the weak route.
    assert served["peer"] > 0, served
    assert served["weak"] == 0, served
    # Diversity is gentle: the better incumbent keeps the majority.
    assert served["lead"] > served["peer"], served


def test_a_much_slower_peer_does_not_take_the_turn() -> None:
    # Same measured skill, but a peer measured far slower than the incumbent.
    # On a turn where throughput counts, that gap is outside the band, so the
    # session keeps its incumbent rather than "diversifying" into a slower
    # model just because it is a different one.
    table = {
        "lead": _capability("lead", 0.90, speed=0.9),
        "slow": _capability("slow", 0.90, speed=0.1),
    }
    served = _drive(_service(), table, turns=40, difficulty=0.2)
    assert served == Counter({"lead": 40}), served


def test_session_guard_waits_for_a_meaningful_history() -> None:
    table = _pool()
    served = _drive(_service(), table, turns=COLLAPSE_MIN_ROUTES - 1)
    assert served == Counter({"lead": COLLAPSE_MIN_ROUTES - 1}), served


@pytest.mark.parametrize("peer_skill", [0.80, 0.70, 0.60])
def test_session_guard_never_leaves_the_quality_band(peer_skill: float) -> None:
    table = _pool(peer_skill=peer_skill)
    served = _drive(_service(), table, turns=40)
    # A peer outside the band is not an equal-tier alternative, so the
    # session keeps its best model rather than being "diversified" downward.
    assert served == Counter({"lead": 40}), served


def test_single_model_session_is_unchanged() -> None:
    table = {"only": _capability("only", 0.90)}
    served = _drive(_service(), table, turns=40)
    assert served == Counter({"only": 40}), served


def test_hard_turn_keeps_the_quality_floor() -> None:
    # On a hard turn quality outweighs everything; a peer that is merely
    # cheaper must not take the turn because the session is concentrated.
    table = {
        "lead": _capability("lead", 0.95),
        "peer": _capability("peer", 0.70),
    }
    served = _drive(_service(), table, turns=40, difficulty=1.0)
    assert served == Counter({"lead": 40}), served


def test_forced_model_ignores_the_session_guard() -> None:
    table = _pool()
    served = _drive(_service(), table, turns=40, forced_model="lead")
    assert served == Counter({"lead": 40}), served


def test_preferred_models_ignore_the_session_guard() -> None:
    table = _pool()
    served = _drive(_service(), table, turns=40, preferred_models=["lead"])
    assert served == Counter({"lead": 40}), served


def test_disabled_guard_keeps_the_incumbent() -> None:
    from capability_table import RoutingPrefs

    table = _pool()
    served = _drive(
        _service(), table, turns=40, routing=RoutingPrefs(anti_collapse_enabled=False)
    )
    assert served == Counter({"lead": 40}), served


def test_sessions_without_an_id_keep_the_global_window_behaviour() -> None:
    table = _pool()
    service = _service()
    assert service.routing_stats(session_id="")["route_count"] == 0
    served = _drive(service, table, turns=40, session="")
    assert served == Counter({"lead": 40}), served
    assert service.routing_stats(session_id="")["route_count"] == 0


def test_session_histories_are_bounded() -> None:
    service = _service()
    for index in range(SESSION_ROUTE_LIMIT * 3):
        service.record_route("lead", session_id=f"session-{index}")
    assert len(service._session_history) == SESSION_ROUTE_LIMIT
    # The oldest sessions were evicted, the newest are still tracked.
    assert "session-0" not in service._session_history
    assert f"session-{SESSION_ROUTE_LIMIT * 3 - 1}" in service._session_history
    for index in range(SESSION_ROUTE_WINDOW * 2):
        service.record_route("lead", session_id="one-session")
    history = service._session_history["one-session"]
    assert len(history) == SESSION_ROUTE_WINDOW


def test_session_share_is_reported_and_global_stats_are_unchanged() -> None:
    service = _service()
    for _ in range(6):
        service.record_route("lead", session_id="session-a")
    for _ in range(2):
        service.record_route("peer", session_id="session-a")
    session = service.routing_stats(session_id="session-a")
    assert session["route_count"] == 8
    assert session["route_share"] == {"lead": 0.75, "peer": 0.25}
    # The global window still aggregates every route of every session.
    assert service.routing_stats()["route_share"] == {"lead": 0.75, "peer": 0.25}


def test_recorded_routes_are_the_decided_model() -> None:
    service = _service()
    service.record_route("", session_id="session-a")
    service.record_route("peer", session_id=None)
    assert service.routing_stats(session_id="session-a")["route_count"] == 0
    assert service.routing_stats()["route_share"] == {"peer": 1.0}


def test_incumbent_keeps_its_reported_score_while_the_peer_is_selected() -> None:
    table = _pool()
    features = extract_stage1({"estimated_input_tokens": 100})
    kwargs = dict(
        table=table, task_domain="general", route_share={"lead": 0.33}, route_count=200
    )
    fresh = score_candidates(0.5, features, _candidates(table), 0.5, **kwargs)
    concentrated = score_candidates(
        0.5,
        features,
        _candidates(table),
        0.5,
        session_share={"lead": 1.0},
        session_route_count=20,
        **kwargs,
    )
    assert fresh.model == "lead"
    assert concentrated.model == "peer"
    # A diversity hand-off is a selection, not a demotion: the reported scores
    # Go orders fallbacks by are the same scores an unconcentrated turn sees.
    assert concentrated.candidate_scores == fresh.candidate_scores


# The tie guards of #534 apply to a diversity hand-off too. A peer that is
# the only in-band alternative used to be the whole narrowed pool, and a pool
# of one is never narrowed, so a sluggish or thin-sample peer took diverted
# turns it could never have taken on an unconcentrated turn.
def _incumbent() -> ModelCapability:
    # Solid: 50 graded cases, fast; the peer is always the cheaper route.
    return _capability("lead", 0.90, speed=0.90)


def _sluggish_in_band_peer() -> ModelCapability:
    # Measured p50 more than twice the incumbent's (0.40 < 0.90 * ratio), with
    # just enough extra skill to stay inside the near-tie band on rank.
    assert 0.40 < 0.90 * NEAR_TIE_SPEED_RATIO
    return _capability("peer", 0.92, speed=0.40)


def _thin_in_band_peer() -> ModelCapability:
    # Same skill and speed as the incumbent, but graded on two cases.
    assert 2 < NEAR_TIE_MIN_SAMPLES
    return _capability("peer", 0.90, speed=0.90, samples=2)


def _unconcentrated_winner(table: dict[str, ModelCapability]) -> str:
    features = extract_stage1({"estimated_input_tokens": 100})
    return score_candidates(
        0.5, features, _candidates(table), 0.5, table=table, task_domain="general"
    ).model


def test_a_sluggish_in_band_peer_receives_no_diverted_turns() -> None:
    table = {"lead": _incumbent(), "peer": _sluggish_in_band_peer()}
    # The guard's own premise: on an ordinary turn the peer may not claim the
    # tie from the solid fast incumbent, although it is the cheaper route.
    assert _unconcentrated_winner(table) == "lead"
    served = _drive(_service(), table, turns=40)
    assert served == Counter({"lead": 40}), served


def test_a_thin_in_band_peer_receives_no_diverted_turns() -> None:
    table = {"lead": _incumbent(), "peer": _thin_in_band_peer()}
    assert _unconcentrated_winner(table) == "lead"
    served = _drive(_service(), table, turns=40)
    assert served == Counter({"lead": 40}), served


def test_a_solid_in_band_peer_still_takes_diverted_turns() -> None:
    # The guards only exclude peers that would steal a price-only tie: a peer
    # at the speed ratio with the minimum sample count is solid and still
    # receives turns, so the fix narrows the hand-off without disabling it.
    peer = _capability(
        "peer",
        0.92,
        speed=0.90 * NEAR_TIE_SPEED_RATIO,
        samples=NEAR_TIE_MIN_SAMPLES,
    )
    table = {"lead": _incumbent(), "peer": peer}
    assert _unconcentrated_winner(table) == "lead"
    served = _drive(_service(), table, turns=40)
    assert served["peer"] > 0, served
    assert served["lead"] > served["peer"], served


def test_a_peer_the_guards_set_aside_is_not_diverted_to_when_nothing_is_solid(
) -> None:
    # When the guards would leave nothing solid they step aside for the
    # ordinary tie-break (#534), but that is not a licence to hand a
    # concentrated session to a peer the guards set aside: with an equally
    # thin incumbent the session keeps the ordinary pool and its incumbent.
    table = {
        "lead": _capability("lead", 0.90, speed=0.90, samples=2),
        "peer": _capability("peer", 0.895, speed=0.90, samples=2),
    }
    assert _unconcentrated_winner(table) == "lead"
    served = _drive(_service(), table, turns=40)
    assert served == Counter({"lead": 40}), served
