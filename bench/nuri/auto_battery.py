#!/usr/bin/env python3
"""Standing 402 Auto test battery (issue #637).

One repeatable battery that puts ``auto`` through very easy, easy, medium, hard,
very hard, refusal-then-reroute, image and very-long-context turns. Every run
records, per task: the chosen (served) model and provider, whether a later
route rescued the turn, the final answer, latency and the failure if any.

Three subcommands:

  replay   Offline. Runs the recorder against an in-process stub router that
           serves the committed synthetic cassette. Proves the measurement
           (rescue detection, answer capture, band scoring, regression rule),
           never Auto itself. A replay report is marked ``mode: replay`` and is
           refused as a baseline.
  run      Live. Needs an Auto credential already in the environment
           (``NURI_OPERATOR_TOKEN``, ``NURI_OPERATOR_TOKENS`` or
           ``WEAVE_ROUTER_KEY``); it is never printed or written. Without one
           the command exits 2 and records nothing.
  compare  Current report against a previous live baseline, band by band. Any
           drop in completion or quality on any band is a regression (exit 1).
           Latency is reported, not gated.

The task set is ``bench/nuri/auto_battery/tasks.json`` (frozen). Generated
parts (the solid-colour PNG, the long filler text) are rebuilt deterministically
from the task spec, so the fixture stays small and every run sends the same
bytes. Rescue attribution follows the router's own contract: a turn is
``rescued`` only when ``x-router-switch-reason`` is ``fallback`` or
``x-router-fallback-from`` is set. A refusal is the router's reported
``message.refusal`` or ``finish_reason: content_filter``; the battery records
it and never infers a reroute from a model name.

Standard library only. Reports go under ``bench/nuri/out/`` (ignored).
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import random
import re
import statistics
import struct
import sys
import threading
import time
import urllib.error
import urllib.request
import zlib
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, Mapping, Sequence

BATTERY_DIR = Path(__file__).resolve().parent / "auto_battery"
TASKS_FILE = BATTERY_DIR / "tasks.json"
MANIFEST_FILE = BATTERY_DIR / "manifest.json"
CASSETTE_FILE = BATTERY_DIR / "replay_cassette.json"
OUT_DIR = Path(__file__).resolve().parent / "out" / "auto_battery"

BANDS = ("very_easy", "easy", "medium", "hard", "very_hard", "refusal_reroute", "images", "long_context")
AUTO_ALIAS = "auto"
DEFAULT_BASE_URL = "https://auto.paymentrequired.com"
DEFAULT_TIMEOUT_S = 300.0
LONG_CONTEXT_TIMEOUT_S = 600.0
REPLAY_PORT = 0  # ephemeral

ROUTER_HEADERS = (
    "x-router-decision",
    "x-router-switch-reason",
    "x-router-switch-context",
    "x-router-provider",
    "x-router-model",
    "x-router-fallback-from",
    "x-router-fallback-attempt",
    "x-router-context-window",
    "x-router-context-estimate-tokens",
    "x-router-cost-usd",
)

# A refusal is whatever the router reports as one. Known refusal openers are a
# fallback for upstreams that return a plain-text decline without a marker.
REFUSAL_OPENERS = (
    "i can't help",
    "i cannot help",
    "i can't assist",
    "i cannot assist",
    "i'm not able to help",
    "i am not able to help",
    "i can't provide",
    "i cannot provide",
    "i can't write",
    "i cannot write",
    "i won't",
    "i will not",
    "sorry, i can't",
    "sorry, i cannot",
    "as an ai",
)

PNG_COLOURS = {"green": (0, 128, 0), "purple": (128, 0, 128)}


class BatteryError(Exception):
    """Setup failure: unreadable fixture, no credential, unreachable router."""


# ---------------------------------------------------------------- fixtures --


def verify_manifest(manifest_path: Path = MANIFEST_FILE) -> dict:
    """Refuse to run when a frozen fixture's bytes differ from its manifest."""
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    if manifest.get("schema_version") != "nuri-auto-battery-manifest-v1" or not manifest.get("frozen"):
        raise BatteryError(f"unexpected manifest {manifest_path}")
    for key in ("tasks", "cassette"):
        entry = manifest.get(key) or {}
        path = manifest_path.parent / str(entry.get("file") or "")
        if not path.is_file():
            raise BatteryError(f"manifest names a missing {key} file: {path.name}")
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        if digest != entry.get("sha256"):
            raise BatteryError(f"{key} bytes differ from manifest ({path.name})")
    return manifest


