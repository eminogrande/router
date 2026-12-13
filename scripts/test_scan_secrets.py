#!/usr/bin/env python3
"""Synthetic regression tests for the tracked-blob secret scanner."""

from __future__ import annotations

import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCANNER = REPO / "scripts" / "scan_secrets.py"


def api_key() -> str:
    return "sk-" + "aB3" * 12


class ScanSecretsTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.git("init", "-q")
        self.git("config", "commit.gpgsign", "false")
        self.write("tracked.txt", "ordinary fixture\n")
        self.git("add", "tracked.txt")
        self.commit("safe fixture")

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", "-C", str(self.root), *args],
            check=True,
            capture_output=True,
            text=True,
        ).stdout

    def commit(self, message: str) -> None:
        self.git(
            "-c",
            "user.name=scan test",
            "-c",
            "user.email=scan-test@example.invalid",
            "commit",
            "-q",
            "-m",
            message,
        )

    def write(self, name: str, content: str) -> None:
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content)

    def scan(self, mode: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["python3", str(SCANNER), mode],
            cwd=self.root,
            capture_output=True,
            text=True,
        )

    def assert_redacted(self, result: subprocess.CompletedProcess[str], secret: str) -> None:
        output = result.stdout + result.stderr
        self.assertTrue(secret not in output, "scanner exposed a synthetic match")
        self.assertTrue("tracked.txt:2:" in output, "scanner omitted file and line")
        self.assertTrue("API key" in output, "scanner omitted finding kind")

    def test_head_detects_a_tracked_key_without_printing_it(self) -> None:
        secret = api_key()
        self.write("tracked.txt", "first line\n" + secret + "\n")
        self.git("add", "tracked.txt")
        self.commit("synthetic positive")

        result = self.scan("--head")

        self.assertEqual(result.returncode, 1)
        self.assert_redacted(result, secret)

    def test_index_uses_staged_content_instead_of_head_or_worktree(self) -> None:
        secret = api_key()
        self.write("tracked.txt", "first line\n" + secret + "\n")
        self.git("add", "tracked.txt")
        self.write("tracked.txt", "ordinary worktree\n")

        staged = self.scan("--index")

        self.assertEqual(staged.returncode, 1)
        self.assert_redacted(staged, secret)
        self.assertEqual(self.scan("--head").returncode, 0)
        self.assertEqual(self.scan("--worktree").returncode, 0)

    def test_worktree_ignores_untracked_files_but_scans_tracked_edits(self) -> None:
        secret = api_key()
        self.write("untracked.txt", secret + "\n")
        self.assertEqual(self.scan("--worktree").returncode, 0)

        self.write("tracked.txt", "first line\n" + secret + "\n")
        edited = self.scan("--worktree")
        self.assertEqual(edited.returncode, 1)
        self.assert_redacted(edited, secret)
        self.assertEqual(self.scan("--head").returncode, 0)
        self.assertEqual(self.scan("--index").returncode, 0)

    def test_placeholders_and_non_keys_pass(self) -> None:
        placeholders = [
            "sk-replace-with-your-key-abcdefghijklmnopqrstuvwxyz",
            "sk-placeholder-abcdefghijklmnopqrstuvwxyz",
            "AIzaReplaceWithYourGoogleKey000000000000000",
            "nuri_sk_replace_with_your_token",
            "password = replace-with-a-random-value",
            "short sk-not-a-key value",
        ]
        self.write("tracked.txt", "\n".join(placeholders) + "\n")
        self.git("add", "tracked.txt")
        self.commit("synthetic negatives")

        self.assertEqual(self.scan("--head").returncode, 0)

    def test_high_confidence_key_families(self) -> None:
        positives = [
            api_key(),
            "nuri_sk_" + "af19" * 12,
            "cf_live_" + "12ef" * 16,
            "rk_" + "1b4a" * 12,
            "DASHBOARD_PASSWORD=" + "12be" * 12,
            "ghp_" + "a1" * 18,
            "AIza" + "a1" * 17 + "z",
            "AKIA" + "A1" * 8,
            "-----BEGIN " + "PRIVATE KEY-----",
        ]
        self.write("tracked.txt", "\n".join(positives) + "\n")
        self.git("add", "tracked.txt")
        self.commit("synthetic key families")

        result = self.scan("--head")

        self.assertEqual(result.returncode, 1)
        self.assertEqual(len(result.stdout.splitlines()), len(positives))
        for secret in positives:
            self.assertTrue(secret not in result.stdout, "scanner exposed a synthetic match")

    def test_missing_head_and_non_git_checkouts_fail_closed(self) -> None:
        with tempfile.TemporaryDirectory() as other:
            empty = Path(other) / "empty"
            empty.mkdir()
            subprocess.run(["git", "-C", str(empty), "init", "-q"], check=True)
            result = subprocess.run(
                ["python3", str(SCANNER), "--head"],
                cwd=empty,
                capture_output=True,
                text=True,
            )
            self.assertNotEqual(result.returncode, 0)

            outside = Path(other) / "not-git"
            outside.mkdir()
            result = subprocess.run(
                ["python3", str(SCANNER), "--worktree"],
                cwd=outside,
                capture_output=True,
                text=True,
            )
            self.assertNotEqual(result.returncode, 0)

    def test_hook_and_ci_use_their_snapshots(self) -> None:
        hook = (REPO / "scripts" / "pre-commit").read_text()
        self.assertTrue("scan_secrets.py --index" in hook)

        workflow_path = REPO / ".github" / "workflows" / "secret_scan.yml"
        self.assertTrue(workflow_path.is_file())
        workflow = workflow_path.read_text()
        self.assertTrue("pull_request:" in workflow)
        self.assertTrue("paymentrequired" in workflow)
        self.assertTrue("scan_secrets.py --head" in workflow)
        self.assertTrue("continue-on-error" not in workflow)


if __name__ == "__main__":
    unittest.main()
