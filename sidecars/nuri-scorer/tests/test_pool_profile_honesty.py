"""Pool-profile honesty for unmeasured newcomers (#615, #387).

`synthetic/inkling-2-mini` entered the pool as a copy of a disabled sibling:
perfect (`1.0`) domain skills next to a 0.67 overall win rate and no
`measured_samples`. The thin-sample guard keys on `measured_samples`, so it
cannot set such an entry aside, and with the Stage-2 difficulty signal
compressed near 0.45 a `difficulty_center` of 0.38 is a near-perfect fit on
every turn.

These tests pin the data, not the scorer: a pool entry's domain skills may
not claim more than its own only measured aggregate, and the high Go tasks
must not route to the clone on the scorer's own difficulty signal, with and
without the small caller cap that starves the CapReasoning routes.
"""

from __future__ import annotations

import json
import math
from pathlib import Path

import pytest

from artifacts import load_artifact
from capability_table import ModelCapability, load_capability_table
from scorer import REASON_STAGE1, REASON_STAGE2, NuriScorer
from stage1 import deterministic_rule, extract_stage1

ROOT = Path(__file__).resolve().parents[3]
POOL_FILE = ROOT / "config" / "nuri-models.yaml"
GO_TASKS = ROOT / "bench" / "nuri" / "go_tasks" / "prompts.jsonl"
CLONE = "synthetic/inkling-2-mini"
HIGH_GO_TASKS = ("go-004", "go-007", "go-008")
# A title/summary/compaction-style auxiliary turn: `max_tokens` this small
# starves every CapReasoning route (`expected + REASONING_RESERVE_TOKENS`).
AUXILIARY_MAX_TOKENS = 256
# Go classifies routes (`EndpointPlanForBinding`, `CapReasoning`); the scorer
# only reads the facts, so the tests supply them the way Go would for the
# package routes whose reasoning the caller's cap can starve.
CAP_REASONING = frozenset(
    {
        "z-ai/glm-5.4",
        "qwen/qwen4-max",
        "moonshotai/kimi-k3.1",
        "deepseek/deepseek-v4.1-flash",
    }
)
INCLUDED_SUBSCRIPTION = CAP_REASONING


def configured_table() -> dict[str, ModelCapability]:
    return load_capability_table(POOL_FILE)


def test_clone_skills_do_not_exceed_its_only_measured_aggregate() -> None:
    entry = configured_table()[CLONE]
    assert entry.measured_samples is None, "replace the prior with graded values"
    assert entry.overall_win_rate is not None
    for domain, skill in entry.skills.items():
        if domain == "overall_win_rate" or skill is None:
            continue
        assert skill <= entry.overall_win_rate, f"{CLONE}.{domain}"


def go_task(task_id: str) -> dict[str, object]:
    for line in GO_TASKS.read_text(encoding="utf-8").splitlines():
        record = json.loads(line)
        if record["id"] == task_id:
            return record
    raise AssertionError(f"{task_id} missing from {GO_TASKS}")


def capped_request(record: dict[str, object]) -> dict[str, object]:
    """The request shape Go forwards for a live turn with a small cap."""
    messages = record["messages"]
    transcript = "\n".join(str(message["content"]) for message in messages)
    return {
        "prompt_text": transcript,
        "latest_user_text": [m["content"] for m in messages if m["role"] == "user"][-1],
        "conversation_messages": [
            {"role": m["role"], "text": m["content"]} for m in messages
        ],
        "has_tools": bool(record.get("has_tools")),
        "turn_index": int(record.get("turn_index") or 1),
        "estimated_input_tokens": max(1, math.ceil(len(transcript) / 4)),
        "routing_knobs": {
            "expected_output_tokens": AUXILIARY_MAX_TOKENS,
            "max_tokens": AUXILIARY_MAX_TOKENS,
        },
        "candidates": [
            {
                "roster_id": model,
                "catalog_id": model,
                "provider": capability.provider,
                "capabilities": {
                    "tier": capability.tier,
                    "supports_images": True,
                    "supports_reasoning": model in CAP_REASONING,
                },
                "endpoint_plan": (
                    "included_subscription" if model in INCLUDED_SUBSCRIPTION else ""
                ),
            }
            for model, capability in configured_table().items()
        ],
    }


def uncapped_request(record: dict[str, object]) -> dict[str, object]:
    """The `bench/nuri/pref_ab.py` replay shape: bare candidates, no cap."""
    request = capped_request(record)
    for candidate in request["candidates"]:  # type: ignore[union-attr]
        del candidate["capabilities"]
        del candidate["endpoint_plan"]
    del request["routing_knobs"]
    return request


def decide(task_id: str, *, capped: bool):
    request = capped_request(go_task(task_id)) if capped else uncapped_request(go_task(task_id))
    features = extract_stage1(request)
    service = NuriScorer(load_artifact(), table=configured_table())
    rule = deterministic_rule(request, features)
    if rule is not None:
        return service._decision(request, features, rule.difficulty, REASON_STAGE1, rule.target_model)
    difficulty = service.xgb.predict_difficulty(None, features)
    assert difficulty < 0.70, "the Stage-2 signal is compressed; that is #615"
    return service._decision(request, features, difficulty, REASON_STAGE2)


@pytest.mark.parametrize("task_id", HIGH_GO_TASKS)
@pytest.mark.parametrize("capped", [False, True], ids=["uncapped", "capped"])
def test_high_go_task_does_not_route_to_the_unmeasured_clone(
    task_id: str, capped: bool
) -> None:
    decision = decide(task_id, capped=capped)
    assert decision.model != CLONE
    table = configured_table()
    assert table[decision.model].skills["coding"] >= table[CLONE].skills["coding"]
