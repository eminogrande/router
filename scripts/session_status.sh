#!/usr/bin/env bash
# One line per dispatched issue: worktree progress, commits, and pull request.
#
# Usage: scripts/session_status.sh
set -euo pipefail

repo=$(git rev-parse --show-toplevel)
worktree_root=${ROUTER_WORKTREE_ROOT:-$(dirname "$repo")/router-wt}
log_root=${ROUTER_SESSION_LOGS:-/tmp/router-sessions}

pr_for_branch() {
	local branch=$1
	gh pr list --repo eminogrande/router --state all --limit 100 --json number,state,headRefName \
		--template '{{range .}}{{if eq .headRefName "'"$branch"'"}}#{{.number}} {{.state}}{{end}}{{end}}' 2>/dev/null | head -1
}

printf '%-6s %-30s %-8s %-8s %s\n' ISSUE WORKTREE CHANGED COMMITS PR
for entry in 278:278-scorer-pool-filter 276:276-model-discovery-check 272:272-generic-final-error \
	273:273-recognition-log-only 274:274-log-every-attempt 275:275-docs-never-stop 93:93-host-checkout-drift; do
	issue=${entry%%:*}
	name=${entry#*:}
	worktree="${worktree_root}/${name}"
	[[ -d $worktree ]] || continue
	changed=$(git -C "$worktree" status --porcelain | wc -l)
	commits=$(git -C "$worktree" rev-list --count origin/paymentrequired..HEAD 2>/dev/null || echo 0)
	pr=$(pr_for_branch "issue/${issue}-${name#"${issue}"-}")
	[[ -n $pr ]] || pr='-'
	logsize=0
	[[ -f "${log_root}/issue-${issue}.log" ]] && logsize=$(wc -c <"${log_root}/issue-${issue}.log")
	printf '%-6s %-30s %-8s %-8s %s (log %s bytes)\n' "#$issue" "$name" "$changed" "$commits" "$pr" "$logsize"
done
