"""Offline regression for #381: capability variants must not inherit a base profile.

After #352 / PR #374, a capability variant (``acme/large:vision``) is a
*distinct* candidate that may have its own catalog entry and its own price.
The pre-#381 ``scorer._canonical_name`` strips *any* ``:suffix`` and falls back
to the base id, so an unmeasured vision variant silently inherits the measured
text base's capability, domain skills, difficulty center, win rate and disabled
flag — exactly the folding #352 forbade at the lifecycle boundary.

These tests pin the identity contract at the scorer boundary, using the real
candidate shape Go sends (``roster_id`` / ``catalog_id`` / ``upstream_id`` from
``internal/policyclient``'s ``routeCandidate``):
  * an exact id wins, and an explicitly disabled variant stays disabled,
  * a non-capability suffix (``acme/large:free``) still folds into the base,
  * a *capability* suffix declared on ANY of the candidate's ids
    (``acme/large:vision``) never inherits a base profile — the provider's
    base-spelled upstream wire id cannot resolve a variant candidate,
  * capability tags match after lifecycle compaction: ``:multi-modal`` is the
    same variant as ``:multimodal``, and ``:free:vision`` resolves a measured
    ``:vision`` profile,
  * a variant whose base is disabled is not dropped as disabled,
  * a different build never inherits another model's profile,
  * the variant token set comes from one machine-derived contract: the mounted
    ``config/nuri-lifecycle.json`` when present and valid, otherwise the
    generated ``sidecars/nuri-scorer/capability_variants.json`` shipped in the
    scorer image. A malformed policy never fabricates tokens.

Synthetic fixtures only — no live calls, no provider keys, no weights touched.
Refs #381, #352, #197, #351.
"""

from __future__ import annotations

import json
import re
from pathlib import Path

import pytest

import scorer
from capability_table import CapabilityTable, ModelCapability, load_capability_table
from scorer import (
    _canonical_name,
    _candidate_capability,
    _candidate_names,
    _policy_tokens,
    _variants,
    score_candidates,
)
from stage1 import extract_stage1

REPO_ROOT = Path(__file__).resolve().parents[3]
LIFECYCLE = REPO_ROOT / "config" / "nuri-lifecycle.json"
CONTRACT = Path(scorer.__file__).resolve().parent / "capability_variants.json"
POLICY_SCHEMA = "nuri-lifecycle-policy-v1"
CONTRACT_SCHEMA = "nuri-scorer-capability-variants-v1"


def cap(model: str, *, center: float = 0.55, skill: float = 0.80, price: float = 1.0) -> ModelCapability:
    return ModelCapability(
        model=model,
        provider="openrouter",
        tier="balanced",
        capability=skill,
        input_usd=price,
        output_usd=price,
        difficulty_center=center,
        skills={"coding": skill, "reasoning": skill, "tools": skill, "general": skill},
    )


def offered(model: str, *, price: float = 1.0, roster: str = "", catalog: str = "", upstream: str = "") -> dict[str, object]:
    """A candidate shaped like Go's ``routeCandidate`` JSON (#352 contract).

    ``roster_id`` is the selection alias, ``catalog_id`` the pool identity the
    scorer's table is keyed by, ``upstream_id`` the provider's wire spelling.
    The three may legitimately differ on one candidate.
    """
    return {
        "roster_id": roster or model,
        "catalog_id": catalog or model,
        "upstream_id": upstream or model,
        "provider": "openrouter",
        "arm_id": roster or model,
        "input_usd_per_1m": price,
        "output_usd_per_1m": price,
        "capabilities": {},
    }


def names_of(candidate: dict[str, object]) -> tuple[str, ...]:
    return _candidate_names(candidate)


def _compact(token: str) -> str:
    """Independent re-derivation of the lifecycle normalisation for assertions."""
    return re.sub(r"[^a-z0-9]", "", token.lower())


def policy_tokens() -> frozenset[str]:
    document = json.loads(LIFECYCLE.read_text(encoding="utf-8"))
    return frozenset(_compact(token) for token in document["capability_variants"])


@pytest.fixture(scope="module")
def variants() -> frozenset[str]:
    return policy_tokens()


