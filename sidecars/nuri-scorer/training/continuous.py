#!/usr/bin/env python3
"""Continuous Nuri improvement loop: collect, measure, retrain, promote.

Every step is read-only against production and fail closed: collection stores
hashes and metadata only, measurement rewrites the capability table only after a
clean evaluation, retraining writes a new immutable artifact version, and
promotion swaps the ``NURI_ARTIFACT_VERSION`` default only when the new artifact
beats the current one on the holdout and its own per-row inference p95 stays
inside the route-latency budget. The p95 of collected live turns measures the
router that is already deployed, so it is reported and must be inside the budget
too, but it never stands in for the candidate's own speed.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Iterable, Mapping, Optional, Sequence

TRAINING_ROOT = Path(__file__).resolve().parent
SIDECAR_ROOT = TRAINING_ROOT.parent
REPO_ROOT = SIDECAR_ROOT.parents[1]
BENCH_ROOT = REPO_ROOT / "bench" / "nuri"
for _path in (SIDECAR_ROOT, TRAINING_ROOT):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

DEFAULT_HOST = "116.203.208.144"
DEFAULT_CONTROL_SOCKET = "/tmp/nuri-auto-144-ctl"
DEFAULT_CONTAINER = "nuri-router-postgres-1"
DEFAULT_COLLECTED = REPO_ROOT / ".context" / "nuri" / "collected-turns.jsonl"
DEFAULT_ARTIFACT_ROOT = SIDECAR_ROOT / "artifacts"
DEFAULT_CORPUS = Path("/tmp/nuri/train.jsonl")
DEFAULT_HOLDOUT = Path("/tmp/nuri/holdout.jsonl")
DEFAULT_CONFIG = REPO_ROOT / "config" / "nuri-models.yaml"
DEFAULT_MEASURE_URL = "https://auto.paymentrequired.com"
DEFAULT_SWAP_FILES = (
    SIDECAR_ROOT / "artifacts.py",
    REPO_ROOT / "docker-compose.nuri.yml",
    REPO_ROOT / "deploy" / "nuri" / "docker-compose.prod.yml",
)
DEFAULT_MIN_HOLDOUT_ROWS = 300
MAX_P95_MS = 50.0
CAPTURE_MODES = ("off", "hashed", "full")
HASH = re.compile(r"[0-9a-f]{64}")
MAX_LABEL_CHARS = 128
FORBIDDEN_FIELDS = frozenset(
    {
        "content",
        "context_snapshot",
        "embed_input",
        "latest_user_text",
        "messages",
        "prompt",
        "prompt_text",
        "request_body",
        "response_body",
        "text",
    }
)
COLLECT_FIELDS = (
    "prompt_hash",
    "routed_model",
    "route_latency_ms",
    "total_latency_ms",
    "error_class",
    "outcome",
    "upstream_status_code",
    "stop_reason",
    "turn_type",
    "strategy",
    "capture_mode",
    "captured_at",
)


def _load_module(name: str, path: Path) -> Any:
    spec = importlib.util.spec_from_file_location(name, path)
    if spec is None or spec.loader is None:
        raise ImportError("cannot load %s" % path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


def bench_promote() -> Any:
    return _load_module("nuri_bench_promote", BENCH_ROOT / "promote.py")


def bench_latency() -> Any:
    return _load_module("nuri_bench_latency", BENCH_ROOT / "latency.py")


def collect_sql(hours: int, limit: int, deployment_mode: str) -> str:
    """Read-only query that hashes prompt identity server-side and selects no content."""
    if hours <= 0 or limit <= 0:
        raise ValueError("hours and limit must be positive")
    if deployment_mode not in CAPTURE_MODES:
        raise ValueError("deployment capture mode must be off, hashed, or full")
    fingerprint = (
        "coalesce(t.session_id, '') || '|' || coalesce(encode(t.session_key, 'hex'), '') || '|' || "
        "coalesce(t.turn_type, '') || '|' || coalesce(t.embed_input, '') || '|' || "
        "coalesce(t.estimated_input_tokens::text, '')"
    )
    return (
        "BEGIN READ ONLY; "
        "SELECT coalesce(json_agg(turns), '[]'::json)::text FROM ("
        "SELECT encode(sha256(convert_to(%s, 'UTF8')), 'hex') AS prompt_hash, "
        "t.decision_model AS routed_model, t.route_latency_ms, t.total_latency_ms, "
        "a.error_class, a.outcome, t.upstream_status_code, t.stop_reason, t.turn_type, "
        "t.effective_strategy AS strategy, t.timestamp AS captured_at, "
        "coalesce(i.content_capture_mode, '%s') AS capture_mode "
        "FROM router.model_router_request_telemetry t "
        "LEFT JOIN router.model_router_inference_attempts a "
        "ON a.installation_id = t.installation_id AND a.request_id = t.request_id "
        "AND a.attempt_index = 0 "
        "LEFT JOIN router.model_router_installations i ON i.id = t.installation_id "
        "WHERE t.span_type = 'router.upstream' AND t.timestamp >= now() - interval '%d hours' "
        "ORDER BY t.timestamp DESC LIMIT %d"
        ") turns; COMMIT;" % (fingerprint, deployment_mode, hours, limit)
    )


def _optional_label(value: object) -> Optional[str]:
    if not isinstance(value, str):
        return None
    label = value.strip()
    if not label or len(label) > MAX_LABEL_CHARS:
        return None
    return label


def _optional_int(value: object) -> Optional[int]:
    if isinstance(value, bool) or not isinstance(value, int):
        return None
    return value


def sanitize_row(row: object) -> Optional[dict[str, Any]]:
    """Keep hashes and metadata only; drop anything that could carry prompt content."""
    if not isinstance(row, Mapping):
        return None
    if any(key in row for key in FORBIDDEN_FIELDS):
        return None
    prompt_hash = row.get("prompt_hash")
    if not isinstance(prompt_hash, str) or not HASH.fullmatch(prompt_hash):
        return None
    capture_mode = row.get("capture_mode")
    if capture_mode not in CAPTURE_MODES:
        return None
    captured_at = _optional_label(row.get("captured_at"))
    routed_model = _optional_label(row.get("routed_model"))
    if captured_at is None or routed_model is None:
        return None
    return {
        "prompt_hash": prompt_hash,
        "routed_model": routed_model,
        "route_latency_ms": _optional_int(row.get("route_latency_ms")),
        "total_latency_ms": _optional_int(row.get("total_latency_ms")),
        "error_class": _optional_label(row.get("error_class")),
        "outcome": _optional_label(row.get("outcome")),
        "upstream_status_code": _optional_int(row.get("upstream_status_code")),
        "stop_reason": _optional_label(row.get("stop_reason")),
        "turn_type": _optional_label(row.get("turn_type")),
        "strategy": _optional_label(row.get("strategy")),
        "capture_mode": capture_mode,
        "captured_at": captured_at,
    }


def read_collected(path: str | Path) -> list[dict[str, Any]]:
    """Read collected turns, skipping any line that is not one sanitized object."""
    source = Path(path)
    if not source.is_file():
        return []
    rows: list[dict[str, Any]] = []
    with source.open("r", encoding="utf-8") as handle:
        for line in handle:
            if not line.strip():
                continue
            try:
                row = sanitize_row(json.loads(line))
            except json.JSONDecodeError:
                continue
            if row is not None and set(row) == set(COLLECT_FIELDS):
                rows.append(row)
    return rows


def append_collected(path: str | Path, rows: Iterable[Mapping[str, Any]]) -> int:
    """Append unseen turns; existing lines are never rewritten."""
    destination = Path(path)
    seen = {
        (row["prompt_hash"], row["captured_at"], row["routed_model"])
        for row in read_collected(destination)
    }
    fresh: list[Mapping[str, Any]] = []
    for row in rows:
        key = (row["prompt_hash"], row["captured_at"], row["routed_model"])
        if key in seen:
            continue
        seen.add(key)
        fresh.append(row)
    if fresh:
        destination.parent.mkdir(parents=True, exist_ok=True)
        with destination.open("a", encoding="utf-8") as handle:
            for row in fresh:
                handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")
    return len(fresh)


def nearest_rank_p95(values: Sequence[float]) -> Optional[float]:
    """Nearest-rank p95 in milliseconds, or None without samples."""
    if not values:
        return None
    return bench_latency().percentile(values, 0.95)


def route_p95_ms(rows: Sequence[Mapping[str, Any]]) -> Optional[float]:
    """Nearest-rank p95 route latency over collected turns, or None without samples."""
    values = [
        float(row["route_latency_ms"])
        for row in rows
        if isinstance(row.get("route_latency_ms"), int)
        and not isinstance(row.get("route_latency_ms"), bool)
        and row["route_latency_ms"] >= 0
    ]
    return nearest_rank_p95(values)


def fetch_turns(args: argparse.Namespace) -> list[dict[str, Any]]:
    sql = collect_sql(args.hours, args.limit, args.deployment_capture_mode)
    remote = "docker exec %s psql -q -U router -d router -tAc %s" % (
        shlex.quote(args.container),
        shlex.quote(sql),
    )
    command = [
        "ssh",
        "-S",
        args.control_socket,
        "-o",
        "BatchMode=yes",
        args.host,
        remote,
    ]
    result = subprocess.run(command, capture_output=True, text=True, timeout=args.timeout)
    if result.returncode != 0:
        raise SystemExit("fail closed: collection query failed: %s" % result.stderr.strip()[:200])
    payload = result.stdout.strip()
    if not payload:
        raise SystemExit("fail closed: collection query returned no payload")
    try:
        rows = json.loads(payload)
    except json.JSONDecodeError as exc:
        raise SystemExit("fail closed: collection payload was not JSON: %s" % exc) from None
    if not isinstance(rows, list):
        raise SystemExit("fail closed: collection payload was not a list")
    return rows


def run_collect(args: argparse.Namespace) -> int:
    rows = fetch_turns(args)
    sanitized = [row for row in (sanitize_row(raw) for raw in rows) if row is not None]
    appended = append_collected(args.output, sanitized)
    print(
        json.dumps(
            {
                "fetched": len(rows),
                "sanitized": len(sanitized),
                "dropped": len(rows) - len(sanitized),
                "appended": appended,
                "output": str(args.output),
            },
            sort_keys=True,
        )
    )
    return 0


def run_measure(args: argparse.Namespace) -> int:
    config = Path(args.config)
    if not config.is_file():
        raise SystemExit("fail closed: model config is missing: %s" % config)
    if not args.dry_run and not os.environ.get("WEAVE_ROUTER_KEY"):
        raise SystemExit("fail closed: set WEAVE_ROUTER_KEY before measuring live models")
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    report = Path(args.output) if args.output else REPO_ROOT / ".context" / "nuri" / (
        "measure-%s.json" % stamp
    )
    report.parent.mkdir(parents=True, exist_ok=True)
    measured = config.parent / (".%s.measure-%s" % (config.name, stamp))
    shutil.copyfile(config, measured)
    command = [
        sys.executable,
        str(BENCH_ROOT / "eval_model.py"),
        "--all-enabled",
        "--url",
        args.url,
        "--config",
        str(measured),
        "--update-config",
        str(measured),
        "--output",
        str(report),
        "--limit",
        str(args.limit),
        "--concurrency",
        str(args.concurrency),
    ]
    if args.dry_run:
        command.append("--dry-run")
    try:
        result = subprocess.run(command, cwd=REPO_ROOT, capture_output=True, text=True)
        if result.returncode != 0:
            raise SystemExit(
                "fail closed: evaluation failed: %s" % result.stderr.strip()[-400:]
            )
        if not args.dry_run:
            os.replace(measured, config)
    finally:
        if measured.exists():
            measured.unlink()
    print(
        json.dumps(
            {
                "config": str(config),
                "report": str(report),
                "config_updated": not args.dry_run,
            },
            sort_keys=True,
        )
    )
    return 0


def predict_row(model: Any, row: Any) -> Any:
    """One single-row prediction through the same call the serving scorer uses."""
    if hasattr(model, "inplace_predict"):
        return model.inplace_predict(row)
    return model.predict(row)


def timed_predictions(model: Any, matrix: Any) -> tuple[list[Any], list[float]]:
    """Predict one row at a time and return the raw predictions with each call's milliseconds."""
    predictions: list[Any] = []
    latencies: list[float] = []
    for index in range(len(matrix)):
        row = matrix[index : index + 1]
        started = time.perf_counter()
        raw = predict_row(model, row)
        latencies.append((time.perf_counter() - started) * 1000.0)
        predictions.append(raw)
    return predictions, latencies


