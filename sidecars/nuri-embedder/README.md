# Nuri embedder

CPU sidecar for Apache-2.0 EmbeddingGemma 2 text embeddings. It uses the text backbone from [`onnx-community/embeddinggemma-2-ONNX`](https://huggingface.co/onnx-community/embeddinggemma-2-ONNX), not `embeddinggemma-300m` and not an fp16 export. Every input is prefixed with `task: classification | query: `, capped at 512 model tokens, Matryoshka-sliced to 512 or 256 dimensions, and L2-renormalized after slicing.

The default release is pinned to revision `daa72c51243991dfcaf9f9137d2c573d8f7790c0` and uses `onnx/model_quantized.onnx`, the fastest measured variant. Model files download on first startup into `NURI_EMBED_MODEL_DIR`; no weights are included in this repository or Docker image.

## Run

```sh
docker build -f sidecars/nuri-embedder/Dockerfile -t nuri-embedder .
docker run --rm -p 8091:8091 -v nuri-embed-models:/models nuri-embedder
```

The named `/models` volume preserves weights across rebuilds. Startup downloads about 330 MiB for the quantized model, its external data, and tokenizer. `GET /livez` reports process liveness; `GET /readyz` becomes ready only after the tokenizer and ONNX session load.

```sh
curl -s http://localhost:8091/embed \
  -H 'content-type: application/json' \
  -d '{"text":"route this request","messages":[{"role":"user","content":"earlier context"}],"dim":512}'
```

Response fields are `embedding`, `dim`, `model`, `latency_ms`, and `cached`. The cache holds 4096 normalized-text SHA-256 keys by default and stores native-width vectors, so either output dimension can reuse one inference.

## Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `PORT` | `8091` | HTTP listen port |
| `NURI_EMBEDDER_MODE` | `onnx` | `onnx` for inference; `hash` for deterministic tests |
| `NURI_EMBED_DIM` | `512` | Default output dimension: `512` or `256` |
| `NURI_EMBED_CACHE_SIZE` | `4096` | Maximum cached normalized texts |
| `NURI_EMBED_MODEL_DIR` | `/models/embeddinggemma-2` | Persistent model directory |
| `NURI_EMBED_MODEL_FILENAME` | `onnx/model_quantized.onnx` | Text backbone: quantized, q4, or fp32 |
| `NURI_EMBED_MODEL_REVISION` | pinned commit above | Hugging Face release revision |
| `NURI_EMBED_ONNX_SHA256` | unset | Required SHA-256 for the small ONNX graph file |
| `NURI_EMBED_THREADS` | logical CPU count | ONNX Runtime CPU worker threads |

The quantized graph's pinned SHA-256 is `d06edd601f851c633a2519304cbeb8dc6170d7ceb61b436625c17fb9b6e74953`. Setting the digest variable enables fail-closed release verification.

`hash` mode is only a zero-download, deterministic contract-test fallback; its vectors have no semantic model quality. It still exercises prefixing, cache keys, Matryoshka dimensions, normalization, and HTTP behavior.

## Test

Use Python 3.12 and keep the environment outside the repository:

```sh
uv venv --python 3.12 /tmp/nuri-embed-bench
uv pip install --python /tmp/nuri-embed-bench/bin/python \
  'fastapi>=0.115,<1' 'uvicorn>=0.34,<1' 'onnxruntime>=1.20,<2' \
  'tokenizers>=0.21,<1' 'numpy>=2,<3' 'huggingface_hub>=0.27,<1' \
  'httpx>=0.28,<1' 'pytest>=8,<10'
NURI_EMBEDDER_MODE=hash /tmp/nuri-embed-bench/bin/python \
  -m pytest sidecars/nuri-embedder/tests -q
```

## CPU benchmark

Measured on an Apple M4 (10 logical CPUs, 16 GiB, arm64 macOS), Python 3.12.10, ONNX Runtime 1.32.0, CPUExecutionProvider with 10 threads. A five-run selection pass at 128 tokens measured q4 p50 476.675 ms and quantized p50 230.516 ms; quantized was therefore benchmarked in full. Fp32 was inspected but not downloaded because both quantized variants worked.

Each point below uses 50 unique prompts at the exact total token length, including the mandatory prefix and special tokens. Measurements cover the actual embedder path: windowing, tokenization, cache-key hashing, ONNX inference, slicing, and L2 normalization. Five warmups preceded the runs. A one-entry LRU and unique prompts prevented cache hits. Percentiles use NumPy linear interpolation; latency excludes model download and session creation.

| Output dims | Input tokens | p50 ms | p95 ms | p99 ms | Peak RSS MiB |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 512 | 32 | 91.100 | 131.490 | 143.121 | 762.4 |
| 512 | 128 | 142.705 | 232.848 | 273.128 | 762.4 |
| 512 | 256 | 203.808 | 286.431 | 339.186 | 762.4 |
| 512 | 512 | 380.665 | 506.377 | 614.097 | 762.4 |
| 256 | 32 | 101.433 | 163.647 | 239.794 | 762.4 |
| 256 | 128 | 145.528 | 242.888 | 266.329 | 762.4 |
| 256 | 256 | 213.351 | 307.613 | 323.508 | 762.4 |
| 256 | 512 | 360.026 | 513.693 | 649.374 | 762.4 |

A separate real ONNX HTTP check made 100 cached 512-dimensional requests: p50 0.0312 ms, p95 0.0589 ms, maximum 0.2332 ms. All returned `cached: true`; the 512-dimensional L2 norm was 1.000000004.

### Inspected release files

| Text-backbone variant | ONNX graph bytes | External data bytes |
| --- | ---: | ---: |
| `onnx/model_q4.onnx` | 490,742 | 174,028,800 |
| `onnx/model_quantized.onnx` | 495,165 | 313,724,928 |
| `onnx/model.onnx` | 421,421 | 1,084,170,240 |

`tokenizer.json` is 32,170,510 bytes. Audio, vision, q4f16, and fp16 exports were excluded.