# ---------------------------------------------------------------------------
# One machine-derived contract: config -> generated scorer resource.
# ---------------------------------------------------------------------------


def test_policy_file_declares_vision_as_capability_variant(variants: frozenset[str]) -> None:
    """The shared identity contract from #351/#352 is data, not a code list."""
    assert "vision" in variants
    assert "text" in variants
    # Tier suffixes are deliberately NOT capability variants — those still fold.
    assert "free" not in variants


def test_bundled_contract_is_derived_from_the_policy_file(variants: frozenset[str]) -> None:
    """The shipped resource is a projection of config, not a second list.

    The strict drift check (``scripts/generate_scorer_contract.py --check``,
    enforced in PR CI) regenerates this file; this test additionally pins the
    derived tokens, schema and source so a hand edit cannot sneak a divergent
    token past the scorer.
    """
    document = json.loads(CONTRACT.read_text(encoding="utf-8"))
    assert document["schema_version"] == CONTRACT_SCHEMA
    assert document["source"] == "config/nuri-lifecycle.json"
    assert document["capability_variants"] == sorted(variants)
    assert "none" not in document["capability_variants"]
    assert "" not in document["capability_variants"]


def test_scorer_source_keeps_no_second_variant_list() -> None:
    """The scorer must load the generated contract, not a hardcoded mirror."""
    source = Path(scorer.__file__).read_text(encoding="utf-8")
    assert "_LIFECYCLE_FALLBACK" not in source
    assert "capability_variants.json" in source


def test_variants_use_the_mounted_policy_when_present(monkeypatch, tmp_path: Path) -> None:
    monkeypatch.setenv("NURI_LIFECYCLE_POLICY", str(LIFECYCLE))
    assert _variants() == policy_tokens()


def test_variants_fall_back_to_bundled_contract_when_mount_absent(monkeypatch, tmp_path: Path) -> None:
    """The release image has no /config mount (#381 release gap): the generated
    resource is the contract, and it must equal the policy file's tokens."""
    monkeypatch.setenv("NURI_LIFECYCLE_POLICY", str(tmp_path / "absent.json"))
    assert _variants() == policy_tokens()


@pytest.mark.parametrize(
    "document",
    [
        {"capability_variants": [None, ""]},  # must not yield {"none"}
        {"capability_variants": []},
        {"capability_variants": "vision"},
        {"capability_variants": ["   "]},
        {"capability_variants": ["vision"], "schema_version": "wrong"},
        ["vision"],
        {"schema_version": POLICY_SCHEMA},
    ],
)
def test_malformed_policy_never_fabricates_tokens(monkeypatch, tmp_path: Path, document) -> None:
    """An invalid mounted policy is rejected wholesale and the generated
    contract is used instead — never a derived 'none'/'empty' token set."""
    path = tmp_path / "policy.json"
    path.write_text(json.dumps(document), encoding="utf-8")
    monkeypatch.setenv("NURI_LIFECYCLE_POLICY", str(path))
    assert _policy_tokens(document, POLICY_SCHEMA) is None
    assert _variants() == policy_tokens()
    assert "none" not in _variants()
    assert "" not in _variants()


def test_missing_capability_variants_key_is_rejected() -> None:
    assert _policy_tokens({"schema_version": POLICY_SCHEMA}, POLICY_SCHEMA) is None


# ---------------------------------------------------------------------------
# Identity resolution through the real candidate fields.
# ---------------------------------------------------------------------------


