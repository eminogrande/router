#!/usr/bin/env python3
"""Daily live-router test (issue #87, also #79).

Runs once per invocation against the public endpoint:

  1. ``GET /readyz`` must answer 200, else fail closed (exit 2).
  2. Pick the first working operator key: ``NURI_OPERATOR_TOKEN``, then the
     comma/whitespace-delimited ``NURI_OPERATOR_TOKENS`` list, then the env
     vars named in ``NURI_OPERATOR_TOKEN_VARS``, in that order, deduplicated.
     A key works when ``GET /v1/models`` answers anything other than
     401/402/403; a network failure tries the next key. Zero working keys is
     exit 2.
  3. Probe every enabled model from the config once via a forced
     ``POST /v1/chat/completions``. Candidates are the config's enabled models
     intersected with the live ``GET /v1/models`` offering when that endpoint
     exists; a server without it probes the config models directly. An
     unavailable provider/model (401/402/403/404/502/503/504, or a
     connection/timeout failure) is ``skipped_unavailable`` and the run
     continues. A reachable HTTP 200 with an empty answer is a real failure,
     never a skip. An enabled ``refusal_only`` row is ``skipped_refusal_only``
     and never probed: the scorer serves it only on an explicit refusal signal,
     so forcing it by name asks the router to refuse (#79).
  4. 20 ``POST /v1/route`` decisions and 10 ``POST /v1/chat/completions`` with
     model "auto", the same battery the workflow ran inline before.
  5. Write ``report.json`` and ``summary.md`` naming every model reached and
     every skipped model with its reason, print the summary, and append it to
     ``GITHUB_STEP_SUMMARY`` when set.

Exit codes: 0 pass, 1 a gate failed, 2 setup failed (config unreadable, no
enabled models, /readyz down, no working key). Setup failures still write a
summary so the failure-issue step never reports "no summary" (#79).

The unavailability rule mirrors ``collect_labels.judge_unavailable`` (PR #512)
with one deliberate addition: 404 (unknown model) also means unavailable for
this run, because the daily test forces each model by name. 400/429/500 stay
per-response failures. The collapse gate only applies when at least two models
are reachable, so a 1-working-provider live pool does not false-fail (#87).

The p95 gate bounds a public-endpoint round trip, not local serving: each
sample is one request from a GitHub runner through the public load balancer to
the router and back. Healthy runs have measured 377-712 ms p95, so the gate
defaults to 2000 ms, which still catches a collapse (#79).

Standard library only; PyYAML is used when present, with the same regex
fallback the workflow used before. No token material is ever printed or
written: the report names only the key's env source.
"""

from __future__ import annotations

import argparse
import http.client
import json
import math
import os
import re
import statistics
import sys
import tempfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path

try:
    import yaml
except ImportError:
    yaml = None

DEFAULT_BASE_URL = "https://auto.paymentrequired.com"
DEFAULT_CONFIG = "config/nuri-models.yaml"
AUTO_ALIAS = "auto"
ROUTE_CALLS = 20
CHAT_CALLS = 10
COLLAPSE_SHARE = 0.80
READYZ_TIMEOUT_S = 30.0
KEY_TIMEOUT_S = 30.0
PROBE_TIMEOUT_S = 120.0
ROUTE_TIMEOUT_S = 60.0
CHAT_TIMEOUT_S = 180.0

# Key selection: these statuses mean the credential itself was refused.
KEY_REJECTED_CODES = (401, 402, 403)
# Model availability: collect_labels.UNAVAILABLE_HTTP_CODES plus 404, because
# a forced call to a model the router does not offer is unavailable for this
# run, not a per-response failure.
UNAVAILABLE_HTTP_CODES = (401, 402, 403, 404, 502, 503, 504)

