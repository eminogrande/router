"""Offline tests for the #462 single-self-check pilot plan and report.

Every example is synthetic and built in-code or from the authored synthetic
manifest. No network call, no live benchmark, no candidate code is executed.
Run: python3 -m unittest discover -s bench/nuri/tests -v
"""

from __future__ import annotations

import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import repo_tasks  # noqa: E402
import self_check_plan as pilot  # noqa: E402

MANIFEST = NURI_ROOT / "self_check_tasks.json"
PLAN_FILE = NURI_ROOT / "self_check_plan.json"
CONTROL = pilot.ARM_CONTROL
TREATMENT = pilot.ARM_TREATMENT


def load_plan() -> dict:
    return json.loads(PLAN_FILE.read_text(encoding="utf-8"))


def task_by_id(plan: dict) -> dict[str, dict]:
    return {task["task_id"]: task for task in plan["tasks"]}


def record(plan: dict, arm: str, task_id: str, passed: bool, **overrides) -> dict:
    task = task_by_id(plan)[task_id]
    row = {
        "source": "worker",
        "arm": arm,
        "task_id": task_id,
        "attempt": 1,
        "status": "completed",
        "response": pilot.demo_response(task, passed),
        "extra_tool_calls": 2,
        "extra_model_calls": 1,
        "elapsed_ms": 1000.0,
        "cost_usd": 0.01,
        "served_model": "worker-model-v1",
    }
    row.update(overrides)
    return row


def full_records(plan: dict, control_fail: set[str], treatment_fail: set[str]) -> list[dict]:
    rows = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        rows.append(record(plan, CONTROL, task_id, task_id not in control_fail))
        rows.append(record(plan, TREATMENT, task_id, task_id not in treatment_fail))
    return rows


class PlanTests(unittest.TestCase):
    def test_committed_plan_matches_a_fresh_deterministic_build(self) -> None:
        fresh = pilot.build_plan(pilot.load_manifest(MANIFEST), pilot.DEFAULT_SEED)
        committed = load_plan()
        self.assertEqual(fresh, committed, "the committed plan is stale or not deterministic")

    def test_both_arms_run_every_task_with_balanced_order(self) -> None:
        plan = load_plan()
        task_ids = [task["task_id"] for task in plan["tasks"]]
        for arm in (CONTROL, TREATMENT):
            arm_tasks = sorted(run["task_id"] for run in plan["runs"] if run["arm"] == arm)
            self.assertEqual(arm_tasks, sorted(task_ids))
        counts = plan["balance"]["arm_first_counts"]
        self.assertEqual(counts[CONTROL], counts[TREATMENT])
        for difficulty, by_arm in plan["balance"]["arm_first_by_difficulty"].items():
            with self.subTest(difficulty=difficulty):
                self.assertEqual(by_arm[CONTROL], by_arm[TREATMENT])
                self.assertGreater(by_arm[CONTROL], 0)

    def test_difficulty_labels_are_frozen_on_every_difficulty(self) -> None:
        plan = load_plan()
        labels = plan["freeze"]["difficulty_labels"]["labels"]
        self.assertEqual(set(labels.values()), {"easy", "medium", "hard"})
        self.assertEqual(set(labels), {task["task_id"] for task in plan["tasks"]})

    def test_requested_output_format_and_checks_are_identical_across_arms(self) -> None:
        plan = load_plan()
        formats = plan["freeze"]["requested_output_format"]["formats"]
        self.assertTrue(all(formats.values()))
        for task in plan["tasks"]:
            task_id = task["task_id"]
            task_format = formats[task_id]
            with self.subTest(task=task_id):
                self.assertEqual(task["requested_output_format"], task_format)
                control_brief = pilot._brief(
                    {"_fixture_data": {"prompt": task["prompt_body"], "output_format": task_format}},
                    CONTROL,
                )
                treatment_brief = pilot._brief(
                    {"_fixture_data": {"prompt": task["prompt_body"], "output_format": task_format}},
                    TREATMENT,
                )
                self.assertEqual(treatment_brief, f"{control_brief}\n\n{pilot.SELF_CHECK_INSTRUCTION}")
                self.assertTrue(task["brief_diff_is_self_check_only"])

    def test_acceptance_checks_are_the_reused_repo_tasks_oracles(self) -> None:
        plan = load_plan()
        for task in plan["tasks"]:
            grader_task = pilot._grader_task(task)
            result = repo_tasks.evaluate_response(grader_task, {})
            names = [check["name"] for check in result["checks"]]
            with self.subTest(task=task["task_id"]):
                self.assertEqual(names, task["acceptance_checks"])
                self.assertIn(task["oracle_type"], names)

    def test_passing_answers_satisfy_every_shared_check(self) -> None:
        plan = load_plan()
        for task in plan["tasks"]:
            good = pilot.demo_response(task, True)
            bad = pilot.demo_response(task, False)
            with self.subTest(task=task["task_id"]):
                self.assertIs(pilot._grade(task, {"response": good}), True)
                self.assertIs(pilot._grade(task, {"response": bad}), False)


