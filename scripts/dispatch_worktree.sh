#!/usr/bin/env bash
# Create one worker worktree for one issue, off the fork's trunk.
#
# The coordinator stays in the main checkout on the trunk branch. Every worker
# gets its own branch and worktree so two workers never share a directory and
# neither one touches the coordinator's checkout.
#
# Usage: scripts/dispatch_worktree.sh <issue-number> <slug>
#
# The branch is issue/<issue-number>-<slug> and the worktree is
# <worktree-root>/<issue-number>-<slug>, where the worktree root defaults to
# ../router-wt and can be overridden with ROUTER_WORKTREE_ROOT.
set -euo pipefail

if [[ $# -ne 2 ]]; then
	echo "usage: $0 <issue-number> <slug>" >&2
	exit 2
fi

issue=$1
slug=$2

[[ $issue =~ ^[0-9]+$ ]] || {
	echo "error: issue number must be numeric: $issue" >&2
	exit 2
}
[[ $slug =~ ^[a-z0-9][a-z0-9-]*$ ]] || {
	echo "error: slug must be lowercase letters, digits and dashes: $slug" >&2
	exit 2
}

repo=$(git rev-parse --show-toplevel)
cd "$repo"

trunk=${ROUTER_TRUNK:-paymentrequired}
worktree_root=${ROUTER_WORKTREE_ROOT:-$(dirname "$repo")/router-wt}
branch="issue/${issue}-${slug}"
worktree="${worktree_root}/${issue}-${slug}"

git fetch origin "$trunk" >/dev/null
git show-ref --verify --quiet "refs/heads/$branch" && {
	echo "error: branch $branch already exists" >&2
	exit 1
}
[[ -e $worktree ]] && {
	echo "error: worktree path exists: $worktree" >&2
	exit 1
}

mkdir -p "$worktree_root"
git worktree add -b "$branch" "$worktree" "origin/$trunk"

cat <<EOF
worktree: $worktree
branch:   $branch
base:     origin/$trunk
issue:    https://github.com/eminogrande/router/issues/$issue

Work only inside that worktree. Commit with a DCO sign-off, push the branch,
and open a pull request against $trunk. The coordinator reviews and merges.
EOF
