"""Reproducible CPU latency benchmark; model files always live outside git."""

from __future__ import annotations

import argparse
import json
import platform
import resource
import sys
from pathlib import Path

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

from embedder import EmbeddingGemmaEmbedder
from window import PREFIX, build_window


def peak_rss_mb() -> float:
    value = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    return value / (1024 * 1024 if sys.platform == "darwin" else 1024)


def exact_prompt(tokenizer: Tokenizer, index: int, target: int) -> str:
    text = f"request {index} routing classifier " + (
        "semantic workload context decision boundary cache session traffic "
        "provider model quality latency reliability " * 80
    )
    source_ids = tokenizer.encode(text, add_special_tokens=False).ids
    special = len(tokenizer.encode("", add_special_tokens=True).ids)
    desired = target - len(tokenizer.encode(PREFIX, add_special_tokens=False).ids) - special
    for _ in range(12):
        body = tokenizer.decode(source_ids[:desired], skip_special_tokens=True)
        actual = len(tokenizer.encode(PREFIX + body, add_special_tokens=True).ids)
        if actual == target:
            return body
        desired += target - actual
    raise RuntimeError(f"could not construct a {target}-token prompt")


def run(args: argparse.Namespace) -> list[dict[str, object]]:
    engine = EmbeddingGemmaEmbedder(
        mode="onnx",
        model_dir=args.model_dir,
        variant=args.variant,
        cache_entries=0,
        threads=args.threads,
    )
    tokenizer = Tokenizer.from_file(str(Path(args.model_dir) / "tokenizer.json"))
    rows: list[dict[str, object]] = []
    for token_count in args.lengths:
        prompts = [exact_prompt(tokenizer, index, token_count) for index in range(args.prompt_count)]
        warmups = [exact_prompt(tokenizer, 10_000 + index, token_count) for index in range(2)]
        for prompt in warmups:
            engine.embed(prompt, dim=512)
        for dim in args.dims:
            samples: list[float] = []
            for prompt in prompts:
                window = build_window(prompt, [], tokenizer)
                encoded = tokenizer.encode(PREFIX + window, add_special_tokens=True)
                if len(encoded.ids) != token_count:
                    raise RuntimeError("benchmark prompt changed token length")
                result = engine.embed(prompt, dim=dim)
                samples.append(result.latency_ms)
                if not np.isclose(np.linalg.norm(result.embedding), 1.0, atol=1e-5):
                    raise RuntimeError("projected embedding is not L2 normalized")
            values = np.asarray(samples)
            rows.append({
                "variant": args.variant,
                "tokens": token_count,
                "dim": dim,
                "samples": len(samples),
                "p50_ms": round(float(np.percentile(values, 50)), 3),
                "p95_ms": round(float(np.percentile(values, 95)), 3),
                "p99_ms": round(float(np.percentile(values, 99)), 3),
            })
    peak = round(peak_rss_mb(), 1)
    for row in rows:
        row["peak_rss_mb"] = peak
    return rows


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--model-dir", default="/models")
    parser.add_argument("--variant", choices=("q4", "quantized", "fp32"), default="quantized")
    parser.add_argument("--lengths", type=int, nargs="+", default=[32, 128, 256, 512])
    parser.add_argument("--dims", type=int, nargs="+", default=[512, 256])
    parser.add_argument("--prompt-count", type=int, default=50)
    parser.add_argument("--threads", type=int, default=0)
    args = parser.parse_args()
    rows = run(args)
    print(json.dumps({
        "model": "onnx-community/embeddinggemma-2-ONNX",
        "platform": platform.platform(),
        "machine": platform.machine(),
        "processor": platform.processor(),
        "onnxruntime": ort.__version__,
        "threads": args.threads,
        "results": rows,
    }, indent=2))


if __name__ == "__main__":
    main()
