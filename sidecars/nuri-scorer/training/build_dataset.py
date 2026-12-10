"""Build model-agnostic difficulty labels from an extracted LLMRouterBench tree."""

from __future__ import annotations

import argparse
import json
import math
import os
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Iterable, Mapping

import httpx
import numpy as np


@dataclass(frozen=True)
class RawScore:
    source: str
    dataset_id: str
    split: str
    raw_index: int
    prompt: str
    model: str
    score: float


def _rows(payload: Any) -> Iterable[Mapping[str, Any]]:
    if isinstance(payload, list):
        for item in payload:
            yield from _rows(item)
        return
    if not isinstance(payload, Mapping):
        return
    for key in ("records", "results", "examples", "items", "data"):
        if key in payload and isinstance(payload[key], (list, Mapping)):
            yield from _rows(payload[key])
            return
    if any(key in payload for key in ("prompt", "prompt_text", "question", "instruction", "messages")):
        yield payload
        return
    for value in payload.values():
        if isinstance(value, (list, Mapping)):
            yield from _rows(value)


def _read_file(path: Path) -> Iterable[Mapping[str, Any]]:
    if path.suffix.lower() == ".jsonl":
        with path.open("r", encoding="utf-8") as handle:
            for line in handle:
                if line.strip():
                    yield from _rows(json.loads(line))
    else:
        yield from _rows(json.loads(path.read_text(encoding="utf-8")))


def _text(value: Any) -> str:
    if isinstance(value, str):
        return value
    if isinstance(value, Mapping):
        for key in ("text", "content", "prompt", "input", "value"):
            if key in value:
                return _text(value[key])
        return ""
    if isinstance(value, list):
        return "\n".join(part for item in value if (part := _text(item)))
    return ""


def _prompt(row: Mapping[str, Any]) -> str:
    for key in ("prompt", "prompt_text", "query", "instruction", "question", "input", "messages", "turns"):
        if key in row:
            text = _text(row[key])
            if text:
                return text
    return ""


def _number(value: Any) -> float | None:
    if value is None or isinstance(value, bool):
        return None
    try:
        score = float(value)
    except (TypeError, ValueError, OverflowError):
        return None
    if not math.isfinite(score) or not 0 <= score <= 1:
        return None
    return score


def _score_value(value: Any) -> float | None:
    if isinstance(value, Mapping):
        for key in ("score", "judge_score", "reward", "pass_rate"):
            if key in value:
                return _number(value[key])
        return None
    return _number(value)


def _model_scores(row: Mapping[str, Any]) -> Iterable[tuple[str, float | None]]:
    direct_model = row.get("model") or row.get("model_name") or row.get("router_model")
    if direct_model:
        score = next(
            (_score_value(row[key]) for key in ("score", "evaluation", "result") if key in row),
            None,
        )
        yield str(direct_model), score
    for key in ("model_scores", "scores", "model_outputs", "models"):
        values = row.get(key)
        if isinstance(values, Mapping):
            for model, value in values.items():
                yield str(model), _score_value(value)


def _index(row: Mapping[str, Any], default: int) -> int | None:
    for key in ("record_index", "data_idx", "index", "idx", "question_id", "id"):
        if key in row:
            try:
                if not isinstance(row[key], bool):
                    return int(row[key])
            except (TypeError, ValueError, OverflowError):
                return None
    return default


def read_benchmark(root: str | Path) -> list[RawScore]:
    """Read raw JSON and BaselineRecord-style JSONL without assuming an index base.

    Indices are normalised within each source file and dataset/split. This handles
    raw one-based JSON, zero-based BaselineRecord output, and arbitrary offsets as
    long as each model run covers the same prompt sequence.
    """
    root_path = Path(root)
    paths = sorted(
        path
        for path in root_path.rglob("*")
        if path.is_file() and path.suffix.lower() in {".json", ".jsonl"}
    )
    pending: list[tuple[str, str, str, int, str, str, float]] = []
    minima: dict[tuple[str, str, str], int] = {}
    for path in paths:
        relative = str(path.relative_to(root_path))
        for ordinal, row in enumerate(_read_file(path)):
            prompt = _prompt(row)
            if not prompt:
                continue
            raw_index = _index(row, ordinal)
            if raw_index is None:
                continue
            dataset = str(
                row.get("dataset_id")
                or row.get("dataset")
                or row.get("source")
                or (path.relative_to(root_path).parts[0] if len(path.relative_to(root_path).parts) > 1 else path.stem)
            )
            split = str(row.get("split") or "default")
            source_key = (relative, dataset, split)
            minima[source_key] = min(raw_index, minima.get(source_key, raw_index))
            for model, score in _model_scores(row):
                if score is not None:
                    pending.append((relative, dataset, split, raw_index, prompt, model, score))
    return [
        RawScore(source, dataset, split, raw - minima[(source, dataset, split)], prompt, model, score)
        for source, dataset, split, raw, prompt, model, score in pending
    ]


