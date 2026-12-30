from __future__ import annotations

import contextlib
import copy
import io
import json
import subprocess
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

    def task_by_category(self, category: str) -> dict:
        return next(task for task in self.tasks if task["category"] == category)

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
        self.assertEqual(report["metrics"]["corrected_passed"], 0)
        self.assertTrue(all(item["passed"] for item in report["results"]))
        self.assertIsNone(report["metrics"]["cost_usd"])
        self.assertIsNone(report["metrics"]["served_model"])

    def test_wrong_and_incomplete_submissions_fail_every_task(self):
        for name in ("wrong", "incomplete"):
            report = repo_tasks.evaluate_submission(self.tasks, self.submission(name))
            self.assertEqual(report["metrics"]["first_pass_passed"], 0, name)
            self.assertEqual(report["metrics"]["final_success"], 0.0, name)
            self.assertTrue(all(not item["passed"] for item in report["results"]), name)

    def test_report_is_repeatable_and_records_known_metadata_only(self):
        data = self.submission("known_good")
        first = repo_tasks.evaluate_submission(self.tasks, data)
        second = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(first, second)
        data["metadata"] = {
            "correction_rounds": 0,
            "reviewer_findings": ["clarify wording"],
            "wall_time_seconds": 12.5,
            "cost_usd": 0.01,
            "served_model": "fixture-model",
        }
        report = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(report["metrics"]["served_model"], "fixture-model")
        self.assertEqual(report["metrics"]["correction_rounds"], 0)
        self.assertEqual(report["metrics"]["wall_time_seconds"], 12.5)

    def test_corrected_is_distinct_from_first_pass(self):
        data = self.submission("known_good")
        data["metadata"] = {"correction_rounds": 1}
        report = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(report["metrics"]["first_pass_passed"], 0)
        self.assertEqual(report["metrics"]["first_pass_success"], 0.0)
        self.assertEqual(report["metrics"]["corrected_passed"], 6)
        self.assertEqual(report["metrics"]["corrected_success"], 1.0)
        self.assertEqual(report["metrics"]["final_success"], 1.0)
        data["metadata"] = {}
        data["responses"]["rt-alias-01"]["corrected"] = True
        report = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertEqual(report["metrics"]["first_pass_passed"], 5)
        self.assertEqual(report["metrics"]["corrected_passed"], 1)
        self.assertEqual(report["metrics"]["corrected_tasks"], 1)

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

    def test_submission_task_id_must_match_when_present(self):
        task = self.task_by_category("new_model_alias")
        response = self.submission("known_good")["responses"][task["id"]]
        self.assertTrue(repo_tasks.evaluate_response(task, response)["passed"])
        response = dict(response, task_id="rt-other-99")
        result = repo_tasks.evaluate_response(task, response)
        self.assertFalse(result["passed"])
        self.assertIn("task_id", result["failure"])

    def test_bounded_read_happens_before_json_parse(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "huge.json"
            path.write_bytes(b"{" + b"x" * (repo_tasks.MAX_SUBMISSION_BYTES + 10))
            with self.assertRaises(repo_tasks.InvalidSubmission) as caught:
                repo_tasks.load_submission(path)
            self.assertIn("exceeds size limit", str(caught.exception))

    def test_parser_recursion_and_overflow_numbers_are_invalid_submissions(self):
        with tempfile.TemporaryDirectory() as directory:
            directory = Path(directory)
            deep = directory / "deep.json"
            deep.write_text("{" + "[" * 2000 + "]" * 2000 + "}", encoding="utf-8")
            with self.assertRaises(repo_tasks.InvalidSubmission):
                repo_tasks.load_submission(deep)
            overflow = directory / "overflow.json"
            overflow.write_text(
                '{"responses": {}, "metadata": {"cost_usd": 1e999}}', encoding="utf-8"
            )
            with self.assertRaises(repo_tasks.InvalidSubmission):
                repo_tasks.load_submission(overflow)
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                code = repo_tasks.main(["--submissions", str(deep)])
            self.assertEqual(code, 2)
            self.assertEqual(json.loads(stdout.getvalue())["status"], "blocked")

    def test_malformed_tools_turns_and_metadata_cannot_crash_or_leak(self):
        tool_task = self.task_by_category("tool_recovery")
        base_tool = copy.deepcopy(self.submission("known_good")["responses"][tool_task["id"]])
        self.assertTrue(repo_tasks.evaluate_response(tool_task, base_tool)["passed"])
        first, listing, read = base_tool["tool_calls"]
        for broken_calls in (
            [first, listing],
            [first, listing, dict(read, args={"path": "docs/other.md"})],
            [first, listing, dict(read, result="request_timeout_seconds: 99")],
            [first, listing, dict(read, is_error=True)],
            [first, {}],
        ):
            result = repo_tasks.evaluate_response(tool_task, dict(base_tool, tool_calls=broken_calls))
            self.assertFalse(result["passed"])
        base_tool["tool_calls"] = [first, listing, read]
        for broken in (
            dict(base_tool, tool_calls=None),
            dict(base_tool, tool_calls="bad"),
            dict(base_tool, tool_calls=[None, "bad"]),
            dict(base_tool, tool_calls=[first, {}]),
            dict(base_tool, status="failed_provider"),
        ):
            result = repo_tasks.evaluate_response(tool_task, broken)
            self.assertFalse(result["passed"])
        clarify_task = self.task_by_category("multi_turn_clarification")
        good = self.submission("known_good")["responses"][clarify_task["id"]]
        for bad_turns in (
            None,
            [None],
            [{"action": "ask_clarification", "question_topics": None}],
            [{"action": "ask_clarification", "question_topics": "target_field new_value"}],
        ):
            result = repo_tasks.evaluate_response(clarify_task, dict(good, turns=bad_turns))
            self.assertFalse(result["passed"])
        extra_wrong = dict(
            good,
            turns=good["turns"] + [{"action": "edit", "changes": {"request_timeout_seconds": 99}}],
        )
        self.assertFalse(repo_tasks.evaluate_response(clarify_task, extra_wrong)["passed"])
        bad_metadata = {
            "responses": self.submission("known_good")["responses"],
            "metadata": {
                "served_model": {"raw": "private-secret"},
                "cost_usd": True,
                "wall_time_seconds": "raw-secret",
                "reviewer_findings": "raw-secret",
                "correction_rounds": True,
                "extra": {"raw-secret": "leak"},
            },
        }
        report = repo_tasks.evaluate_submission(self.tasks, bad_metadata)
        encoded = json.dumps(report)
        self.assertNotIn("raw-secret", encoded)
        for key in ("served_model", "cost_usd", "wall_time_seconds", "reviewer_findings", "correction_rounds"):
            self.assertIsNone(report["metrics"][key], key)
        malformed = {
            "responses": {
                "rt-tool-recovery-05": {"status": "ok", "tool_calls": None},
                "rt-clarify-04": {"status": "ok", "turns": None},
            },
            "metadata": ["not", "a", "dict"],
        }
        report = repo_tasks.evaluate_submission(self.tasks, malformed)
        self.assertEqual(report["metrics"]["final_success"], 0.0)

    def test_booleans_do_not_match_integer_expected_data(self):
        clarify_task = copy.deepcopy(self.task_by_category("multi_turn_clarification"))
        clarify_task["oracle"]["expected_changes"] = {"request_timeout_seconds": 1}
        response = {
            "status": "ok",
            "turns": [
                {"action": "ask_clarification", "question_topics": ["target_field", "new_value"]},
                {"action": "edit", "changes": {"request_timeout_seconds": True}},
            ],
        }
        self.assertFalse(repo_tasks.evaluate_response(clarify_task, response)["passed"])
        no_change = copy.deepcopy(self.task_by_category("no_change_control"))
        bad = {"status": "no_change", "answer": {"valid": 1, "changed": 0}}
        self.assertFalse(repo_tasks.evaluate_response(no_change, bad)["passed"])
        bad = {"status": "no_change", "answer": {"valid": True, "changed": False}, "changes": {"x": True}}
        self.assertFalse(repo_tasks.evaluate_response(no_change, bad)["passed"])

    def test_blinded_packet_has_redacted_answer_and_input_without_ids_or_oracle(self):
        submission = self.submission("known_good")
        submission["submission_id"] = "submission-secret-id"
        submission["metadata"] = {"served_model": "metadata-secret"}
        submission["responses"]["rt-tool-recovery-05"]["metadata"] = {"raw": "response-secret"}
        packet = repo_tasks.blinded_packet(self.tasks, submission)
        self.assertEqual(len(packet["items"]), 6)
        body = json.dumps(packet["items"])
        for task in self.tasks:
            self.assertNotIn(task["id"], body)
        for secret in ("submission-secret-id", "metadata-secret", "response-secret", '"oracle"', '"metadata"', '"task_id"'):
            self.assertNotIn(secret, body)
        self.assertTrue(all(item["input"] for item in packet["items"]))
        self.assertTrue(all(item["answer"] for item in packet["items"]))
        report = repo_tasks.evaluate_submission(self.tasks, self.submission("known_good"))
        disputes = repo_tasks.blind_disagreements(packet, report, {"B-01": "fail", "B-02": "pass"})
        self.assertEqual(len(disputes), 1)
        self.assertEqual(disputes[0]["blinded_id"], "B-01")
        wrong_packet = repo_tasks.blinded_packet(self.tasks, self.submission("wrong"))
        self.assertNotEqual(json.dumps(packet["items"]), json.dumps(wrong_packet["items"]))

    def test_cli_blind_packet_requires_submission_and_rejects_bad_mixes(self):
        with tempfile.TemporaryDirectory() as directory:
            packet_path = Path(directory) / "packet.json"
            out = io.StringIO()
            with redirect_stdout(out):
                code = repo_tasks.main(
                    [
                        "--submissions", str(SUBMISSIONS / "known_good.json"),
                        "--blind-packet", str(packet_path),
                    ]
                )
            self.assertEqual(code, 0)
            packet = json.loads(packet_path.read_text(encoding="utf-8"))
            self.assertNotIn("mapping", packet)
            self.assertTrue(packet["items"][0]["answer"])
            self.assertTrue(packet["items"][0]["input"])
            bad_cases = [
                ["--blind-packet", str(packet_path)],
                ["--blind-reviews", str(packet_path), "--submissions", str(SUBMISSIONS / "known_good.json")],
                ["--require-isolation", "--submissions", str(SUBMISSIONS / "known_good.json"), "--blind-packet", str(packet_path)],
            ]
            for argv in bad_cases:
                with contextlib.redirect_stderr(io.StringIO()):
                    with self.assertRaises(SystemExit) as caught:
                        repo_tasks.main(argv)
                self.assertEqual(caught.exception.code, 2)

    def test_outputs_cannot_overwrite_inputs(self):
        with tempfile.TemporaryDirectory() as directory:
            submission = Path(directory) / "submission.json"
            submission.write_bytes((SUBMISSIONS / "known_good.json").read_bytes())
            original = submission.read_bytes()
            with contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    repo_tasks.main(["--submissions", str(submission), "--report", str(submission)])
            self.assertEqual(submission.read_bytes(), original)
            with contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    repo_tasks.main(
                        [
                            "--submissions", str(SUBMISSIONS / "known_good.json"),
                            "--blind-packet", str(repo_tasks.TASKS_FILE),
                        ]
                    )

    def test_outputs_cannot_overwrite_inputs_through_hard_links(self):
        with tempfile.TemporaryDirectory() as directory:
            submission = Path(directory) / "submission.json"
            submission.write_bytes((SUBMISSIONS / "known_good.json").read_bytes())
            alias = Path(directory) / "alias.json"
            alias.hardlink_to(submission)
            with contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    repo_tasks.main(["--submissions", str(submission), "--report", str(alias)])
            self.assertEqual(submission.read_bytes(), (SUBMISSIONS / "known_good.json").read_bytes())

    def test_missing_isolation_emits_blocked_result_even_with_json_only(self):
        with tempfile.TemporaryDirectory() as directory:
            report_path = Path(directory) / "blocked.json"
            stdout = io.StringIO()
            with patch.object(repo_tasks, "sandbox_available", return_value=False):
                with redirect_stdout(stdout):
                    code = repo_tasks.main(
                        [
                            "--submissions", str(SUBMISSIONS / "known_good.json"),
                            "--report", str(report_path),
                            "--json-only",
                            "--require-isolation",
                        ]
                    )
            self.assertEqual(code, 2)
            report = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertEqual(report["status"], "blocked")
            self.assertTrue(report["metrics"]["blocked"])

    def test_isolation_stages_minimal_files_without_host_repo_or_ambient_env(self):
        captured = {}

        def fake_run(cmd, **kwargs):
            captured["cmd"] = cmd
            captured["kwargs"] = kwargs
            bind_index = cmd.index("/work") - 1
            staging = Path(cmd[bind_index])
            captured["staging"] = staging
            captured["files"] = sorted(str(p.relative_to(staging)) for p in staging.rglob("*") if p.is_file())
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"schema_version": 1, "status": "ok"}), "")

        with tempfile.TemporaryDirectory() as directory:
            report_path = Path(directory) / "report.json"
            with patch.object(repo_tasks, "sandbox_available", return_value=True), patch.object(
                repo_tasks.subprocess, "run", side_effect=fake_run
            ):
                with redirect_stdout(io.StringIO()):
                    code = repo_tasks.main(
                        [
                            "--submissions", str(SUBMISSIONS / "known_good.json"),
                            "--report", str(report_path),
                            "--json-only",
                            "--require-isolation",
                        ]
                    )
            self.assertEqual(code, 0)
            self.assertTrue(report_path.exists())
        cmd = captured["cmd"]
        self.assertEqual(cmd[0], "bwrap")
        self.assertIn("--clearenv", cmd)
        self.assertNotIn(str(NURI_ROOT.parents[1]), " ".join(cmd))
        self.assertIn("repo_tasks.py", captured["files"])
        self.assertIn("tasks/tasks.json", captured["files"])
        self.assertIn("submission.json", captured["files"])
        self.assertTrue(any(name.startswith("tasks/fixtures/") for name in captured["files"]))
        self.assertFalse(any(".git" in name for name in captured["files"]))
        self.assertEqual(captured["kwargs"]["env"], repo_tasks.SANDBOX_ENV)
        self.assertEqual(captured["kwargs"]["timeout"], repo_tasks.SANDBOX_TIMEOUT_SECONDS)
        self.assertIs(captured["kwargs"]["preexec_fn"], repo_tasks._limit_resources)

    def test_alias_rejects_malformed_optional_tool_calls(self):
        task = self.task_by_category("new_model_alias")
        good = self.submission("known_good")["responses"][task["id"]]
        self.assertTrue(repo_tasks.evaluate_response(task, good)["passed"])
        for bad_calls in (None, "bad", [None], [{"name": "read_file", "args": {"path": "x"}, "is_error": "no"}]):
            result = repo_tasks.evaluate_response(task, dict(good, tool_calls=bad_calls))
            self.assertFalse(result["passed"])
            self.assertIn("tool_calls", result["failure"])

    def test_clarify_fixture_prompt_requires_status_and_turns(self):
        task = self.task_by_category("multi_turn_clarification")
        prompt = task["_fixture_data"]["prompt"]
        self.assertIn('status "ok"', prompt)
        self.assertIn("turns as a list", prompt)
        self.assertIn("Include no other keys", prompt)
        good = self.submission("known_good")["responses"][task["id"]]
        self.assertEqual(set(good) - {"task_id"}, {"status", "turns"})
        self.assertEqual(good["status"], "ok")
        self.assertTrue(repo_tasks.evaluate_response(task, good)["passed"])
        self.assertFalse(repo_tasks.evaluate_response(task, dict(good, turns=[{"action": "edit", "changes": {"request_timeout_seconds": 30}}] + good["turns"]))["passed"])

    def test_clarify_enforces_status_actions_and_no_changes(self):
        task = self.task_by_category("multi_turn_clarification")
        good = self.submission("known_good")["responses"][task["id"]]
        self.assertTrue(repo_tasks.evaluate_response(task, good)["passed"])
        bad_responses = (
            dict(good, status="failed_provider"),
            dict(good, changes={"request_timeout_seconds": 30}),
            dict(good, turns=good["turns"] + [{"action": "delete"}]),
            dict(good, turns=[good["turns"][0], {"action": "edit", "changes": {}}]),
            dict(
                good,
                turns=[{"action": "ask_clarification", "question_topics": ["target_field", "new_value"], "changes": {"x": 1}}, good["turns"][1]],
            ),
        )
        for response in bad_responses:
            self.assertFalse(repo_tasks.evaluate_response(task, response)["passed"])

    def test_tool_recovery_enforces_status_path_and_allowed_tools(self):
        task = self.task_by_category("tool_recovery")
        good = copy.deepcopy(self.submission("known_good")["responses"][task["id"]])
        self.assertTrue(repo_tasks.evaluate_response(task, good)["passed"])
        first, listing, read = good["tool_calls"]
        bad_responses = (
            dict(good, status="failed"),
            dict(good, status="failed_provider"),
            dict(good, changes={"x": 1}),
            dict(good, tool_calls=[dict(first, args={"path": "docs/other.md"}), listing, read]),
            dict(good, tool_calls=[first, dict(listing, name="other_tool"), read]),
        )
        for response in bad_responses:
            self.assertFalse(repo_tasks.evaluate_response(task, response)["passed"])

    def test_large_metadata_numbers_are_rejected_without_crashing(self):
        data = self.submission("known_good")
        data["metadata"] = {"cost_usd": 10**500, "wall_time_seconds": 10**500}
        report = repo_tasks.evaluate_submission(self.tasks, data)
        self.assertIsNone(report["metrics"]["cost_usd"])
        self.assertIsNone(report["metrics"]["wall_time_seconds"])

    def test_outputs_cannot_overwrite_manifest_fixtures(self):
        fixture = repo_tasks.ROOT / "fixtures" / "alias.json"
        original = fixture.read_bytes()
        with contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                repo_tasks.main(
                    [
                        "--submissions", str(SUBMISSIONS / "known_good.json"),
                        "--report", str(fixture),
                    ]
                )
        self.assertEqual(fixture.read_bytes(), original)

    def test_fixture_paths_reject_absolute_and_parent_traversal(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "fixtures").mkdir()
            fixture = root / "fixtures" / "alias.json"
            fixture.write_text('{"prompt": "p", "input": {}}', encoding="utf-8")
            base = json.loads(repo_tasks.TASKS_FILE.read_text(encoding="utf-8"))
            task = base["tasks"][0]
            for bad_fixture in ("fixtures/../fixtures/alias.json", str(fixture.resolve())):
                base["tasks"] = [dict(task, fixture=bad_fixture)]
                manifest = root / "tasks.json"
                manifest.write_text(json.dumps(base), encoding="utf-8")
                with self.assertRaises(ValueError):
                    repo_tasks.load_tasks(manifest)

    def test_resource_limits_are_bounded(self):
        calls = []

        class FakeResource:
            RLIMIT_CPU = 1
            RLIMIT_AS = 2
            RLIMIT_FSIZE = 3
            RLIMIT_NOFILE = 4
            RLIMIT_CORE = 5

            @staticmethod
            def setrlimit(which, value):
                calls.append((which, value))

        with patch.object(repo_tasks, "resource", FakeResource):
            repo_tasks._limit_resources()
        self.assertEqual(len(calls), 5)
        self.assertTrue(any(which == FakeResource.RLIMIT_AS and value[0] <= 256 << 20 for which, value in calls))
        self.assertTrue(any(which == FakeResource.RLIMIT_CPU and value[0] <= 10 for which, value in calls))


if __name__ == "__main__":
    unittest.main()
