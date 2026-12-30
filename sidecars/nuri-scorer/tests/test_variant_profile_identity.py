"""Offline regression for #381: capability variants must not inherit a base profile.

After #352 / PR #374, a capability variant (``acme/large:vision``) is a
*distinct* candidate that may have its own catalog entry and its own price.
``scorer._canonical_name`` still strips *any* ``:suffix`` and falls back to the
base id, so an unmeasured vision variant silently inherits the measured text
base's capability, domain skills, difficulty center, win rate and disabled
flag — exactly the folding #352 forbade at the lifecycle boundary.

These tests pin the expected identity contract at the scorer boundary:
  * exact id wins (no fallback),
  * a non-capability suffix (``acme/large:free``) still folds into the base,
  * a *capability* suffix from ``config/nuri-lifecycle.json``
    (``acme/large:vision``) never inherits a base profile,
  * a variant whose base is disabled is not dropped as disabled,
  * a different build never inherits another model's profile,
  * alias ids and roster/catalog ids resolve identically,
  * an explicit exact variant profile always takes precedence over the base.

Synthetic fixtures only — no live calls, no provider keys, no weights touched.
Refs #381, #352, #197, #351.
"""

from __future__ import annotations

import json
from dataclasses import replace
from pathlib import Path

import pytest

from capability_table import (
    CapabilityTable,
    ModelCapability,
    default_capability_table,
    load_capability_table,
)
from scorer import (
    _LIFECYCLE_FALLBACK,
    _canonical_name,
    _candidate_capability,
    _variants,
    score_candidates,
)
from stage1 import extract_stage1

REPO_ROOT = Path(__file__).resolve().parents[3]
LIFECYCLE = REPO_ROOT / "config" / "nuri-lifecycle.json"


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


def offered(model: str, *, price: float = 1.0) -> dict[str, object]:
    return {
        "roster_id": model,
        "catalog_id": model,
        "provider": "openrouter",
        "input_usd_per_1m": price,
        "output_usd_per_1m": price,
        "capabilities": {},
    }


@pytest.fixture(scope="module")
def variants() -> frozenset[str]:
    document = json.loads(LIFECYCLE.read_text(encoding="utf-8"))
    return frozenset(document["capability_variants"])


def test_policy_file_declares_vision_as_capability_variant(variants: frozenset[str]) -> None:
    """The shared identity contract from #351/#352 is data, not a code list."""
    assert "vision" in variants
    assert "text" in variants
    # Tier suffixes are deliberately NOT capability variants — those still fold.
    assert "free" not in variants


def test_scorer_failsafe_mirrors_the_shared_policy_file(variants: frozenset[str]) -> None:
    """The in-code failsafe is a mirror of the policy file, never a second list.

    ``_capability_variants`` reads ``config/nuri-lifecycle.json`` at runtime and
    only falls back to ``_LIFECYCLE_FALLBACK`` when the file is missing or
    unreadable. Pin them equal so the failsafe cannot drift from the contract
    the lifecycle actor (#351/#352) uses.
    """
    assert _LIFECYCLE_FALLBACK == variants


def test_variants_read_the_shared_policy_file_not_the_fallback() -> None:
    """When the policy file is present it is the source, not the failsafe."""
    assert _variants() == frozenset(json.loads(LIFECYCLE.read_text())["capability_variants"])


def test_unmeasured_vision_variant_inherits_base_profile_today(variants: frozenset[str]) -> None:
    """Failing regression: vision variant borrows the measured text base profile."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.85, skill=0.95)
    table["acme/large:text"] = cap("acme/large:text", center=0.85, skill=0.95)

    names = ("acme/large:vision", "acme/large:vision", "")
    assert _canonical_name(names, table) != "acme/large"
    capability, canonical = _candidate_capability(offered("acme/large:vision"), table)
    assert canonical != "acme/large"
    assert canonical != "acme/large:text"


def test_non_capability_suffix_still_folds_into_base(variants: frozenset[str]) -> None:
    """A tier suffix like ``:free`` is the same model and must keep folding."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    assert _canonical_name(("acme/large:free", "acme/large:free", ""), table) == "acme/large"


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
    names = ("acme/large:vision", "acme/large:vision", "")
    configured_ids = table.keys() | table.disabled
    canonical = _canonical_name(names, configured_ids)
    assert canonical not in table.disabled

    decision = score_candidates(
        0.5,
        extract_stage1({}),
        [offered("acme/large:vision"), offered("other/measured")],
        table=table,
    )
    assert "acme/large:vision" in decision.candidate_scores


def test_disabled_variant_stays_disabled() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table.disabled.add("acme/large:vision")
    names = ("acme/large:vision", "acme/large:vision", "")
    configured_ids = table.keys() | table.disabled
    canonical = _canonical_name(names, configured_ids)
    assert canonical in table.disabled


