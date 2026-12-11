#!/usr/bin/env python3
"""Fail-closed Nuri artifact promotion: holdout win, latency budget, immutable swap.

Standard library only. The gate itself lives in ``gates.promotion_gate``; this
module maps holdout error and measured route latency onto that gate's metric
names, picks the next immutable artifact version, and rewrites the
``NURI_ARTIFACT_VERSION`` default only after every gate passes.
"""

from __future__ import annotations

import argparse
import json
import math
import os
import re
import sys
import tempfile
from pathlib import Path
from typing import Mapping, Optional, Sequence

NURI_ROOT = Path(__file__).resolve().parent
if str(NURI_ROOT) not in sys.path:
    sys.path.insert(0, str(NURI_ROOT))

import gates  # noqa: E402

VERSION = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")
SWAP_VARIABLE = "NURI_ARTIFACT_VERSION"
MAX_P95_MS = 50.0


def holdout_score(mae: object) -> float:
    """Map holdout mean absolute error onto the gate's higher-is-better score."""
    if isinstance(mae, bool) or not isinstance(mae, (int, float)):
        raise ValueError("holdout MAE must be a finite number in [0, 1]")
    value = float(mae)
    if not math.isfinite(value) or not 0.0 <= value <= 1.0:
        raise ValueError("holdout MAE must be a finite number in [0, 1]")
    return 1.0 - value


def holdout_metrics(mae: object, p95_ms: object = None) -> dict[str, float]:
    """Build a gate metrics mapping from holdout MAE and optional p95 latency."""
    metrics = {"quality_cost_score": holdout_score(mae)}
    if p95_ms is not None:
        if isinstance(p95_ms, bool) or not isinstance(p95_ms, (int, float)):
            raise ValueError("p95 route latency must be a finite number")
        latency = float(p95_ms)
        if not math.isfinite(latency):
            raise ValueError("p95 route latency must be a finite number")
        metrics["p95_ms"] = latency
    return metrics


def promotion_decision(
    candidate: Mapping[str, object],
    current: Mapping[str, object],
    baseline: Mapping[str, object],
    max_p95_ms: float = MAX_P95_MS,
) -> tuple[bool, str]:
    """Return whether the candidate may replace the current default, and why."""
    if not all(isinstance(metrics, Mapping) for metrics in (candidate, current, baseline)):
        return False, "candidate, current, and baseline metrics must all be mappings"
    try:
        allowed = gates.promotion_gate(candidate, current, baseline, max_p95_ms)
    except (TypeError, ValueError) as exc:
        return False, "gate rejected the metrics: %s" % exc
    if not allowed:
        return False, "candidate does not beat current and baseline inside the latency budget"
    return True, "candidate beats current and baseline inside the latency budget"


def next_version(root: str | Path) -> str:
    """Return the next patch version above every immutable artifact on disk."""
    root_path = Path(root)
    if not root_path.is_dir():
        raise ValueError("artifact root does not exist: %s" % root_path)
    versions = [
        tuple(int(part) for part in match.groups())
        for path in root_path.iterdir()
        if path.is_dir() and (match := VERSION.fullmatch(path.name))
    ]
    if not versions:
        raise ValueError("no existing artifact versions to promote from")
    major, minor, patch = max(versions)
    return "v%d.%d.%d" % (major, minor, patch + 1)


def assert_new_version(root: str | Path, version: str) -> None:
    """Refuse to write over an artifact version that already exists."""
    if not isinstance(version, str) or not VERSION.fullmatch(version):
        raise ValueError("artifact version must be vMAJOR.MINOR.PATCH")
    destination = Path(root) / version
    if destination.exists() or destination.is_symlink():
        raise FileExistsError("immutable artifact already exists: %s" % destination)


