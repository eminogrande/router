#!/usr/bin/env python3
"""Offline A/B of Nuri's four routing preferences over the frozen holdout.

The benchmark makes no upstream calls. Stage 1 extraction, the deterministic
rule and the feature-only XGBoost difficulty model decide every turn exactly
as the service does when the embedder is unavailable. The evaluation labels
(`expected_tier`, `target_difficulty`) are never passed to the scorer. Feature-
only difficulty is narrower than the embedder path, so read the table as a
relative comparison of preferences under one fixed difficulty signal.

The measured set is the 300 frozen holdout prompts plus 8 synthetic Go coding
tasks (`go_tasks/prompts.jsonl`). Each prompt is replayed through the real
`NuriScorer` decision path in order, so anti-collapse sees the same rolling
route history the live service keeps.

Reported metrics:
- quality proxy: the calibrated domain skill of the routed model, falling back
  to measured overall capability; the router's difficulty-fit term is
  deliberately excluded so the evaluation does not reuse the ranking objective.
- cost: the scorer's estimated USD for the turn.
- latency proxy: `400 + 2600 * (1 - speed_score)` ms from measured speed.
- diversity: distinct models and maximum rolling share.
- collapse: maximum share above the service's 0.80 collapse-warning line.

Keep rule: a configuration is kept only when it improves at least one of
quality, cost, latency or maximum share without lowering the quality proxy by
more than 1% relative to the all-off baseline.

Run with the bench interpreter:
    /tmp/nuri-embed-bench/bin/python bench/nuri/pref_ab.py --write-evidence
"""

from __future__ import annotations

import argparse
import json
import math
import statistics
import sys
import tempfile
from collections import Counter
from dataclasses import asdict, dataclass
from hashlib import sha256
from pathlib import Path
from typing import Any, Mapping, Sequence

import yaml

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
for _path in (HERE, ROOT / "sidecars" / "nuri-scorer"):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

from latency import load_prompts  # noqa: E402

from artifacts import load_artifact  # noqa: E402
from capability_table import (  # noqa: E402
    ModelCapability,
    RoutingPrefs,
    load_capability_table,
    load_routing_prefs,
    routing_prefs_payload,
)
from stage1 import deterministic_rule, extract_stage1  # noqa: E402
from scorer import REASON_STAGE1, REASON_STAGE2, NuriScorer  # noqa: E402

HOLDOUT = HERE / "holdout" / "prompts.jsonl"
GO_TASKS = HERE / "go_tasks" / "prompts.jsonl"
DEFAULT_CONFIG = ROOT / "config" / "nuri-models.yaml"
EVIDENCE_PATH = HERE / "evidence" / "pref_evidence.json"
TABLE_PATH = HERE / "evidence" / "pref_table.md"

LATENCY_FLOOR_MS = 400.0
LATENCY_SPAN_MS = 2600.0
COLLAPSE_SHARE = 0.80
QUALITY_FLOOR = 0.99  # a kept config may cost at most 1% of the baseline proxy

# Shipped numeric values the flags are measured around.
# Measured defaults written to config/nuri-models.yaml. The grid centre and
# the value the selection keeps when it clears the keep rule.
SHIPPED: dict[str, dict[str, Any]] = {
    "speed_bonus": {"enabled": True, "weight": 0.12, "easy_quality": 0.0},
    "near_tie_band": {"enabled": True, "width": 0.02},
    "tool_error_escalation": {"enabled": True, "threshold": 2},
    "anti_collapse": {"enabled": True, "max_share": 0.60, "penalty": 0.50},
}

BASELINE_BLOCK: dict[str, dict[str, Any]] = {
    "speed_bonus": {"enabled": False, "weight": 0.12, "easy_quality": 0.0},
    "near_tie_band": {"enabled": False, "width": 0.02},
    "tool_error_escalation": {"enabled": False, "threshold": 2},
    "anti_collapse": {"enabled": False, "max_share": 0.60, "penalty": 0.50},
}


def sidecar_request(record: Mapping[str, Any]) -> dict[str, Any]:
    """Build a sidecar request without expected labels or difficulty."""
    messages = record.get("messages") or []
    transcript = "\n".join(str(message.get("content") or "") for message in messages)
    user_texts = [
        str(message.get("content") or "")
        for message in messages
        if message.get("role") == "user"
    ]
    conversation = [
        {"role": message.get("role"), "text": str(message.get("content") or "")}
        for message in messages
    ]
    # The holdout marks its synthetic tool failures in prose and records the
    # count; replay them as structured tool results so Stage 1 observes them.
    errors = int(record.get("consecutive_tool_errors") or 0)
    for attempt in range(1, errors + 1):
        conversation.append(
            {
                "role": "tool",
                "tool_results": [
                    {"is_error": True, "text": f"tool error: attempt {attempt} failed"}
                ],
            }
        )
    return {
        "prompt_text": transcript,
        "latest_user_text": user_texts[-1] if user_texts else "",
        "conversation_messages": conversation,
        "has_tools": bool(record.get("has_tools")) or errors > 0,
        "turn_index": int(record.get("turn_index") or 1),
        "estimated_input_tokens": max(1, math.ceil(len(transcript) / 4)),
    }