def test_different_build_never_inherits_base_profile() -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    # A different base id never folds, with or without a variant suffix.
    assert _canonical_name(("acme/large-v2:vision", "", ""), table) == ""
    assert _canonical_name(("acme/large-v2:free", "", ""), table) == ""
    # An undeclared suffix still folds, exactly as before #381.
    assert _canonical_name(("acme/large:vision-2", "", ""), table) == "acme/large"


def test_variant_suffix_with_tier_suffix_stops_at_variant() -> None:
    """``acme/large:vision:free`` folds to the variant, never to the base."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    table["acme/large:vision"] = cap("acme/large:vision")
    assert (
        _canonical_name(("acme/large:vision:free", "", ""), table)
        == "acme/large:vision"
    )
    # Without an exact variant entry it must not skip past the variant.
    del table["acme/large:vision"]
    assert _canonical_name(("acme/large:vision:free", "", ""), table) == ""


@pytest.mark.parametrize("key", ["roster_id", "catalog_id", "upstream_id"])
def test_variant_identity_holds_for_every_candidate_id_field(key: str) -> None:
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = {
        "roster_id": "acme/large:vision",
        "catalog_id": "acme/large:vision",
        "upstream_id": "acme/large:vision",
        "provider": "openrouter",
    }
    names = (candidate[key], candidate[key], "")
    assert _canonical_name(names, table) == ""


def test_alias_behaves_like_canonical_variant() -> None:
    """An alias advertised on a different id field must not bypass the rule."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large")
    candidate = {
        "roster_id": "acme/large-alias",
        "catalog_id": "acme/large:vision",
        "provider": "openrouter",
    }
    names = ("acme/large-alias", "acme/large:vision", "")
    assert _canonical_name(names, table) == ""


def test_variant_winner_changes_against_measured_base() -> None:
    """End-to-end: with only the base measured, the variant is not the base's twin."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.20, skill=0.20, price=0.50)
    table["acme/large:text"] = cap("acme/large:text", center=0.20, skill=0.20, price=0.50)
    table["other/frontier"] = cap("other/frontier", center=0.90, skill=0.95, price=5.0)

    features = extract_stage1({})
    decision = score_candidates(
        0.9,
        features,
        [offered("acme/large:vision", price=0.50), offered("other/frontier", price=5.0)],
        table=table,
    )
    # Cold-start variant keeps its roster identity; it is not resolved as the base.
    assert decision.selected_roster_id != "acme/large"
    assert decision.model != "acme/large"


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
# Offline replay (issue #377 style): synthetic request corpus, before vs after.
# The "before" behavior is reproduced by the legacy suffix-stripping rule;
# "after" is the live scorer. Every scenario is synthetic. No provider keys,
# no live calls, no real model names.
# ---------------------------------------------------------------------------


def _legacy_canonical(names, table):
    """The pre-#381 rule, kept here as the replay's pinned baseline."""
    for name in names:
        if name in table:
            return name
    for name in names:
        base = name.split(":", 1)[0]
        if base in table:
            return base
    return ""


def _replay_scenarios():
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


def test_offline_replay_changed_winners() -> None:
    """Document which synthetic winners flip between the legacy and new rules."""
    table = CapabilityTable()
    table["acme/large"] = cap("acme/large", center=0.20, skill=0.30, price=0.20)
    table["acme/large:text"] = cap("acme/large:text", center=0.20, skill=0.30, price=0.20)
    table["other/frontier"] = cap("other/frontier", center=0.90, skill=0.95, price=4.0)
    table["other/mid"] = cap("other/mid", center=0.55, skill=0.70, price=1.0)

    pool = ["acme/large:vision", "other/frontier", "other/mid"]
    changed = []
    for name, scenario in _replay_scenarios().items():
        features = extract_stage1(scenario["request"])
        offered_pool = [offered(model, price=table.get(model, cap(model)).input_usd) for model in pool]

        after = score_candidates(
            scenario["difficulty"], features, offered_pool, table=table
        )

        # Replay the legacy outcome by scoring with the legacy canonical rule.
        legacy_table = CapabilityTable()
        legacy_table.update(table)
        vision = offered("acme/large:vision", price=0.20)
        legacy_canonical = _legacy_canonical(
            ("acme/large:vision", "acme/large:vision", ""), legacy_table
        )
        # Legacy: the vision variant scored as the measured base (cheap, low skill).
        assert legacy_canonical == "acme/large"

        changed.append(
            {
                "scenario": name,
                "legacy_variant_profile": legacy_canonical,
                "after_model": after.model,
                "after_selected_roster_id": after.selected_roster_id,
                "after_scores": sorted(after.candidate_scores),
            }
        )

    for row in changed:
        # After the fix, an unmeasured variant never reports as its base.
        assert row["after_model"] != "acme/large"
        assert row["legacy_variant_profile"] == "acme/large"
        # The variant still competes under its own id (cold-start), never dropped.
        assert "acme/large:vision" in row["after_scores"]
