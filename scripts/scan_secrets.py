#!/usr/bin/env python3
"""Scan tracked Git snapshots without printing matched secret material."""

from __future__ import annotations

import argparse
import json
import os
import re
import stat
import subprocess
import sys
from collections.abc import Iterator, Sequence

RULES = (
    (
        "API key",
        re.compile(
            rb"(?<![A-Za-z0-9_])(?:sk-[A-Za-z0-9]{32,}|sk-[A-Za-z0-9_-]{40,}"
            rb"|sk-(?:proj|svcacct|ant-api03)-[A-Za-z0-9_-]{32,}"
            rb"|(?:nuri_sk_|rk_|cf_live_)[A-Za-z0-9_-]{32,})"
        ),
    ),
    (
        "assigned credential",
        re.compile(rb"""(?i)(?:password|passwd|bearer|secret)["']?\s*[:=]\s*["']?[0-9a-f]{32,}"""),
    ),
    (
        "GitHub token",
        re.compile(rb"(?<![A-Za-z0-9_])(?:gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{22,})"),
    ),
    ("Google API key", re.compile(rb"(?<![A-Za-z0-9_])AIza[0-9A-Za-z_-]{35}")),
    ("AWS access key ID", re.compile(rb"(?<![A-Za-z0-9_])(?:AKIA|ASIA)[0-9A-Z]{16}")),
    ("Slack token", re.compile(rb"(?<![A-Za-z0-9_])xox[baprs]-[0-9A-Za-z-]{10,}")),
    ("Stripe live key", re.compile(rb"(?<![A-Za-z0-9_])[sr]k_live_[0-9A-Za-z]{16,}")),
    (
        "private key",
        re.compile(rb"-----BEGIN (?:[A-Z0-9]+ )?PRIVATE KEY(?: BLOCK)?-----(?=[ \t]*$|(?:\s|\\n)*[A-Za-z0-9+/]{32})", re.M),
    ),
)
PLACEHOLDER = re.compile(
    rb"^(?:sk-(?:proj-)?|nuri_sk_|rk_|AIza)(?:replace|placeholder|synthetic|example|redacted)", re.I
)


class ScanError(Exception):
    """A snapshot could not be scanned completely."""


def display_path(path: bytes) -> str:
    """Make a path single-line without exposing any file content."""
    if any(pattern.search(path) for _, pattern in RULES):
        return "[redacted path]"
    return json.dumps(os.fsdecode(path), ensure_ascii=True)[1:-1]


def git_output(cwd: bytes, args: Sequence[str]) -> bytes:
    try:
        result = subprocess.run(
            ["git", *args],
            cwd=cwd,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            check=False,
        )
    except OSError as exc:
        raise ScanError("could not run git") from exc
    if result.returncode != 0:
        raise ScanError("git could not provide the requested snapshot")
    return result.stdout


def index_entries(root: bytes) -> list[tuple[bytes, bytes, bytes]]:
    output = git_output(root, ["ls-files", "--stage", "-z"])
    entries = []
    for record in output.split(b"\0"):
        if not record:
            continue
        try:
            metadata, path = record.split(b"\t", 1)
            mode, oid, stage = metadata.split(b" ")
        except ValueError as exc:
            raise ScanError("git returned a malformed index entry") from exc
        if stage != b"0":
            raise ScanError("the index has unmerged entries")
        if mode != b"160000":  # A gitlink has no blob in this repository.
            entries.append((path, oid, mode))
    return entries


def head_entries(root: bytes) -> list[tuple[bytes, bytes, bytes]]:
    output = git_output(root, ["ls-tree", "-r", "-z", "--full-tree", "HEAD"])
    entries = []
    for record in output.split(b"\0"):
        if not record:
            continue
        try:
            metadata, path = record.split(b"\t", 1)
            mode, object_type, oid = metadata.split(b" ")
        except ValueError as exc:
            raise ScanError("git returned a malformed tree entry") from exc
        if object_type == b"blob":
            entries.append((path, oid, mode))
    return entries


