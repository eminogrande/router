"""Evaluate a frozen Nuri artifact on an offline labelled JSONL dataset."""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

import numpy as np

SIDECAR_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SIDECAR_ROOT))

from artifacts import load_artifact  # noqa: E402

try:
    from .train_xgboost import feature_matrix, read_jsonl
except ImportError:
    from train_xgboost import feature_matrix, read_jsonl


def evaluate(dataset: str | Path, artifact_root: str | Path, version: str) -> dict[str, float | int | str]:
    rows = read_jsonl(dataset)
    matrix, targets = feature_matrix(rows)
    artifact = load_artifact(artifact_root, version)
    predictions = np.clip(artifact.model.predict(matrix), 0, 1)
    errors = predictions - targets
    return {
        "artifact_id": version,
        "rows": len(rows),
        "mae": float(np.mean(np.abs(errors))),
        "rmse": float(np.sqrt(np.mean(errors**2))),
        "bias": float(np.mean(errors)),
    }


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dataset", required=True)
    parser.add_argument("--artifact-root", default=str(SIDECAR_ROOT / "artifacts"))
    parser.add_argument("--version", default="v0.1.0")
    parser.add_argument("--output")
    args = parser.parse_args()
    metrics = evaluate(args.dataset, args.artifact_root, args.version)
    encoded = json.dumps(metrics, indent=2, sort_keys=True) + "\n"
    if args.output:
        Path(args.output).write_text(encoded, encoding="utf-8")
    print(encoded, end="")


if __name__ == "__main__":
    main()
