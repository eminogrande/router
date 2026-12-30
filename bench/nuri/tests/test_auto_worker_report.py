"""Offline tests for the Auto worker attribution report (#405).

Synthetic in-code fixtures only: no network, no live inference, no prompts,
completions or credentials. Run: python3 -m unittest bench/nuri/tests/test_auto_worker_report.py -v
"""

from __future__ import annotations

import copy
import json
import sys
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import auto_worker_report as awr  # noqa: E402

EXAMPLE = NURI_ROOT / "auto_worker_capture_example.json"


def _load(mutate=None) -> dict:
    data = json.loads(EXAMPLE.read_text(encoding="utf-8"))
    if mutate:
        mutate(data)
    return awr.build_report(awr.load_capture_from(data))


def _row(report: dict, task_id: str) -> dict:
    return next(r for r in report["rows"] if r["task_id"] == task_id)


class AutoWorkerReportTests(unittest.TestCase):
    def test_single_model_all_turns(self):
        row = _row(_load(), "t-single")
        self.assertEqual(row["attribution"], "single_model")
        self.assertEqual(row["verified_serving"], [{"provider": "prov-a", "model": "m-a"}])
        self.assertEqual(row["initial_selection"], "m-a")
        self.assertEqual(row["outcome"], "passed_uncorrected")
        self.assertEqual(row["tokens"], {"input": 9000, "output": 1200})

    def test_switched_models_kept_separate(self):
        report = _load()
        row = _row(report, "t-switched")
        self.assertEqual(row["attribution"], "switched_models")
        self.assertEqual(len(row["verified_serving"]), 2)
        self.assertEqual(report["single_model"]["tasks"], 3)
        self.assertEqual(report["mixed_model"]["tasks"], 2)

    def test_fallback_marked_and_never_counted_for_original_pick(self):
        row = _row(_load(), "t-fallback")
        self.assertEqual(row["attribution"], "fallback")
        self.assertEqual(row["verified_serving"],
                         [{"provider": "prov-a", "model": "m-a"}, {"provider": "prov-c", "model": "m-c"}])
        self.assertEqual(row["initial_selection"], "m-a")
        self.assertEqual(row["outcome"], "corrected_by_fresh_worker")

    def test_missing_evidence_stays_unknown(self):
        row = _row(_load(), "t-missing")
        self.assertEqual(row["attribution"], "unknown")
        self.assertEqual(row["verified_serving"], [])
        self.assertIsNone(row["cost_usd"])

    def test_alias_and_bare_200_are_never_serving_models(self):
        self.assertEqual(awr.classify_turn({"model": "auto"}, "auto"), {"served": None, "state": "unknown"})
        self.assertEqual(awr.classify_turn({"model": "Auto "}, "auto")["state"], "unknown")
        self.assertEqual(awr.classify_turn({"model": None, "status": 200}, "auto")["state"], "unknown")
        self.assertEqual(awr.classify_turn({"model": "m-z", "status": 200}, "auto")["state"], "served")

    def test_local_pass_then_independent_fail(self):
        row = _row(_load(), "t-later-fail")
        self.assertEqual(row["outcome"], "corrected_by_reviewer")
        self.assertEqual(row["fix_rounds"], {"fresh_worker": 0, "reviewer": 1})

    def test_ci_and_tool_failures_are_not_incorrect_results(self):
        report = _load()
        row = _row(report, "t-ci")
        self.assertEqual(row["outcome"], "ci_or_tool_failure")
        self.assertNotIn("ci_or_tool_failure", report["single_model"]["outcomes"].get("incorrect", []))

    def test_local_only_pass_is_not_independent(self):
        def only_local(data):
            next(t for t in data["tasks"] if t["task_id"] == "t-single")["checks"] = [
                {"revision": "r1", "suite": "local", "kind": "test", "result": "pass"}]
        self.assertEqual(_row(_load(only_local), "t-single")["outcome"], "unknown")

    def test_replay_does_not_double_count(self):
        data = json.loads(EXAMPLE.read_text(encoding="utf-8"))
        tasks, turns = data["tasks"], data["turns"]
        doubled = dict(data, tasks=tasks + copy.deepcopy(tasks), turns=turns + copy.deepcopy(turns))
        report = awr.build_report(awr.load_capture_from(doubled))
        self.assertEqual(report["tasks"], 6)
        self.assertAlmostEqual(report["cost_usd_known_sum"], 0.17)

    def test_no_ranking_and_mixed_never_in_single(self):
        report = _load()
        self.assertIsNone(report["ranking"])
        mixed_ids = {r["task_id"] for r in report["rows"] if r["attribution"] in ("switched_models", "fallback")}
        self.assertEqual(mixed_ids, {"t-switched", "t-fallback"})

    def test_renders_without_prompt_or_completion_fields(self):
        md = awr.render_markdown(_load())
        self.assertIn("| t-single | auto | m-a | prov-a/m-a | single_model | passed_uncorrected |", md)
        self.assertNotIn("prompt", md.lower())


if __name__ == "__main__":
    unittest.main()
