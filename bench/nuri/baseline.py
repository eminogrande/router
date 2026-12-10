#!/usr/bin/env python3
"""Replay the frozen Nuri holdout against a router or policy scorer.

Examples:
  WEAVE_ROUTER_KEY=... python3 bench/nuri/baseline.py --target router
  python3 bench/nuri/baseline.py --target scorer --url http://localhost:8090/route --strategy weave
"""

from __future__ import annotations

import argparse
import asyncio
import json
import math
import os
import time
import uuid
from collections import Counter
from datetime import datetime, timezone
from hashlib import sha256
from pathlib import Path
from typing import Dict, List, Mapping, Optional, Sequence

try:
    from .latency import (
        DEFAULT_PROMPTS,
        DEFAULT_URL,
        MODELS,
        TIERS,
        RequestError,
        RequestResult,
        anthropic_payload,
        balanced_sample,
        load_prompts,
        model_distribution,
        post_json,
        summarize_latencies,
    )
except ImportError:  # Direct execution: python3 bench/nuri/baseline.py
    from latency import (
        DEFAULT_PROMPTS,
        DEFAULT_URL,
        MODELS,
        TIERS,
        RequestError,
        RequestResult,
        anthropic_payload,
        balanced_sample,
        load_prompts,
        model_distribution,
        post_json,
        summarize_latencies,
    )

DEFAULT_SCORER_URL = "http://localhost:8090/route"
MODEL_TIERS = {
    "minimax/minimax-m4": "low",
    "z-ai/glm-5.4": "medium",
    "moonshotai/kimi-k3.1": "high",
}


def message_text(message: Mapping[str, object]) -> str:
    content = message.get("content", "")
    return content if isinstance(content, str) else json.dumps(content, separators=(",", ":"))


def scorer_payload(prompt: Mapping[str, object], route_id: str, strategy: str, schema_version: str) -> dict:
    """Build the policy contract without expected_tier or target_difficulty."""
    messages = list(prompt["messages"])  # type: ignore[arg-type]
    texts = [message_text(message) for message in messages]
    user_texts = [message_text(message) for message in messages if message.get("role") == "user"]
    turn_index = int(prompt["turn_index"])
    consecutive_errors = int(prompt["consecutive_tool_errors"])
    return {
        "schema_version": schema_version,
        "strategy": strategy,
        "execution_mode": "evaluation",
        "route_id": route_id,
        "harness": "nuri-golden-holdout",
        "requested_model": "weave-auto",
        "prompt_text": "\n".join(texts),
        "latest_user_text": user_texts[-1],
        "turn_index": turn_index,
        "visible_turn_index": turn_index,
        "session_turn_count": turn_index,
        "turn_type": "tool_result" if consecutive_errors else "user",
        "cache_state": "warm" if turn_index > 1 else "cold",
        "conversation_messages": [{"role": message["role"], "text": message_text(message)} for message in messages],
        "available_tools": ["simulated_tool"] if prompt["has_tools"] else [],
        "estimated_input_tokens": max(1, math.ceil(sum(len(text) for text in texts) / 4)),
        "has_tools": prompt["has_tools"],
        "has_images": False,
        "consecutive_tool_errors": consecutive_errors,
        "training_allowed": False,
        "debug_enabled": False,
        "candidate_models": list(MODELS),
        "candidate_providers": {
            "minimax/minimax-m4": "minimax",
            "z-ai/glm-5.4": "z-ai",
            "moonshotai/kimi-k3.1": "moonshotai",
        },
    }


def response_fields(response: Mapping[str, object]) -> Dict[str, object]:
    """Keep only decision fields needed for aggregate evaluation."""
    model = response.get("model") or response.get("selected_roster_id")
    label = response.get("predicted_label")
    difficulty = response.get("difficulty", response.get("predicted_difficulty"))
    if isinstance(difficulty, bool) or not isinstance(difficulty, (int, float)) or not math.isfinite(difficulty):
        difficulty = None
    return {
        "model": model if isinstance(model, str) else None,
        "predicted_label": label if isinstance(label, str) else None,
        "difficulty": difficulty,
    }