def plan_swap(
    files: Sequence[str | Path], expected: str, new: str
) -> list[tuple[Path, str]]:
    """Return rewritten file contents, refusing any file that has drifted."""
    if not VERSION.fullmatch(expected or ""):
        raise ValueError("expected default version must be vMAJOR.MINOR.PATCH")
    if not VERSION.fullmatch(new or ""):
        raise ValueError("new default version must be vMAJOR.MINOR.PATCH")
    if new == expected:
        raise ValueError("new default version must differ from the current default")
    if not files:
        raise ValueError("no files selected for the default swap")
    plans: list[tuple[Path, str]] = []
    for raw in files:
        path = Path(raw)
        text = path.read_text(encoding="utf-8")
        rewritten: list[str] = []
        touched = False
        for line in text.splitlines(keepends=True):
            if SWAP_VARIABLE not in line:
                rewritten.append(line)
                continue
            if expected not in line:
                raise ValueError(
                    "%s does not carry the expected default %s" % (path.name, expected)
                )
            rewritten.append(line.replace(expected, new))
            touched = True
        if not touched:
            raise ValueError("%s does not set %s" % (path.name, SWAP_VARIABLE))
        plans.append((path, "".join(rewritten)))
    return plans


def _write_atomic(path: Path, text: str) -> None:
    mode = path.stat().st_mode
    with tempfile.NamedTemporaryFile(
        "w", encoding="utf-8", dir=path.parent, prefix=path.name + ".", delete=False
    ) as handle:
        handle.write(text)
        temporary = Path(handle.name)
    try:
        os.chmod(temporary, mode)
        os.replace(temporary, path)
    finally:
        if temporary.exists():
            temporary.unlink()


def swap_default(files: Sequence[str | Path], expected: str, new: str) -> list[str]:
    """Rewrite the NURI_ARTIFACT_VERSION default in every file, or write nothing."""
    plans = plan_swap(files, expected, new)
    for path, text in plans:
        _write_atomic(path, text)
    return [str(path) for path, _ in plans]


def _load_metrics(path: Path) -> dict[str, float]:
    payload = json.loads(Path(path).read_text(encoding="utf-8"))
    if not isinstance(payload, dict):
        raise ValueError("%s must contain one metrics object" % Path(path).name)
    if "holdout_mae" not in payload:
        raise ValueError("%s is missing holdout_mae" % Path(path).name)
    return holdout_metrics(payload["holdout_mae"], payload.get("p95_ms"))


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate-metrics", required=True, type=Path)
    parser.add_argument("--current-metrics", required=True, type=Path)
    parser.add_argument("--baseline-metrics", required=True, type=Path)
    parser.add_argument("--artifact-root", required=True, type=Path)
    parser.add_argument("--version", required=True)
    parser.add_argument("--expected-current", required=True)
    parser.add_argument("--swap-file", action="append", default=[])
    parser.add_argument("--max-p95-ms", type=float, default=MAX_P95_MS)
    parser.add_argument("--apply", action="store_true", help="rewrite the default version")
    args = parser.parse_args(argv)

    try:
        candidate = _load_metrics(args.candidate_metrics)
        current = _load_metrics(args.current_metrics)
        baseline = _load_metrics(args.baseline_metrics)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print("fail closed: %s" % exc, file=sys.stderr)
        return 1

    allowed, reason = promotion_decision(candidate, current, baseline, args.max_p95_ms)
    if not allowed:
        print("fail closed: %s" % reason, file=sys.stderr)
        return 1

    artifact = Path(args.artifact_root) / args.version
    if artifact.is_symlink() or not artifact.is_dir():
        print("fail closed: candidate artifact %s is missing" % args.version, file=sys.stderr)
        return 1

    try:
        files = args.swap_file or []
        if args.apply:
            swapped = swap_default(files, args.expected_current, args.version)
        else:
            plan_swap(files, args.expected_current, args.version)
            swapped = []
    except (OSError, ValueError) as exc:
        print("fail closed: %s" % exc, file=sys.stderr)
        return 1

    print(
        json.dumps(
            {
                "promoted": args.version,
                "previous": args.expected_current,
                "applied": bool(args.apply),
                "reason": reason,
                "files": swapped,
            },
            sort_keys=True,
        )
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
