"""Offline tests for the Auto worker attribution report (#405).

Synthetic in-code fixtures only: no network, no live inference, no prompts,
completions or credentials. Run: python3 -m unittest bench/nuri/tests/test_auto_worker_report.py -v
"""

from __future__ import annotations

import copy
import json
import math
import sys
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import auto_worker_report as awr  # noqa: E402

EXAMPLE = NURI_ROOT / "auto_worker_capture_example.json"
# Synthetic successful turns carry an explicit HTTP 200 (see test_absent_status_is_unknown_not_success).


def _data(mutate=None) -> dict:
    data = json.loads(EXAMPLE.read_text(encoding="utf-8"))
    if mutate:
        mutate(data)
    return data


def _load(mutate=None) -> dict:
    return awr.build_report(awr.load_capture_from(_data(mutate)))


def _row(report: dict, task_id: str) -> dict:
    return next(r for r in report["rows"] if r["task_id"] == task_id)


def _task(data: dict, task_id: str, revision: str | None = None) -> dict:
    rows = [t for t in data["tasks"] if t["task_id"] == task_id]
    return next(t for t in rows if revision is None or t["submission_revision"] == revision)


def _row_for(task_id: str, revision: str, checks=(), fixes=()) -> dict:
    """A synthetic task row for one revision, in submission order."""
    return {"task_id": task_id, "requested": "auto", "submission_revision": revision,
            "elapsed_ms": 1000, "cost_usd": None,
            "checks": [{"revision": revision, **c} for c in checks],
            "fixes": [{"revision": revision, **f} for f in fixes]}


def _turn_for(task_id: str, revision: str, turn: int = 0) -> dict:
    return {"task_id": task_id, "submission_revision": revision, "turn": turn, "status": 200,
            "model": "m-a", "provider": "prov-a"}


def _report_for(rows, revisions) -> dict:
    capture = {"schema": awr.SCHEMA, "tasks": list(rows),
               "turns": [_turn_for("t", rev) for rev in revisions]}
    return awr.build_report(awr.load_capture_from(capture))