def read_worktree_blob(root: bytes, path: bytes, mode: bytes) -> bytes:
    target = os.path.join(root, path)
    try:
        if mode == b"120000":
            return os.fsencode(os.readlink(target))
        flags = os.O_RDONLY | os.O_NONBLOCK | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
        descriptor = os.open(target, flags)
        with os.fdopen(descriptor, "rb") as handle:
            if not stat.S_ISREG(os.fstat(descriptor).st_mode):
                raise OSError("tracked path is not a regular file")
            return handle.read()
    except OSError as exc:
        raise ScanError(f"could not read {display_path(path)}") from exc


def scan_git_blobs(root: bytes, entries: list[tuple[bytes, bytes, bytes]]) -> Iterator[tuple[bytes, bytes]]:
    try:
        process = subprocess.Popen(
            ["git", "cat-file", "--batch"],
            cwd=root,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
        )
    except OSError as exc:
        raise ScanError("could not run git cat-file") from exc
    assert process.stdin is not None
    assert process.stdout is not None
    with process:
        try:
            for path, oid, _mode in entries:
                process.stdin.write(oid + b"\n")
                process.stdin.flush()
                header = process.stdout.readline().rstrip(b"\n")
                fields = header.split(b" ")
                if len(fields) != 3 or fields[0] != oid or fields[1] != b"blob":
                    raise ScanError(f"could not read {display_path(path)}")
                size = int(fields[2])
                if size < 0:
                    raise ScanError(f"could not read {display_path(path)}")
                data = process.stdout.read(size)
                if len(data) != size or process.stdout.read(1) != b"\n":
                    raise ScanError(f"could not read {display_path(path)}")
                yield path, data
        except (BrokenPipeError, ValueError) as exc:
            raise ScanError("git cat-file failed") from exc
        process.stdin.close()
        status = process.wait()
        if status != 0:
            raise ScanError("git cat-file failed")


def findings(path: bytes, data: bytes) -> list[tuple[bytes, int, str]]:
    found = []
    for kind, pattern in RULES:
        for match in pattern.finditer(data):
            if PLACEHOLDER.match(match.group()) or match.group() == b"AKIA" + b"IOSFODNN7EXAMPLE":
                continue
            line = data.count(b"\n", 0, match.start()) + 1
            found.append((path, line, kind))
    return found


def scan(mode: str, cwd: bytes) -> tuple[list[tuple[bytes, int, str]], int]:
    root = git_output(cwd, ["rev-parse", "--show-toplevel"]).rstrip(b"\n")
    if not root:
        raise ScanError("not a git checkout")
    entries = index_entries(root) if mode in ("index", "worktree") else head_entries(root)
    if mode == "worktree":
        blobs = ((path, read_worktree_blob(root, path, file_mode)) for path, _, file_mode in entries)
    else:
        blobs = scan_git_blobs(root, entries)
    found = []
    for path, data in blobs:
        found.extend(findings(path, data))
    return found, len(entries)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_mutually_exclusive_group(required=True)
    modes.add_argument("--index", action="store_true", help="scan every blob in the Git index")
    modes.add_argument("--worktree", action="store_true", help="scan tracked files in the checkout")
    modes.add_argument("--head", action="store_true", help="scan every blob in HEAD")
    args = parser.parse_args()
    mode = "index" if args.index else "worktree" if args.worktree else "head"
    try:
        found, count = scan(mode, os.fsencode(os.getcwd()))
    except (ScanError, OSError, subprocess.SubprocessError):
        print("secret scan error: could not read the entire snapshot", file=sys.stderr)
        return 2
    if found:
        for path, line, kind in found:
            print(f"{display_path(path)}:{line}: {kind}")
        return 1
    print(f"secret scan passed ({count} tracked blobs)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
