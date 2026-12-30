"""Offline tests for the #462 single-self-check pilot plan and report.

Every example is synthetic and built in-code or from the authored synthetic
manifest. No network call, no live benchmark, no candidate code is executed.
Run: python3 -m unittest discover -s bench/nuri/tests -v
"""

from __future__ import annotations

import contextlib
import copy
import io
import json
import shutil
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
        "tokens": 200,
        "elapsed_ms": 1000.0,
        "cost_usd": 0.01,
        "served_model": "worker-model-v1",
        "serving_route_verified": True,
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


def claim(report: dict, metric: str) -> dict:
    return next(c for c in report["benefit_claims"] if c["metric"] == metric)


def run_cli(argv: list[str]) -> tuple[int, str, str]:
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = pilot.main(argv)
    return code, out.getvalue(), err.getvalue()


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

    def test_briefs_carry_sanitized_input_and_never_the_oracle_or_labels(self) -> None:
        plan = load_plan()
        manifest = {task["id"]: task for task in pilot.load_manifest(MANIFEST)}
        briefs = {run["task_id"]: run["brief"] for run in plan["runs"] if run["arm"] == CONTROL}
        for task in plan["tasks"]:
            task_id = task["task_id"]
            brief = briefs[task_id]
            fixture = manifest[task_id]["_fixture_data"]
            with self.subTest(task=task_id):
                self.assertIn("Input:", brief)
                self.assertIn(json.dumps(fixture["input"], indent=2, sort_keys=True), brief)
                self.assertNotIn("oracle", brief.lower())
                self.assertNotIn("oracle_digest", brief)
                self.assertNotIn("acceptance_checks", brief)
                self.assertNotIn("difficulty", brief)
                self.assertNotIn("variant", brief)
                self.assertNotIn("expected_changes", brief)
                self.assertNotIn("expected_read_result", brief)
                expected = task["oracle"].get("expected")
                if expected is not None:
                    self.assertNotIn(
                        json.dumps(expected, sort_keys=True), brief,
                    )

    def test_every_brief_has_enough_information_to_solve_its_task(self) -> None:
        plan = load_plan()
        for run in plan["runs"]:
            task = next(item for item in plan["tasks"] if item["task_id"] == run["task_id"])
            with self.subTest(task=run["task_id"], arm=run["arm"]):
                self.assertEqual(pilot.brief_completeness(task, run["brief"]), [])

    def test_requested_output_format_and_checks_are_identical_across_arms(self) -> None:
        plan = load_plan()
        formats = plan["freeze"]["requested_output_format"]["formats"]
        self.assertTrue(all(formats.values()))
        for task in plan["tasks"]:
            task_id = task["task_id"]
            with self.subTest(task=task_id):
                self.assertEqual(task["requested_output_format"], formats[task_id])
                control_brief = pilot._brief(
                    {"_fixture_data": {"prompt": task["prompt_body"],
                                       "input": task["input"],
                                       "output_format": formats[task_id]}},
                    CONTROL,
                )
                treatment_brief = pilot._brief(
                    {"_fixture_data": {"prompt": task["prompt_body"],
                                       "input": task["input"],
                                       "output_format": formats[task_id]}},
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
    def test_plan_is_verified_against_manifest_seed_and_digests(self) -> None:
        plan = load_plan()
        self.assertEqual(pilot.verify_plan(copy.deepcopy(plan), MANIFEST), plan)
        for mutation, label in (
            (lambda p: p.update(seed=p["seed"] + 1), "seed"),
            (lambda p: p["tasks"][0].update(difficulty="hard"), "difficulty"),
            (lambda p: p["freeze"]["difficulty_labels"].update(digest="deadbeef"), "digest"),
            (lambda p: p["runs"][0].update(brief=p["runs"][0]["brief"] + " extra"), "brief"),
        ):
            broken = copy.deepcopy(plan)
            mutation(broken)
            with self.subTest(field=label):
                with self.assertRaises(pilot.InputError):
                    pilot.build_report(broken, full_records(plan, set(), set()), MANIFEST)

    def test_fail_and_pass_are_counted_and_separated(self) -> None:
        plan = load_plan()
        failing = {task["task_id"] for task in plan["tasks"] if task["family"] in {"alias", "config"}}
        report, _ = pilot.build_report(plan, full_records(plan, failing, set()))
        self.assertEqual(report["arms"][CONTROL]["accepted_first_pass"], 8)
        self.assertEqual(report["arms"][CONTROL]["failed"], 4)
        self.assertEqual(report["arms"][TREATMENT]["accepted_first_pass"], 12)
        self.assertEqual(report["arms"][TREATMENT]["failed"], 0)
        first = claim(report, "accepted_first_pass")
        self.assertTrue(first["supported"])
        self.assertEqual(first["delta"], 4)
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
        self.assertEqual(control["restarts"], 1)
        self.assertEqual(control["failed"], 0)
        self.assertEqual(report["paired"]["pairs"], 12)
        first = claim(report, "accepted_first_pass")
        self.assertTrue(first["supported"])
        self.assertEqual(first["delta"], 1)

    def test_truncated_completed_attempt_never_gets_any_credit(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == TREATMENT:
                row["truncated"] = True
                row["served_model"] = "auto"
                row["self_check_finding"] = "missing_required_field"
        report, _ = pilot.build_report(plan, rows)
        treatment = report["arms"][TREATMENT]
        self.assertEqual(treatment["accepted_first_pass"], 11)
        self.assertEqual(treatment["accepted_after_correction"], 0)
        self.assertEqual(treatment["incomplete"], 1)
        self.assertEqual(treatment["failed"], 0)
        self.assertEqual(treatment["unknown_model_attribution"], 1)
        self.assertEqual(treatment["self_reported_findings"], 1)
        self.assertEqual(treatment["independently_confirmed_findings"], 0)
        self.assertEqual(report["by_difficulty"]["easy"][TREATMENT]["accepted_first_pass"], 3)

    def test_invalid_booleans_are_rejected(self) -> None:
        plan = load_plan()
        for field, value in (("truncated", "yes"), ("serving_route_verified", 1)):
            rows = full_records(plan, set(), set())
            rows[0][field] = value
            with self.subTest(field=field):
                with self.assertRaises(pilot.InputError):
                    pilot.build_report(plan, rows)

    def test_self_reported_finding_is_not_verified_by_a_passing_answer(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][1]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == TREATMENT:
                row["self_check_finding"] = "missing_required_field"
        report, _ = pilot.build_report(plan, rows)
        treatment = report["arms"][TREATMENT]
        self.assertEqual(treatment["self_reported_findings"], 1)
        self.assertEqual(treatment["independently_confirmed_findings"], 0)
        self.assertIsNone(report["arms"][CONTROL]["self_reported_findings"])
        self.assertIn("no self-check step", report["arms"][CONTROL]["self_check_note"])
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == TREATMENT:
                row["independent_review"] = "confirmed"
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][TREATMENT]["independently_confirmed_findings"], 1)

    def test_auto_alias_and_unverified_routes_are_unknown_attribution(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["arm"] == CONTROL:
                row["served_model"] = "auto"
                row["serving_route_verified"] = True
            else:
                row["served_model"] = "worker-model-v1"
                row["serving_route_verified"] = False
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["arms"][CONTROL]["unknown_model_attribution"], 12)
        self.assertEqual(report["arms"][TREATMENT]["unknown_model_attribution"], 12)
        self.assertEqual(report["paired"]["pairs"], 0)
        self.assertTrue(report["paired"]["missing_control"])
        self.assertTrue(report["paired"]["missing_treatment"])

    def test_attempts_must_be_contiguous_and_out_of_budget_gets_no_credit(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        orphan = record(plan, TREATMENT, task_id, True, attempt=3)
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, [row for row in rows if not (
                row["arm"] == TREATMENT and row["task_id"] == task_id)] + [orphan])
        rows = full_records(plan, set(), set())
        rows.append(record(plan, TREATMENT, task_id, False, attempt=2))
        rows.append(record(plan, TREATMENT, task_id, True, attempt=3))
        report, exit_code = pilot.build_report(plan, rows)
        treatment = report["arms"][TREATMENT]
        self.assertEqual(treatment["out_of_budget"], 1)
        self.assertEqual(treatment["accepted_first_pass"], 11)
        self.assertEqual(treatment["accepted_after_correction"], 0)
        self.assertIn(
            report["decision"]["recommendation"], ("inconclusive", "insufficient_evidence")
        )
        self.assertEqual(exit_code, 2)

    def test_tool_call_over_limit_is_out_of_budget(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == CONTROL:
                row["extra_tool_calls"] = plan["limits"]["max_tool_calls"] + 1
        report, _ = pilot.build_report(plan, rows)
        control = report["arms"][CONTROL]
        self.assertEqual(control["out_of_budget"], 1)
        self.assertEqual(control["accepted_first_pass"], 11)

    def test_metrics_accumulate_over_all_attempts_and_cost_per_accepted(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        for row in rows:
            if row["task_id"] == task_id and row["arm"] == CONTROL:
                row.update(
                    {
                        "status": "completed",
                        "response": pilot.demo_response(task_by_id(plan)[task_id], False),
                        "extra_tool_calls": 2,
                        "extra_model_calls": 1,
                        "tokens": 100,
                        "elapsed_ms": 1000.0,
                        "cost_usd": 0.02,
                    }
                )
                first = row
        rows.append(
            record(
                plan,
                CONTROL,
                task_id,
                True,
                attempt=2,
                extra_tool_calls=1,
                extra_model_calls=1,
                tokens=50,
                elapsed_ms=500.0,
                cost_usd=0.03,
            )
        )
        report, _ = pilot.build_report(plan, rows)
        control = report["arms"][CONTROL]
        self.assertEqual(control["accepted_first_pass"], 11)
        self.assertEqual(control["accepted_after_correction"], 1)
        self.assertEqual(control["total_accepted"], 12)
        self.assertEqual(control["metrics"]["extra_tool_calls"]["value"], 25)
        self.assertEqual(control["metrics"]["extra_model_calls"]["value"], 13)
        self.assertEqual(control["metrics"]["tokens"]["value"], 2350)
        self.assertEqual(control["metrics"]["elapsed_ms"]["value"], 12500.0)
        self.assertAlmostEqual(control["metrics"]["cost_usd"]["value"], 0.16)
        self.assertAlmostEqual(control["metrics"]["cost_per_accepted"]["value"], 0.16 / 12)
        self.assertEqual(control["restarts"], 1)
        self.assertEqual(first["attempt"], 1)

    def test_unknown_on_any_attempt_propagates_to_the_arm(self) -> None:
        plan = load_plan()
        task_id = plan["tasks"][0]["task_id"]
        rows = full_records(plan, set(), set())
        rows = [row for row in rows if not (row["arm"] == TREATMENT and row["task_id"] == task_id)]
        rows.append(record(plan, TREATMENT, task_id, False, cost_usd=0.02))
        rows.append(record(plan, TREATMENT, task_id, True, attempt=2, cost_usd=None))
        report, _ = pilot.build_report(plan, rows)
        treatment = report["arms"][TREATMENT]
        self.assertFalse(treatment["metrics"]["cost_usd"]["known"])
        self.assertIsNone(treatment["metrics"]["cost_usd"]["value"])
        self.assertFalse(treatment["metrics"]["cost_per_accepted"]["known"])
        self.assertFalse(claim(report, "cost_usd")["supported"])
        self.assertIsNone(claim(report, "cost_usd")["delta"])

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
            entry = claim(report, metric)
            self.assertFalse(entry["supported"])
            self.assertIsNone(entry["delta"])
            self.assertIn("unknown", entry["reason"])
        self.assertIn(
            report["decision"]["recommendation"], ("inconclusive", "insufficient_evidence")
        )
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

    def test_a_worker_regression_is_preserved_in_the_recommendation(self) -> None:
        plan = load_plan()
        failing = {task["task_id"] for task in plan["tasks"] if task["variant"] == "A"}
        report, exit_code = pilot.build_report(plan, full_records(plan, set(), failing))
        self.assertEqual(report["decision"]["paired_report_decision"], "reject_regression")
        self.assertEqual(report["decision"]["recommendation"], "reject_regression")
        self.assertEqual(exit_code, 2)

    def test_simulated_outcomes_never_support_a_claim_or_a_promotion(self) -> None:
        plan = load_plan()
        failing = {task["task_id"] for task in plan["tasks"] if task["variant"] == "B"}
        rows = full_records(plan, failing, set())
        for row in rows:
            row["source"] = "simulated"
        report, _ = pilot.build_report(plan, rows)
        self.assertEqual(report["source"], "simulated")
        self.assertEqual(report["decision"]["recommendation"], "simulated_demo_no_conclusion")
        self.assertEqual(report["decision"]["paired_report_decision"], "simulated_not_evaluated")
        self.assertEqual(report["paired"]["verdict"], "simulated_not_evaluated")
        for entry in report["benefit_claims"]:
            with self.subTest(metric=entry["metric"]):
                self.assertFalse(entry["supported"])
                self.assertIsNone(entry["delta"])
        self.assertIn("not worker evidence", report["decision"]["reasons"][0])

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

    def test_mixed_sources_duplicates_and_outside_tasks_are_rejected(self) -> None:
        plan = load_plan()
        rows = full_records(plan, set(), set())
        rows[0]["source"] = "simulated"
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, rows)
        rows = full_records(plan, set(), set())
        rows.append(record(plan, CONTROL, plan["tasks"][0]["task_id"], True, attempt=1))
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, rows)
        rows = full_records(plan, set(), set())
        rows[0]["task_id"] = "sc-does-not-exist"
        with self.assertRaises(pilot.InputError):
            pilot.build_report(plan, rows)


