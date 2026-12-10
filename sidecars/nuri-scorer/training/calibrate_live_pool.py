"""Fit live-pool capabilities from a labelled golden holdout; never train online."""

from __future__ import annotations

import argparse
import json
import sys
from collections import defaultdict
from pathlib import Path
from typing import Any

SIDECAR_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SIDECAR_ROOT))

from capability_table import default_capability_table, table_payload  # noqa: E402


def calibrate(rows: list[dict[str, Any]]) -> dict[str, Any]:
    table = default_capability_table()
    scores: dict[str, list[float]] = defaultdict(list)
    successful_difficulty: dict[str, list[float]] = defaultdict(list)
    for row in rows:
        difficulty = float(row.get("difficulty", 0.5))
        for model, score in (row.get("model_scores") or {}).items():
            if model in table and isinstance(score, (int, float)) and not isinstance(score, bool) and 0 <= score <= 1:
                scores[model].append(float(score))
                if score >= 0.5:
                    successful_difficulty[model].append(difficulty)
    for model, values in scores.items():
        if not values:
            continue
        original = table[model]
        center_values = successful_difficulty[model]
        table[model] = type(original)(
            model=original.model,
            provider=original.provider,
            tier=original.tier,
            capability=sum(values) / len(values),
            input_usd=original.input_usd,
            output_usd=original.output_usd,
            difficulty_center=sum(center_values) / len(center_values) if center_values else original.difficulty_center,
        )
    return table_payload(table)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--holdout", required=True, help="300-prompt labelled JSONL")
    parser.add_argument("--output", required=True, help="new capability JSON; does not mutate serving")
    args = parser.parse_args()
    with Path(args.holdout).open("r", encoding="utf-8") as handle:
        rows = [json.loads(line) for line in handle if line.strip()]
    Path(args.output).write_text(json.dumps(calibrate(rows), indent=2, sort_keys=True) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
