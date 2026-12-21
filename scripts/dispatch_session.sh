#!/usr/bin/env bash
# Dispatch one issue to a fresh headless agent session in its own worktree.
#
# Usage: scripts/dispatch_session.sh <issue-number> <worktree-name> [model]
#
# The session starts with no prior context: it is told the issue, the worktree
# and the rules, and it reads the issue and its worker brief itself. Output goes
# to <log-root>/issue-<n>.log so the coordinator can follow progress.
set -euo pipefail

if [[ $# -lt 2 ]]; then
	echo "usage: $0 <issue-number> <worktree-name> [model]" >&2
	exit 2
fi

issue=$1
worktree_name=$2
model=${3:-}

repo=$(git rev-parse --show-toplevel)
worktree_root=${ROUTER_WORKTREE_ROOT:-$(dirname "$repo")/router-wt}
worktree="${worktree_root}/${worktree_name}"
log_root=${ROUTER_SESSION_LOGS:-/tmp/router-sessions}

[[ -d $worktree ]] || {
	echo "error: no worktree: $worktree" >&2
	exit 1
}
mkdir -p "$log_root"

log="${log_root}/issue-${issue}.log"
prompt="You are working on issue #${issue} of the 402 Router fork: https://github.com/eminogrande/router/issues/${issue}

Read that issue and the worker brief comment on it first; the brief names your worktree, branch and the rules. Then implement the issue in this worktree, run the checks that cover your change, commit with a DCO sign-off, push your branch and open a pull request against paymentrequired. Never merge, tag or release. Work only in this worktree. Do not touch /home/em/Development/git/router.

Start now. Keep going until the pull request is open. Finish with a short report: what you changed, which checks you ran, and the pull request number."

args=(-p --no-session)
[[ -n $model ]] && args+=(--provider 402-router --model "$model")

cd "$worktree"
nohup pi "${args[@]}" "$prompt" >"$log" 2>&1 &
echo "started issue ${issue}: pid $! log ${log}"