def quality_proxy(capability: ModelCapability, domain: str, difficulty: float) -> float:
    """Measured quality of a routed model for the prompt's domain.

    Uses the calibrated domain skill from the measured profile, falling back to
    the measured overall capability. It deliberately excludes the router's
    difficulty-fit term: the evaluation must not reuse the ranking objective as
    its own target, and a frontier model does not answer an easy prompt worse.
    """
    del difficulty  # the proxy is a quality signal, not a routing preference
    skill = capability.skills.get(domain)
    return skill if skill is not None else capability.capability


def predicted_latency_ms(capability: ModelCapability) -> float:
    return LATENCY_FLOOR_MS + LATENCY_SPAN_MS * (1.0 - capability.speed_score)


@dataclass(frozen=True)
class Metrics:
    quality: float
    cost_usd: float
    latency_ms: float
    distinct_models: int
    max_share: float
    collapse: bool
    models: dict[str, int]


def evaluate(
    prompts: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    routing: RoutingPrefs,
    artifact: Any,
) -> Metrics:
    """Replay the prompts through one configured scorer, in order."""
    service = NuriScorer(artifact, table=table, routing=routing)
    qualities: list[float] = []
    costs: list[float] = []
    latencies: list[float] = []
    routes: Counter[str] = Counter()
    for record in prompts:
        request = sidecar_request(record)
        features = extract_stage1(request)
        rule = deterministic_rule(request, features)
        if rule is not None:
            decision = service._decision(
                request, features, rule.difficulty, REASON_STAGE1, rule.target_model
            )
        else:
            decision = service._decision(
                request,
                features,
                service.xgb.predict_difficulty(None, features),
                REASON_STAGE2,
            )
        service.record_route(decision.model)
        routes[decision.model] += 1
        capability = table[decision.model]
        qualities.append(quality_proxy(capability, decision.domain, decision.difficulty))
        costs.append(decision.estimated_cost_usd)
        latencies.append(predicted_latency_ms(capability))
    total = sum(routes.values())
    max_share = max(routes.values()) / total if total else 0.0
    return Metrics(
        quality=statistics.fmean(qualities),
        cost_usd=statistics.fmean(costs),
        latency_ms=statistics.fmean(latencies),
        distinct_models=len(routes),
        max_share=max_share,
        collapse=max_share > COLLAPSE_SHARE,
        models=dict(sorted(routes.items())),
    )


@dataclass(frozen=True)
class Row:
    name: str
    flag: str
    block: dict[str, dict[str, Any]]
    metrics: Metrics
    keep: bool
    improved: tuple[str, ...]


def block_with(flag: str | None, overrides: Mapping[str, Any] | None = None) -> dict[str, dict[str, Any]]:
    """Baseline block with one flag switched on and its numeric values overridden."""
    block = {name: dict(values) for name, values in BASELINE_BLOCK.items()}
    if flag is not None:
        block[flag] = dict(SHIPPED[flag])
        block[flag]["enabled"] = True
        block[flag].update(overrides or {})
    return block


def prefs_for(block: Mapping[str, Mapping[str, Any]]) -> RoutingPrefs:
    """Parse the sweep block through the production loader."""
    with tempfile.TemporaryDirectory() as directory:
        path = Path(directory) / "routing.yaml"
        path.write_text(yaml.safe_dump({"routing": block}, sort_keys=False), encoding="utf-8")
        return load_routing_prefs(path)


def improved_metrics(metrics: Metrics, baseline: Metrics) -> tuple[str, ...]:
    improved = []
    if metrics.quality > baseline.quality + 1e-12:
        improved.append("quality")
    if metrics.cost_usd < baseline.cost_usd - 1e-12:
        improved.append("cost")
    if metrics.latency_ms < baseline.latency_ms - 1e-9:
        improved.append("latency")
    if metrics.max_share < baseline.max_share - 1e-12:
        improved.append("max_share")
    return tuple(improved)


def keepable(metrics: Metrics, baseline: Metrics) -> bool:
    return bool(improved_metrics(metrics, baseline)) and (
        metrics.quality >= baseline.quality * QUALITY_FLOOR
    )


def rank_metrics(metrics: Metrics) -> tuple[float, float, float, float]:
    """Preference order among keepers: quality, then cost, latency and share."""
    return (metrics.quality, -metrics.cost_usd, -metrics.latency_ms, -metrics.max_share)