PROBE_PROMPT = "Reply with the single word OK."
ROUTE_PROMPTS = [
    "What is the capital of France?",
    "Write a Python function that reverses a singly linked list in place.",
    "Prove that the square root of 2 is irrational.",
    "Translate 'the payment settled after three retries' into German.",
    "Summarize the tradeoffs between optimistic and pessimistic locking.",
    "Debug this SQL: SELECT * FROM orders WHERE created_at > NOW() - 7 GROUP BY customer_id;",
    "Explain why a TCP handshake needs three steps and not two.",
    "Give me a three-line bash snippet that counts lines in a file.",
    "Design a rate limiter for 10k requests per second across 20 nodes.",
    "What does the acronym L402 stand for in Lightning payments?",
    "Refactor this loop to a list comprehension: out = []\nfor x in rows:\n    if x > 3:\n        out.append(x * 2)",
    "A train leaves at 60 km/h and another at 90 km/h two hours later; when do they meet?",
    "Write a haiku about a router that never drops a request.",
    "Compare SQLite and PostgreSQL for a small embedded analytics workload.",
    "Explain the difference between authentication and authorization to a new engineer.",
    "Find the bug: function sum(a, b) { return a + b; } called with sum('1', 2).",
    "Draft a short incident update for a 20 minute routing degradation.",
    "What is the time complexity of quicksort in the worst case, and why?",
    "Convert 0.001 USDC on Base into atomic units and show the arithmetic.",
    "Plan a migration that adds a non-null column to a 200M row table without downtime.",
]
CHAT_PROMPTS = [
    "Reply with the single word OK.",
    "What is 17 plus 25? Answer with the number only.",
    "Name the capital of Japan in one word.",
    "Give one sentence explaining what a reverse proxy does.",
    "What is the HTTP status code for payment required? Number only.",
    "Write a one-line Python expression that squares a list of numbers.",
    "Say whether the following is true or false: TCP is connectionless.",
    "List two prime numbers greater than 50, comma separated.",
    "In one short sentence, what does p95 latency mean?",
    "Reply with the word READY and nothing else.",
]
TOOLS = [
    {
        "type": "function",
        "function": {
            "name": "search_docs",
            "description": "Search the product documentation.",
            "parameters": {
                "type": "object",
                "properties": {"query": {"type": "string"}},
                "required": ["query"],
            },
        },
    }
]


class SetupError(Exception):
    """The run cannot start: no working operator key."""


def _pool_rows(text):
    """(name, config) for every pool row, in file order.

    PyYAML when present, else the same two-level regex fallback the workflow
    used before. The fallback cannot see flags, so callers that need one get
    an empty result rather than a wrong one.
    """
    if yaml is not None:
        table = yaml.safe_load(text) or {}
        models = table.get("models") if isinstance(table, dict) else None
        return [(name, config) for name, config in (models or {}).items() if isinstance(config, dict)]
    rows, current, flags = [], None, {}
    for line in text.splitlines():
        header = re.match(r"^  (\S[^:]*):\s*$", line)
        if header:
            if current is not None:
                rows.append((current, flags))
            current, flags = header.group(1).strip(), {}
            continue
        field = re.match(r"^    (\w+):\s*(\S+)\s*$", line) if current else None
        if field:
            value = field.group(2)
            flags[field.group(1)] = {"true": True, "false": False}.get(value, value)
    if current is not None:
        rows.append((current, flags))
    return rows


def enabled_models(text):
    """Enabled model names from the pool config, in file order."""
    return [name for name, config in _pool_rows(text) if config.get("enabled") is True]


def refusal_only_models(text):
    """Enabled pool rows the scorer serves only on an explicit refusal signal.

    These models are reachable, but not by an ordinary request: the scorer
    drops them from every turn that carries no refusal signal, so a forced
    probe of one is refused by the router itself. The daily battery forces each
    model by name, so it must leave them out of the probe set (#79).
    """
    return [
        name
        for name, config in _pool_rows(text)
        if config.get("enabled") is True and config.get("refusal_only") is True
    ]


def candidate_tokens(env):
    """Ordered, deduplicated (source label, token) pairs. Never log the token."""
    candidates = []
    seen = set()

    def add(token, source):
        token = (token or "").strip()
        if token and token not in seen:
            seen.add(token)
            candidates.append((source, token))

    add(env.get("NURI_OPERATOR_TOKEN"), "NURI_OPERATOR_TOKEN")
    listed = [part for part in re.split(r"[,\s]+", env.get("NURI_OPERATOR_TOKENS") or "") if part]
    for index, token in enumerate(listed):
        add(token, f"NURI_OPERATOR_TOKENS[{index}]")
    for name in re.split(r"[,\s]+", env.get("NURI_OPERATOR_TOKEN_VARS") or ""):
        if name:
            add(env.get(name), name)
    return candidates