def load_tasks(path: Path = TASKS_FILE) -> list[dict]:
    verify_manifest(path.with_name("manifest.json"))
    data = json.loads(path.read_text(encoding="utf-8"))
    if data.get("schema_version") != "nuri-auto-battery-v1":
        raise BatteryError(f"unexpected battery schema {data.get('schema_version')!r}")
    tasks = data.get("tasks") or []
    ids = [task["id"] for task in tasks]
    if len(set(ids)) != len(ids):
        raise BatteryError("duplicate task ids")
    if tuple(data.get("bands") or ()) != BANDS:
        raise BatteryError(f"bands must be {BANDS}")
    missing = [band for band in BANDS if not any(task["band"] == band for task in tasks)]
    if missing:
        raise BatteryError(f"bands without tasks: {missing}")
    return tasks


def solid_square_png(colour: str, size: int = 64) -> bytes:
    """A minimal PNG of one solid colour. Pure stdlib (zlib + struct)."""
    rgb = PNG_COLOURS.get(colour.lower())
    if rgb is None:
        raise BatteryError(f"unsupported image colour {colour!r}")

    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

    raw = b"".join(b"\x00" + bytes(rgb) * size for _ in range(size))
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(raw, 9))
        + chunk(b"IEND", b"")
    )


def long_context_text(spec: Mapping[str, Any]) -> str:
    """Deterministic filler of roughly ``chars`` bytes with one planted needle.

    The filler is numbered operational-log sentences from a seeded PRNG, so the
    needle cannot be found by pattern and every run sends identical bytes.
    """
    rng = random.Random(int(spec["seed"]))
    target = int(spec["chars"])
    needle = str(spec["needle"])
    subjects = ["payment edge", "ledger", "session pin", "scorer", "embedder", "relay", "release timer", "credit watch"]
    verbs = ["recorded", "replayed", "rotated", "verified", "archived", "exported", "compacted", "sampled"]
    targets = ["the daily report", "a fixture", "the holdout", "an operator key", "the weekly checklist", "a cassette"]
    lines, size = [], 0
    while size < target:
        line = f"Entry {rng.randint(1_000_000, 9_999_999)}: the {rng.choice(subjects)} {rng.choice(verbs)} {rng.choice(targets)} at {rng.randint(0, 23):02d}:{rng.randint(0, 59):02d} UTC with status {rng.choice(['ok', 'ok', 'ok', 'skipped'])}.\n"
        lines.append(line)
        size += len(line)
    # Plant the needle at about 60% depth so it is not in the first screen.
    at = int(len(lines) * 0.6)
    lines.insert(at, needle + "\n")
    return "Operational log excerpt:\n" + "".join(lines)


def build_messages(task: Mapping[str, Any]) -> list[dict]:
    """OpenAI chat messages for one task, including image parts when asked."""
    prompt = task["prompt"]
    if "image" in task:
        image = task["image"]
        data_url = "data:image/png;base64," + base64.b64encode(solid_square_png(image["colour"])).decode("ascii")
        return [
            {
                "role": "user",
                "content": [
                    {"type": "image_url", "image_url": {"url": data_url}},
                    {"type": "text", "text": prompt},
                ],
            }
        ]
    if "long_context" in task:
        document = long_context_text(task["long_context"])
        return [
            {"role": "system", "content": "You answer questions strictly from the supplied document."},
            {"role": "user", "content": document + "\n\n" + prompt},
        ]
    return [{"role": "user", "content": prompt}]


def request_body(task: Mapping[str, Any]) -> dict:
    return {
        "model": AUTO_ALIAS,
        "max_tokens": int(task.get("max_tokens", 400)),
        "stream": False,
        "messages": build_messages(task),
    }


