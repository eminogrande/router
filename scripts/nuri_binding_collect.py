#!/usr/bin/env python3
"""Opt-in collector for #416: bounded evidence of which provider and model served
each probe, in the ``nuri_binding_probe.py --samples`` record shape (#382).

Default is an offline preview over a #382 dry-run plan: it projects the calls
and the cost stop threshold and makes no network connection. Live collection
needs all of
``--live``, one or more ``--allow-binding`` rows that the plan lists, explicit
``--max-calls``, ``--deadline-seconds`` and ``--max-cost-usd`` limits, and the
``--preview-sha256`` of a preview run with the same arguments. The hash covers
the plan's snapshot digest, so a preview of one snapshot cannot confirm a live
run on another. Anything missing is exit 1 with nothing called.

Transport is the operator's own router: ``ROUTER_BASE_URL`` (https, or http on
loopback) and ``ROUTER_TOKEN`` (the routing key the nightly loop already uses).
No URL or credential comes from the plan; the model sent is the plan row's
catalog id, which ``preview_sha256`` covers. Redirects are refused and the only
credential sent is that one token. Each probe is one small
non-streaming ``/v1/chat/completions`` request narrowed with
``x-weave-allowed-models`` to the binding's catalog id.

The router, not this script, decides what serves a request, and rescue may
substitute another route. So the record never infers the serving route from
the request, a catalog alias or a 200: ``served`` is copied verbatim from the
``x-router-provider`` and ``x-router-model`` response headers, or stays ``null``
when either is absent. The #382 verifier compares it with the requested binding
and only an exact provider and wire model match reads ``served``.

Spend is read from ``x-router-cost-usd`` after every 200. A missing or invalid
cost stops the run (the cap can no longer be enforced), as do 402, the call
cap, the deadline and the cost cap. The cost cap is a stop threshold, not a
hard spend limit: cumulative spend is checked after each 200, so the call that
reaches the threshold is paid for and may overshoot it. The records report the
true cumulative spend. Records made before a stop are kept. An interrupt
(Ctrl-C) stops the run the same way: probing ends, the records already made
are written with ``stopped_because: cancelled`` and the process exits 0.

Records hold no token and no request or response content: only ``binding``,
``snapshot_sha256``, ``generated_at``, ``http``, ``latency_ms``, ``served``,
``empty`` and the #382 vocabulary's ``error_class`` (only ``timeout`` is ever
set here; any connection failure is http 0, which the verifier also reads as
``timeout``).

Exit codes: 0 preview written, or live run finished (stopped by a limit, an
interrupt, or completed); 1 usage or input error, nothing called.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import socket
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable, Dict, List, Optional, Sequence, Tuple
from urllib.parse import urlsplit

PLAN_SCHEMA = "nuri-binding-evidence-v1"
PROBE_PATH = "/v1/chat/completions"
MAX_TOKENS = 16
PROMPT = "Reply with the single word OK."
LOOPBACK = {"127.0.0.1", "::1", "localhost"}
Transport = Callable[[urllib.request.Request, float], "tuple[int, Dict[str, str], bytes]"]


class InputError(Exception):
    """The arguments, plan or environment are not enough to run safely."""


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[override]
        return None


def same_file(a: Path, b: Path) -> bool:
    """Same resolved path, or the same inode (a hard link); a missing file aliases nothing."""
    try:
        return a.samefile(b)
    except OSError:
        return False


def log(line: str) -> None:
    print("nuri-binding-collect: " + line, file=sys.stderr)


def http_transport(request: urllib.request.Request, timeout: float):
    """The only network path: operator URL plus token, no redirects, bounded read."""
    opener = urllib.request.build_opener(NoRedirect())
    with opener.open(request, timeout=timeout) as resp:
        return resp.status, {k.lower(): v for k, v in resp.headers.items()}, resp.read(65536)


# --- plan and preview --------------------------------------------------------

def load_plan(path: Path) -> Dict[str, Any]:
    doc = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(doc, dict) or doc.get("schema_version") != PLAN_SCHEMA or doc.get("dry_run") is not True:
        raise InputError("expected a dry-run %s plan from scripts/nuri_binding_probe.py" % PLAN_SCHEMA)
    digest = (doc.get("snapshot") or {}).get("findings_sha256")
    if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise InputError("plan has no snapshot findings hash")
    rows = doc.get("bindings")
    if not isinstance(rows, list) or not rows:
        raise InputError("plan has no bindings")
    for row in rows:
        if not isinstance(row, dict) or not isinstance(row.get("requested"), dict):
            raise InputError("plan bindings must be objects with a requested object; "
                             "regenerate the plan with scripts/nuri_binding_probe.py")
    return {"snapshot": digest, "bindings": rows}


def project(plan: Dict[str, Any], allowed: Optional[List[str]], limits: Dict[str, Optional[float]],
            require_requestable: bool = False) -> Dict[str, Any]:
    """Which rows a live run would call, with what request model, and the spend bound."""
    known = {row["binding"] for row in plan["bindings"]}
    for binding in allowed or []:
        if binding not in known:
            raise InputError("--allow-binding %s is not a binding the plan lists" % binding)
    rows = []
    for row in plan["bindings"]:
        requested = row.get("requested") or {}
        catalog_id = requested.get("canonical_id") or ""
        requestable = bool(catalog_id.strip())
        wire_model = requested.get("model") or ""
        authorized = allowed is None or row["binding"] in allowed
        rows.append({
            "binding": row["binding"],
            "endpoint": row.get("endpoint"),
            "request_model": catalog_id or None,
            "requestable": requestable,
            "authorized": authorized,
            "attribution": "exact" if catalog_id == wire_model else "catalog_id_differs",
            "note": "" if requestable else "no catalog id: the router cannot be asked for this binding by name",
        })
    if allowed is not None and require_requestable:
        for row in rows:
            if row["authorized"] and not row["requestable"]:
                raise InputError("--allow-binding %s has no catalog id to request" % row["binding"])
    projected = [dict(r, calls=1) for r in rows if r["authorized"] and r["requestable"]]
    cap = limits["max_calls"]
    calls = len(projected) if cap is None else min(len(projected), int(cap))
    projection = {"bindings": projected, "limits": limits, "snapshot": plan["snapshot"]}
    return {
        "dry_run": True,
        "generated_at": None,
        "projected_calls": calls,
        "cost_bound_usd": limits["max_cost_usd"],
        "max_tokens": MAX_TOKENS,
        "funding": "whatever the router assigns to the operator routing key; this collector cannot pin "
                   "a binding's funding source, only bound spend with --max-cost-usd",
        "bindings": rows,
        "projected": projection["bindings"],
        "preview_sha256": hashlib.sha256(json.dumps(projection, sort_keys=True).encode()).hexdigest(),
    }


def parse_limits(args: argparse.Namespace) -> Dict[str, Optional[float]]:
    limits = {"max_calls": None, "deadline_seconds": None, "max_cost_usd": None}
    for name in limits:
        raw = getattr(args, name)
        if raw is None:
            continue
        try:
            value = float(raw)
        except ValueError:
            raise InputError("--%s must be a number" % name.replace("_", "-"))
        if not math.isfinite(value) or value <= 0 or (name == "max_calls" and not value.is_integer()):
            raise InputError("--%s must be a positive finite number" % name.replace("_", "-"))
        limits[name] = value
    return limits


def base_url(env: Dict[str, str]) -> str:
    raw = env.get("ROUTER_BASE_URL", "").strip()
    parts = urlsplit(raw)
    if parts.scheme not in ("http", "https") or not parts.hostname or parts.path not in ("", "/") \
            or parts.query or parts.fragment or parts.username or parts.password:
        raise InputError("ROUTER_BASE_URL must be an http(s) origin without path, query or credentials")
    if parts.scheme == "http" and parts.hostname not in LOOPBACK:
        raise InputError("plain http is allowed only on loopback; use https")
    return raw.rstrip("/")


# --- live collection ---------------------------------------------------------

def answered(body: bytes) -> bool:
    """Whether the response body holds any non-blank answer text.

    Malformed JSON, a non-object document, a non-list ``choices``, a missing or
    non-dict ``choices[0].message``, non-string text and empty text all read as
    not answered. No exception escapes: a malformed 200 body is a record, not
    an abort.
    """
    try:
        doc = json.loads(body)
        if not isinstance(doc, dict):
            return False
        choices = doc.get("choices")
        if not isinstance(choices, list) or not choices:
            return False
        choice = choices[0]
        if not isinstance(choice, dict):
            return False
        message = choice.get("message")
        if not isinstance(message, dict):
            return False
        return any(isinstance(message.get(k), str) and message[k].strip()
                   for k in ("content", "reasoning", "reasoning_content"))
    except (ValueError, AttributeError, IndexError, KeyError, TypeError):
        return False


def cost_of(headers: Dict[str, str]) -> Optional[float]:
    try:
        value = float(headers.get("x-router-cost-usd", ""))
    except ValueError:
        return None
    return value if math.isfinite(value) and value >= 0 else None


def serve(headers: Dict[str, str]) -> Optional[Dict[str, str]]:
    provider, model = headers.get("x-router-provider", "").strip(), headers.get("x-router-model", "").strip()
    return {"provider": provider, "model": model} if provider and model else None


def probe(url: str, token: str, row: Dict[str, Any], snapshot: str, timeout: float, transport: Transport,
          clock: Callable[[], float], now: Callable[[], str]) -> Tuple[Dict[str, Any], Dict[str, str]]:
    body = json.dumps({"model": row["request_model"], "max_tokens": MAX_TOKENS,
                       "messages": [{"role": "user", "content": PROMPT}]}).encode()
    request = urllib.request.Request(url + PROBE_PATH, data=body, method="POST", headers={
        "Authorization": "Bearer " + token, "Content-Type": "application/json",
        "x-weave-allowed-models": row["request_model"]})
    sample: Dict[str, Any] = {"binding": row["binding"], "snapshot_sha256": snapshot, "error_class": None}
    started = clock()
    try:
        status, headers, payload = transport(request, timeout)
    except urllib.error.HTTPError as error:  # a non-2xx is a result, not a failure of the probe
        status, headers, payload = error.code, {k.lower(): v for k, v in (error.headers or {}).items()}, b""
        error.close()
    except socket.timeout:
        status, headers, payload = 0, {}, b""
        sample["error_class"] = "timeout"
    except OSError:
        status, headers, payload = 0, {}, b""
    sample.update(generated_at=now(), http=status, latency_ms=round((clock() - started) * 1000),
                  served=serve(headers), empty=not answered(payload) if status == 200 else None)
    return sample, headers


def collect(plan: Dict[str, Any], projection: Dict[str, Any], limits: Dict[str, float], url: str, token: str,
            transport: Transport, clock: Callable[[], float], now: Callable[[], str], log) -> Dict[str, Any]:
    rows = projection["projected"]
    started, spent, samples, stop = clock(), 0.0, [], "completed"
    try:
        for row in rows:
            if len(samples) >= int(limits["max_calls"]):
                stop = "max_calls"
                break
            remaining = limits["deadline_seconds"] - (clock() - started)
            if remaining <= 0:
                stop = "deadline"
                break
            sample, headers = probe(url, token, row, plan["snapshot"], min(60.0, remaining), transport, clock, now)
            samples.append(sample)
            log("probe %s http %s" % (sample["binding"], sample["http"]))
            if sample["http"] == 402:
                stop = "payment_required"
                break
            if sample["http"] == 200:
                cost = cost_of(headers)
                if cost is None:
                    stop = "spend_unknown"
                    break
                spent += cost
                if spent >= limits["max_cost_usd"]:
                    stop = "max_cost"
                    break
    except KeyboardInterrupt:
        stop = "cancelled"
        log("interrupted: keeping %d record(s); remaining bindings not called" % len(samples))
    return {"samples": samples, "collection": {
        "stopped_because": stop, "calls": len(samples), "cost_usd": round(spent, 6),
        "max_calls": int(limits["max_calls"]), "deadline_seconds": limits["deadline_seconds"],
        "max_cost_usd": limits["max_cost_usd"], "router": url}}


# --- entry -------------------------------------------------------------------

class Parser(argparse.ArgumentParser):
    def error(self, message: str) -> None:  # type: ignore[override]
        self.print_usage(sys.stderr)
        raise InputError(message)


def build_parser() -> argparse.ArgumentParser:
    parser = Parser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--plan", required=True, help="dry-run plan JSON from scripts/nuri_binding_probe.py")
    parser.add_argument("--allow-binding", action="append", help="binding a live run may call; repeatable")
    parser.add_argument("--max-calls", help="live: maximum probe requests")
    parser.add_argument("--deadline-seconds", help="live: wall-clock budget for the whole run")
    parser.add_argument("--max-cost-usd", help="live: cumulative x-router-cost-usd stop threshold (one call can overshoot it)")
    parser.add_argument("--live", action="store_true", help="call the router (default: offline preview)")
    parser.add_argument("--preview-sha256", help="live: the preview_sha256 of a preview with these arguments")
    parser.add_argument("--generated-at", help="stamp for the records (default: now)")
    parser.add_argument("--json-out", required=True)
    return parser


def run(args: argparse.Namespace, transport: Transport, clock: Callable[[], float], env: Dict[str, str]) -> int:
    plan = load_plan(Path(args.plan).resolve())
    limits = parse_limits(args)
    if args.live and (None in limits.values() or not args.allow_binding):
        raise InputError("live collection needs --allow-binding, --max-calls, --deadline-seconds and --max-cost-usd")
    projection = project(plan, args.allow_binding, limits, require_requestable=args.live)
    out = Path(args.json_out)
    if out.resolve() in {Path(args.plan).resolve()} or same_file(out, Path(args.plan).resolve()):
        raise InputError("use an output path distinct from the plan")
    if args.live:
        url, token = base_url(env), env.get("ROUTER_TOKEN", "").strip()
        if not token:
            raise InputError("ROUTER_TOKEN is empty")
        if args.preview_sha256 != projection["preview_sha256"]:
            raise InputError("--preview-sha256 does not match a preview of these arguments; run the preview first")
        now = (lambda: args.generated_at) if args.generated_at else (lambda: datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))
        report = collect(plan, projection, limits, url, token, transport, clock, now, log)
    else:
        report = dict(projection, generated_at=args.generated_at or datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))
    out.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if args.live:
        log("live: %d call(s), %s USD, stopped: %s" % (report["collection"]["calls"], report["collection"]["cost_usd"],
                                                        report["collection"]["stopped_because"]))
    else:
        bound = report["cost_bound_usd"]
        cost_note = ("cost bound %s USD (a stop threshold, not a hard limit: one call can overshoot it)" % bound
                     if bound is not None else "no cost bound set")
        log("preview: %d projected call(s), %s; rerun with --live and --preview-sha256 %s"
            % (report["projected_calls"], cost_note, report["preview_sha256"]))
    return 0


def main(argv: Optional[Sequence[str]] = None, transport: Transport = http_transport, clock: Callable[[], float] = time.monotonic,
         env: Optional[Dict[str, str]] = None) -> int:
    try:
        return run(build_parser().parse_args(argv), transport, clock, dict(os.environ if env is None else env))
    except (InputError, OSError, ValueError, KeyError, TypeError) as error:
        log(str(error))
        return 1


if __name__ == "__main__":
    sys.exit(main())
