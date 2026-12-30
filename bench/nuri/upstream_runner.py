#!/usr/bin/env python3
"""Bounded, resumable upstream-only comparison runner for #432 and #387.

Separate from the offline Pi planner. Sends the checked-in synthetic repository
tasks to the official hosted router at https://router.weaveos.com/v1 with the
pinned ``weave-auto`` routing model and grades replies offline with the shared
data-only oracles in ``repo_tasks.py``.

No network call happens without the explicit ``run`` subcommand, run-specific
request/USD allowances, a credits-only attestation and a local key file.
Redirects are refused, every attempt is reserved in an atomic ledger before
dispatch, and the run key, any response header or envelope token that
contains it, and raw replies are never written to the ledger, report or stdout.
The USD allowance gates dispatch on per-request ceiling estimates, so a single
reconciled attempt can overshoot it; see UPSTREAM_RUNNER.md for that bound, the
funding-guard evidence and blockers.
"""

from __future__ import annotations

import argparse
import contextlib
import fcntl
import hashlib
import json
import math
import os
import re
import stat
import sys
import tempfile
import time
import urllib.error
import urllib.request
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from decimal import Decimal, InvalidOperation
from pathlib import Path
from typing import Any

NURI_ROOT = Path(__file__).resolve().parent
REPO_ROOT = NURI_ROOT.parents[1]
if str(NURI_ROOT) not in sys.path:
    sys.path.insert(0, str(NURI_ROOT))

import repo_tasks  # noqa: E402  local module, shared data-only oracles

BASE_URL = "https://router.weaveos.com/v1"
CHAT_URL = BASE_URL + "/chat/completions"
SUBSCRIPTION_POOL_URL = BASE_URL + "/subscriptions/pool"
PINNED_MODEL = "weave-auto"
DEFAULT_TASKS = NURI_ROOT / "repo_tasks" / "tasks.json"
DEFAULT_SEED = 432
MAX_TRIALS_PER_TASK = 5
MAX_PLANNED_REQUESTS = 30
MAX_OUTPUT_TOKENS = 1024
DEFAULT_TIMEOUT_SECONDS = 60.0
DEFAULT_DEADLINE_SECONDS = 600.0
MAX_TIMEOUT_SECONDS = 120.0
MAX_DEADLINE_SECONDS = 3600.0
MAX_RESPONSE_BYTES = 1 << 20
MAX_ERROR_BYTES = 1 << 14
MAX_KEY_BYTES = 512
MAX_CONTENT_CHARS = 256 * 1024
MAX_LEDGER_BYTES = 8 << 20
MAX_COST_USD = Decimal("1000000")
MAX_MONEY_DIGITS = 20
MAX_MONEY_DECIMALS = 10
MAX_RETRY_AFTER_SECONDS = 86400

PLAN_SCHEMA = "nuri_upstream_plan_v1"
LEDGER_SCHEMA = "nuri_upstream_ledger_v1"
REPORT_SCHEMA = "nuri_upstream_report_v1"

ENTRY_STATES = frozenset({"planned", "in_flight", "completed", "failed", "interrupted"})
COST_STATUSES = frozenset({"not_attempted", "reconciled", "unknown"})
FAILURE_CLASSES = frozenset(
    {
        "auth",
        "payment",
        "quota",
        "redirect",
        "timeout",
        "network",
        "http_error",
        "upstream_error",
        "malformed_response",
        "response_too_large",
        "budget_exhausted",
        "cost_ceiling_exceeded",
    }
)
ORACLE_TYPES = frozenset({"exact_answer", "clarify_then_edit", "tool_recovery", "no_change"})
SAFE_TOKEN_RE = re.compile(r"^[A-Za-z0-9._:/@+-]{1,200}$")
FINISH_REASON_RE = re.compile(r"^[a-z_]{1,32}$")

FUNDING_POLICY = "existing Weave credits only; no top-ups and no alternate funding"
FUNDING_VERIFIABLE = (
    "GET /v1/subscriptions/pool returns an empty array for the run key, so no linked "
    "subscription candidate can fund included quota before Weave credits.",
)
FUNDING_BLOCKERS = (
    "No routing-key /v1 endpoint exposes the prepaid balance, key spend cap, "
    "weave_credit_inference_enabled, byok_enabled, provider keys or a billing override; "
    "/admin/v1 requires admin authentication.",
    "The router chooses the funding source per attempt server-side; no client header pins "
    "Weave credits (internal/proxy/routing_prelude.go, internal/credentials/funding_authorizer.go).",
    "The routing-notice funding label arrives after spend and is not delivered for "
    "non-streaming /v1/chat/completions (internal/translate/notice.go).",
    "The upstream price list is not exposed on /v1, so the per-request USD ceiling is an "
    "operator-supplied conservative bound, not a rate lookup.",
    "Set the key's spend cap in the console to the same allowance; the runner cannot read "
    "or enforce it at the paying route.",
)

LEDGER_ENTRY_KEYS = frozenset(
    {
        "trial_id",
        "task_id",
        "trial",
        "state",
        "reserved_usd",
        "charged_usd",
        "http_status",
        "finish_reason",
        "usage",
        "latency_ms",
        "attribution",
        "grade",
        "cost_usd",
        "reconciled",
        "cost_status",
        "failure_class",
        "retry_after_seconds",
    }
)
REPORT_ENTRY_FIELDS = (
    "trial_id",
    "task_id",
    "trial",
    "state",
    "http_status",
    "finish_reason",
    "usage",
    "latency_ms",
    "attribution",
    "grade",
    "cost_usd",
    "reconciled",
    "cost_status",
    "failure_class",
    "retry_after_seconds",
    "reserved_usd",
    "charged_usd",
)
TRANSPORT_ABORT = {
    "timeout": "timeout",
    "redirect_refused": "redirect",
    "response_too_large": "response_too_large",
    "network": "network",
}


class RunnerError(Exception):
    """Safe input or guard failure; its text never contains a key or raw reply."""


class CorruptLedgerError(Exception):
    """The persisted ledger cannot be trusted; it is never overwritten."""


class TransportError(Exception):
    """A sanitized transport failure carrying only a fixed kind."""

    def __init__(self, kind: str) -> None:
        super().__init__(kind)
        self.kind = kind


@dataclass(frozen=True)
class TransportResponse:
    status: int
    headers: Mapping[str, str]
    body: bytes


Transport = Callable[[str, str, Mapping[str, str], bytes | None, float], TransportResponse]


class NoRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse every 3xx instead of following it to another host or path."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise TransportError("redirect_refused")


def build_opener() -> urllib.request.OpenerDirector:
    return urllib.request.build_opener(NoRedirectHandler())


def http_transport(
    method: str,
    url: str,
    headers: Mapping[str, str],
    body: bytes | None,
    timeout: float,
) -> TransportResponse:
    """Issue one bounded request with redirects disabled and no retries."""
    request = urllib.request.Request(url, data=body, headers=dict(headers), method=method)
    try:
        with build_opener().open(request, timeout=timeout) as response:
            response_headers = {str(k).lower(): str(v) for k, v in response.headers.items()}
            raw = response.read(MAX_RESPONSE_BYTES + 1)
            if len(raw) > MAX_RESPONSE_BYTES:
                raise TransportError("response_too_large")
            return TransportResponse(int(response.status), response_headers, raw)
    except TransportError:
        raise
    except urllib.error.HTTPError as exc:
        response_headers = {str(k).lower(): str(v) for k, v in (exc.headers or {}).items()}
        try:
            exc.read(MAX_ERROR_BYTES)
        except Exception:
            pass
        finally:
            exc.close()
        return TransportResponse(int(exc.code), response_headers, b"")
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        reason = getattr(exc, "reason", exc)
        if isinstance(reason, TimeoutError) or "timed out" in str(reason).lower():
            raise TransportError("timeout") from None
        raise TransportError("network") from None