class CliTests(unittest.TestCase):
    def _run(self, argv: list[str]) -> tuple[int, str, str]:
        return run_cli(argv)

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

    def test_cli_rejects_mixed_sources_bad_attempts_and_stale_plans(self) -> None:
        plan = load_plan()
        with tempfile.TemporaryDirectory() as directory:
            results_path = Path(directory) / "results.jsonl"

            rows = full_records(plan, set(), set())
            rows[0]["source"] = "simulated"
            results_path.write_text(
                "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
            )
            code, _, err = self._run(["report", "--results", str(results_path)])
            self.assertEqual(code, 1)
            self.assertIn("simulated", err)

            task_id = plan["tasks"][0]["task_id"]
            rows = [row for row in full_records(plan, set(), set()) if not (
                row["arm"] == TREATMENT and row["task_id"] == task_id)]
            rows.append(record(plan, TREATMENT, task_id, True, attempt=3))
            results_path.write_text(
                "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
            )
            code, _, err = self._run(["report", "--results", str(results_path)])
            self.assertEqual(code, 1)
            self.assertIn("contiguous", err)

            stale = copy.deepcopy(plan)
            stale["seed"] = plan["seed"] + 1
            plan_path = Path(directory) / "stale.json"
            plan_path.write_text(json.dumps(stale), encoding="utf-8")
            results_path.write_text(
                "\n".join(json.dumps(row) for row in full_records(plan, set(), set())) + "\n",
                encoding="utf-8",
            )
            code, _, err = self._run(
                ["report", "--plan", str(plan_path), "--results", str(results_path)]
            )
            self.assertEqual(code, 1)
            self.assertIn("plan", err)


