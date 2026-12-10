"""Minimal HTTP surface for the Nuri embedding sidecar."""

from __future__ import annotations

import asyncio
import os
from typing import Literal

from fastapi import FastAPI, HTTPException
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict
from starlette.concurrency import run_in_threadpool

from embedder import MODEL_NAME, EmbeddingGemmaEmbedder


class Message(BaseModel):
    model_config = ConfigDict(extra="ignore")

    role: str
    content: str


class EmbedRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    text: str = ""
    messages: list[Message] = []
    dim: Literal[256, 512] | None = None


def create_app(embedder: EmbeddingGemmaEmbedder | None = None) -> FastAPI:
    app = FastAPI(title="Nuri Embedder")
    app.state.embedder = embedder
    initialization_lock = asyncio.Lock()

    async def get_embedder() -> EmbeddingGemmaEmbedder:
        if app.state.embedder is None:
            async with initialization_lock:
                if app.state.embedder is None:
                    app.state.embedder = await run_in_threadpool(
                        EmbeddingGemmaEmbedder
                    )
        return app.state.embedder

    @app.get("/livez")
    async def livez() -> dict[str, str]:
        return {"status": "ok"}

    @app.get("/readyz")
    async def readyz() -> JSONResponse:
        try:
            engine = await get_embedder()
        except Exception:
            return JSONResponse({"status": "not_ready"}, status_code=503)
        return JSONResponse(
            {"status": "ready", "mode": engine.mode, "dim": engine.dim}
        )

    @app.post("/embed")
    async def embed(request: EmbedRequest) -> dict[str, object]:
        if not request.text.strip() and not any(
            message.role == "user" and message.content.strip()
            for message in request.messages
        ):
            raise HTTPException(422, "text must not be empty")
        try:
            engine = await get_embedder()
        except Exception:
            raise HTTPException(503, "embedder unavailable") from None
        messages = [message.model_dump() for message in request.messages]
        try:
            result = await run_in_threadpool(
                engine.embed,
                request.text,
                messages,
                request.dim,
            )
        except ValueError as error:
            raise HTTPException(422, str(error)) from None
        except Exception:
            raise HTTPException(503, "embedding failed") from None
        return {
            "embedding": result.embedding.tolist(),
            "dim": len(result.embedding),
            "model": MODEL_NAME,
            "latency_ms": round(result.latency_ms, 3),
            "cached": result.cached,
        }

    return app


app = create_app()


def main() -> None:
    import uvicorn

    uvicorn.run(app, host="0.0.0.0", port=int(os.getenv("PORT", "8091")))


if __name__ == "__main__":
    main()