def _reject_constant(value: str):
    raise ValueError(f"invalid JSON constant: {value}")


def _canonical_json(value: Any) -> str:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)


def _money_str(value: Decimal) -> str:
    return format(value.normalize(), "f")


def parse_money(text: Any, *, allow_zero: bool, label: str) -> Decimal:
    raw = str(text).strip() if text is not None else ""
    if not raw or len(raw) > 32:
        raise RunnerError(f"{label} must be a finite decimal amount")
    try:
        value = Decimal(raw)
    except InvalidOperation:
        raise RunnerError(f"{label} must be a finite decimal amount") from None
    if not value.is_finite() or value < 0 or value > MAX_COST_USD:
        raise RunnerError(f"{label} is outside the allowed range")
    if value == 0 and not allow_zero:
        raise RunnerError(f"{label} must be greater than zero")
    _, digits, exponent = value.as_tuple()
    if len(digits) > MAX_MONEY_DIGITS or exponent < -MAX_MONEY_DECIMALS:
        raise RunnerError(f"{label} has too many digits")
    return value


def _parse_money_or_zero(value: Any, label: str) -> Decimal:
    if value is None:
        return Decimal(0)
    raw = value.strip() if isinstance(value, str) else str(value)
    if not raw:
        return Decimal(0)
    return parse_money(raw, allow_zero=True, label=label)


def _parse_allow_requests(value: Any) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise RunnerError("allow-requests must be an integer")
    if value < 0 or value > 1_000_000:
        raise RunnerError("allow-requests is outside the allowed range")
    return value


def _validate_timeout(value: Any) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise RunnerError("timeout-seconds must be a number")
    timeout = float(value)
    if not math.isfinite(timeout) or timeout < 1.0 or timeout > MAX_TIMEOUT_SECONDS:
        raise RunnerError(f"timeout-seconds must be between 1 and {int(MAX_TIMEOUT_SECONDS)}")
    return timeout


def _validate_deadline(value: Any) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise RunnerError("deadline-seconds must be a number")
    deadline = float(value)
    if not math.isfinite(deadline) or deadline < 1.0 or deadline > MAX_DEADLINE_SECONDS:
        raise RunnerError(f"deadline-seconds must be between 1 and {int(MAX_DEADLINE_SECONDS)}")
    return deadline


def _is_within(path: Path, directory: Path) -> bool:
    try:
        path.relative_to(directory)
        return True
    except ValueError:
        return False


def _contains_key(value: Any, key: str) -> bool:
    """True when an untrusted upstream-supplied string carries the run key.

    Compared case-insensitively and by substring: an upstream that echoes the
    key back in a header or envelope field, in whole or inside a longer token,
    must not get it persisted. Over-redacting a short key is the safe direction.
    """
    if not isinstance(value, str) or not key:
        return False
    return key.casefold() in value.casefold()


def _safe_token(value: Any) -> str | None:
    if not isinstance(value, str):
        return None
    text = value.strip()
    return text if SAFE_TOKEN_RE.match(text) else None


def _safe_finish_reason(value: Any) -> str | None:
    if not isinstance(value, str):
        return None
    text = value.strip()
    return text if FINISH_REASON_RE.match(text) else None


def build_prompt(task: Mapping[str, Any]) -> str:
    fixture = task.get("_fixture_data")
    if not isinstance(fixture, Mapping):
        raise RunnerError("task fixture is missing")
    prompt = fixture.get("prompt")
    if not isinstance(prompt, str) or not prompt:
        raise RunnerError("task fixture prompt is missing")
    return (
        "Complete this synthetic benchmark task. Return only one JSON object and no prose.\n\n"
        + prompt
        + "\n\nInput:\n"
        + _canonical_json(fixture.get("input"))
    )


def seeded_order(task_ids: Sequence[str], seed: int) -> list[str]:
    def _rank(task_id: str) -> tuple[str, str]:
        digest = hashlib.sha256(f"{seed}:{task_id}".encode()).hexdigest()
        return digest, task_id

    return sorted(task_ids, key=_rank)


def build_plan(
    tasks: Sequence[Mapping[str, Any]],
    *,
    seed: int = DEFAULT_SEED,
    trials_per_task: int = 1,
) -> dict[str, Any]:
    if isinstance(seed, bool) or not isinstance(seed, int) or not 0 <= seed <= 10**9:
        raise RunnerError("seed must be a non-negative integer")
    if (
        isinstance(trials_per_task, bool)
        or not isinstance(trials_per_task, int)
        or not 1 <= trials_per_task <= MAX_TRIALS_PER_TASK
    ):
        raise RunnerError(f"trials-per-task must be between 1 and {MAX_TRIALS_PER_TASK}")
    if not tasks:
        raise RunnerError("task manifest has no tasks")
    by_id: dict[str, Mapping[str, Any]] = {}
    for task in tasks:
        task_id = task.get("id")
        if not isinstance(task_id, str) or task_id in by_id:
            raise RunnerError("task manifest has an invalid or duplicate task id")
        oracle = task.get("oracle")
        if not isinstance(oracle, Mapping) or oracle.get("type") not in ORACLE_TYPES:
            raise RunnerError("task manifest has an unsupported oracle")
        by_id[task_id] = task
    targets: list[dict[str, Any]] = []
    for task_id in seeded_order(list(by_id), seed):
        prompt_sha = hashlib.sha256(build_prompt(by_id[task_id]).encode("utf-8")).hexdigest()
        for trial in range(trials_per_task):
            targets.append(
                {
                    "trial_id": f"syn-{seed}-{task_id}-t{trial}",
                    "task_id": task_id,
                    "trial": trial,
                    "prompt_sha256": prompt_sha,
                }
            )
    if len(targets) > MAX_PLANNED_REQUESTS:
        raise RunnerError("planned request count exceeds the hard cap")
    core = {
        "schema": PLAN_SCHEMA,
        "issues": [432, 387],
        "arm": "upstream-only",
        "endpoint": CHAT_URL,
        "model": PINNED_MODEL,
        "model_source": "internal/router/routing_model.go:ModelAutomatic",
        "seed": seed,
        "trials_per_task": trials_per_task,
        "targets": targets,
        "requests": len(targets),
        "auto_calls": len(targets),
        "judges": 0,
        "retries": 0,
        "tools": [],
        "limits": {
            "max_output_tokens": MAX_OUTPUT_TOKENS,
            "temperature": 0,
            "timeout_seconds": DEFAULT_TIMEOUT_SECONDS,
            "max_response_bytes": MAX_RESPONSE_BYTES,
        },
    }
    core["plan_sha256"] = hashlib.sha256(_canonical_json(core).encode("utf-8")).hexdigest()
    return core


