#!/usr/bin/env python3
"""Offline audit of task-domain labels and the frozen domain candidate.

No network calls, model calls or runtime scorer changes. Evaluation labels
(category, expected_tier, target_difficulty) are never included in the
request passed to either classifier.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import random
import statistics
import sys
import time
from collections import defaultdict
from pathlib import Path
from typing import Any, Callable, Mapping, Sequence

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
for _path in (HERE, ROOT / "sidecars" / "nuri-scorer"):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

from eval_model import DOMAINS, prompt_domain  # noqa: E402
from latency import load_prompts as _load_prompts_raw, percentile  # noqa: E402

HOLDOUT = HERE / "holdout" / "prompts.jsonl"
GO_TASKS = HERE / "go_tasks" / "prompts.jsonl"
_DISALLOWED_REQUEST_KEYS = {
    "category",
    "expected_tier",
    "target_difficulty",
    "expected_domain",
    "domain_label",
}


def _validated_records(
    records: Sequence[Mapping[str, Any]],
) -> list[tuple[str, Mapping[str, Any]]]:
    validated: list[tuple[str, Mapping[str, Any]]] = []
    seen: set[str] = set()
    for index, record in enumerate(records, start=1):
        if not isinstance(record, Mapping):
            raise ValueError(f"prompt record {index} must be an object")
        raw_id = record.get("id")
        if not isinstance(raw_id, str) or not raw_id.strip():
            raise ValueError(f"invalid prompt id at record {index}")
        record_id = raw_id.strip()
        if record_id in seen:
            raise ValueError(f"duplicate prompt id: {record_id}")
        seen.add(record_id)
        validated.append((record_id, record))
    return validated


def load_prompts(path: Path) -> list[dict[str, Any]]:
    records = _load_prompts_raw(path)
    _validated_records(records)
    return records


def _sidecar_request() -> Callable[[Mapping[str, Any]], dict[str, Any]]:
    from pref_ab import sidecar_request

    return sidecar_request


def _stage1():
    from stage1 import extract_stage1

    return extract_stage1


def _baseline_classifier() -> Callable[[Mapping[str, Any], Any], str]:
    from scorer import classify_task_domain

    return classify_task_domain


def _candidate_classifier() -> Callable[[Mapping[str, Any], Any], str]:
    from domain_candidate import classify_task_domain_candidate

    return classify_task_domain_candidate


def _candidate_version() -> str:
    from domain_candidate import CANDIDATE_VERSION, candidate_fingerprint

    return f"{CANDIDATE_VERSION}:{candidate_fingerprint()}"


def build_request(record: Mapping[str, Any]) -> dict[str, Any]:
    request = _sidecar_request()(record)
    leaked = _DISALLOWED_REQUEST_KEYS.intersection(request)
    if leaked:
        raise AssertionError(f"evaluation labels leaked into request: {sorted(leaked)}")
    return request


def _predict(request: Mapping[str, Any], name: str) -> str:
    features = _stage1()(request)
    if name == "baseline":
        return _baseline_classifier()(request, features)
    if name == "candidate":
        return _candidate_classifier()(request, features)
    raise ValueError(f"unknown classifier: {name}")


def _confusion(rows: Sequence[Mapping[str, Any]]) -> dict[str, dict[str, int]]:
    matrix = {left: {right: 0 for right in DOMAINS} for left in DOMAINS}
    for row in rows:
        expected, predicted = row["expected"], row["predicted"]
        if expected in matrix and predicted in matrix:
            matrix[expected][predicted] += 1
    return matrix


def metrics(rows: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    matrix = _confusion(rows)
    per_domain: dict[str, dict[str, float | int]] = {}
    f1_values = []
    for domain in DOMAINS:
        support = sum(matrix[domain].values())
        predicted_total = sum(matrix[other][domain] for other in DOMAINS)
        true_positive = matrix[domain][domain]
        precision = true_positive / predicted_total if predicted_total else 0.0
        recall = true_positive / support if support else 0.0
        f1 = (
            2 * precision * recall / (precision + recall)
            if precision + recall
            else 0.0
        )
        per_domain[domain] = {
            "support": support,
            "precision": round(precision, 4),
            "recall": round(recall, 4),
            "f1": round(f1, 4),
        }
        if support:
            f1_values.append(f1)
    total = len(rows)
    correct = sum(row["expected"] == row["predicted"] for row in rows)
    return {
        "count": total,
        "accuracy": round(correct / total, 4) if total else 0.0,
        "macro_f1": round(statistics.fmean(f1_values), 4) if f1_values else 0.0,
        "per_domain": per_domain,
        "confusion_matrix": matrix,
    }


def classification_rows(
    records: Sequence[Mapping[str, Any]],
    classifier: str,
    labels: Mapping[str, str] | None = None,
) -> list[dict[str, Any]]:
    rows = []
    for record_id, record in _validated_records(records):
        request = build_request(record)
        expected = (
            labels[record_id]
            if labels is not None
            else prompt_domain(record)
        )
        rows.append(
            {
                "id": record_id,
                "category": str(record.get("category") or ""),
                "expected": expected,
                "predicted": _predict(request, classifier),
            }
        )
    return rows


def disagreements(rows: Sequence[Mapping[str, Any]]) -> list[dict[str, Any]]:
    return [
        {
            "id": row["id"],
            "category": row["category"],
            "expected": row["expected"],
            "predicted": row["predicted"],
        }
        for row in rows
        if row["expected"] != row["predicted"]
    ]


def load_independent_labels(path: Path) -> dict[str, str]:
    """Load operator-supplied labels; provenance is not verified."""
    labels: dict[str, str] = {}
    for line_number, line in enumerate(
        path.read_text(encoding="utf-8").splitlines(), start=1
    ):
        if not line.strip():
            continue
        item = json.loads(line)
        if not isinstance(item, Mapping):
            raise ValueError(f"label line {line_number} must be an object")
        raw_id = item.get("id")
        if not isinstance(raw_id, str) or not raw_id.strip():
            raise ValueError(f"invalid label id at line {line_number}")
        item_id = raw_id.strip()
        raw_label = (
            item.get("domain") or item.get("label") or item.get("task_domain") or ""
        )
        if not isinstance(raw_label, str):
            raise ValueError(f"invalid label at line {line_number}")
        label = raw_label.strip().lower()
        if label not in DOMAINS:
            raise ValueError(f"invalid label at line {line_number}")
        if item_id in labels:
            raise ValueError(f"duplicate label id: {item_id}")
        labels[item_id] = label
    return labels


def _macro_f1(rows: Sequence[Mapping[str, Any]]) -> float:
    return float(metrics(rows)["macro_f1"])


def _exact_mcnemar(baseline_rows, candidate_rows) -> dict[str, Any]:
    improved = worsened = 0
    for left, right in zip(baseline_rows, candidate_rows):
        base_ok = left["expected"] == left["predicted"]
        cand_ok = right["expected"] == right["predicted"]
        if cand_ok and not base_ok:
            improved += 1
        elif base_ok and not cand_ok:
            worsened += 1
    discordant = improved + worsened
    if discordant == 0:
        p_value = 1.0
    else:
        tail = sum(
            math.comb(discordant, k) for k in range(0, min(improved, worsened) + 1)
        ) / (2**discordant)
        p_value = min(1.0, 2 * tail)
    return {"improved": improved, "worsened": worsened, "p_value": round(p_value, 6)}


def paired_uncertainty(
    baseline_rows: Sequence[Mapping[str, Any]],
    candidate_rows: Sequence[Mapping[str, Any]],
    samples: int = 2000,
    seed: int = 20260442,
) -> dict[str, Any]:
    """Paired prompt-level bootstrap of the macro-F1 difference."""
    if isinstance(samples, bool) or not isinstance(samples, int) or samples <= 0:
        raise ValueError("bootstrap samples must be a positive integer")
    count = len(baseline_rows)
    if count == 0 or count != len(candidate_rows):
        raise ValueError("paired bootstrap requires equal non-empty row sets")
    rng = random.Random(seed)
    deltas = []
    for _ in range(samples):
        picks = [rng.randrange(count) for _ in range(count)]
        base = [baseline_rows[index] for index in picks]
        cand = [candidate_rows[index] for index in picks]
        deltas.append(_macro_f1(cand) - _macro_f1(base))
    ordered = sorted(deltas)
    lower = ordered[max(0, int(0.025 * samples) - 1)]
    upper = ordered[min(samples - 1, int(0.975 * samples))]
    observed = _macro_f1(candidate_rows) - _macro_f1(baseline_rows)
    nonpositive = sum(delta <= 0 for delta in deltas) / samples
    nonnegative = sum(delta >= 0 for delta in deltas) / samples
    return {
        "samples": samples,
        "seed": seed,
        "observed_delta_macro_f1": round(observed, 4),
        "ci95_low": round(lower, 4),
        "ci95_high": round(upper, 4),
        "bootstrap_two_sided_p": round(min(1.0, 2 * min(nonpositive, nonnegative)), 6),
        "mcnemar": _exact_mcnemar(baseline_rows, candidate_rows),
    }


def changed_predictions(
    baseline_rows: Sequence[Mapping[str, Any]],
    candidate_rows: Sequence[Mapping[str, Any]],
) -> list[dict[str, Any]]:
    changed = []
    for left, right in zip(baseline_rows, candidate_rows):
        if left["predicted"] != right["predicted"]:
            changed.append(
                {
                    "id": left["id"],
                    "category": left["category"],
                    "expected": left["expected"],
                    "baseline": left["predicted"],
                    "candidate": right["predicted"],
                }
            )
    return changed


def measure_latency(
    requests: Sequence[Mapping[str, Any]],
    rounds: int = 10,
) -> dict[str, Any]:
    timings: dict[str, list[float]] = {}
    for name in ("baseline", "candidate"):
        _predict(requests[0], name)  # warm imports/regex caches
        samples_us = []
        for _ in range(rounds):
            for request in requests:
                start = time.perf_counter_ns()
                _predict(request, name)
                samples_us.append((time.perf_counter_ns() - start) / 1000.0)
        timings[name] = samples_us
    summary = {}
    for name, values in timings.items():
        summary[name] = {
            "mean_us": round(statistics.fmean(values), 2),
            "p50_us": round(percentile(values, 0.50), 2),
            "p95_us": round(percentile(values, 0.95), 2),
        }
    summary["added_mean_us"] = round(
        summary["candidate"]["mean_us"] - summary["baseline"]["mean_us"], 2
    )
    summary["added_p95_us"] = round(
        summary["candidate"]["p95_us"] - summary["baseline"]["p95_us"], 2
    )
    return summary


def _control_request(
    text: str,
    *,
    has_tools: bool = False,
    tool_schema: bool = False,
    messages: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    conversation = [
        {"role": "user", "text": text},
        *(messages or []),
    ]
    request: dict[str, Any] = {
        "prompt_text": text,
        "latest_user_text": text,
        "conversation_messages": conversation,
        "has_tools": has_tools,
        "turn_index": 1,
        "estimated_input_tokens": max(1, math.ceil(len(text) / 4)),
    }
    if tool_schema:
        request["tools"] = [
            {
                "name": "shell",
                "description": "Run a command",
                "input_schema": {"type": "object", "properties": {}},
            }
        ]
    return request


def synthetic_controls() -> list[dict[str, Any]]:
    """Negative controls separating tool schema eligibility from task domain."""
    failed_tool = [
        {"role": "tool", "tool_results": [{"is_error": True, "text": "failed"}]},
        {"role": "tool", "tool_results": [{"is_error": True, "text": "failed"}]},
    ]
    called_tool = [
        {
            "role": "assistant",
            "text": "Checking the service",
            "tool_calls": [{"name": "shell", "arguments": {"cmd": "ls"}}],
        }
    ]
    cases = [
        (
            "schema_only_sql",
            "coding",
            _control_request(
                "Fix this SQL query so it returns active users: "
                "`SELECT * FROM users WHERE active = 1;`",
                has_tools=True,
                tool_schema=True,
            ),
        ),
        (
            "schema_only_general",
            "general",
            _control_request(
                "What does HTTP status code 404 mean?",
                has_tools=True,
                tool_schema=True,
            ),
        ),
        (
            "schema_only_reasoning",
            "reasoning",
            _control_request(
                "Design a multi-region ledger with exactly-once effects and "
                "explain the trade-offs.",
                has_tools=True,
                tool_schema=True,
            ),
        ),
        (
            "actual_tool_errors",
            "tools",
            _control_request(
                "Recover a stalled rollout without disrupting the old revision.",
                has_tools=True,
                tool_schema=True,
                messages=failed_tool,
            ),
        ),
        (
            "actual_tool_call",
            "tools",
            _control_request(
                "Continue the migration.",
                has_tools=True,
                tool_schema=True,
                messages=called_tool,
            ),
        ),
        (
            "no_tools_coding",
            "coding",
            _control_request(
                "Refactor this Python service into a validated config object."
            ),
        ),
        (
            "mixed_tool_activity_sql",
            "tools",
            _control_request(
                "Repair this online schema migration while writers stay active.",
                has_tools=True,
                tool_schema=True,
                messages=failed_tool,
            ),
        ),
        (
            "schema_only_quick_edit",
            "coding",
            _control_request(
                "Edit `SELECT * FROM users;` to select only `id` and `email`.",
                has_tools=True,
                tool_schema=True,
            ),
        ),
    ]
    return [
        {
            "name": name,
            "expected": expected,
            "request": request,
            "stage1_has_tools": bool(_stage1()(request).has_tools),
            "baseline": _predict(request, "baseline"),
            "candidate": _predict(request, "candidate"),
        }
        for name, expected, request in cases
    ]


def stratified_audit_sample(
    records: Sequence[Mapping[str, Any]],
) -> list[dict[str, Any]]:
    """Deterministic stratified sample covering the rubric's edge categories."""
    strata = {
        "sql_query": 6,
        "bug_fix": 3,
        "concurrency_debugging": 3,
        "quick_edit": 6,
        "simple_qa": 3,
        "formatting": 3,
        "tool_session": 6,
        "multi_step_refactor": 3,
        "api_wiring": 3,
    }
    grouped: dict[str, list[tuple[str, Mapping[str, Any]]]] = defaultdict(list)
    for record_id, record in _validated_records(records):
        grouped[str(record.get("category") or "")].append((record_id, record))
    sample = []
    for category, wanted in strata.items():
        pool = grouped.get(category, [])
        if not pool:
            continue
        if wanted == 1:
            picks = [0]
        else:
            picks = sorted(
                {round(index * (len(pool) - 1) / (wanted - 1)) for index in range(wanted)}
            )
        for index in picks:
            record_id, record = pool[index]
            sample.append(
                {
                    "id": record_id,
                    "category": category,
                    "tier": record.get("expected_tier"),
                    "text": " ".join(
                        str(message.get("content") or "")
                        for message in record.get("messages") or []
                        if isinstance(message, Mapping)
                        and message.get("role") == "user"
                    ),
                }
            )
    return sample


