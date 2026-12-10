"""Optional digest verification for an immutable ONNX release."""

from __future__ import annotations

import hashlib
import hmac
import os
import re
from pathlib import Path
from typing import Final

ONNX_SHA256_ENV: Final = "NURI_EMBEDDER_ONNX_SHA256"
_SHA256: Final = re.compile(r"[0-9a-f]{64}")


def verify_release(
    model_path: str | Path,
    expected_sha256: str | None = None,
) -> str:
    """Return the graph digest, enforcing an exact lowercase SHA-256 pin if set."""
    expected = os.getenv(ONNX_SHA256_ENV) if expected_sha256 is None else expected_sha256
    if expected is not None and not _SHA256.fullmatch(expected):
        raise ValueError(f"{ONNX_SHA256_ENV} must be 64 lowercase hex characters")
    digest = hashlib.sha256()
    with Path(model_path).open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    observed = digest.hexdigest()
    if expected is not None and not hmac.compare_digest(observed, expected):
        raise ValueError("ONNX model digest does not match the pinned release")
    return observed
