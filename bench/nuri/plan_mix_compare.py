#!/usr/bin/env python3
"""Compare logged router usage with published subscription plans (issue #337).

Answers one question offline: given the turns this router actually served in a
window, which published subscription plans or pay-as-you-go APIs would have
cost least for that same traffic, and why does the winner win?

The usage side is a router analytics export (``/v1/analytics/routing-decisions``,
NDJSON; see ``docs/ANALYTICS_EXPORT.md``): one row per upstream action, with the
served model and the provider-billed ``actual_*_cost_usd``. The plan side is a
local copy of the public pricing calculator's data (``data/plans.json``,
``data/models.json``, ``data/assumptions.json``). Nothing here fetches, dials or
writes outside the output paths you name.

Units. Plans publish their allowance in many different forms, and the honest way
to compare them is the calculator's own: express the allowance as dollars of
usage at the *reference model's* list prices (``assumptions.benchmark_model``),
and price the logged demand in those same reference dollars. Both sides of the
comparison are then in one unit, and a plan's allowance is a quantity the
calculator already derived rather than a number invented here. The cost figure
reported for "today" is the export's own ``actual_*_cost_usd`` sum, so it is
what was really billed, not a re-derivation.

Standard library only. No network, no credentials, no database, no production
change: reads two inputs, writes a CSV and a Markdown report.

Usage:
    python3 bench/nuri/plan_mix_compare.py \
        --usage usage.ndjson \
        --plan-data bench/nuri/plan_data \
        --csv-out /tmp/plan_mix.csv --markdown-out /tmp/plan_mix.md
"""

from __future__ import annotations

import argparse
import csv
import itertools
import json
import re
from pathlib import Path
from typing import Any, Iterable, Mapping, Sequence

# Anthropic's export already reports ``input_tokens`` as fresh input; every
# other upstream reports a cache-inclusive prompt count (mirrors
# ``catalog.EffectiveInputCost`` and ``weave_bench.analytics``).
FRESH_INPUT_PROVIDER = "anthropic"

# Published dollar allowances, most specific first. Each is already in dollars.
_DOLLAR_FIELDS: tuple[str, ...] = (
    "benchmark_value_usd",
    "usage_limit_monthly_usd",
    "usage_budget_usd",
)

_NORMALIZE_RE = re.compile(r"[._]+")


def _canonical_model(model_id: str) -> str:
    """Reduce a model id to a provider-free, punctuation-free stem.

    ``z-ai/glm-5.3`` and the calculator's ``glm-5-3`` become ``glm-5-3``, so a
    router catalog id matches the calculator's registry without a hand table.
    """
    stem = (model_id or "").strip().lower().rsplit("/", 1)[-1]
    stem = _NORMALIZE_RE.sub("-", stem)
    return re.sub(r"-+", "-", stem).strip("-")


def load_plan_data(plan_data: Path) -> tuple[list[dict[str, Any]], dict[str, dict[str, Any]], dict[str, Any]]:
    """Load plans, models and assumptions from a calculator data directory."""
    plan_data = Path(plan_data)
    plans_doc = json.loads((plan_data / "plans.json").read_text())
    models_doc = json.loads((plan_data / "models.json").read_text())
    assumptions = json.loads((plan_data / "assumptions.json").read_text())

    models: dict[str, dict[str, Any]] = {}
    for model in models_doc["models"]:
        for name in [model["id"], *(model.get("aliases") or []), *(model.get("openrouter_ids") or [])]:
            models.setdefault(_canonical_model(name), model)

    return plans_doc["plans"], models, assumptions


def load_usage(path: Path) -> list[dict[str, Any]]:
    """Read an analytics-export NDJSON file, skipping blank lines."""
    rows = []
    for line in Path(path).read_text().splitlines():
        if line.strip():
            parsed = json.loads(line)
            if isinstance(parsed, dict):
                rows.append(parsed)
    return rows


def _int(row: Mapping[str, Any], field: str) -> int:
    value = row.get(field)
    return int(value) if isinstance(value, (int, float)) else 0


def _fresh_input_tokens(row: Mapping[str, Any]) -> int:
    """Input tokens billed at the base rate, i.e. net of cache writes and reads."""
    tokens = _int(row, "input_tokens")
    if row.get("decision_provider") == FRESH_INPUT_PROVIDER:
        return tokens
    cached = _int(row, "cache_creation_tokens") + _int(row, "cache_read_tokens")
    return max(tokens - cached, 0)