def _manifest_info(path: Path) -> dict[str, Any]:
    raw = path.read_bytes()
    info = {
        "path": str(path.relative_to(ROOT)) if path.is_relative_to(ROOT) else str(path),
        "sha256": hashlib.sha256(raw).hexdigest(),
        "count": len([line for line in raw.splitlines() if line.strip()]),
    }
    manifest_path = path.with_name("manifest.json")
    if manifest_path.exists():
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        info["manifest_sha256"] = manifest.get("sha256")
        info["manifest_provenance"] = manifest.get("provenance")
        info["manifest_frozen"] = manifest.get("frozen")
    return info


def baseline_report(prompts: Path, go_tasks: Path) -> dict[str, Any]:
    records = load_prompts(prompts)
    rows = classification_rows(records, "baseline")
    go_records = load_prompts(go_tasks) if go_tasks.exists() else []
    go_rows = classification_rows(go_records, "baseline") if go_records else []
    return {
        "classifier": "sidecars/nuri-scorer/scorer.py::classify_task_domain",
        "evaluator": "bench/nuri/eval_model.py::prompt_domain",
        "request_builder": "bench/nuri/pref_ab.py::sidecar_request",
        "fixture": _manifest_info(prompts),
        "holdout": metrics(rows),
        "disagreements": disagreements(rows),
        "go_tasks": {
            "fixture": _manifest_info(go_tasks) if go_records else None,
            "count": len(go_rows),
            "metrics": metrics(go_rows) if go_rows else None,
            "rows": go_rows,
        },
    }


