FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    OMP_NUM_THREADS=1 \
    OPENBLAS_NUM_THREADS=1 \
    PORT=8090

WORKDIR /app
RUN pip install --no-cache-dir \
    "fastapi>=0.115,<1" \
    "uvicorn>=0.32,<1" \
    "xgboost==3.4.1" \
    "scikit-learn>=1.5,<2" \
    "numpy>=1.26,<3" \
    "httpx>=0.27,<1" \
    "PyYAML>=6,<7"

COPY . /app
RUN useradd --uid 10001 --create-home nuri && chown -R nuri:nuri /app
USER nuri
EXPOSE 8090
HEALTHCHECK --interval=10s --timeout=2s --retries=3 \
  CMD python -c "import os,urllib.request; urllib.request.urlopen('http://127.0.0.1:'+os.environ.get('PORT','8090')+'/livez', timeout=1)"
CMD ["sh", "-c", "exec uvicorn app:app --host 0.0.0.0 --port ${PORT:-8090}"]
