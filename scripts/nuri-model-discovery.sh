#!/usr/bin/env bash
# Nuri model discovery check.
#
# Runs the read-only /model-discovery binary inside the running server
# container. The binary asks the router for every configured provider's
# advertised model list through the internal service token, compares it with
# the catalog, writes /opt/nuri-router/reports/model-discovery-YYYY-MM-DD.md
# and files at most two fork issues in eminogrande/router (one for models
# offered without a catalog binding, one for bindings the providers no longer
# offer). A repeat run updates the same issues instead of filing new ones.
# Never prints a token and never writes the catalog or the pool.
#
# Env:
#   NURI_ROOT              repo root on the host (default /opt/nuri-router)
#   NURI_REPORTS_DIR       report directory (default $NURI_ROOT/reports)
#   NURI_SERVER_CONTAINER  server container (default nuri-router-server-1)
#   NURI_DISCOVERY_REPO    GitHub repo for issues (default eminogrande/router; empty disables)
#   NURI_DISCOVERY_PROVIDERS comma-separated providers to check (default: every configured provider)
#   GITHUB_TOKEN           token for issue filing; without it only the report is written
#   NURI_GITHUB_TOKEN_FILE root-only token file used when GITHUB_TOKEN is unset
#                          (default /root/.nuri-github-token)
# The router's own ROUTER_INTERNAL_SERVICE_TOKEN is inherited from the
# container environment; without it the router registers no internal routes and
# the check reports that it cannot ask the router.
set -uo pipefail

ROOT=${NURI_ROOT:-/opt/nuri-router}
REPORTS=${NURI_REPORTS_DIR:-$ROOT/reports}
CONTAINER=${NURI_SERVER_CONTAINER:-nuri-router-server-1}
REPO=${NURI_DISCOVERY_REPO:-eminogrande/router}
PROVIDERS=${NURI_DISCOVERY_PROVIDERS:-}
TOKEN_FILE=${NURI_GITHUB_TOKEN_FILE:-/root/.nuri-github-token}
DATE=$(date -u +%F)
REPORT="$REPORTS/model-discovery-$DATE.md"

mkdir -p "$REPORTS"

if [ -z "${GITHUB_TOKEN:-}" ] && [ -r "$TOKEN_FILE" ]; then
    GITHUB_TOKEN=$(tr -d '\n' <"$TOKEN_FILE")
fi

if ! docker inspect "$CONTAINER" >/dev/null 2>&1; then
    echo "nuri-model-discovery: container $CONTAINER not running" >&2
    exit 1
fi

ARGS=(--out - --router-url http://127.0.0.1:8080 --github-repo "$REPO")
if [ -n "$PROVIDERS" ]; then
    ARGS+=(--providers "$PROVIDERS")
fi

if [ -n "${GITHUB_TOKEN:-}" ]; then
    printf '%s' "$GITHUB_TOKEN" | docker exec -i "$CONTAINER" /model-discovery "${ARGS[@]}" --github-token-stdin >"$REPORT"
else
    docker exec -i "$CONTAINER" /model-discovery "${ARGS[@]}" >"$REPORT"
fi
status=$?

if [ ! -s "$REPORT" ]; then
    echo "nuri-model-discovery: empty report; see container logs" >&2
    exit "${status:-1}"
fi

echo "report: $REPORT"
sed -n '1,8p' "$REPORT"
exit "$status"
