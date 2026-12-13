#!/usr/bin/env bash
# Cut a fork release from paymentrequired: read the newest release section of
# docs/NURI-CHANGELOG.md, tag the branch tip 402-vX.Y.Z, push only that tag to
# the fork, and publish a GitHub Release on eminogrande/router. Upstream tags
# and releases are never changed. The 402-v prefix cannot collide with
# upstream's router-v tags, and an existing tag is refused, never reused.
set -euo pipefail

export LC_ALL=C

usage() {
    cat <<'USAGE'
Usage: scripts/nuri-release.sh [--dry-run] [--allow-dirty]
                               [--branch NAME] [--fork-remote NAME]

Cut a fork release from the newest docs/NURI-CHANGELOG.md release section.
The section heading names the version: "## 402-vX.Y.Z — DATE: TITLE". Notes
come from the tagged commit, so the published notes always match the tag.
The script creates an annotated tag on the branch tip, pushes that one tag
to the fork remote, and publishes a GitHub Release on eminogrande/router.
It never pushes to upstream and refuses to reuse an existing tag.

--dry-run      Print the tag, title and notes; create nothing.
--allow-dirty  Run with uncommitted files; notes still come from the commit.
USAGE
}

dry_run=0
allow_dirty=0
branch=paymentrequired
fork_remote=fork
repo_name=eminogrande/router
changelog=docs/NURI-CHANGELOG.md
while (($#)); do
    case "$1" in
        --dry-run) dry_run=1 ;;
        --allow-dirty) allow_dirty=1 ;;
        --branch) branch=${2:?'missing branch name'}; shift ;;
        --fork-remote) fork_remote=${2:?'missing remote name'}; shift ;;
        -h|--help) usage; exit 0 ;;
        *) printf 'error: unknown argument: %s\n' "$1" >&2; usage >&2; exit 2 ;;
    esac
    shift
done

fail() {
    printf 'error: %s\n' "$*" >&2
    exit 1
}

repo=$(git rev-parse --show-toplevel)
cd "$repo"
python3 scripts/scan_secrets.py --head
python3 scripts/scan_secrets.py --worktree
[[ $(git branch --show-current) == "$branch" ]] || fail "run this script from the $branch branch"
if (( ! dry_run && ! allow_dirty )) && [[ -n $(git status --porcelain) ]]; then
    fail 'checkout has uncommitted changes; commit or shelve them first'
fi
fork_url=$(git remote get-url "$fork_remote") || fail "missing git remote: $fork_remote"
[[ $fork_url == *"$repo_name"* ]] || fail "remote $fork_remote ($fork_url) is not $repo_name; refusing to push"
git cat-file -e "HEAD:$changelog" 2>/dev/null || fail "$changelog is missing from HEAD"
if ! git diff --quiet HEAD -- "$changelog"; then
    printf 'warning: %s has uncommitted edits; releasing the committed section\n' "$changelog" >&2
fi

# Read the notes from the commit being tagged, never from the working tree.
changelog_text=$(git show "HEAD:$changelog")
heading=$(printf '%s\n' "$changelog_text" | awk '
    /^## 402-v[0-9]+\.[0-9]+\.[0-9]+/ && !found { heading = $0; found = 1 }
    END { if (found) print heading }')
[[ -n $heading ]] || fail "no '## 402-vX.Y.Z' release section in $changelog"
read -r tag rest <<<"${heading#\#\# }"
[[ $tag =~ ^402-v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "release heading must name a 402-vX.Y.Z version: $heading"
if [[ $rest == *': '* ]]; then title=${rest##*: }; else title=$tag; fi
# Collect the newest section only: it starts at the first 402-v heading and
# ends at the next "## " heading, whichever kind that is.
notes=$(printf '%s\n' "$changelog_text" | awk '
    state == "" && /^## 402-v[0-9]+\.[0-9]+\.[0-9]+/ { state = "in"; next }
    state == "in" && /^## / { state = "done" }
    state == "in" { lines[n++] = $0 }
    END {
        start = 0
        while (start < n && lines[start] ~ /^[[:space:]]*$/) start++
        end = n - 1
        while (end >= start && lines[end] ~ /^[[:space:]]*$/) end--
        for (i = start; i <= end; i++) print lines[i]
    }')
[[ -n $notes ]] || fail "release section $tag has no notes"

if git show-ref --verify --quiet "refs/tags/$tag"; then
    fail "tag $tag already exists locally; bump the changelog version"
fi
if [[ -n $(git ls-remote --tags "$fork_remote" "refs/tags/$tag") ]]; then
    fail "tag $tag already exists on $fork_remote; bump the changelog version"
fi
head_sha=$(git rev-parse HEAD)
fork_sha=$(git ls-remote "$fork_remote" "refs/heads/$branch" | awk '{ print $1 }')
[[ $fork_sha == "$head_sha" ]] || fail "$fork_remote/$branch is not at HEAD; push it first: git push $fork_remote $branch"

printf 'Tag:   %s\nTitle: %s\nNotes:\n%s\n' "$tag" "$title" "$notes"
if (( dry_run )); then
    printf '\nDRY RUN: no tag, push, or release created.\n'
    exit 0
fi

command -v gh >/dev/null || fail 'gh is required'
gh auth status >/dev/null 2>&1 || fail 'gh is not authenticated; run gh auth login'
if gh release view "$tag" --repo "$repo_name" >/dev/null 2>&1; then
    fail "release $tag already exists on $repo_name"
fi

notes_file=$(mktemp /tmp/nuri-release-notes.XXXXXX)
trap 'rm -f "$notes_file"' EXIT
printf '%s\n' "$notes" >"$notes_file"
git -c tag.gpgsign=false tag -a "$tag" -m "${heading#\#\# }"
git push "$fork_remote" "refs/tags/$tag"
if ! url=$(gh release create "$tag" --repo "$repo_name" --title "$title" --notes-file "$notes_file"); then
    trap - EXIT
    fail "tag $tag is pushed but the release was not created; notes kept in $notes_file; finish with: gh release create $tag --repo $repo_name --title '$title' --notes-file $notes_file"
fi
printf 'Release: %s\n' "$url"