def http_call(url, token=None, body=None, timeout=30.0):
    """One HTTP call. Returns (code, payload, elapsed_ms, error).

    ``error`` is "" for any HTTP answer (including 4xx/5xx), "timeout" or
    "network" when no answer arrived; ``code`` is 0 then. ``payload`` is {}
    unless the body parsed as a JSON object.
    """
    headers = {"content-type": "application/json"}
    if token:
        headers["authorization"] = "Bearer " + token
    data = json.dumps(body).encode("utf-8") if body is not None else None
    request = urllib.request.Request(url, data=data, headers=headers)
    started = time.monotonic()
    code, raw, error = 0, b"", ""
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            code = response.status
            raw = response.read()
    except urllib.error.HTTPError as exc:
        code = exc.code
        try:
            raw = exc.read()
        except OSError:
            raw = b""
    except urllib.error.URLError as exc:
        error = "timeout" if isinstance(exc.reason, TimeoutError) else "network"
    except TimeoutError:
        error = "timeout"
    except (ConnectionError, OSError, http.client.HTTPException):
        error = "network"
    ms = (time.monotonic() - started) * 1000.0
    try:
        payload = json.loads(raw.decode("utf-8"))
    except (ValueError, UnicodeDecodeError):
        payload = {}
    if not isinstance(payload, dict):
        payload = {}
    return code, payload, ms, error


def unavailable_reason(code, error):
    """Why a probe means its provider/model is unavailable now, else None."""
    if error:
        return error
    if code in UNAVAILABLE_HTTP_CODES:
        return f"http_{code}"
    return None


def live_model_ids(payload):
    """Model ids from the OpenAI list shape, minus the routing alias.

    None when the payload is not a model listing (server without /v1/models);
    an empty list is a valid empty offering.
    """
    data = payload.get("data")
    if not isinstance(data, list):
        return None
    ids = []
    for entry in data:
        if not isinstance(entry, dict):
            return None
        model_id = entry.get("id")
        if isinstance(model_id, str) and model_id and model_id != AUTO_ALIAS:
            ids.append(model_id)
    return ids


def select_probe_targets(config_models, refusal_only, live_ids):
    """(forced-probe targets, not-offered, refusal-only), all in config order.

    Refusal-only rows never enter the forced probe: the router refuses an
    ordinary turn that names one, and that refusal is the gate working, not
    evidence the pool is down (#79). They stay in the report.
    """
    offered = None if live_ids is None else set(live_ids)
    targets, not_offered, skipped_refusal = [], [], []
    for model in config_models:
        if model in refusal_only:
            skipped_refusal.append(model)
        elif offered is not None and model not in offered:
            not_offered.append(model)
        else:
            targets.append(model)
    return targets, not_offered, skipped_refusal


def select_token(base_url, candidates):
    """First key whose /v1/models answer is not 401/402/403.

    Returns (source label, token, live model ids or None, probe status code).
    Raises SetupError when no candidate works.
    """
    for source, token in candidates:
        code, payload, _ms, error = http_call(base_url + "/v1/models", token=token, timeout=KEY_TIMEOUT_S)
        if error or code in KEY_REJECTED_CODES:
            continue
        live = live_model_ids(payload) if code == 200 else None
        return source, token, live, code
    raise SetupError("no working operator key: every candidate was refused (401/402/403) or unreachable")


def answer(payload):
    """(content, reasoning) of the first choice, stripped; "" when absent."""
    if not isinstance(payload, dict):
        return "", ""
    choices = payload.get("choices")
    if not isinstance(choices, list):
        choices = []
    first = choices[0] if choices and isinstance(choices[0], dict) else {}
    message = first.get("message")
    message = message if isinstance(message, dict) else {}
    return str(message.get("content") or "").strip(), str(message.get("reasoning") or "").strip()


