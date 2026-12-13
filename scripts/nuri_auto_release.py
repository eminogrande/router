"""Read-only gate for the optional paymentrequired release job."""

import json
import os
import re
import subprocess

REPO = "eminogrande/router"
BRANCH = "paymentrequired"


def version(heading):
    if not re.fullmatch(r"402-v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}", heading):
        raise ValueError("Expected a stable 402-vX.Y.Z release")
    return tuple(map(int, heading.removeprefix("402-v").split(".")))


def changelog_version(ref):
    text = subprocess.check_output(
        ["git", "show", f"{ref}:docs/NURI-CHANGELOG.md"], text=True
    )
    # Match the same first release heading as scripts/nuri-release.sh.
    heading = next(line for line in text.splitlines() if re.match(r"^## 402-v[0-9]+\.[0-9]+\.[0-9]+", line))
    return version(heading.split()[1])


def github(path):
    return json.loads(subprocess.check_output(["gh", "api", f"repos/{REPO}/{path}"]))


def eligible(sha):
    candidate = changelog_version(sha)
    if candidate <= changelog_version(f"{sha}^1"):
        return False
    # Exclude direct pushes and the daily upstream sync, including a push
    # associated with a PR that was merged at a different commit.
    if not any(
        pr["merged_at"] and pr["merge_commit_sha"] == sha
        and pr["base"]["ref"] == BRANCH and pr["base"]["repo"]["full_name"] == REPO
        for pr in github(f"commits/{sha}/pulls")
    ):
        return False
    return candidate > version(github("releases/latest")["tag_name"])


if __name__ == "__main__" and eligible(os.environ["GITHUB_SHA"]):
    print("release=true")
