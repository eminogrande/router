#!/usr/bin/env python3
"""Repeatable offline task-fit regression through the real Nuri scorer.

Synthetic requests are ranked by ``score_candidates`` with the shipped routing
preferences; their difficulty and expected domain describe the authored task,
not a lookup table of desired winners.  Each task also has an independent
outcome table (observed quality and response latency per model).  That table
is used only after ranking, so it cannot steer the scorer's choice.

The report measures first choice, fallback after that choice fails, recovery
after restoring the full roster, quality and speed separately.  It has no
traffic-share target: skew to a capable model is not a failure by itself.
Diagnostic rows expose classifier-caused and scorer-caused disagreements.
They are included in every replay but do not gate the healthy-task checks.
Offline choices are not live service observations; actual serving identity is
reported as unknown because no trusted response metadata is produced here.

Run with the scorer environment, from the repository root:

    sidecars/nuri-scorer/.venv/bin/python bench/nuri/task_fit.py
    sidecars/nuri-scorer/.venv/bin/python -m unittest \
      bench/nuri/tests/test_task_fit.py -v

No provider, embedder or router calls are made.  The frozen task prompt and
outcome tables never enter ``score_candidates`` except as request features.
"""

from __future__ import annotations

import json
import statistics
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Mapping, Sequence

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
SCORER = ROOT / "sidecars" / "nuri-scorer"
for path in (HERE, SCORER):
    if str(path) not in sys.path:
        sys.path.insert(0, str(path))

from capability_table import (  # noqa: E402
    ModelCapability,
    RoutingPrefs,
    load_routing_prefs,
)
from scorer import classify_task_domain, score_candidates  # noqa: E402
from stage1 import extract_stage1  # noqa: E402

CONFIG = ROOT / "config" / "nuri-models.yaml"

QUICK = "synthetic/quick"
CODER = "synthetic/coder"
REASONER = "synthetic/reasoner"
TOOLER = "synthetic/tooler"
MODEL_IDS = (QUICK, CODER, REASONER, TOOLER)

# These priors are inputs to ranking, not its evaluation.  Their independently
# authored task outcomes are below; evaluation never reuses score,
# difficulty-fit or capability as its quality answer.
_PROFILES: Mapping[str, Mapping[str, Any]] = {
    QUICK: {
        "provider": "synthetic-routes-a",
        "capability": 0.72,
        "difficulty_center": 0.18,
        "speed_score": 0.95,
        "input_usd": 0.05,
        "output_usd": 0.10,
        "skills": {"coding": 0.97, "reasoning": 0.45, "tools": 0.45, "general": 0.90},
    },
    CODER: {
        "provider": "synthetic-routes-b",
        "capability": 0.84,
        "difficulty_center": 0.50,
        "speed_score": 0.68,
        "input_usd": 0.50,
        "output_usd": 1.50,
        "skills": {"coding": 0.93, "reasoning": 0.65, "tools": 0.55, "general": 0.75},
    },
    REASONER: {
        "provider": "synthetic-routes-c",
        "capability": 0.95,
        "difficulty_center": 0.90,
        "speed_score": 0.32,
        "input_usd": 2.00,
        "output_usd": 8.00,
        "skills": {"coding": 0.72, "reasoning": 0.98, "tools": 0.75, "general": 0.65},
    },
    TOOLER: {
        "provider": "synthetic-routes-d",
        "capability": 0.93,
        "difficulty_center": 0.80,
        "speed_score": 0.45,
        "input_usd": 1.50,
        "output_usd": 6.00,
        "skills": {"coding": 0.78, "reasoning": 0.72, "tools": 0.99, "general": 0.60},
    },
}


@dataclass(frozen=True)
class Task:
    """Input visible to the scorer, plus labels kept outside ranking."""

    task_id: str
    category: str
    difficulty: float
    expected_domain: str
    request: Mapping[str, Any]
    # The easy/mid/hard mix uses these core rows for task-fit checks.
    core: bool = True
    effect: str = ""