class ReportTests(unittest.TestCase):
    def test_fail_and_pass_are_counted_and_separated(self) -> None:
        plan = load_plan()
        failing = {task["task_id"] for task in plan["tasks"] if task["family"] in {"alias", "config"}}
        report, _ = pilot.build_report(plan, full_records(plan, failing, set()))
        self.assertEqual(report["arms"][CONTROL]["accepted_first_pass"], 8)
        self.assertEqual(report["arms"][CONTROL]["failed"], 4)
        self.assertEqual(report["arms"][TREATMENT]["accepted_first_pass"], 12)
        self.assertEqual(report["arms"][TREATMENT]["failed"], 0)
        claim = next(c for c in report["benefit_claims"] if c["metric"] == "accepted_first_pass")
        self.assertTrue(claim["supported"])
        self.assertEqual(claim["delta"], 4)
        self.assertEqual(report["by_difficulty"]["easy"][CONTROL]["accepted_first_pass"], 0)
        self.assertEqual(report["by_difficulty"]["easy"][TREATMENT]["accepted_first_pass"], 4)

    def test_incomplete_attempt_and_retry_are_not_first_pass(self) -> None:
        plan = load_plan()
        retry_task = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == retry_task and row["arm"] == CONTROL:
                row["status"] = "incomplete"
                row["truncated"] = True
                row["response"] = None
        rows.append(record(plan, CONTROL, retry_task, True, attempt=2))
        report, _ = pilot.build_report(plan, rows)
        control = report["arms"][CONTROL]
        self.assertEqual(control["accepted_first_pass"], 11)
        self.assertEqual(control["accepted_after_correction"], 1)
        self.assertEqual(control["retries"], 1)
        self.assertEqual(report["paired"]["pairs"], 12)
        self.assertEqual(report["paired"]["missing_control"], [])
        claim = next(c for c in report["benefit_claims"] if c["metric"] == "accepted_first_pass")
        self.assertTrue(claim["supported"])
        self.assertEqual(claim["delta"], 1)

    def test_truncation_on_the_final_attempt_is_incomplete_not_accepted(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == TREATMENT:
                row["status"] = "incomplete"
                row["truncated"] = True
                row["response"] = None
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][TREATMENT]["accepted_first_pass"], 11)
        self.assertEqual(report["arms"][TREATMENT]["incomplete"], 1)
        self.assertEqual(report["arms"][TREATMENT]["failed"], 0)

    def test_unknown_cost_and_extra_calls_never_become_a_benefit(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["arm"] == TREATMENT:
                row["cost_usd"] = None
                row["extra_tool_calls"] = None
        report, exit_code = pilot.build_report(plan, rows)
        treatment = report["arms"][TREATMENT]["metrics"]
        self.assertFalse(treatment["cost_usd"]["known"])
        self.assertIsNone(treatment["cost_usd"]["value"])
        self.assertFalse(treatment["extra_tool_calls"]["known"])
        for metric in ("cost_usd", "extra_tool_calls"):
            claim = next(c for c in report["benefit_claims"] if c["metric"] == metric)
            self.assertFalse(claim["supported"])
            self.assertIsNone(claim["delta"])
            self.assertIn("unknown", claim["reason"])
        self.assertEqual(report["paired"]["pairs"], 0)
        self.assertEqual(report["paired"]["verdict"], "insufficient")
        self.assertEqual(report["decision"]["recommendation"], "insufficient_evidence")
        self.assertEqual(exit_code, 2)

    def test_unknown_model_attribution_is_counted_as_unknown(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["arm"] == CONTROL:
                row["served_model"] = None
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][CONTROL]["unknown_model_attribution"], 12)
        self.assertEqual(report["arms"][TREATMENT]["unknown_model_attribution"], 0)
        self.assertTrue(report["paired"]["missing_control"])

    def test_a_worker_signal_is_named_as_a_signal_not_adoption(self) -> None:
        plan = load_plan()
        failing = {task["task_id"] for task in plan["tasks"] if task["variant"] == "B"}
        report, exit_code = pilot.build_report(plan, full_records(plan, failing, set()))
        self.assertEqual(report["source"], "worker")
        self.assertEqual(report["decision"]["recommendation"], "candidate_ahead_on_paired_evidence")
        self.assertEqual(report["decision"]["paired_report_decision"], "promote_candidate")
        self.assertIn("recommends nothing", report["decision"]["note"])
        self.assertEqual(exit_code, 0)

    def test_simulated_outcomes_are_labeled_and_never_recommend(self) -> None:
        plan = load_plan()
        rows = full_records(plan, {task["task_id"] for task in plan["tasks"]}, set())
        for row in rows:
            row["source"] = "simulated"
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["source"], "simulated")
        self.assertEqual(report["decision"]["recommendation"], "simulated_demo_no_conclusion")
        self.assertIn("not worker evidence", report["decision"]["reasons"][0])

    def test_self_check_findings_are_absent_for_the_control_arm(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][1]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == TREATMENT:
                row["self_check_finding"] = "missing_required_field"
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][TREATMENT]["self_check_findings_confirmed"], 1)
        self.assertIsNone(report["arms"][CONTROL]["self_check_findings_confirmed"])
        self.assertIn("no self-check step", report["arms"][CONTROL]["self_check_findings_note"])

    def test_tool_availability_and_intent_stay_separate_from_difficulty(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        for row in rows:
            row["tool_availability"] = "unavailable" if row["arm"] == CONTROL else "available"
            row["tool_intent"] = "read-only"
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][CONTROL]["tool_availability"], {"unavailable": 12})
        self.assertEqual(report["arms"][TREATMENT]["tool_availability"], {"available": 12})
        self.assertEqual(report["arms"][TREATMENT]["tool_intent"], {"read-only": 12})
        self.assertEqual(set(report["by_difficulty"]), {"easy", "medium", "hard"})

    def test_mixed_sources_and_duplicate_attempts_are_rejected(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        rows[0]["source"] = "simulated"
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, rows)
        rows = full_records(plan, set(), set())
        rows.append(record(plan, CONTROL, plan["tasks"][0]["task_id"], True, attempt=1))
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, rows)