def holdout_error(dataset: str | Path, artifact_root: str | Path, version: str) -> dict[str, Any]:
    """Holdout mean absolute error and own per-row inference p95 of one artifact."""
    import numpy as np

    from artifacts import load_artifact
    from train_xgboost import feature_matrix, read_jsonl

    rows = read_jsonl(dataset)
    matrix, targets = feature_matrix(rows)
    artifact = load_artifact(artifact_root, version)
    raw, latencies = timed_predictions(artifact.model, matrix)
    predictions = np.clip(np.asarray(raw, dtype=float).reshape(-1), 0.0, 1.0)
    errors = predictions - np.asarray(targets, dtype=float).reshape(-1)
    return {
        "artifact_id": version,
        "rows": len(rows),
        "mae": float(np.mean(np.abs(errors))),
        "p95_ms": nearest_rank_p95(latencies),
    }


def _read_jsonl(path: Path) -> list[dict[str, Any]]:
    if not path.is_file():
        raise SystemExit("fail closed: dataset is missing: %s" % path)
    with path.open("r", encoding="utf-8") as handle:
        return [json.loads(line) for line in handle if line.strip()]


def run_retrain(args: argparse.Namespace) -> int:
    promote = bench_promote()
    version = args.version or promote.next_version(args.artifact_root)
    try:
        promote.assert_new_version(args.artifact_root, version)
    except (FileExistsError, ValueError) as exc:
        raise SystemExit("fail closed: %s" % exc) from None
    corpus = _read_jsonl(Path(args.corpus))
    labelled: list[dict[str, Any]] = []
    for extra in args.labelled:
        labelled.extend(_read_jsonl(Path(extra)))
    rows = corpus + labelled
    if not rows:
        raise SystemExit("fail closed: training dataset is empty")

    from train_xgboost import feature_matrix, train, write_artifact

    matrix, targets = feature_matrix(rows, embedding_dropout=args.embedding_dropout)
    model = train(matrix, targets)
    destination = write_artifact(
        model,
        output_root=args.artifact_root,
        version=version,
        training_rows=len(rows),
        bootstrap=False,
    )
    print(
        json.dumps(
            {
                "artifact": str(destination),
                "version": version,
                "corpus_rows": len(corpus),
                "labelled_rows": len(labelled),
                "rows": len(rows),
            },
            sort_keys=True,
        )
    )
    return 0