def _plan_funding_guard() -> dict[str, Any]:
    return {
        "policy": FUNDING_POLICY,
        "status": "requires_run_preflight",
        "operator_attestation_required": True,
        "verifiable_at_run": list(FUNDING_VERIFIABLE),
        "blockers": list(FUNDING_BLOCKERS),
    }


def _load_tasks(path: str) -> list[dict[str, Any]]:
    try:
        return repo_tasks.load_tasks(Path(path))
    except (OSError, ValueError) as exc:
        raise RunnerError("task manifest rejected: " + type(exc).__name__) from None


def _plan_from_args(args: argparse.Namespace) -> dict[str, Any]:
    return build_plan(_load_tasks(args.tasks), seed=args.seed, trials_per_task=args.trials_per_task)


def build_plan_report(plan: Mapping[str, Any], *, request_ceiling_usd: Any = None) -> dict[str, Any]:
    ceiling = None
    if request_ceiling_usd is not None:
        raw = str(request_ceiling_usd).strip()
        if raw:
            ceiling = parse_money(raw, allow_zero=False, label="request-ceiling-usd")
    report = dict(plan)
    report["preflight"] = {
        "eligible_routes": [{"arm": "upstream", "endpoint": CHAT_URL, "model": PINNED_MODEL}],
        "target_count": plan["requests"],
        "auto_calls": plan["requests"],
        "judges": 0,
        "retries": 0,
        "request_ceiling_usd": _money_str(ceiling) if ceiling is not None else None,
        "worst_case_usd": (_money_str(Decimal(int(plan["requests"])) * ceiling) if ceiling is not None else None),
        "metered_spend_default": "0; run requires an explicit run-specific allowance",
    }
    report["funding_guard"] = _plan_funding_guard()
    return report


def read_key_file(path: Path) -> str:
    if _is_within(path.resolve(), REPO_ROOT.resolve()):
        raise RunnerError("key file must stay outside the repository")
    try:
        info = path.stat()
    except OSError:
        raise RunnerError("key file is not readable") from None
    if not stat.S_ISREG(info.st_mode):
        raise RunnerError("key file must be a regular file")
    if stat.S_IMODE(info.st_mode) & 0o077:
        raise RunnerError("key file permissions must not allow group or other access (chmod 600)")
    if info.st_size <= 0 or info.st_size > MAX_KEY_BYTES:
        raise RunnerError("key file size is out of range")
    try:
        key = path.read_bytes().decode("ascii").strip()
    except (OSError, UnicodeDecodeError):
        raise RunnerError("key file must be readable ASCII text") from None
    if not key or len(key) > MAX_KEY_BYTES or any(ch.isspace() or not 32 <= ord(ch) <= 126 for ch in key):
        raise RunnerError("key file must contain exactly one printable token")
    return key


def _same_file(first: Path, second: Path) -> bool:
    """Same resolved path, or the same inode (hardlink / symlink target)."""
    if first == second:
        return True
    try:
        return first.samefile(second)
    except OSError:
        return False


def _validate_run_paths(args: argparse.Namespace) -> tuple[Path, Path, Path | None]:
    """Resolve --key-file, --ledger and --report-out before any key is read or sent.

    Every written path must stay outside the repository and must not alias the
    key file, the task manifest or each other through the same path, a symlink or
    a hardlink: the report write at the end of a run must never clobber the key
    or the ledger it is summarizing.
    """
    inputs: list[tuple[Path, str]] = []
    for flag in ("key_file", "tasks"):
        value = getattr(args, flag, None)
        if value:
            inputs.append((Path(value).resolve(), "--" + flag.replace("_", "-")))
    outputs: list[tuple[Path, str]] = []
    for flag in ("ledger", "report_out"):
        value = getattr(args, flag, None)
        if not value:
            continue
        label = "--" + flag.replace("_", "-")
        output = Path(value).resolve()
        if _is_within(output, REPO_ROOT.resolve()):
            raise RunnerError(f"{label} must stay outside the repository")
        for input_path, input_label in inputs:
            if _same_file(input_path, output):
                raise RunnerError(f"{label} must not overwrite {input_label}")
        for other, other_label in outputs:
            if _same_file(other, output):
                raise RunnerError(f"{label} must not overwrite {other_label}")
        outputs.append((output, label))
    ledger = next((path for path, label in outputs if label == "--ledger"), Path(args.ledger).resolve())
    report_out = next((path for path, label in outputs if label == "--report-out"), None)
    return Path(args.key_file).resolve(), ledger, report_out


def _atomic_write_bytes(path: Path, payload: bytes) -> None:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix=path.name + ".", suffix=".tmp", dir=str(path.parent))
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb") as handle:
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temporary, path)
        try:
            directory_fd = os.open(str(path.parent), os.O_RDONLY)
            try:
                os.fsync(directory_fd)
            finally:
                os.close(directory_fd)
        except OSError:
            pass
    except BaseException:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise


def _atomic_write_json(path: Path, value: Mapping[str, Any]) -> None:
    payload = (json.dumps(value, sort_keys=True, indent=2, ensure_ascii=True) + "\n").encode("utf-8")
    _atomic_write_bytes(path, payload)


@contextlib.contextmanager
def _ledger_lock(path: Path):
    lock_path = path.with_name(path.name + ".lock")
    lock_path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


@contextlib.contextmanager
def _run_lock(path: Path):
    """Exclusive whole-run lock: a second run on the same ledger refuses to start.

    This keeps crash recovery of ``in_flight`` entries from firing while another
    process is mid-attempt on that ledger.
    """
    lock_path = path.with_name(path.name + ".run.lock")
    lock_path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RunnerError("ledger is in use by another run") from None
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


def _planned_entry(target: Mapping[str, Any], ceiling: str) -> dict[str, Any]:
    """A planned entry holds no money yet; the reservation is written at claim time."""
    return {
        "trial_id": target["trial_id"],
        "task_id": target["task_id"],
        "trial": target["trial"],
        "state": "planned",
        "reserved_usd": "0",
        "charged_usd": "0",
        "http_status": None,
        "finish_reason": None,
        "usage": None,
        "latency_ms": None,
        "attribution": None,
        "grade": None,
        "cost_usd": None,
        "reconciled": False,
        "cost_status": "not_attempted",
        "failure_class": None,
        "retry_after_seconds": None,
    }


def _validate_money(value: Any) -> None:
    try:
        parse_money(value, allow_zero=True, label="ledger money")
    except RunnerError:
        raise CorruptLedgerError("ledger money is invalid") from None


