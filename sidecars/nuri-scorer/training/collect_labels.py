#!/usr/bin/env python3
"""Turn real work into labelled difficulty rows for the Nuri difficulty model.

Two collectors write append-only JSONL rows into ``<root>/training/labelled``:

``real_work``
    Reads the benchmark and issue-run artefacts this repository already produces
    (a run root holds ``*outcomes*.jsonl`` rows and ``results/**/*.result.json``
    files) and labels every observed ``(prompt, model, outcome)`` triple. The
    difficulty of a prompt comes from the documented ladder table below: a task
    that passed first try on the cheapest model is easy, a task that failed on a
    cheaper model and passed on a stronger one is harder.

``production_judged``
    Samples recent production turns from the router Postgres and asks the
    three-model median judge for a difficulty score. Prompt text is read only
    when the installation's content capture mode is ``full``; otherwise the
    collector skips and says so. No content column is ever selected while
    capture is off.

Both collectors are idempotent (every row carries a ``row_id`` digest and a row
whose digest is already present is never written again) and append-only (an
existing file is only ever extended). Rows carry the 512d embedding and the
Stage 1 fields the trainer needs, so a row written here trains without further
preparation. A collector that cannot embed writes nothing at all.

The script uses the standard library plus PyYAML and runs on the router host.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import json
import math
import os
import pathlib
import re
import statistics
import subprocess
import sys
import tempfile
import threading
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone
from typing import Any, Dict, Iterable, List, Mapping, Optional, Sequence, Tuple

try:
    import yaml
except ImportError:  # pragma: no cover - the host image ships PyYAML
    yaml = None  # type: ignore[assignment]

SOURCE_REAL_WORK = "real_work"
SOURCE_PRODUCTION = "production_judged"

# --- documented difficulty mapping ------------------------------------------
# A model's ladder band comes from its own `difficulty_center` in the live pool
# config: the difficulty at which that model is the right choice. Lower means
# cheaper and faster, higher means stronger.
LADDER_BANDS: Tuple[Tuple[str, float, float], ...] = (
    ("fast", 0.00, 0.25),
    ("mid", 0.25, 0.50),
    ("balanced", 0.50, 0.70),
    ("strong", 0.70, 1.01),
)

# (weakest band that passed, did a cheaper band fail?) -> difficulty.
# Monotonic in both columns: a stronger weakest passer is harder, and a cheaper
# failure is harder than no cheaper failure at the same band.
DIFFICULTY_TABLE: Dict[Tuple[str, bool], float] = {
    ("fast", False): 0.15,
    ("mid", False): 0.30,
    ("mid", True): 0.45,
    ("balanced", False): 0.45,
    ("balanced", True): 0.60,
    ("strong", False): 0.60,
    ("strong", True): 0.75,
    ("none", False): 0.95,
}

# A prompt whose every model is absent from the pool config has no ladder
# evidence; these two values keep the row instead of dropping real work.
UNRANKED_DIFFICULTY: Dict[str, float] = {"pass": 0.50, "fail": 0.80}

# "402-router/auto" is the current provider name; "x402-router/auto" stays for
# historical logs written before the rename.
ROUTER_ALIASES = frozenset({"", "auto", "weave-auto", "weave/auto", "x402-router/auto", "402-router/auto"})
SKIP_DIRS = frozenset({".git", "base.git", "node_modules", "pi-dist", "arm-b", "__pycache__"})

# Production judging.
PRODUCTION_SAMPLE = 200
PRODUCTION_WINDOW_DAYS = 7
PRODUCTION_CADENCE_DAYS = 7
# `embed_input` stores which text was embedded, not the text itself; these are
# the labels the router writes there, and a value that is one of them is not a
# prompt. Anything shorter than MIN_PROMPT_CHARS is treated as a label too.
EMBED_INPUT_LABELS = frozenset({"only_user_message", "concatenated_stream"})
MIN_PROMPT_CHARS = 32
# Three open models, matching the median judge used by bench/nuri/eval_model.py.
JUDGE_MODELS: Tuple[str, ...] = (
    "moonshotai/kimi-k3.1",
    "minimax/minimax-m4",
    "deepseek/deepseek-v4.1-flash",
)
JUDGE_INSTRUCTION = (
    "Rate how difficult this request is for a language model to answer well, "
    "from 0.0 (trivial) to 1.0 (extremely hard). Return only JSON like "
    '{"difficulty": 0.4}.\n\nREQUEST:\n'
)

# A prompt gets a difficulty label only when at least this many judges returned
# a valid score. A failed judge is skipped, never replaced by a default score,
# and below the minimum the prompt stays ungraded so incomplete evidence never
# enters the training set. Mirrors the three-judge default in
# bench/nuri/eval_model.py (PR 380).
DEFAULT_MIN_VALID_JUDGES = 3
MIN_VALID_JUDGES_CHOICES: Tuple[int, ...] = (2, 3)

# Fixed failure categories for judge calls. They are deliberately coarse: the
# daily report and the JSON summary must never carry a provider error body, a
# credential or a raw prompt.
JUDGE_FAILURE_KINDS: Tuple[str, ...] = ("request", "invalid", "substituted", "unverified")

# HTTP statuses that mean a judge provider is unreachable for this run: the
# caller's router cannot reach or pay for the model, so the judge is skipped
# for the rest of the run rather than being called (and timing out) per prompt.
# Excluded: 400/404/429 (bad request, unknown model, throttling) and 500
# (transient server error) are per-response failures, not unavailability.
UNAVAILABLE_HTTP_CODES: Tuple[int, ...] = (401, 402, 403, 502, 503, 504)

EMBEDDING_DIM = 512
EMBED_CHUNK = 100
DEFAULT_EMBEDDER_CONTAINER = "nuri-router-nuri-embedder-1"
DEFAULT_PG_CONTAINER = "nuri-router-postgres-1"
DEFAULT_BASE_URL = "http://127.0.0.1:8080"

EMBED_HELPER = """
import json
import sys

