"""Part 1 difficulty inference and Part 2 live-pool utility mapping."""

from __future__ import annotations

import asyncio
import concurrent.futures
import functools
import json
import math
import os
import re
import threading
import time
from collections import Counter, OrderedDict, deque
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Container, FrozenSet, Mapping, Sequence

import httpx
import numpy as np

from artifacts import LoadedArtifact
from capability_table import (
    DEFAULT_MODEL,
    DEFAULT_ROUTING_PREFS,
    CapabilityTable,
    ModelCapability,
    RoutingPrefs,
    default_capability_table,
)
from stage1 import (
    EMBEDDING_DIM,
    FEATURE_NAMES,
    Stage1Features,
    deterministic_rule,
    extract_stage1,
)

REASON_STAGE1 = "nuri_stage1_rule"
REASON_STAGE2 = "nuri_stage2_xgb"
REASON_FALLBACK = "nuri_fallback_minimax"

# Anti-collapse dampener. The soft penalty below only bends scores, so a model
# whose utility leads by more than the penalty keeps winning and the pool
# collapses onto it. Past `anti_collapse.max_share` a model yields to a healthy
# peer outright, but only when the pool is wide enough that yielding cannot
# empty it. All of it is switched by `routing.anti_collapse.enabled`.
COLLAPSE_CAP_MIN_POOL = 3
COLLAPSE_MIN_ROUTES = 10
COLLAPSE_SOFT_SLOPE = 0.08
COLLAPSE_SOFT_SHARE = 0.65
# Per-session collapse guard (#615). The window above is global and unkeyed:
# when many installations share the pool, the dominant model's global share
# stays near a third, far below both thresholds, while each session still
# talks to that one model for its whole life. Go already sends the client
# session id, so a bounded per-session window sees what the global one
# cannot. A session whose recent routes sit above `SESSION_COLLAPSE_SHARE` on
# one model hands a turn to an equal-tier peer: one whose difficulty-fit
# quality is within the operator's near-tie band of the incumbent's. The
# guard only widens the choice among peers the near-tie band already trusts
# to decide on price; it never reaches a weaker model, never changes a
# reported score (Go orders fallbacks by them) and yields to a forced or
# preferred model. Memory is bounded: at most `SESSION_ROUTE_LIMIT` sessions
# of `SESSION_ROUTE_WINDOW` routes each. It shares the anti-collapse switch.
SESSION_ROUTE_WINDOW = 20
SESSION_ROUTE_LIMIT = 4096
SESSION_COLLAPSE_SHARE = 0.75
# Wide pools also starve: a model can sit far above its fair share without ever
# reaching the cap, and its peers then get no traffic at all. The configured
# `anti_collapse.penalty` charges for the excess over an even split so the next
# healthy peer can win the turn.

# Abliterated / uncensored models are gated: they never compete unless the
# request carries a refusal signal. On a refusal turn they get a small edge
# proportional to their own measured quality, so the preference stays data-driven.
REFUSAL_ONLY_QUALITY_EDGE = 0.05
REFUSAL_MIN_CONFIDENCE_DEFAULT = 0.80

# Conservative cold-start prior (#513, extended to the `medium` band by #534).
# A candidate without a row in the pool table has no measured skills, so its
# tier-derived default capability is only a guess. On a medium- or
# high-difficulty turn (or a tool-error escalation) that guess must not beat a
# measured model: the newcomer keeps a conservative prior and ranks below the
# best measured candidate, outside the near-tie band and without the speed
# bonus, so neither price nor throughput can hand it such a turn before it is
# measured. `low` turns stay open to exploration. The prior is a floor, not an
# exclusion: the newcomer still beats measured models weaker than it, still
# wins easier turns, and with no measured candidate on offer nothing changes
# at all (#197/#286). A measured row ends the adjustment.
COLD_START_PRIOR = 0.50
COLD_START_GAP = 0.05

# Price-only near-tie guards (#534). The near-tie band saves cost among
# candidates whose ranking scores differ by less than `near_tie_width`, but a
# tie that small must not be claimed on price alone by a candidate whose
# measured p50 latency is a multiple of the band's fastest peer's, or whose
# skill rests on a handful of graded answers. `speed_score` is the pool's
# fastest p50 over the model's own p50 (scripts/nuri_model_lifecycle.py), so
# a ratio of 0.5 excludes a candidate measured at more than twice the fastest
# peer's p50. Across the `medium` band that deficit is worth roughly a
# band width of speed bonus (0.5 * 0.12 * (1 - 0.67) = 0.0198 at the top of
# the band, 0.0204 at difficulty 0.66, against a 0.02 band), so such a
# candidate only sits in the band on a quality edge smaller than the band: the
# latency gap is real, the quality edge is not. An unmeasured route carries the
# default speed score of 0.5, which the ratio can never exclude. The sample
# guard applies only when the pool file states a count; unknown is never thin.
NEAR_TIE_SPEED_RATIO = 0.5
NEAR_TIE_MIN_SAMPLES = 5

# Output length used to price a turn whose expected length Go cannot supply.
# The scorer must not price an unknown reply as free, so it keeps a fixed
# guess. Go sends the real length in `routing_knobs.expected_output_tokens`.
DEFAULT_ESTIMATED_OUTPUT_TOKENS = 512

# A CapReasoning candidate spends output tokens on hidden reasoning before it
# emits a visible answer; the provider bills those tokens at the output rate.
# Every reasoning candidate is priced with this reserve. When the caller's own
# max_tokens ceiling cannot hold the reserve plus the expected answer, the
# route yields selection to compatible ones: an exhausted reasoning budget
# ends as a length finish with no visible content. Only Go's candidate
# capability flag marks reasoning; no model id is named here.
REASONING_RESERVE_TOKENS = 1024

# Capability variants are distinct models after #352: a ``:vision`` sibling of a
# measured ``:text`` base is a separate candidate with its own price and its own
# (still unmeasured) profile. The shared identity contract lives in
# ``config/nuri-lifecycle.json`` next to ``nuri-models.yaml`` (#351, PR #374);
# the scorer container mounts ``./config`` at ``/config`` the same way it reads
# ``NURI_CAPABILITY_TABLE``. Tier suffixes such as ``:free`` are NOT variants:
# those still fold into the base, exactly as before.
#
# The release image ships no ``/config`` mount, so the contract is projected
# into ``capability_variants.json`` next to this module by
# ``scripts/generate_scorer_contract.py`` and checked for drift in PR CI. The
# mounted policy file wins when it is present and valid; the generated
# resource is the fallback. There is no second hand-written token list.
_LIFECYCLE_ENV = "NURI_LIFECYCLE_POLICY"
_LIFECYCLE_DEFAULT = "/config/nuri-lifecycle.json"
_LIFECYCLE_SCHEMA = "nuri-lifecycle-policy-v1"
_CONTRACT_SCHEMA = "nuri-scorer-capability-variants-v1"
_CONTRACT_RESOURCE = Path(__file__).resolve().parent / "capability_variants.json"
_ACCOUNTS_RE = re.compile(r"^accounts/[^/]+/models/")


