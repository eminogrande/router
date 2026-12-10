"""Load immutable XGBoost artifacts only after verifying their SHA-256 identity."""

from __future__ import annotations

import hashlib
import json
import os
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import xgboost as xgb

from stage1 import EMBEDDING_DIM, FEATURE_NAMES, MODEL_NUMERIC_FEATURE_NAMES

_VERSION = re.compile(r"v[0-9]+\.[0-9]+\.[0-9]+")
_SHA256 = re.compile(r"[0-9a-f]{64}")
DEFAULT_ARTIFACT_ROOT = Path(__file__).resolve().parent / "artifacts"


@dataclass(frozen=True)
class LoadedArtifact:
    artifact_id: str
    model_sha256: str
    policy_sha256: str
    manifest: dict[str, Any]
    model: xgb.XGBRegressor


def _file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def load_artifact(root: str | Path | None = None, version: str | None = None) -> LoadedArtifact:
    artifact_root = Path(root or os.environ.get("NURI_ARTIFACT_ROOT", DEFAULT_ARTIFACT_ROOT)).resolve()
    artifact_id = version or os.environ.get("NURI_ARTIFACT_VERSION", "v0.1.0")
    if not _VERSION.fullmatch(artifact_id):
        raise ValueError("invalid Nuri artifact version")
    directory = (artifact_root / artifact_id).resolve()
    if directory.parent != artifact_root or directory.is_symlink():
        raise ValueError("artifact escapes its immutable root")
    manifest_path = directory / "manifest.json"
    model_path = directory / "difficulty_xgb.json"
    if manifest_path.is_symlink() or model_path.is_symlink():
        raise ValueError("artifact files must not be symbolic links")
    manifest_bytes = manifest_path.read_bytes()
    manifest = json.loads(manifest_bytes)
    if not isinstance(manifest, dict) or manifest.get("schema_version") != "nuri_difficulty_v1":
        raise ValueError("unsupported Nuri artifact manifest")
    if manifest.get("artifact_id") != artifact_id or manifest.get("model_file") != model_path.name:
        raise ValueError("artifact identity does not match its directory")
    if manifest.get("embedding_dim") != EMBEDDING_DIM:
        raise ValueError("artifact embedding dimension mismatch")
    if manifest.get("stage1_features") != list(MODEL_NUMERIC_FEATURE_NAMES):
        raise ValueError("artifact Stage 1 feature mismatch")
    if manifest.get("feature_names") != list(FEATURE_NAMES):
        raise ValueError("artifact feature order mismatch")
    expected_sha256 = manifest.get("model_sha256")
    if not isinstance(expected_sha256, str) or not _SHA256.fullmatch(expected_sha256):
        raise ValueError("artifact has an invalid model digest")
    observed_sha256 = _file_sha256(model_path)
    if observed_sha256 != expected_sha256:
        raise ValueError("artifact model SHA-256 mismatch")
    model = xgb.XGBRegressor()
    model.load_model(model_path)
    model.n_jobs = 1
    if model.n_features_in_ != len(FEATURE_NAMES):
        raise ValueError("artifact model feature count mismatch")
    return LoadedArtifact(
        artifact_id=artifact_id,
        model_sha256=observed_sha256,
        policy_sha256=hashlib.sha256(manifest_bytes).hexdigest(),
        manifest=manifest,
        model=model,
    )