def _reference_rates(assumptions: Mapping[str, Any]) -> dict[str, float]:
    bench = assumptions["benchmark_model"]
    return {
        "fresh_input": float(bench["prompt_price_per_token"]),
        "cached_input": float(bench["cached_prompt_price_per_token"]),
        "output": float(bench["completion_price_per_token"]),
    }


def reference_cost_usd(fresh: int, cached: int, output: int, assumptions: Mapping[str, Any]) -> float:
    """Price a token mix in the calculator's reference-model dollars."""
    rates = _reference_rates(assumptions)
    return fresh * rates["fresh_input"] + cached * rates["cached_input"] + output * rates["output"]


def group_demand(
    rows: Iterable[Mapping[str, Any]],
    models: Mapping[str, Mapping[str, Any]],
    assumptions: Mapping[str, Any],
) -> list[dict[str, Any]]:
    """Group turns by the canonical model that served them.

    A model the plan data does not know is kept, flagged ``matched: false`` and
    reported, never silently dropped: it is demand no plan can be credited for.

    ``api_usd`` prices the group's tokens at the reference model's list rates.
    That is the unit plans compete in; ``cost_today_usd`` is the separate,
    factual sum the router actually billed for the same turns.
    """
    buckets: dict[str, dict[str, Any]] = {}
    for row in rows:
        model_id = str(row.get("decision_model") or "unknown")
        key = _canonical_model(model_id)
        bucket = buckets.setdefault(
            key,
            {
                "model": key,
                "example_models": set(),
                "matched": key in models,
                "turns": 0,
                "fresh_input_tokens": 0,
                "cached_input_tokens": 0,
                "output_tokens": 0,
                "api_usd": 0.0,
                "cost_today_usd": 0.0,
            },
        )
        bucket["example_models"].add(model_id)
        bucket["turns"] += 1
        bucket["fresh_input_tokens"] += _fresh_input_tokens(row)
        bucket["cached_input_tokens"] += _int(row, "cache_read_tokens")
        bucket["output_tokens"] += _int(row, "output_tokens")
        bucket["cost_today_usd"] += float(row.get("actual_input_cost_usd") or 0.0) + float(
            row.get("actual_output_cost_usd") or 0.0
        )
    for bucket in buckets.values():
        bucket["api_usd"] = reference_cost_usd(
            bucket["fresh_input_tokens"], bucket["cached_input_tokens"], bucket["output_tokens"], assumptions
        )
    return sorted(buckets.values(), key=lambda bucket: bucket["model"])


def plan_allowance_usd(plan: Mapping[str, Any], assumptions: Mapping[str, Any]) -> dict[str, Any]:
    """A plan's monthly allowance in reference dollars, or why it has none.

    Only published dollar allowances are read. A plan that publishes credits,
    request windows or token allowances in a provider-specific unit needs that
    provider's conversion routine; this script refuses to guess one, and says so.
    """
    for row in plan.get("rows") or []:
        merged = {**plan, **row}
        for field in _DOLLAR_FIELDS:
            value = merged.get(field)
            if isinstance(value, (int, float)) and value > 0:
                return {"usd": float(value), "basis": f"published {field}", "reason": ""}
    return {
        "usd": None,
        "basis": "",
        "reason": "no published dollar allowance (credits, request windows and token allowances are not converted)",
    }


def _lineup_keys(plan: Mapping[str, Any]) -> list[str]:
    return [_canonical_model(model_id) for model_id in plan.get("lineup") or []]


def _demand_usd(group: Mapping[str, Any], assumptions: Mapping[str, Any]) -> float:
    return reference_cost_usd(
        group["fresh_input_tokens"], group["cached_input_tokens"], group["output_tokens"], assumptions
    )