async def replay_one(prompt: dict, args: argparse.Namespace, api_key: Optional[str]) -> dict:
    route_id = str(uuid.uuid4())
    if args.target == "router":
        payload = anthropic_payload(
            prompt,
            list(prompt["messages"]),
            "nuri-baseline-" + route_id,
            args.model,
        )
    else:
        payload = scorer_payload(prompt, route_id, args.strategy, args.schema_version)
    started = time.perf_counter()
    try:
        status, response = await asyncio.to_thread(post_json, args.url, payload, api_key, args.timeout)
        if response.get("error"):
            raise RequestError("endpoint returned an error", status)
        fields = response_fields(response)
        error = None
        if args.target == "router" and not fields["model"]:
            raise RequestError("response omitted model", status)
    except RequestError as exc:
        status, fields, error = exc.status, {"model": None, "predicted_label": None, "difficulty": None}, str(exc)
    return {
        "id": prompt["id"],
        "category": prompt["category"],
        "expected_tier": prompt["expected_tier"],
        "turn_index": prompt["turn_index"],
        "latency_ms": (time.perf_counter() - started) * 1000,
        "status": status,
        "error": error,
        **fields,
    }


async def replay(prompts: Sequence[dict], args: argparse.Namespace, api_key: Optional[str]) -> List[dict]:
    semaphore = asyncio.Semaphore(args.concurrency)

    async def bounded(prompt: dict) -> dict:
        async with semaphore:
            return await replay_one(prompt, args, api_key)

    return list(await asyncio.gather(*(bounded(prompt) for prompt in prompts)))


def summarize(results: Sequence[dict]) -> dict:
    """Summarize decisions and tier agreement without inventing quality labels."""
    errors = sum(result["error"] is not None for result in results)
    request_results = [
        RequestResult(
            "baseline",
            result["id"],
            result["turn_index"],
            result["latency_ms"],
            model=result["model"],
            status=result["status"],
            error=result["error"],
        )
        for result in results
    ]
    comparisons = 0
    matches = 0
    labels = Counter()
    for result in results:
        if result["predicted_label"]:
            labels[result["predicted_label"]] += 1
        predicted_tier = MODEL_TIERS.get(result["model"] or "")
        if result["predicted_label"] in TIERS:
            predicted_tier = result["predicted_label"]
        if predicted_tier is not None:
            comparisons += 1
            matches += predicted_tier == result["expected_tier"]
    return {
        "requests": len(results),
        "succeeded": len(results) - errors,
        "errors": errors,
        "latency_ms": summarize_latencies([result["latency_ms"] for result in results]),
        "model_distribution": model_distribution(request_results),
        "predicted_label_distribution": dict(sorted(labels.items())),
        "expected_tier_distribution": dict(Counter(result["expected_tier"] for result in results)),
        "tier_agreement": {
            "compared": comparisons,
            "matches": matches,
            "ratio": matches / comparisons if comparisons else None,
        },
    }


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", choices=("router", "scorer"), default="router")
    parser.add_argument("--url", help="defaults to the local router or scorer route endpoint")
    parser.add_argument("--prompts", type=Path, default=DEFAULT_PROMPTS)
    parser.add_argument("--output", type=Path, default=Path(__file__).resolve().parent / "out" / "baseline.json")
    parser.add_argument("--api-key-env", default="WEAVE_ROUTER_KEY")
    parser.add_argument("--model", default="weave-auto")
    parser.add_argument("--strategy", default="nuri", help="scorer strategy, e.g. nuri or weave")
    parser.add_argument("--schema-version", default="policy_router_v4")
    parser.add_argument("--concurrency", type=int, default=8)
    parser.add_argument("--timeout", type=float, default=5.0)
    parser.add_argument("--limit", type=int, default=300)
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    args.url = args.url or (DEFAULT_URL if args.target == "router" else DEFAULT_SCORER_URL)
    if args.concurrency < 1 or args.timeout <= 0:
        parser.error("concurrency and timeout must be positive")
    api_key = os.environ.get(args.api_key_env)
    if args.target == "router" and not api_key:
        parser.error("set %s; router keys are accepted only through the environment" % args.api_key_env)
    try:
        prompts = balanced_sample(load_prompts(args.prompts), args.limit)
        results = asyncio.run(replay(prompts, args, api_key))
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        parser.error(str(exc))
    report = {
        "schema_version": "nuri-baseline-v1",
        "created_at": datetime.now(timezone.utc).isoformat(),
        "target": args.target,
        "url": args.url,
        "strategy": args.strategy if args.target == "scorer" else None,
        "holdout_sha256": sha256(args.prompts.read_bytes()).hexdigest(),
        "summary": summarize(results),
        "results": results,
    }
    rendered = json.dumps(report, indent=2, sort_keys=True) + "\n"
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(rendered, encoding="utf-8")
    print(json.dumps({"output": str(args.output), "summary": report["summary"]}, indent=2, sort_keys=True))
    return 0 if report["summary"]["errors"] == 0 else 1


if __name__ == "__main__":
    raise SystemExit(main())
