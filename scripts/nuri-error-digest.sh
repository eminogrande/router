#!/usr/bin/env bash
# Nuri error journal daily digest.
#
# Reads the durable error journal (router.nuri_error_events plus the rotating
# JSONL fallback) inside the running server container, writes
# /opt/nuri-router/reports/errors-YYYY-MM-DD.md and opens or updates one GitHub
# issue per NEW signature in eminogrande/router (deduped by signature in the
# issue title). Never prints the GitHub token.
#
# Env:
#   NURI_ROOT              repo root on the host (default /opt/nuri-router)
#   NURI_REPORTS_DIR       report directory (default $NURI_ROOT/reports)
#   NURI_SERVER_CONTAINER  server container (default nuri-router-server-1)
#   NURI_DIGEST_SINCE      window start, RFC3339 (default: 24h before --until)
#   NURI_DIGEST_UNTIL      window end, RFC3339 (default: now)
#   NURI_DIGEST_REPO       GitHub repo for issues (default eminogrande/router; empty disables)
#   GITHUB_TOKEN           token for issue creation; without it only the report is written
#   NURI_GITHUB_TOKEN_FILE root-only token file used when GITHUB_TOKEN is unset
#                          (default /root/.nuri-github-token)
set -uo pipefail

ROOT=${NURI_ROOT:-/opt/nuri-router}
REPORTS=${NURI_REPORTS_DIR:-$ROOT/reports}
CONTAINER=${NURI_SERVER_CONTAINER:-nuri-router-server-1}
REPO=${NURI_DIGEST_REPO:-eminogrande/router}
UNTIL=${NURI_DIGEST_UNTIL:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
SINCE=${NURI_DIGEST_SINCE:-$(date -u -d '24 hours ago' +%Y-%m-%dT%H:%M:%SZ)}
TOKEN_FILE=${NURI_GITHUB_TOKEN_FILE:-/root/.nuri-github-token}
DATE=$(date -u -d "$UNTIL" +%F 2>/dev/null || date -u +%F)
REPORT="$REPORTS/errors-$DATE.md"

mkdir -p "$REPORTS"

if [ -z "${GITHUB_TOKEN:-}" ] && [ -r "$TOKEN_FILE" ]; then
    GITHUB_TOKEN=$(tr -d '\n' <"$TOKEN_FILE")
fi

if ! docker inspect "$CONTAINER" >/dev/null 2>&1; then
    echo "nuri-error-digest: container $CONTAINER not running" >&2
    exit 1
fi

ARGS=(--since "$SINCE" --until "$UNTIL" --out - --github-repo "$REPO")

if [ -n "${GITHUB_TOKEN:-}" ]; then
    printf '%s' "$GITHUB_TOKEN" | docker exec -i "$CONTAINER" /nuri-error-digest "${ARGS[@]}" --github-token-stdin >"$REPORT"
else
    docker exec -i "$CONTAINER" /nuri-error-digest "${ARGS[@]}" >"$REPORT"
fi
status=$?

if [ ! -s "$REPORT" ]; then
    echo "nuri-error-digest: empty report; see container logs" >&2
    exit "${status:-1}"
fi

echo "report: $REPORT"
sed -n '1,8p' "$REPORT"
exit "$status"
