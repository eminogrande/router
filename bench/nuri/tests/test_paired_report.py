"""Offline regression tests for the paired Auto evidence report (#436).

All fixtures are synthetic and built in-code; no live calls, no production
data. Run: python3 -m unittest discover -s bench/nuri/tests -v
"""

from __future__ import annotations

import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import paired_report  # noqa: E402

CAND, INC, BASE = "auto-candidate", "auto-current", "open-strong-v1"


def make_plan(**overrides):
    plan = {
        "schema": paired_report.PLAN_SCHEMA,
        "window_id": "w1",
        "judge_version": "j1",
        "harness_version": "h1",
        "baseline_model": BASE,
        "stopping_rule": "one frozen window, no interim peeking",
        "primary_comparison": "candidate_vs_incumbent",
        "arms": {"candidate": CAND, "incumbent": INC, "baseline": BASE},
        "freeze": {"provider_pool": "frozen-w1"},
        "reliability_margin": 0.05,
        "quality_margin": 0.05,
        "min_pairs": 4,
        "min_pairs_per_class": 2,
        "bootstrap_replicates": 200,
        "seed": 42,
    }
    plan.update(overrides)
    return plan


def make_row(task_id, policy, *, trial=0, status="success", issue="A", cls="simple", **overrides):
    row = {
        "task_id": task_id,
        "policy": policy,
        "trial": trial,
        "status": status,
        "first_pass": status == "success",
        "elapsed_ms": 1000.0,
        "corrections": 0,
        "cost_usd": 1.0,
        "served_model": BASE if policy == BASE else "auto-served-open",
        "issue_id": f"issue-{issue.lower()}",
        "task_class": cls,
        "domain": "core",
        "window_id": "w1",
        "judge_version": "j1",
        "harness_version": "h1",
    }
    if status == "failed":
        row["failure_kind"] = "wrong_answer"
    row.update(overrides)
    return row


def specs(n_simple=4, n_difficult=4):
    out = [(f"s{i + 1}", "AB"[i % 2], "simple") for i in range(n_simple)]
    out += [(f"d{i + 1}", "AB"[i % 2], "difficult") for i in range(n_difficult)]
    return out


def make_rows(spec, cand=None, inc=None, base=None):
    rows = []
    for policy, outcomes in ((CAND, cand or {}), (INC, inc or {}), (BASE, base or {})):
        for task_id, issue, cls in spec:
            rows.append(make_row(task_id, policy, status=outcomes.get(task_id, "success"), issue=issue, cls=cls))
    return rows


def build(rows, plan=None):
    plan = plan or make_plan()
    with tempfile.TemporaryDirectory() as tmp:
        trials = Path(tmp) / "trials.jsonl"
        plan_path = Path(tmp) / "plan.json"
        trials.write_text("".join(json.dumps(r) + "\n" for r in rows), encoding="utf-8")
        plan_path.write_text(json.dumps(plan), encoding="utf-8")
        return paired_report.build_report(trials, plan_path)