def rank(row: Row) -> tuple[float, float, float, float]:
    return rank_metrics(row.metrics)


def sweep_blocks() -> list[tuple[str, str, dict[str, dict[str, Any]]]]:
    blocks: list[tuple[str, str, dict[str, dict[str, Any]]]] = [
        ("baseline (all off)", "baseline", block_with(None)),
        ("speed bonus only", "speed_bonus", block_with("speed_bonus")),
        ("near-tie band only", "near_tie_band", block_with("near_tie_band")),
        ("tool-error escalation only", "tool_error_escalation", block_with("tool_error_escalation")),
        ("anti-collapse only", "anti_collapse", block_with("anti_collapse")),
        ("all four on", "all", block_with_all()),
    ]
    for weight in (0.04, 0.08, 0.20, 0.30):
        blocks.append((f"speed weight {weight:.2f}", "speed_bonus", block_with("speed_bonus", {"weight": weight})))
    for easy_quality in (0.0, 0.35):
        blocks.append(
            (
                f"speed easy-quality {easy_quality:.2f}",
                "speed_bonus",
                block_with("speed_bonus", {"easy_quality": easy_quality}),
            )
        )
    for weight in (0.04, 0.08, 0.20, 0.30):
        blocks.append(
            (
                f"speed additive weight {weight:.2f}",
                "speed_bonus",
                block_with("speed_bonus", {"easy_quality": 0.0, "weight": weight}),
            )
        )
    blocks.append(
        (
            "speed additive only",
            "speed_bonus",
            block_with("speed_bonus", {"easy_quality": 0.0, "weight": 0.12}),
        )
    )
    for width in (0.005, 0.01, 0.03, 0.05, 0.08):
        blocks.append((f"near-tie width {width:.3f}", "near_tie_band", block_with("near_tie_band", {"width": width})))
    for threshold in (1, 3):
        blocks.append(
            (
                f"escalation threshold {threshold}",
                "tool_error_escalation",
                block_with("tool_error_escalation", {"threshold": threshold}),
            )
        )
    for share in (0.45, 0.55, 0.70):
        blocks.append(
            (f"collapse cap {share:.2f}", "anti_collapse", block_with("anti_collapse", {"max_share": share}))
        )
    for penalty in (0.25, 0.75):
        blocks.append(
            (
                f"collapse penalty {penalty:.2f}",
                "anti_collapse",
                block_with("anti_collapse", {"penalty": penalty}),
            )
        )
    return blocks


def block_with_all() -> dict[str, dict[str, Any]]:
    block = {name: dict(values) for name, values in SHIPPED.items()}
    for values in block.values():
        values["enabled"] = True
    return block


def evaluate_sweep(
    prompts: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    artifact: Any,
) -> tuple[list[Row], Metrics]:
    rows: list[Row] = []
    baseline: Metrics | None = None
    for name, flag, block in sweep_blocks():
        metrics = evaluate(prompts, table, prefs_for(block), artifact)
        if baseline is None:
            baseline = metrics
        rows.append(
            Row(
                name=name,
                flag=flag,
                block=block,
                metrics=metrics,
                keep=keepable(metrics, baseline),
                improved=improved_metrics(metrics, baseline),
            )
        )
    assert baseline is not None
    return rows, baseline


def select_defaults(
    rows: Sequence[Row],
    prompts: Sequence[Mapping[str, Any]],
    table: Mapping[str, ModelCapability],
    artifact: Any,
    baseline: Metrics,
) -> tuple[dict[str, dict[str, Any]], Metrics, str]:
    """Keep the historical value when it qualifies, else the best grid keeper.

    A flag whose historical configuration clears the keep rule stays at that
    value: the grid may replace a failing value, but never chases fourth-decimal
    differences. Flags with no keeper are switched off. Defaults are the union
    of the per-flag decisions; if that union does not clear the keep rule, the
    best single keeper is used instead.
    """
    chosen: dict[str, dict[str, Any]] = {
        name: dict(values) for name, values in BASELINE_BLOCK.items()
    }
    notes: list[str] = []
    for flag in SHIPPED:
        keepers = [row for row in rows if row.flag == flag and row.keep]
        historical = next(
            (
                row
                for row in keepers
                if row.block[flag] == {**SHIPPED[flag], "enabled": True}
            ),
            None,
        )
        if historical is not None:
            chosen[flag] = dict(historical.block[flag])
            notes.append(f"{flag}: historical value kept")
        elif keepers:
            chosen[flag] = dict(max(keepers, key=rank).block[flag])
            notes.append(f"{flag}: grid value {chosen[flag]}")
        else:
            notes.append(f"{flag}: off (no keeper)")
    combined = evaluate(prompts, table, prefs_for(chosen), artifact)
    if keepable(combined, baseline):
        return chosen, combined, "; ".join(notes)
    fallback = max((row for row in rows if row.keep), key=rank)
    return (
        {name: dict(values) for name, values in fallback.block.items()},
        fallback.metrics,
        f"fallback to single keeper {fallback.name}",
    )