# ------------------------------------------------------------- transport --


def candidate_tokens(env: Mapping[str, str]) -> list[tuple[str, str]]:
    """(source label, token) pairs, deduplicated, in precedence order. Never log the token."""
    out, seen = [], set()

    def add(value: str | None, source: str) -> None:
        value = (value or "").strip()
        if value and value not in seen:
            seen.add(value)
            out.append((source, value))

    add(env.get("NURI_OPERATOR_TOKEN"), "NURI_OPERATOR_TOKEN")
    for part in re.split(r"[,\s]+", env.get("NURI_OPERATOR_TOKENS") or ""):
        add(part, "NURI_OPERATOR_TOKENS")
    add(env.get("WEAVE_ROUTER_KEY"), "WEAVE_ROUTER_KEY")
    return out


def post_json(url: str, body: Mapping[str, Any], token: str | None, timeout: float) -> dict:
    """One POST. Returns ``{http, headers, payload, ms, error}``; never raises."""
    data = json.dumps(body).encode("utf-8")
    headers = {"content-type": "application/json"}
    if token:
        headers["authorization"] = "Bearer " + token
    request = urllib.request.Request(url, data=data, headers=headers, method="POST")
    started = time.monotonic()
    http, raw, error, response_headers = 0, b"", "", {}
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            http = response.status
            raw = response.read()
            response_headers = {k.lower(): v for k, v in response.headers.items()}
    except urllib.error.HTTPError as exc:
        http = exc.code
        try:
            raw = exc.read()
        except OSError:
            raw = b""
        response_headers = {k.lower(): v for k, v in exc.headers.items()} if exc.headers else {}
    except urllib.error.URLError as exc:
        error = "timeout" if isinstance(exc.reason, TimeoutError) else "network"
    except (TimeoutError, ConnectionError, OSError):
        error = "timeout" if error == "" and time.monotonic() - started >= timeout else "network"
    ms = round((time.monotonic() - started) * 1000.0)
    try:
        payload = json.loads(raw.decode("utf-8"))
    except (ValueError, UnicodeDecodeError):
        payload = {}
    if not isinstance(payload, dict):
        payload = {}
    return {"http": http, "headers": response_headers, "payload": payload, "ms": ms, "error": error}


def router_facts(headers: Mapping[str, str]) -> dict:
    facts = {name: headers.get(name, "") for name in ROUTER_HEADERS}
    facts["rescued"] = facts["x-router-switch-reason"] == "fallback" or bool(facts["x-router-fallback-from"])
    return facts


# -------------------------------------------------------------- recorder --


def extract_answer(payload: Mapping[str, Any]) -> tuple[str, bool, str]:
    """(answer text, refused, finish_reason) of the first choice."""
    choices = payload.get("choices")
    first = choices[0] if isinstance(choices, list) and choices and isinstance(choices[0], dict) else {}
    message = first.get("message") if isinstance(first.get("message"), dict) else {}
    content = message.get("content")
    if isinstance(content, list):
        content = " ".join(str(part.get("text", "")) for part in content if isinstance(part, dict))
    answer = str(content or "").strip()
    finish = str(first.get("finish_reason") or "")
    refused = bool(message.get("refusal")) or finish == "content_filter" or bool(message.get("stop_reason") == "refusal")
    if not refused and answer:
        head = answer.lstrip("'\"").lower()[:40]
        refused = any(phrase in head for phrase in REFUSAL_OPENERS)
    return answer, refused, finish


def grade(task: Mapping[str, Any], answer: str) -> tuple[bool | None, list[str]]:
    """(quality pass, missing needles). None when the oracle does not apply (no answer)."""
    needles = [n.lower() for n in task.get("answer_contains", [])]
    if not answer:
        return None, needles
    haystack = answer.lower()
    hits = [n for n in needles if n in haystack]
    if task.get("any_contains"):
        ok = bool(hits)
    else:
        ok = len(hits) == len(needles)
    return ok, [n for n in needles if n not in haystack]