class AttributionTests(unittest.TestCase):
    def test_single_model_all_turns(self):
        row = _row(_load(), "t-single")
        self.assertEqual(row["attribution"], "single_model")
        self.assertEqual(row["verified_serving"], [{"provider": "prov-a", "model": "m-a"}])
        self.assertEqual(row["initial_selection"], {"provider": "prov-a", "model": "m-a"})
        self.assertEqual(row["decision_reason"], "session_pin")  # x-router-decision is a reason, not a model
        self.assertEqual(row["outcome"], "passed_uncorrected")
        self.assertEqual(row["tokens"], {"input": 9000, "output": 1200})
        self.assertEqual(row["turn_facts"]["r1"]["0"]["state"], "served")
        self.assertEqual(row["evidence"], "router_reported_dispatch")

    def test_mismatched_primary_name_is_not_inferred_as_rescue(self):
        def other_primary(data):
            _task(data, "t-single")["primary_model"] = "m-other"
        row = _row(_load(other_primary), "t-single")
        self.assertEqual(row["initial_selection"], {"provider": "prov-a", "model": "m-other"})
        self.assertEqual(row["attribution"], "single_model")  # one reported serving identity, no marker
        self.assertIsNone(row["unknown_reason"])

    def test_primary_model_unknown_without_trusted_metadata(self):
        def drop_primary(data):
            for t in data["tasks"]:
                t.pop("primary_model", None)
        row = _row(_load(drop_primary), "t-single")
        self.assertIsNone(row["initial_selection"])
        self.assertEqual(row["attribution"], "single_model")

    def test_switched_models_kept_separate(self):
        report = _load()
        row = _row(report, "t-switched")
        self.assertEqual(row["attribution"], "switched_models")
        self.assertEqual(len(row["verified_serving"]), 2)
        self.assertEqual(report["single_model"]["tasks"], 3)
        self.assertEqual(report["mixed_model"]["tasks"], 2)
        self.assertEqual(report["unknown_attribution"]["tasks"], 1)
        self.assertEqual(report["mixed_model"]["tasks"], 2)

    def test_fallback_from_may_be_a_provider_and_is_never_a_model(self):
        row = _row(_load(), "t-fallback")
        self.assertEqual(row["attribution"], "fallback")
        self.assertEqual(row["verified_serving"], [{"provider": "prov-a", "model": "m-a"},
                                                   {"provider": "prov-c", "model": "m-c"}])
        self.assertEqual(row["turn_facts"]["r2"]["0"]["fallback_from"], "prov-a")
        self.assertEqual(row["outcome"], "corrected_by_fresh_worker")
        self.assertEqual((row["original_revision"], row["final_revision"]), ("r1", "r2"))

    def test_single_model_needs_every_successful_turn_verified(self):
        def drop_provider(data):
            next(t for t in data["turns"] if t["task_id"] == "t-single" and t["turn"] == 1)["provider"] = None
        self.assertEqual(_row(_load(drop_provider), "t-single")["attribution"], "unknown")

        def fail_turn(data):
            next(t for t in data["turns"] if t["task_id"] == "t-single" and t["turn"] == 1)["status"] = 503
        row = _row(_load(fail_turn), "t-single")
        self.assertEqual(row["turn_facts"]["r1"]["1"]["state"], "failed")
        self.assertEqual((row["attribution"], row["unknown_reason"]), ("unknown", "failed_turn"))  # a failed turn hides who wrote the task

        def only_failed(data):
            data["turns"] = [t for t in data["turns"] if not (t["task_id"] == "t-single" and t["turn"] == 0)]
            next(t for t in data["turns"] if t["task_id"] == "t-single")["status"] = 503
        self.assertEqual(_row(_load(only_failed), "t-single")["attribution"], "unknown")

    def test_absent_status_is_unknown_not_success(self):
        def drop_status(data):
            next(t for t in data["turns"] if t["task_id"] == "t-single" and t["turn"] == 1).pop("status")
        row = _row(_load(drop_status), "t-single")
        # turn 0 still reports a verified route; the absent status on turn 1 still hides the task's attribution.
        self.assertEqual((row["attribution"], row["unknown_reason"], row["verified_serving"]),
                         ("unknown", "unknown_turn", [{"provider": "prov-a", "model": "m-a"}]))
        self.assertEqual(awr.classify_turn({"model": "m-a", "provider": "prov-a"}, "auto"), {"served": None, "state": "unknown"})
        self.assertEqual(awr.classify_turn({"model": "m-a", "provider": "prov-a", "status": 201}, "auto")["state"], "served")
        self.assertEqual(awr.classify_turn({"model": "m-a", "provider": "prov-a", "status": 302}, "auto")["state"], "failed")

    def test_revision_without_turns_or_gap_from_zero_is_unknown(self):
        def revision_without_turns(data):
            data["turns"] = [t for t in data["turns"] if not (t["task_id"] == "t-fallback" and t["submission_revision"] == "r2")]
        row = _row(_load(revision_without_turns), "t-fallback")
        self.assertEqual((row["attribution"], row["unknown_reason"]), ("unknown", "revision_without_turns"))

        def gap(data):
            next(t for t in data["turns"] if t["task_id"] == "t-switched" and t["turn"] == 0)["turn"] = 5
        row = _row(_load(gap), "t-switched")
        self.assertEqual((row["attribution"], row["unknown_reason"]), ("unknown", "turn_index_gap"))

        def starts_at_one(data):
            for t in data["turns"]:
                if t["task_id"] == "t-single":
                    t["turn"] += 1
        self.assertEqual(_row(_load(starts_at_one), "t-single")["unknown_reason"], "turn_index_gap")
        self.assertIsNone(_row(_load(), "t-single")["unknown_reason"])

    def test_numeric_fields_validated_before_labels(self):
        def turn(**fields):
            def mutate(data):
                next(t for t in data["turns"] if t["task_id"] == "t-single").update(fields)
            return mutate
        for mutate in (turn(status="200"), turn(status=True), turn(status=99), turn(status=600),
                       turn(input_tokens="bad"), turn(output_tokens="400"), turn(input_tokens=1.0)):
            with self.subTest(mutate=mutate), self.assertRaises(awr.InvalidCapture):
                awr.load_capture_from(_data(mutate))
        report = _load(turn(status=204, input_tokens=0))
        self.assertEqual(_row(report, "t-single")["tokens"], {"input": 6000, "output": 1200})  # 0 + 6000 stays known

    def test_markdown_and_html_labels_rejected(self):
        def label(value):
            def mutate(data):
                _task(data, "t-ci")["task_id"] = value
                for t in data["turns"]:
                    if t["task_id"] == "t-ci":
                        t["task_id"] = value
            return mutate
        for value in ("<b>x</b>|", "[x](http://evil)", "*a*", "`a`", "_a_", "a&amp;b", "a~b", "a#b", "a!b", "(a)", "-a", "a-", "a b", ""):
            with self.subTest(value=value), self.assertRaises(awr.InvalidCapture):
                awr.load_capture_from(_data(label(value)))
        for value in ("a", "r1", "prov-a", "402-router/auto", "session_pin", "sha256:abc", "a.b+c@d-e_f"):
            self.assertTrue(awr._label(value), value)

    def test_primary_unknown_without_provider_or_on_alias(self):
        def no_provider(data):
            _task(data, "t-single").pop("primary_provider")
        row = _row(_load(no_provider), "t-single")
        self.assertIsNone(row["initial_selection"])
        self.assertEqual(row["attribution"], "single_model")

        def no_model(data):
            _task(data, "t-single").pop("primary_model")
        self.assertIsNone(_row(_load(no_model), "t-single")["initial_selection"])

        def alias_primary(data):
            _task(data, "t-single")["primary_model"] = "402-router/Auto"
        self.assertIsNone(_row(_load(alias_primary), "t-single")["initial_selection"])

        def requested_primary(data):
            _task(data, "t-single")["primary_model"] = "Auto"
        self.assertIsNone(_row(_load(requested_primary), "t-single")["initial_selection"])

    def test_qualified_blank_and_case_insensitive_aliases_never_serve(self):
        row = _row(_load(), "t-missing")
        self.assertEqual((row["requested"], row["attribution"], row["verified_serving"]), ("402-router/auto", "unknown", []))
        # Every alias check runs on a successful turn with a real provider, so it exercises
        # alias detection and not the missing-status or missing-provider guard.
        self.assertIsNone(awr.classify_turn({"model": "Auto ", "provider": "p", "status": 200}, "auto")["served"])
        self.assertIsNone(awr.classify_turn({"model": "auto", "provider": "p", "status": 200}, "weave-auto")["served"])
        self.assertIsNone(awr.classify_turn({"model": "402-router/AUTO", "provider": "p", "status": 200}, "weave-auto")["served"])
        self.assertIsNone(awr.classify_turn({"model": "auto", "provider": "p", "status": 200}, "auto")["served"])  # the requested alias
        self.assertEqual(awr.classify_turn({"model": None, "provider": "p", "status": 200}, "auto")["state"], "unknown")
        self.assertEqual(awr.classify_turn({"model": "  ", "provider": "p", "status": 200}, "auto")["state"], "unknown")
        self.assertEqual(awr.classify_turn({"model": "m-z", "provider": "p", "status": 200}, "auto")["state"], "served")
        with self.assertRaises(awr.InvalidCapture):
            awr.load_capture_from(_data(lambda d: _task(d, "t-single").__setitem__("requested", " ")))

    def test_every_router_routing_model_never_serves(self):
        names = awr.routing_model_names()
        self.assertIn("weave-auto", names)
        self.assertIn("weave-auto-beta", names)
        self.assertIn("weave-auto-efficient", names)
        for name in names:
            for model in (name, name.upper(), f"402-router/{name}", f"402-router/{name.upper()}"):
                with self.subTest(model=model):
                    turn = {"model": model, "provider": "p", "status": 200}
                    self.assertIsNone(awr.classify_turn(turn, "auto")["served"])
                    self.assertEqual(awr.classify_turn(turn, "auto")["state"], "unknown")
                    self.assertTrue(awr._alias(model, "auto"))

    def test_router_routing_model_is_never_the_planned_primary(self):
        for name in awr.routing_model_names():
            for model in (name, name.upper(), f"402-router/{name}"):
                with self.subTest(model=model):
                    def set_primary(data, value=model):
                        _task(data, "t-single")["primary_model"] = value
                    self.assertIsNone(_row(_load(set_primary), "t-single")["initial_selection"])

    def test_routing_model_fallback_list_matches_the_router_source(self):
        self.assertEqual(sorted(awr.routing_model_names()), sorted(awr.FALLBACK_ROUTING_MODELS))
        for name in awr.FALLBACK_ROUTING_MODELS:
            with self.subTest(name=name):
                self.assertTrue(awr._alias(name, "auto"))


