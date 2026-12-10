#!/usr/bin/env python3
"""Concurrent cold, warm, and mixed-session latency benchmark for Nuri.

Only the Python standard library is required. Set WEAVE_ROUTER_KEY in the
environment; it is sent as X-Weave-Router-Key and is never written to reports.
Warm scenarios require compact route decisions, which enable session pinning.
"""

from __future__ import annotations

import argparse
import asyncio
import json
import math
import os
import statistics
import time
import urllib.error
import urllib.request
import uuid
from collections import Counter
from dataclasses import asdict, dataclass
from hashlib import sha256
from pathlib import Path
from typing import Dict, Iterable, List, Mapping, Optional, Sequence, Tuple

DEFAULT_URL = "http://localhost:8080/v1/route"
DEFAULT_PROMPTS = Path(__file__).resolve().parent / "holdout" / "prompts.jsonl"
MODELS = ("minimax/minimax-m4", "z-ai/glm-5.4", "moonshotai/kimi-k3.1")
TIERS = ("low", "medium", "high")


class RequestError(Exception):
    """A sanitized request failure, optionally carrying an HTTP status."""

    def __init__(self, message: str, status: Optional[int] = None) -> None:
        super().__init__(message)
        self.status = status


@dataclass
class RequestResult:
    scenario: str
    prompt_id: str
    turn_index: int
    latency_ms: float
    model: Optional[str] = None
    status: Optional[int] = None
    error: Optional[str] = None


def percentile(values: Sequence[float], q: float) -> float:
    """Return the nearest-rank percentile for q in [0, 1]."""
    if not values:
        raise ValueError("percentile requires at least one value")
    if not 0 <= q <= 1:
        raise ValueError("q must be between 0 and 1")
    ordered = sorted(values)
    rank = max(1, math.ceil(q * len(ordered)))
    return float(ordered[min(rank, len(ordered)) - 1])


def summarize_latencies(values: Sequence[float]) -> Dict[str, object]:
    """Calculate stable summary metrics; empty percentiles remain null."""
    if not values:
        return {
            "count": 0,
            "min_ms": None,
            "mean_ms": None,
            "p50_ms": None,
            "p95_ms": None,
            "p99_ms": None,
            "max_ms": None,
        }
    return {
        "count": len(values),
        "min_ms": min(values),
        "mean_ms": statistics.fmean(values),
        "p50_ms": percentile(values, 0.50),
        "p95_ms": percentile(values, 0.95),
        "p99_ms": percentile(values, 0.99),
        "max_ms": max(values),
    }


def model_distribution(results: Iterable[RequestResult]) -> Dict[str, int]:
    """Count successful decisions, always including all three Nuri models."""
    counts = Counter({model: 0 for model in MODELS})
    for result in results:
        if result.error is None and result.model:
            counts[result.model] += 1
    return dict(sorted(counts.items()))


def summarize_results(results: Sequence[RequestResult], max_p95_ms: float = 50.0) -> Dict[str, object]:
    """Include failed requests in latency so failures cannot improve p95."""
    errors = sum(result.error is not None for result in results)
    latency = summarize_latencies([result.latency_ms for result in results])
    p95 = latency["p95_ms"]
    return {
        "requests": len(results),
        "succeeded": len(results) - errors,
        "errors": errors,
        "latency_ms": latency,
        "model_distribution": model_distribution(results),
        "gate_passed": bool(results) and errors == 0 and p95 is not None and p95 < max_p95_ms,
    }


def load_prompts(path: Path) -> List[dict]:
    """Load JSONL and verify an adjacent manifest before any network I/O."""
    raw = path.read_bytes()
    manifest_path = path.with_name("manifest.json")
    if manifest_path.exists():
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        actual_sha = sha256(raw).hexdigest()
        if actual_sha != manifest.get("sha256"):
            raise ValueError("holdout sha256 does not match manifest.json")
    prompts = [json.loads(line) for line in raw.decode("utf-8").splitlines() if line.strip()]
    if manifest_path.exists() and len(prompts) != manifest.get("count"):
        raise ValueError("holdout prompt count does not match manifest.json")
    return prompts