def compare_report(
    prompts: Path,
    labels_path: Path | None,
    *,
    include_go: bool = False,
    include_controls: bool = True,
    bootstrap_samples: int = 2000,
) -> dict[str, Any]:
    if (
        isinstance(bootstrap_samples, bool)
        or not isinstance(bootstrap_samples, int)
        or bootstrap_samples <= 0
    ):
        raise ValueError("bootstrap samples must be a positive integer")
    records = load_prompts(prompts)
    record_ids = {record_id for record_id, _ in _validated_records(records)}
    labels = load_independent_labels(labels_path) if labels_path else None
    if labels is not None:
        if set(labels) != record_ids:
            missing = sorted(record_ids - set(labels))[:5]
            extra = sorted(set(labels) - record_ids)[:5]
            raise ValueError(
                f"labels must match prompt IDs; missing={missing} extra={extra}"
            )
    baseline_rows = classification_rows(records, "baseline", labels)
    candidate_rows = classification_rows(records, "candidate", labels)
    requests = [build_request(record) for record in records]
    report: dict[str, Any] = {
        "label_source": "independent_labels" if labels else "evaluator_prompt_domain_development_only",
        "evaluation_labels_independent": bool(labels),
        "fixture": _manifest_info(prompts),
        "candidate": _candidate_version(),
        "baseline": metrics(baseline_rows),
        "candidate_metrics": metrics(candidate_rows),
        "paired_uncertainty": paired_uncertainty(
            baseline_rows, candidate_rows, samples=bootstrap_samples
        ),
        "changed_predictions": changed_predictions(baseline_rows, candidate_rows),
        "latency": measure_latency(requests),
        "baseline_disagreements": disagreements(baseline_rows),
        "candidate_disagreements": disagreements(candidate_rows),
    }
    if include_go and GO_TASKS.exists():
        go_records = load_prompts(GO_TASKS)
        # Independent primary labels never cover the separate Go task fixture.
        # Always score Go tasks against evaluator labels and say so explicitly.
        report["go_tasks"] = {
            "fixture": _manifest_info(GO_TASKS),
            "label_source": "evaluator_prompt_domain_only",
            "baseline": metrics(classification_rows(go_records, "baseline", None)),
            "candidate": metrics(classification_rows(go_records, "candidate", None)),
        }
    if include_controls:
        controls = synthetic_controls()
        report["negative_controls"] = {
            "cases": controls,
            "baseline_passed": sum(
                case["baseline"] == case["expected"] for case in controls
            ),
            "candidate_passed": sum(
                case["candidate"] == case["expected"] for case in controls
            ),
            "count": len(controls),
        }
    return report