class OutcomeTests(unittest.TestCase):
    def test_reviewer_fix_needs_final_independent_pass(self):
        self.assertEqual(_row(_load(), "t-later-fail")["outcome"], "corrected_by_reviewer")

        def final_fails(data):
            next(c for c in _task(data, "t-later-fail", "r2")["checks"])["result"] = "fail"
        self.assertEqual(_row(_load(final_fails), "t-later-fail")["outcome"], "incorrect")

        def final_missing(data):
            _task(data, "t-later-fail", "r2")["checks"] = []
        self.assertEqual(_row(_load(final_missing), "t-later-fail")["outcome"], "unknown")

        def fail_without_fix(data):
            _task(data, "t-later-fail", "r2")["fixes"] = []
        self.assertEqual(_row(_load(fail_without_fix), "t-later-fail")["outcome"], "incorrect")

    def test_ci_tool_and_quota_failures_stay_separate(self):
        report = _load()
        self.assertEqual(_row(report, "t-ci")["outcome"], "ci_or_tool_failure")
        self.assertNotIn("ci_or_tool_failure", report["single_model"]["outcomes"].get("incorrect", []))
        self.assertEqual(awr._outcome([{"revision": "r1", "suite": "ci", "kind": "quota", "result": "fail"}], [], "r1", {"r1": 0}),
                         "ci_or_tool_failure")

    def test_cumulative_fix_rows_deduped_by_revision_and_by(self):
        def cumulative(data):
            rows = [t for t in data["tasks"] if t["task_id"] == "t-later-fail"]
            r1 = next(t for t in rows if t["submission_revision"] == "r1")
            r2 = next(t for t in rows if t["submission_revision"] == "r2")
            r1["fixes"] = [dict(f) for f in r2["fixes"]]  # cumulative history: r1 repeats r2's fix
        row = _row(_load(cumulative), "t-later-fail")
        self.assertEqual(row["fix_rounds"], {"fresh_worker": 0, "reviewer": 1})
        self.assertEqual(row["outcome"], "corrected_by_reviewer")

    def test_pass_with_failure_kind_is_not_infra_or_tool_failure(self):
        def append_pass_tool_failure(data):
            r2 = next(t for t in data["tasks"] if t["task_id"] == "t-later-fail" and t["submission_revision"] == "r2")
            r2["checks"] = r2["checks"] + [{"revision": "r2", "suite": "tool", "result": "pass", "kind": "tool_failure"}]
        row = _row(_load(append_pass_tool_failure), "t-later-fail")
        self.assertEqual(row["outcome"], "corrected_by_reviewer")
        self.assertEqual(awr._outcome([{"revision": "r1", "suite": "tool", "kind": "tool_failure", "result": "pass"}],
                                      [], "r1", {"r1": 0}), "unknown")  # pass + failure kind: not ci_or_tool_failure

    def test_local_only_pass_is_not_independent(self):
        def only_local(data):
            _task(data, "t-single")["checks"] = [{"revision": "r1", "suite": "local", "kind": "test", "result": "pass"}]
        self.assertEqual(_row(_load(only_local), "t-single")["outcome"], "unknown")

    def test_passing_infra_check_leaves_the_task_uncorrected(self):
        def append_pass_infra(data):
            _task(data, "t-single")["checks"].append(
                {"revision": "r1", "suite": "ci", "kind": "ci_infrastructure", "result": "pass"})
        self.assertEqual(_row(_load(append_pass_infra), "t-single")["outcome"], "passed_uncorrected")

    def test_final_independent_failure_is_incorrect_even_with_an_infra_failure(self):
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "pass"}]),
                _row_for("t", "r2", checks=[{"suite": "independent", "kind": "test", "result": "fail"},
                                            {"suite": "ci", "kind": "ci_infrastructure", "result": "fail"}],
                         fixes=[{"by": "reviewer"}])]
        row = _report_for(rows, ("r1", "r2"))["rows"][0]
        self.assertEqual(row["outcome"], "incorrect")  # the result is wrong, the infra noise does not hide it

    def test_an_infra_failure_next_to_a_wrong_result_stays_visible(self):
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "fail"},
                                            {"suite": "ci", "kind": "tool_failure", "result": "fail"}])]
        row = _report_for(rows, ("r1",))["rows"][0]
        self.assertEqual(row["outcome"], "incorrect")
        self.assertEqual([c["kind"] for c in row["checks"]], ["tool_failure", "test"])

    def test_a_fix_before_the_failure_is_not_a_correction(self):
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "pass"}],
                         fixes=[{"by": "fresh_worker"}]),
                _row_for("t", "r2", checks=[{"suite": "independent", "kind": "test", "result": "fail"}]),
                _row_for("t", "r3", checks=[{"suite": "independent", "kind": "test", "result": "pass"}])]
        row = _report_for(rows, ("r1", "r2", "r3"))["rows"][0]
        self.assertEqual(row["outcome"], "incorrect")  # the fix came before the failure it would correct

    def test_a_fix_at_the_failed_revision_is_not_a_correction(self):
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "fail"}],
                         fixes=[{"by": "fresh_worker"}]),
                _row_for("t", "r2", checks=[{"suite": "independent", "kind": "test", "result": "pass"}])]
        row = _report_for(rows, ("r1", "r2"))["rows"][0]
        self.assertEqual(row["outcome"], "incorrect")

    def test_a_later_fix_corrects_the_failure(self):
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "fail"}]),
                _row_for("t", "r2", checks=[{"suite": "independent", "kind": "test", "result": "pass"}],
                         fixes=[{"by": "reviewer"}])]
        row = _report_for(rows, ("r1", "r2"))["rows"][0]
        self.assertEqual(row["outcome"], "corrected_by_reviewer")

    def test_submission_order_decides_not_the_revision_label(self):
        # "r10" is the last submission; a lexical order would read it as the first.
        rows = [_row_for("t", "r1", checks=[{"suite": "independent", "kind": "test", "result": "fail"}]),
                _row_for("t", "r2", checks=[{"suite": "independent", "kind": "test", "result": "fail"}]),
                _row_for("t", "r10", checks=[{"suite": "independent", "kind": "test", "result": "pass"}],
                         fixes=[{"by": "fresh_worker"}])]
        row = _report_for(rows, ("r1", "r2", "r10"))["rows"][0]
        self.assertEqual(row["final_revision"], "r10")
        self.assertEqual(row["outcome"], "corrected_by_fresh_worker")

    def test_report_keeps_the_validated_checks_and_fixes(self):
        report = _load()
        row = _row(report, "t-later-fail")
        self.assertEqual(row["checks"], [
            {"revision": "r1", "kind": "test", "suite": "independent", "result": "fail"},
            {"revision": "r1", "kind": "test", "suite": "local", "result": "pass"},
            {"revision": "r2", "kind": "test", "suite": "independent", "result": "pass"},
        ])
        self.assertEqual(row["fixes"], [{"revision": "r2", "by": "reviewer"}])
        ci = _row(report, "t-ci")
        self.assertEqual(ci["checks"], [{"revision": "r1", "kind": "ci_infrastructure", "suite": "independent", "result": "fail"}])