def _validate_entry(entry: Any) -> None:
    if not isinstance(entry, dict) or set(entry) != LEDGER_ENTRY_KEYS:
        raise CorruptLedgerError("ledger entry shape is invalid")
    if entry["state"] not in ENTRY_STATES or entry["cost_status"] not in COST_STATUSES:
        raise CorruptLedgerError("ledger entry state is invalid")
    for field in ("reserved_usd", "charged_usd"):
        _validate_money(entry[field])
    if entry["cost_usd"] is not None:
        _validate_money(entry["cost_usd"])
    if not isinstance(entry["reconciled"], bool):
        raise CorruptLedgerError("ledger reconciled flag is invalid")
    if entry["http_status"] is not None and (
        isinstance(entry["http_status"], bool)
        or not isinstance(entry["http_status"], int)
        or not 100 <= entry["http_status"] <= 599
    ):
        raise CorruptLedgerError("ledger http status is invalid")
    if entry["finish_reason"] is not None and _safe_finish_reason(entry["finish_reason"]) is None:
        raise CorruptLedgerError("ledger finish reason is invalid")
    if entry["latency_ms"] is not None and (
        isinstance(entry["latency_ms"], bool)
        or not isinstance(entry["latency_ms"], (int, float))
        or not math.isfinite(float(entry["latency_ms"]))
        or entry["latency_ms"] < 0
    ):
        raise CorruptLedgerError("ledger latency is invalid")
    if entry["retry_after_seconds"] is not None and (
        isinstance(entry["retry_after_seconds"], bool)
        or not isinstance(entry["retry_after_seconds"], int)
        or not 0 <= entry["retry_after_seconds"] <= MAX_RETRY_AFTER_SECONDS
    ):
        raise CorruptLedgerError("ledger retry-after is invalid")
    if entry["failure_class"] is not None and entry["failure_class"] not in FAILURE_CLASSES:
        raise CorruptLedgerError("ledger failure class is invalid")
    _validate_usage(entry["usage"])
    _validate_attribution(entry["attribution"])
    _validate_grade(entry["grade"])


def _validate_usage(usage: Any) -> None:
    if usage is None:
        return
    if not isinstance(usage, dict) or set(usage) != {"prompt_tokens", "completion_tokens", "total_tokens"}:
        raise CorruptLedgerError("ledger usage is invalid")
    for value in usage.values():
        if value is not None and (
            isinstance(value, bool) or not isinstance(value, int) or not 0 <= value <= 1_000_000_000
        ):
            raise CorruptLedgerError("ledger usage is invalid")


def _validate_attribution(attribution: Any) -> None:
    if attribution is None:
        return
    if not isinstance(attribution, dict) or set(attribution) != {
        "requested",
        "served_model",
        "provider",
        "fallback_from",
    }:
        raise CorruptLedgerError("ledger attribution is invalid")
    if attribution["requested"] != PINNED_MODEL:
        raise CorruptLedgerError("ledger attribution is invalid")
    for key in ("served_model", "provider", "fallback_from"):
        value = attribution[key]
        if value is not None and _safe_token(value) is None:
            raise CorruptLedgerError("ledger attribution is invalid")


def _validate_grade(grade: Any) -> None:
    if grade is None:
        return
    if not isinstance(grade, dict) or set(grade) != {"passed", "failure", "checks"}:
        raise CorruptLedgerError("ledger grade is invalid")
    if not isinstance(grade["passed"], bool):
        raise CorruptLedgerError("ledger grade is invalid")
    failure = grade["failure"]
    if failure is not None and (not isinstance(failure, str) or len(failure) > 120):
        raise CorruptLedgerError("ledger grade is invalid")
    checks = grade["checks"]
    if not isinstance(checks, list) or len(checks) > 32:
        raise CorruptLedgerError("ledger grade is invalid")
    for check in checks:
        if (
            not isinstance(check, dict)
            or set(check) != {"name", "passed"}
            or not isinstance(check["name"], str)
            or len(check["name"]) > 64
            or not isinstance(check["passed"], bool)
        ):
            raise CorruptLedgerError("ledger grade is invalid")


def _read_ledger_raw(path: Path) -> dict[str, Any]:
    try:
        if path.stat().st_size > MAX_LEDGER_BYTES:
            raise CorruptLedgerError("ledger exceeds size limit")
        raw = path.read_bytes()
    except OSError:
        raise CorruptLedgerError("ledger is not readable") from None
    if len(raw) > MAX_LEDGER_BYTES:
        raise CorruptLedgerError("ledger exceeds size limit")
    try:
        data = json.loads(raw.decode("utf-8"), parse_constant=_reject_constant)
    except (UnicodeDecodeError, ValueError, RecursionError):
        raise CorruptLedgerError("ledger is not valid JSON") from None
    if not isinstance(data, dict) or data.get("schema") != LEDGER_SCHEMA:
        raise CorruptLedgerError("ledger schema is unsupported")
    required = {
        "schema",
        "plan_sha256",
        "endpoint",
        "model",
        "seed",
        "trials_per_task",
        "allow_requests",
        "allow_cost_usd",
        "request_ceiling_usd",
        "attempts",
        "entries",
    }
    if set(data) != required:
        raise CorruptLedgerError("ledger shape is invalid")
    if (
        not isinstance(data["plan_sha256"], str)
        or len(data["plan_sha256"]) != 64
        or not isinstance(data["endpoint"], str)
        or not isinstance(data["model"], str)
        or isinstance(data["seed"], bool)
        or not isinstance(data["seed"], int)
        or isinstance(data["trials_per_task"], bool)
        or not isinstance(data["trials_per_task"], int)
        or isinstance(data["allow_requests"], bool)
        or not isinstance(data["allow_requests"], int)
        or isinstance(data["attempts"], bool)
        or not isinstance(data["attempts"], int)
        or data["attempts"] < 0
    ):
        raise CorruptLedgerError("ledger metadata is invalid")
    _validate_money(data["allow_cost_usd"])
    _validate_money(data["request_ceiling_usd"])
    entries = data["entries"]
    if not isinstance(entries, list) or len(entries) > MAX_PLANNED_REQUESTS:
        raise CorruptLedgerError("ledger entries are invalid")
    seen: set[str] = set()
    for entry in entries:
        _validate_entry(entry)
        trial_id = entry["trial_id"]
        if not isinstance(trial_id, str) or trial_id in seen:
            raise CorruptLedgerError("ledger trial ids are invalid")
        seen.add(trial_id)
    return data


def _validate_ledger_for_plan(
    ledger: Mapping[str, Any],
    plan: Mapping[str, Any],
    allow_requests: int,
    allow_cost: Decimal,
    ceiling: Decimal,
) -> bool:
    """Return True when the on-disk allowances must be re-persisted (they grew)."""
    expected = {
        "plan_sha256": plan["plan_sha256"],
        "endpoint": CHAT_URL,
        "model": PINNED_MODEL,
        "seed": plan["seed"],
        "trials_per_task": plan["trials_per_task"],
        "request_ceiling_usd": _money_str(ceiling),
    }
    for field, value in expected.items():
        if ledger.get(field) != value:
            raise RunnerError(f"ledger does not match this run ({field})")
    # Allowances may only grow on resume; a smaller allowance never un-spends money.
    allowances_changed = False
    if ledger.get("allow_requests") != allow_requests or ledger.get("allow_cost_usd") != _money_str(allow_cost):
        if ledger["allow_requests"] > allow_requests:
            raise RunnerError("ledger does not match this run (allow_requests)")
        if Decimal(ledger["allow_cost_usd"]) > allow_cost:
            raise RunnerError("ledger does not match this run (allow_cost_usd)")
        ledger["allow_requests"] = allow_requests
        ledger["allow_cost_usd"] = _money_str(allow_cost)
        allowances_changed = True
    entries = ledger["entries"]
    targets = plan["targets"]
    if not isinstance(entries, list) or len(entries) != len(targets):
        raise RunnerError("ledger does not match this run (entries)")
    for entry, target in zip(entries, targets, strict=True):
        if (
            entry["trial_id"] != target["trial_id"]
            or entry["task_id"] != target["task_id"]
            or entry["trial"] != target["trial"]
        ):
            raise RunnerError("ledger does not match this run (targets)")
        if entry["reserved_usd"] != ledger["request_ceiling_usd"] and entry["state"] != "planned":
            raise CorruptLedgerError("ledger reservation is invalid")
    return allowances_changed