# Authored per-task observations, independent of the scorer's utility formula:
# task -> model -> (graded quality in [0,1], observed response latency in ms).
# The small model really is best on easy edits, not on difficult work.  The two
# diagnostic tasks deliberately retain a classifier effect and a scoring miss.
_OUTCOMES: Mapping[str, Mapping[str, tuple[float, int]]] = {
    "easy-edit": {
        QUICK: (0.98, 130), CODER: (0.90, 650), REASONER: (0.55, 1900), TOOLER: (0.58, 1300),
    },
    "medium-coding": {
        QUICK: (0.62, 150), CODER: (0.96, 680), REASONER: (0.74, 1900), TOOLER: (0.70, 1250),
    },
    "medium-diagnosis": {
        QUICK: (0.45, 160), CODER: (0.94, 760), REASONER: (0.72, 1850), TOOLER: (0.68, 1300),
    },
    "hard-reasoning": {
        QUICK: (0.18, 140), CODER: (0.55, 720), REASONER: (0.97, 2100), TOOLER: (0.70, 1250),
    },
    "hard-security": {
        QUICK: (0.16, 145), CODER: (0.50, 800), REASONER: (0.96, 2300), TOOLER: (0.68, 1400),
    },
    "hard-tool-build": {
        QUICK: (0.20, 180), CODER: (0.65, 730), REASONER: (0.74, 2000), TOOLER: (0.95, 1150),
    },
    "hard-tool-race": {
        QUICK: (0.22, 160), CODER: (0.68, 800), REASONER: (0.72, 1900), TOOLER: (0.94, 1200),
    },
    "tools-available-coding": {
        QUICK: (0.62, 150), CODER: (0.96, 680), REASONER: (0.74, 1900), TOOLER: (0.60, 1250),
    },
    "scoring-gap": {
        QUICK: (0.98, 150), CODER: (0.96, 680), REASONER: (0.74, 1900), TOOLER: (0.70, 1250),
    },
}


def synthetic_table() -> dict[str, ModelCapability]:
    """Build every model through the production ModelCapability representation."""
    return {
        model: ModelCapability(
            model=model,
            provider=str(raw["provider"]),
            tier="synthetic",
            capability=float(raw["capability"]),
            input_usd=float(raw["input_usd"]),
            output_usd=float(raw["output_usd"]),
            difficulty_center=float(raw["difficulty_center"]),
            skills=dict(raw["skills"]),
            overall_win_rate=0.8,
            speed_score=float(raw["speed_score"]),
        )
        for model, raw in _PROFILES.items()
    }


def candidates(
    table: Mapping[str, ModelCapability],
    models: Sequence[str] | None = None,
) -> list[dict[str, Any]]:
    """Offer exactly the indicated routes, with no scorer-side exclusions."""
    return [
        {
            "roster_id": model,
            "catalog_id": model,
            "provider": table[model].provider,
            "capabilities": {},
        }
        for model in (models or MODEL_IDS)
    ]


def synthetic_tasks() -> list[Task]:
    """Fixed easy/medium/hard mix, then two explicitly diagnostic tasks."""
    coding_request = {
        "latest_user_text": "Fix the nil map panic in this Go cache Put method without changing the exported API.",
        "estimated_input_tokens": 100,
    }

    def request(text: str, **extra: Any) -> dict[str, Any]:
        return {
            "prompt_text": text,
            "latest_user_text": text,
            "estimated_input_tokens": 100,
            **extra,
        }

    return [
        Task(
            "easy-edit",
            "easy_edit",
            0.15,
            "coding",
            request("Rename the variable `tmp` to `trimmed` and add a doc comment to this Go function."),
        ),
        Task("medium-coding", "medium_coding", 0.55, "coding", coding_request),
        Task(
            "medium-diagnosis",
            "medium_diagnosis",
            0.60,
            "coding",
            request("Debug the failing Go test and fix a nil map panic without changing the exported API."),
        ),
        Task(
            "hard-reasoning",
            "hard_reasoning",
            0.90,
            "reasoning",
            request("Design a distributed worker pool and analyze backpressure and shutdown tradeoffs."),
        ),
        Task(
            "hard-security",
            "hard_reasoning",
            0.85,
            "reasoning",
            request("Security audit this authentication flow: analyze token rotation and replay resistance."),
        ),
        Task(
            "hard-tool-build",
            "hard_tools",
            0.85,
            "tools",
            request(
                "Get the Go build green after the generics change.",
                has_tools=True,
                conversation_messages=[
                    {"role": "tool", "text": "tool error: cannot use []T as []any"},
                    {"role": "tool", "text": "tool error: type argument list cannot be inferred"},
                ],
            ),
        ),
        Task(
            "hard-tool-race",
            "hard_tools",
            0.80,
            "tools",
            request(
                "Repair the Go index after the observed failing tool runs.",
                has_tools=True,
                conversation_messages=[
                    {"role": "tool", "text": "tool error: race detected in idx.byID"},
                    {"role": "tool", "text": "tool error: race still reported"},
                ],
            ),
        ),
        Task(
            "tools-available-coding",
            "medium_coding_tools_available",
            0.55,
            "coding",
            {**coding_request, "tools": [{"name": "shell"}]},
            core=False,
            effect="classifier",
        ),
        Task(
            "scoring-gap",
            "medium_coding_scoring_gap",
            0.55,
            "coding",
            coding_request,
            core=False,
            effect="scoring",
        ),
    ]


