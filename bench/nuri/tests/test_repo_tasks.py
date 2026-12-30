from __future__ import annotations

import io
import json
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import repo_tasks  # noqa: E402

EXPECTED_CATEGORIES = {
    "new_model_alias",
    "stale_configuration",
    "failing_tests",
    "multi_turn_clarification",
    "tool_recovery",
    "no_change_control",
}
SUBMISSIONS = NURI_ROOT / "repo_tasks" / "submissions"


class RepoTasksTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tasks = repo_tasks.load_tasks()

    def submission(self, name: str) -> dict:
        return repo_tasks.load_submission(SUBMISSIONS / f"{name}.json")

    def test_manifest_covers_required_pilot_categories_offline(self):
        self.assertEqual({task["category"] for task in self.tasks}, EXPECTED_CATEGORIES)
        self.assertEqual(len(self.tasks), 6)
        for task in self.tasks:
            self.assertTrue(task["required_behavior"])
            self.assertTrue(task["failure_mode"])
            self.assertTrue(task["_fixture_data"]["prompt"])
            self.assertNotIn("http://", json.dumps(task["_fixture_data"]))
            self.assertNotIn("https://", json.dumps(task["_fixture_data"]))

    def test_known_good_passes_all_tasks(self):
        report = repo_tasks.evaluate_submission(self.tasks, self.submission("known_good"))
        self.assertEqual(report["metrics"]["first_pass_passed"], 6)
        self.assertEqual(report["metrics"]["first_pass_success"], 1.0)
        self.assertTrue(all(item["passed"] for item in report["results"]))
        self.assertIsNone(report["metrics"]["cost_usd"])
        self.assertIsNone(report["metrics"]["served_model"])

    def test_wrong_and_incomplete_submissions_fail_every_task(self):
        for name in ("wrong", "incomplete"):
            report = repo_tasks.evaluate_submission(self.tasks, self.submission(name))
            self.assertEqual(report["metrics"]["first_pass_passed"], 0, name)
            self.assertTrue(all(not item["passed"] for item in report["results"]), name)

    def test_report_is_repeatable_and_records_known_metadata_only(self):
        data = self.submission("known_good")
        first = repo_tasks.evaluate_submission(self.tasks, data)
        second = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(first, second)
        data["metadata"] = {
            "correction_rounds": 1,
            "reviewer_findings": ["clarify wording"],
            "wall_time_seconds": 12.5,
            "cost_usd": 0.01,
            "served_model": "fixture-model",
        }
        report = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(report["metrics"]["served_model"], "fixture-model")
        self.assertEqual(report["metrics"]["correction_rounds"], 1)
        self.assertEqual(report["metrics"]["wall_time_seconds"], 12.5)

    def test_provider_and_tool_failures_are_distinguished(self):
        known = repo_tasks.evaluate_submission(self.tasks, self.submission("known_good"))
        wrong = repo_tasks.evaluate_submission(self.tasks, self.submission("wrong"))
        self.assertEqual(known["metrics"]["tool_failures"], 1)
        self.assertEqual(known["metrics"]["provider_failures"], 0)
        self.assertEqual(wrong["metrics"]["provider_failures"], 1)

    def test_submission_must_be_data_only(self):
        task = self.tasks[0]
        response = {"task_id": task["id"], "status": "ok", "answer": {"alias_map": object()}}
        result = repo_tasks.evaluate_response(task, response)
        self.assertFalse(result["passed"])
        self.assertIn("JSON data", result["failure"])
        deep: dict = {}
        cursor = deep
        for _ in range(25):
            cursor["x"] = {}
            cursor = cursor["x"]
        result = repo_tasks.evaluate_response(task, {"task_id": task["id"], "deep": deep})
        self.assertFalse(result["passed"])
        self.assertIn("nesting", result["failure"])

    def test_blinded_packet_hides_ids_and_reports_disagreement(self):
        packet = repo_tasks.blinded_packet(self.tasks)
        self.assertEqual(len(packet["items"]), 6)
        body = json.dumps(packet["items"])
        for task in self.tasks:
            self.assertNotIn(task["id"], body)
        report = repo_tasks.evaluate_submission(self.tasks, self.submission("known_good"))
        disputes = repo_tasks.blind_disagreements(packet, report, {"B-01": "fail", "B-02": "pass"})
        self.assertEqual(len(disputes), 1)
        self.assertEqual(disputes[0]["blinded_id"], "B-01")

    def test_missing_isolation_emits_blocked_result(self):
        with tempfile.TemporaryDirectory() as directory:
            report_path = Path(directory) / "blocked.json"
            stdout = io.StringIO()
            with patch.object(repo_tasks, "sandbox_available", return_value=False):
                with redirect_stdout(stdout):
                    code = repo_tasks.main(
                        [
                            "--submissions", str(SUBMISSIONS / "known_good.json"),
                            "--report", str(report_path),
                            "--require-isolation",
                        ]
                    )
            self.assertEqual(code, 2)
            report = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertEqual(report["status"], "blocked")
            self.assertTrue(report["metrics"]["blocked"])


if __name__ == "__main__":
    unittest.main()