def probe_model(base_url, token, model):
    """One forced completion; classify reachability without ever raising."""
    body = {"model": model, "max_tokens": 160, "messages": [{"role": "user", "content": PROBE_PROMPT}]}
    code, payload, ms, error = http_call(
        base_url + "/v1/chat/completions", token=token, body=body, timeout=PROBE_TIMEOUT_S
    )
    content, reasoning = answer(payload)
    row = {
        "model": model,
        "http": code,
        "ms": round(ms),
        "served": payload.get("model") or "",
        "answer_chars": len(content) or len(reasoning),
    }
    reason = unavailable_reason(code, error)
    if reason:
        row["status"], row["reason"] = "skipped_unavailable", reason
    elif code == 200 and (content or reasoning):
        row["status"], row["reason"] = "reachable", ""
    elif code == 200:
        row["status"], row["reason"] = "failed", "empty_answer"
    else:
        row["status"], row["reason"] = "failed", f"http_{code}"
    return row


def p95(values):
    """Nearest-rank p95, the same ceiling rule the inline workflow used."""
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(1, -(-int(0.95 * len(ordered) * 1000) // 1000))
    return ordered[min(rank, len(ordered)) - 1]


def build_report(
    *,
    date,
    base_url,
    readyz_http,
    key_source,
    model_rows,
    route_rows,
    chat_rows,
    route_calls,
    chat_calls,
    p95_limit,
    live_listing,
):
    """Pure gate/report/summary computation. Returns (report, markdown, passed)."""
    reachable = [row for row in model_rows if row["status"] == "reachable"]
    reached = [row for row in model_rows if row["http"] == 200]
    skipped = [row for row in model_rows if row["status"] == "skipped_unavailable"]
    not_offered = [row for row in model_rows if row["status"] == "skipped_not_offered"]
    refusal_only = [row for row in model_rows if row["status"] == "skipped_refusal_only"]
    failed_probes = [row for row in model_rows if row["status"] == "failed"]
    probed = [row for row in model_rows if row["status"] not in ("skipped_not_offered", "skipped_refusal_only")]

    route_ok = [row for row in route_rows if row["http"] == 200 and row["model"]]
    route_ms = [row["route_ms"] for row in route_ok]
    empty_answers = sum(1 for row in chat_rows if not row["answered"])
    route_p95 = p95(route_ms)
    route_median = round(statistics.median(route_ms)) if route_ms else 0

    mix, effort_mix = {}, {}
    for row in route_ok:
        mix[row["model"]] = mix.get(row["model"], 0) + 1
        effort = row["effort"] or "unset"
        effort_mix[effort] = effort_mix.get(effort, 0) + 1
    top_model, top_share = "", 0.0
    if mix:
        top_model, top_count = max(mix.items(), key=lambda item: item[1])
        top_share = top_count / len(route_ok)
    # #87: with a single reachable model every route lands on it by necessity;
    # the collapse rule only applies to a pool of at least two reachable models.
    collapse_applicable = len(reached) >= 2
    collapse_warning = (
        collapse_applicable
        and bool(route_ok)
        and any(count / len(route_ok) > COLLAPSE_SHARE for count in mix.values())
    )

    gates = {
        "models_reachable": bool(reachable),
        "models_healthy": not failed_probes,
        "routes_resolved": len(route_rows) == len(route_ok),
        "answers_non_empty": empty_answers == 0,
        "route_p95_within_limit": bool(route_ms) and route_p95 <= p95_limit,
        "collapse_warning_clear": not collapse_warning,
    }
    passed = all(gates.values())

    report = {
        "date": date,
        "status": "pass" if passed else "fail",
        "base_url": base_url,
        "readyz_http": readyz_http,
        "key": {"source": key_source},
        "gates": gates,
        "models": model_rows,
        "routes": {
            "calls": route_calls,
            "resolved": len(route_ok),
            "p95_ms": route_p95,
            "median_ms": route_median,
            "limit_ms": p95_limit,
            "mix": mix,
            "effort_mix": effort_mix,
            "samples": route_rows,
        },
        "chats": {"calls": chat_calls, "answered": chat_calls - empty_answers, "samples": chat_rows},
        "collapse": {
            "applicable": collapse_applicable,
            "warning": collapse_warning,
            "window": len(route_ok),
            "top_model": top_model,
            "top_share": round(top_share, 4),
        },
    }

    model_summary = ", ".join(f"{row['model']} {row['http']}/{row['ms']}ms" for row in probed) or "none"
    skipped_summary = ", ".join(f"{row['model']} ({row['reason']})" for row in skipped) or "none"
    refusal_summary = ", ".join(f"{row['model']} ({row['reason']})" for row in refusal_only) or "none"
    failed_summary = ", ".join(f"{row['model']} ({row['reason']})" for row in failed_probes) or "none"
    mix_summary = ", ".join(f"{name} {count}" for name, count in sorted(mix.items(), key=lambda item: -item[1])) or "none"
    effort_summary = ", ".join(f"{name} {count}" for name, count in sorted(effort_mix.items(), key=lambda item: -item[1])) or "none"
    failed_gates = ", ".join(name for name, ok in gates.items() if not ok) or "none"
    next_day = (datetime.fromisoformat(date).date() + timedelta(days=1)).isoformat()
    collapse_line = (
        f"Collapse warning: {str(collapse_warning).lower()} (top share {top_share:.2f} {top_model})"
        if collapse_applicable
        else "Collapse warning: n/a (fewer than 2 reachable models)"
    )
    lines = [
        f"# Nuri daily test {date} — {'PASS' if passed else 'FAIL'}",
        f"Models reachable: {len(reached)}/{len(probed)} probed ({model_summary})",
        f"Skipped unavailable: {skipped_summary}",
        f"Skipped refusal-only: {refusal_summary}",
        f"Failed probes: {failed_summary}",
    ]
    if live_listing:
        not_offered_summary = ", ".join(f"{row['model']} ({row['reason']})" for row in not_offered) or "none"
        lines.append(f"Not offered by /v1/models: {not_offered_summary}")
    lines.extend(
        [
            f"Routes: {len(route_ok)}/{route_calls} resolved, p95 {route_p95}ms, median {route_median}ms (limit {int(p95_limit)}ms)",
            f"Route mix: {mix_summary}",
            f"Effort mix: {effort_summary}",
            f"Auto answers: {chat_calls - empty_answers}/{chat_calls} non-empty",
            collapse_line,
            f"Failed gates: {failed_gates}",
            f"Key source: {key_source}",
            f"Endpoint: {base_url} (readyz {readyz_http})",
            f"Next run: {next_day} 06:00 UTC",
        ]
    )
    return report, "\n".join(lines) + "\n", passed


def write_outputs(work, report, markdown):
    (work / "report.json").write_text(json.dumps(report, separators=(",", ":")) + "\n", encoding="utf-8")
    (work / "summary.md").write_text(markdown, encoding="utf-8")
    print(markdown, end="")
    summary_path = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary_path:
        with open(summary_path, "a", encoding="utf-8") as handle:
            handle.write(markdown)


def setup_fail(work, date, base_url, reason):
    """Fail closed with exit 2, still leaving a summary for the issue step (#79)."""
    report = {"date": date, "status": "setup_fail", "base_url": base_url, "reason": reason}
    markdown = f"# Nuri daily test {date} — SETUP FAIL\nReason: {reason}\nEndpoint: {base_url}\n"
    write_outputs(work, report, markdown)
    return 2


def default_work_dir():
    runner_temp = os.environ.get("RUNNER_TEMP")
    if runner_temp:
        return str(Path(runner_temp) / "nuri-daily")
    return str(Path(tempfile.gettempdir()) / "nuri-daily")


def main(argv=None):
    parser = argparse.ArgumentParser(description="Daily live-router test (issue #87).")
    parser.add_argument("--base-url", default=os.environ.get("NURI_BASE_URL", DEFAULT_BASE_URL))
    parser.add_argument("--config", default=os.environ.get("NURI_CONFIG", DEFAULT_CONFIG))
    parser.add_argument("--work-dir", default=os.environ.get("NURI_WORK_DIR") or default_work_dir())
    parser.add_argument("--route-calls", type=int, default=ROUTE_CALLS)
    parser.add_argument("--chat-calls", type=int, default=CHAT_CALLS)
    parser.add_argument("--p95-limit-ms", default=os.environ.get("NURI_ROUTE_P95_LIMIT_MS", "2000"))
    parser.add_argument("--date", default=datetime.now(timezone.utc).date().isoformat())
    args = parser.parse_args(argv)

    work = Path(args.work_dir)
    work.mkdir(parents=True, exist_ok=True)
    base_url = args.base_url.rstrip("/")

    try:
        p95_limit = float(args.p95_limit_ms)
    except (TypeError, ValueError):
        return setup_fail(work, args.date, base_url, f"invalid p95 limit {args.p95_limit_ms!r}")
    if not math.isfinite(p95_limit) or p95_limit < 0:
        return setup_fail(work, args.date, base_url, f"invalid p95 limit {args.p95_limit_ms!r}")

    try:
        config_text = Path(args.config).read_text(encoding="utf-8")
    except OSError:
        return setup_fail(work, args.date, base_url, f"cannot read config {args.config}")
    try:
        config_models = enabled_models(config_text)
        refusal_only = set(refusal_only_models(config_text))
    except Exception as exc:  # noqa: BLE001 - any parse failure fails closed, coarsely
        return setup_fail(work, args.date, base_url, f"cannot parse config {args.config} ({exc.__class__.__name__})")
    if not config_models:
        return setup_fail(work, args.date, base_url, f"no enabled models in {args.config}")

    readyz_code, _payload, _ms, readyz_error = http_call(base_url + "/readyz", timeout=READYZ_TIMEOUT_S)
    if readyz_error or readyz_code != 200:
        return setup_fail(work, args.date, base_url, f"/readyz failed ({readyz_error or 'http ' + str(readyz_code)})")

    candidates = candidate_tokens(os.environ)
    if not candidates:
        return setup_fail(
            work,
            args.date,
            base_url,
            "no operator token configured (set NURI_OPERATOR_TOKEN, NURI_OPERATOR_TOKENS or NURI_OPERATOR_TOKEN_VARS)",
        )
    try:
        key_source, token, live_ids, _probe_code = select_token(base_url, candidates)
    except SetupError as exc:
        return setup_fail(work, args.date, base_url, str(exc))

    probe_targets, not_offered, skipped_refusal = select_probe_targets(config_models, refusal_only, live_ids)
    model_rows = [probe_model(base_url, token, model) for model in probe_targets]
    model_rows.extend(
        {
            "model": model,
            "status": "skipped_not_offered",
            "reason": "not_in_v1_models",
            "http": 0,
            "ms": 0,
            "served": "",
            "answer_chars": 0,
        }
        for model in not_offered
    )
    model_rows.extend(
        {
            "model": model,
            "status": "skipped_refusal_only",
            "reason": "refusal_only",
            "http": 0,
            "ms": 0,
            "served": "",
            "answer_chars": 0,
        }
        for model in skipped_refusal
    )

    route_rows = []
    for index in range(args.route_calls):
        body = {"model": AUTO_ALIAS, "messages": [{"role": "user", "content": ROUTE_PROMPTS[index % len(ROUTE_PROMPTS)]}]}
        if index % 5 == 4:
            body["tools"] = TOOLS
        code, payload, ms, _error = http_call(base_url + "/v1/route", token=token, body=body, timeout=ROUTE_TIMEOUT_S)
        route_rows.append(
            {"http": code, "route_ms": round(ms), "model": payload.get("model") or "", "effort": payload.get("effort") or ""}
        )

    chat_rows = []
    for index in range(args.chat_calls):
        body = {
            "model": AUTO_ALIAS,
            "max_tokens": 200,
            "messages": [{"role": "user", "content": CHAT_PROMPTS[index % len(CHAT_PROMPTS)]}],
        }
        code, payload, ms, _error = http_call(
            base_url + "/v1/chat/completions", token=token, body=body, timeout=CHAT_TIMEOUT_S
        )
        content, reasoning = answer(payload)
        chat_rows.append(
            {
                "http": code,
                "ms": round(ms),
                "model": payload.get("model") or "",
                "answer_chars": len(content),
                "reasoning_chars": len(reasoning),
                "answered": code == 200 and bool(content),
            }
        )

    report, markdown, passed = build_report(
        date=args.date,
        base_url=base_url,
        readyz_http=readyz_code,
        key_source=key_source,
        model_rows=model_rows,
        route_rows=route_rows,
        chat_rows=chat_rows,
        route_calls=args.route_calls,
        chat_calls=args.chat_calls,
        p95_limit=p95_limit,
        live_listing=live_ids is not None,
    )
    write_outputs(work, report, markdown)
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())