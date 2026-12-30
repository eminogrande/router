"""Paired, offline benchmark: unmodified tool output vs RTK filters vs Headroom.

Modes (each compared against the unmodified baseline on the same fixture):

- ``rtk-log`` / ``rtk-err`` / ``rtk-read-minimal`` / ``rtk-json``: the official
  Apache-2.0 ``rtk`` CLI (https://github.com/rtk-ai/rtk), run as a subprocess
  on a fixture file. Path from ``RTK_BIN``.
- ``headroom``: the official ``headroom-ai`` PyPI package, ``compress()`` on a
  tool message, in a subprocess with ``HEADROOM_OFFLINE=1``. Import from the
  current interpreter (install into a venv and run with that interpreter).
- ``9router-rtk-port``: 9Router's own JavaScript RTK port (``open-sse/rtk`` of
  ``decolua/9router``), imported from an external checkout named by
  ``NINEROUTER_RTK_DIR``. Nothing is vendored here.

A mode is reported as ``blocked`` when its dependency is missing. Nothing is
estimated: a missing mode has no numbers.

Safety guard applied to every mode (identical policy, so the comparison is
fair): the original is kept when the transform raises, refuses the input shape,
exceeds the timeout, expands the output, empties a nonempty input, or changes
valid JSON in any way (the original bytes must survive byte-exact).

A missing dependency raises ``Blocked`` through the guard: the row is reported
as ``blocked`` with a reason and no numbers, never as a 0-token saving.

Token counts use tiktoken ``o200k_base`` when importable, otherwise only bytes
are reported and the ``tokenizer`` field says ``none``. ``Tokenizer(offline=True)``
never imports tiktoken and never downloads; the tests use it.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Callable, Dict, List, Optional

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))

from fixtures import build_fixtures  # noqa: E402

TIMEOUT_S = 30.0
ENCODING = "o200k_base"
RTK_VERSION_CMD = [os.environ.get("RTK_BIN", "rtk"), "--version"]
HEADROOM_PIN = "0.46.0"

Mode = Callable[[str, Path], str]


class Blocked(RuntimeError):
    """The mode cannot run here; the report names the reason."""


class UnsupportedInput(RuntimeError):
    """The mode rejects this input shape; the original must be kept."""


def is_json(text: str) -> bool:
    try:
        json.loads(text)
    except ValueError:
        return False
    return True


class Tokenizer:
    """tiktoken o200k_base, or ``None`` tokens when tiktoken is absent.

    ``offline=True`` skips tiktoken entirely: no import, no vocabulary download.
    """

    def __init__(self, offline: bool = False) -> None:
        self.name: Optional[str] = None
        self._enc = None
        if offline:
            return
        try:
            import tiktoken  # noqa: PLC0415
        except ImportError:
            return
        self._enc = tiktoken.get_encoding(ENCODING)
        self.name = f"tiktoken {tiktoken.__version__} {ENCODING}"

    def count(self, text: str) -> Optional[int]:
        return None if self._enc is None else len(self._enc.encode(text))


def guard(original: str, transform: Callable[[], str], timeout_s: float = TIMEOUT_S) -> Dict[str, object]:
    """Run ``transform`` and apply the shared fallback policy.

    Returns ``{"output", "fallback", "elapsed_ms"}``. ``fallback`` is ``None``
    when the transformed output was used, else the reason the original was kept.
    """
    started = time.perf_counter()
    try:
        out = transform()
    except Blocked:
        raise  # a missing dependency is a blocked row, not a fallback with numbers
    except UnsupportedInput as exc:
        return {"output": original, "fallback": f"unsupported-input: {exc}", "elapsed_ms": _ms(started)}
    except Exception as exc:  # noqa: BLE001 - any failure keeps the original
        return {"output": original, "fallback": f"error: {type(exc).__name__}", "elapsed_ms": _ms(started)}
    elapsed = _ms(started)
    if (time.perf_counter() - started) > timeout_s:
        return {"output": original, "fallback": "timeout", "elapsed_ms": elapsed}
    if original.strip() and not out.strip():
        return {"output": original, "fallback": "empty", "elapsed_ms": elapsed}
    if len(out.encode("utf-8")) > len(original.encode("utf-8")):
        return {"output": original, "fallback": "expansion", "elapsed_ms": elapsed}
    if is_json(original):
        if not is_json(out):
            return {"output": original, "fallback": "json-invalid", "elapsed_ms": elapsed}
        if out != original:
            # Exact JSON must survive byte-exact: any value or formatting change keeps the original.
            return {"output": original, "fallback": "json-changed", "elapsed_ms": elapsed}
    return {"output": out, "fallback": None, "elapsed_ms": elapsed}


def _ms(started: float) -> float:
    return round((time.perf_counter() - started) * 1000, 2)


def check_retention(output: str, markers: List[str]) -> Dict[str, object]:
    missing = [m for m in markers if m not in output]
    return {"markers_total": len(markers), "markers_missing": missing}


def rtk_mode(subcommand: List[str], uses_file: bool, suffix: str = ".txt") -> Mode:
    def run(content: str, workdir: Path) -> str:
        bin_ = os.environ.get("RTK_BIN", "rtk")
        if shutil.which(bin_) is None:
            raise Blocked("rtk binary not found (set RTK_BIN); tested with rtk 1.4.0 oss edition")
        path = workdir / f"fixture{suffix}"
        path.write_text(content, encoding="utf-8")
        argv = [bin_, *subcommand]
        # Direct argv (no shell): the fixture path stays one intact element even
        # when the temporary directory contains spaces.
        argv += [str(path)] if uses_file else ["cat", str(path)]
        env = {
            **os.environ,
            "HOME": str(workdir / "home"),
            "RTK_TELEMETRY_DISABLED": "1",
            "RTK_RECALL": "0",
            "RTK_SUPPRESS_HOOK_WARNING": "1",
        }
        (workdir / "home").mkdir(exist_ok=True)
        proc = subprocess.run(argv, capture_output=True, text=True, env=env, cwd=workdir, timeout=TIMEOUT_S, check=False)
        if proc.returncode != 0:
            # RTK propagates the child command's exit code. Any nonzero exit is a
            # failure even when stdout is nonempty; its text must not count as a saving.
            stderr = proc.stderr.strip().replace(str(path), "fixture")
            if proc.returncode == 1 and not proc.stdout.strip() and ("not a JSON file" in stderr or "Failed to parse JSON" in stderr):
                # RTK refused this input shape (e.g. `rtk json` on non-JSON): keep the original.
                raise UnsupportedInput((stderr or "rtk rejected the input")[:200])
            raise RuntimeError(f"rtk exit {proc.returncode}: {(stderr or proc.stdout.strip())[:200]}")
        return proc.stdout

    run.__name__ = "rtk-" + subcommand[0]
    return run


def rtk_log(content: str, workdir: Path) -> str:
    return rtk_mode(["log"], uses_file=True)(content, workdir)


def rtk_err(content: str, workdir: Path) -> str:
    return rtk_mode(["err"], uses_file=False)(content, workdir)


def rtk_read_minimal(content: str, workdir: Path) -> str:
    return rtk_mode(["read", "--level", "minimal"], uses_file=True)(content, workdir)


def rtk_json(content: str, workdir: Path) -> str:
    # `rtk json` rejects a file it cannot parse; the extension decides its parser.
    return rtk_mode(["json"], uses_file=True, suffix=".json")(content, workdir)


HEADROOM_WORKER = r'''
import json, sys, time
from headroom import compress
from headroom import __version__ as hv
req = sys.argv[1]
if hv != req:
    sys.exit(f"headroom version {hv} != pinned {req}")
msg = json.load(sys.stdin)
started = time.perf_counter()
r = compress(msg, model="gpt-4o")
elapsed = (time.perf_counter() - started) * 1000
print(json.dumps({"content": r.messages[-1]["content"], "tokens_before": r.tokens_before,
                  "tokens_after": r.tokens_after, "version": hv, "compress_ms": round(elapsed, 2)}))
'''


def headroom(content: str, workdir: Path) -> str:
    """Run Headroom in a subprocess so the timeout and env are enforced."""
    HEADROOM_REPORT.clear()
    try:
        import headroom  # noqa: F401, PLC0415
    except ImportError as exc:
        raise Blocked(f"headroom-ai=={HEADROOM_PIN} not importable from {sys.executable}") from exc
    messages = [
        {"role": "user", "content": "Summarize the tool output and list every error."},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "sh", "arguments": "{}"}}]},
        {"role": "tool", "tool_call_id": "c1", "content": content},
    ]
    env = {**os.environ, "HEADROOM_OFFLINE": "1", "HEADROOM_BEACON": "off", "HOME": str(workdir / "home")}
    (workdir / "home").mkdir(exist_ok=True)
    proc = subprocess.run(
        [sys.executable, "-c", HEADROOM_WORKER, HEADROOM_PIN],
        input=json.dumps(messages), capture_output=True, text=True, env=env, timeout=TIMEOUT_S, check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip()[-300:] or proc.stdout.strip()[-300:])
    payload = json.loads(proc.stdout)
    HEADROOM_REPORT.update({k: payload[k] for k in ("tokens_before", "tokens_after", "compress_ms")})
    return payload["content"]


HEADROOM_REPORT: Dict[str, object] = {}
NINEROUTER_REPORT: Dict[str, object] = {}

NINEROUTER_RTK_DIR_ENV = "NINEROUTER_RTK_DIR"
NINEROUTER_PROBE = r'''
import { compressMessages } from "%s";
import fs from "node:fs";
const content = fs.readFileSync(process.argv[2], "utf8");
const body = { messages: [
  { role: "user", content: "?" },
  { role: "assistant", content: null, tool_calls: [{ id: "c1", type: "function", function: { name: "sh", arguments: "{}" } }] },
  { role: "tool", tool_call_id: "c1", content },
]};
const stats = compressMessages(body, true);
process.stdout.write(JSON.stringify({ content: body.messages[2].content, stats }));
'''


def ninerouter_rtk_port(content: str, workdir: Path) -> str:
    """Run 9Router's own RTK port (open-sse/rtk) on the fixture.

    The port is JavaScript inside the 9router gateway, not a published
    package. It is imported from an external checkout named by
    ``NINEROUTER_RTK_DIR``; nothing is vendored into this repository.
    """
    global NINEROUTER_REPORT
    NINEROUTER_REPORT = {}
    root = os.environ.get(NINEROUTER_RTK_DIR_ENV)
    if not root:
        raise Blocked(
            f"set {NINEROUTER_RTK_DIR_ENV} to a 9router checkout "
            "(https://github.com/decolua/9router, path open-sse/rtk) to run this mode"
        )
    module = Path(root) / "open-sse" / "rtk" / "index.js"
    if not module.is_file():
        raise Blocked(f"{module} not found")
    path = workdir / "fixture.txt"
    path.write_text(content, encoding="utf-8")
    probe = workdir / "probe.mjs"
    probe.write_text(NINEROUTER_PROBE % module.as_uri(), encoding="utf-8")
    proc = subprocess.run(
        ["node", "--no-warnings", str(probe), str(path)],
        capture_output=True, text=True, timeout=TIMEOUT_S, check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip()[-300:] or proc.stdout.strip()[-300:])
    payload = json.loads(proc.stdout)
    NINEROUTER_REPORT.update(payload["stats"])
    return payload["content"]


MODES: Dict[str, Mode] = {
    "rtk-log": rtk_log,
    "rtk-err": rtk_err,
    "rtk-read-minimal": rtk_read_minimal,
    "rtk-json": rtk_json,
    "headroom": headroom,
    "9router-rtk-port": ninerouter_rtk_port,
}


def run_fixture(name: str, spec: Dict[str, object], mode_name: str, tok: Tokenizer, workdir: Path) -> Dict[str, object]:
    original = spec["content"]
    mode = MODES[mode_name]
    workdir.mkdir(parents=True, exist_ok=True)
    try:
        result = guard(original, lambda: mode(original, workdir))
    except Blocked as exc:
        return {"fixture": name, "mode": mode_name, "status": "blocked", "reason": str(exc)}
    out = result["output"]
    changed = out != original
    row = {
        "fixture": name,
        "mode": mode_name,
        "status": "ok",
        "kind": spec["kind"],
        "changed": changed,
        "fallback": result["fallback"],
        "elapsed_ms": result["elapsed_ms"],
        "bytes_before": len(original.encode("utf-8")),
        "bytes_after": len(out.encode("utf-8")),
        "tokens_before": tok.count(original),
        "tokens_after": tok.count(out),
        **check_retention(out, spec["markers"]),
        "json_valid_before": is_json(original),
        "json_valid_after": is_json(out),
    }
    if mode_name == "headroom":
        # elapsed_ms stays the subprocess wall clock (comparable across modes);
        # Headroom's internal compress() time is kept separately, never substituted.
        row["headroom_reported"] = dict(HEADROOM_REPORT)
    if mode_name == "9router-rtk-port":
        row["ninerouter_stats"] = dict(NINEROUTER_REPORT)
    return row


def baseline(spec: Dict[str, object], tok: Tokenizer) -> Dict[str, object]:
    original = spec["content"]
    return {
        "fixture": None,
        "mode": "baseline",
        "status": "ok",
        "bytes_before": len(original.encode("utf-8")),
        "bytes_after": len(original.encode("utf-8")),
        "tokens_before": tok.count(original),
        "tokens_after": tok.count(original),
        "markers_missing": [],
    }


def tool_versions() -> Dict[str, str]:
    versions = {"python": sys.version.split()[0], "headroom_pin": HEADROOM_PIN}
    try:
        versions["rtk"] = subprocess.run(RTK_VERSION_CMD, capture_output=True, text=True, timeout=10, check=False).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        versions["rtk"] = "unavailable"
    try:
        versions["node"] = subprocess.run(["node", "--version"], capture_output=True, text=True, timeout=10, check=False).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        versions["node"] = "unavailable"
    root = os.environ.get(NINEROUTER_RTK_DIR_ENV)
    if root:
        try:
            versions["9router_commit"] = subprocess.run(
                ["git", "-C", root, "rev-parse", "HEAD"], capture_output=True, text=True, timeout=10, check=False
            ).stdout.strip()
        except (OSError, subprocess.SubprocessError):
            versions["9router_commit"] = "unknown"
    return versions


def _reduction(before: Optional[int], after: Optional[int]) -> str:
    if not before or after is None:
        return "-"
    return f"{100 * (1 - after / before):.1f}%"


def _tokens(value: Optional[int]) -> str:
    return "-" if value is None else str(value)


def markdown(report: Dict[str, object]) -> str:
    """Render the aggregate table (paired against the unmodified baseline).

    Blocked rows carry a reason and no numbers; they are excluded from every
    total. Without a tokenizer the token columns are ``-`` (bytes only), never 0.
    """
    rows = report["rows"]
    modes = [m for m in MODES if any(r["mode"] == m for r in rows)]
    has_tokens = report["tokenizer"] != "none (bytes only)"
    out = [
        "# Offline tool-output compression benchmark — results",
        "",
        f"Tokenizer: `{report['tokenizer']}` · timeout {report['timeout_s']} s · platform `{report['platform']}`",
        "",
        f"Versions: {json.dumps(report['versions'], sort_keys=True)}",
        "",
    ]
    if has_tokens:
        out.append("Tokens are `tiktoken o200k_base` counts of the tool-result text only.")
    else:
        out.append("Tokenizer unavailable: bytes only. Token columns are `-`; see `bytes_before`/`bytes_after` in results.json.")
    out += [
        "A fallback keeps the unmodified original (see the `fallback` column).",
        "A blocked dependency has no numbers and is excluded from the totals.",
        "`elapsed ms` is subprocess wall time for every mode; Headroom's internal `compress_ms` is recorded separately in results.json (`headroom_reported`).",
        "",
        "| fixture | mode | tokens before | tokens after | reduction | elapsed ms | fallback | markers lost |",
        "| --- | --- | --- | --- | --- | --- | --- | --- |",
    ]
    for row in rows:
        if row["mode"] == "baseline":
            continue
        if row["status"] == "blocked":
            out.append(f"| {row['fixture']} | {row['mode']} | - | - | - | - | blocked: {row['reason']} | - |")
            continue
        before, after = row["tokens_before"], row["tokens_after"]
        reduction = _reduction(before, after)
        lost = ", ".join(m[:40] for m in row["markers_missing"]) or "-"
        out.append(
            f"| {row['fixture']} | {row['mode']} | {_tokens(before)} | {_tokens(after)} | {reduction} | "
            f"{row['elapsed_ms']} | {row.get('fallback') or '-'} | {lost} |"
        )
    out += ["", "## Aggregate (sum over all fixtures, after fallback; blocked modes excluded)", "",
            "| mode | status | tokens before | tokens after | reduction | fixtures with marker loss | fallbacks |",
            "| --- | --- | --- | --- | --- | --- | --- |"]
    blocked_reasons: Dict[str, str] = {}
    for mode in modes:
        sel = [r for r in rows if r["mode"] == mode and r["status"] == "ok"]
        if not sel:
            reason = next((r["reason"] for r in rows if r["mode"] == mode and r["status"] == "blocked"), "no rows")
            blocked_reasons[mode] = reason
            out.append(f"| {mode} | blocked | - | - | - | - | - |")
            continue
        b = sum(r["tokens_before"] for r in sel) if has_tokens and all(r["tokens_before"] is not None for r in sel) else None
        a = sum(r["tokens_after"] for r in sel) if has_tokens and all(r["tokens_after"] is not None for r in sel) else None
        loss = sum(1 for r in sel if r["markers_missing"])
        fb = sum(1 for r in sel if r.get("fallback"))
        out.append(f"| {mode} | ok | {_tokens(b)} | {_tokens(a)} | {_reduction(b, a)} | {loss}/{len(sel)} | {fb}/{len(sel)} |")
    if blocked_reasons:
        out += ["", "Blocked modes (excluded from every total):"]
        out += [f"- `{mode}`: {reason}" for mode, reason in blocked_reasons.items()]
    out.append("")
    return "\n".join(out)


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--modes", default=",".join(MODES), help="comma-separated subset")
    parser.add_argument("--out", default=str(HERE / "evidence" / "results.json"))
    args = parser.parse_args(argv)
    modes = [m for m in args.modes.split(",") if m]
    unknown = [m for m in modes if m not in MODES]
    if unknown:
        parser.error(f"unknown modes {unknown}; choose from {sorted(MODES)}")

    tok = Tokenizer()
    report: Dict[str, object] = {
        "tokenizer": tok.name or "none (bytes only)",
        "timeout_s": TIMEOUT_S,
        "versions": tool_versions(),
        "platform": sys.platform,
        "rows": [],
    }
    fixtures = build_fixtures()
    with tempfile.TemporaryDirectory(prefix="tool-output-compress-") as tmp:
        workdir = Path(tmp)
        for name, spec in fixtures.items():
            row = baseline(spec, tok)
            row["fixture"] = name
            report["rows"].append(row)
            for mode_name in modes:
                report["rows"].append(run_fixture(name, spec, mode_name, tok, workdir / f"{name}-{mode_name}"))
    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    md_path = out_path.with_name("RESULTS.md")
    md_path.write_text(markdown(report), encoding="utf-8")
    print(json.dumps({k: v for k, v in report.items() if k != "rows"}, indent=2))
    print(f"wrote {out_path} and {md_path} ({len(report['rows'])} rows)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
