#!/usr/bin/env python3
"""Turn the uploaded Pi session corpus into cached training rows.

The corpus parts under ``training/pi-sessions`` are read once per run. Every
session becomes one training row whose difficulty comes from the documented
session-outcome proxy in ``session_labels``; its prompt is embedded once with a
one-shot embedder container and the finished row is appended to
``training/pi-rows.jsonl``.

Because the row already carries its 512d embedding, a later retrain only runs
XGBoost: nothing is embedded twice. A row whose ``row_id`` is already in the
output file is never embedded or written again, so every run is idempotent and
the file only ever grows.

The outcome is a proxy, never ground truth: the promotion gate decides whether
a model trained on these rows is allowed to serve.
"""

from __future__ import annotations

import argparse
import fcntl
import hashlib
import json
import os
import pathlib
import re
import sys
import time
from typing import Any, Dict, Iterator, List, Mapping, Sequence

TRAINING_DIR = pathlib.Path(__file__).resolve().parent
SIDECAR_ROOT = TRAINING_DIR.parent
for _path in (str(TRAINING_DIR), str(SIDECAR_ROOT)):
    if _path not in sys.path:
        sys.path.insert(0, _path)

from collect_labels import Embedder, training_row  # noqa: E402
from session_labels import REFUSAL, classify, prompt_signals  # noqa: E402

SOURCE = "pi_archive"
EMBED_TEXT_CAP = 2000  # matches the embedder's 512-token window
EMBED_CHUNK = 100

# The archive text is a flat transcript, so tool and upstream failures are read
# from the lines that carry them rather than from structured tool results.
TOOL_FAILURE = re.compile(
    r"(?:tool (?:call )?(?:error|failed|failure)|command failed|"
    r"exit(?:ed)? (?:with )?code [1-9]|Traceback \(most recent call last\))",
    re.IGNORECASE,
)
UPSTREAM_FAILURE = re.compile(
    r"(?:rate.?limit|\b(?:401|403|429|500|502|503|504)\b|connection (?:error|reset)|"
    r"timed? ?out|upstream error|overloaded)",
    re.IGNORECASE,
)
IMAGE_MARKER = re.compile(r"\[(?:image|screenshot)\b", re.IGNORECASE)


def row_digest(source: str, *parts: str) -> str:
    return hashlib.sha256("|".join([source, *parts]).encode("utf-8")).hexdigest()


def archive_text(record: Mapping[str, Any]) -> str:
    messages = record.get("messages")
    if not isinstance(messages, list):
        return ""
    parts = []
    for message in messages:
        if isinstance(message, Mapping) and isinstance(message.get("text"), str):
            parts.append(message["text"])
    return "\n".join(parts)


def longest_failure_run(text: str, pattern: re.Pattern[str]) -> int:
    longest = run = 0
    for line in text.splitlines():
        if pattern.search(line):
            run += 1
            longest = max(longest, run)
        else:
            run = 0
    return longest


def candidate_for(record: Mapping[str, Any], prompt: str, archive: str) -> Dict[str, Any]:
    """Build the session candidate ``session_labels.classify`` expects."""
    signals = prompt_signals([prompt])
    commands = record.get("commands") if isinstance(record.get("commands"), Mapping) else {}
    try:
        message_count = int(record.get("message_count") or 0)
    except (TypeError, ValueError):
        message_count = 0
    return {
        "max_consecutive_tool_errors": longest_failure_run(archive, TOOL_FAILURE),
        "correction_count": signals["correction_count"],
        "complaint_count": signals["complaint_count"],
        "reask_count": signals["reask_count"],
        "abandoned": message_count < 2,
        "upstream_error_count": len(UPSTREAM_FAILURE.findall(archive)),
        "refusal_count": len(REFUSAL.findall(archive)),
        "model_switch_after_failure": False,
        "tool_call_count": int(commands.get("count") or 0),
        "has_images": bool(IMAGE_MARKER.search(archive)),
        "message_count": message_count,
    }


def iter_records(parts_dir: pathlib.Path) -> Iterator[Mapping[str, Any]]:
    for path in sorted(parts_dir.glob("*.jsonl")):
        try:
            handle = path.open("r", encoding="utf-8", errors="replace")
        except OSError:
            continue
        with handle:
            for line in handle:
                line = line.strip()
                if not line:
                    continue
                try:
                    record = json.loads(line)
                except ValueError:
                    continue
                if isinstance(record, Mapping):
                    yield record


def existing_row_ids(path: pathlib.Path) -> set[str]:
    seen: set[str] = set()
    if not path.is_file():
        return seen
    with path.open("r", encoding="utf-8", errors="replace") as handle:
        for line in handle:
            line = line.strip()
            if not line:
                continue
            try:
                digest = json.loads(line).get("row_id")
            except ValueError:
                continue
            if isinstance(digest, str) and digest:
                seen.add(digest)
    return seen