def test_upstream_base_spelling_never_resolves_a_variant() -> None:
    """Confirmed regression on 9e278f288: the provider's base-spelled upstream
    wire id resolved a variant candidate to the measured base profile."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.85, skill=0.95)
    # The exact tuple from the regression, via the real name extractor.
    candidate = offered("acme/large:vision", upstream="acme/large")
    assert names_of(candidate) == ("acme/large:vision", "acme/large:vision", "acme/large")
    assert _canonical_name(names_of(candidate), table) == ""
    assert _canonical_name(("acme/large:vision", "acme/large:vision", "acme/large"), {"acme/large"}) == ""
    capability, resolved = _candidate_capability(candidate, table)
    # No pool entry was borrowed: the candidate keeps its own id and the #197
    # cold-start profile, not the measured base's profile.
    assert resolved == "acme/large:vision"
    assert capability.model == "acme/large:vision"
    assert capability.difficulty_center != 0.85
    assert capability.capability != 0.95
    assert capability.skills == {}


def test_measured_variant_wins_over_base_spelled_upstream() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.20, skill=0.30)
    table["acme/large:vision"] = cap("acme/large:vision", center=0.90, skill=0.95)
    candidate = offered("acme/large:vision", upstream="acme/large")
    capability, canonical = _candidate_capability(candidate, table)
    assert canonical == "acme/large:vision"
    assert capability.difficulty_center == 0.90


@pytest.mark.parametrize("key", ["roster_id", "catalog_id", "upstream_id"])
def test_variant_declaration_on_any_field_blocks_base_inheritance(key: str) -> None:
    """Whichever id field declares the variant, the base cannot be inherited."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = offered("acme/large")
    candidate[key] = "acme/large:vision"
    assert _canonical_name(names_of(candidate), table) == ""


def test_alias_fields_with_differing_ids_resolve_the_variant() -> None:
    """Roster alias + catalog variant + arbitrary upstream spelling."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = offered("acme/large:vision", roster="large-alias", upstream="wire-x")
    assert names_of(candidate) == ("large-alias", "acme/large:vision", "wire-x")
    assert _canonical_name(names_of(candidate), table) == ""
    table["acme/large:vision"] = cap("acme/large:vision")
    assert _canonical_name(names_of(candidate), table) == "acme/large:vision"


def test_tier_suffix_still_folds_into_base() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = offered("acme/large:free", upstream="acme/large")
    assert _canonical_name(names_of(candidate), table) == "acme/large"
    # An exact tier-suffixed id still wins outright (existing #350 semantics).
    table["acme/large:free"] = cap("acme/large:free")
    assert _canonical_name(names_of(candidate), table) == "acme/large:free"


def test_compact_capability_spelling_matches_lifecycle() -> None:
    """``:multi-modal`` compacts to ``multimodal`` exactly as the lifecycle
    actor's ``compact``/``model_parts`` does — it must not fold to the base."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = offered("acme/large:multi-modal")
    assert _canonical_name(names_of(candidate), table) == ""
    table["acme/large:multimodal"] = cap("acme/large:multimodal")
    assert _canonical_name(names_of(candidate), table) == "acme/large:multimodal"


def test_tier_before_capability_resolves_measured_variant() -> None:
    """``:free:vision`` folds the tier tag and resolves the measured variant."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table["acme/large:vision"] = cap("acme/large:vision")
    assert _canonical_name(names_of(offered("acme/large:free:vision")), table) == "acme/large:vision"
    assert _canonical_name(names_of(offered("acme/large:vision:free")), table) == "acme/large:vision"
    assert _canonical_name(names_of(offered("acme/large:nitro:vision:free")), table) == "acme/large:vision"
    # Without a measured variant entry it must not skip past the variant.
    del table["acme/large:vision"]
    assert _canonical_name(names_of(offered("acme/large:free:vision")), table) == ""
    assert _canonical_name(names_of(offered("acme/large:vision:free")), table) == ""


def test_exact_variant_profile_wins_over_base() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.20, skill=0.50)
    table["acme/large:vision"] = cap("acme/large:vision", center=0.90, skill=0.95)
    capability, canonical = _candidate_capability(offered("acme/large:vision"), table)
    assert canonical == "acme/large:vision"
    assert capability.difficulty_center == 0.90


def test_disabled_base_does_not_disable_unmeasured_vision_variant() -> None:
    """#197 cold-start: a distinct variant must not be dropped with its base."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table.disabled.add("acme/large")
    candidate = offered("acme/large:vision", upstream="acme/large")
    configured_ids = table.keys() | table.disabled
    assert _canonical_name(names_of(candidate), configured_ids) not in table.disabled
    decision = score_candidates(
        0.5,
        extract_stage1({}),
        [candidate, offered("other/measured")],
        table=table,
    )
    assert "acme/large:vision" in decision.candidate_scores


