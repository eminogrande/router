#!/usr/bin/env python3
"""Offline bridge around the real Nuri candidate scorer.

The Go cross-layer test starts this process on loopback. It supplies only the
classifier difficulty fixture; candidate normalization, pool lookup, domain
classification and ranking all run through the production scorer modules.
Heavy sidecar dependencies are stubbed because this bridge never embeds or
serves the XGBoost artifact.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
import threading
import time
import types
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(ROOT / "sidecars" / "nuri-scorer"))
sys.path.insert(0, str(ROOT / "scripts"))

# score_candidates and its table loader are dependency-free. Their modules
# import these packages for the embedding/artifact paths this bridge does not
# execute, so empty modules keep the test runnable with a stock Python.
for module in ("numpy", "httpx", "xgboost"):
    sys.modules[module] = types.ModuleType(module)
yaml = types.ModuleType("yaml")
yaml.safe_load = lambda stream: json.load(stream)
sys.modules["yaml"] = yaml

import nuri_model_lifecycle as lifecycle  # noqa: E402
from capability_table import load_capability_table, load_routing_prefs  # noqa: E402
from scorer import classify_task_domain, score_candidates  # noqa: E402
from stage1 import extract_stage1  # noqa: E402

CAPABILITIES = {
    "schema_version": "policy_router_v1",
    "reports_outcomes": True,
    "reports_feedback": True,
    "honors_preferred_models": True,
    "honors_quality_price_bias": True,
    "supports_debug_route_detail": True,
    "supports_preview": False,
    "supports_routing_distribution": False,
    "supports_shadow": False,
    "reports_ranked_fallback": False,
    "honors_cluster_model_lists": False,
    "authoritative_per_turn_selection": False,
}


class State:
    def __init__(self, table_path: Path) -> None:
        payload = json.loads(table_path.read_text(encoding="utf-8"))
        self.table = load_capability_table(table_path)
        self.routing = load_routing_prefs(table_path)
        self.tasks = payload.get("tasks") or {}
        self.policy_sha256 = hashlib.sha256(table_path.read_bytes()).hexdigest()
        self.lock = threading.Lock()
        self.exchanges: list[dict[str, Any]] = []

    def record(self, request: dict[str, Any], response: dict[str, Any]) -> None:
        with self.lock:
            self.exchanges.append({"request": request, "response": response})

    def snapshot(self) -> list[dict[str, Any]]:
        with self.lock:
            return list(self.exchanges)


def difficulty_for(state: State, request: dict[str, Any]) -> float:
    text = str(request.get("latest_user_text") or request.get("prompt_text") or "")
    if text not in state.tasks:
        raise ValueError(f"no classifier difficulty fixture for {text!r}")
    return float(state.tasks[text])


def route(state: State, request: dict[str, Any]) -> dict[str, Any]:
    started = time.perf_counter()
    features = extract_stage1(request)
    difficulty = difficulty_for(state, request)
    select_started = time.perf_counter()
    decision = score_candidates(
        difficulty,
        features,
        request.get("candidates") or [],
        table=state.table,
        reason="nuri_cross_layer_fixture",
        task_domain=classify_task_domain(request, features),
        routing=state.routing,
    )
    selected = time.perf_counter()
    response = {
        "schema_version": "policy_router_v1",
        "route_id": str(request.get("route_id") or ""),
        "selected_arm_id": decision.selected_arm_id,
        "selected_roster_id": decision.selected_roster_id,
        "selected_provider": decision.provider,
        "model": decision.model,
        "effort": decision.effort,
        "score": decision.score,
        "chosen_score": decision.score,
        "candidate_scores": decision.candidate_scores,
        "score_kind": "nuri_candidate_utility",
        "reason": decision.reason,
        "policy_label": decision.policy_label,
        "policy_route_key": f"nuri:{decision.policy_label}",
        "propensity": 1.0,
        "policy_artifact_id": "new-model-auto-fixture",
        "policy_artifact_sha256": state.policy_sha256,
        "policy_sha256": state.policy_sha256,
        "timings": {
            "route_ms": (selected - started) * 1000,
            "select_ms": (selected - select_started) * 1000,
            "embed_ms": 0.0,
        },
        "debug": {
            "difficulty": decision.difficulty,
            "domain": decision.domain,
            "quality_score": decision.quality_score,
            "estimated_cost_usd": decision.estimated_cost_usd,
            "embedder": "fixture",
        },
    }
    return response


def discovery(payload: dict[str, Any]) -> dict[str, Any]:
    offered = payload.get("offered") or []
    advertised = [str(entry.get("id") or "") for entry in offered]
    identities = lifecycle.Identities(advertised, [])
    return {
        "models": [
            {
                "provider": str(entry.get("provider") or ""),
                "advertised_id": str(entry.get("id") or ""),
                "catalog_id": lifecycle.new_model_id(
                    str(entry.get("id") or ""), str(entry.get("provider") or "")
                ),
                "identity_key": identities.key(
                    str(entry.get("id") or ""), str(entry.get("provider") or "")
                ),
            }
            for entry in offered
        ]
    }


def handler(state: State) -> type[BaseHTTPRequestHandler]:
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, _format: str, *_args: Any) -> None:
            return

        def send_json(self, status: int, payload: Any) -> None:
            raw = json.dumps(payload).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def read_json(self) -> dict[str, Any]:
            length = int(self.headers.get("Content-Length") or 0)
            payload = json.loads(self.rfile.read(length) or b"{}")
            if not isinstance(payload, dict):
                raise ValueError("request must be an object")
            return payload

        def do_GET(self) -> None:  # noqa: N802
            if self.path == "/capabilities":
                self.send_json(200, CAPABILITIES)
                return
            if self.path == "/readyz":
                self.send_json(200, {"status": "ok"})
                return
            if self.path == "/requests":
                self.send_json(200, {"exchanges": state.snapshot()})
                return
            self.send_json(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            try:
                payload = self.read_json()
                if self.path == "/route":
                    response = route(state, payload)
                    state.record(payload, response)
                    self.send_json(200, response)
                    return
                if self.path == "/discovery":
                    self.send_json(200, discovery(payload))
                    return
                if self.path in {"/outcome", "/feedback"}:
                    self.send_json(202, {"accepted": True})
                    return
                self.send_json(404, {"error": "not found"})
            except (KeyError, TypeError, ValueError) as error:
                self.send_json(400, {"error": str(error)})

    return Handler


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--table", required=True)
    args = parser.parse_args()
    state = State(Path(args.table).resolve())
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler(state))
    print(f"listening http://{server.server_address[0]}:{server.server_address[1]}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        return 0
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