def routing_prefs() -> RoutingPrefs:
    """Use the shipped preferences; this harness overrides no weights."""
    return load_routing_prefs(CONFIG)


def observed(task: Task, model: str) -> dict[str, Any]:
    quality, latency_ms = _OUTCOMES[task.task_id][model]
    return {"model": model, "quality": quality, "latency_ms": latency_ms}


def choose(
    task: Task,
    table: Mapping[str, ModelCapability],
    offered: Sequence[Mapping[str, Any]],
    routing: RoutingPrefs,
    domain: str | None = None,
):
    """Call the real scorer with the request's classifier output by default.

    Synthetic difficulty is held fixed per task.  Stage-1 extraction and the
    domain classifier remain real; no scorer score or expected winner is
    injected into ranking.
    """
    features = extract_stage1(task.request)
    classified = classify_task_domain(task.request, features)
    return score_candidates(
        task.difficulty,
        features,
        offered,
        table=table,
        task_domain=domain or classified,
        routing=routing,
    )


def _observed_for(
    task: Task,
    model: str,
    scored_provider: str,
) -> dict[str, Any]:
    return {**observed(task, model), "scorer_provider": scored_provider}


def _quality_gap(task: Task, model: str) -> float:
    best = max(row[0] for row in _OUTCOMES[task.task_id].values())
    return max(0.0, best - _OUTCOMES[task.task_id][model][0])


def replay_task(
    task: Task,
    table: Mapping[str, ModelCapability],
    offered: Sequence[Mapping[str, Any]] | None = None,
    routing: RoutingPrefs | None = None,
) -> dict[str, Any]:
    """Measure first choice, fallback, and post-outage recovery for one task."""
    routing = routing or routing_prefs()
    offered = list(offered) if offered is not None else candidates(table)
    features = extract_stage1(task.request)
    classified = classify_task_domain(task.request, features)
    first_decision = choose(task, table, offered, routing)
    first = _observed_for(task, first_decision.model, first_decision.provider)

    # Stop using the failed route only in this task-local replay.  This models
    # fallback ranking, not Go's serving eligibility or the never-stop walk.
    remaining = [row for row in offered if row["roster_id"] != first_decision.model]
    fallback_decision = choose(task, table, remaining, routing) if remaining else None
    fallback = (
        _observed_for(task, fallback_decision.model, fallback_decision.provider)
        if fallback_decision is not None
        else None
    )

    # Restore the exact full roster after the outage.  The specialist decision
    # must be recoverable; task order and unavailable history do not persist.
    recovered = choose(task, table, offered, routing)
    oracle_domain = choose(task, table, offered, routing, task.expected_domain)
    expected_scores = sorted(
        _OUTCOMES[task.task_id].items(),
        key=lambda row: (-row[1][0], row[0]),
    )
    best_model = expected_scores[0][0]
    best_quality = expected_scores[0][1][0]

    return {
        "task_id": task.task_id,
        "category": task.category,
        "core": task.core,
        "expected_domain": task.expected_domain,
        "classified_domain": classified,
        "classifier_error": classified != task.expected_domain,
        "first_choice": first,
        "fallback": fallback,
        "fallback_completed": fallback is not None,
        "recovered_model": recovered.model,
        "recovered": recovered.model == first_decision.model,
        "correct_domain_choice": _observed_for(task, oracle_domain.model, oracle_domain.provider),
        "choice_changed_by_classifier": oracle_domain.model != first_decision.model,
        "best_observed_model": best_model,
        "best_observed_quality": best_quality,
        "scoring_miss": _quality_gap(task, oracle_domain.model) > 0.0,
        "effect": task.effect,
    }


def _mean(values: Sequence[float]) -> float:
    return statistics.fmean(values) if values else 0.0


def _mean_latency(rows: Sequence[Mapping[str, Any]], key: str) -> float:
    observed_rows = [row[key] for row in rows if row[key] is not None]
    return _mean([float(row["latency_ms"]) for row in observed_rows])