def predict_rows(prompts: Path, classifier: str) -> list[dict[str, Any]]:
    records = load_prompts(prompts)
    output = []
    for record_id, record in _validated_records(records):
        request = build_request(record)
        item = {"id": record_id, "predicted": _predict(request, classifier)}
        if classifier == "candidate":
            item["candidate"] = _candidate_version()
        output.append(item)
    return output


def _reject_aliasing(out: Path | None, inputs: Sequence[Path | None]) -> None:
    if out is None:
        return
    out_resolved = out.resolve()
    protected: list[Path] = []
    for source in inputs:
        if source is None:
            continue
        protected.extend((source, source.with_name("manifest.json")))
    for source in protected:
        if out_resolved == source.resolve():
            raise ValueError(f"output path aliases input or manifest: {out}")
        if out.exists() and source.exists():
            try:
                if os.path.samefile(out, source):
                    raise ValueError(f"output path aliases input or manifest: {out}")
            except FileNotFoundError:
                pass


def _write_json(path: Path | None, payload: Any) -> None:
    text = json.dumps(payload, indent=2, sort_keys=True) + "\n"
    if path is None:
        print(text, end="")
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def main(argv: Sequence[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="command", required=True)

    baseline = subparsers.add_parser("baseline")
    baseline.add_argument("--prompts", type=Path, default=HOLDOUT)
    baseline.add_argument("--go-tasks", type=Path, default=GO_TASKS)
    baseline.add_argument("--out", type=Path)

    compare = subparsers.add_parser("compare")
    compare.add_argument("--prompts", type=Path, default=HOLDOUT)
    compare.add_argument(
        "--labels",
        type=Path,
        help="operator-supplied labels JSONL; provenance is not verified",
    )
    compare.add_argument("--with-go", action="store_true")
    compare.add_argument("--no-controls", action="store_true")
    compare.add_argument("--bootstrap-samples", type=int, default=2000)
    compare.add_argument("--out", type=Path)

    predict = subparsers.add_parser("predict")
    predict.add_argument("--prompts", type=Path, required=True)
    predict.add_argument(
        "--classifier", choices=("baseline", "candidate"), default="candidate"
    )
    predict.add_argument("--out", type=Path)

    sample = subparsers.add_parser("sample")
    sample.add_argument("--prompts", type=Path, default=HOLDOUT)
    sample.add_argument("--out", type=Path)

    controls = subparsers.add_parser("controls")
    controls.add_argument("--out", type=Path)

    args = parser.parse_args(argv)
    try:
        if args.command == "baseline":
            _reject_aliasing(args.out, (args.prompts, args.go_tasks))
        elif args.command == "compare":
            if args.bootstrap_samples <= 0:
                raise ValueError("--bootstrap-samples must be positive")
            _reject_aliasing(
                args.out,
                (args.prompts, args.labels, GO_TASKS if args.with_go else None),
            )
        elif args.command == "predict":
            _reject_aliasing(args.out, (args.prompts,))
        elif args.command == "sample":
            _reject_aliasing(args.out, (args.prompts,))
    except ValueError as exc:
        parser.error(str(exc))
    if args.command == "baseline":
        _write_json(args.out, baseline_report(args.prompts, args.go_tasks))
    elif args.command == "compare":
        _write_json(
            args.out,
            compare_report(
                args.prompts,
                args.labels,
                include_go=args.with_go,
                include_controls=not args.no_controls,
                bootstrap_samples=args.bootstrap_samples,
            ),
        )
    elif args.command == "predict":
        rows = predict_rows(args.prompts, args.classifier)
        if args.out:
            args.out.parent.mkdir(parents=True, exist_ok=True)
            args.out.write_text(
                "".join(json.dumps(row, sort_keys=True) + "\n" for row in rows),
                encoding="utf-8",
            )
        else:
            print("".join(json.dumps(row, sort_keys=True) + "\n" for row in rows), end="")
    elif args.command == "sample":
        _write_json(
            args.out,
            stratified_audit_sample(load_prompts(args.prompts)),
        )
    elif args.command == "controls":
        _write_json(args.out, synthetic_controls())
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