class ReplayAndValidationTests(unittest.TestCase):
    def test_replay_dedupes_tasks_and_turns(self):
        data = _data()
        doubled = dict(data, tasks=data["tasks"] + copy.deepcopy(data["tasks"]),
                       turns=data["turns"] + copy.deepcopy(data["turns"]))
        report = awr.build_report(awr.load_capture_from(doubled))
        self.assertEqual(report["tasks"], 6)
        self.assertAlmostEqual(report["cost_usd_known_sum"], 0.23)
        self.assertEqual(_row(report, "t-single")["tokens"], {"input": 9000, "output": 1200})

    def test_conflicts_unknown_revisions_and_bad_rows_are_rejected(self):
        def turn_conflict(d):
            t = copy.deepcopy(next(t for t in d["turns"] if t["task_id"] == "t-single"))
            t["model"] = "m-other"
            d["turns"].append(t)

        def unknown_turn_revision(d):
            next(t for t in d["turns"] if t["task_id"] == "t-single")["submission_revision"] = "r9"

        def unknown_check_revision(d):
            _task(d, "t-single")["checks"][0]["revision"] = "r9"

        def conflicting_requested(d):
            _task(d, "t-fallback", "r2")["requested"] = "Auto"

        def null_check(d):
            _task(d, "t-single")["checks"] = [None]

        def bad_enum(d):
            _task(d, "t-single")["checks"][0]["result"] = "ok"

        def bad_fix(d):
            _task(d, "t-fallback", "r2")["fixes"] = [{"revision": "r2", "by": "root"}]

        def nan_cost(d):
            _task(d, "t-single")["cost_usd"] = math.nan

        def negative_tokens(d):
            next(t for t in d["turns"] if t["task_id"] == "t-single")["output_tokens"] = -1

        def fractional_tokens(d):
            next(t for t in d["turns"] if t["task_id"] == "t-single")["output_tokens"] = 1.5

        def unsafe_label(d):
            _task(d, "t-single")["task_id"] = "t-single\n| injected"

        def structured_label(d):
            _task(d, "t-single")["submission_revision"] = {"sha": "r1"}

        def checks_not_a_list(d):
            _task(d, "t-single")["checks"] = {"r1": "pass"}
        for mutate in (turn_conflict, unknown_turn_revision, unknown_check_revision, conflicting_requested,
                       null_check, bad_enum, bad_fix, nan_cost, negative_tokens, fractional_tokens,
                       unsafe_label, structured_label, checks_not_a_list):
            with self.subTest(mutate=mutate.__name__), self.assertRaises(awr.InvalidCapture):
                awr.load_capture_from(_data(mutate))

    def test_known_zero_cost_stays_zero(self):
        def zero_cost(d):
            _task(d, "t-ci")["cost_usd"] = 0
        report = _load(zero_cost)
        self.assertEqual(_row(report, "t-ci")["cost_usd"], 0)
        self.assertEqual(report["cost_known_tasks"], 4)
        self.assertEqual(report["cost_usd_known_sum"], 0.23)

    def test_no_ranking_no_prompt_fields_no_md_out(self):
        report = _load()
        self.assertIsNone(report["ranking"])
        self.assertEqual(report["by_attribution"], {"single_model": 3, "switched_models": 1, "fallback": 1, "unknown": 1})
        md = awr.render_markdown(report)
        self.assertIn("| t-single | auto | prov-a/m-a | r1 | r1 | session_pin | prov-a/m-a | single_model | passed_uncorrected |", md)
        self.assertNotIn("prompt", md.lower())
        with self.assertRaises(SystemExit):
            awr.main(["--capture", str(EXAMPLE), "--md-out", str(EXAMPLE)])


if __name__ == "__main__":
    unittest.main()