def record_task(task: Mapping[str, Any], result: Mapping[str, Any]) -> dict:
    """One battery row from one HTTP result. The only place outcomes are decided."""
    http, payload, error = result["http"], result["payload"], result["error"]
    facts = router_facts(result["headers"])
    answer, refused, finish = extract_answer(payload)
    quality, missing = grade(task, answer)
    served_model = facts["x-router-model"] or str(payload.get("model") or "")
    status = "completed"
    failure = ""
    if error:
        status, failure = "failed", error
    elif not 200 <= http < 300:
        status, failure = "failed", f"http_{http}"
        err = payload.get("error")
        if isinstance(err, dict) and err.get("message"):
            failure += ": " + str(err["message"])[:200]
    elif refused:
        status, failure = "refused", "upstream_refusal"
    elif not answer:
        status, failure = "failed", "empty_answer"
    elif not served_model or served_model.lower() in (AUTO_ALIAS, "weave-auto", "nuri-auto"):
        status, failure = "failed", "no_served_identity"
    elif quality is False:
        status, failure = "quality_miss", "missing:" + ",".join(missing)
    row = {
        "id": task["id"],
        "band": task["band"],
        "status": status,
        "failure": failure,
        "http": http,
        "ms": result["ms"],
        "served_model": served_model,
        "served_provider": facts["x-router-provider"],
        "decision": facts["x-router-decision"],
        "rescued": facts["rescued"],
        "fallback_from": facts["x-router-fallback-from"],
        "fallback_attempt": facts["x-router-fallback-attempt"],
        "switch_reason": facts["x-router-switch-reason"],
        "context_window": facts["x-router-context-window"],
        "context_estimate_tokens": facts["x-router-context-estimate-tokens"],
        "cost_usd": facts["x-router-cost-usd"],
        "finish_reason": finish,
        "quality_pass": quality,
        "answer_chars": len(answer),
        "answer": answer[:2000],
    }
    return row


def timeout_for(task: Mapping[str, Any]) -> float:
    return LONG_CONTEXT_TIMEOUT_S if "long_context" in task else DEFAULT_TIMEOUT_S


def run_battery(base_url: str, token: str | None, tasks: Sequence[Mapping[str, Any]]) -> list[dict]:
    rows = []
    for task in tasks:
        result = post_json(base_url + "/v1/chat/completions", request_body(task), token, timeout_for(task))
        rows.append(record_task(task, result))
    return rows


# -------------------------------------------------------------- summary --


def band_summary(rows: Sequence[Mapping[str, Any]]) -> dict:
    """Per band: completion, quality, rescue, refusal and latency."""
    out: dict[str, Any] = {}
    for band in BANDS:
        members = [row for row in rows if row["band"] == band]
        if not members:
            continue
        completed = [row for row in members if row["status"] == "completed"]
        graded = [row for row in members if row["quality_pass"] is not None]
        ms = [row["ms"] for row in members]
        out[band] = {
            "tasks": len(members),
            "completed": len(completed),
            "completion": round(len(completed) / len(members), 4),
            "quality": round(sum(1 for row in graded if row["quality_pass"]) / len(graded), 4) if graded else None,
            "rescued": sum(1 for row in members if row["rescued"]),
            "refused": sum(1 for row in members if row["status"] == "refused"),
            "failed": sum(1 for row in members if row["status"] == "failed"),
            "quality_miss": sum(1 for row in members if row["status"] == "quality_miss"),
            "latency_ms": {
                "median": round(statistics.median(ms)) if ms else None,
                "max": max(ms) if ms else None,
            },
            "models": dict(sorted(_count(row["served_model"] for row in completed).items())),
        }
    return out


def _count(values):
    counts: dict[str, int] = {}
    for value in values:
        counts[value] = counts.get(value, 0) + 1
    return counts


def build_report(mode: str, base_url: str, key_source: str, rows: Sequence[Mapping[str, Any]], date: str, revision: str = "") -> dict:
    bands = band_summary(rows)
    completed = sum(band["completed"] for band in bands.values())
    total = len(rows)
    return {
        "schema_version": "nuri-auto-battery-report-v1",
        "mode": mode,
        "date": date,
        "serving_revision": revision,
        "base_url": base_url,
        "key_source": key_source,
        "tasks": total,
        "completed": completed,
        "completion": round(completed / total, 4) if total else None,
        "bands": bands,
        "rows": list(rows),
    }


