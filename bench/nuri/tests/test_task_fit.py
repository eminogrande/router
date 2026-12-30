import json
import random
import sys
import unittest
from contextlib import redirect_stdout
from dataclasses import replace
from io import StringIO
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import task_fit  # noqa: E402


class TaskFitRegressionTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.table = task_fit.synthetic_table()
        cls.report = task_fit.evaluate_policy()
        cls.rows = {row["task_id"]: row for row in cls.report["tasks"]}
        cls.core = [row for row in cls.report["tasks"] if row["core"]]

    def test_healthy_choice_follows_each_tasks_independent_outcome(self):
        expected = {
            "easy_edit": task_fit.QUICK,
            "medium_coding": task_fit.CODER,
            "medium_diagnosis": task_fit.CODER,
            "hard_reasoning": task_fit.REASONER,
            "hard_tools": task_fit.TOOLER,
        }
        tasks = {task.task_id: task for task in task_fit.synthetic_tasks()}
        for row in self.core:
            self.assertEqual(row["first_choice"]["model"], expected[row["category"]], row["task_id"])
            self.assertEqual(row["first_choice"]["model"], row["best_observed_model"], row["task_id"])
            # Reported quality is the authored outcome, never a scorer score
            # or the scorer's estimated cost.
            self.assertEqual(
                row["first_choice"]["quality"],
                task_fit.observed(tasks[row["task_id"]], row["first_choice"]["model"])["quality"],
                row["task_id"],
            )
            self.assertFalse(row["scoring_miss_at_expected_domain"], row["task_id"])
            self.assertTrue(row["recovered"], row["task_id"])
            self.assertFalse(row["recovery_blocked"], row["task_id"])
        self.assertTrue(self.report["passes"])
        self.assertTrue(all(self.report["checks"].values()))

    def test_first_choice_fallback_quality_and_speed_stay_separate(self):
        totals = self.report["totals"]
        self.assertGreaterEqual(totals["first_choice"]["mean_quality"], 0.90)
        self.assertGreaterEqual(totals["first_choice"]["hard_mean_quality"], 0.85)
        self.assertEqual(totals["fallback"]["completion_rate"], 1.0)
        self.assertEqual(totals["recovery_rate"], 1.0)
        self.assertEqual(totals["recovery_blocked_rate"], 0.0)
        self.assertIn("blocked_recovery_never_recovers", self.report["checks"])
        self.assertGreaterEqual(totals["fallback"]["hard_mean_quality"], 0.65)
        self.assertGreater(totals["fallback"]["mean_latency_ms"], 0)
        self.assertIn("first_choice", totals)
        self.assertIn("fallback", totals)
        # No market-share target is present or needed: quality and completion
        # are the only gates.
        self.assertNotIn("share", self.report["checks"])
        self.assertNotIn("max_share", self.report["checks"])
        self.assertEqual(
            {"model": "unknown", "provider": "unknown"},
            self.report["actual_serving"],
        )

    def test_hard_outage_rescues_to_a_capable_survivor_before_recovery(self):
        for task_id in ("hard-reasoning", "hard-security"):
            row = self.rows[task_id]
            self.assertEqual(row["first_choice"]["model"], task_fit.REASONER)
            self.assertIsNotNone(row["fallback"])
            self.assertNotEqual(row["fallback"]["model"], task_fit.QUICK)
            self.assertGreaterEqual(row["fallback"]["quality"], 0.65)
            self.assertEqual(row["recovery_model"], task_fit.REASONER)
            self.assertNotEqual(row["blocked_recovery_model"], task_fit.REASONER)
        for task_id in ("hard-tool-build", "hard-tool-race"):
            row = self.rows[task_id]
            self.assertEqual(row["first_choice"]["model"], task_fit.TOOLER)
            self.assertIsNotNone(row["fallback"])
            self.assertNotEqual(row["fallback"]["model"], task_fit.QUICK)
            self.assertGreaterEqual(row["fallback"]["quality"], 0.65)
            self.assertEqual(row["recovery_model"], task_fit.TOOLER)
            self.assertNotEqual(row["blocked_recovery_model"], task_fit.TOOLER)

    def test_single_supplied_route_is_ranked_without_claiming_go_eligibility(self):
        # This offers one route to the scorer only.  Go eligibility, provider
        # health and the rescue walk are deliberately outside this fixture.
        for task in task_fit.synthetic_tasks():
            for supplied in (task_fit.QUICK, task_fit.TOOLER):
                with self.subTest(task=task.task_id, supplied=supplied):
                    result = task_fit.sole_offered_route(task, supplied)
                    self.assertEqual(result["supplied_route"], supplied)
                    self.assertEqual(result["selected"], supplied)
                    self.assertTrue(result["completed"])


    def test_main_prints_one_report_and_exits_zero_on_success(self):
        buf = StringIO()
        with redirect_stdout(buf):
            code = task_fit.main()
        self.assertEqual(code, 0)
        out = buf.getvalue()
        report = json.loads(out)
        self.assertTrue(report["passes"])
        self.assertEqual(out.count('"mode"'), 1)

    def test_main_exits_nonzero_when_report_fails(self):
        by_id = {task.task_id: task for task in task_fit.synthetic_tasks()}
        failing = task_fit.cheap_control([
            by_id["easy-edit"], by_id["medium-coding"],
            by_id["hard-reasoning"], by_id["hard-tool-build"],
        ])
        self.assertFalse(failing["passes"])
        buf = StringIO()
        with mock.patch.object(task_fit, "evaluate_policy", return_value=failing):
            with redirect_stdout(buf):
                code = task_fit.main()
        self.assertNotEqual(code, 0)
        report = json.loads(buf.getvalue())
        self.assertFalse(report["passes"])

    def test_warmed_history_measurably_changes_real_ranking(self):
        probe = task_fit.warmed_history_probe(task_id="hard-reasoning", warm_routes=10)
        self.assertEqual(probe["stats"]["route_count"], 10)
        self.assertEqual(probe["warm_model"], task_fit.REASONER)
        self.assertEqual(probe["clean"]["model"], task_fit.REASONER)
        # The recorded routes must be seen by the real decision path: the
        # specialist loses its lead and the peer wins.
        self.assertNotEqual(probe["warm"]["model"], task_fit.REASONER)
        self.assertLess(
            probe["warm"]["candidate_scores"][task_fit.REASONER],
            probe["clean"]["candidate_scores"][task_fit.REASONER] - 0.1,
        )

    def test_recovery_sees_prior_outage_and_fallback_history(self):
        for row in self.core:
            self.assertEqual(row["fallback_history"]["route_count"], 1, row["task_id"])
            self.assertEqual(row["recovery_history"]["route_count"], 2, row["task_id"])
            self.assertEqual(
                set(row["recovery_history"]["route_share"]),
                {row["first_choice"]["model"], row["fallback"]["model"]},
                row["task_id"],
            )
            self.assertEqual(row["recovery_model"], row["first_choice"]["model"])
            self.assertFalse(row["recovery_blocked"])
            self.assertIsNotNone(row["blocked_recovery_model"])

    def test_provider_renames_and_repeated_shuffles_preserve_decisions(self):
        rng = random.Random(205)
        renamed = {
            model: f"renamed-provider-{index}"
            for index, model in enumerate(reversed(task_fit.MODEL_IDS))
        }
        table = {
            model: replace(capability, provider=renamed[model])
            for model, capability in self.table.items()
        }
        self.assertTrue(
            {capability.provider for capability in table.values()}
            .isdisjoint({capability.provider for capability in self.table.values()})
        )
        tasks = task_fit.synthetic_tasks()
        baseline = {
            row["task_id"]: (
                row["first_choice"]["model"],
                row["fallback"]["model"] if row["fallback"] else None,
                row["recovery_model"],
                row["blocked_recovery_model"],
                row["expected_domain_choice"]["model"],
                row["classified_domain"],
                row["scoring_miss_at_expected_domain"],
                row["fallback_history"]["route_count"],
                row["recovery_history"]["route_count"],
            )
            for row in self.report["tasks"]
        }
        for _ in range(8):
            order = list(task_fit.MODEL_IDS)
            rng.shuffle(order)
            shuffled = list(tasks)
            rng.shuffle(shuffled)
            report = task_fit.evaluate_policy(
                shuffled,
                table,
                offered_order={task.task_id: order for task in tasks},
            )
            self.assertEqual(
                baseline,
                {
                    row["task_id"]: (
                        row["first_choice"]["model"],
                        row["fallback"]["model"] if row["fallback"] else None,
                        row["recovery_model"],
                        row["blocked_recovery_model"],
                        row["expected_domain_choice"]["model"],
                        row["classified_domain"],
                        row["scoring_miss_at_expected_domain"],
                        row["fallback_history"]["route_count"],
                        row["recovery_history"]["route_count"],
                    )
                    for row in report["tasks"]
                },
            )
            self.assertTrue(report["passes"])

    def test_tools_available_and_tools_required_show_classifier_effect(self):
        required = self.rows["hard-tool-build"]
        self.assertEqual(required["expected_domain"], "tools")
        self.assertEqual(required["classified_domain"], "tools")
        self.assertFalse(required["classifier_error"])
        self.assertEqual(required["first_choice"]["model"], task_fit.TOOLER)
        self.assertFalse(required["choice_changed_by_classifier"])
        self.assertFalse(required["scoring_miss_at_expected_domain"])

        available = self.rows["tools-available-coding"]
        self.assertEqual(available["expected_domain"], "coding")
        self.assertFalse(available["scoring_miss_at_expected_domain"])
        self.assertEqual(available["diagnostic"], "classifier")
        # A future classifier may classify schema-only availability as coding.
        # Then the classifier effect must disappear; the regression must not
        # pin today's mistake as a condition for success.
        if available["classifier_error"]:
            self.assertNotEqual(available["classified_domain"], available["expected_domain"])
            self.assertTrue(available["choice_changed_by_classifier"])
            self.assertEqual(available["observed_effect"], "classifier")
        else:
            self.assertEqual(available["classified_domain"], available["expected_domain"])
            self.assertFalse(available["choice_changed_by_classifier"])
            self.assertEqual(available["observed_effect"], "none")
            self.assertEqual(
                available["first_choice"]["model"],
                available["expected_domain_choice"]["model"],
            )

    def test_scoring_effect_is_not_mislabelled_as_a_classifier_failure(self):
        row = self.rows["scoring-gap"]
        self.assertEqual(row["expected_domain"], "coding")
        self.assertEqual(row["classified_domain"], "coding")
        self.assertFalse(row["classifier_error"])
        self.assertFalse(row["choice_changed_by_classifier"])
        self.assertEqual(row["first_choice"]["model"], task_fit.CODER)
        self.assertEqual(row["expected_domain_choice"]["model"], task_fit.CODER)
        self.assertTrue(row["scoring_miss_at_expected_domain"])
        self.assertEqual(row["observed_effect"], "scoring")
        self.assertEqual(row["best_observed_model"], task_fit.QUICK)
        self.assertGreater(
            row["best_observed_quality"],
            row["first_choice"]["quality"],
        )

    def test_cheapest_always_and_99_of_100_balanced_tasks_fail(self):
        by_id = {task.task_id: task for task in task_fit.synthetic_tasks()}
        balanced = [
            by_id[task_id]
            for task_id in (
                ["easy-edit"] * 25
                + ["medium-coding"] * 25
                + ["hard-reasoning"] * 25
                + ["hard-tool-build"] * 25
            )
        ]
        actual = task_fit.evaluate_policy(balanced)
        cheap = task_fit.cheap_control(balanced)
        ninety_nine = task_fit.cheap_control(balanced, specialist_index=25)
        self.assertTrue(actual["passes"])
        for control in (cheap, ninety_nine):
            self.assertEqual(
                set(control["checks"]),
                {"mean_first_quality_at_least_0_90", "hard_first_quality_at_least_0_85"},
            )
            self.assertFalse(control["passes"])
            self.assertFalse(control["checks"]["mean_first_quality_at_least_0_90"])
            self.assertFalse(control["checks"]["hard_first_quality_at_least_0_85"])
        self.assertEqual(cheap["totals"]["first_choice"]["mean_quality"], 0.495)
        self.assertEqual(
            sum(row["first_choice"]["model"] == task_fit.QUICK for row in ninety_nine["tasks"]),
            99,
        )
        self.assertEqual(
            sum(row["first_choice"]["model"] == task_fit.QUICK for row in cheap["tasks"]),
            100,
        )
        # On the same 100-task balanced fixture the cheap control is faster
        # while still choosing the wrong task-fit policy.
        self.assertLess(
            cheap["totals"]["first_choice"]["mean_latency_ms"],
            actual["totals"]["first_choice"]["mean_latency_ms"],
        )

    def test_replay_is_repeatable(self):
        self.assertEqual(self.report, task_fit.evaluate_policy())


if __name__ == "__main__":
    unittest.main()