class ReviewCounterexampleTests(unittest.TestCase):
    """Counterexamples from the independent review of #466 (head 320c50716)."""

    @classmethod
    def setUpClass(cls) -> None:
        cls.plan = load_plan()
        cls.ids = [task["task_id"] for task in cls.plan["tasks"]]

    def _report(self, rows: list[dict]) -> tuple[dict, int]:
        return pilot.build_report(self.plan, rows)

    def _run(self, argv: list[str]) -> tuple[int, str, str]:
        return run_cli(argv)

    def test_b1_truncated_attempt_cannot_produce_a_promotion(self) -> None:
        failing = set(self.ids[:4])
        rows = full_records(self.plan, failing, set())
        rows = [row for row in rows if not (row["arm"] == CONTROL and row["task_id"] == self.ids[4])]
        rows.append(
            record(self.plan, CONTROL, self.ids[4], True, truncated=True, self_check_finding=None)
        )
        report, exit_code = self._report(rows)
        self.assertNotEqual(report["decision"]["recommendation"], "candidate_ahead_on_paired_evidence")
        self.assertNotEqual(report["decision"]["paired_report_decision"], "promote_candidate")
        self.assertEqual(exit_code, 2)
        control_rows = [
            r for r in report["paired"]["rows"][CONTROL] if r["task_id"] == self.ids[4]
        ]
        self.assertEqual(control_rows[0]["status"], "failed")
        self.assertEqual(control_rows[0]["failure_kind"], "measurement")

    def test_b2_failed_status_counts_as_failed_and_keeps_failure_kind(self) -> None:
        rows = full_records(self.plan, set(), set())
        for row in rows:
            if row["arm"] == CONTROL and row["task_id"] == self.ids[0]:
                row.update(status="failed", failure_kind="provider", response=None)
            if row["arm"] == CONTROL and row["task_id"] == self.ids[1]:
                row.update(status="failed", failure_kind="wrong_answer", response=None)
        report, _ = self._report(rows)
        control = report["arms"][CONTROL]
        self.assertEqual(control["failed"], 2)
        self.assertEqual(control["incomplete"], 0)
        self.assertEqual(control["failure_kinds"], {"provider": 1, "wrong_answer": 1})
        kinds = {
            r["task_id"]: r.get("failure_kind")
            for r in report["paired"]["rows"][CONTROL]
        }
        self.assertEqual(kinds[self.ids[0]], "provider")
        self.assertEqual(kinds[self.ids[1]], "wrong_answer")
        control_summary = report["paired"]["arm_summaries"]["incumbent"]
        self.assertEqual(control_summary["endpoint_failures"], 1)
        self.assertEqual(control_summary["wrong_answers"], 1)

    def test_b3_attribution_requires_every_attempt_verified(self) -> None:
        rows = full_records(self.plan, set(), set())
        rows = [row for row in rows if not (row["arm"] == TREATMENT and row["task_id"] == self.ids[0])]
        rows.append(record(self.plan, TREATMENT, self.ids[0], False, served_model="auto"))
        rows.append(
            record(self.plan, TREATMENT, self.ids[0], True, attempt=2, served_model="worker-model-v1")
        )
        report, _ = self._report(rows)
        self.assertEqual(report["arms"][TREATMENT]["unknown_model_attribution"], 1)
        self.assertIn(self.ids[0], report["paired"]["missing_treatment"])
        self.assertEqual(report["paired"]["pairs"], len(self.ids) - 1)

    def test_b4_unknown_attribution_withholds_comparative_claims(self) -> None:
        failing = set(self.ids[:4])
        rows = full_records(self.plan, failing, set())
        for row in rows:
            row["served_model"] = "auto"
        report, exit_code = self._report(rows)
        self.assertEqual(report["paired"]["pairs"], 0)
        self.assertEqual(exit_code, 2)
        self.assertFalse(claim(report, "accepted_first_pass")["supported"])
        self.assertIsNone(claim(report, "accepted_first_pass")["delta"])
        self.assertFalse(claim(report, "cost_usd")["supported"])
        self.assertFalse(claim(report, "extra_tool_calls")["supported"])
        first_pass = report["descriptive_first_pass"]
        self.assertIsNone(first_pass["mean_first_pass_diff"])
        self.assertIsNone(first_pass["ci95"])
        self.assertEqual(
            first_pass["per_arm"][CONTROL]["accepted_first_pass"], len(self.ids) - 4
        )
        self.assertTrue(all(not c["supported"] for c in report["benefit_claims"]))
    def test_b5_cli_rejects_outputs_that_alias_inputs_or_each_other(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = root / "tasks.json"
            shutil.copytree(NURI_ROOT / "self_check_fixtures", root / "self_check_fixtures")
            manifest.write_text(MANIFEST.read_text(encoding="utf-8"), encoding="utf-8")
            before = manifest.read_bytes()
            code, _, err = self._run(
                ["plan", "--manifest", str(manifest), "--json-out", str(manifest)]
            )
            self.assertEqual(code, 1)
            self.assertIn("aliases", err)
            self.assertEqual(manifest.read_bytes(), before)

            alias = root / "tasks-alias.json"
            alias.symlink_to(manifest)
            code, _, err = self._run(
                ["plan", "--manifest", str(manifest), "--json-out", str(alias)]
            )
            self.assertEqual(code, 1)
            self.assertEqual(manifest.read_bytes(), before)

            hardlink = root / "tasks-hard.json"
            hardlink.hardlink_to(manifest)
            code, _, _ = self._run(
                ["plan", "--manifest", str(manifest), "--json-out", str(hardlink)]
            )
            self.assertEqual(code, 1)
            self.assertEqual(manifest.read_bytes(), before)

            plan_path = root / "plan.json"
            results_path = root / "results.jsonl"
            report_path = root / "report.json"
            self._run(["plan", "--manifest", str(manifest), "--json-out", str(plan_path)])
            plan = json.loads(plan_path.read_text(encoding="utf-8"))
            rows = full_records(plan, set(), set())
            results_path.write_text(
                "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
            )
            results_before = results_path.read_bytes()
            plan_before = plan_path.read_bytes()
            code, _, _ = self._run(
                [
                    "report", "--manifest", str(manifest), "--plan", str(plan_path),
                    "--results", str(results_path), "--json-out", str(results_path),
                ]
            )
            self.assertEqual(code, 1)
            self.assertEqual(results_path.read_bytes(), results_before)
            code, _, _ = self._run(
                [
                    "report", "--manifest", str(manifest), "--plan", str(plan_path),
                    "--results", str(results_path),
                    "--json-out", str(report_path),
                    "--markdown-out", str(report_path),
                ]
            )
            self.assertEqual(code, 1)
            self.assertFalse(report_path.exists())
            code, _, _ = self._run(
                ["demo", "--manifest", str(manifest), "--plan", str(plan_path),
                 "--json-out", str(plan_path)]
            )
            self.assertEqual(code, 1)
            self.assertEqual(plan_path.read_bytes(), plan_before)

    def test_b6_finding_on_an_earlier_attempt_survives_a_retry(self) -> None:
        rows = full_records(self.plan, set(), set())
        rows = [row for row in rows if not (row["arm"] == TREATMENT and row["task_id"] == self.ids[0])]
        rows.append(
            record(
                self.plan, TREATMENT, self.ids[0], False, status="failed", failure_kind="wrong_answer",
                response=None, self_check_finding="missing_required_field",
                independent_review="confirmed",
            )
        )
        rows.append(
            record(self.plan, TREATMENT, self.ids[0], True, attempt=2, self_check_finding=None)
        )
        report, _ = self._report(rows)
        treatment = report["arms"][TREATMENT]
        self.assertEqual(treatment["self_reported_findings"], 1)
        self.assertEqual(treatment["independently_confirmed_findings"], 1)
        self.assertEqual(
            treatment["independently_confirmed_defect_ids"],
            {self.ids[0]: ["missing_required_field"]},
        )
        report, _ = self._report(
            [dict(row, independent_review=None) if row.get("self_check_finding") else row for row in rows]
        )
        treatment = report["arms"][TREATMENT]
        self.assertEqual(treatment["self_reported_findings"], 1)
        self.assertEqual(treatment["independently_confirmed_findings"], 0)

    def test_b7_free_text_and_no_defect_sentinels_are_rejected(self) -> None:
        rows = full_records(self.plan, set(), set())
        for row in rows:
            if row["arm"] == TREATMENT:
                row["self_check_finding"] = "missing_required_field"
        probe = next(row for row in rows if row["arm"] == TREATMENT)
        with tempfile.TemporaryDirectory() as directory:
            results_path = Path(directory) / "results.jsonl"
            for bad in ("No defect", "the model missed a field", "", "unknown-defect"):
                with self.subTest(finding=bad):
                    probe["self_check_finding"] = bad
                    results_path.write_text(
                        "\n".join(json.dumps(row) for row in rows) + "\n", encoding="utf-8"
                    )
                    code, _, err = self._run(["report", "--results", str(results_path)])
                    self.assertEqual(code, 1)
                    self.assertIn("defect", err.lower())
            probe["self_check_finding"] = "missing_required_field"
            self.assertEqual(self._report(rows)[0]["arms"][TREATMENT]["self_reported_findings"], 12)
            control_rows = [row for row in rows if row["arm"] == CONTROL]
            control_rows[0]["self_check_finding"] = "missing_required_field"
            with self.assertRaises(pilot.InputError):
                self._report(rows)
        self.assertEqual(sorted(self.plan["defect_ids"]), sorted(pilot.DEFECT_IDS))

    def test_unknown_grade_is_not_counted_as_a_definite_failure(self) -> None:
        rows = full_records(self.plan, set(), set())
        for row in rows:
            if row["arm"] == CONTROL and row["task_id"] == self.ids[0]:
                row["response"] = {"nonsense": True}
        report, _ = self._report(rows)
        control = report["arms"][CONTROL]
        self.assertEqual(control["failed"], 0)
        self.assertEqual(control["unknown_grading"], 1)
        row = next(
            r for r in report["paired"]["rows"][CONTROL] if r["task_id"] == self.ids[0]
        )
        self.assertEqual((row["status"], row["failure_kind"]), ("failed", "measurement"))


if __name__ == "__main__":
    unittest.main()
