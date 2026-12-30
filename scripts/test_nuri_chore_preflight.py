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
        value = {name: gates for name in ("models_callable", "routes_resolved", "answers_non_empty",
                                        "collapse_warning_clear", "route_p95_within_limit")}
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
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: no_new_data\nNo new labelled rows; unchanged.\n")
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("schedule split", self.line(result.stdout, "mode"))
        self.assertTrue(self.line(result.stdout, "health").startswith("health: ok"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: ok"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: no_new_data"))

    def test_conflicting_cron_layouts_fail(self) -> None:
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        self.split_chores()
        self.legacy_job()
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok")
        write(self.reports / "chores" / f"retrain-{NOW}.md", "Result: ok")
        result = self.run_check()
        self.assertEqual(result.returncode, 1)
        self.assertIn("conflict", self.line(result.stdout, "mode"))

    def test_coexisting_cron_layouts_fail_via_mode_even_with_healthy_reports(self) -> None:
        # Both layouts installed, but the split reports are fresh and healthy and
        # credentials are valid. The schedule conflict alone must fail the run via
        # the mode result, which main must include in its exit-code calculation.
        self.split_chores()
        self.legacy_job()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(self.reports / "chores" / f"pool-measure-{NOW}.md", "Result: ok\nMeasured every enabled model.\n")
        write(self.reports / "chores" / f"retrain-{NOW}.md", "Result: ok\nRetrained and promoted.\n")
        result = self.run_check()
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        mode_line = self.line(result.stdout, "mode")
        self.assertIn("conflict", mode_line)
        self.assertFalse(mode_line.startswith("mode: ok"))
        # Healthy reports stay healthy; the failing mode result is the only bad signal.
        self.assertTrue(self.line(result.stdout, "health").startswith("health: ok"))
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: ok"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: ok"))

    def test_split_results_come_from_header_only(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        pool = self.reports / "chores" / f"pool-measure-{NOW}.md"
        write(pool, "Result: ok\n- status: failed\n")
        write(self.reports / "chores" / f"retrain-{NOW}.md", "Result: ok\nNo new labelled rows. Evaluated cached candidate.")
        output = self.run_check().stdout
        self.assertIn("pool: ok", output)
        self.assertIn("retrain: ok", output)
        write(pool, "Started\n- status: ok\n")
        self.assertIn("pool: failed", self.run_check().stdout)

    def test_body_status_lines_cannot_flip_a_leading_ok_result(self) -> None:
        # A report that begins with the result line keeps its classification; body
        # lines such as "- status: failed" for one probed model must not flip it.
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value\n")
        self.health(NOW, "pass")
        write(
            self.reports / "chores" / f"pool-measure-{NOW}.md",
            "Result: ok\n- status: failed\n- verdict: failed\noutcome: failed\nMeasured 12 models.\n",
        )
        write(
            self.reports / "chores" / f"retrain-{NOW}.md",
            "Result: ok\n- status: failed\nServed version unchanged; gate rejected candidate.\n",
        )
        result = self.run_check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(self.line(result.stdout, "pool").startswith("pool: ok"))
        self.assertTrue(self.line(result.stdout, "retrain").startswith("retrain: ok"))

    def test_pass_requires_today_and_complete_health_gates(self) -> None:
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        for payload in ({"status": "pass"}, {"date": NOW, "status": "pass", "gates": {"models_callable": True}}):
            write(self.reports / f"{NOW}.json", json.dumps(payload))
            self.assertIn("health: failed", self.run_check().stdout)

    def test_report_headers_match_the_expected_day(self) -> None:
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        self.legacy_job()
        for day in ("2026-02-22", "2026-02-24"):
            write(self.reports / f"{NOW}.md", f"# Nuri daily test {day} — PASS")
            write(self.reports / f"auto-{NOW}.md", f"# Nuri auto-improve {day} — ok\nMeasure: updated 3 models\n")
            output = self.run_check().stdout
            self.assertIn("health: failed", output)
            self.assertIn("pool: failed", output)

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

    def test_unrecognised_or_failed_pool_report_never_passes(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        self.health(NOW, "pass")
        write(self.reports / "chores" / "retrain-2026-02-22.md", "Result: no_new_data")
        for text in ("", "Started", "**Status:** FAILED", "Result: no new data",
                     "Result: ok\n" + "x" * 4200 + "\nResult: failed"):
            with self.subTest(text=text[:20]):
                write(self.reports / "chores" / f"pool-measure-{NOW}.md", text)
                result = self.run_check()
                self.assertEqual(result.returncode, 1)
                self.assertIn("pool: failed", result.stdout)
                self.assertIn("retrain: no_new_data", result.stdout)

    def test_health_never_echoes_unknown_gate_names_or_crashes_on_bad_data(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        for gates in ({"private-sentinel": False}, ["private-sentinel"]):
            with self.subTest(gates=type(gates).__name__):
                write(self.reports / f"{NOW}.json", json.dumps({"status": "fail", "gates": gates}))
                result = self.run_check()
                self.assertNotIn("private-sentinel", result.stdout + result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn("health: failed", result.stdout)

    def test_invalid_health_json_cannot_be_masked_by_markdown(self) -> None:
        self.split_chores()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        write(self.reports / f"{NOW}.md", f"# Nuri daily test {NOW} — PASS")
        for payload in ("{", '{"date":"2025-01-01","status":"pass"}',
                        '{"status":"pass","gates":{"models_callable":false}}'):
            write(self.reports / f"{NOW}.json", payload)
            self.assertIn("health: failed", self.run_check().stdout)

    def test_token_check_matches_first_assignment_read_by_agent_helper(self) -> None:
        self.split_chores()
        self.health(NOW, "pass")
        self.env("NURI_OPERATOR_TOKEN=\nNURI_OPERATOR_TOKEN=synthetic-value")
        self.assertIn("pool: missing_prerequisite", self.run_check().stdout)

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

    def test_legacy_measurement_requires_an_actual_update_in_latest_run(self) -> None:
        self.legacy_job()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        self.health(NOW, "pass")
        path = self.reports / f"auto-{NOW}.md"
        header = f"# Nuri auto-improve {NOW} — ok\n"
        success = header + "Measure: updated 3 model(s)\nRetrain: trained v1 on 100 rows\nPromote: kept v0, gate rejected v1\n"
        write(path, success)
        self.assertEqual(self.run_check().returncode, 0)
        for text in ("no model reached 3 samples; pool config unchanged",
                     "measurement unusable (incomplete); pool config unchanged",
                     "measured pool has no enabled model; unchanged"):
            write(path, success + header + "Measure: " + text + "\nRetrain: trained v1 on 100 rows\n")
            self.assertIn("pool: failed", self.run_check().stdout)
        write(path, success * 30 + header)
        self.assertIn("pool: missed", self.run_check().stdout)

    def test_missing_or_failed_promotion_gate_is_not_a_valid_rejection(self) -> None:
        self.legacy_job()
        self.env("NURI_OPERATOR_TOKEN=synthetic-value")
        path = self.reports / f"auto-{NOW}.md"
        header = f"# Nuri auto-improve {NOW} — ok\nRetrain: trained v1 on 100 rows\n"
        for reason in ("holdout or baseline metrics missing", "no route-latency sample",
                       "gate could not run", "env file rewrite refused", ""):
            with self.subTest(reason=reason):
                write(path, header + ("Promote: kept v0, " + reason if reason else ""))
                self.assertIn("retrain: failed", self.run_check().stdout)
        write(path, header.replace("trained v1 on 100 rows", "skipped, no new labelled or Pi rows")
              + "Promote: kept v0, gate could not run")
        self.assertIn("retrain: failed", self.run_check().stdout)
        write(path, header + "Promote: promoted v1 (was v0), gate passed")
        self.assertIn("retrain: ok", self.run_check().stdout)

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