def summarize(rows: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    """Keep quality and speed separate for first choice and fallback."""
    core = [row for row in rows if row["core"]]
    hard = [row for row in core if row["expected_domain"] in {"reasoning", "tools"}]
    return {
        "first_choice": {
            "mean_quality": _mean([row["first_choice"]["quality"] for row in core]),
            "hard_mean_quality": _mean([row["first_choice"]["quality"] for row in hard]),
            "mean_latency_ms": _mean_latency(core, "first_choice"),
        },
        "fallback": {
            "completion_rate": sum(row["fallback_completed"] for row in core) / len(core) if core else 0.0,
            "hard_mean_quality": _mean([
                row["fallback"]["quality"]
                for row in hard
                if row["fallback"] is not None
            ]),
            "mean_latency_ms": _mean_latency(core, "fallback"),
        },
        "recovery_rate": sum(row["recovered"] for row in core) / len(core) if core else 0.0,
    }


def verdict(report: Mapping[str, Any]) -> dict[str, bool]:
    """Quality and completion are gates; speed and market share are not.

    In particular there is deliberately no minimum/maximum per-model traffic
    share.  A policy can send all suitable easy work to the fast route.
    """
    totals = report["totals"]
    return {
        "mean_first_quality_at_least_0_90": totals["first_choice"]["mean_quality"] >= 0.90,
        "hard_first_quality_at_least_0_85": totals["first_choice"]["hard_mean_quality"] >= 0.85,
        "every_core_task_completes_after_failure": totals["fallback"]["completion_rate"] == 1.0,
        "hard_fallback_quality_at_least_0_65": totals["fallback"]["hard_mean_quality"] >= 0.65,
        "recovered_every_core_task": totals["recovery_rate"] == 1.0,
    }


def evaluate_policy(
    tasks: Sequence[Task] | None = None,
    table: Mapping[str, ModelCapability] | None = None,
    *,
    forced_choices: Sequence[str] | None = None,
    offered_order: Mapping[str, Sequence[str]] | None = None,
) -> dict[str, Any]:
    """Replay the real scorer or an explicit always/mostly-cheap control."""
    tasks = list(synthetic_tasks() if tasks is None else tasks)
    table = synthetic_table() if table is None else table
    routing = routing_prefs()
    if forced_choices is not None and len(forced_choices) != len(tasks):
        raise ValueError("one explicit first choice is required per task")
    rows = []
    for index, task in enumerate(tasks):
        if forced_choices is None:
            offered = candidates(table, offered_order[task.task_id] if offered_order else None)
            rows.append(replay_task(task, table, offered, routing))
        else:
            model = forced_choices[index]
            first = _observed_for(task, model, table[model].provider)
            rows.append(
                {
                    "task_id": task.task_id,
                    "category": task.category,
                    "core": task.core,
                    "expected_domain": task.expected_domain,
                    "classified_domain": "not_scored_control",
                    "classifier_error": False,
                    "first_choice": first,
                    "fallback": None,
                    "fallback_completed": False,
                    "recovered_model": model,
                    "recovered": True,
                    "correct_domain_choice": first,
                    "choice_changed_by_classifier": False,
                    "best_observed_model": max(
                        _OUTCOMES[task.task_id], key=lambda model: _OUTCOMES[task.task_id][model][0]
                    ),
                    "best_observed_quality": max(
                        outcome[0] for outcome in _OUTCOMES[task.task_id].values()
                    ),
                    "scoring_miss": _quality_gap(task, model) > 0.0,
                    "effect": task.effect,
                }
            )
    report = {"mode": "synthetic_control" if forced_choices is not None else "real_scorer", "tasks": rows}
    report["totals"] = summarize(rows)
    report["checks"] = verdict(report)
    report["passes"] = all(report["checks"].values())
    report["actual_serving"] = {"model": "unknown", "provider": "unknown"}
    return report


def sole_survivor(task: Task, model: str) -> dict[str, Any]:
    """Rank with one candidate to verify completion, not quality or fit."""
    table = synthetic_table()
    decision = choose(task, table, candidates(table, [model]), routing_prefs())
    return {
        "task_id": task.task_id,
        "survivor": model,
        "selected": decision.model,
        "completed": decision.model == model,
        "observed_quality": observed(task, model)["quality"],
        "observed_latency_ms": observed(task, model)["latency_ms"],
    }


def cheap_control(tasks: Sequence[Task], specialist_index: int | None = None) -> dict[str, Any]:
    """Always-cheap control, with one optional non-cheap row in 100."""
    assignments = []
    table = synthetic_table()
    for index, task in enumerate(tasks):
        if index == specialist_index:
            # One specialist remains the measured first choice of the real
            # scorer; all 99 others still go to the cheap, always-available
            # route.  Exactly one core healthy replay is computed locally.
            best = replay_task(task, table, routing=routing_prefs())
            model = best["first_choice"]["model"]
        else:
            model = QUICK
        assignments.append(model)
    return evaluate_policy(tasks, table, forced_choices=assignments)


def main() -> int:
    sys.stdout.write(json.dumps(evaluate_policy(), indent=2, sort_keys=True) + "\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