def _compact(token: str) -> str:
    """The lifecycle normalisation of a capability token (#352).

    Same rule as the lifecycle actor's ``compact``: lowercase, separators
    removed. ``multi-modal`` and ``multimodal`` are therefore one variant.
    """
    return re.sub(r"[^a-z0-9]", "", token.lower())


def _policy_tokens(document: Any, schema: str) -> FrozenSet[str] | None:
    """The capability-variant tokens of a contract document, or None.

    None means "this document cannot be trusted": a missing or wrong schema, a
    variant list that is not a non-empty list of non-empty names. A malformed
    policy is refused as a whole, because a partially usable list would shrink
    the variant set and silently let a variant inherit its base profile again.
    """
    if not isinstance(document, dict) or document.get("schema_version") != schema:
        return None
    variants = document.get("capability_variants")
    if not isinstance(variants, list) or not variants:
        return None
    tokens = set()
    for token in variants:
        if not isinstance(token, str) or not token.strip():
            return None
        compacted = _compact(token)
        if not compacted:
            return None
        tokens.add(compacted)
    return frozenset(tokens)


@functools.lru_cache(maxsize=8)
def _mounted_variants(path: str, stamp: int) -> FrozenSet[str] | None:
    """Capability-variant tokens of the mounted policy file, or None."""
    try:
        document = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    return _policy_tokens(document, _LIFECYCLE_SCHEMA)


