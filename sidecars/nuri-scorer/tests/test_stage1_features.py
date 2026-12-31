"""Stage 1 feature extraction contract for precomputed inputs.

``extract_stage1`` serves two callers: the live scorer, which always supplies
``conversation_messages``, and the offline training/export pipeline
(``training/export_training_data.py``), whose rows carry a precomputed
``consecutive_tool_errors`` and no messages at all. The precomputed value must
survive extraction, otherwise the Stage 1 escalation rule is silently disabled
on every exported training row.
"""

from __future__ import annotations

from stage1 import ESCALATION_MODEL, NUMERIC_FEATURE_NAMES, deterministic_rule, extract_stage1


def _stage1_index(name: str) -> int:
    return NUMERIC_FEATURE_NAMES.index(name)


def test_precomputed_consecutive_tool_errors_survive_without_messages() -> None:
    features = extract_stage1({"consecutive_tool_errors": 3, "estimated_input_tokens": 10})
    assert features.consecutive_tool_errors == 3
    assert features.numeric_features()[_stage1_index("consecutive_tool_errors")] == 3.0
    rule = deterministic_rule({"consecutive_tool_errors": 3}, features)
    assert rule is not None and rule.target_model == ESCALATION_MODEL


def test_precomputed_consecutive_tool_errors_feed_the_numeric_matrix() -> None:
    features = extract_stage1({"consecutive_tool_errors": 7})
    numeric = features.numeric_features()
    assert numeric[_stage1_index("consecutive_tool_errors")] == 7.0


def test_live_messages_take_precedence_over_the_precomputed_field() -> None:
    """The serving path derives the streak from the actual conversation."""
    request = {
        "consecutive_tool_errors": 9,
        "conversation_messages": [
            {"role": "tool", "tool_results": [{"is_error": True, "text": "failed"}]},
            {"role": "assistant", "text": "retrying"},
            {"role": "tool", "tool_results": [{"is_error": False, "text": "ok"}]},
        ],
    }
    assert extract_stage1(request).consecutive_tool_errors == 0


def test_empty_message_list_falls_back_to_the_precomputed_field() -> None:
    # ``or []`` yields an empty list for None; an empty list still means "no messages".
    assert extract_stage1({"consecutive_tool_errors": 2, "conversation_messages": None}).consecutive_tool_errors == 2
    assert extract_stage1({"consecutive_tool_errors": 2, "conversation_messages": []}).consecutive_tool_errors == 2


def test_missing_or_invalid_precomputed_value_defaults_to_zero() -> None:
    for value in (None, "abc", -4, True):
        assert extract_stage1({"consecutive_tool_errors": value}).consecutive_tool_errors == 0
    assert extract_stage1({}).consecutive_tool_errors == 0