def test_explicitly_disabled_variant_stays_disabled_with_differing_fields() -> None:
    """An explicit variant restriction holds even through alias/upstream ids."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table.disabled.add("acme/large:vision")
    candidate = offered("acme/large:vision", roster="large-alias", upstream="acme/large")
    configured_ids = table.keys() | table.disabled
    assert _canonical_name(names_of(candidate), configured_ids) == "acme/large:vision"
    decision = score_candidates(
        0.5,
        extract_stage1({}),
        [candidate, offered("other/measured")],
        table=table,
    )
    assert "acme/large:vision" not in decision.candidate_scores
    assert decision.selected_roster_id == "other/measured"


def test_disabled_variant_matches_compact_spelling() -> None:
    """Disabling ``:multimodal`` also disables the ``:multi-modal`` spelling."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table.disabled.add("acme/large:multimodal")
    candidate = offered("acme/large:multi-modal")
    configured_ids = table.keys() | table.disabled
    assert _canonical_name(names_of(candidate), configured_ids) == "acme/large:multimodal"


def test_different_build_never_inherits_base_profile() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    assert _canonical_name(("acme/large-v2:vision", "", ""), table) == ""
    assert _canonical_name(("acme/large-v2:free", "", ""), table) == ""
    # An undeclared suffix still folds, exactly as before #381.
    assert _canonical_name(("acme/large:vision-2", "", ""), table) == "acme/large"


def test_contradictory_variant_declarations_inherit_nothing() -> None:
    """Ids that disagree about the variant cannot borrow any profile."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table["acme/large:vision"] = cap("acme/large:vision")
    candidate = offered("acme/large:vision", upstream="acme/large:audio")
    assert _canonical_name(names_of(candidate), table) == ""


def test_scorer_normalisation_matches_lifecycle_model_parts() -> None:
    """The scorer's tag rule agrees with the lifecycle actor's ``model_parts``
    for catalog-shaped ids (vendor path + capability/tier suffixes)."""
    import sys

    sys.path.insert(0, str(REPO_ROOT / "scripts"))
    import nuri_model_lifecycle as actor

    tokens = actor.capability_tokens(actor.POLICY)
    for raw in (
        "acme/large",
        "acme/large:vision",
        "acme/large:multi-modal",
        "acme/large:multimodal",
        "acme/large:free",
        "acme/large:free:vision",
        "acme/large:vision:free",
        "acme/large:nitro:vision",
        "acme/large:vision:audio",
        "accounts/example/models/acme/large:vision",
    ):
        base, kept = actor.model_parts(raw, tokens)
        expected = (base, tuple(_compact(tag) for tag in kept.split(":") if tag))
        assert scorer._name_parts(raw, frozenset(tokens)) == expected, raw


def test_pool_file_fixture_regression(tmp_path: Path) -> None:
    """Disabled-base + enabled-variant through the real YAML/JSON loader."""
    models = {
        "acme/large": {"enabled": False},
        "acme/large:vision": {
            "provider": "openrouter",
            "capability": 0.7,
            "input_usd": 1,
            "output_usd": 1,
        },
    }
    path = tmp_path / "models.json"
    path.write_text(json.dumps({"models": models}), encoding="utf-8")
    table = load_capability_table(path)
    decision = score_candidates(
        0.5, extract_stage1({}), [offered("acme/large:vision")], table=table
    )
    assert decision.selected_roster_id == "acme/large:vision"


# ---------------------------------------------------------------------------
# Offline replay (#377 style): the REAL scoring pipeline runs twice on
# identical inputs — once with the pre-#381 resolver (the exact function from
# base commit 96534d2b1) and once with the fixed resolver — and the actual
# winners and per-candidate scores are compared.
# ---------------------------------------------------------------------------


def _legacy_canonical(names, table):
    """The pre-#381 rule from base 96534d2b1, the replay's pinned baseline."""
    for name in names:
        if name in table:
            return name
    for name in names:
        base = name.split(":", 1)[0]
        if base in table:
            return base
    return ""


def _replay_pool() -> CapabilityTable:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.20, skill=0.30, price=0.20)
    table["acme/large:text"] = cap("acme/large:text", center=0.20, skill=0.30, price=0.20)
    table["other/frontier"] = cap("other/frontier", center=0.90, skill=0.95, price=4.0)
    table["other/mid"] = cap("other/mid", center=0.55, skill=0.70, price=1.0)
    return table