def score_mix(
    plans: Sequence[Mapping[str, Any]],
    groups: Sequence[Mapping[str, Any]],
    assumptions: Mapping[str, Any],
) -> dict[str, Any]:
    """Cost one plan combination against the grouped demand.

    Each plan's allowance is spent only on demand its *own* published lineup
    covers: an allowance is not fungible across plans, because a plan entitles
    you to its own models, not to a dollar pool. Whatever a group's demand
    exceeds the covering plans' remaining allowance spills to pay-as-you-go at
    the reference rates, as does demand outside every lineup in the mix. The
    reported total is the subscriptions plus that spill.
    """
    monthly = sum(float(plan.get("cost") or 0.0) for plan in plans)

    # One (lineup, remaining allowance) entry per plan in the mix. The allowance
    # is a property of that plan alone and never moves between plans.
    remaining: list[list[Any]] = [
        [set(_lineup_keys(plan)), float(plan_allowance_usd(plan, assumptions)["usd"] or 0.0)] for plan in plans
    ]

    served: list[tuple[str, float]] = []
    uncovered: list[tuple[str, float]] = []
    total_demand = 0.0

    for group in groups:
        demand = _demand_usd(group, assumptions)
        total_demand += demand
        if demand <= 0:
            continue
        # Plans in the mix that publish this model, largest remaining allowance
        # first, so the ranking does not depend on the order plans were listed.
        covering = sorted(
            (index for index, (lineup, _) in enumerate(remaining) if group["model"] in lineup),
            key=lambda index: -remaining[index][1],
        )
        absorbed = 0.0
        for index in covering:
            take = min(demand - absorbed, remaining[index][1])
            if take > 0:
                remaining[index][1] -= take
                absorbed += take
        if absorbed:
            served.append((group["model"], absorbed))
        if demand - absorbed > 0:
            uncovered.append((group["model"], demand - absorbed))

    spill = sum(amount for _, amount in uncovered)
    return {
        "plan_ids": [str(plan["id"]) for plan in plans],
        "monthly_usd": round(monthly, 6),
        "spill_usd": round(spill, 6),
        "total_usd": round(monthly + spill, 6),
        # Share of reference-priced demand the mix's allowances absorb; the rest
        # spills to pay-as-you-go and is what ``uncovered`` itemises.
        "coverage": round(1 - spill / total_demand, 6) if total_demand else 0.0,
        "served": served,
        "uncovered": uncovered,
    }


def best_mixes(
    plans: Sequence[Mapping[str, Any]],
    groups: Sequence[Mapping[str, Any]],
    assumptions: Mapping[str, Any],
    *,
    max_plans: int = 2,
) -> list[dict[str, Any]]:
    """Rank plan combinations of size 1..``max_plans`` by total monthly cost.

    Every mix is scored in one unit: reference-model list-price dollars for the
    demand, plus the plans' own monthly prices. ``baseline_usd`` is the
    do-nothing option — the same demand bought pay-as-you-go at the reference
    rates with no subscription — so ``savings_usd`` compares like with like. The
    window's actual billed total is carried alongside as ``cost_today_usd`` and
    never subtracted from a reference-priced mix.

    Only plans with a convertible allowance and a published lineup are
    candidates: a plan with neither cannot be credited for any demand, so it
    could only ever add its own subscription cost.
    """
    candidates = [
        plan for plan in plans if _lineup_keys(plan) and plan_allowance_usd(plan, assumptions)["usd"] is not None
    ]
    baseline = sum(group["api_usd"] for group in groups)
    today = sum(group["cost_today_usd"] for group in groups)

    mixes: list[dict[str, Any]] = []
    for size in range(1, max_plans + 1):
        for combo in itertools.combinations(candidates, size):
            scored = score_mix(list(combo), groups, assumptions)
            scored["baseline_usd"] = round(baseline, 6)
            scored["cost_today_usd"] = round(today, 6)
            scored["savings_usd"] = round(baseline - scored["total_usd"], 6)
            mixes.append(scored)
    mixes.sort(key=lambda mix: (mix["total_usd"], mix["plan_ids"]))
    return mixes