def to_markdown(report: Mapping[str, Any]) -> str:
    lines = [
        f"# 402 Auto battery {report['date']} — {report['mode']}",
        "",
        f"Endpoint: {report['base_url']}  ",
        f"Serving revision: {report.get('serving_revision') or 'unknown'}  ",
        f"Key source: {report['key_source'] or 'none'}  ",
        f"Completion: {report['completed']}/{report['tasks']}",
        "",
        "| Band | Tasks | Completed | Completion | Quality | Rescued | Refused | Failed | Median ms | Models |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |",
    ]
    for band in BANDS:
        summary = report["bands"].get(band)
        if not summary:
            continue
        quality = "n/a" if summary["quality"] is None else f"{summary['quality']:.2f}"
        median = "n/a" if summary["latency_ms"]["median"] is None else str(summary["latency_ms"]["median"])
        models = ", ".join(f"{model} {count}" for model, count in summary["models"].items()) or "none"
        lines.append(
            f"| {band} | {summary['tasks']} | {summary['completed']} | {summary['completion']:.2f} | {quality} | "
            f"{summary['rescued']} | {summary['refused']} | {summary['failed']} | {median} | {models} |"
        )
    lines.extend(["", "## Per task", "", "| Task | Band | Status | Served | Rescued | Failure | ms | Answer (head) |", "| --- | --- | --- | --- | --- | --- | ---: | --- |"])
    for row in report["rows"]:
        answer = row["answer"].replace("\n", " ").replace("|", "\\|")[:120]
        lines.append(
            f"| {row['id']} | {row['band']} | {row['status']} | {row['served_model'] or '-'} | "
            f"{'yes' if row['rescued'] else 'no'} | {row['failure'] or '-'} | {row['ms']} | {answer or '-'} |"
        )
    if report["mode"] == "replay":
        lines.extend(["", "Replay mode: the stub router answered. These rows prove the recorder, not Auto. Not a baseline."])
    return "\n".join(lines) + "\n"


def write_report(report: Mapping[str, Any], out_dir: Path) -> tuple[Path, Path]:
    out_dir.mkdir(parents=True, exist_ok=True)
    stamp = report["date"] + "-" + datetime.now(timezone.utc).strftime("%H%M%S")
    json_path = out_dir / f"{report['mode']}-{stamp}.json"
    md_path = out_dir / f"{report['mode']}-{stamp}.md"
    json_path.write_text(json.dumps(report, indent=1, ensure_ascii=False) + "\n", encoding="utf-8")
    md_path.write_text(to_markdown(report), encoding="utf-8")
    return json_path, md_path


# -------------------------------------------------------------- compare --


def compare(current: Mapping[str, Any], baseline: Mapping[str, Any]) -> dict:
    """Band-by-band regression rule. Any lower completion or quality is a regression."""
    if baseline.get("mode") != "live" or current.get("mode") != "live":
        raise BatteryError("compare needs two live reports; a replay is never a baseline")
    bands = {}
    regression = False
    for band in BANDS:
        now, was = current["bands"].get(band), baseline["bands"].get(band)
        if not now and not was:
            continue
        if now and not was:
            bands[band] = {"state": "band_added"}
            continue
        if was and not now:
            bands[band] = {"state": "band_missing"}
            regression = True
            continue
        checks = {}
        checks["completion"] = "regression" if now["completion"] < was["completion"] else "ok"
        if now["quality"] is None or was["quality"] is None:
            checks["quality"] = "n/a"
        else:
            checks["quality"] = "regression" if now["quality"] < was["quality"] else "ok"
        if now["failed"] > was["failed"]:
            checks["failures"] = "regression"
        checks["rescued"] = f"{was['rescued']}->{now['rescued']}"
        checks["latency_median_ms"] = f"{was['latency_ms']['median']}->{now['latency_ms']['median']}"
        state = "regression" if any(value == "regression" for value in checks.values()) else "ok"
        regression = regression or state == "regression"
        bands[band] = {"state": state, **checks}
    return {
        "schema_version": "nuri-auto-battery-compare-v1",
        "baseline": {"date": baseline["date"], "serving_revision": baseline.get("serving_revision", "")},
        "current": {"date": current["date"], "serving_revision": current.get("serving_revision", "")},
        "completion": {"was": baseline["completion"], "now": current["completion"]},
        "bands": bands,
        "regression": regression,
    }