class PairedReportTests(unittest.TestCase):
    def test_tied_arms_recommend_no_change(self):
        report, code = build(make_rows(specs()))
        self.assertEqual(report["decision"], "no_change")
        self.assertEqual(code, 0)
        comp = report["comparisons"]["candidate_vs_incumbent"]
        self.assertEqual((comp["wins"], comp["losses"], comp["ties"]), (0, 0, 8))
        self.assertEqual(report["arms"]["incumbent"]["cost_per_success"], 1.0)

    def test_clear_gain_promotes_with_known_costs(self):
        inc = {t: "failed" for t, _, _ in specs() if t != "s1"}
        report, code = build(make_rows(specs(), inc=inc))
        self.assertEqual(report["decision"], "promote_candidate")
        self.assertEqual(code, 0)
        self.assertGreater(report["comparisons"]["candidate_vs_incumbent"]["ci95"][0], 0.0)

    def test_inconclusive_non_primary_blocks_promotion(self):
        # Primary comparison is a clear win; candidate_vs_baseline is uncertain
        # (both losses in one issue cluster, so the interval crosses the margin).
        spec = specs()
        cand = {"d1": "failed", "d3": "failed"}
        inc = {t: "failed" for t, _, _ in spec if t != "s1"}
        report, code = build(make_rows(spec, cand=cand, inc=inc))
        primary = report["comparisons"]["candidate_vs_incumbent"]
        self.assertGreater(primary["ci95"][0], 0.0)
        self.assertEqual(report["comparisons"]["candidate_vs_baseline"]["verdict"], "inconclusive")
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)

    def test_class_regression_blocks_promotion(self):
        # Overall gain is positive, but difficult tasks regress beyond margin.
        spec = specs(6, 2)
        cand = {"d1": "failed", "d2": "failed"}
        inc = {t: "failed" for t, _, _ in spec if t not in ("s1", "d1", "d2")}
        report, code = build(make_rows(spec, cand=cand, inc=inc, base=cand))
        primary = report["comparisons"]["candidate_vs_incumbent"]
        self.assertGreater(primary["ci95"][0], 0.0)
        self.assertLess(primary["by_class"]["difficult"]["ci95"][1], -0.05)
        self.assertEqual(report["decision"], "reject_regression")
        self.assertEqual(code, 2)

    def test_insufficient_class_blocks_promotion(self):
        spec = specs(6, 1)
        inc = {t: "failed" for t, _, _ in spec if t != "s1"}
        report, code = build(make_rows(spec, inc=inc))
        self.assertFalse(report["comparisons"]["candidate_vs_incumbent"]["by_class"]["difficult"]["sufficient"])
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)

    def test_unknown_incumbent_cost_stays_unknown_and_defers(self):
        inc = {t: "failed" for t, _, _ in specs()}
        report, code = build(make_rows(specs(), inc=inc))
        self.assertIsNone(report["arms"]["incumbent"]["cost_per_success"])
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)
        self.assertIn("billing unverified", " ".join(report["reasons"]))
        self.assertIn("—", paired_report.render_markdown(report))

    def test_unknown_simple_cost_makes_no_cheaper_claim(self):
        spec = specs(6, 2)
        inc = {t: "failed" for t, _, cls in spec if cls == "simple"}
        report, code = build(make_rows(spec, inc=inc))
        self.assertEqual(report["decision"], "promote_candidate")
        self.assertEqual(code, 0)
        self.assertIn("no cheaper-route claim", " ".join(report["reasons"]))

    def test_null_cost_is_preserved_unknown_and_fails_closed(self):
        rows = make_rows(specs())
        candidate = next(r for r in rows if r["policy"] == CAND)
        candidate["cost_usd"] = None
        report, code = build(rows)
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)
        arm = report["arms"]["candidate"]
        self.assertEqual(arm["unknown_cost_trials"], 1)
        self.assertIsNone(arm["cost_usd_total"])
        self.assertIsNone(arm["cost_per_success"])
        self.assertIn("billing unverified", " ".join(report["reasons"]))
        for bad in ("abc", -1, True):
            with self.subTest(cost=bad):
                mutated = [dict(r) for r in rows]
                next(r for r in mutated if r["policy"] == CAND)["cost_usd"] = bad
                with self.assertRaises(ValueError):
                    build(mutated)

    def test_unknown_served_model_identity_is_preserved_and_fails_closed(self):
        rows = make_rows(specs())
        next(r for r in rows if r["policy"] == CAND)["served_model"] = "unknown"
        report, code = build(rows)
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)
        self.assertEqual(report["arms"]["candidate"]["unknown_serving_identity"], 1)
        self.assertIn("unknown", report["arms"]["candidate"]["served_models"])
        self.assertIn("unknown served model identity", " ".join(report["reasons"]))
        # The pinned baseline arm still must serve the preselected model.
        base_rows = make_rows(specs())
        next(r for r in base_rows if r["policy"] == BASE)["served_model"] = "unknown"
        with self.assertRaises(ValueError):
            build(base_rows)

    def test_placeholder_served_identities_fail_closed(self):
        for placeholder in ("unknown-model", "unknown_model", "n/a", "N/A", "none", "null", "unspecified", "UNKNOWN-xyz"):
            with self.subTest(placeholder=placeholder):
                rows = make_rows(specs())
                next(r for r in rows if r["policy"] == CAND)["served_model"] = placeholder
                report, code = build(rows)
                self.assertEqual(report["decision"], "inconclusive")
                self.assertEqual(code, 2)
                self.assertEqual(report["arms"]["candidate"]["unknown_serving_identity"], 1)
                self.assertIn("unknown served model identity", " ".join(report["reasons"]))

    def test_routing_alias_served_identities_fail_closed(self):
        aliases = (
            "auto",
            "AUTO",
            "Auto",
            "weave-auto",
            "Weave-Auto",
            "402-router/auto",
            "402-router/weave-auto",
        )
        for alias in aliases:
            with self.subTest(alias=alias):
                spec = specs()
                inc = {t: "failed" for t, _, _ in spec if t != "s1"}
                rows = make_rows(spec, inc=inc)
                # Control: a concrete served model keeps the same evidence promotable.
                report, code = build(rows)
                self.assertEqual(report["decision"], "promote_candidate")
                self.assertEqual(code, 0)
                mutated = [dict(r) for r in rows]
                next(r for r in mutated if r["policy"] == CAND)["served_model"] = alias
                report, code = build(mutated)
                self.assertEqual(report["decision"], "inconclusive")
                self.assertEqual(code, 2)
                self.assertEqual(report["arms"]["candidate"]["unknown_serving_identity"], 1)
                self.assertIn("unknown served model identity", " ".join(report["reasons"]))

    def test_auto_prefixed_concrete_served_model_is_not_a_routing_alias(self):
        spec = specs()
        inc = {t: "failed" for t, _, _ in spec if t != "s1"}
        rows = make_rows(spec, inc=inc)
        next(r for r in rows if r["policy"] == CAND)["served_model"] = "auto-served-open"
        report, code = build(rows)
        self.assertEqual(report["decision"], "promote_candidate")
        self.assertEqual(code, 0)
        self.assertEqual(report["arms"]["candidate"]["unknown_serving_identity"], 0)

    def test_empty_baseline_with_unknown_cost_does_not_block_promotion(self):
        plan = make_plan()
        spec = specs()
        inc = {t: "failed" for t, _, _ in spec if t != "s1"}
        rows = make_rows(spec, inc=inc)
        cand_rows = [r for r in rows if r["policy"] == CAND]
        inc_rows = [r for r in rows if r["policy"] == INC]
        cand = paired_report.summarize_arm(CAND, cand_rows)
        incumbent = paired_report.summarize_arm(INC, inc_rows)
        baseline = paired_report.summarize_arm(BASE, [])
        self.assertEqual(baseline.tasks, 0)
        self.assertIsNone(baseline.cost_per_success)
        comparison = paired_report.compare("candidate_vs_incumbent", cand, incumbent, plan)
        decision, reasons = paired_report.decide(
            {"candidate_vs_incumbent": comparison},
            plan,
            cand,
            incumbent,
            baseline,
            cand_rows,
            inc_rows,
        )
        self.assertEqual(decision, "promote_candidate")
        self.assertNotIn("billing unverified", " ".join(reasons))

    def test_baseline_null_cost_fails_closed(self):
        inc = {t: "failed" for t, _, _ in specs() if t != "s1"}
        rows = make_rows(specs(), inc=inc)
        next(r for r in rows if r["policy"] == BASE)["cost_usd"] = None
        report, code = build(rows)
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)
        self.assertIsNone(report["arms"]["baseline"]["cost_per_success"])
        self.assertEqual(report["arms"]["baseline"]["unknown_cost_trials"], 1)
        self.assertIn("billing unverified", " ".join(report["reasons"]))

    def test_panel_and_evidence_source_validation(self):
        rows = make_rows(specs())
        bad_panel = [dict(r) for r in rows]
        bad_panel[0]["panel"] = "other"
        with self.assertRaises(ValueError):
            build(bad_panel)
        bad_source = [dict(r) for r in rows]
        bad_source[0]["evidence_source"] = "vendor"
        with self.assertRaises(ValueError):
            build(bad_source)
        # The same task/policy/trial on a different panel is not a duplicate;
        # legacy plans without a comparison_plan ignore the replay panel.
        replay_row = dict(rows[0])
        replay_row["panel"] = "weave_replay"
        replay_row["evidence_source"] = "live"
        report, code = build(rows + [replay_row])
        self.assertEqual(code, 0)
        self.assertEqual(report["decision"], "no_change")
        self.assertIsNone(report["evidence"])

    def test_mismatched_trial_sets_are_excluded(self):
        spec = specs()
        inc = {t: "failed" for t, _, _ in spec if t != "s1"}
        rows = make_rows(spec, inc=inc)
        rows.append(make_row("s2", CAND, trial=1, issue="B"))
        report, code = build(rows)
        comp = report["comparisons"]["candidate_vs_incumbent"]
        self.assertEqual(comp["pairs"], 7)
        self.assertEqual(comp["trial_mismatch_tasks"], ["s2"])
        self.assertIn("s2", comp["missing_pairs"])
        # The excluded task could change the decision, so the report fails closed.
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        # With too few remaining pairs the comparison fails closed.
        small = make_rows(specs(2, 2))
        small.append(make_row("s2", CAND, trial=1, issue="B"))
        report, code = build(small)
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)

    def test_missing_pairs_block_when_they_could_change_the_decision(self):
        rows = [r for r in make_rows(specs(2, 2)) if not (r["policy"] == BASE and r["task_id"] == "d2")]
        report, code = build(rows, make_plan(min_pairs=3))
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        self.assertIn("missing pairs could change the decision", " ".join(report["reasons"]))

    def test_metadata_and_plan_defects_fail_closed(self):
        rows = make_rows(specs(2, 2))
        mutations = [
            {"window_id": "other"},
            {"judge_version": "other"},
            {"harness_version": "other"},
            {"task_class": "difficult"},
            {"served_model": "other-model"},
            {"failure_kind": "provider"},
        ]
        for override in mutations:
            with self.subTest(override=override):
                bad = [dict(r) for r in rows]
                target = next(r for r in bad if r["policy"] == (BASE if "served_model" in override else CAND))
                target.update(override)
                with self.assertRaises(ValueError):
                    build(bad)
        with self.subTest(override="duplicate trial"):
            with self.assertRaises(ValueError):
                build(rows + [dict(rows[0])])
        for plan_override in ({"schema": "wrong"}, {"reliability_margin": 1.5}, {"min_pairs": 1}, {"arms": {}}):
            with self.subTest(plan=plan_override):
                with self.assertRaises(ValueError):
                    build(rows, make_plan(**plan_override))

    def test_route_changes_reported_for_paired_tasks(self):
        rows = make_rows(specs())
        next(r for r in rows if r["policy"] == CAND and r["task_id"] == "s1")["served_model"] = "other-open-v2"
        report, code = build(rows)
        self.assertEqual(code, 0)
        changes = report["route_changes"]
        self.assertEqual([c["task_id"] for c in changes], ["s1"])
        self.assertEqual(changes[0]["candidate_models"], ["other-open-v2"])
        self.assertEqual(changes[0]["incumbent_models"], ["auto-served-open"])
        self.assertIn("s1", paired_report.render_markdown(report))

    def test_bootstrap_known_outcomes(self):
        self.assertEqual(paired_report.cluster_bootstrap_ci({"a": [1.0, 1.0], "b": [1.0]}, 200, 42), (1.0, 1.0, 1.0))
        self.assertEqual(paired_report.cluster_bootstrap_ci({"a": [0.5]}, 200, 42), (0.5, 0.5, 0.5))
        self.assertEqual(paired_report.cluster_bootstrap_ci({}, 200, 42), (0.0, 0.0, 0.0))

    def test_cli_exit_codes_and_report_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            trials, plan = Path(tmp) / "t.jsonl", Path(tmp) / "p.json"
            plan.write_text(json.dumps(make_plan()), encoding="utf-8")
            json_out, md_out = Path(tmp) / "r.json", Path(tmp) / "r.md"
            argv = ["--trials", str(trials), "--plan", str(plan), "--json-out", str(json_out), "--markdown-out", str(md_out)]
            for rows, expected in ((make_rows(specs()), 0), (make_rows(specs(), inc={t: "failed" for t, _, _ in specs()}), 2)):
                trials.write_text("".join(json.dumps(r) + "\n" for r in rows), encoding="utf-8")
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(paired_report.main(argv), expected)
                self.assertEqual(json.loads(json_out.read_text(encoding="utf-8"))["schema"], paired_report.REPORT_SCHEMA)
                self.assertTrue(md_out.read_text(encoding="utf-8").startswith("# Paired Auto evidence report"))
            plan.write_text("{invalid", encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(paired_report.main(argv), 1)


EXAMPLE_PLAN_PATH = NURI_ROOT / "paired_example_plan.json"


def example_plan():
    return json.loads(EXAMPLE_PLAN_PATH.read_text(encoding="utf-8"))


def hundred_rows(candidate=None, control_kind="wrong_answer", n_simple=50):
    """100 independent tasks (n_simple simple, rest difficult), trial 0 in all arms.

    Controls succeed first-pass exactly when i % 10 >= 6; the candidate
    succeeds first-pass everywhere unless a variation overrides it.
    """
    rows = []
    for i in range(100):
        task = f"t{i:03d}"
        cls = "simple" if i < n_simple else "difficult"
        for policy in (CAND, INC, BASE):
            status, first_pass, corrections, kind = "success", True, 0, None
            if policy == CAND and candidate is not None:
                status, first_pass, corrections = candidate(i)
            elif policy != CAND and i % 10 < 6:
                status, first_pass, kind = "failed", False, control_kind
            row = make_row(
                task, policy, issue=f"i{i:03d}", cls=cls, status=status,
                first_pass=first_pass, corrections=corrections,
                window_id="2026-w50", judge_version="judge-v1", harness_version="harness-v1",
            )
            if kind is not None:
                row["failure_kind"] = kind
            rows.append(row)
    return rows


class PromotionGateTests(unittest.TestCase):
    """Independent 100-task regressions on the committed example plan (#450)."""

    def test_base_case_promotes(self):
        report, code = build(hundred_rows(), example_plan())
        self.assertEqual(report["decision"], "promote_candidate")
        self.assertEqual(code, 0)
        for comp in report["comparisons"].values():
            self.assertEqual(comp["pairs"], 100)
            self.assertEqual(comp["missing_pairs"], [])
            self.assertEqual(comp["by_class"]["simple"]["pairs"], 50)
            self.assertEqual(comp["by_class"]["difficult"]["pairs"], 50)

    def test_timeouts_block_even_when_success_improves(self):
        rows = hundred_rows(candidate=lambda i: ("timeout", False, 0) if i % 10 < 2 else ("success", True, 0))
        report, code = build(rows, example_plan())
        self.assertEqual(report["arms"]["candidate"]["unanswered"], 20)
        self.assertEqual(report["arms"]["incumbent"]["unanswered"], 0)
        for comp in report["comparisons"].values():
            self.assertGreater(comp["mean_success_diff"], 0.0)
            self.assertEqual(comp["verdict"], "reject_regression")
            self.assertLess(comp["availability_ci95"][1], -0.05)
            for stats in comp["by_class"].values():
                self.assertLess(stats["availability_ci95"][1], -0.05)
        self.assertEqual(report["decision"], "reject_regression")
        self.assertEqual(code, 2)
        self.assertIn("availability", " ".join(report["reasons"]))

    def test_provider_failures_block_even_when_success_improves(self):
        for kind in ("quota", "provider"):
            with self.subTest(kind=kind):
                rows = hundred_rows(candidate=lambda i: ("failed", False, 0) if i % 10 < 2 else ("success", True, 0))
                for row in rows:
                    if row["policy"] == CAND and row["status"] == "failed":
                        row["failure_kind"] = kind
                report, code = build(rows, example_plan())
                self.assertEqual(report["arms"]["candidate"]["unanswered"], 20)
                self.assertEqual(report["arms"]["incumbent"]["unanswered"], 0)
                self.assertEqual(report["arms"]["incumbent"]["wrong_answers"], 60)
                for comp in report["comparisons"].values():
                    self.assertGreater(comp["mean_success_diff"], 0.0)
                    self.assertEqual(comp["verdict"], "reject_regression")
                    self.assertLess(comp["availability_ci95"][1], -0.05)
                    for stats in comp["by_class"].values():
                        self.assertLess(stats["availability_ci95"][1], -0.05)
                self.assertEqual(report["decision"], "reject_regression")
                self.assertEqual(code, 2)
                self.assertIn("availability", " ".join(report["reasons"]))

    def test_corrections_block_first_pass_regression(self):
        rows = hundred_rows(candidate=lambda i: ("success", False, 3))
        report, code = build(rows, example_plan())
        self.assertEqual(report["arms"]["candidate"]["first_pass_rate"], 0.0)
        for comp in report["comparisons"].values():
            self.assertGreater(comp["mean_success_diff"], 0.0)
            self.assertLess(comp["first_pass_ci95"][1], -0.05)
        self.assertEqual(report["decision"], "reject_regression")
        self.assertEqual(code, 2)
        self.assertIn("first-pass", " ".join(report["reasons"]))

    def test_measurement_failures_block_promotion(self):
        report, code = build(hundred_rows(control_kind="measurement"), example_plan())
        self.assertEqual(report["arms"]["incumbent"]["measurement_failures"], 60)
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)
        self.assertIn("unknown grading", " ".join(report["reasons"]))
        # Measurement failures in the candidate arm also leave grading unknown.
        rows = hundred_rows(candidate=lambda i: ("failed", False, 0) if i % 10 < 2 else ("success", True, 0))
        for row in rows:
            if row["policy"] == CAND and row["status"] == "failed":
                row["failure_kind"] = "measurement"
        report, code = build(rows, example_plan())
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)

    def test_missing_difficult_class_blocks_global_promotion(self):
        rows = hundred_rows()
        for row in rows:
            row["task_class"] = "simple"
        report, code = build(rows, example_plan())
        self.assertGreater(report["comparisons"]["candidate_vs_incumbent"]["mean_success_diff"], 0.0)
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        self.assertIn("every task class", " ".join(report["reasons"]))

    def test_missing_difficult_pair_blocks_promotion(self):
        # 96 simple + 4 difficult; the candidate never ran t099. The three
        # paired difficult tasks are tied and look sufficient, but restoring
        # t099 as a candidate timeout makes the difficult class inconclusive,
        # so any promotion with a missing pair must fail closed.
        rows = [r for r in hundred_rows(n_simple=96) if not (r["policy"] == CAND and r["task_id"] == "t099")]
        report, code = build(rows, example_plan())
        comp = report["comparisons"]["candidate_vs_incumbent"]
        self.assertEqual(comp["pairs"], 99)
        self.assertEqual(comp["missing_pairs"], ["t099"])
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        self.assertIn("missing pairs", " ".join(report["reasons"]))
        restored = rows + [make_row(
            "t099", CAND, issue="i099", cls="difficult", status="timeout",
            window_id="2026-w50", judge_version="judge-v1", harness_version="harness-v1",
        )]
        report, code = build(restored, example_plan())
        self.assertEqual(report["decision"], "inconclusive")
        self.assertEqual(code, 2)

    def _wide_spec(self):
        return [(f"t{i}", "ABCDEFGHIJ"[i % 10], "simple" if i < 10 else "difficult") for i in range(20)]

    def test_missing_pairs_fail_closed_on_first_pass_gate(self):
        # Success diffs are robustly positive, first-pass diffs are zero on the
        # pairs; one missing baseline pair could regress first pass, so the
        # report must fail closed even though the success gate alone passes.
        spec = self._wide_spec()
        control = {t: "failed" for t, _, _ in spec}
        rows = make_rows(spec, inc=control, base=control)
        for row in rows:
            if row["policy"] == CAND:
                row["first_pass"] = False
                row["corrections"] = 1
        rows = [r for r in rows if not (r["policy"] == BASE and r["task_id"] == "t19")]
        report, code = build(rows)
        self.assertEqual(report["comparisons"]["candidate_vs_baseline"]["verdict"], "insufficient")
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        self.assertIn("first-pass quality gate", " ".join(report["reasons"]))

    def test_missing_pairs_fail_closed_on_availability_gate(self):
        spec = self._wide_spec()
        control = {t: "failed" for t, _, _ in spec}
        rows = make_rows(spec, inc=control, base=control)
        rows = [r for r in rows if not (r["policy"] == BASE and r["task_id"] == "t19")]
        report, code = build(rows)
        self.assertEqual(report["comparisons"]["candidate_vs_baseline"]["verdict"], "insufficient")
        self.assertEqual(report["decision"], "insufficient_evidence")
        self.assertEqual(code, 2)
        self.assertIn("availability gate", " ".join(report["reasons"]))

    def test_class_availability_regression_blocks_promotion(self):
        # Global success stays within the reliability margin, but difficult
        # tasks gain timeouts: the class-level availability gate must reject.
        spec = specs(40, 4)
        rows = make_rows(spec, cand={"d1": "timeout", "d2": "timeout"})
        report, code = build(rows)
        primary = report["comparisons"]["candidate_vs_incumbent"]
        self.assertGreater(primary["ci95"][0], -0.05)
        self.assertLess(primary["by_class"]["difficult"]["availability_ci95"][1], -0.05)
        self.assertEqual(report["decision"], "reject_regression")
        self.assertEqual(code, 2)

    def test_declared_upstream_arm_without_trials_does_not_crash(self):
        plan = make_plan()
        plan["arms"]["upstream"] = "upstream-ref"
        inc = {t: "failed" for t, _, _ in specs() if t != "s1"}
        report, code = build(make_rows(specs(), inc=inc), plan)
        self.assertEqual(report["arms"]["upstream"]["tasks"], 0)
        self.assertEqual(report["arms"]["upstream"]["trials"], 0)
        self.assertIsNone(report["arms"]["upstream"]["cost_per_success"])
        self.assertEqual(report["decision"], "promote_candidate")
        self.assertEqual(code, 0)
        self.assertIn("upstream", paired_report.render_markdown(report))

    def test_cli_rejects_outputs_aliasing_inputs_or_each_other(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            trials, plan = root / "t.jsonl", root / "p.json"
            trials.write_text("".join(json.dumps(r) + "\n" for r in make_rows(specs())), encoding="utf-8")
            plan.write_text(json.dumps(make_plan()), encoding="utf-8")
            before = trials.read_bytes()
            base_argv = ["--trials", str(trials), "--plan", str(plan)]

            def run(*extra):
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    return paired_report.main(base_argv + list(extra))

            hard = root / "hard.json"
            os.link(trials, hard)
            self.assertEqual(run("--json-out", str(hard)), 1)
            link = root / "link.md"
            link.symlink_to(plan)
            self.assertEqual(run("--markdown-out", str(link)), 1)
            same = root / "same.out"
            self.assertEqual(run("--json-out", str(same), "--markdown-out", str(same)), 1)
            self.assertEqual(run("--json-out", str(trials)), 1)
            out_a = root / "a.json"
            out_a.write_text("{}", encoding="utf-8")
            out_b = root / "b.md"
            os.link(out_a, out_b)
            self.assertEqual(run("--json-out", str(out_a), "--markdown-out", str(out_b)), 1)
            self.assertEqual(trials.read_bytes(), before)
            self.assertFalse(same.exists())


if __name__ == "__main__":
    unittest.main()