FROM python:3.12-slim

ENV PYTHONUNBUFFERED=1 \
    HF_HUB_DISABLE_TELEMETRY=1 \
    HF_HOME=/models/.hf-cache \
    HOME=/models \
    TOKENIZERS_PARALLELISM=false \
    NURI_EMBEDDER_MODEL_DIR=/models \
    NURI_EMBEDDER_MODE=onnx \
    PORT=8091
WORKDIR /app
COPY sidecars/nuri-embedder/pyproject.toml ./
COPY sidecars/nuri-embedder/app.py sidecars/nuri-embedder/contract.py ./
COPY sidecars/nuri-embedder/embedder.py sidecars/nuri-embedder/window.py ./
RUN pip install --no-cache-dir . \
    && useradd --system --no-create-home --shell /usr/sbin/nologin sidecar \
    && mkdir -p /models \
    && chown sidecar:sidecar /models
VOLUME ["/models"]
USER sidecar
EXPOSE 8091
HEALTHCHECK --interval=30s --timeout=5s --retries=3 \
  CMD python -c "import os,urllib.request; urllib.request.urlopen('http://127.0.0.1:'+os.getenv('PORT','8091')+'/livez', timeout=3)" || exit 1
CMD ["sh", "-c", "exec python -m uvicorn app:app --host 0.0.0.0 --port ${PORT}"]