def render_markdown(mixes: Sequence[Mapping[str, Any]], groups: Sequence[Mapping[str, Any]]) -> str:
    """Render the ranking, the per-model breakdown and the stated basis."""
    today = sum(group["cost_today_usd"] for group in groups)
    baseline = sum(group["api_usd"] for group in groups)
    lines = [
        "# Plan-mix comparison for the logged usage window",
        "",
        "Read-only analysis: router analytics export joined to a local copy of the",
        "pricing calculator's plan data. Demand, plan allowances and the pay-as-you-go",
        "baseline are all expressed in the reference model's list-price dollars, so the",
        "ranking compares like with like. The window's billed total is reported too,",
        "but it is what the router charged, not a quantity a plan can be priced in.",
        "",
        f"- Pay-as-you-go baseline (reference rates): **${baseline:,.2f}/month**",
        f"- Billed for this window: **${today:,.2f}**",
    ]
    if mixes:
        best = mixes[0]
        lines += [
            f"- Best mix: **{', '.join(best['plan_ids'])}** at **${best['total_usd']:,.2f}/month**",
            f"- Saving vs pay-as-you-go: **${best['savings_usd']:,.2f}/month**",
        ]
    lines += [
        "",
        "## Ranking",
        "",
        "| Rank | Plans | Subscription | Spill | Total | Coverage | Saving vs API |",
        "| ---: | --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    for index, mix in enumerate(mixes, start=1):
        lines.append(
            f"| {index} | {', '.join(mix['plan_ids'])} | ${mix['monthly_usd']:,.2f} | "
            f"${mix['spill_usd']:,.2f} | ${mix['total_usd']:,.2f} | {mix['coverage']:.0%} | "
            f"${mix['savings_usd']:,.2f} |"
        )

    lines += [
        "",
        "## Where the money goes",
        "",
        "For the best mix, each served model's reference-priced demand and how much of",
        "it the mix absorbs versus leaves to pay-as-you-go.",
        "",
        "| Model | Turns | Billed | Demand | Served by plan | Spilled to API |",
        "| --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    if mixes:
        best = mixes[0]
        served = dict(best["served"])
        uncovered = dict(best["uncovered"])
        for group in groups:
            demand = group["api_usd"]
            lines.append(
                f"| {group['model']} | {group['turns']} | ${group['cost_today_usd']:,.2f} | ${demand:,.2f} | "
                f"${served.get(group['model'], 0.0):,.2f} | ${uncovered.get(group['model'], 0.0):,.2f} |"
            )

    unmatched = sorted(group["model"] for group in groups if not group["matched"])
    lines += ["", "## Coverage gaps", ""]
    if unmatched:
        lines.append(
            "Models with no entry in the plan data, so no plan can be credited for them: "
            + ", ".join(f"`{model}`" for model in unmatched)
            + "."
        )
    else:
        lines.append("Every served model has an entry in the plan data.")
    lines += [
        "",
        "## Limits",
        "",
        "- Allowances are converted only when a plan publishes a dollar figure. A plan",
        "  that publishes credits, request windows or token allowances in a",
        "  provider-specific unit is listed as not comparable rather than converted.",
        "- Coverage is the share of reference-priced demand the mix's allowances",
        "  absorb; the remainder is itemised as spill.",
        "- The comparison assumes the same traffic could have been served under the",
        "  plan's lineup. It does not model provider rate limits, quality differences",
        "  or whether a plan's models can actually replace the ones the router chose.",
        "- The billed total is the window's real charge; it is not subtracted from a",
        "  reference-priced mix, because the two are different units.",
        "",
    ]
    return "\n".join(lines)


def write_report(
    mixes: Sequence[Mapping[str, Any]],
    groups: Sequence[Mapping[str, Any]],
    csv_path: Path,
    markdown_path: Path,
) -> None:
    """Write the CSV ranking and the Markdown report."""
    csv_path = Path(csv_path)
    markdown_path = Path(markdown_path)
    csv_path.parent.mkdir(parents=True, exist_ok=True)
    markdown_path.parent.mkdir(parents=True, exist_ok=True)

    with csv_path.open("w", newline="") as handle:
        writer = csv.writer(handle)
        writer.writerow(
            [
                "rank",
                "plan_ids",
                "monthly_usd",
                "spill_usd",
                "total_usd",
                "coverage",
                "baseline_usd",
                "cost_today_usd",
                "savings_usd",
                "uncovered_models",
            ]
        )
        for index, mix in enumerate(mixes, start=1):
            writer.writerow(
                [
                    index,
                    " ".join(mix["plan_ids"]),
                    f"{mix['monthly_usd']:.6f}",
                    f"{mix['spill_usd']:.6f}",
                    f"{mix['total_usd']:.6f}",
                    f"{mix['coverage']:.6f}",
                    f"{mix['baseline_usd']:.6f}",
                    f"{mix['cost_today_usd']:.6f}",
                    f"{mix['savings_usd']:.6f}",
                    " ".join(model for model, _ in mix["uncovered"]),
                ]
            )
    markdown_path.write_text(render_markdown(mixes, groups))


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--usage", required=True, type=Path, help="analytics-export NDJSON to analyse")
    parser.add_argument("--plan-data", required=True, type=Path, help="directory with plans.json, models.json, assumptions.json")
    parser.add_argument("--csv-out", required=True, type=Path, help="where to write the CSV ranking")
    parser.add_argument("--markdown-out", required=True, type=Path, help="where to write the Markdown report")
    parser.add_argument("--max-plans", type=int, default=2, help="largest plan combination to score (default: 2)")
    args = parser.parse_args(argv)

    plans, models, assumptions = load_plan_data(args.plan_data)
    groups = group_demand(load_usage(args.usage), models, assumptions)
    mixes = best_mixes(plans, groups, assumptions, max_plans=args.max_plans)
    write_report(mixes, groups, args.csv_out, args.markdown_out)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
