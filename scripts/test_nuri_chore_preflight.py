"""Synthetic host fixtures for the offline maintenance preflight check."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "scripts" / "nuri_chore_preflight.py"
NOW = "2026-02-23"


def write(path: Path, text: str, mode: int = 0o600) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")
    path.chmod(mode)


class PreflightCase(unittest.TestCase):
    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        base = Path(tmp.name)
        self.root = base / "nuri-router"
        self.chores = base / "nuri-chores"
        self.cron = base / "cron.d"
        self.root.mkdir()
        self.cron.mkdir()
        self.reports = self.root / "reports"

    def env(self, text: str) -> None:
        write(self.root / ".env.prod", text)

    def split_chores(self) -> None:
        write(self.cron / "nuri-chores", "# split agent chores\n", 0o644)
        write(self.chores / "agent" / "models.json", "{}\n")
        write(self.chores / "agent" / "router-key.sh", "#!/bin/sh\n", 0o700)

    def legacy_job(self) -> None:
        write(self.cron / "nuri-auto-improve", "# legacy combined job\n", 0o644)

    def health(self, date: str, status: str, gates: bool = True) -> None:
        value = {name: gates for name in ("models_callable", "routes_resolved", "answers_non_empty")}
        write(
            self.reports / f"{date}.json",
            json.dumps({"date": date, "status": status, "gates": value}) + "\n",
        )

    def run_check(self) -> subprocess.CompletedProcess:
        return subprocess.run(
            [
                sys.executable,
                str(SCRIPT),
                "--root",
                str(self.root),
                "--chores-root",
                str(self.chores),
                "--cron-dir",
                str(self.cron),
                "--now",
                NOW,
            ],
            capture_output=True,
            text=True,
            timeout=20,
        )

    def line(self, output: str, job: str) -> str:
        for line in output.splitlines():
            if line.startswith(f"{job}:"):
                return line
        self.fail(f"no {job} line in:\n{output}")


class SplitChoreTests(PreflightCase):
    def test_healthy_split_chores_with_a_legitimate_no_new_data_retrain(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok\nMeasured every enabled model.\n")
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: ok\nNo new labelled rows; unchanged.\n")
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("schedule split", self.line(result.stdout, "mode"))
        self.assertTrue(self.line(result.stdout, "health").startswith("health: ok"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: ok"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: no_new_data"))

    def test_missing_operator_token_is_a_prerequisite_not_a_stale_report(self) -> None:
        self.split_chores()
        self.env("OTHER=synthetic-secret-value\n")
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok\n")
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: ok\n")
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "health").startswith("health: missing_prerequisite"))
        self.assertIn("NURI_OPERATOR_TOKEN", self.line(result.stdout, "health"))
        self.assertNotIn("synthetic-secret-value", result.stdout + result.stderr)

    def test_missing_agent_credentials_block_pool_and_retrain_only(self) -> None:
        write(self.cron / "nuri-chores", "# split agent chores\n", 0o644)
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok\n")
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: ok\n")
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "health").startswith("health: ok"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: missing_prerequisite"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: missing_prerequisite"))
        self.assertIn("agent/router-key.sh", self.line(result.stdout, "pool"))

    def test_stale_or_missing_reports_are_reported_as_missed(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        write(self.reports / "chores" / "retrain-2026-02-01.md", "Result: ok\n")
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "health").startswith("health: missed"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: missed"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: missed"))

    def test_reported_failures_are_distinguished_from_missed_reports(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "fail", gates=False)
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: failed\nProbe failed for 3 models.\n")
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: failed\nRetrain failed, kept current artifact.\n")
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "health").startswith("health: failed"))
        self.assertIn("models_callable", self.line(result.stdout, "health"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: failed"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: failed"))
        self.assertNotIn("Probe failed for 3 models", result.stdout + result.stderr)

    def test_gate_rejection_keeps_the_served_version_and_is_healthy(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok\n")
        write(
            self.reports / "chores" / "retrain-2026-02-22.md",
            "Result: ok\nServed version unchanged, gate rejected the candidate.\n",
        )
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: ok"))


class LegacyCombinedJobTests(PreflightCase):
    def test_legacy_auto_report_covers_pool_and_retrain_without_split_reports(self) -> None:
        self.legacy_job()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(
            self.reports / f"auto-{NOW}.md",
            f"# Nuri auto-improve {NOW} — ok\n"
            "Probes: all ok\nPool changes: no change\nMeasure: measured 12/12 models\n"
            "Retrain: skipped, no new labelled or Pi rows\nPromote: kept current version\n",
        )
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("schedule legacy", self.line(result.stdout, "mode"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: ok"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: no_new_data"))

    def test_legacy_aborted_report_and_stale_report_are_classified(self) -> None:
        self.legacy_job()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(
            self.reports / f"auto-{NOW}.md",
            f"# Nuri auto-improve {NOW} — aborted\nMeasure: skipped\nRetrain: skipped\n",
        )
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: failed"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: failed"))

        (self.reports / f"auto-{NOW}.md").unlink()
        result = self.run_check()
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: missed"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: missed"))

    def test_no_installed_schedule_is_a_missing_prerequisite(self) -> None:
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        result = self.run_check()
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: missing_prerequisite"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: missing_prerequisite"))


if __name__ == "__main__":
    unittest.main()