def aggregate(records: Iterable[RawScore]) -> list[dict[str, Any]]:
    grouped: dict[tuple[str, str, int], dict[str, Any]] = {}
    scores: dict[tuple[str, str, int], dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    for record in records:
        key = (record.dataset_id, record.split, record.raw_index)
        grouped.setdefault(key, {"prompt": record.prompt})
        scores[key][record.model].append(record.score)
    examples: list[dict[str, Any]] = []
    for key in sorted(grouped):
        dataset_id, split, record_index = key
        model_scores = {
            model: sum(values) / len(values) for model, values in sorted(scores[key].items()) if values
        }
        if not model_scores:
            continue
        prompt = grouped[key]["prompt"]
        examples.append(
            {
                "dataset_id": dataset_id,
                "split": split,
                "record_index": record_index,
                "prompt": prompt,
                "latest_user_text": prompt,
                "estimated_input_tokens": max(1, (len(prompt) + 3) // 4),
                "difficulty": 1.0 - sum(model_scores.values()) / len(model_scores),
                "model_scores": model_scores,
            }
        )
    return examples


def bootstrap_examples(count: int = 96) -> list[dict[str, Any]]:
    """Small deterministic synthetic set for wiring tests, not quality claims."""
    if count < 12:
        raise ValueError("bootstrap requires at least 12 examples")
    rng = np.random.default_rng(20260314)
    prompts = (
        "hello",
        "summarise this short note",
        "write a Python parser with tests",
        "debug this distributed transaction failure",
        "prove this graph theorem rigorously",
        "repair the failing tool calls and retry",
    )
    examples: list[dict[str, Any]] = []
    for index in range(count):
        difficulty = float(np.clip((index % 12) / 11 + rng.normal(0, 0.025), 0, 1))
        embedding = rng.normal(0, 0.08, 512)
        embedding[:4] += difficulty
        prompt = prompts[index % len(prompts)]
        examples.append(
            {
                "dataset_id": "synthetic_bootstrap",
                "split": "train",
                "record_index": index,
                "prompt": prompt,
                "latest_user_text": prompt,
                "estimated_input_tokens": 4 + index % 80,
                "has_tools": index % 3 == 0,
                "turn_index": index % 4,
                "embedding": embedding.tolist(),
                "difficulty": difficulty,
                "model_scores": {"synthetic": 1.0 - difficulty},
            }
        )
    return examples


def add_embeddings(examples: list[dict[str, Any]], endpoint: str) -> None:
    with httpx.Client(timeout=60) as client:
        for example in examples:
            response = client.post(endpoint, json={"text": example["prompt"]})
            response.raise_for_status()
            payload = response.json()
            vector = payload.get("embedding") if isinstance(payload, Mapping) else None
            if not isinstance(vector, list) or len(vector) != 512:
                raise ValueError("embedder must return one 512d embedding")
            example["embedding"] = [float(value) for value in vector]


def write_jsonl(examples: Iterable[Mapping[str, Any]], output: str | Path) -> None:
    path = Path(output)
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("w", encoding="utf-8") as handle:
        for example in examples:
            handle.write(json.dumps(example, sort_keys=True, separators=(",", ":")) + "\n")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", nargs="?", help="extracted LLMRouterBench tree")
    parser.add_argument("--output", required=True)
    parser.add_argument("--bootstrap", action="store_true")
    parser.add_argument("--samples", type=int, default=96)
    parser.add_argument("--embedder-url", default=os.environ.get("NURI_EMBEDDER_URL", ""))
    args = parser.parse_args()
    if args.bootstrap:
        examples = bootstrap_examples(args.samples)
    else:
        if not args.root:
            parser.error("root is required unless --bootstrap is used")
        examples = aggregate(read_benchmark(args.root))
        if args.embedder_url:
            add_embeddings(examples, args.embedder_url)
    write_jsonl(examples, args.output)
    print(json.dumps({"examples": len(examples), "output": args.output}))


if __name__ == "__main__":
    main()