def _replay_candidates() -> list[dict[str, object]]:
    """Identical inputs for both runs; the vision variant's upstream wire id is
    the base spelling, as a provider binding would send it."""
    return [
        offered("acme/large:vision", price=0.20, upstream="acme/large"),
        offered("other/frontier", price=4.0, upstream="other/frontier-wire"),
        offered("other/mid", price=1.0, upstream="other/mid-wire"),
    ]


def _replay_scenarios() -> dict[str, dict[str, object]]:
    return {
        "hard_coding_turn": {
            "difficulty": 0.9,
            "request": {"latest_user_text": "refactor this distributed lock"},
        },
        "easy_greeting": {"difficulty": 0.1, "request": {}},
        "mid_tool_turn": {
            "difficulty": 0.5,
            "request": {"tools": [{"name": "read"}, {"name": "edit"}]},
        },
    }


def _run(scenario, table, candidates):
    features = extract_stage1(scenario["request"])
    return score_candidates(
        float(scenario["difficulty"]), features, candidates, table=table
    )


# The replayed winners, measured on this branch (synthetic inputs only).
# Since #534 the conservative cold-start prior covers the `medium` band too,
# so the unmeasured variant no longer wins `mid_tool_turn` from the measured
# pool: it is capped below the measured winner there and only a `low` turn
# stays open to it. Both runs still score the variant under its own id.
REPLAY_WINNERS = {
    "hard_coding_turn": ("other/frontier", "other/frontier"),
    "easy_greeting": ("other/frontier", "other/frontier"),
    "mid_tool_turn": ("other/mid", "other/mid"),
}


def replay_report(monkeypatch) -> list[dict[str, object]]:
    """Score every scenario twice on identical inputs and record the winners.

    The "before" run uses the pre-#381 resolver from base commit 96534d2b1
    (pinned below); the "after" run uses the fixed resolver. Both runs go
    through the real scoring pipeline, so the recorded winners are what the
    router would have picked.
    """
    table = _replay_pool()
    rows = []
    for name, scenario in _replay_scenarios().items():
        monkeypatch.setattr(scorer, "_canonical_name", _legacy_canonical)
        legacy = _run(scenario, table, _replay_candidates())
        monkeypatch.undo()
        fixed = _run(scenario, table, _replay_candidates())
        rows.append(
            {
                "scenario": name,
                "before_winner": legacy.selected_roster_id,
                "before_scores": dict(sorted(legacy.candidate_scores.items())),
                "before_variant_profile": _legacy_canonical(
                    names_of(_replay_candidates()[0]), table
                ),
                "after_winner": fixed.selected_roster_id,
                "after_scores": dict(sorted(fixed.candidate_scores.items())),
            }
        )
    return rows


def test_offline_replay_before_after_winners(monkeypatch) -> None:
    """The replay must show the resolver's effect on scores, not just names."""
    rows = replay_report(monkeypatch)
    assert [row["scenario"] for row in rows] == list(REPLAY_WINNERS)
    for row in rows:
        expected_before, expected_after = REPLAY_WINNERS[row["scenario"]]
        # Before: the variant was scored AS the measured base.
        assert row["before_variant_profile"] == "acme/large"
        assert row["before_winner"] == expected_before
        assert row["after_winner"] == expected_after
        # After: the unmeasured variant never reports as its base and is still
        # ranked under its own roster id (cold start, not dropped).
        assert "acme/large:vision" in row["after_scores"]
        assert row["after_scores"]["acme/large:vision"] != row["before_scores"]["acme/large:vision"]
    assert [row["scenario"] for row in rows if row["before_winner"] != row["after_winner"]] == []
    mid = next(row for row in rows if row["scenario"] == "mid_tool_turn")
    # #534: on a medium turn the newcomer's own score is capped below the
    # measured winner's, and it never wins on price or throughput.
    assert mid["after_scores"]["acme/large:vision"] < mid["after_scores"]["other/mid"]
    assert mid["after_scores"]["acme/large:vision"] > mid["before_scores"]["acme/large:vision"]
    for row in rows:
        print(
            f"{row['scenario']}: before winner={row['before_winner']} "
            f"scores={row['before_scores']} | after winner={row['after_winner']} "
            f"scores={row['after_scores']}"
        )
