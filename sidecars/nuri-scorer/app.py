"""FastAPI implementation of Weave's policy_router_v1 sidecar contract."""

from __future__ import annotations

import os
from contextlib import asynccontextmanager
from dataclasses import asdict
from pathlib import Path
from typing import Any, Mapping

import httpx
from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse

from artifacts import load_artifact
from capability_table import (
    load_capability_table,
    load_routing_prefs,
    routing_prefs_payload,
)
from scorer import NuriScorer, _variants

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


def create_app(
    *,
    artifact_root: str | Path | None = None,
    artifact_version: str | None = None,
    capability_path: str | Path | None = None,
) -> FastAPI:
    @asynccontextmanager
    async def lifespan(application: FastAPI):
        client = httpx.AsyncClient(
            limits=httpx.Limits(max_connections=32, max_keepalive_connections=16)
        )
        service = None
        try:
            artifact = load_artifact(artifact_root, artifact_version)
            cap_file = capability_path or os.environ.get("NURI_CAPABILITY_TABLE") or None
            table = load_capability_table(cap_file)
            _variants()  # fail closed at startup when the capability contract is unusable
            service = NuriScorer(
                artifact,
                table=table,
                http_client=client,
                routing=load_routing_prefs(cap_file),
            )
            application.state.scorer = service
            application.state.capability_path = cap_file
            application.state.capability_mtime = os.path.getmtime(cap_file) if cap_file and os.path.exists(cap_file) else None
            application.state.startup_error = None
        except Exception as exc:
            application.state.scorer = None
            application.state.startup_error = f"{type(exc).__name__}: {exc}"
        try:
            yield
        finally:
            if service is not None:
                service.close()
            await client.aclose()

    application = FastAPI(title="Nuri difficulty scorer", lifespan=lifespan)

    def scorer() -> NuriScorer | None:
        return getattr(application.state, "scorer", None)

    @application.get("/livez")
    async def livez() -> dict[str, str]:
        return {"status": "ok"}

    def maybe_reload_table(service: NuriScorer) -> None:
        cap_file = getattr(application.state, "capability_path", None)
        if not cap_file:
            return
        try:
            mtime = os.path.getmtime(cap_file)
            if mtime != getattr(application.state, "capability_mtime", None):
                table = load_capability_table(cap_file)
                routing = load_routing_prefs(cap_file)
                service.table = table
                service.routing = routing
                application.state.capability_mtime = mtime
        except Exception:
            pass  # Keep last known-good pool and preferences on transient edit or typo.

    @application.get("/readyz")
    async def readyz() -> JSONResponse:
        service = scorer()
        if service is None:
            return JSONResponse(
                {
                    "status": "unavailable",
                    "error": getattr(application.state, "startup_error", "not ready"),
                },
                status_code=503,
            )
        maybe_reload_table(service)
        return JSONResponse(
            {
                "status": "ok",
                "artifact_id": service.artifact.artifact_id,
                "policy_sha256": service.artifact.policy_sha256,
                "active_models": sorted(
                    model
                    for model, capability in service.table.items()
                    if capability.overall_win_rate != 0.0
                ),
                "routing_preferences": routing_prefs_payload(service.routing),
                **service.routing_stats(),
            }
        )

    @application.get("/capabilities")
    async def capabilities() -> dict[str, Any]:
        return dict(CAPABILITIES)

    @application.post("/route")
    async def route(request: Request) -> JSONResponse:
        service = scorer()
        if service is None:
            return JSONResponse({"error": "policy artifact not loaded"}, status_code=503)
        maybe_reload_table(service)
        try:
            payload = await request.json()
        except Exception:
            return JSONResponse({"error": "invalid JSON request"}, status_code=400)
        if not isinstance(payload, Mapping):
            return JSONResponse({"error": "route request must be an object"}, status_code=400)
        schema = payload.get("schema_version") or "policy_router_v1"
        if schema != "policy_router_v1":
            return JSONResponse(
                {"error": f"unsupported route schema {schema}"}, status_code=400
            )
        requested_sha = str(payload.get("artifact_sha256") or "").strip().lower()
        if requested_sha and requested_sha != service.artifact.model_sha256:
            return JSONResponse({"error": "unknown artifact_sha256"}, status_code=404)
        try:
            outcome = await service.route(payload)
        except ValueError as exc:
            return JSONResponse({"error": str(exc)}, status_code=400)
        decision = outcome.decision
        response = {
            "schema_version": "policy_router_v1",
            "route_id": str(payload.get("route_id") or ""),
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
            "complexity_label": decision.policy_label,
            "policy_route_key": f"nuri:{decision.policy_label}",
            "propensity": 1.0,
            "policy_artifact_id": service.artifact.artifact_id,
            "policy_artifact_sha256": service.artifact.model_sha256,
            "policy_sha256": service.artifact.policy_sha256,
            "timings": {
                "route_ms": outcome.route_ms,
                "select_ms": outcome.select_ms,
                "embed_ms": outcome.embed_ms,
            },
        }
        if payload.get("debug_enabled"):
            response["debug"] = {
                "difficulty": decision.difficulty,
                "domain": decision.domain,
                "quality_score": decision.quality_score,
                "estimated_cost_usd": decision.estimated_cost_usd,
                "embedder": outcome.embedder_status,
                "stage1": asdict(outcome.stage1),
            }
        return JSONResponse(response)

    @application.post("/outcome")
    @application.post("/feedback")
    async def accept_offline_only() -> JSONResponse:
        return JSONResponse({"accepted": True}, status_code=202)

    return application


app = create_app()


if __name__ == "__main__":
    import uvicorn

    uvicorn.run(app, host="0.0.0.0", port=int(os.environ.get("PORT", "8090")))