def metrics_row(row: Row, baseline: Metrics) -> str:
    m = row.metrics
    delta = (m.quality / baseline.quality - 1.0) * 100.0 if baseline.quality else 0.0
    return (
        f"| {row.name} | {m.quality:.4f} | {delta:+.2f}% | ${m.cost_usd:.6f} "
        f"| {m.latency_ms:.0f} ms | {m.distinct_models} | {m.max_share:.3f} "
        f"| {'yes' if m.collapse else 'no'} | {'keep' if row.keep else 'drop'} "
        f"| {', '.join(row.improved) or '—'} |"
    )


def metrics_row(row: Row, baseline: Metrics) -> str:
    m = row.metrics
    delta = (m.quality / baseline.quality - 1.0) * 100.0 if baseline.quality else 0.0
    label = "reference" if row.flag == "baseline" else ("keep" if row.keep else "drop")
    return (
        f"| {row.name} | {m.quality:.4f} | {delta:+.2f}% | ${m.cost_usd:.6f} "
        f"| {m.latency_ms:.0f} ms | {m.distinct_models} | {m.max_share:.3f} "
        f"| {'yes' if m.collapse else 'no'} | {label} "
        f"| {', '.join(row.improved) or '—'} |"
    )


def render_table(
    rows: Sequence[Row], baseline: Metrics, defaults: Mapping[str, Mapping[str, Any]], combined: Metrics
) -> str:
    header = (
        "| configuration | quality proxy | Δ quality | cost/turn | latency proxy "
        "| models | max share | collapse | keep | improves |\n"
        "|---|---:|---:|---:|---:|---:|---:|:---:|:---|"
    )
    body = [metrics_row(row, baseline) for row in rows]
    body.append(
        metrics_row(
            Row("selected defaults", "defaults", dict(defaults), combined, True, ()), baseline
        )
    )
    return "\n".join([header, *body])


def evidence_payload(
    rows: Sequence[Row],
    baseline: Metrics,
    defaults: Mapping[str, Mapping[str, Any]],
    combined: Metrics,
    note: str,
    prompt_count: int,
    holdout_sha256: str,
) -> dict[str, Any]:
    return {
        "schema": "nuri_pref_ab_v1",
        "prompts": prompt_count,
        "holdout_sha256": holdout_sha256,
        "quality_floor": QUALITY_FLOOR,
        "selection": note,
        "defaults": defaults,
        "defaults_metrics": asdict(combined),
        "baseline": asdict(baseline),
        "configs": [
            {
                "name": row.name,
                "flag": row.flag,
                "routing": row.block,
                "metrics": asdict(row.metrics),
                "keep": row.keep,
                "improved": list(row.improved),
            }
            for row in rows
        ],
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", type=Path, default=DEFAULT_CONFIG)
    parser.add_argument("--limit", type=int, default=0, help="balanced holdout subset for quick runs")
    parser.add_argument("--write-evidence", action="store_true")
    args = parser.parse_args()

    holdout = load_prompts(HOLDOUT)
    if args.limit:
        from latency import balanced_sample

        holdout = balanced_sample(holdout, args.limit)
    go_tasks = load_prompts(GO_TASKS)
    prompts = list(holdout) + list(go_tasks)
    table = load_capability_table(args.config)
    artifact = load_artifact()
    rows, baseline = evaluate_sweep(prompts, table, artifact)
    defaults, combined, note = select_defaults(rows, prompts, table, artifact, baseline)
    table_md = render_table(rows, baseline, defaults, combined)
    print(f"prompts: {len(holdout)} holdout + {len(go_tasks)} go = {len(prompts)}")
    print(table_md)
    print("\nselected defaults:")
    print(json.dumps(defaults, indent=2, sort_keys=True))
    print(f"selection: {note}")
    print("measured defaults:", json.dumps(routing_prefs_payload(load_routing_prefs(args.config)), sort_keys=True))
    if args.write_evidence:
        EVIDENCE_PATH.parent.mkdir(parents=True, exist_ok=True)
        EVIDENCE_PATH.write_text(
            json.dumps(
                evidence_payload(
                    rows,
                    baseline,
                    defaults,
                    combined,
                    note,
                    len(prompts),
                    sha256(HOLDOUT.read_bytes()).hexdigest(),
                ),
                indent=2,
                sort_keys=True,
            )
            + "\n",
            encoding="utf-8",
        )
        TABLE_PATH.write_text(table_md + "\n", encoding="utf-8")
        print(f"evidence: {EVIDENCE_PATH}")
        print(f"table: {TABLE_PATH}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())