def pending_rows(parts_dir: pathlib.Path, seen: set[str], limit: int) -> Iterator[Dict[str, Any]]:
    """Yield one pending row per session, without holding the corpus in memory."""
    produced = 0
    for record in iter_records(parts_dir):
        prompt = record.get("prompt_text")
        if not isinstance(prompt, str) or not prompt.strip():
            continue
        archive_source = str(record.get("source") or "")
        session_id = str(record.get("session_id") or "")
        model = str(record.get("model") or "")
        prompt_sha = hashlib.sha256(prompt.encode("utf-8")).hexdigest()
        digest = row_digest(SOURCE, archive_source, session_id, model, prompt_sha)
        if digest in seen:
            continue
        seen.add(digest)
        archive = archive_text(record)
        candidate = candidate_for(record, prompt, archive)
        verdict = classify(candidate)
        produced += 1
        yield {
            "row_id": digest,
            "prompt": prompt,
            "embed_text": prompt[:EMBED_TEXT_CAP],
            "model": model,
            "outcome": verdict["outcome"],
            "difficulty": verdict["difficulty"],
            "extra": {
                "difficulty_basis": verdict["difficulty_basis"],
                "failure_modes": verdict["failure_modes"],
                "archive_source": archive_source,
                "session_id": session_id,
                "has_tools": bool(candidate["tool_call_count"]),
                "tool_call_count": candidate["tool_call_count"],
                "consecutive_tool_errors": candidate["max_consecutive_tool_errors"],
                "turn_index": max(1, candidate["message_count"]),
                "has_images": candidate["has_images"],
                "is_real_work": bool(record.get("is_real_work")),
                "start_time": record.get("start_time"),
                "end_time": record.get("end_time"),
                "prompt_capped": len(prompt) > EMBED_TEXT_CAP,
            },
        }
        if limit and produced >= limit:
            return


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default="/opt/nuri-router")
    parser.add_argument("--parts-dir", default="")
    parser.add_argument("--out", default="")
    parser.add_argument("--embedder-container", default="nuri-router-nuri-embedder-1")
    parser.add_argument("--embedder-url", default="")
    parser.add_argument("--budget-seconds", type=int, default=900)
    parser.add_argument("--max-new", type=int, default=0)
    parser.add_argument("--wait", action="store_true", help="block while another run holds the lock")
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()

    root = pathlib.Path(args.root)
    parts_dir = pathlib.Path(args.parts_dir) if args.parts_dir else root / "training" / "pi-sessions"
    out = pathlib.Path(args.out) if args.out else root / "training" / "pi-rows.jsonl"
    out.parent.mkdir(parents=True, exist_ok=True)

    lock_path = out.with_name(out.name + ".lock")
    lock = lock_path.open("w")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX if args.wait else fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        print(json.dumps({"line": "another pi corpus run holds the lock; cache left as it is", "new": 0}))
        return

    started = time.time()
    seen = existing_row_ids(out)
    if args.dry_run:
        count = sum(1 for _ in pending_rows(parts_dir, seen, args.max_new))
        print(json.dumps({"line": "dry run, %d row(s) ready" % count, "new": 0, "pending": count}))
        return

    embedder = Embedder(args.embedder_container, args.embedder_url)
    written = 0
    stopped = ""
    chunk: List[Dict[str, Any]] = []

    def flush(items: Sequence[Dict[str, Any]], handle) -> None:
        nonlocal written
        if not items:
            return
        vectors = embedder.embed([item["embed_text"] for item in items])
        for item in items:
            row = training_row(
                source=SOURCE,
                prompt=item["prompt"],
                difficulty=item["difficulty"],
                model=item["model"],
                outcome=item["outcome"],
                embedding=vectors[item["embed_text"]],
                row_id=item["row_id"],
                extra=item["extra"],
            )
            handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")
            written += 1
        handle.flush()
        os.fsync(handle.fileno())

    with out.open("a", encoding="utf-8") as handle:
        for item in pending_rows(parts_dir, seen, args.max_new):
            if time.time() - started > args.budget_seconds:
                stopped = " (budget of %ds reached)" % args.budget_seconds
                break
            chunk.append(item)
            if len(chunk) >= EMBED_CHUNK:
                flush(chunk, handle)
                chunk = []
        flush(chunk, handle)

    total = len(existing_row_ids(out))
    print(
        json.dumps(
            {
                "line": "embedded %d new row(s), %d cached%s" % (written, total, stopped),
                "new": written,
                "total": total,
            }
        )
    )


if __name__ == "__main__":
    main()
