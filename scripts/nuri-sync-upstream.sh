#!/usr/bin/env bash
# Merge upstream main into paymentrequired, then run the Nuri release checks.
# The daily GitHub workflow and the daily server report both start with
# --dry-run, which only previews the merge. Pushing stays a separate step.
set -euo pipefail

export LC_ALL=C

usage() {
    cat <<'USAGE'
Usage: scripts/nuri-sync-upstream.sh [--dry-run] [--branch NAME]
                                    [--upstream-remote NAME] [--fork-remote NAME]

Fetch upstream main and inspect the merge. The default mode merges, tests and
commits locally; pushing is a separate, explicit step. --dry-run only reports
incoming changes and conflicts and never changes the checkout or pushes.
USAGE
}

dry_run=0
branch=paymentrequired
upstream_remote=origin
fork_remote=fork
while (($#)); do
    case "$1" in
        --dry-run) dry_run=1 ;;
        --branch) branch=${2:?'missing branch name'}; shift ;;
        --upstream-remote) upstream_remote=${2:?'missing remote name'}; shift ;;
        --fork-remote) fork_remote=${2:?'missing fork remote name'}; shift ;;
        -h|--help) usage; exit 0 ;;
        *) printf 'error: unknown argument: %s\n' "$1" >&2; usage >&2; exit 2 ;;
    esac
    shift
done

repo=$(git rev-parse --show-toplevel)
cd "$repo"
if (( ! dry_run )) && [[ -n $(git status --porcelain) ]]; then
    printf 'error: checkout has uncommitted changes; commit or shelve them first\n' >&2
    exit 1
fi
[[ $(git branch --show-current) == "$branch" ]] || {
    printf 'error: run this script from the %s branch\n' "$branch" >&2
    exit 1
}
pytest=/tmp/nuri-embed-bench/bin/pytest
if (( ! dry_run )); then
    [[ -x $pytest ]] || { printf 'error: missing executable: %s\n' "$pytest" >&2; exit 1; }
fi

printf 'Fetching %s/main into %s/main\n' "$upstream_remote" "$upstream_remote"
git fetch --no-tags "$upstream_remote" +refs/heads/main:refs/remotes/"$upstream_remote"/main
upstream_ref=$upstream_remote/main
base=$(git merge-base "$upstream_ref" "$branch") || {
    printf 'error: no merge base; unshallow the repository before syncing\n' >&2
    exit 1
}
printf 'Branch: %s\nUpstream: %s\nMerge base: %s\n' "$branch" "$(git rev-parse "$upstream_ref")" "$base"
printf 'Incoming commits: %s\nNuri commits: %s\n' \
    "$(git rev-list --count "$branch".."$upstream_ref")" \
    "$(git rev-list --count "$upstream_ref".."$branch")"

# --write-tree is a read-only merge simulation: no index or worktree changes.
set +e
merge_tree_help=$(git merge-tree -h 2>&1 || true)
if [[ $merge_tree_help == *--write-tree* ]]; then
    merge_report=$(git merge-tree --write-tree --name-only "$upstream_ref" "$branch" 2>&1)
    merge_status=$?
else
    # Git before 2.38 cannot merge in memory. Merge inside a throwaway clone so
    # the checkout still stays untouched; the result has the same shape.
    scratch=$(mktemp -d /tmp/nuri-sync-preview.XXXXXX)
    upstream_url=$(git remote get-url "$upstream_remote")
    if git clone --shared --quiet --no-checkout . "$scratch/repo" &&
        git -C "$scratch/repo" fetch --no-tags "$upstream_url" \
            +refs/heads/main:refs/remotes/"$upstream_remote"/main &&
        git -C "$scratch/repo" checkout --quiet "$branch" &&
        git -C "$scratch/repo" -c user.name=nuri-sync-preview \
            -c user.email=nuri-sync-preview@localhost \
            merge --no-commit --no-ff "$upstream_ref" >"$scratch/merge.log" 2>&1; then
        merge_status=0
        merge_report='scratch-merge'
    else
        merge_status=$?
        merge_report=$(printf 'scratch-merge\n%s\n' \
            "$(git -C "$scratch/repo" diff --name-only --diff-filter=U 2>/dev/null)")
    fi
    cat "$scratch/merge.log" 2>/dev/null
    rm -rf "$scratch"
fi
set -e
printf '%s\n' "$merge_report" > /tmp/nuri-sync-merge-report.txt
conflicts=$(printf '%s\n' "$merge_report" | sed -n '2,/^$/p' | sed '/^$/d')
if (( merge_status != 0 )); then
    printf '\nCONFLICTS (merge would fail closed):\n%s\n' "${conflicts:-see /tmp/nuri-sync-merge-report.txt}"
else
    printf '\nConflicts: none\n'
fi
printf '\nNuri diff summary (three-dot, against merge base):\n'
git diff --shortstat "$upstream_ref"..."$branch"
printf 'Merge report: /tmp/nuri-sync-merge-report.txt\n'

if (( dry_run )); then
    printf '\nDRY RUN: no merge, tests, commit, or push performed.\n'
    exit "$merge_status"
fi
if (( merge_status != 0 )); then
    printf 'error: resolve the listed conflicts manually; no merge was started\n' >&2
    exit 1
fi

# Recheck after the preview so a conflict still fails closed rather than
# leaving an unresolved merge that could accidentally be committed.
set +e
git merge --no-ff --no-commit "$upstream_ref"
merge_result=$?
set -e
if (( merge_result != 0 )); then
    printf '\nMerge stopped; unresolved paths:\n'
    git diff --name-only --diff-filter=U
    printf 'Resolve using docs/NURI-UPSTREAM-SYNC.md, or run git merge --abort.\n' >&2
    exit 1
fi

run_check() {
    printf '\n==> %s\n' "$*"
    "$@"
}
run_check go test ./...
run_check "$pytest" -q sidecars/nuri-scorer/tests/
run_check "${pytest%/*}/python" bench/nuri/maintenance.py
run_check make arch-ratchet BASE="$upstream_ref"

git diff --check
if [[ -z $(git status --porcelain) ]]; then
    printf '\nUpstream was already merged; no commit created.\n'
else
    git -c commit.gpgsign=false commit --no-edit
fi
printf '\nLocal sync complete. Review, then run: git push %s %s\n' "$fork_remote" "$branch"
git diff --shortstat "$upstream_ref"..."$branch"
