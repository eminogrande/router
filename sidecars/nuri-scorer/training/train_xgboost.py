"""Train and write an immutable, SHA-256-verified Nuri difficulty artifact."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import sys
import tempfile
from pathlib import Path
from typing import Any, Iterable, Iterator, Mapping

import numpy as np
import xgboost as xgb

SIDECAR_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SIDECAR_ROOT))

from stage1 import EMBEDDING_DIM, FEATURE_NAMES  # noqa: E402
from stage1 import extract_stage1  # noqa: E402

try:
    from .build_dataset import bootstrap_examples
except ImportError:
    from build_dataset import bootstrap_examples


def read_jsonl(path: str | Path) -> list[dict[str, Any]]:
    with Path(path).open("r", encoding="utf-8") as handle:
        return [json.loads(line) for line in handle if line.strip()]


def iter_jsonl(path: str | Path) -> Iterator[dict[str, Any]]:
    with Path(path).open("r", encoding="utf-8") as handle:
        for line in handle:
            if line.strip():
                yield json.loads(line)


def feature_matrix(
    rows: Iterable[Mapping[str, Any]], *, embedding_dropout: float = 0.0, seed: int = 7
) -> tuple[np.ndarray, np.ndarray]:
    if not 0 <= embedding_dropout < 1:
        raise ValueError("embedding_dropout must be in [0, 1)")
    rng = np.random.default_rng(seed)
    features: list[list[float]] = []
    targets: list[float] = []
    for row in rows:
        target = float(row["difficulty"])
        if not np.isfinite(target) or not 0 <= target <= 1:
            raise ValueError("difficulty labels must be finite and in [0, 1]")
        raw_embedding = row.get("embedding")
        if not isinstance(raw_embedding, list) or len(raw_embedding) != EMBEDDING_DIM:
            raise ValueError("every training row needs a 512d embedding")
        embedding = np.asarray(raw_embedding, dtype=np.float32)
        if not np.isfinite(embedding).all():
            raise ValueError("training embeddings must be finite")
        available = not rng.random() < embedding_dropout
        if not available:
            embedding = np.zeros(EMBEDDING_DIM, dtype=np.float32)
        stage1 = extract_stage1(row)
        features.append(embedding.tolist() + stage1.numeric_features(available))
        targets.append(target)
    if not features:
        raise ValueError("training dataset is empty")
    matrix = np.asarray(features, dtype=np.float32)
    if matrix.shape[1] != len(FEATURE_NAMES):
        raise ValueError("training feature order mismatch")
    return matrix, np.asarray(targets, dtype=np.float32)


def train(matrix: np.ndarray, targets: np.ndarray) -> xgb.Booster:
    """Train with XGBoost's native API, avoiding an undeclared sklearn dependency."""
    training = xgb.DMatrix(matrix, label=targets, feature_names=list(FEATURE_NAMES))
    return xgb.train(
        {
            "objective": "reg:squarederror",
            "max_depth": 3,
            "eta": 0.25,
            "min_child_weight": 2,
            "subsample": 1.0,
            "colsample_bytree": 1.0,
            "lambda": 2.0,
            "tree_method": "hist",
            "seed": 7,
            "nthread": 1,
        },
        training,
        num_boost_round=12,
    )


def write_artifact(
    model: xgb.Booster,
    *,
    output_root: str | Path,
    version: str,
    training_rows: int,
    bootstrap: bool,
) -> Path:
    root = Path(output_root).resolve()
    root.mkdir(parents=True, exist_ok=True)
    destination = root / version
    if destination.exists():
        raise FileExistsError(f"immutable artifact already exists: {destination}")
    temporary = Path(tempfile.mkdtemp(prefix=f".{version}.", dir=root))
    try:
        model_path = temporary / "difficulty_xgb.json"
        model.save_model(model_path)
        model_sha256 = hashlib.sha256(model_path.read_bytes()).hexdigest()
        manifest = {
            "schema_version": "nuri_difficulty_v1",
            "artifact_id": version,
            "model_file": model_path.name,
            "model_sha256": model_sha256,
            "embedding_dim": EMBEDDING_DIM,
            "feature_names": list(FEATURE_NAMES),
            "stage1_features": [
                "estimated_input_tokens",
                "has_tools",
                "consecutive_tool_errors",
                "turn_index",
                "has_images",
                "session_pinned",
                "prompt_chars",
                "latest_user_chars",
                "message_count",
                "tool_call_count",
                "embedding_available",
            ],
            "target": "1_minus_mean_available_model_score",
            "training_rows": training_rows,
            "bootstrap": bootstrap,
        }
        (temporary / "manifest.json").write_text(
            json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8"
        )
        os.replace(temporary, destination)
    except Exception:
        shutil.rmtree(temporary, ignore_errors=True)
        raise
    return destination


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dataset", help="JSONL from build_dataset.py")
    parser.add_argument("--bootstrap", action="store_true")
    parser.add_argument("--samples", type=int, default=96)
    parser.add_argument("--output-root", default=str(SIDECAR_ROOT / "artifacts"))
    parser.add_argument("--version", default="v0.1.0")
    parser.add_argument("--embedding-dropout", type=float, default=0.10)
    args = parser.parse_args()
    if not args.bootstrap and not args.dataset:
        parser.error("--dataset is required unless --bootstrap is used")
    rows = bootstrap_examples(args.samples) if args.bootstrap else read_jsonl(args.dataset)
    matrix, targets = feature_matrix(rows, embedding_dropout=args.embedding_dropout)
    model = train(matrix, targets)
    destination = write_artifact(
        model,
        output_root=args.output_root,
        version=args.version,
        training_rows=len(rows),
        bootstrap=args.bootstrap,
    )
    total_bytes = sum(path.stat().st_size for path in destination.iterdir())
    print(json.dumps({"artifact": str(destination), "rows": len(rows), "bytes": total_bytes}))


if __name__ == "__main__":
    main()
