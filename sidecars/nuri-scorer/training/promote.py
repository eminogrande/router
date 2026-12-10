"""Promote an immutable artifact only after holdout and latency gates pass."""

from __future__ import annotations

import argparse
import json
import shutil
import sys
from pathlib import Path
from typing import Mapping

SIDECAR_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SIDECAR_ROOT))

from artifacts import load_artifact  # noqa: E402


def promotion_gate(
    candidate: Mapping[str, float],
    current: Mapping[str, float],
    default_cluster: Mapping[str, float],
) -> tuple[bool, str]:
    try:
        candidate_accuracy = float(candidate["holdout_accuracy"])
        latency = float(candidate["p95_route_ms"])
        current_accuracy = float(current["holdout_accuracy"])
        default_accuracy = float(default_cluster["holdout_accuracy"])
    except (KeyError, TypeError, ValueError) as exc:
        return False, f"missing or invalid metric: {exc}"
    if not 0 <= candidate_accuracy <= 1 or not 0 <= latency < 50:
        return False, "candidate accuracy or p95 latency is outside its gate"
    if candidate_accuracy <= current_accuracy:
        return False, "candidate does not beat the current policy"
    if candidate_accuracy <= default_accuracy:
        return False, "candidate does not beat Weave's default cluster scorer"
    return True, "all promotion gates passed"


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate-metrics", required=True)
    parser.add_argument("--current-metrics", required=True)
    parser.add_argument("--default-metrics", required=True)
    parser.add_argument("--source-root", required=True)
    parser.add_argument("--destination-root", required=True)
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    metrics = [json.loads(Path(path).read_text(encoding="utf-8")) for path in (
        args.candidate_metrics, args.current_metrics, args.default_metrics
    )]
    allowed, reason = promotion_gate(*metrics)
    if not allowed:
        raise SystemExit(reason)
    source = Path(args.source_root) / args.version
    load_artifact(args.source_root, args.version)
    destination_root = Path(args.destination_root)
    destination_root.mkdir(parents=True, exist_ok=True)
    destination = destination_root / args.version
    if destination.exists():
        raise SystemExit(f"immutable destination already exists: {destination}")
    shutil.copytree(source, destination)
    load_artifact(destination_root, args.version)
    print(json.dumps({"promoted": args.version, "reason": reason}))


if __name__ == "__main__":
    main()
