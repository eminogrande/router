"""Text-only EmbeddingGemma 2 ONNX inference with a deterministic test mode."""

from __future__ import annotations

import hashlib
import os
import time
from collections import OrderedDict
from collections.abc import Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from threading import Lock
from typing import Final, Literal

import numpy as np

from contract import verify_release
from window import MAX_WINDOW_TOKENS, PREFIX, build_window, normalize_text

MODEL_REPOSITORY: Final = "onnx-community/embeddinggemma-2-ONNX"
MODEL_NAME: Final = "google/embeddinggemma-2"
NATIVE_DIM: Final = 768
SUPPORTED_DIMS: Final = frozenset({256, 512})
_VARIANT_FILES: Final = {
    "q4": "model_q4.onnx",
    "quantized": "model_quantized.onnx",
    "fp32": "model.onnx",
}


@dataclass(frozen=True, slots=True)
class EmbeddingResult:
    embedding: np.ndarray
    cached: bool
    latency_ms: float


class EmbeddingGemmaEmbedder:
    """Embed bounded windows, cache native vectors, and project on each request."""

    def __init__(
        self,
        *,
        mode: Literal["hash", "onnx"] | None = None,
        dim: int | None = None,
        cache_entries: int | None = None,
        model_dir: str | Path | None = None,
        variant: str | None = None,
        revision: str | None = None,
        threads: int | None = None,
    ) -> None:
        self.mode = mode or os.getenv("NURI_EMBEDDER_MODE", "onnx")
        if self.mode not in {"hash", "onnx"}:
            raise ValueError("NURI_EMBEDDER_MODE must be 'hash' or 'onnx'")
        self.dim = self._integer(dim, "NURI_EMBED_DIM", 512)
        if self.dim not in SUPPORTED_DIMS:
            raise ValueError("NURI_EMBED_DIM must be 256 or 512")
        self.cache_entries = self._integer(
            cache_entries, "NURI_EMBED_CACHE_ENTRIES", 4096
        )
        if self.cache_entries < 0:
            raise ValueError("NURI_EMBED_CACHE_ENTRIES cannot be negative")
        self.variant = variant or os.getenv("NURI_EMBEDDER_VARIANT", "quantized")
        if self.variant not in _VARIANT_FILES:
            raise ValueError("NURI_EMBEDDER_VARIANT must be q4, quantized, or fp32")
        self._cache: OrderedDict[bytes, np.ndarray] = OrderedDict()
        self._cache_lock = Lock()
        self._tokenizer = None
        self._session = None
        if self.mode == "onnx":
            self._load_onnx(model_dir, revision, threads)

    @staticmethod
    def _integer(value: int | None, env_name: str, default: int) -> int:
        if value is not None:
            return int(value)
        raw = os.getenv(env_name)
        return default if raw is None else int(raw)

    def _load_onnx(
        self,
        model_dir: str | Path | None,
        revision: str | None,
        threads: int | None,
    ) -> None:
        import onnxruntime as ort
        from tokenizers import Tokenizer

        root = Path(model_dir or os.getenv("NURI_EMBEDDER_MODEL_DIR", "/models"))
        filename = _VARIANT_FILES[self.variant]
        model_path = root / "onnx" / filename
        data_path = root / "onnx" / f"{filename}_data"
        tokenizer_path = root / "tokenizer.json"
        if not all(path.is_file() for path in (model_path, data_path, tokenizer_path)):
            from huggingface_hub import snapshot_download

            snapshot_download(
                repo_id=MODEL_REPOSITORY,
                revision=revision or os.getenv("NURI_EMBEDDER_REVISION") or None,
                allow_patterns=[
                    f"onnx/{filename}",
                    f"onnx/{filename}_data",
                    "tokenizer.json",
                ],
                local_dir=str(root),
            )
        verify_release(model_path)
        self._tokenizer = Tokenizer.from_file(str(tokenizer_path))
        self._tokenizer.enable_truncation(max_length=MAX_WINDOW_TOKENS)
        options = ort.SessionOptions()
        options.intra_op_num_threads = self._integer(
            threads, "NURI_EMBEDDER_THREADS", 0
        )
        if options.intra_op_num_threads < 0:
            raise ValueError("NURI_EMBEDDER_THREADS cannot be negative")
        options.inter_op_num_threads = 1
        self._session = ort.InferenceSession(
            str(model_path),
            sess_options=options,
            providers=["CPUExecutionProvider"],
        )

    @staticmethod
    def _normalize(vector: np.ndarray) -> np.ndarray:
        array = np.asarray(vector, dtype=np.float32).reshape(-1)
        norm = float(np.linalg.norm(array.astype(np.float64)))
        if not np.isfinite(norm) or norm == 0.0:
            raise ValueError("model returned a non-finite or zero embedding")
        return array / norm

    @staticmethod
    def _hash_projection(text: str) -> np.ndarray:
        payload = hashlib.shake_256(text.encode("utf-8")).digest(NATIVE_DIM * 2)
        integers = np.frombuffer(payload, dtype="<u2")
        vector = (integers.astype(np.float32) - 32767.5) / 32767.5
        return EmbeddingGemmaEmbedder._normalize(vector)

    def _infer(self, prefixed_text: str) -> np.ndarray:
        if self.mode == "hash":
            return self._hash_projection(prefixed_text)
        if self._session is None or self._tokenizer is None:
            raise RuntimeError("ONNX embedder is not initialized")
        encoded = self._tokenizer.encode(prefixed_text, add_special_tokens=True)
        if len(encoded.ids) > MAX_WINDOW_TOKENS:
            raise ValueError("embedding window exceeds 512 tokens")
        empty_media = np.empty((0, 512), dtype=np.float32)
        feeds = {
            "input_ids": np.asarray([encoded.ids], dtype=np.int64),
            "attention_mask": np.asarray([encoded.attention_mask], dtype=np.int64),
            "image_features": empty_media,
            "video_features": empty_media,
            "audio_features": empty_media,
        }
        output = self._session.run(["sentence_embedding"], feeds)[0]
        vector = np.asarray(output, dtype=np.float32).reshape(-1)
        if vector.size != NATIVE_DIM:
            raise ValueError("model returned an unexpected embedding dimension")
        return self._normalize(vector)

    def _project(self, native: np.ndarray, dim: int) -> np.ndarray:
        return self._normalize(native[:dim].copy())

    def embed(
        self,
        latest_user_text: str,
        conversation_messages: Sequence[Mapping[str, object]] | None = None,
        dim: int | None = None,
    ) -> EmbeddingResult:
        started = time.perf_counter()
        output_dim = self.dim if dim is None else dim
        if output_dim not in SUPPORTED_DIMS:
            raise ValueError("embedding dimension must be 256 or 512")
        window = build_window(
            latest_user_text,
            conversation_messages or [],
            tokenizer=self._tokenizer,
        )
        normalized_window = normalize_text(window)
        cache_key = hashlib.sha256(normalized_window.encode("utf-8")).digest()
        cached = False
        native: np.ndarray | None = None
        if self.cache_entries:
            with self._cache_lock:
                native = self._cache.get(cache_key)
                if native is not None:
                    self._cache.move_to_end(cache_key)
                    cached = True
        if native is None:
            native = self._normalize(self._infer(PREFIX + normalized_window))
            native.setflags(write=False)
            if self.cache_entries:
                with self._cache_lock:
                    existing = self._cache.get(cache_key)
                    if existing is not None:
                        native = existing
                    else:
                        self._cache[cache_key] = native
                        self._cache.move_to_end(cache_key)
                        if len(self._cache) > self.cache_entries:
                            self._cache.popitem(last=False)
        projected = self._project(native, output_dim)
        elapsed_ms = (time.perf_counter() - started) * 1000
        return EmbeddingResult(projected, cached, elapsed_ms)

    @property
    def cache_size(self) -> int:
        with self._cache_lock:
            return len(self._cache)