class CliTests(unittest.TestCase):
    def _run(self, argv: list[str]) -> tuple[int, str, str]:
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = pilot.main(argv)
        return code, out.getvalue(), err.getvalue()

    def test_plan_and_report_round_trip(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            plan_path = Path(directory) / "plan.json"
            results_path = Path(directory) / "results.jsonl"
            report_path = Path(directory) / "report.json"
            markdown_path = Path(directory) / "report.md"
            code, _, _ = self._run(["plan", "--json-out", str(plan_path)])
            self.assertEqual(code, 0)
            plan = json.loads(plan_path.read_text(encoding="utf-8"))
            rows = full_records(plan, set(), {plan["tasks"][0]["task_id"]})
            results_path.write_text(
                "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
            )
            code, _, _ = self._run(
                [
                    "report",
                    "--plan",
                    str(plan_path),
                    "--results",
                    str(results_path),
                    "--json-out",
                    str(report_path),
                    "--markdown-out",
                    str(markdown_path),
                ]
            )
            report = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertEqual(report["source"], "worker")
            self.assertIn(code, (0, 2))
            self.assertIn("# Self-check pilot report", markdown_path.read_text(encoding="utf-8"))

    def test_mixed_source_results_file_exits_1(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        rows[0]["source"] = "simulated"
        with tempfile.TemporaryDirectory() as directory:
            results_path = Path(directory) / "results.jsonl"
            results_path.write_text(
                "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
            )
            code, _, err = self._run(["report", "--results", str(results_path)])
            self.assertEqual(code, 1)
            self.assertIn("simulated", err)


if __name__ == "__main__":
    unittest.main()
