"""Verify the optional release gate with synthetic GitHub data only."""

import unittest
from pathlib import Path
from unittest.mock import patch

from scripts import nuri_auto_release as gate

SHA = "a" * 40
MERGE = {
    "merged_at": "2026-12-13T00:00:00Z",
    "merge_commit_sha": SHA,
    "base": {"ref": "paymentrequired", "repo": {"full_name": "eminogrande/router"}},
}


class AutoReleaseTests(unittest.TestCase):
    def test_only_a_new_version_on_the_merged_commit_can_publish(self):
        for prs, latest, allowed in (
            ([MERGE], "402-v0.3.9", True),
            ([], "402-v0.3.9", False),
            ([dict(MERGE, merged_at=None)], "402-v0.3.9", False),
            ([dict(MERGE, merge_commit_sha="b" * 40)], "402-v0.3.9", False),
            ([dict(MERGE, base={"ref": "main"})], "402-v0.3.9", False),
            ([MERGE], "402-v0.3.10", False),
            ([MERGE], "402-v0.4.0", False),
        ):
            with self.subTest(prs=prs, latest=latest), patch.object(
                gate, "changelog_version", side_effect=[(0, 3, 10), (0, 3, 9)]
            ), patch.object(gate, "github", side_effect=[prs, {"tag_name": latest}]):
                self.assertEqual(gate.eligible(SHA), allowed)

    def test_unreleased_notes_and_malformed_versions_never_publish(self):
        notes = "## Unreleased\n- fix\n## 402-v0.3.9 — Earlier\n"
        with patch.object(gate.subprocess, "check_output", return_value=notes), patch.object(
            gate, "github"
        ) as github:
            self.assertFalse(gate.eligible(SHA))
            github.assert_not_called()
        for tag in ("402-v0.3.10-rc1", "402-v0.3.010", "router-v0.3.10"):
            with self.assertRaises(ValueError):
                gate.version(tag)

    def test_environment_token_is_only_available_after_push_checks(self):
        path = Path(__file__).resolve().parents[1] / ".github/workflows/nuri-ci.yml"
        check, release = path.read_text().split("\n  release:\n")
        self.assertNotIn("secrets.NURI_RELEASE_TOKEN", check)
        self.assertIn("go test -race -count=1 ./internal/paymentedge", check)
        self.assertIn("needs: check", release)
        self.assertIn("github.event_name == 'push'", release)
        self.assertIn("github.ref == 'refs/heads/paymentrequired'", release)
        self.assertIn("vars.NURI_AUTO_RELEASE == 'true'", release)
        self.assertIn("needs.check.outputs.release == 'true'", release)
        self.assertIn("environment: nuri-release", release)
        self.assertIn("secrets.NURI_RELEASE_TOKEN", release)
        self.assertIn("ref: ${{ github.sha }}", release)
        self.assertIn("bash scripts/nuri-release.sh --fork-remote origin", release)