def _find_entry(ledger: Mapping[str, Any], trial_id: str) -> dict[str, Any]:
    for entry in ledger["entries"]:
        if entry["trial_id"] == trial_id:
            return entry
    raise CorruptLedgerError("ledger is missing the trial entry")


def _load_or_create_ledger(
    path: Path,
    plan: Mapping[str, Any],
    *,
    allow_requests: int,
    allow_cost: Decimal,
    ceiling: Decimal,
    retry_interrupted: bool = False,
) -> dict[str, Any]:
    with _ledger_lock(path):
        if path.exists():
            ledger = _read_ledger_raw(path)
            allowances_changed = _validate_ledger_for_plan(ledger, plan, allow_requests, allow_cost, ceiling)
            recovered = _recover_in_flight(ledger, retry_interrupted=retry_interrupted)
            # Grown allowances are persisted even when nothing was in flight, so the
            # on-disk ledger never carries a stale (smaller) allowance than this run.
            if allowances_changed or recovered:
                _atomic_write_json(path, ledger)
            return ledger
        ledger = {
            "schema": LEDGER_SCHEMA,
            "plan_sha256": plan["plan_sha256"],
            "endpoint": CHAT_URL,
            "model": PINNED_MODEL,
            "seed": plan["seed"],
            "trials_per_task": plan["trials_per_task"],
            "allow_requests": allow_requests,
            "allow_cost_usd": _money_str(allow_cost),
            "request_ceiling_usd": _money_str(ceiling),
            "attempts": 0,
            "entries": [_planned_entry(t, _money_str(ceiling)) for t in plan["targets"]],
        }
        _atomic_write_json(path, ledger)
        return ledger


def _recover_in_flight(ledger: dict[str, Any], *, retry_interrupted: bool = False) -> bool:
    """An attempt interrupted by a crash keeps its reservation charged and is not retried.

    With ``retry_interrupted`` the operator opts in to a fresh attempt; the unknown
    charge of the interrupted attempt stays on the ledger and is never refunded.
    """
    changed = False
    for entry in ledger["entries"]:
        if entry["state"] != "in_flight":
            continue
        entry["state"] = "interrupted" if not retry_interrupted else "planned"
        entry["cost_status"] = "unknown"
        entry["reconciled"] = False
        entry["cost_usd"] = None
        entry["charged_usd"] = entry["reserved_usd"]
        changed = True
    return changed


def _claim_entry(
    path: Path,
    trial_id: str,
    *,
    allow_requests: int,
    allow_cost: Decimal,
) -> tuple[dict[str, Any] | None, str | None]:
    """Atomically reserve one attempt before any network dispatch."""
    with _ledger_lock(path):
        ledger = _read_ledger_raw(path)
        ceiling = parse_money(ledger["request_ceiling_usd"], allow_zero=True, label="ceiling")
        entry = _find_entry(ledger, trial_id)
        if entry["state"] != "planned":
            # Dedup: completed, failed and interrupted entries are never re-sent. An
            # interrupted attempt has an unknown cost and stays charged at its reservation.
            return None, None
        if ledger["attempts"] >= allow_requests:
            return None, "allowance_exhausted"
        committed = sum((Decimal(e["charged_usd"]) for e in ledger["entries"]), Decimal(0))
        committed += sum(
            (Decimal(e["reserved_usd"]) for e in ledger["entries"] if e["state"] == "in_flight"),
            Decimal(0),
        )
        if committed + ceiling > allow_cost:
            return None, "budget_exhausted"
        entry["state"] = "in_flight"
        entry["reserved_usd"] = _money_str(ceiling)
        entry["cost_status"] = "unknown"
        ledger["attempts"] = ledger["attempts"] + 1
        _atomic_write_json(path, ledger)  # persists before the network call
        return entry, None


def _complete_attempt(path: Path, trial_id: str, fields: Mapping[str, Any]) -> None:
    """Settle one attempt: a reconciled cost is charged, an unknown one stays at its reservation."""
    with _ledger_lock(path):
        ledger = _read_ledger_raw(path)
        entry = _find_entry(ledger, trial_id)
        if entry["state"] != "in_flight":
            raise CorruptLedgerError("ledger attempt state is not in flight")
        prior = Decimal(entry["charged_usd"])
        entry.update(fields)
        if entry.get("reconciled") is True and entry.get("cost_usd") is not None:
            settled = Decimal(entry["cost_usd"])
        else:
            # Unknown or incomplete accounting stays charged at the reservation ceiling.
            settled = Decimal(entry["reserved_usd"])
        entry["charged_usd"] = _money_str(prior + settled)
        _atomic_write_json(path, ledger)


def _classify_status(status: int) -> str:
    if status in (401, 403):
        return "auth"
    if status == 402:
        return "payment"
    if status == 429:
        return "quota"
    if 300 <= status < 400:
        return "redirect"
    return "http_error"


def _parse_retry_after(headers: Mapping[str, str]) -> int | None:
    raw = headers.get("retry-after")
    if not isinstance(raw, str):
        return None
    text = raw.strip()
    if not text.isdigit():
        return None
    value = int(text)
    return value if 0 <= value <= MAX_RETRY_AFTER_SECONDS else None


def _parse_cost_header(headers: Mapping[str, str]) -> Decimal | None:
    raw = headers.get("x-router-cost-usd")
    if not isinstance(raw, str):
        return None
    try:
        return parse_money(raw, allow_zero=True, label="cost")
    except RunnerError:
        return None


def _extract_content(envelope: Mapping[str, Any]) -> str | None:
    choices = envelope.get("choices")
    if not isinstance(choices, list) or not choices:
        return None
    first = choices[0]
    if not isinstance(first, Mapping):
        return None
    message = first.get("message")
    if not isinstance(message, Mapping):
        return None
    content = message.get("content")
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts = []
        for part in content:
            if not isinstance(part, Mapping) or part.get("type") != "text":
                return None
            text = part.get("text")
            if not isinstance(text, str):
                return None
            parts.append(text)
        return "".join(parts)
    return None


def _extract_usage(envelope: Mapping[str, Any]) -> dict[str, Any]:
    usage = envelope.get("usage")
    if not isinstance(usage, Mapping):
        return {"prompt_tokens": None, "completion_tokens": None, "total_tokens": None}

    def _token(name: str) -> int | None:
        value = usage.get(name)
        if isinstance(value, bool) or not isinstance(value, int):
            return None
        if value < 0 or value > 1_000_000_000:
            return None
        return value

    return {
        "prompt_tokens": _token("prompt_tokens"),
        "completion_tokens": _token("completion_tokens"),
        "total_tokens": _token("total_tokens"),
    }


def _extract_attribution(
    headers: Mapping[str, str], envelope: Mapping[str, Any], key: str
) -> dict[str, Any]:
    served = _safe_token(headers.get("x-router-model"))
    if served is None:
        served = _safe_token(envelope.get("model"))
    provider = _safe_token(headers.get("x-router-provider"))
    fallback = _safe_token(headers.get("x-router-fallback-from"))
    # Upstream-controlled tokens are dropped, not truncated, when they carry the key.
    return {
        "requested": PINNED_MODEL,
        "served_model": None if _contains_key(served, key) else served,
        "provider": None if _contains_key(provider, key) else provider,
        "fallback_from": None if _contains_key(fallback, key) else fallback,
    }