def run_promote(args: argparse.Namespace) -> int:
    promote = bench_promote()
    if not Path(args.holdout).is_file():
        raise SystemExit("fail closed: holdout dataset is missing: %s" % args.holdout)
    baseline_path = Path(args.baseline_metrics)
    if not baseline_path.is_file():
        raise SystemExit("fail closed: baseline metrics are missing: %s" % baseline_path)
    try:
        baseline_payload = json.loads(baseline_path.read_text(encoding="utf-8"))
        if not isinstance(baseline_payload, dict):
            raise ValueError("baseline metrics must be one object")
        baseline = promote.holdout_metrics(baseline_payload.get("holdout_mae"))
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        raise SystemExit("fail closed: %s" % exc) from None

    try:
        candidate = holdout_error(args.holdout, args.artifact_root, args.candidate_version)
        current = holdout_error(args.holdout, args.artifact_root, args.current_version)
    except (OSError, ValueError, KeyError) as exc:
        raise SystemExit("fail closed: holdout evaluation failed: %s" % exc) from None
    if min(int(candidate["rows"]), int(current["rows"])) < args.min_holdout_rows:
        raise SystemExit(
            "fail closed: holdout needs at least %d rows" % args.min_holdout_rows
        )
    route_p95 = route_p95_ms(read_collected(args.collected))
    if route_p95 is None:
        raise SystemExit("fail closed: no collected route latency to measure")
    if not route_p95 < args.max_p95_ms:
        raise SystemExit(
            "fail closed: live route p95 %.3f ms is not under the %.3f ms budget"
            % (route_p95, args.max_p95_ms)
        )

    try:
        candidate_metrics = promote.holdout_metrics(candidate["mae"], candidate["p95_ms"])
        current_metrics = promote.holdout_metrics(current["mae"])
    except ValueError as exc:
        raise SystemExit("fail closed: %s" % exc) from None
    allowed, reason = promote.promotion_decision(
        candidate_metrics, current_metrics, baseline, args.max_p95_ms
    )
    if not allowed:
        raise SystemExit("fail closed: %s" % reason)

    artifact = Path(args.artifact_root) / args.candidate_version
    if artifact.is_symlink() or not artifact.is_dir():
        raise SystemExit("fail closed: candidate artifact is missing")

    files = [Path(path) for path in (args.swap_file or DEFAULT_SWAP_FILES)]
    try:
        if args.apply:
            swapped = promote.swap_default(
                files, args.current_version, args.candidate_version
            )
        else:
            promote.plan_swap(files, args.current_version, args.candidate_version)
            swapped = []
    except (OSError, ValueError) as exc:
        raise SystemExit("fail closed: %s" % exc) from None

    print(
        json.dumps(
            {
                "promoted": args.candidate_version,
                "previous": args.current_version,
                "applied": bool(args.apply),
                "candidate_mae": candidate["mae"],
                "current_mae": current["mae"],
                "candidate_inference_p95_ms": candidate["p95_ms"],
                "current_inference_p95_ms": current["p95_ms"],
                "p95_route_ms": route_p95,
                "reason": reason,
                "files": swapped,
            },
            sort_keys=True,
        )
    )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    collect = sub.add_parser("collect", help="append routed turns as hashes and metadata")
    collect.add_argument("--host", default=DEFAULT_HOST)
    collect.add_argument("--control-socket", default=DEFAULT_CONTROL_SOCKET)
    collect.add_argument("--container", default=DEFAULT_CONTAINER)
    collect.add_argument("--hours", type=int, default=168)
    collect.add_argument("--limit", type=int, default=5000)
    collect.add_argument("--timeout", type=float, default=120.0)
    collect.add_argument("--deployment-capture-mode", default="off", choices=CAPTURE_MODES)
    collect.add_argument("--output", type=Path, default=DEFAULT_COLLECTED)
    collect.set_defaults(handler=run_collect)

    measure = sub.add_parser("measure", help="measure live capabilities into the model table")
    measure.add_argument("--url", default=DEFAULT_MEASURE_URL)
    measure.add_argument("--config", type=Path, default=DEFAULT_CONFIG)
    measure.add_argument("--output", type=Path)
    measure.add_argument("--limit", type=int, default=30)
    measure.add_argument("--concurrency", type=int, default=2)
    measure.add_argument("--dry-run", action="store_true")
    measure.set_defaults(handler=run_measure)

    retrain = sub.add_parser("retrain", help="write a new immutable artifact version")
    retrain.add_argument("--corpus", type=Path, default=DEFAULT_CORPUS)
    retrain.add_argument("--labelled", action="append", default=[])
    retrain.add_argument("--artifact-root", type=Path, default=DEFAULT_ARTIFACT_ROOT)
    retrain.add_argument("--version")
    retrain.add_argument("--embedding-dropout", type=float, default=0.10)
    retrain.set_defaults(handler=run_retrain)

    promote_parser = sub.add_parser("promote", help="gate and swap the default artifact version")
    promote_parser.add_argument("--candidate-version", required=True)
    promote_parser.add_argument("--current-version", required=True)
    promote_parser.add_argument("--holdout", type=Path, default=DEFAULT_HOLDOUT)
    promote_parser.add_argument("--baseline-metrics", type=Path, required=True)
    promote_parser.add_argument("--collected", type=Path, default=DEFAULT_COLLECTED)
    promote_parser.add_argument("--artifact-root", type=Path, default=DEFAULT_ARTIFACT_ROOT)
    promote_parser.add_argument("--min-holdout-rows", type=int, default=DEFAULT_MIN_HOLDOUT_ROWS)
    promote_parser.add_argument("--max-p95-ms", type=float, default=MAX_P95_MS)
    promote_parser.add_argument("--swap-file", action="append", default=[])
    promote_parser.add_argument("--apply", action="store_true")
    promote_parser.set_defaults(handler=run_promote)
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    return int(args.handler(args))


if __name__ == "__main__":
    raise SystemExit(main())
