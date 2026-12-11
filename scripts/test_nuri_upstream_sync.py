#!/usr/bin/env python3
"""Regression tests for the daily upstream sync report."""

from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]


class DailySyncReportTests(unittest.TestCase):
    def git(self, repo: Path, *args: str) -> str:
        result = subprocess.run(
            ["git", "-C", str(repo), *args],
            check=True,
            capture_output=True,
            text=True,
        )
        return result.stdout

    def build_fork(self, root: Path, conflicting: bool) -> Path:
        source = root / "source"
        source.mkdir()
        self.git(source, "init", "-b", "main")
        self.git(source, "config", "user.name", "sync test")
        self.git(source, "config", "user.email", "sync-test@example.com")
        (source / "shared.txt").write_text("base\n")
        (source / "scripts").mkdir()
        shutil.copy2(
            REPO / "scripts" / "nuri-sync-upstream.sh",
            source / "scripts" / "nuri-sync-upstream.sh",
        )
        self.git(source, "add", ".")
        self.git(source, "commit", "-m", "base")

        upstream = root / "upstream.git"
        subprocess.run(
            ["git", "clone", "--bare", "-q", str(source), str(upstream)], check=True
        )
        fork = root / "fork.git"
        subprocess.run(
            ["git", "clone", "--bare", "-q", str(upstream), str(fork)], check=True
        )

        serving = root / "serving"
        subprocess.run(["git", "clone", "-q", str(fork), str(serving)], check=True)
        self.git(serving, "config", "user.name", "sync test")
        self.git(serving, "config", "user.email", "sync-test@example.com")
        self.git(serving, "checkout", "-b", "paymentrequired")
        (serving / "shared.txt").write_text("fork\n")
        (serving / "nuri.txt").write_text("nuri\n")
        self.git(serving, "add", ".")
        self.git(serving, "commit", "-m", "fork")
        self.git(serving, "push", "origin", "paymentrequired")
        (serving / "uncommitted.txt").write_text("local work\n")

        if conflicting:
            (source / "shared.txt").write_text("upstream\n")
        else:
            (source / "upstream.txt").write_text("upstream\n")
        self.git(source, "add", ".")
        self.git(source, "commit", "-m", "upstream")
        self.git(source, "push", str(upstream), "main")
        return serving

    def run_report(self, root: Path, serving: Path) -> tuple[subprocess.CompletedProcess[str], Path]:
        reports = root / "opt" / "reports"
        env = dict(
            os.environ,
            NURI_ROOT=str(root / "opt"),
            NURI_SYNC_REPO=str(serving),
            NURI_SYNC_REPORTS=str(reports),
            NURI_SYNC_LOCK=str(root / "sync.lock"),
            NURI_SYNC_UPSTREAM_URL=str(root / "upstream.git"),
        )
        result = subprocess.run(
            [str(REPO / "deploy" / "nuri" / "upstream-sync-report.sh")],
            env=env,
            capture_output=True,
            text=True,
        )
        today = datetime.now(timezone.utc).date().isoformat()
        return result, reports / f"sync-{today}.md"

    def assert_serving_checkout_untouched(self, serving: Path) -> None:
        self.assertEqual(
            self.git(serving, "status", "--porcelain"),
            "?? uncommitted.txt\n",
        )
        self.assertEqual(self.git(serving, "remote"), "origin\n")
        self.assertEqual(
            self.git(serving, "branch", "--list", "nuri-daily-report-*"), ""
        )

    def test_clean_report_writes_file_without_touching_serving_checkout(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            serving = self.build_fork(root, conflicting=False)
            head = self.git(serving, "rev-parse", "HEAD")

            result, report = self.run_report(root, serving)

            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("Result: clean merge preview", report.read_text())
            self.assertEqual(self.git(serving, "rev-parse", "HEAD"), head)
            self.assert_serving_checkout_untouched(serving)

    def test_conflicting_report_names_paths_and_still_writes_file(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            serving = self.build_fork(root, conflicting=True)
            head = self.git(serving, "rev-parse", "HEAD")

            result, report = self.run_report(root, serving)

            self.assertEqual(result.returncode, 0, result.stderr)
            text = report.read_text()
            self.assertIn("CONFLICTS", text)
            self.assertIn("shared.txt", text)
            self.assertIn("no changes pushed", text)
            self.assertEqual(self.git(serving, "rev-parse", "HEAD"), head)
            self.assert_serving_checkout_untouched(serving)


if __name__ == "__main__":
    unittest.main()