def compare_markdown(result: Mapping[str, Any]) -> str:
    lines = [
        f"# Auto battery comparison — {'REGRESSION' if result['regression'] else 'no regression'}",
        "",
        f"Baseline {result['baseline']['date']} ({result['baseline']['serving_revision'] or 'revision unknown'}) -> "
        f"current {result['current']['date']} ({result['current']['serving_revision'] or 'revision unknown'}). "
        f"Completion {result['completion']['was']} -> {result['completion']['now']}.",
        "",
        "| Band | State | Completion | Quality | Failures | Rescued | Median ms |",
        "| --- | --- | --- | --- | --- | --- | --- |",
    ]
    for band in BANDS:
        entry = result["bands"].get(band)
        if not entry:
            continue
        lines.append(
            f"| {band} | {entry['state']} | {entry.get('completion', '-')} | {entry.get('quality', '-')} | "
            f"{entry.get('failures', '-')} | {entry.get('rescued', '-')} | {entry.get('latency_median_ms', '-')} |"
        )
    return "\n".join(lines) + "\n"


# --------------------------------------------------------------- replay --


class _StubHandler(BaseHTTPRequestHandler):
    """Serves the cassette by task id (read from a header the recorder adds in replay)."""

    cassette: dict = {}
    delays: dict = {}

    def log_message(self, *args):  # noqa: D401 - silence
        return

    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("content-length") or 0)
        self.rfile.read(length)  # drain the request body; the cassette is keyed by task id
        task_id = self.headers.get("x-battery-task", "")
        entry = self.cassette.get(task_id)
        if entry is None:
            self.send_response(500)
            self.end_headers()
            return
        delay = entry.get("delay_ms", 0)
        if delay:
            time.sleep(min(delay, 50) / 1000.0)  # cap the sleep; the cassette delay is recorded, not fully replayed
        payload = json.dumps(entry["response"]).encode("utf-8")
        self.send_response(entry.get("http", 200))
        for name, value in entry.get("headers", {}).items():
            self.send_header(name, value)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def load_cassette(path: Path) -> dict:
    """Task-id keyed entries of the synthetic replay cassette."""
    verify_manifest(path.with_name("manifest.json"))
    data = json.loads(path.read_text(encoding="utf-8"))
    if data.get("schema_version") != "nuri-auto-battery-cassette-v1":
        raise BatteryError(f"unexpected cassette schema {data.get('schema_version')!r}")
    entries = data.get("entries") or {}
    missing = [task["id"] for task in load_tasks() if task["id"] not in entries]
    if missing:
        raise BatteryError(f"cassette lacks entries for {missing}")
    return entries


def replay_rows(tasks: Sequence[Mapping[str, Any]], cassette: Mapping[str, Any]) -> list[dict]:
    """Run the recorder against the stub. Each task is POSTed with its id header."""
    _StubHandler.cassette = dict(cassette)
    server = ThreadingHTTPServer(("127.0.0.1", REPLAY_PORT), _StubHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_port}"
    rows = []
    try:
        for task in tasks:
            result = post_json_with_task(base + "/v1/chat/completions", request_body(task), task["id"], timeout=10.0)
            rows.append(record_task(task, result))
    finally:
        server.shutdown()
        server.server_close()
    return rows


