"""Offline regression tests for the paired Auto evidence report (#436).

All fixtures are synthetic and built in-code; no live calls, no production
data. Run: python3 -m unittest discover -s bench/nuri/tests -v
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


if __name__ == "__main__":
    unittest.main()