def _strip_code_fence(text: str) -> str:
    stripped = text.strip()
    if not stripped.startswith("```"):
        return stripped
    lines = stripped.splitlines()
    if len(lines) < 2:
        return stripped
    body = "\n".join(lines[1:])
    if body.rstrip().endswith("```"):
        body = body.rstrip()[:-3]
    return body.strip()


def _parse_content_json(content: str) -> dict[str, Any] | None:
    if len(content) > MAX_CONTENT_CHARS:
        return None
    for candidate in (content, _strip_code_fence(content)):
        try:
            parsed = json.loads(candidate, parse_constant=_reject_constant)
        except (ValueError, RecursionError):
            continue
        if isinstance(parsed, dict):
            return parsed
    return None


def _grade(task: Mapping[str, Any], content: str | None, key: str) -> dict[str, Any]:
    if content is None:
        return {"passed": False, "failure": "missing_content", "checks": []}
    parsed = _parse_content_json(content)
    if parsed is None:
        return {"passed": False, "failure": "invalid_json", "checks": []}
    try:
        result = repo_tasks.evaluate_response(task, parsed)
    except ValueError:
        return {"passed": False, "failure": "unsupported_oracle", "checks": []}
    failure = result.get("failure")
    if failure is not None and (not isinstance(failure, str) or len(failure) > 120):
        failure = "grading_failure"
    if _contains_key(failure, key):
        failure = "redacted"
    checks = []
    for check in result.get("checks", [])[:32]:
        if not isinstance(check, Mapping):
            continue
        name = check.get("name")
        if not isinstance(name, str) or len(name) > 64:
            continue
        if _contains_key(name, key):
            continue
        checks.append({"name": name, "passed": bool(check.get("passed"))})
    return {"passed": bool(result.get("passed")), "failure": failure, "checks": checks}


def _evaluate_response(
    task: Mapping[str, Any],
    response: TransportResponse,
    latency_ms: float,
    ceiling: Decimal,
    *,
    key: str,
) -> tuple[dict[str, Any], str | None]:
    headers = response.headers
    failed = {
        "state": "failed",
        "retry_after_seconds": None,
        "cost_usd": None,
        "reconciled": False,
        "cost_status": "unknown",
    }
    if response.status != 200:
        failure_class = _classify_status(response.status)
        return (
            {
                **failed,
                "http_status": response.status,
                "failure_class": failure_class,
                "retry_after_seconds": _parse_retry_after(headers),
                "latency_ms": latency_ms,
            },
            failure_class,
        )
    try:
        envelope = json.loads(response.body.decode("utf-8"), parse_constant=_reject_constant)
    except (UnicodeDecodeError, ValueError, RecursionError):
        envelope = None
    if not isinstance(envelope, Mapping):
        return (
            {**failed, "http_status": 200, "failure_class": "malformed_response", "latency_ms": latency_ms},
            "malformed_response",
        )
    cost = _parse_cost_header(headers)
    base = {
        "http_status": 200,
        "retry_after_seconds": None,
        "latency_ms": latency_ms,
        "cost_usd": _money_str(cost) if cost is not None else None,
        "reconciled": cost is not None,
        "cost_status": "reconciled" if cost is not None else "unknown",
    }
    # The reconciled cost is checked before any envelope branch: a 200 `error`
    # envelope that cost more than the per-request ceiling aborts exactly like a
    # priced completion would.
    if cost is not None and cost > ceiling:
        return (
            {**base, "failure_class": "cost_ceiling_exceeded", "state": "failed"},
            "cost_ceiling_exceeded",
        )
    if isinstance(envelope.get("error"), Mapping):
        # A reported upstream failure is recorded and the walk moves on.
        return {**base, "failure_class": "upstream_error", "state": "failed"}, None
    choices = envelope.get("choices")
    first = choices[0] if isinstance(choices, list) and choices and isinstance(choices[0], Mapping) else {}
    finish_reason = _safe_finish_reason(first.get("finish_reason"))
    content = _extract_content(envelope)
    return (
        {
            **base,
            "failure_class": None,
            "state": "completed",
            "finish_reason": None if _contains_key(finish_reason, key) else finish_reason,
            "usage": _extract_usage(envelope),
            "attribution": _extract_attribution(headers, envelope, key),
            "grade": _grade(task, content, key),
        },
        None,
    )


def _public_entry(entry: Mapping[str, Any]) -> dict[str, Any]:
    return {field: entry.get(field) for field in REPORT_ENTRY_FIELDS}