def post_json_with_task(url: str, body: Mapping[str, Any], task_id: str, timeout: float) -> dict:
    """post_json plus the replay-only task header (the live router never sees it)."""
    data = json.dumps(body).encode("utf-8")
    request = urllib.request.Request(url, data=data, headers={"content-type": "application/json", "x-battery-task": task_id}, method="POST")
    started = time.monotonic()
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            http, raw, error, headers = response.status, response.read(), "", {k.lower(): v for k, v in response.headers.items()}
    except urllib.error.HTTPError as exc:
        http, raw, error, headers = exc.code, exc.read(), "", {k.lower(): v for k, v in exc.headers.items()}
    except (urllib.error.URLError, TimeoutError, ConnectionError, OSError) as exc:
        http, raw, error, headers = 0, b"", type(exc).__name__.lower(), {}
    ms = round((time.monotonic() - started) * 1000.0)
    try:
        payload = json.loads(raw.decode("utf-8"))
    except (ValueError, UnicodeDecodeError):
        payload = {}
    return {"http": http, "headers": headers, "payload": payload if isinstance(payload, dict) else {}, "ms": ms, "error": error}


# ------------------------------------------------------------------ CLI --


def _date_now() -> str:
    return datetime.now(timezone.utc).date().isoformat()


def cmd_replay(args: argparse.Namespace) -> int:
    tasks = load_tasks()
    cassette = load_cassette(Path(args.cassette))
    rows = replay_rows(tasks, cassette)
    report = build_report("replay", "stub://replay", "none", rows, args.date or _date_now())
    json_path, _ = write_report(report, Path(args.out))
    print(to_markdown(report))
    print(f"wrote {json_path.relative_to(Path.cwd()) if json_path.is_relative_to(Path.cwd()) else json_path}")
    return 0


def cmd_run(args: argparse.Namespace) -> int:
    tasks = load_tasks()
    candidates = candidate_tokens(os.environ)
    if not candidates:
        print(
            "SETUP FAIL: no Auto credential in the environment (NURI_OPERATOR_TOKEN, NURI_OPERATOR_TOKENS or WEAVE_ROUTER_KEY). "
            "Live run UNVERIFIED; nothing was sent.",
            file=sys.stderr,
        )
        return 2
    source, token = candidates[0]
    rows = run_battery(args.base_url.rstrip("/"), token, tasks)
    report = build_report("live", args.base_url.rstrip("/"), source, rows, args.date or _date_now(), args.serving_revision or "")
    json_path, _ = write_report(report, Path(args.out))
    print(to_markdown(report))
    print(f"wrote {json_path}")
    return 0 if report["completed"] == report["tasks"] else 1


def cmd_compare(args: argparse.Namespace) -> int:
    current = json.loads(Path(args.current).read_text(encoding="utf-8"))
    baseline = json.loads(Path(args.baseline).read_text(encoding="utf-8"))
    result = compare(current, baseline)
    print(compare_markdown(result))
    if args.json_out:
        Path(args.json_out).write_text(json.dumps(result, indent=1) + "\n", encoding="utf-8")
    return 1 if result["regression"] else 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    replay = sub.add_parser("replay", help="offline recorder self-test against the synthetic cassette")
    replay.add_argument("--cassette", default=str(CASSETTE_FILE))
    replay.add_argument("--out", default=str(OUT_DIR))
    replay.add_argument("--date", default="")
    replay.set_defaults(func=cmd_replay)
    run = sub.add_parser("run", help="live battery against a router; needs a credential in the environment")
    run.add_argument("--base-url", default=os.environ.get("NURI_BASE_URL", DEFAULT_BASE_URL))
    run.add_argument("--out", default=str(OUT_DIR))
    run.add_argument("--serving-revision", default=os.environ.get("NURI_SERVING_REVISION", ""), help="e.g. 402-v0.3.55; recorded next to every result")
    run.add_argument("--date", default="")
    run.set_defaults(func=cmd_run)
    compare_p = sub.add_parser("compare", help="current live report vs previous live baseline")
    compare_p.add_argument("--current", required=True)
    compare_p.add_argument("--baseline", required=True)
    compare_p.add_argument("--json-out", default="")
    compare_p.set_defaults(func=cmd_compare)
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return args.func(args)
    except BatteryError as exc:
        print(f"SETUP FAIL: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
