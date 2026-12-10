"""Combine exactly three offline judge scores with an unweighted median."""

from __future__ import annotations

import argparse
import json
import math
import statistics
from pathlib import Path
from typing import Any, Mapping, Sequence


def median_judge(scores: Mapping[str, Any] | Sequence[Any]) -> float:
    values = list(scores.values()) if isinstance(scores, Mapping) else list(scores)
    if len(values) != 3 or any(isinstance(value, bool) for value in values):
        raise ValueError("exactly three numeric judge scores are required")
    try:
        numeric = [float(value) for value in values]
    except (TypeError, ValueError, OverflowError) as exc:
        raise ValueError("judge scores must be numeric") from exc
    if any(not math.isfinite(value) or not 0 <= value <= 1 for value in numeric):
        raise ValueError("judge scores must be finite and in [0, 1]")
    return float(statistics.median(numeric))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", required=True, help="JSONL with judge_scores mappings")
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    with Path(args.input).open("r", encoding="utf-8") as source, Path(args.output).open("w", encoding="utf-8") as destination:
        for line in source:
            if not line.strip():
                continue
            row = json.loads(line)
            label = median_judge(row.get("judge_scores", row.get("scores")))
            row["judge_label"] = label
            row["difficulty"] = 1.0 - label
            destination.write(json.dumps(row, sort_keys=True) + "\n")


if __name__ == "__main__":
    main()
