from __future__ import annotations

import hashlib
from dataclasses import dataclass
from unittest.mock import Mock

import numpy as np
import pytest
from fastapi.testclient import TestClient

from app import create_app
from contract import verify_release
from embedder import EmbeddingGemmaEmbedder
from window import MAX_WINDOW_TOKENS, PREFIX, build_window


@dataclass
class Encoding:
    ids: list[str]
    attention_mask: list[int]


class WhitespaceTokenizer:
    def encode(self, text: str, add_special_tokens: bool = True) -> Encoding:
        ids = text.split()
        if add_special_tokens:
            ids = ["<bos>", *ids, "<eos>"]
        return Encoding(ids, [1] * len(ids))

    def decode(self, ids: list[str], skip_special_tokens: bool = True) -> str:
        if skip_special_tokens:
            ids = [item for item in ids if item not in {"<bos>", "<eos>"}]
        return " ".join(ids)


def test_window_caps_prefixed_tokens_and_retains_recent_context() -> None:
    tokenizer = WhitespaceTokenizer()
    latest = " ".join(f"latest-{index}" for index in range(2_000))
    messages = [
        {"role": "user", "content": "earlier question " * 100},
        {"role": "assistant", "content": "earlier answer " * 100},
        {"role": "user", "content": latest},
    ]
    window = build_window(latest, messages, tokenizer)
    encoded = tokenizer.encode(PREFIX + window)
    assert len(encoded.ids) <= MAX_WINDOW_TOKENS
    assert window.startswith("Latest user: latest-0")
    assert "Recent turns:" in window


def test_window_uses_latest_user_message_when_text_is_empty() -> None:
    window = build_window(
        "",
        [{"role": "user", "content": "  hello\n world  "}],
        WhitespaceTokenizer(),
    )
    assert window == "hello world"


def test_prefix_is_always_prepended(monkeypatch: pytest.MonkeyPatch) -> None:
    engine = EmbeddingGemmaEmbedder(mode="hash")
    inference = Mock(return_value=np.ones(768, dtype=np.float32))
    monkeypatch.setattr(engine, "_infer", inference)
    engine.embed("route this request")
    assert inference.call_args.args[0] == PREFIX + "route this request"


@pytest.mark.parametrize("dim", [512, 256])
def test_matryoshka_projection_is_l2_normalized(dim: int) -> None:
    engine = EmbeddingGemmaEmbedder(mode="hash")
    result = engine.embed("a deterministic test prompt", dim=dim)
    assert result.embedding.shape == (dim,)
    assert np.isclose(np.linalg.norm(result.embedding), 1.0, atol=1e-6)


def test_lru_cache_normalizes_text_and_reuses_native_vector_across_dims(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    engine = EmbeddingGemmaEmbedder(mode="hash", cache_entries=2)
    inference = Mock(wraps=engine._infer)
    monkeypatch.setattr(engine, "_infer", inference)
    first = engine.embed("hello   world", dim=512)
    second = engine.embed(" hello\nworld ", dim=256)
    assert not first.cached
    assert second.cached
    assert inference.call_count == 1
    assert engine.cache_size == 1
    assert second.latency_ms < 1.0


def test_lru_evicts_oldest_entry() -> None:
    engine = EmbeddingGemmaEmbedder(mode="hash", cache_entries=1)
    engine.embed("first")
    engine.embed("second")
    assert engine.cache_size == 1
    assert not engine.embed("first").cached


def test_release_digest_verification(tmp_path, monkeypatch: pytest.MonkeyPatch) -> None:
    model = tmp_path / "model.onnx"
    model.write_bytes(b"synthetic onnx graph")
    digest = hashlib.sha256(model.read_bytes()).hexdigest()
    monkeypatch.setenv("NURI_EMBEDDER_ONNX_SHA256", digest)
    assert verify_release(model) == digest
    monkeypatch.setenv("NURI_EMBEDDER_ONNX_SHA256", "0" * 64)
    with pytest.raises(ValueError, match="does not match"):
        verify_release(model)


def test_fp16_variant_is_rejected_before_download() -> None:
    with pytest.raises(ValueError, match="q4, quantized, or fp32"):
        EmbeddingGemmaEmbedder(mode="onnx", variant="fp16")


def test_http_health_and_embed_contract() -> None:
    engine = EmbeddingGemmaEmbedder(mode="hash")
    with TestClient(create_app(engine)) as client:
        live = client.get("/livez")
        assert live.status_code == 200
        assert live.json() == {"status": "ok"}
        ready = client.get("/readyz")
        assert ready.status_code == 200
        assert ready.json()["mode"] == "hash"

        request = {
            "text": "classify this turn",
            "messages": [{"role": "assistant", "content": "prior context"}],
            "dim": 512,
        }
        response = client.post("/embed", json=request)
        assert response.status_code == 200
        body = response.json()
        assert body["dim"] == 512
        assert len(body["embedding"]) == 512
        assert body["model"] == "google/embeddinggemma-2"
        assert body["cached"] is False
        assert body["latency_ms"] >= 0
        assert np.isclose(np.linalg.norm(body["embedding"]), 1.0, atol=1e-5)

        cached = client.post("/embed", json=request)
        assert cached.status_code == 200
        assert cached.json()["cached"] is True
        assert client.post("/embed", json={**request, "dim": 128}).status_code == 422
        assert client.post("/embed", json={"text": "", "messages": []}).status_code == 422