def _budget_summary(entries: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    reserved = sum((Decimal(e["reserved_usd"]) for e in entries), Decimal(0))
    charged = sum((Decimal(e["charged_usd"]) for e in entries), Decimal(0))
    reconciled = sum(
        (Decimal(e["cost_usd"]) for e in entries if e.get("reconciled") and e.get("cost_usd")),
        Decimal(0),
    )
    unknown = sum(
        (Decimal(e["reserved_usd"]) for e in entries if e.get("cost_status") == "unknown"),
        Decimal(0),
    )
    return {
        "reserved_usd": _money_str(reserved),
        "charged_usd": _money_str(charged),
        "reconciled_usd": _money_str(reconciled),
        "unknown_usd": _money_str(unknown),
    }


def _quality_summary(entries: Sequence[Mapping[str, Any]]) -> dict[str, Any]:
    completed = [e for e in entries if e["state"] == "completed"]
    passed = sum(1 for e in completed if (e.get("grade") or {}).get("passed") is True)
    missing_served = sum(1 for e in completed if not (e.get("attribution") or {}).get("served_model"))
    missing_usage = sum(
        1
        for e in completed
        if (e.get("usage") or {}).get("prompt_tokens") is None
        or (e.get("usage") or {}).get("completion_tokens") is None
    )
    by_task: dict[str, dict[str, Any]] = {}
    for entry in completed:
        bucket = by_task.setdefault(entry["task_id"], {"completed": 0, "passed": 0, "served_models": []})
        bucket["completed"] += 1
        if (entry.get("grade") or {}).get("passed") is True:
            bucket["passed"] += 1
        served = (entry.get("attribution") or {}).get("served_model")
        if served and served not in bucket["served_models"]:
            bucket["served_models"].append(served)
    return {
        "completed": len(completed),
        "failed": sum(1 for e in entries if e["state"] == "failed"),
        "interrupted": sum(1 for e in entries if e["state"] == "interrupted"),
        "unattempted": sum(1 for e in entries if e["state"] == "planned"),
        "passed": passed,
        "pass_rate": (round(passed / len(completed), 4) if completed else None),
        "missing_served_model": missing_served,
        "missing_usage": missing_usage,
        "by_task": by_task,
    }


def _compose_report(
    plan: Mapping[str, Any],
    entries: Sequence[Mapping[str, Any]],
    *,
    status: str,
    abort_reason: str | None,
    funding_guard: Mapping[str, Any],
    allowance: Mapping[str, Any],
) -> dict[str, Any]:
    return {
        "schema": REPORT_SCHEMA,
        "issues": [432, 387],
        "status": status,
        "abort_reason": abort_reason,
        "arm": "upstream-only",
        "endpoint": CHAT_URL,
        "model": PINNED_MODEL,
        "seed": plan["seed"],
        "trials_per_task": plan["trials_per_task"],
        "plan_sha256": plan["plan_sha256"],
        "funding_guard": dict(funding_guard),
        "budget": {
            "allow_requests": allowance["allow_requests"],
            "allow_cost_usd": allowance["allow_cost_usd"],
            "request_ceiling_usd": allowance["request_ceiling_usd"],
            **_budget_summary(entries),
        },
        "quality": _quality_summary(entries),
        "entries": [_public_entry(entry) for entry in entries],
        "limitations": list(FUNDING_BLOCKERS),
    }


def _unchecked_funding_guard() -> dict[str, Any]:
    """The guard shape for a refusal that happened before any request was made."""
    return {
        "policy": FUNDING_POLICY,
        "operator_attested_credits_only": True,
        "subscription_pool_empty": None,
        "subscription_pool_status": "not_checked",
        "subscription_pool_detail": None,
        "preflight_calls": 0,
        "paid_calls": 0,
    }


def _preflight_funding(
    transport: Transport,
    key: str,
    timeout: float,
) -> dict[str, Any]:
    """Check that no linked subscription candidate can fund included quota."""
    guard: dict[str, Any] = {
        "policy": FUNDING_POLICY,
        "operator_attested_credits_only": True,
        "subscription_pool_empty": None,
        "subscription_pool_status": None,
        "subscription_pool_detail": None,
        "preflight_calls": 1,
        "paid_calls": 0,
    }
    headers = {"Accept": "application/json", "X-Weave-Router-Key": key}
    try:
        response = transport("GET", SUBSCRIPTION_POOL_URL, headers, None, timeout)
    except TransportError as exc:
        guard["subscription_pool_status"] = "unavailable"
        guard["subscription_pool_detail"] = TRANSPORT_ABORT.get(exc.kind, "network")
        return guard
    guard["subscription_pool_status"] = str(response.status)
    if response.status == 200:
        try:
            payload = json.loads(response.body.decode("utf-8"), parse_constant=_reject_constant)
        except (UnicodeDecodeError, ValueError, RecursionError):
            guard["subscription_pool_detail"] = "unparseable"
            return guard
        items = payload if isinstance(payload, list) else payload.get("items") if isinstance(payload, Mapping) else None
        if isinstance(items, list):
            empty = len(items) == 0
            guard["subscription_pool_empty"] = empty
            guard["subscription_pool_detail"] = "empty" if empty else "not_empty"
        else:
            # A 200 without a list leaves the pool unproven; the run fails closed.
            guard["subscription_pool_empty"] = None
            guard["subscription_pool_detail"] = "unparseable"
    elif response.status in (401, 403):
        guard["subscription_pool_detail"] = "auth"
    else:
        guard["subscription_pool_detail"] = "not_available"
    return guard


def _dispatch(
    transport: Transport,
    key: str,
    task: Mapping[str, Any],
    timeout: float,
    clock: Callable[[], float],
) -> tuple[TransportResponse | None, str | None, float]:
    body = _canonical_json(
        {
            "model": PINNED_MODEL,
            "messages": [{"role": "user", "content": build_prompt(task)}],
            "max_tokens": MAX_OUTPUT_TOKENS,
            "temperature": 0,
            "stream": False,
        }
    ).encode("utf-8")
    headers = {
        "Content-Type": "application/json",
        "Accept": "application/json",
        "X-Weave-Router-Key": key,
    }
    started = clock()
    try:
        response = transport("POST", CHAT_URL, headers, body, timeout)
    except TransportError as exc:
        elapsed = round((clock() - started) * 1000.0, 3)
        return None, TRANSPORT_ABORT.get(exc.kind, "network"), elapsed
    elapsed = round((clock() - started) * 1000.0, 3)
    return response, None, elapsed


def _run(
    args: argparse.Namespace,
    *,
    transport: Transport,
    clock: Callable[[], float],
) -> tuple[dict[str, Any], int]:
    tasks = _load_tasks(args.tasks)
    plan = build_plan(tasks, seed=args.seed, trials_per_task=args.trials_per_task)
    allowance = {
        "allow_requests": _parse_allow_requests(args.allow_requests),
        "allow_cost_usd": _money_str(_parse_money_or_zero(args.allow_cost_usd, "allow-cost-usd")),
        "request_ceiling_usd": _money_str(_parse_money_or_zero(args.request_ceiling_usd, "request-ceiling-usd")),
    }
    timeout = _validate_timeout(args.timeout_seconds)
    deadline = _validate_deadline(getattr(args, "deadline_seconds", DEFAULT_DEADLINE_SECONDS))
    started_at = clock()
    if not args.attest_credits_only:
        raise RunnerError("run requires --attest-credits-only: spending uses existing Weave credits only")
    ceiling = Decimal(allowance["request_ceiling_usd"])
    allow_cost = Decimal(allowance["allow_cost_usd"])
    if ceiling <= 0:
        raise RunnerError("request-ceiling-usd must be greater than zero for a metered run")
    if allowance["allow_requests"] <= 0 or allow_cost <= 0:
        # Default zero-spend: report the refusal, never dispatch.
        entries = [_planned_entry(t, allowance["request_ceiling_usd"]) for t in plan["targets"]]
        report = _compose_report(
            plan,
            entries,
            status="budget_exhausted",
            abort_reason="no_run_allowance",
            funding_guard=_unchecked_funding_guard(),
            allowance=allowance,
        )
        report["budget"]["budget_exhausted"] = True
        return report, 2

    # Paths are resolved and checked for aliasing before the key is read, so a
    # --report-out that would clobber the key file or ledger never gets that far.
    key_path, ledger_path, _report_out = _validate_run_paths(args)
    key = read_key_file(key_path)
    tasks_by_id = {task["id"]: task for task in tasks}

    worst_case = Decimal(int(plan["requests"])) * ceiling
    if worst_case > allow_cost:
        entries = [_planned_entry(t, allowance["request_ceiling_usd"]) for t in plan["targets"]]
        report = _compose_report(
            plan,
            entries,
            status="budget_exhausted",
            abort_reason="allowance_below_worst_case",
            funding_guard=_unchecked_funding_guard(),
            allowance=allowance,
        )
        report["budget"]["budget_exhausted"] = True
        report["budget"]["worst_case_usd"] = _money_str(worst_case)
        return report, 2

    with _run_lock(ledger_path):
        # An existing ledger is validated (and crash recovery applied) before the
        # preflight GET sends the key anywhere: a corrupt or mismatched ledger
        # refuses the run with zero requests of any kind.
        _load_or_create_ledger(
            ledger_path,
            plan,
            allow_requests=allowance["allow_requests"],
            allow_cost=allow_cost,
            ceiling=ceiling,
            retry_interrupted=bool(getattr(args, "retry_interrupted", False)),
        )
        funding_guard = _preflight_funding(transport, key, timeout)
        refusal = _funding_refusal(funding_guard)
        if refusal is not None:
            ledger = _read_ledger_raw(ledger_path)
            report = _compose_report(
                plan,
                ledger["entries"],
                status="aborted",
                abort_reason=refusal,
                funding_guard=funding_guard,
                allowance=allowance,
            )
            report["budget"]["worst_case_usd"] = _money_str(worst_case)
            return report, 2
        return _execute_run(
            plan=plan,
            tasks_by_id=tasks_by_id,
            key=key,
            ledger_path=ledger_path,
            allowance=allowance,
            ceiling=ceiling,
            allow_cost=allow_cost,
            timeout=timeout,
            deadline=deadline,
            started_at=started_at,
            transport=transport,
            clock=clock,
            funding_guard=funding_guard,
            worst_case=worst_case,
        )


def _funding_refusal(funding_guard: Mapping[str, Any]) -> str | None:
    """The preflight fails closed: only a proven empty pool lets a run dispatch.

    A transport error, timeout, non-200, unparseable or otherwise unverified
    pool leaves ``subscription_pool_empty`` unset and refuses the run with zero
    paid calls.
    """
    if funding_guard.get("subscription_pool_detail") == "auth":
        return "auth"
    if funding_guard.get("subscription_pool_empty") is False:
        return "subscription_pool_not_empty"
    if funding_guard.get("subscription_pool_empty") is not True:
        return "subscription_pool_unverified"
    return None


def _execute_run(
    *,
    plan: Mapping[str, Any],
    tasks_by_id: Mapping[str, Mapping[str, Any]],
    key: str,
    ledger_path: Path,
    allowance: Mapping[str, Any],
    ceiling: Decimal,
    allow_cost: Decimal,
    timeout: float,
    deadline: float,
    started_at: float,
    transport: Transport,
    clock: Callable[[], float],
    funding_guard: Mapping[str, Any],
    worst_case: Decimal,
) -> tuple[dict[str, Any], int]:
    # The ledger was loaded, validated and crash-recovered by the caller under the
    # run lock, before the preflight GET.
    status = "complete"
    abort_reason: str | None = None
    paid_calls = 0
    for target in plan["targets"]:
        if clock() - started_at > deadline:
            status = "aborted"
            abort_reason = "deadline_exceeded"
            break
        trial_id = target["trial_id"]
        entry, refusal = _claim_entry(
            ledger_path,
            trial_id,
            allow_requests=allowance["allow_requests"],
            allow_cost=allow_cost,
        )
        if refusal is not None:
            status = "budget_exhausted"
            abort_reason = refusal
            break
        if entry is None:
            continue  # dedup: already completed, failed or interrupted
        task = tasks_by_id[target["task_id"]]
        response, transport_failure, elapsed = _dispatch(transport, key, task, timeout, clock)
        paid_calls += 1
        if response is None:
            _complete_attempt(
                ledger_path,
                trial_id,
                {
                    "state": "failed",
                    "http_status": None,
                    "failure_class": transport_failure or "network",
                    "retry_after_seconds": None,
                    "latency_ms": elapsed,
                    "cost_usd": None,
                    "reconciled": False,
                    "cost_status": "unknown",
                },
            )
            status = "aborted"
            abort_reason = transport_failure or "network"
            break
        fields, abort = _evaluate_response(task, response, elapsed, ceiling, key=key)
        _complete_attempt(ledger_path, trial_id, fields)
        if abort is not None:
            status = "aborted"
            abort_reason = abort
            break

    ledger = _read_ledger_raw(ledger_path)
    entries = ledger["entries"]
    # Terminal status is derived from the entries, never from the loop alone:
    # `complete` means every entry completed cleanly, and any failed, interrupted
    # or unattempted entry exits non-zero.
    if status == "complete" and any(e["state"] == "planned" for e in entries):
        status = "incomplete"
        abort_reason = abort_reason or "allowance_exhausted"
    if status == "complete" and any(e["state"] in ("in_flight", "interrupted") for e in entries):
        status = "interrupted"
        abort_reason = abort_reason or "interrupted"
    if status == "complete" and any(e["state"] == "failed" for e in entries):
        status = "failed"
        abort_reason = abort_reason or "entries_failed"
    funding_guard = dict(funding_guard)
    funding_guard["paid_calls"] = paid_calls
    report = _compose_report(
        plan,
        entries,
        status=status,
        abort_reason=abort_reason,
        funding_guard=funding_guard,
        allowance=allowance,
    )
    report["budget"]["budget_exhausted"] = status == "budget_exhausted"
    report["budget"]["worst_case_usd"] = _money_str(worst_case)
    return report, 0 if status == "complete" else 2


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="upstream_runner",
        description="Bounded, resumable upstream-only comparison runner (#432, #387).",
    )
    subparsers = parser.add_subparsers(dest="command", required=True)

    plan_parser = subparsers.add_parser("plan", help="offline plan; never touches the network")
    plan_parser.add_argument("--tasks", default=str(DEFAULT_TASKS))
    plan_parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    plan_parser.add_argument("--trials-per-task", type=int, default=1)
    plan_parser.add_argument("--request-ceiling-usd", default=None)
    plan_parser.add_argument("--plan-out", default=None)

    run_parser = subparsers.add_parser("run", help="bounded upstream arm run against the official host")
    run_parser.add_argument("--tasks", default=str(DEFAULT_TASKS))
    run_parser.add_argument("--seed", type=int, default=DEFAULT_SEED)
    run_parser.add_argument("--trials-per-task", type=int, default=1)
    run_parser.add_argument("--key-file", required=True)
    run_parser.add_argument("--ledger", required=True)
    run_parser.add_argument("--report-out", default=None)
    run_parser.add_argument("--allow-requests", type=int, default=0)
    run_parser.add_argument("--allow-cost-usd", default="0")
    run_parser.add_argument("--request-ceiling-usd", default="0.05")
    run_parser.add_argument("--timeout-seconds", type=float, default=DEFAULT_TIMEOUT_SECONDS)
    run_parser.add_argument("--deadline-seconds", type=float, default=DEFAULT_DEADLINE_SECONDS)
    run_parser.add_argument("--attest-credits-only", action="store_true")
    run_parser.add_argument(
        "--retry-interrupted",
        action="store_true",
        help="re-attempt entries whose attempt was interrupted; the unknown charge stays",
    )
    return parser


def _plan_command(args: argparse.Namespace) -> int:
    plan = _plan_from_args(args)
    report = build_plan_report(plan, request_ceiling_usd=args.request_ceiling_usd)
    if args.plan_out:
        _atomic_write_json(Path(args.plan_out), report)
    print(json.dumps(report, sort_keys=True, indent=2, ensure_ascii=True))
    return 0


def _run_command(args: argparse.Namespace, *, transport: Transport) -> int:
    report, code = _run(args, transport=transport, clock=time.monotonic)
    if args.report_out:
        # The same validated, resolved path _run checked against --key-file and --ledger.
        _, _, report_out = _validate_run_paths(args)
        _atomic_write_json(report_out, report)
    print(json.dumps(report, sort_keys=True, indent=2, ensure_ascii=True))
    return code


def main(argv: Sequence[str] | None = None, *, transport: Transport | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.command == "plan":
            return _plan_command(args)
        return _run_command(args, transport=transport or http_transport)
    except CorruptLedgerError as exc:
        print(json.dumps({"status": "error", "error": str(exc)}, sort_keys=True))
        return 3
    except RunnerError as exc:
        print(json.dumps({"status": "error", "error": str(exc)}, sort_keys=True))
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
