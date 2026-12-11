#!/usr/bin/env bash
# Daily read-only upstream report. The serving checkout is only a local object
# source: a temporary clone receives all fetches, checkouts and remote changes.
# It never touches serving files, tests, commits, pushes or deploys.
set -uo pipefail
export LC_ALL=C

ROOT=${NURI_ROOT:-/opt/nuri-router}
REPO=${NURI_SYNC_REPO:-$ROOT}
REPORTS=${NURI_SYNC_REPORTS:-$ROOT/reports}
UPSTREAM_URL=${NURI_SYNC_UPSTREAM_URL:-https://github.com/weave-os/router.git}
LOCK=${NURI_SYNC_LOCK:-/var/lock/nuri-upstream-sync.lock}
DATE=$(date -u +%F)
REPORT="$REPORTS/sync-$DATE.md"
WORK=$(mktemp -d /tmp/nuri-upstream-sync.XXXXXX) || exit 1
BRANCH="nuri-daily-report-$$"
cleanup() {
  status=$?
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT
mkdir -p "$REPORTS" "$(dirname "$LOCK")"
# The server has flock; developer machines without it still produce a report.
if command -v flock >/dev/null 2>&1; then
  exec 9>"$LOCK"
  flock -n 9 || exit 0
fi

{
  echo "# Nuri upstream sync $DATE"
  echo
  echo "Mode: report only; no merge, tests, commit, push, or deployment."
  echo "Started: $(date -u +%FT%TZ)"
  echo
  echo '```text'
} >"$WORK/report.md"

# Clone committed content only. --shared avoids copying the object store, and
# the clone (not the serving checkout) receives every subsequent write.
if fork_url=$(git -C "$REPO" remote get-url origin 2>&1) \
  && git clone --shared --quiet --no-checkout "$REPO" "$WORK/repo" \
    >>"$WORK/setup.log" 2>&1; then
  git -C "$WORK/repo" remote set-url origin "$fork_url"
  if git -C "$WORK/repo" fetch --no-tags origin \
      +refs/heads/paymentrequired:refs/remotes/origin/paymentrequired \
      >>"$WORK/setup.log" 2>&1 \
    && git -C "$WORK/repo" checkout --quiet -B "$BRANCH" \
      refs/remotes/origin/paymentrequired >>"$WORK/setup.log" 2>&1 \
    && git -C "$WORK/repo" remote add upstream "$UPSTREAM_URL" \
      >>"$WORK/setup.log" 2>&1; then
    (
      cd "$WORK/repo" &&
        scripts/nuri-sync-upstream.sh --dry-run --branch "$BRANCH" \
          --upstream-remote upstream --fork-remote origin
    ) >>"$WORK/report.md" 2>&1
    sync_status=$?
  else
    cat "$WORK/setup.log" >>"$WORK/report.md"
    sync_status=2
  fi
else
  printf '%s\n' "$fork_url" >>"$WORK/report.md"
  cat "$WORK/setup.log" >>"$WORK/report.md" 2>/dev/null || true
  sync_status=2
fi

{
  echo '```'
  echo
  case "$sync_status" in
    0) echo 'Result: clean merge preview; GitHub owns tests and any push.' ;;
    1) echo 'Result: conflicts or report failure; no changes pushed.' ;;
    *) echo "Result: report failed with status $sync_status; no changes pushed." ;;
  esac
  echo "Finished: $(date -u +%FT%TZ)"
} >>"$WORK/report.md"
cat "$WORK/report.md"
mv "$WORK/report.md" "$REPORT"
# A conflict is an expected report result, not a failed cron run.
[ "$sync_status" -le 1 ]