from embedder import EmbeddingGemmaEmbedder

payload = json.load(sys.stdin)
engine = EmbeddingGemmaEmbedder()
vectors = [[float(value) for value in engine.embed(text).embedding.tolist()] for text in payload["texts"]]
print(json.dumps({"embeddings": vectors}))
"""


def utcnow() -> datetime:
    return datetime.now(timezone.utc)


def row_digest(source: str, *parts: str) -> str:
    return hashlib.sha256("|".join([source, *parts]).encode("utf-8")).hexdigest()


# --- pool ladder -------------------------------------------------------------


def load_pool(path: pathlib.Path) -> Dict[str, Mapping[str, Any]]:
    if yaml is None:
        raise SystemExit("fail closed: PyYAML is required to read the pool config")
    payload = yaml.safe_load(path.read_text(encoding="utf-8"))
    models = payload.get("models") if isinstance(payload, Mapping) else None
    if not isinstance(models, Mapping) or not models:
        raise SystemExit("fail closed: pool config has no models mapping")
    return {str(name): entry for name, entry in models.items() if isinstance(entry, Mapping)}


def band_for(difficulty_center: Any) -> Optional[str]:
    if isinstance(difficulty_center, bool) or not isinstance(difficulty_center, (int, float)):
        return None
    value = float(difficulty_center)
    if not math.isfinite(value):
        return None
    for name, low, high in LADDER_BANDS:
        if low <= value < high:
            return name
    return None


def normalize_model(raw: str, pool: Mapping[str, Mapping[str, Any]]) -> Tuple[str, Optional[str]]:
    """Map an artefact model name onto a pool key and its ladder band."""
    name = str(raw or "").strip()
    if is_router_alias(name):
        return "", None
    lowered = {key.lower(): key for key in pool}
    key = lowered.get(name.lower())
    if key is None:
        tail = name.rsplit("/", 1)[-1].lower()
        matches = sorted(pool_key for pool_key in pool if pool_key.rsplit("/", 1)[-1].lower() == tail)
        key = matches[0] if len(matches) == 1 else None
    if key is None:
        return name, None
    return key, band_for(pool[key].get("difficulty_center"))


def prompt_difficulty(evidence: Sequence[Tuple[str, str, Optional[str]]]) -> Tuple[float, str]:
    """Difficulty for one prompt from its (model, outcome, band) evidence."""
    ranked = [(band, outcome) for _model, outcome, band in evidence if band]
    if not ranked:
        outcomes = {outcome for _model, outcome, _band in evidence}
        if outcomes == {"pass"}:
            return UNRANKED_DIFFICULTY["pass"], "unranked:pass"
        if outcomes == {"fail"}:
            return UNRANKED_DIFFICULTY["fail"], "unranked:fail"
        return UNRANKED_DIFFICULTY["fail"], "unranked:mixed"
    order = {name: index for index, (name, _low, _high) in enumerate(LADDER_BANDS)}
    passed = sorted((band for band, outcome in ranked if outcome == "pass"), key=order.get)
    failed = {band for band, outcome in ranked if outcome == "fail"}
    if not passed:
        return DIFFICULTY_TABLE[("none", False)], "no model passed"
    weakest = passed[0]
    cheaper_failure = any(order[band] < order[weakest] for band in failed)
    basis = "weakest pass %s%s" % (weakest, "; cheaper failure" if cheaper_failure else "")
    return DIFFICULTY_TABLE[(weakest, cheaper_failure)], basis


# --- artefacts ---------------------------------------------------------------


def walk_files(root: pathlib.Path) -> Iterable[pathlib.Path]:
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(name for name in dirnames if name not in SKIP_DIRS)
        for filename in sorted(filenames):
            yield pathlib.Path(dirpath) / filename


def run_root_for(path: pathlib.Path) -> pathlib.Path:
    for parent in path.parents:
        if parent.name == "results":
            return parent.parent
    return path.parent.parent


def read_prompt(row: Mapping[str, Any], path: pathlib.Path, root: pathlib.Path) -> str:
    prompt = row.get("prompt")
    if isinstance(prompt, str) and prompt.strip():
        return prompt
    sibling = path.with_name(path.name.replace(".result.json", "") + ".prompt.txt")
    for candidate in (sibling, root / "prompts" / ("t%s.txt" % row.get("task")), root / "prompts" / ("%s.txt" % row.get("task"))):
        try:
            if candidate.is_file():
                text = candidate.read_text(encoding="utf-8")
            else:
                continue
        except OSError:
            continue
        if text.strip():
            return text
    return ""


def outcome_of(row: Mapping[str, Any]) -> str:
    verdict = row.get("go_test")
    if isinstance(verdict, str):
        lowered = verdict.strip().lower()
        if lowered in {"pass", "passed"}:
            return "pass"
        if lowered in {"fail", "failed"}:
            return "fail"
    outcome = row.get("outcome")
    if isinstance(outcome, str) and outcome.strip().lower() in {"pass", "fail"}:
        return outcome.strip().lower()
    code = row.get("test_exit_code")
    if isinstance(code, int) and not isinstance(code, bool):
        return "pass" if code == 0 else "fail"
    return ""


def models_of(row: Mapping[str, Any]) -> List[str]:
    raw = row.get("routed_models")
    if isinstance(raw, str):
        raw = [raw]
    if not isinstance(raw, list):
        single = row.get("model")
        raw = [single] if isinstance(single, str) else []
    names: List[str] = []
    for item in raw:
        if isinstance(item, str) and item.strip() and not is_router_alias(item):
            if item.strip() not in names:
                names.append(item.strip())
    return names


def read_artefacts(roots: Sequence[pathlib.Path]) -> Tuple[List[Dict[str, Any]], Dict[str, int]]:
    """Return (prompt, model, outcome) observations plus skip counters."""
    observations: List[Dict[str, Any]] = []
    skipped = {"unreadable": 0, "no_prompt": 0, "no_outcome": 0, "no_model": 0}
    for root in roots:
        if not root.is_dir():
            continue
        for path in walk_files(root):
            name = path.name
            if not (name.endswith(".result.json") or (name.endswith(".jsonl") and "outcomes" in name)):
                continue
            try:
                if name.endswith(".jsonl"):
                    rows = [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
                else:
                    rows = [json.loads(path.read_text(encoding="utf-8"))]
            except (OSError, ValueError):
                skipped["unreadable"] += 1
                continue
            for row in rows:
                if not isinstance(row, Mapping):
                    skipped["unreadable"] += 1
                    continue
                outcome = outcome_of(row)
                if not outcome:
                    skipped["no_outcome"] += 1
                    continue
                models = models_of(row)
                if not models:
                    skipped["no_model"] += 1
                    continue
                prompt = read_prompt(row, path, run_root_for(path))
                if not prompt:
                    skipped["no_prompt"] += 1
                    continue
                for model in models:
                    observations.append(
                        {"prompt": prompt, "model": model, "outcome": outcome, "artefact": str(path)}
                    )
    return observations, skipped


# --- embeddings --------------------------------------------------------------


class Embedder:
    """Embed text with the same model the scorer uses, without touching it."""

    def __init__(self, container: str, url: str, timeout: int = 3600) -> None:
        self.container = container
        self.url = url
        self.timeout = timeout
        self._cache: Dict[str, List[float]] = {}

    def _spec(self) -> Dict[str, Any]:
        result = subprocess.run(
            ["docker", "inspect", self.container], capture_output=True, text=True, timeout=120
        )
        if result.returncode != 0:
            raise RuntimeError("cannot inspect embedder container %s" % self.container)
        payload = json.loads(result.stdout)[0]
        mounts = [mount for mount in payload.get("Mounts") or [] if mount.get("Destination") == "/models"]
        if not mounts:
            raise RuntimeError("embedder container has no /models mount")
        mount = mounts[0]
        source = mount.get("Name") or mount.get("Source")
        env = {}
        for item in payload.get("Config", {}).get("Env") or []:
            key, _, value = item.partition("=")
            if key in {"NURI_EMBEDDER_MODE", "NURI_EMBED_DIM", "NURI_EMBEDDER_THREADS", "NURI_EMBED_ONNX_SHA256"}:
                env[key] = value
        return {"image": payload.get("Config", {}).get("Image"), "source": source, "env": env}

    def _embed_container(self, texts: Sequence[str]) -> List[List[float]]:
        spec = self._spec()
        command = [
            "docker", "run", "--rm", "-i", "--network", "none",
            "--memory", "2g", "--memory-swap", "2g", "--cpus", "2",
            "-v", "%s:/models:ro" % spec["source"],
        ]
        for key, value in sorted(spec["env"].items()):
            command += ["-e", "%s=%s" % (key, value)]
        command += ["--entrypoint", "python", spec["image"], "-c", EMBED_HELPER]
        result = subprocess.run(
            command,
            input=json.dumps({"texts": list(texts)}),
            capture_output=True,
            text=True,
            timeout=self.timeout,
        )
        if result.returncode != 0:
            raise RuntimeError("embedder container failed: %s" % result.stderr.strip()[-300:])
        payload = json.loads(result.stdout.strip().splitlines()[-1])
        vectors = payload.get("embeddings")
        if not isinstance(vectors, list) or len(vectors) != len(texts):
            raise RuntimeError("embedder returned %s vectors for %d texts" % (len(vectors or []), len(texts)))
        return vectors

    def _embed_url(self, texts: Sequence[str]) -> List[List[float]]:
        vectors = []
        for text in texts:
            request = urllib.request.Request(
                self.url,
                data=json.dumps({"text": text}).encode("utf-8"),
                headers={"content-type": "application/json"},
            )
            with urllib.request.urlopen(request, timeout=120) as response:
                payload = json.loads(response.read().decode("utf-8"))
            vectors.append(payload["embedding"])
        return vectors

    def embed(self, texts: Sequence[str]) -> Dict[str, List[float]]:
        wanted = [text for text in dict.fromkeys(texts) if text not in self._cache]
        for start in range(0, len(wanted), EMBED_CHUNK):
            chunk = wanted[start : start + EMBED_CHUNK]
            vectors = self._embed_url(chunk) if self.url else self._embed_container(chunk)
            for text, vector in zip(chunk, vectors):
                if not isinstance(vector, list) or len(vector) != EMBEDDING_DIM:
                    raise RuntimeError("embedder returned a non-512d vector")
                values = [float(value) for value in vector]
                if not all(math.isfinite(value) for value in values):
                    raise RuntimeError("embedder returned a non-finite vector")
                self._cache[text] = values
        return {text: self._cache[text] for text in texts}


# --- labelled rows -----------------------------------------------------------


def training_row(
    *,
    source: str,
    prompt: str,
    difficulty: float,
    model: str,
    outcome: str,
    embedding: Sequence[float],
    row_id: str,
    extra: Optional[Mapping[str, Any]] = None,
) -> Dict[str, Any]:
    row: Dict[str, Any] = {
        "row_id": row_id,
        "prompt": prompt,
        "prompt_text": prompt,
        "latest_user_text": prompt,
        "difficulty": round(float(difficulty), 4),
        "source": source,
        "model": model,
        "outcome": outcome,
        "estimated_input_tokens": max(1, (len(prompt) + 3) // 4),
        "has_tools": False,
        "consecutive_tool_errors": 0,
        "turn_index": 1,
        "has_images": False,
        "conversation_messages": [{"role": "user", "text": prompt}],
        "embedding": list(embedding),
        "labelled_at": utcnow().isoformat(),
    }
    if extra:
        row.update(dict(extra))
    return row


def existing_row_ids(labelled: pathlib.Path) -> Dict[str, int]:
    """Every row digest already on disk, with a count per source."""
    seen: Dict[str, int] = {}
    for path in sorted(labelled.glob("*.jsonl")):
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except OSError:
            continue
        for line in lines:
            if not line.strip():
                continue
            try:
                row = json.loads(line)
            except ValueError:
                continue
            if not isinstance(row, Mapping):
                continue
            digest = row.get("row_id")
            if not isinstance(digest, str) or not digest:
                digest = row_digest(
                    str(row.get("source") or ""),
                    str(row.get("prompt") or ""),
                    str(row.get("model") or ""),
                    str(row.get("outcome") or ""),
                )
            seen[digest] = seen.get(digest, 0) + 1
    return seen


def append_rows(path: pathlib.Path, rows: Sequence[Mapping[str, Any]]) -> int:
    """Append rows to a labelled file; an existing file is never rewritten."""
    if not rows:
        return 0
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a", encoding="utf-8") as handle:
        for row in rows:
            handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")
        handle.flush()
        os.fsync(handle.fileno())
    return len(rows)


def write_state(state_path: pathlib.Path, state: Mapping[str, Any]) -> None:
    """Replace the checkpoint in one step so a failure never leaves it half-written.

    The new bytes go to a temporary file in the same directory, are flushed to
    disk and then moved over the checkpoint with ``os.replace``. If anything
    fails before the move, the previous checkpoint is untouched and the
    temporary file is removed.
    """
    state_path.parent.mkdir(parents=True, exist_ok=True)
    payload = json.dumps(state, indent=2, sort_keys=True) + "\n"
    fd, temp_name = tempfile.mkstemp(dir=state_path.parent, prefix=state_path.name + ".", suffix=".tmp")
    temp_path = pathlib.Path(temp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temp_path, state_path)
    except BaseException:
        try:
            temp_path.unlink()
        except OSError:
            pass
        raise


def source_totals(labelled: pathlib.Path) -> Dict[str, int]:
    totals: Dict[str, int] = {}
    for path in sorted(labelled.glob("*.jsonl")):
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except OSError:
            continue
        for line in lines:
            if not line.strip():
                continue
            try:
                row = json.loads(line)
            except ValueError:
                continue
            if isinstance(row, Mapping):
                source = str(row.get("source") or "unknown")
                totals[source] = totals.get(source, 0) + 1
    return totals


# --- collector A: real work --------------------------------------------------


def collect_real_work(
    args: argparse.Namespace,
    pool: Mapping[str, Mapping[str, Any]],
    embedder: Embedder,
    seen: Dict[str, int],
    labelled: pathlib.Path,
) -> Dict[str, Any]:
    roots = [pathlib.Path(item) for item in args.run]
    if not roots:
        runs = pathlib.Path(args.root) / "runs"
        roots = sorted(entry for entry in runs.iterdir() if entry.is_dir()) if runs.is_dir() else []
        legacy = pathlib.Path("/tmp/swarm14")
        if legacy.is_dir():
            roots.append(legacy)
    observations, skipped = read_artefacts(roots)
    if not observations:
        return {"source": SOURCE_REAL_WORK, "new": 0, "note": "no run artefacts found", "skipped": skipped}

    evidence: Dict[str, List[Tuple[str, str, Optional[str]]]] = {}
    for item in observations:
        key, band = normalize_model(item["model"], pool)
        if not key:
            continue
        evidence.setdefault(item["prompt"], []).append((key, item["outcome"], band))

    pending: List[Dict[str, Any]] = []
    for prompt, items in evidence.items():
        difficulty, basis = prompt_difficulty(items)
        for model, outcome, _band in items:
            digest = row_digest(SOURCE_REAL_WORK, prompt, model, outcome)
            if digest in seen:
                continue
            seen[digest] = 1
            pending.append(
                {
                    "prompt": prompt,
                    "difficulty": difficulty,
                    "model": model,
                    "outcome": outcome,
                    "row_id": digest,
                    "extra": {"difficulty_basis": basis},
                }
            )
    if not pending:
        return {"source": SOURCE_REAL_WORK, "new": 0, "note": "every observation already labelled", "skipped": skipped}

    if args.dry_run:
        return {
            "source": SOURCE_REAL_WORK,
            "new": 0,
            "note": "dry run, %d rows ready" % len(pending),
            "skipped": skipped,
        }
    vectors = embedder.embed([item["prompt"] for item in pending])
    rows = [
        training_row(
            source=SOURCE_REAL_WORK,
            prompt=item["prompt"],
            difficulty=item["difficulty"],
            model=item["model"],
            outcome=item["outcome"],
            embedding=vectors[item["prompt"]],
            row_id=item["row_id"],
            extra=item["extra"],
        )
        for item in pending
    ]
    written = append_rows(labelled / ("%s-%s.jsonl" % (SOURCE_REAL_WORK, utcnow().strftime("%F"))), rows)
    return {
        "source": SOURCE_REAL_WORK,
        "new": written,
        "note": "%d prompts from %d run root(s)" % (len(evidence), len([root for root in roots if root.is_dir()])),
        "skipped": skipped,
    }


# --- collector B: judged production turns ------------------------------------


def psql(container: str, sql: str, timeout: int = 300) -> str:
    result = subprocess.run(
        ["docker", "exec", container, "psql", "-q", "-U", "router", "-d", "router", "-tAc", sql],
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if result.returncode != 0:
        raise RuntimeError("psql failed: %s" % result.stderr.strip()[-200:])
    return result.stdout.strip()


def capture_is_full(container: str) -> bool:
    rows = psql(
        container,
        "BEGIN READ ONLY; SELECT coalesce(string_agg(DISTINCT coalesce(content_capture_mode, ''), ','), '') "
        "FROM router.model_router_installations; COMMIT;",
    )
    modes = {mode.strip().lower() for mode in rows.split(",") if mode.strip()}
    return "full" in modes


def sample_turns(container: str, limit: int, days: int) -> List[Dict[str, Any]]:
    """Read recent turns. Only called once content capture is known to be full."""
    sql = (
        "BEGIN READ ONLY; SELECT coalesce(json_agg(turns), '[]'::json)::text FROM ("
        "SELECT request_id, embed_input AS prompt, decision_model, timestamp "
        "FROM router.model_router_request_telemetry "
        "WHERE span_type = 'router.upstream' AND timestamp >= now() - interval '%d days' "
        "AND embed_input IS NOT NULL ORDER BY timestamp DESC LIMIT %d) turns; COMMIT;" % (days, limit)
    )
    payload = psql(container, sql)
    rows = json.loads(payload or "[]")
    return [row for row in rows if isinstance(row, Mapping)]


def usable_prompt(value: Any) -> str:
    if not isinstance(value, str):
        return ""
    text = value.strip()
    if text.lower() in EMBED_INPUT_LABELS or len(text) < MIN_PROMPT_CHARS:
        return ""
    return text


class JudgeSubstitutedError(ValueError):
    """The router served another model than the judge that was requested."""


class JudgeUnverifiedError(ValueError):
    """The judge response did not report which model actually served it."""


def valid_judge_score(value: Any) -> float:
    """A finite score in [0, 1]; anything else is a failed judge, not a label."""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ValueError("judge score is not numeric")
    try:
        score = float(value)
    except (TypeError, ValueError, OverflowError):
        raise ValueError("judge score is not numeric") from None
    if not math.isfinite(score) or not 0 <= score <= 1:
        raise ValueError("judge score is outside [0, 1]")
    return score


def judge_failure_kind(exc: BaseException) -> str:
    """Fixed failure category for reports; never the exception's text.

    The kind is always one of ``JUDGE_FAILURE_KINDS``: an unexpected exception
    is the coarse ``request`` kind, so no provider error body, credential or
    prompt can reach the daily report or the JSON summary.
    """
    if isinstance(exc, JudgeSubstitutedError):
        kind = "substituted"
    elif isinstance(exc, JudgeUnverifiedError):
        kind = "unverified"
    elif isinstance(exc, ValueError):
        kind = "invalid"
    else:
        kind = "request"
    assert kind in JUDGE_FAILURE_KINDS
    return kind


def judge_unavailable(exc: BaseException) -> bool:
    """True when a judge failure means its provider/model is unavailable now.

    These are the errors issue #87 asks the label collector to skip: a missing
    or refused credential (401/402/403), a provider/gateway that is down
    (502/503/504), or a network failure. A skipped judge is never replaced by a
    default score; the quorum below still decides whether a prompt is graded.
    """
    if isinstance(exc, urllib.error.HTTPError):
        return exc.code in UNAVAILABLE_HTTP_CODES
    if isinstance(exc, urllib.error.URLError):
        return True
    return isinstance(exc, (ConnectionError, TimeoutError))


def judge_score(content: str) -> float:
    """Parse a complete JSON object; a truncated answer is never read as a prefix.

    The judge is asked for ``{"difficulty": 0.4}``. Only a whole JSON object
    with a numeric ``difficulty`` counts. A cut-off answer such as
    ``{"difficulty": 0.`` must fail rather than be read as ``0.0``: a judge
    that stopped mid-number is a failed judge, not a label. A markdown code
    fence around the object is accepted when the fence is complete.
    """
    text = (content or "").strip()
    fence = re.fullmatch(r"```(?:json)?\s*\n(.*?)\n?```", text, flags=re.DOTALL)
    if fence:
        text = fence.group(1).strip()
    try:
        payload = json.loads(text)
    except ValueError:
        raise ValueError("judge returned no JSON object") from None
    if not isinstance(payload, Mapping):
        raise ValueError("judge returned no JSON object")
    if "difficulty" not in payload:
        raise ValueError("judge returned no difficulty score")
    return valid_judge_score(payload["difficulty"])


def is_router_alias(model: str) -> bool:
    """True for a routing alias, which never names the model that served a call."""
    return str(model or "").strip().lower() in ROUTER_ALIASES


def validate_judge_models(models: Sequence[str]) -> List[str]:
    """Return the judge panel stripped of blanks, or fail closed.

    Every judge must be a distinct concrete model: a repeated name would count
    the same judge twice toward the median, and a routing alias lets the router
    pick the model, so neither the panel nor ``x-router-model`` can verify
    which model judged. Comparison is case-insensitive and ignores surrounding
    whitespace.
    """
    panel: List[str] = []
    seen = set()
    for raw in models:
        model = str(raw or "").strip()
        if not model:
            continue
        if is_router_alias(model):
            raise ValueError("a routing alias cannot be a judge model: %r" % model)
        key = model.lower()
        if key in seen:
            raise ValueError("judge model %r is listed twice" % model)
        seen.add(key)
        panel.append(model)
    return panel


def judge_prompt(base_url: str, token: str, model: str, prompt: str, timeout: int) -> float:
    if is_router_alias(model):
        raise JudgeSubstitutedError("a routing alias cannot be a judge model")
    body = {
        "model": model,
        "max_tokens": 64,
        "messages": [{"role": "user", "content": JUDGE_INSTRUCTION + prompt}],
    }
    request = urllib.request.Request(
        base_url.rstrip("/") + "/v1/chat/completions",
        data=json.dumps(body).encode("utf-8"),
        headers={"content-type": "application/json", "authorization": "Bearer " + token},
    )
    with urllib.request.urlopen(request, timeout=timeout) as response:
        served = str(response.headers.get("x-router-model") or "").strip()
        payload = json.loads(response.read().decode("utf-8"))
    if not served or is_router_alias(served):
        raise JudgeUnverifiedError("judge response did not report a served model")
    if served != model:
        raise JudgeSubstitutedError("judge %s was served by %s" % (model, served))
    choices = payload.get("choices") if isinstance(payload, Mapping) else None
    if not isinstance(choices, list) or not choices or not all(isinstance(choice, dict) for choice in choices):
        raise ValueError("judge response has no choices")
    if choices[0].get("finish_reason") != "stop":
        raise ValueError("judge response did not finish with stop")
    message = choices[0].get("message") or {}
    content = message.get("content") if isinstance(message, Mapping) else None
    return judge_score(content if isinstance(content, str) else "")


def collect_production(
    args: argparse.Namespace,
    embedder: Embedder,
    seen: Dict[str, int],
    labelled: pathlib.Path,
    state_path: pathlib.Path,
) -> Dict[str, Any]:
    state: Dict[str, Any] = {}
    try:
        state = json.loads(state_path.read_text(encoding="utf-8"))
        if not isinstance(state, dict):
            state = {}
    except (OSError, ValueError):
        state = {}
    last_run = state.get("production_judged_last_run")
    if not args.force_production and isinstance(last_run, str):
        try:
            previous = datetime.fromisoformat(last_run)
            if utcnow() - previous < timedelta(days=PRODUCTION_CADENCE_DAYS):
                return {
                    "source": SOURCE_PRODUCTION,
                    "new": 0,
                    "note": "weekly cadence, last run %s" % last_run[:10],
                }
        except ValueError:
            pass

    if not capture_is_full(args.pg_container):
        return {
            "source": SOURCE_PRODUCTION,
            "new": 0,
            "note": "skipped: content capture is off, no prompt text in the router database",
        }

    turns = sample_turns(args.pg_container, args.sample, PRODUCTION_WINDOW_DAYS)
    prompts = []
    for turn in turns:
        prompt = usable_prompt(turn.get("prompt"))
        if not prompt:
            continue
        request_id = str(turn.get("request_id") or "")
        digest = row_digest(SOURCE_PRODUCTION, request_id, prompt)
        if digest in seen or not request_id:
            continue
        seen[digest] = 1
        prompts.append({"prompt": prompt, "model": str(turn.get("decision_model") or ""), "row_id": digest})
    if not prompts:
        return {
            "source": SOURCE_PRODUCTION,
            "new": 0,
            "note": "skipped: no captured prompt text in the last %d days" % PRODUCTION_WINDOW_DAYS,
        }

    token = os.environ.get("NURI_OPERATOR_TOKEN", "")
    if not token:
        raise SystemExit("fail closed: NURI_OPERATOR_TOKEN is required to call the judge")

    min_valid = int(getattr(args, "min_valid_judges", DEFAULT_MIN_VALID_JUDGES))
    # Fail closed here too, not only at the CLI: a programmatic caller must not
    # be able to count the same judge twice or let an alias judge a prompt.
    try:
        panel = validate_judge_models(getattr(args, "judge_models", None) or [])
    except ValueError as exc:
        raise SystemExit("fail closed: %s" % exc) from None
    if min_valid > len(panel):
        raise SystemExit("fail closed: --min-valid-judges cannot exceed the number of judge models")

    # A judge whose provider/model is unavailable (401/402/403/502/503/504 or a
    # network failure) is skipped for the rest of the run instead of being called
    # (and timing out) once per prompt. The skip is per run only: the held
    # checkpoint guarantees the next scheduled run re-probes it.
    unavailable_lock = threading.Lock()
    unavailable: Dict[str, str] = {}

    def judge(item: Mapping[str, Any]) -> Dict[str, Any]:
        """Score one prompt with every judge independently; one failure never
        discards the scores the other judges already returned."""
        scores: List[float] = []
        models: List[str] = []
        failures: List[Dict[str, str]] = []
        for model in panel:
            with unavailable_lock:
                skipped_kind = unavailable.get(model)
            if skipped_kind is not None:
                failures.append({"model": model, "kind": skipped_kind})
                continue
            try:
                score = valid_judge_score(
                    judge_prompt(args.base_url, token, model, item["prompt"], args.judge_timeout)
                )
            except Exception as exc:  # noqa: BLE001 - a judge must never take the batch down
                kind = judge_failure_kind(exc)
                failures.append({"model": model, "kind": kind})
                if judge_unavailable(exc):
                    with unavailable_lock:
                        unavailable.setdefault(model, kind)
                continue
            scores.append(score)
            models.append(model)
        # ``judge_prompt`` only returns for a served model equal to the one
        # requested and ``panel`` holds distinct judges, so the number of scores
        # is the number of distinct judges that answered.
        graded = len(set(models)) >= min_valid
        return {
            "graded": graded,
            "scores": scores if graded else [],
            "models": models if graded else [],
            "failures": failures,
            "difficulty": float(statistics.median(scores)) if graded else None,
        }

    with concurrent.futures.ThreadPoolExecutor(max_workers=args.judge_concurrency) as pool:
        judged = list(pool.map(judge, prompts))

    ready = [(item, verdict) for item, verdict in zip(prompts, judged) if verdict["graded"]]
    failure_kinds: Dict[str, int] = {}
    failed_judges: Dict[str, int] = {}
    for verdict in judged:
        for failure in verdict["failures"]:
            failure_kinds[failure["kind"]] = failure_kinds.get(failure["kind"], 0) + 1
            failed_judges[failure["model"]] = failed_judges.get(failure["model"], 0) + 1
    missing_grades = len(prompts) - len(ready)
    unavailable_models = sorted(unavailable)
    detail = "%d/%d turns judged, missing grades: %d, substitutions: %d, judge failures: %s" % (
        len(ready),
        len(prompts),
        missing_grades,
        failure_kinds.get("substituted", 0),
        ", ".join("%s=%d" % (kind, failure_kinds[kind]) for kind in sorted(failure_kinds)) or "none",
    )
    if unavailable_models:
        detail += "; unavailable judges skipped: %s" % ", ".join(unavailable_models)
    if missing_grades:
        detail += "; checkpoint held for retry"
    result: Dict[str, Any] = {
        "source": SOURCE_PRODUCTION,
        "sampled": len(prompts),
        "graded": len(ready),
        "missing_grades": missing_grades,
        "judge_failures": failure_kinds,
        "failed_judges": failed_judges,
        "substitutions": failure_kinds.get("substituted", 0),
        "unavailable_judges": unavailable_models,
        # No retries happen inside a run; a batch that cannot be fully labelled
        # holds the checkpoint so the next scheduled run retries the missing prompts.
        "retry_pending": bool(missing_grades),
    }
    if not ready:
        # Nothing is labelled, so nothing is embedded and the weekly checkpoint
        # stays where it is: the next run retries the same sampled turns.
        result.update({"new": 0, "note": "skipped: " + detail})
        return result
    # Ungraded prompts are never embedded: they carry no difficulty label.
    vectors = embedder.embed([item["prompt"] for item, _verdict in ready])
    rows = []
    for item, verdict in ready:
        rows.append(
            training_row(
                source=SOURCE_PRODUCTION,
                prompt=item["prompt"],
                difficulty=verdict["difficulty"],
                model=item["model"],
                outcome="judged",
                embedding=vectors[item["prompt"]],
                row_id=item["row_id"],
                extra={
                    "judge_models": verdict["models"],
                    "judge_scores": verdict["scores"],
                    "judge_failures": verdict["failures"],
                },
            )
        )
    if args.dry_run:
        result.update({"new": 0, "note": "dry run, %d rows ready; %s" % (len(rows), detail)})
        return result
    written = append_rows(labelled / ("%s-%s.jsonl" % (SOURCE_PRODUCTION, utcnow().strftime("%F"))), rows)
    if not missing_grades:
        state["production_judged_last_run"] = utcnow().isoformat()
        write_state(state_path, state)
    result.update({"new": written, "note": detail})
    return result


# --- report ------------------------------------------------------------------


def write_report(path: pathlib.Path, results: Sequence[Mapping[str, Any]], totals: Mapping[str, int]) -> None:
    """Append one run to the daily report, keeping every run's counts."""
    path.parent.mkdir(parents=True, exist_ok=True)
    lines = []
    if not path.exists():
        lines += [
            "# Nuri labels %s" % utcnow().strftime("%F"),
            "",
            "| run | source | new rows | rows on disk | note |",
            "| --- | --- | --- | --- | --- |",
        ]
    for result in results:
        source = str(result.get("source"))
        lines.append(
            "| %s | %s | %d | %d | %s |"
            % (
                utcnow().strftime("%H:%M"),
                source,
                int(result.get("new") or 0),
                int(totals.get(source, 0)),
                str(result.get("note") or ""),
            )
        )
    with path.open("a", encoding="utf-8") as handle:
        handle.write("\n".join(lines) + "\n")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=os.environ.get("NURI_ROOT", "/opt/nuri-router"))
    parser.add_argument("--run", action="append", default=[], help="run root to scan (repeatable)")
    parser.add_argument("--sources", default="%s,%s" % (SOURCE_REAL_WORK, SOURCE_PRODUCTION))
    parser.add_argument("--sample", type=int, default=PRODUCTION_SAMPLE)
    parser.add_argument("--judge-models", default=",".join(JUDGE_MODELS))
    parser.add_argument("--judge-timeout", type=int, default=120)
    parser.add_argument(
        "--min-valid-judges",
        type=int,
        choices=MIN_VALID_JUDGES_CHOICES,
        default=DEFAULT_MIN_VALID_JUDGES,
        help="valid judge scores required before a prompt gets a difficulty label (default: %d)"
        % DEFAULT_MIN_VALID_JUDGES,
    )
    parser.add_argument("--judge-concurrency", type=int, default=4)
    parser.add_argument("--base-url", default=os.environ.get("NURI_BASE_URL", DEFAULT_BASE_URL))
    parser.add_argument("--pg-container", default=os.environ.get("NURI_PG_CONTAINER", DEFAULT_PG_CONTAINER))
    parser.add_argument("--embedder-container", default=os.environ.get("NURI_EMBEDDER_CONTAINER", DEFAULT_EMBEDDER_CONTAINER))
    parser.add_argument("--embedder-url", default="", help="direct embedder endpoint; empty uses a one-shot container")
    parser.add_argument("--force-production", action="store_true", help="ignore the weekly cadence")
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()

    root = pathlib.Path(args.root)
    labelled = root / "training" / "labelled"
    labelled.mkdir(parents=True, exist_ok=True)
    try:
        args.judge_models = validate_judge_models(args.judge_models.split(","))
    except ValueError as exc:
        parser.error(str(exc))
    if len(args.judge_models) != 3:
        parser.error("exactly three --judge-models are required for a median")
    if args.min_valid_judges > len(args.judge_models):
        parser.error("--min-valid-judges cannot exceed the number of judge models")

    seen = existing_row_ids(labelled)
    embedder = Embedder(args.embedder_container, args.embedder_url)
    results: List[Dict[str, Any]] = []
    wanted = [item.strip() for item in args.sources.split(",") if item.strip()]
    if SOURCE_REAL_WORK in wanted:
        results.append(collect_real_work(args, load_pool(root / "config" / "nuri-models.yaml"), embedder, seen, labelled))
    if SOURCE_PRODUCTION in wanted:
        results.append(collect_production(args, embedder, seen, labelled, root / "state" / "labels.json"))

    totals = source_totals(labelled)
    if not args.dry_run:
        write_report(root / "reports" / ("labels-%s.md" % utcnow().strftime("%F")), results, totals)
    summary = {
        "line": "; ".join("%s +%d (%s)" % (item["source"], int(item.get("new") or 0), item.get("note")) for item in results),
        "results": results,
        "totals": totals,
    }
    print(json.dumps(summary, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