@functools.lru_cache(maxsize=1)
def _bundled_variants() -> FrozenSet[str]:
    """Capability-variant tokens of the generated contract shipped with the image.

    The resource is generated from ``config/nuri-lifecycle.json`` and checked
    for drift in CI, so a broken resource is a build failure, not a runtime
    surprise: it raises instead of silently folding variants into their base.
    """
    try:
        document = json.loads(_CONTRACT_RESOURCE.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise RuntimeError("scorer capability contract is unreadable: %s" % _CONTRACT_RESOURCE) from error
    tokens = _policy_tokens(document, _CONTRACT_SCHEMA)
    if tokens is None:
        raise RuntimeError("scorer capability contract is invalid: %s" % _CONTRACT_RESOURCE)
    return tokens


def _variants() -> FrozenSet[str]:
    """The capability-variant tokens this scorer resolves identities with."""
    path = os.environ.get(_LIFECYCLE_ENV, _LIFECYCLE_DEFAULT)
    try:
        stamp = os.stat(path).st_mtime_ns
    except OSError:
        stamp = -1
    tokens = _mounted_variants(path, stamp) if stamp >= 0 else None
    return tokens if tokens is not None else _bundled_variants()


def refusal_min_confidence() -> float:
    try:
        configured = float(
            os.environ.get(
                "NURI_REFUSAL_MIN_CONFIDENCE", str(REFUSAL_MIN_CONFIDENCE_DEFAULT)
            )
        )
    except (TypeError, ValueError, OverflowError):
        configured = REFUSAL_MIN_CONFIDENCE_DEFAULT
    if not math.isfinite(configured):
        configured = REFUSAL_MIN_CONFIDENCE_DEFAULT
    return min(1.0, max(0.0, configured))


def refusal_signal(request: Mapping[str, Any]) -> bool:
    """True when this turn carries a usable refusal signal. Fails closed."""
    if request.get("previous_refusal") is True:
        return True
    payload = request.get("refusal")
    if not isinstance(payload, Mapping) or payload.get("detected") is not True:
        return False
    try:
        confidence = float(payload.get("confidence"))
    except (TypeError, ValueError, OverflowError):
        return False
    if not math.isfinite(confidence):
        return False
    return confidence >= refusal_min_confidence()

EFFORT_LOW = "low"
EFFORT_MEDIUM = "medium"
EFFORT_HIGH = "high"


@dataclass(frozen=True)
class ScoreDecision:
    model: str
    selected_roster_id: str
    provider: str
    difficulty: float
    score: float
    candidate_scores: dict[str, float]
    policy_label: str
    reason: str
    selected_arm_id: str = ""
    domain: str = "general"
    quality_score: float = 0.0
    estimated_cost_usd: float = 0.0
    effort: str = EFFORT_MEDIUM


@dataclass(frozen=True)
class RouteOutcome:
    decision: ScoreDecision
    stage1: Stage1Features
    embed_ms: float
    select_ms: float
    route_ms: float
    embedder_status: str


class XGBoostScorer:
    """Model-agnostic difficulty regression with a feature-only fallback."""

    def __init__(self, artifact: LoadedArtifact):
        self.artifact = artifact

    def predict_difficulty(
        self, embedding: Sequence[float] | None, stage1: Stage1Features
    ) -> float:
        available = embedding is not None
        if available:
            vector = np.asarray(embedding, dtype=np.float32)
            if vector.shape != (EMBEDDING_DIM,) or not np.isfinite(vector).all():
                raise ValueError("embedder must return 512 finite values")
        else:
            vector = np.zeros(EMBEDDING_DIM, dtype=np.float32)
        features = np.asarray(
            vector.tolist() + stage1.numeric_features(available), dtype=np.float32
        ).reshape(1, -1)
        if features.shape[1] != len(FEATURE_NAMES):
            raise ValueError("difficulty feature count mismatch")
        if hasattr(self.artifact.model, "inplace_predict"):
            prediction = float(self.artifact.model.inplace_predict(features)[0])
        else:
            prediction = float(self.artifact.model.predict(features)[0])
        if not math.isfinite(prediction):
            raise ValueError("difficulty regressor returned a non-finite value")
        return min(1.0, max(0.0, prediction))


def policy_label(difficulty: float) -> str:
    if difficulty < 0.34:
        return "low"
    if difficulty < 0.67:
        return "medium"
    return "high"


def thinking_effort(difficulty: float, stage1: Stage1Features) -> str:
    """Map predicted difficulty and Stage 1 signals to a thinking-effort level."""
    if stage1.consecutive_tool_errors >= 2:
        return EFFORT_HIGH
    try:
        level = float(difficulty)
    except (TypeError, ValueError, OverflowError):
        level = 0.0
    if not math.isfinite(level):
        level = 0.0
    if level < 0.35:
        return EFFORT_LOW
    if level < 0.70:
        return EFFORT_MEDIUM
    return EFFORT_HIGH


def _candidate_names(candidate: Mapping[str, Any]) -> tuple[str, ...]:
    return tuple(
        str(candidate.get(key) or "")
        for key in ("roster_id", "catalog_id", "upstream_id")
    )


@functools.lru_cache(maxsize=4096)
def _name_parts(name: str, variants: FrozenSet[str]) -> tuple[str, tuple[str, ...]]:
    """Split a model id into its base and its capability tags.

    This is the lifecycle actor's ``model_parts`` rule for catalog-shaped ids:
    keep the tags that name a capability variant (matched after the lifecycle
    compaction, so ``:multi-modal`` is ``multimodal``) and fold every other
    tag away, because a tier suffix such as ``:free`` labels a price tier of
    the same model. The provider wrapper stripping the actor applies to
    advertised upstream ids is not repeated here: the ids the scorer receives
    are catalog ids that already carry their vendor path.
    """
    text = _ACCOUNTS_RE.sub("", name.strip()).lower()
    base, *tags = text.split(":")
    kept = tuple(_compact(tag) for tag in tags if _compact(tag) in variants)
    return base, kept


def _canonical_name(names: Sequence[str], table: Container[str]) -> str:
    """Resolve a candidate id to its configured pool entry.

    Go offers three ids per candidate: the roster alias, the catalog id (the
    pool key the table is built from) and the provider's upstream wire
    spelling. All three name the same model, but they need not spell it the
    same way.

    A capability-variant declaration on *any* of those ids fixes the
    candidate's identity as that variant: an unmeasured variant then falls
    through to the #197 cold-start default instead of inheriting the measured
    base's profile, and a base-only spelling (typically the upstream wire id)
    can never resolve a variant candidate. Ids that disagree about the variant
    inherit nothing at all.

    A tier suffix (``acme/large:free``) still folds into the base id, because
    the suffix only labels a price tier of the same model, and an explicitly
    configured id — including a disabled one — is returned verbatim so
    restrictions keep working.
    """
    variants = _variants()
    parts = [(name, _name_parts(name, variants)) for name in names if name]
    declarations = {tags for _name, (_base, tags) in parts if tags}
    if len(declarations) > 1:
        # The ids disagree about which variant this candidate is.
        return ""
    declared = next(iter(declarations), ())
    for name, (_base, tags) in parts:
        # Only a spelling that declares the same variant may win outright.
        if tags == declared and name in table:
            return name
    for _name, (base, tags) in parts:
        if declared and not tags:
            # A base-only spelling never resolves a variant candidate.
            continue
        wanted = base + "".join(":" + tag for tag in tags)
        if wanted in table:
            return wanted
        for entry in sorted(table):
            entry_base, entry_tags = _name_parts(entry, variants)
            if entry_tags == tags and entry_base == base:
                return entry
    return ""


def _candidate_capability(
    candidate: Mapping[str, Any], table: Mapping[str, ModelCapability]
) -> tuple[ModelCapability, str]:
    names = _candidate_names(candidate)
    canonical = _canonical_name(names, table)
    known = table.get(canonical)
    identity = next((name for name in names if name), "")
    provider = str(candidate.get("provider") or (known.provider if known else "openrouter"))
    raw_capabilities = (
        candidate.get("capabilities")
        if isinstance(candidate.get("capabilities"), Mapping)
        else {}
    )
    tier = str(raw_capabilities.get("tier") or (known.tier if known else "balanced"))
    if known is None:
        lowered = tier.lower()
        capability = (
            0.85
            if any(word in lowered for word in ("frontier", "hard", "maximum"))
            else 0.76
            if any(word in lowered for word in ("balanced", "coding", "medium"))
            else 0.62
        )
        center = 0.85 if capability >= 0.85 else 0.55 if capability >= 0.76 else 0.20
        known = ModelCapability(identity, provider, tier, capability, 0.80, 3.10, center)

    def price(*keys: str, default: float) -> float:
        for key in keys:
            try:
                value = float(candidate.get(key))
                if math.isfinite(value) and value >= 0:
                    return value
            except (TypeError, ValueError, OverflowError):
                pass
        return default

    return (
        ModelCapability(
            model=identity,
            provider=provider,
            tier=tier,
            capability=known.capability,
            input_usd=price(
                "effective_input_usd_per_1m", "input_usd_per_1m", default=known.input_usd
            ),
            output_usd=price(
                "effective_output_usd_per_1m",
                "output_usd_per_1m",
                default=known.output_usd,
            ),
            difficulty_center=known.difficulty_center,
            skills=known.skills,
            overall_win_rate=known.overall_win_rate,
            speed_score=known.speed_score,
            refusal_only=known.refusal_only,
            measured_samples=known.measured_samples,
        ),
        canonical or identity,
    )


def _turn_quality(
    difficulty: float,
    domain: str,
    capability: ModelCapability,
    *,
    hard_turn: bool,
    routing: RoutingPrefs,
    refusal_detected: bool,
) -> float:
    """Difficulty-fit quality of one candidate, before price and throughput."""
    fit = max(0.0, 1.0 - abs(difficulty - capability.difficulty_center))
    skill = capability.skills.get(domain)
    learned_quality = skill if skill is not None else capability.capability
    if hard_turn:
        # On hard turns, a high center marks frontier suitability; closeness
        # would incorrectly favor mid-tier models at the high-band boundary.
        quality = 0.35 * learned_quality + 0.65 * capability.difficulty_center
    elif difficulty < 0.45 and routing.speed_bonus_enabled:
        # Straightforward turns value throughput over frontier headroom.
        quality = (
            (1.0 - routing.speed_bonus_easy_quality) * learned_quality
            + routing.speed_bonus_easy_quality * capability.speed_score
        )
    else:
        quality = 0.55 * learned_quality + 0.45 * fit
    if refusal_detected and capability.refusal_only:
        quality += REFUSAL_ONLY_QUALITY_EDGE * learned_quality
    return quality


def _cold_start_qualities(
    qualities: Sequence[float],
    cold_start: Sequence[bool],
    *,
    conservative: bool,
    routing: RoutingPrefs,
) -> tuple[list[float], bool]:
    """Apply the conservative prior to unmeasured candidates.

    `conservative` is true on a medium- or high-difficulty turn and on a
    tool-error escalation. Returns the qualities to rank with and whether the
    prior is in force. A measured candidate is never adjusted; an unmeasured
    one ranks at most just below the best measured candidate, far enough that
    the near-tie band cannot reach it, and never below the prior itself.
    """
    if not conservative or not any(cold_start):
        return list(qualities), False
    measured = [quality for quality, cold in zip(qualities, cold_start) if not cold]
    if not measured:
        # Nothing measured on offer: every route cold-starts and stays eligible.
        return list(qualities), False
    band = routing.near_tie_width if routing.near_tie_enabled else 0.0
    cap = max(
        COLD_START_PRIOR,
        max(measured) - band - COLD_START_GAP,
    )
    return [
        min(quality, cap) if cold else quality
        for quality, cold in zip(qualities, cold_start)
    ], True


_Utility = tuple[float, float, float, int, Mapping[str, Any], ModelCapability, str]


def _cold_start_utilities(
    utilities: Sequence[_Utility], cold_start: Sequence[bool], *, quality_weight: float
) -> list[_Utility]:
    """Keep the #513 conservative ranking in the reported scores as well.

    Go orders fallbacks and early-stop redo targets by these scores, so a free
    unmeasured candidate must not outscore the measured candidates it just lost
    a high-difficulty turn to. The floor is the utility of a free candidate at
    the conservative prior, so newcomers can still be tried against measured
    models weaker than that prior.
    """
    measured = [item[0] for item, cold in zip(utilities, cold_start) if not cold]
    if not measured:
        return list(utilities)
    cap = max(
        quality_weight * COLD_START_PRIOR,
        max(measured) - COLD_START_GAP,
    )
    return [
        (min(item[0], cap), *item[1:]) if cold else item
        for item, cold in zip(utilities, cold_start)
    ]


def _solid_tie_candidates(
    near_ties: Sequence[_Utility],
    *,
    cold_start: Sequence[bool],
    ranking_quality: Sequence[float],
    hard_turn: bool,
    speed_bonus_enabled: bool,
) -> list[_Utility]:
    """The near-tie candidates that may claim a price-only tie (#534).

    A thin-sample candidate, or a measured candidate far slower than the
    fastest measured peer in the band, is set aside so it cannot win the tie
    on price alone. The latency guard follows the speed bonus: it applies
    only where the scorer prices throughput at all (the speed bonus is
    enabled and the turn is not hard), it compares against the band's own
    fastest measured member, and it never demotes the band's top-ranked
    candidate, which leads on quality instead of stealing a tie. The sample
    guard is about the reliability of the quality estimate itself, so it
    applies on every turn. A candidate from outside the band is never pulled
    in and nobody is dropped from the reported scores. The answer may be
    empty; `_price_tie_candidates` decides what happens then.
    """
    if len(near_ties) < 2:
        return list(near_ties)
    fastest = max(
        (item[5].speed_score for item in near_ties if not cold_start[item[3]]),
        default=None,
    )
    top_rank = max(ranking_quality[item[3]] for item in near_ties)

    def steals(item: _Utility) -> bool:
        samples = item[5].measured_samples
        if samples is not None and samples < NEAR_TIE_MIN_SAMPLES:
            return True
        return (
            fastest is not None
            and speed_bonus_enabled
            and not hard_turn
            and not cold_start[item[3]]
            and ranking_quality[item[3]] < top_rank
            and item[5].speed_score < fastest * NEAR_TIE_SPEED_RATIO
        )

    return [item for item in near_ties if not steals(item)]


def _price_tie_candidates(
    near_ties: Sequence[_Utility],
    *,
    cold_start: Sequence[bool],
    ranking_quality: Sequence[float],
    hard_turn: bool,
    speed_bonus_enabled: bool,
) -> list[_Utility]:
    """The near ties that may claim a price-only tie, or the band itself.

    When the guards would leave nothing to choose from, the unguarded band
    decides as it did before the guards existed.
    """
    solid = _solid_tie_candidates(
        near_ties,
        cold_start=cold_start,
        ranking_quality=ranking_quality,
        hard_turn=hard_turn,
        speed_bonus_enabled=speed_bonus_enabled,
    )
    return solid or list(near_ties)


def _near_tie_choice(
    selectable: Sequence[_Utility],
    peers: Sequence[_Utility],
    *,
    ranking_quality: Sequence[float],
    cold_start: Sequence[bool],
    hard_turn: bool,
    speed_bonus_enabled: bool,
    band: float,
) -> _Utility:
    """Break the ranking near tie on price, handing a concentrated session to a peer.

    The guards of #534 are evaluated on the whole near-tie pool, incumbent
    included, so every candidate is compared against the band's own fastest
    member and its top rank. A session that is offered a peer (#615) is
    handed over only to a peer that genuinely survives those guards: a lone
    in-band peer must not become a pool of one that skips them, and a peer
    that is merely left over when the guards step aside for an empty band is
    not a hand-off target either. When no peer survives the pool decides as
    if the session were not concentrated.
    """
    top_rank = max(ranking_quality[item[3]] for item in selectable)
    near_ties = [
        item
        for item in selectable
        if ranking_quality[item[3]] >= top_rank - band - 1e-12
    ]
    solid = _solid_tie_candidates(
        near_ties,
        cold_start=cold_start,
        ranking_quality=ranking_quality,
        hard_turn=hard_turn,
        speed_bonus_enabled=speed_bonus_enabled,
    )
    divertable = [item for item in solid if any(item is peer for peer in peers)]
    return min(
        divertable or solid or near_ties,
        key=lambda item: (item[2], -ranking_quality[item[3]], item[3]),
    )


def _session_share(share: Mapping[str, float] | None, *names: str) -> float:
    """The highest session share recorded for a candidate under its names."""
    values = []
    for name in names:
        try:
            value = float((share or {}).get(name, 0.0))
        except (TypeError, ValueError, OverflowError):
            value = 0.0
        if math.isfinite(value):
            values.append(min(1.0, max(0.0, value)))
    return max(values, default=0.0)


def _session_diversified(
    selectable: Sequence[_Utility],
    *,
    ranking_quality: Sequence[float],
    session_share: Mapping[str, float] | None,
    session_route_count: int,
    band: float,
    enabled: bool,
) -> list[_Utility]:
    """Narrow a concentrated session's choice to its incumbent's equal-tier peers.

    The global anti-collapse window cannot see one session talking to a
    single model for its whole life (#615), because other installations keep
    that model's global share low. This guard reads the session's own recent
    routes instead. When the session's recent routes sit above
    `SESSION_COLLAPSE_SHARE` on its incumbent, the turn is offered to the
    candidates whose difficulty-fit quality is within the operator's
    near-tie band of the incumbent's, and the usual band tie-break decides
    among them. Only a peer that also survives the price-tie guards (#534)
    is handed the turn; the incumbent stays in the pool the guards compare
    against, so the hand-off is a widened choice, not a demotion.

    Nothing outside the band is ever returned: a peer must sit within the
    band of the incumbent on both its difficulty-fit quality and its ranking
    score (quality plus speed bonus), so a slower or weaker route is never
    handed a turn for diversity. A single-route pool is unchanged and a hard
    turn is protected by construction because the quality band compares skill
    without price or speed. Reported scores are not touched: the hand-off
    changes which route is chosen, not how any route is scored, so Go's
    fallback order is the order an unconcentrated turn would see (it does not
    guarantee the incumbent first, since a peer may out-score it).
    """
    if not enabled or band <= 0.0 or session_route_count < COLLAPSE_MIN_ROUTES:
        return []
    incumbent = max(
        selectable,
        key=lambda item: (
            _session_share(session_share, item[6], item[5].model),
            item[1],
            -item[2],
            -item[3],
        ),
    )
    if (
        _session_share(session_share, incumbent[6], incumbent[5].model)
        <= SESSION_COLLAPSE_SHARE
    ):
        return []
    floor_quality = incumbent[1] - band - 1e-12
    floor_rank = ranking_quality[incumbent[3]] - band - 1e-12
    return [
        item
        for item in selectable
        if item[6] != incumbent[6]
        and item[1] >= floor_quality
        and ranking_quality[item[3]] >= floor_rank
    ]


def _usable_max_tokens(value: Any) -> int | None:
    """Return a caller output cap, or None when there is no usable cap.

    Only a plain positive integer is a cap. A bool is an integer in Python
    but never a token count, and a missing, zero, negative or malformed value
    means the caller expressed no ceiling, so no route is demoted.
    """
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        return None
    return value


def _requested_max_tokens(request: Mapping[str, Any]) -> int | None:
    """The caller's own output cap, when Go supplied a usable positive one."""
    knobs = request.get("routing_knobs")
    value = knobs.get("max_tokens") if isinstance(knobs, Mapping) else None
    return _usable_max_tokens(value)


def _supports_reasoning(candidate: Mapping[str, Any]) -> bool:
    """Go flags a CapReasoning candidate; an older Go build omits the fact."""
    capabilities = candidate.get("capabilities")
    if not isinstance(capabilities, Mapping):
        return False
    return capabilities.get("supports_reasoning") is True


def _reads_media(candidate: Mapping[str, Any]) -> bool:
    """A candidate Go flags text-only cannot read images, audio or documents."""
    capabilities = candidate.get("capabilities")
    if not isinstance(capabilities, Mapping):
        return True
    return capabilities.get("supports_images") is not False


# Go owns the included/metered classification (`EndpointPlanForBinding`); the
# scorer only reads the fact. A missing or empty plan means "not included", so
# candidates from an older Go build keep their previous tie-break behavior.
_INCLUDED_SUBSCRIPTION_PLAN = "included_subscription"


def _endpoint_plan(candidate: Mapping[str, Any]) -> str:
    return str(candidate.get("endpoint_plan") or "")


def _is_included(candidate: Mapping[str, Any]) -> bool:
    return _endpoint_plan(candidate) == _INCLUDED_SUBSCRIPTION_PLAN


def _demotes_included_subscription(
    candidate: Mapping[str, Any], endpoint: Mapping[str, Any]
) -> bool:
    """True when an equal-cost swap would trade an included arm for a metered peer."""
    return (
        _endpoint_plan(candidate) == _INCLUDED_SUBSCRIPTION_PLAN
        and _endpoint_plan(endpoint) != _INCLUDED_SUBSCRIPTION_PLAN
    )


def normalize_candidates(
    candidates: Sequence[Mapping[str, Any]] | None,
    candidate_models: Sequence[str] | None = None,
    candidate_providers: Mapping[str, str] | None = None,
    table: Mapping[str, ModelCapability] | None = None,
) -> list[dict[str, Any]]:
    table = table or default_capability_table()
    if candidates:
        normalized = [
            dict(candidate)
            for candidate in candidates
            if isinstance(candidate, Mapping) and any(_candidate_names(candidate))
        ]
        if not normalized:
            raise ValueError("candidates contains no resolvable model identity")
        return normalized
    if candidate_models:
        return [
            {
                "roster_id": model,
                "catalog_id": model,
                "provider": (candidate_providers or {}).get(
                    model, table[model].provider if model in table else "openrouter"
                ),
            }
            for model in candidate_models
            if isinstance(model, str) and model
        ]
    return [
        {"roster_id": model, "catalog_id": model, "provider": capability.provider}
        for model, capability in table.items()
    ]


_CODING_DOMAIN = re.compile(
    r"(?:```|\bcode\b|\bcoding\b|\bdebug\b|\bbug\b|\brefactor\b|\bfunction\b|"
    r"\bpython\b|\bgo\b|\brust\b|\bjavascript\b|\btypescript\b|\bsql\b|\bapi\b|\btest(?:s|ing)?\b)",
    re.IGNORECASE,
)
_REASONING_DOMAIN = re.compile(
    r"(?:\breason(?:ing)?\b|\bprove\b|\banaly[sz]e\b|\bdesign\b|\btrade-?offs?\b|"
    r"\boptimi[sz]e\b|\bsecurity audit\b|\bdistributed systems?\b)",
    re.IGNORECASE,
)


def classify_task_domain(request: Mapping[str, Any], stage1: Stage1Features) -> str:
    """Classify locally from Stage 1 signals, without another model call."""
    explicit = str(request.get("task_domain") or request.get("domain") or "").lower()
    if explicit in {"coding", "reasoning", "tools", "general"}:
        return explicit
    if stage1.has_tools or stage1.tool_call_count or stage1.consecutive_tool_errors:
        return "tools"
    latest = request.get("latest_user_text")
    prompt = request.get("prompt_text")
    text = str(latest or prompt or "")
    if _CODING_DOMAIN.search(text):
        return "coding"
    if _REASONING_DOMAIN.search(text):
        return "reasoning"
    return "general"


def score_candidates(
    difficulty: float,
    stage1: Stage1Features,
    candidates: Sequence[Mapping[str, Any]],
    quality_price_bias: float = 0.5,
    *,
    table: Mapping[str, ModelCapability] | None = None,
    reason: str = REASON_STAGE2,
    forced_model: str | None = None,
    preferred_models: Sequence[str] | None = None,
    task_domain: str | None = None,
    route_share: Mapping[str, float] | None = None,
    route_count: int = 0,
    session_share: Mapping[str, float] | None = None,
    session_route_count: int = 0,
    refusal_detected: bool = False,
    routing: RoutingPrefs | None = None,
    expected_output_tokens: int = DEFAULT_ESTIMATED_OUTPUT_TOKENS,
    max_tokens: int | None = None,
) -> ScoreDecision:
    """Rank by difficulty-fit skill and speed, then save cost inside near-ties.

    A media turn (`stage1.has_images`) drops text-only candidates and is served
    by the cheapest healthy candidate that can read the attachment.

    `routing` carries the operator preferences from `config/nuri-models.yaml`.
    Each one can be switched off, in which case it leaves the decision untouched.

    `expected_output_tokens` is the output length Go expects for this turn; the
    cost estimate uses it, and a turn Go cannot size keeps the documented
    fallback instead of being priced as free.

    `max_tokens` is the caller's own output ceiling. A reasoning candidate is
    priced with `REASONING_RESERVE_TOKENS` of hidden output, and when the
    ceiling cannot hold that reserve plus the expected answer it yields
    selection to compatible routes rather than ending on an empty length
    finish, except that an included-subscription route yields only to a
    compatible included route. A missing or unusable ceiling never demotes a
    route.

    Candidate set rule: the scorer ranks exactly what Go offers and adds
    nothing. It does not restrict ranking to the pool table. Go owns pool
    discipline and already filters candidates before calling the sidecar, and
    a model that is on offer but not yet in the table is an untrained newcomer:
    it keeps its roster identity, gets a tier-derived default capability and
    can win its place by being tried. On a medium- or high-difficulty turn that
    default is only a guess, so a newcomer beside measured candidates gets the
    #513 conservative cold-start prior: it ranks below the best measured
    candidate, outside the near-tie band and without the speed bonus, and it
    cannot win on price or throughput until it has a measured row. It is never
    dropped, still serves when it is the only route or the easiest suitable
    turn, and still beats measured candidates weaker than the prior. The only
    ids dropped here are the ones the pool file explicitly disables,
    zero-winners, text-only routes on a media turn and refusal-only routes
    without a refusal signal.
    """
    routing = routing or DEFAULT_ROUTING_PREFS
    table = table or default_capability_table()
    output_tokens = _usable_output_tokens(expected_output_tokens)
    budget = _usable_max_tokens(max_tokens)
    normalized = normalize_candidates(candidates, table=table)
    if isinstance(table, CapabilityTable) and table.disabled:
        configured_ids = table.keys() | table.disabled
        normalized = [
            candidate for candidate in normalized
            if _canonical_name(_candidate_names(candidate), configured_ids) not in table.disabled
        ]
        if not normalized:
            raise ValueError("no eligible candidates after dropping disabled models")
    normalized = [
        candidate
        for candidate in normalized
        if _candidate_capability(candidate, table)[0].overall_win_rate != 0.0
    ]
    if not normalized:
        raise ValueError("no eligible candidates after dropping zero-win models")
    if stage1.has_images:
        normalized = [candidate for candidate in normalized if _reads_media(candidate)]
        if not normalized:
            raise ValueError(
                "no eligible candidates: every candidate is text-only for this media turn"
            )
    if not refusal_detected:
        # Abliterated models must never win ordinary traffic, even when forced
        # or preferred: an explicit refusal signal is the only way in.
        normalized = [
            candidate
            for candidate in normalized
            if not _candidate_capability(candidate, table)[0].refusal_only
        ]
        if not normalized:
            raise ValueError(
                "no eligible candidates: refusal-only models need a refusal signal"
            )
    preferred = {model for model in (preferred_models or []) if model}
    if preferred:
        preferred_candidates = [
            candidate
            for candidate in normalized
            if preferred.intersection(_candidate_names(candidate))
        ]
        if preferred_candidates:
            normalized = preferred_candidates
    difficulty = min(1.0, max(0.0, float(difficulty)))
    try:
        bias = float(quality_price_bias)
    except (TypeError, ValueError, OverflowError):
        bias = 0.5
    bias = min(1.0, max(0.0, bias)) if math.isfinite(bias) else 0.5
    quality_weight = 0.65 + 0.30 * bias
    domain = (
        task_domain
        if task_domain in {"coding", "reasoning", "tools", "general"}
        else "tools"
        if stage1.has_tools or stage1.tool_call_count or stage1.consecutive_tool_errors
        else "general"
    )
    scores: dict[str, float] = {}
    ranking_quality: list[float] = []
    over_cap: list[bool] = []
    starved: list[bool] = []
    pool_wide = len(normalized) >= COLLAPSE_CAP_MIN_POOL
    fair_share = 1.0 / len(normalized) if pool_wide else 0.0
    utilities: list[_Utility] = []
    escalate = (
        routing.escalation_enabled
        and stage1.consecutive_tool_errors >= routing.escalation_threshold
    )
    hard_turn = difficulty >= 0.70 or escalate
    profiles = [
        (*_candidate_capability(candidate, table), candidate)
        for candidate in normalized
    ]
    cold_start = [
        canonical not in table
        for _capability, canonical, _candidate in profiles
    ]
    qualities, cold_start_prior = _cold_start_qualities(
        [
            _turn_quality(
                difficulty,
                domain,
                capability,
                hard_turn=hard_turn,
                routing=routing,
                refusal_detected=refusal_detected,
            )
            for capability, _canonical, _candidate in profiles
        ],
        cold_start,
        # Conservative turns are the `medium` and `high` difficulty bands
        # (#534) or a tool-error escalation (#513).
        conservative=escalate or policy_label(difficulty) in ("medium", "high"),
        routing=routing,
    )
    for index, (capability, canonical, candidate) in enumerate(profiles):
        identity = capability.model
        quality = qualities[index]
        reasoning = _supports_reasoning(candidate)
        candidate_output_tokens = (
            output_tokens + REASONING_RESERVE_TOKENS if reasoning else output_tokens
        )
        estimated_cost = (
            stage1.estimated_input_tokens * capability.input_usd
            + candidate_output_tokens * capability.output_usd
        ) / 1_000_000
        cost = min(1.0, math.log1p(estimated_cost * 1000) / math.log1p(25))
        speed_bonus = (
            (1.0 - difficulty) * routing.speed_bonus_weight * capability.speed_score
            if routing.speed_bonus_enabled
            and not hard_turn
            and not (cold_start_prior and cold_start[index])
            else 0.0
        )
        try:
            share = float(
                (route_share or {}).get(
                    canonical, (route_share or {}).get(identity, 0.0)
                )
            )
        except (TypeError, ValueError, OverflowError):
            share = 0.0
        share = min(1.0, max(0.0, share)) if math.isfinite(share) else 0.0
        collapse_penalty = 0.0
        dampened = routing.anti_collapse_enabled and route_count >= COLLAPSE_MIN_ROUTES
        if dampened:
            collapse_penalty = COLLAPSE_SOFT_SLOPE * max(0.0, share - COLLAPSE_SOFT_SHARE)
            if pool_wide:
                collapse_penalty += routing.anti_collapse_penalty * max(
                    0.0, share - fair_share
                )
        over_cap.append(
            dampened and pool_wide and share > routing.anti_collapse_max_share
        )
        starved.append(
            reasoning
            and budget is not None
            and budget < output_tokens + REASONING_RESERVE_TOKENS
        )
        utility = min(
            1.0,
            max(
                0.0,
                quality_weight * quality
                - (1.0 - quality_weight) * cost
                + speed_bonus
                - collapse_penalty,
            ),
        )
        scores[identity] = max(scores.get(identity, 0.0), utility)
        ranking_quality.append(quality + speed_bonus - collapse_penalty)
        utilities.append(
            (utility, quality, estimated_cost, index, candidate, capability, canonical)
        )

    if cold_start_prior:
        utilities = _cold_start_utilities(
            utilities, cold_start, quality_weight=quality_weight
        )
        scores = {}
        for item in utilities:
            identity = item[5].model
            scores[identity] = max(scores.get(identity, 0.0), item[0])

    # An over-cap model stays scored for observability but must yield selection.
    selectable = utilities
    if any(over_cap):
        under_cap = [item for item in utilities if not over_cap[item[3]]]
        if under_cap:
            selectable = under_cap
    if any(starved):
        # A starved reasoning route stays scored and still serves when every
        # offered route is starved; it only yields to a compatible one. An
        # included-subscription route yields only to a compatible included
        # route: yielding to a metered peer would trade a subscription turn
        # for a metered one before the equal-cost swap guard below runs.
        compatible = [item for item in selectable if not starved[item[3]]]
        if compatible:
            compatible_included = any(_is_included(item[4]) for item in compatible)
            selectable = [
                item
                for item in selectable
                if not starved[item[3]]
                or (not compatible_included and _is_included(item[4]))
            ]

    chosen = None
    if escalate and any(
        item[5].skills.get("coding") is not None or item[5].skills.get("tools") is not None
        for item in selectable
    ):
        chosen = max(
            selectable,
            key=lambda item: (
                max(item[5].skills.get("coding", 0.0), item[5].skills.get("tools", 0.0)),
                item[1],
                -item[2],
                -item[3],
            ),
        )
    elif forced_model:
        forced = [
            item
            for item in utilities
            if forced_model in _candidate_names(item[4]) or forced_model == item[6]
        ]
        if forced:
            chosen = forced[0]
    if chosen is None and stage1.has_images:
        # Cheapest media-eligible cost decides. Under the cold-start prior an
        # unmeasured newcomer must not win the media turn on its guessed
        # price, so the choice stays among the measured candidates; when
        # nothing measured is selectable the whole pool decides as before.
        media_pool = selectable
        if cold_start_prior:
            measured_media = [item for item in selectable if not cold_start[item[3]]]
            media_pool = measured_media or selectable
        chosen = min(
            media_pool,
            key=lambda item: (item[2], -ranking_quality[item[3]], item[3]),
        )
    if chosen is None:
        band = routing.near_tie_width if routing.near_tie_enabled else 0.0
        # A session concentrated on one model for its recent turns offers the
        # turn to an equal-tier peer first (#615); `_session_diversified`
        # decides what counts as equal-tier, and an empty answer leaves the
        # pool untouched. Price decides only among the near ties that may
        # claim a price-only tie (#534): never a thin-sample or far slower
        # candidate over a solid fast peer, peer or not.
        chosen = _near_tie_choice(
            selectable,
            _session_diversified(
                selectable,
                ranking_quality=ranking_quality,
                session_share=session_share,
                session_route_count=session_route_count,
                band=band,
                enabled=routing.anti_collapse_enabled and routing.near_tie_enabled,
            ),
            ranking_quality=ranking_quality,
            cold_start=cold_start,
            hard_turn=hard_turn,
            speed_bonus_enabled=routing.speed_bonus_enabled,
            band=band,
        )

    utility, quality, estimated_cost, _, candidate, capability, canonical = chosen
    configured = table.get(canonical)
    if not (forced_model or preferred) and configured and capability.provider != configured.provider:
        for _, _, cost, _, endpoint, peer, model in selectable:
            if (
                model == canonical
                and peer.model == capability.model
                and peer.provider == configured.provider
                and cost == estimated_cost
                and not _demotes_included_subscription(candidate, endpoint)
            ):
                candidate, capability = endpoint, peer
                break
    return ScoreDecision(
        model=canonical,
        selected_roster_id=capability.model,
        provider=capability.provider,
        difficulty=difficulty,
        score=utility,
        candidate_scores=scores,
        policy_label=policy_label(difficulty),
        reason=reason,
        selected_arm_id=str(candidate.get("arm_id") or ""),
        domain=domain,
        quality_score=quality,
        estimated_cost_usd=estimated_cost,
        effort=thinking_effort(difficulty, stage1),
    )


def _quality_price_bias(request: Mapping[str, Any]) -> float:
    value = request.get("quality_bias")
    knobs = request.get("routing_knobs")
    if value is None and isinstance(knobs, Mapping):
        value = knobs.get("quality_bias")
    try:
        return float(value) if value is not None else 0.5
    except (TypeError, ValueError, OverflowError):
        return 0.5


def _usable_output_tokens(value: Any) -> int:
    """Return a usable output length, or the documented fallback.

    Only a plain non-negative integer is a length. A bool is an integer in
    Python but never a token count, and a missing, negative or malformed
    value must not price a turn as free.
    """
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        return DEFAULT_ESTIMATED_OUTPUT_TOKENS
    return value


def _expected_output_tokens(request: Mapping[str, Any]) -> int:
    """Expected output length for this turn, as Go supplied it."""
    knobs = request.get("routing_knobs")
    value = knobs.get("expected_output_tokens") if isinstance(knobs, Mapping) else None
    return _usable_output_tokens(value)


def _session_key(request: Mapping[str, Any]) -> str:
    """The client session id Go sends, or an empty string when there is none.

    The per-session collapse window is keyed by it. It is only ever a key in
    process memory: it is never logged, returned or persisted.
    """
    value = request.get("client_session_id")
    return value.strip() if isinstance(value, str) else ""


def _embedding_from_payload(payload: Any) -> Sequence[float]:
    if isinstance(payload, Mapping):
        vector = payload.get("embedding")
        if vector is None and isinstance(payload.get("embeddings"), list):
            vectors = payload["embeddings"]
            vector = vectors[0] if len(vectors) == 1 else None
        if vector is None and isinstance(payload.get("data"), list):
            data = payload["data"]
            vector = data[0].get("embedding") if len(data) == 1 and isinstance(data[0], Mapping) else None
        if isinstance(vector, list):
            validated = np.asarray(vector, dtype=np.float32)
            if validated.shape != (EMBEDDING_DIM,) or not np.isfinite(validated).all():
                raise ValueError("embedder must return 512 finite values")
            return validated.tolist()
    raise ValueError("embedder response has no single embedding")


class NuriScorer:
    """Async request pipeline with strict embed and total-route deadlines."""

    def __init__(
        self,
        artifact: LoadedArtifact,
        *,
        table: Mapping[str, ModelCapability] | None = None,
        http_client: httpx.AsyncClient | None = None,
        embedder_url: str | None = None,
        embed_timeout_ms: float | None = None,
        route_deadline_ms: float | None = None,
        routing: RoutingPrefs | None = None,
    ):
        self.xgb = XGBoostScorer(artifact)
        self.artifact = artifact
        self.table = table or default_capability_table()
        self.routing = routing or DEFAULT_ROUTING_PREFS
        self.http_client = http_client
        self.embedder_url = (
            embedder_url if embedder_url is not None else os.environ.get("NURI_EMBEDDER_URL", "")
        ).strip()
        self.embed_timeout_ms = (
            float(embed_timeout_ms)
            if embed_timeout_ms is not None
            else float(os.environ.get("NURI_EMBED_TIMEOUT_MS", "180"))
        )
        configured_deadline = (
            float(route_deadline_ms)
            if route_deadline_ms is not None
            else float(os.environ.get("NURI_ROUTE_BUDGET_MS", "240"))
        )
        # Reserve time for serialization and Go's own fallback within its sidecar deadline.
        self.route_deadline_ms = max(5.0, configured_deadline)
        self.embed_timeout_ms = max(1.0, self.embed_timeout_ms)
        self._executor = concurrent.futures.ThreadPoolExecutor(
            max_workers=1, thread_name_prefix="nuri-xgb"
        )
        self._route_history: deque[str] = deque(maxlen=200)
        # Bounded LRU of per-session recent-model windows (#615). Keys are
        # client session ids; they are never persisted, logged or returned.
        self._session_history: OrderedDict[str, deque[str]] = OrderedDict()
        self._route_lock = threading.Lock()

    def record_route(self, model: str, *, session_id: str | None = None) -> None:
        if not model:
            return
        key = (session_id or "").strip()
        with self._route_lock:
            self._route_history.append(model)
            if key:
                history = self._session_history.get(key)
                if history is None:
                    if len(self._session_history) >= SESSION_ROUTE_LIMIT:
                        self._session_history.popitem(last=False)
                    history = self._session_history[key] = deque(
                        maxlen=SESSION_ROUTE_WINDOW
                    )
                self._session_history.move_to_end(key)
                history.append(model)

    def routing_stats(self, *, session_id: str | None = None) -> dict[str, Any]:
        key = (session_id or "").strip()
        with self._route_lock:
            if session_id is not None:
                history = tuple(self._session_history.get(key, ()))
            else:
                history = tuple(self._route_history)
        counts = Counter(history)
        total = len(history)
        shares = {model: count / total for model, count in sorted(counts.items())}
        stats: dict[str, Any] = {
            "route_count": total,
            "route_share": shares,
        }
        if session_id is None:
            stats["route_window"] = 200
            stats["collapse_warning"] = any(share > 0.80 for share in shares.values())
        return stats

    def close(self) -> None:
        self._executor.shutdown(wait=False, cancel_futures=True)

    async def _embed(self, text: str, timeout_s: float) -> Sequence[float]:
        if self.http_client is None or not self.embedder_url:
            raise ValueError("embedder is disabled")
        response = await self.http_client.post(
            self.embedder_url,
            json={"text": text},
            timeout=timeout_s,
        )
        response.raise_for_status()
        return _embedding_from_payload(response.json())

    def _remaining_s(self, started: float) -> float:
        return self.route_deadline_ms / 1000 - (time.perf_counter() - started)

    def _decision(
        self,
        request: Mapping[str, Any],
        features: Stage1Features,
        difficulty: float,
        reason: str,
        forced_model: str | None = None,
    ) -> ScoreDecision:
        candidates = request.get("candidates") or normalize_candidates(
            None,
            request.get("candidate_models") or [],
            request.get("candidate_providers") or {},
            self.table,
        )
        routing = self.routing_stats()
        session_id = _session_key(request)
        session = self.routing_stats(session_id=session_id)
        return score_candidates(
            difficulty,
            features,
            candidates,
            _quality_price_bias(request),
            table=self.table,
            reason=reason,
            forced_model=forced_model,
            preferred_models=request.get("preferred_models") or [],
            task_domain=classify_task_domain(request, features),
            route_share=routing["route_share"],
            route_count=routing["route_count"],
            session_share=session["route_share"],
            session_route_count=session["route_count"],
            refusal_detected=refusal_signal(request),
            routing=self.routing,
            expected_output_tokens=_expected_output_tokens(request),
            max_tokens=_requested_max_tokens(request),
        )

    def _fallback(
        self, request: Mapping[str, Any], features: Stage1Features
    ) -> ScoreDecision:
        difficulty = min(
            1.0,
            0.20
            + 0.15 * float(features.has_tools)
            + 0.20 * float(features.has_images)
            + min(0.35, features.estimated_input_tokens / 10000),
        )
        return self._decision(
            request, features, difficulty, REASON_FALLBACK, DEFAULT_MODEL
        )

    def _outcome(
        self,
        decision: ScoreDecision,
        features: Stage1Features,
        started: float,
        select_started: float,
        embed_ms: float,
        embedder_status: str,
        session_id: str = "",
    ) -> RouteOutcome:
        self.record_route(decision.model, session_id=session_id)
        now = time.perf_counter()
        return RouteOutcome(
            decision=decision,
            stage1=features,
            embed_ms=embed_ms,
            select_ms=(now - select_started) * 1000,
            route_ms=(now - started) * 1000,
            embedder_status=embedder_status,
        )

    async def route(self, request: Mapping[str, Any]) -> RouteOutcome:
        started = time.perf_counter()
        features = extract_stage1(request)
        rule = deterministic_rule(request, features)
        if rule is not None:
            decision = self._decision(
                request, features, rule.difficulty, REASON_STAGE1, rule.target_model
            )
            return self._outcome(
                decision,
                features,
                started,
                started,
                0.0,
                "not_needed",
                _session_key(request),
            )

        embedding: Sequence[float] | None = None
        embedder_status = "disabled"
        embed_ms = 0.0
        remaining = self._remaining_s(started)
        if self.http_client is not None and self.embedder_url and remaining > 0.009:
            embedder_status = "pending"
            embed_started = time.perf_counter()
            timeout_s = min(self.embed_timeout_ms / 1000, remaining - 0.008)
            text = str(request.get("latest_user_text") or request.get("prompt_text") or "")
            try:
                embedding = await asyncio.wait_for(
                    self._embed(text, timeout_s), timeout=timeout_s
                )
                embedder_status = "ok"
            except (asyncio.TimeoutError, httpx.HTTPError, ValueError):
                embedding = None
                embedder_status = "unavailable"
            embed_ms = (time.perf_counter() - embed_started) * 1000

        select_started = time.perf_counter()
        remaining = self._remaining_s(started)
        try:
            if embedder_status == "unavailable":
                # An embedder failure must not force MiniMax: feature-only inference
                # preserves skill-, speed-, and cost-aware candidate selection.
                difficulty = self.xgb.predict_difficulty(None, features)
            else:
                loop = asyncio.get_running_loop()
                difficulty = await asyncio.wait_for(
                    loop.run_in_executor(
                        self._executor, self.xgb.predict_difficulty, embedding, features
                    ),
                    timeout=remaining - 0.003,
                )
            decision = self._decision(request, features, difficulty, REASON_STAGE2)
        except Exception:
            # XGBoost or feature failures degrade to the bounded deterministic policy.
            decision = self._fallback(request, features)
        return self._outcome(
            decision,
            features,
            started,
            select_started,
            embed_ms,
            embedder_status,
            _session_key(request),
        )
