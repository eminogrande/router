#!/usr/bin/env bash
# Contract check for scripts/dispatch_worktree.sh: the script must refuse bad
# input, create exactly one branch and one worktree off the trunk, and never
# touch the coordinator's checkout.
set -euo pipefail

repo=$(git rev-parse --show-toplevel)
script="$repo/scripts/dispatch_worktree.sh"
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

worktrees=$(git worktree list --porcelain | grep -c '^worktree ')
branches=$(git branch --list 'issue/*' | wc -l)

expect_refusal() {
	if ROUTER_WORKTREE_ROOT="$root/wt" bash "$script" "$@" >/dev/null 2>&1; then
		fail "expected refusal for: $*"
	fi
}

expect_refusal 12
expect_refusal abc slug
expect_refusal 12 'Bad_Slug'
expect_refusal 12 'bad slug'

output=$(ROUTER_WORKTREE_ROOT="$root/wt" bash "$script" 42 demo-slug)
[[ $output == *"issue/42-demo-slug"* ]] || fail "output must name the branch"
[[ -d "$root/wt/42-demo-slug" ]] || fail "worktree directory must exist"
git show-ref --verify --quiet refs/heads/issue/42-demo-slug || fail "branch must exist"

head_sha=$(git -C "$root/wt/42-demo-slug" rev-parse HEAD)
trunk_sha=$(git rev-parse origin/paymentrequired)
[[ $head_sha == "$trunk_sha" ]] || fail "worktree must start at the trunk"

if ROUTER_WORKTREE_ROOT="$root/wt" bash "$script" 42 demo-slug >/dev/null 2>&1; then
	fail "expected refusal when the branch already exists"
fi

after_worktrees=$(git worktree list --porcelain | grep -c '^worktree ')
after_branches=$(git branch --list 'issue/*' | wc -l)
[[ $after_worktrees == $((worktrees + 1)) ]] || fail "exactly one worktree must be added"
[[ $after_branches == $((branches + 1)) ]] || fail "exactly one branch must be added"

git worktree remove --force "$root/wt/42-demo-slug"
git branch -D issue/42-demo-slug >/dev/null

echo "ok"