def balanced_sample(prompts: Sequence[dict], limit: int) -> List[dict]:
    """Select round-robin across tiers so small smoke runs stay balanced."""
    if limit <= 0:
        raise ValueError("limit must be positive")
    grouped = {tier: [p for p in prompts if p.get("expected_tier") == tier] for tier in TIERS}
    selected = []
    index = 0
    while len(selected) < min(limit, len(prompts)):
        added = False
        for tier in TIERS:
            group = grouped[tier]
            if index < len(group) and len(selected) < min(limit, len(prompts)):
                selected.append(group[index])
                added = True
        if not added:
            break
        index += 1
    return selected


def anthropic_payload(prompt: Mapping[str, object], messages: Sequence[dict], session_id: str, model: str) -> dict:
    """Build a route request without exposing expected labels or difficulty."""
    return {
        "model": model,
        "max_tokens": 256,
        "messages": list(messages),
        "metadata": {"user_id": session_id},
    }


def post_json(url: str, payload: Mapping[str, object], api_key: Optional[str], timeout: float) -> Tuple[int, dict]:
    """POST JSON synchronously; asyncio callers run this in a worker thread."""
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if api_key:
        headers["X-Weave-Router-Key"] = api_key
    request = urllib.request.Request(
        url,
        data=json.dumps(payload, separators=(",", ":")).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            body = response.read()
            status = response.status
    except urllib.error.HTTPError as exc:
        exc.close()
        raise RequestError("HTTP %d" % exc.code, exc.code) from None
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        reason = getattr(exc, "reason", exc)
        raise RequestError("request failed: %s" % str(reason)[:160]) from None
    try:
        decoded = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        raise RequestError("response was not valid JSON", status) from None
    if not isinstance(decoded, dict):
        raise RequestError("response JSON was not an object", status)
    return status, decoded


async def route_request(
    url: str,
    api_key: str,
    timeout: float,
    model: str,
    prompt: Mapping[str, object],
    messages: Sequence[dict],
    session_id: str,
    scenario: str,
    turn_index: int,
) -> RequestResult:
    started = time.perf_counter()
    try:
        status, response = await asyncio.to_thread(
            post_json,
            url,
            anthropic_payload(prompt, messages, session_id, model),
            api_key,
            timeout,
        )
        selected = response.get("model") or response.get("selected_roster_id")
        if not isinstance(selected, str) or not selected:
            raise RequestError("response omitted model", status)
        error = None
    except RequestError as exc:
        status, selected, error = exc.status, None, str(exc)
    elapsed_ms = (time.perf_counter() - started) * 1000
    return RequestResult(scenario, str(prompt["id"]), turn_index, elapsed_ms, selected, status, error)


def opening_messages(prompt: Mapping[str, object]) -> List[dict]:
    messages = prompt["messages"]
    first = next(message for message in messages if message.get("role") == "user")  # type: ignore[index]
    return [first]


def warm_messages(prompt: Mapping[str, object]) -> List[dict]:
    messages = list(prompt["messages"])  # type: ignore[arg-type]
    if len(messages) > 1:
        return messages
    return messages + [
        {"role": "assistant", "content": "The first step is complete."},
        {"role": "user", "content": "Review the result, identify one edge case, and give the next concrete step."},
    ]


async def run_cold(prompts: Sequence[dict], args: argparse.Namespace, api_key: str) -> List[RequestResult]:
    semaphore = asyncio.Semaphore(args.concurrency)

    async def one(prompt: dict) -> RequestResult:
        async with semaphore:
            return await route_request(
                args.url,
                api_key,
                args.timeout,
                args.model,
                prompt,
                opening_messages(prompt),
                "nuri-cold-" + str(uuid.uuid4()),
                "cold",
                1,
            )

    return list(await asyncio.gather(*(one(prompt) for prompt in prompts)))


async def run_warm(prompts: Sequence[dict], args: argparse.Namespace, api_key: str) -> List[RequestResult]:
    semaphore = asyncio.Semaphore(args.concurrency)

    async def one(prompt: dict) -> RequestResult:
        async with semaphore:
            session_id = "nuri-warm-" + str(uuid.uuid4())
            turn_index = max(2, int(prompt["turn_index"]))
            prime = await route_request(
                args.url,
                api_key,
                args.timeout,
                args.model,
                prompt,
                opening_messages(prompt),
                session_id,
                "warm-prime",
                1,
            )
            if prime.error:
                return RequestResult(
                    "warm",
                    str(prompt["id"]),
                    turn_index,
                    prime.latency_ms,
                    status=prime.status,
                    error="prime failed: " + prime.error,
                )
            return await route_request(
                args.url,
                api_key,
                args.timeout,
                args.model,
                prompt,
                warm_messages(prompt),
                session_id,
                "warm",
                turn_index,
            )

    return list(await asyncio.gather(*(one(prompt) for prompt in prompts)))


async def run_mixed(prompts: Sequence[dict], args: argparse.Namespace, api_key: str) -> List[RequestResult]:
    semaphore = asyncio.Semaphore(args.concurrency)
    follow_ups = (
        "Continue with validation and name the most important edge case.",
        "A reviewer found a gap. Reconsider the assumptions and tighten the plan.",
        "Compare the safest recovery path with the fastest one.",
        "Finish with a concise verification checklist and rollback criteria.",
    )

    async def one(prompt: dict) -> List[RequestResult]:
        async with semaphore:
            session_id = "nuri-mixed-" + str(uuid.uuid4())
            messages = opening_messages(prompt)
            results = [
                await route_request(
                    args.url,
                    api_key,
                    args.timeout,
                    args.model,
                    prompt,
                    messages,
                    session_id,
                    "mixed",
                    1,
                )
            ]
            for offset, text in enumerate(follow_ups, start=2):
                messages = messages + [
                    {"role": "assistant", "content": "I recorded the previous step and its verification result."},
                    {"role": "user", "content": text},
                ]
                results.append(
                    await route_request(
                        args.url,
                        api_key,
                        args.timeout,
                        args.model,
                        prompt,
                        messages,
                        session_id,
                        "mixed",
                        offset,
                    )
                )
            return results

    nested = await asyncio.gather(*(one(prompt) for prompt in prompts))
    return [result for session in nested for result in session]


async def benchmark(prompts: Sequence[dict], args: argparse.Namespace, api_key: str) -> Dict[str, List[RequestResult]]:
    runners = {"cold": run_cold, "warm": run_warm, "mixed": run_mixed}
    output = {}
    for scenario in args.scenarios.split(","):
        scenario = scenario.strip()
        if scenario not in runners:
            raise ValueError("unknown scenario: " + scenario)
        selected = balanced_sample(prompts, args.sessions if scenario == "mixed" else args.limit)
        output[scenario] = await runners[scenario](selected, args, api_key)
    return output


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", default=DEFAULT_URL)
    parser.add_argument("--prompts", type=Path, default=DEFAULT_PROMPTS)
    parser.add_argument("--output", type=Path, help="optional JSON report path")
    parser.add_argument("--api-key-env", default="WEAVE_ROUTER_KEY")
    parser.add_argument("--model", default="weave-auto", help="routing selector sent in the request")
    parser.add_argument("--concurrency", type=int, default=16)
    parser.add_argument("--timeout", type=float, default=5.0, help="per-request timeout in seconds")
    parser.add_argument("--limit", type=int, default=300, help="prompts per cold and warm scenario")
    parser.add_argument("--sessions", type=int, default=20, help="mixed sessions; each sends five turns")
    parser.add_argument("--scenarios", default="cold,warm,mixed", help="comma-separated cold,warm,mixed")
    parser.add_argument("--max-p95-ms", type=float, default=50.0)
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.concurrency < 1 or args.timeout <= 0 or args.max_p95_ms <= 0:
        parser.error("concurrency, timeout, and max-p95-ms must be positive")
    api_key = os.environ.get(args.api_key_env)
    if not api_key:
        parser.error("set %s; router keys are accepted only through the environment" % args.api_key_env)
    try:
        prompts = load_prompts(args.prompts)
        results = asyncio.run(benchmark(prompts, args, api_key))
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        parser.error(str(exc))
    scenarios = {name: summarize_results(items, args.max_p95_ms) for name, items in results.items()}
    report = {
        "schema_version": "nuri-latency-v1",
        "url": args.url,
        "concurrency": args.concurrency,
        "max_p95_ms": args.max_p95_ms,
        "gate_passed": all(item["gate_passed"] for item in scenarios.values()),
        "scenarios": scenarios,
        "requests": [asdict(item) for items in results.values() for item in items],
    }
    rendered = json.dumps(report, indent=2, sort_keys=True) + "\n"
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(rendered, encoding="utf-8")
    print(rendered, end="")
    return 0 if report["gate_passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
