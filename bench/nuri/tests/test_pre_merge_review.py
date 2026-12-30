"""Offline regression tests for independent pre-merge review verification (#435).

Synthetic in-code fixtures only: no network, no live inference, no prompts,
completions, patches, production data or credentials. Run:
    python3 -m unittest bench.nuri.tests.test_pre_merge_review -v
"""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import pre_merge_review as pmr  # noqa: E402

REV = "a" * 40
OTHER_REV = "b" * 40
TASK_ID = "rt-alias-01"
TASK_VERSION = "task-v1"
RUBRIC_VERSION = "rubric-v1"
REVIEW_SCHEMA = "nuri_pre_merge_review_v1"
CALIBRATION_SCHEMA = "nuri_judge_calibration_v1"


def review(reviewer_id="reviewer-codex", family="codex", **overrides):
    entry = {
        "reviewer_id": reviewer_id,
        "reviewer_family": family,
        "independent": True,
        "served_by": family,
        "revision": REV,
        "task_version": TASK_VERSION,
        "rubric_version": RUBRIC_VERSION,
        "decision": "approve",
        "evidence": "read the diff and reproduced the fixture",
        "findings": [],
    }
    entry.update(overrides)
    return entry


def bundle(reviews=None, **overrides):
    if reviews is None:
        reviews = [review(), review("reviewer-antigravity", "antigravity")]
        expected = ["reviewer-codex", "reviewer-antigravity"]
    else:
        expected = [entry["reviewer_id"] for entry in reviews]
    data = {
        "schema": REVIEW_SCHEMA,
        "target": {
            "revision": REV,
            "task_id": TASK_ID,
            "task_version": TASK_VERSION,
            "rubric_version": RUBRIC_VERSION,
        },
        "author": {"identity": "author-pi", "family": "pi"},
        "expected_reviewers": expected,
        "reviews": reviews,
    }
    data.update(overrides)
    return data


def finding(**overrides):
    entry = {
        "finding_id": "f-1",
        "defect_category": "wrong_behavior",
        "evidence": "fixture rt-alias-01 fails at this revision",
        "infrastructure_failure": False,
        "regression_ref": "rt-alias-01::stale_configuration",
        "fix_ref": "commit:abc123",
        "status": "open",
    }
    entry.update(overrides)
    return entry


def calibration_case(case_id="case-1", domain="coding", kind="executable_ground_truth", **overrides):
    entry = {
        "case_id": case_id,
        "domain": domain,
        "kind": kind,
        "ground_truth": "pass",
        "test_ref": "bench/nuri/repo_tasks/tasks.json::rt-alias-01",
        "judge_verdicts": {"judge-a": "pass", "judge-b": "pass"},
    }
    entry.update(overrides)
    return entry


def calibration(cases=None, **overrides):
    data = {
        "schema": CALIBRATION_SCHEMA,
        "rubric_version": RUBRIC_VERSION,
        "judges": ["judge-a", "judge-b"],
        "cases": cases if cases is not None else [calibration_case()],
    }
    data.update(overrides)
    return data


class ReviewValidationTests(unittest.TestCase):
    def test_two_independent_approvals_clear(self):
        validation = pmr.validate_reviews(bundle())
        self.assertEqual(validation["decision"], "cleared")
        self.assertEqual(len(validation["accepted"]), 2)
        self.assertEqual(validation["rejected"], [])
        self.assertEqual(validation["abstains"], [])

    def test_missing_reviewer_abstains_and_stays_visible(self):
        data = bundle()
        data["expected_reviewers"] = ["reviewer-codex", "reviewer-antigravity", "reviewer-missing"]
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["decision"], "abstain")
        self.assertIn(
            {"reviewer_id": "reviewer-missing", "reason": "missing_reviewer"},
            validation["abstains"],
        )

    def test_no_reviews_abstains_not_cleared(self):
        validation = pmr.validate_reviews(bundle(reviews=[], expected_reviewers=["reviewer-codex"]))
        self.assertEqual(validation["decision"], "abstain")
        self.assertEqual(validation["accepted"], [])

    def test_self_review_is_rejected(self):
        data = bundle([review("author-pi", "pi")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["decision"], "abstain")
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "self_review")

    def test_same_family_review_is_rejected_not_independent(self):
        data = bundle([review("reviewer-pi", "pi")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "not_independent")

    def test_independent_false_is_rejected(self):
        data = bundle([review(independent=False)])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "not_independent")

    def test_auto_fallback_review_is_rejected(self):
        data = bundle([review(served_by="auto")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "auto_fallback")

    def test_rescue_alias_is_rejected_as_auto_fallback(self):
        data = bundle([review(reviewer_id="reviewer-codex", served_by="weave-auto")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "auto_fallback")

    def test_stale_revision_is_rejected(self):
        data = bundle([review(reviewer_id="reviewer-codex", revision=OTHER_REV)])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "stale_revision")

    def test_version_mismatch_is_rejected(self):
        data = bundle([review(task_version="task-v2")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "version_mismatch")
        data = bundle([review(rubric_version="rubric-v2")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["rejected"][0]["reason"], "version_mismatch")

    def test_duplicate_reviewer_is_rejected(self):
        entries = [review(), review()]
        data = bundle(entries)
        validation = pmr.validate_reviews(data)
        self.assertEqual(len(validation["accepted"]), 1)
        self.assertEqual(validation["rejected"][0]["reason"], "duplicate")

    def test_missing_metadata_and_evidence_are_rejected(self):
        data = bundle([review(decision="")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["rejected"][0]["reason"], "missing_metadata")
        data = bundle([review(evidence="  ")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["rejected"][0]["reason"], "missing_evidence")

    def test_request_changes_blocks(self):
        review_c = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding()],
        )
        validation = pmr.validate_reviews(bundle([review_c]))
        self.assertEqual(validation["decision"], "changes_requested")
        self.assertEqual(len(validation["accepted"]), 1)

    def test_invalid_finding_is_dropped_and_visible(self):
        review_c = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding(defect_category=""), finding(evidence="")],
        )
        validation = pmr.validate_reviews(bundle([review_c]))
        self.assertEqual(len(validation["rejected_findings"]), 2)
        self.assertEqual(validation["accepted"][0]["findings"], [])


class FindingAttachmentTests(unittest.TestCase):
    def attach(self, data):
        validation = pmr.validate_reviews(data)
        return pmr.attach_findings(validation, data)

    def test_open_product_defect_attached_to_task_and_revision(self):
        review_c = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding()],
        )
        attached = self.attach(bundle([review_c]))
        self.assertEqual(attached["revision"], REV)
        self.assertEqual(attached["task_id"], TASK_ID)
        self.assertEqual(attached["counts"]["open"], 1)
        self.assertEqual(attached["counts"]["infrastructure_failures"], 0)
        item = attached["findings"][0]
        self.assertEqual(item["defect_category"], "wrong_behavior")
        self.assertEqual(item["regression_ref"], "rt-alias-01::stale_configuration")
        self.assertEqual(item["fix_ref"], "commit:abc123")
        self.assertEqual(item["reviewer_id"], "reviewer-codex")
        self.assertEqual(item["task_id"], TASK_ID)
        self.assertEqual(item["revision"], REV)

    def test_infrastructure_failure_distinguished(self):
        review_c = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding(infrastructure_failure=True)],
        )
        attached = self.attach(bundle([review_c]))
        self.assertEqual(attached["counts"]["infrastructure_failures"], 1)
        self.assertEqual(attached["counts"]["product_defects"], 0)
        self.assertTrue(attached["findings"][0]["infrastructure_failure"])

    def test_repeated_comment_not_counted_twice(self):
        first = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding(finding_id="f-1")],
        )
        second = review(
            reviewer_id="reviewer-antigravity",
            family="antigravity",
            decision="request_changes",
            findings=[finding(finding_id="f-2")],
        )
        attached = self.attach(bundle([first, second]))
        self.assertEqual(attached["counts"]["open"], 1)
        self.assertEqual(attached["counts"]["repeats_collapsed"], 1)
        self.assertEqual(attached["findings"][0]["repeats"], 2)

    def test_finding_can_be_withdrawn(self):
        first = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding(finding_id="f-1")],
        )
        withdrawn = review(
            reviewer_id="reviewer-antigravity",
            family="antigravity",
            decision="approve",
            findings=[finding(finding_id="f-1", status="withdrawn", withdraws="f-1")],
        )
        attached = self.attach(bundle([first, withdrawn]))
        self.assertEqual(attached["counts"]["open"], 0)
        self.assertEqual(attached["counts"]["withdrawn"], 1)
        self.assertEqual(attached["findings"], [])
        self.assertEqual(attached["withdrawn"][0]["status"], "withdrawn")

    def test_opt_out_attaches_no_findings(self):
        review_c = review(
            reviewer_id="reviewer-codex",
            decision="request_changes",
            findings=[finding()],
        )
        data = bundle([review_c], opt_out=True)
        attached = self.attach(data)
        self.assertTrue(attached["opt_out"])
        self.assertEqual(attached["findings"], [])
        self.assertEqual(attached["counts"]["open"], 0)

    def test_retention_and_deletion_recorded(self):
        data = bundle(retention_days=30, deletion={"requested": ["finding:f-1"], "policy": "drop-on-request"})
        attached = self.attach(data)
        self.assertEqual(attached["retention_days"], 30)
        self.assertEqual(attached["deletion"]["policy"], "drop-on-request")
        self.assertEqual(attached["deletion"]["requested"], ["finding:f-1"])

    def test_invalid_retention_rejected(self):
        with self.assertRaises(pmr.ReviewInputError):
            self.attach(bundle(retention_days=-1))


class JudgeCalibrationTests(unittest.TestCase):
    def test_executable_ground_truth_outranks_unsupported_vote(self):
        case = calibration_case(
            ground_truth="fail",
            judge_verdicts={"judge-a": "pass", "judge-b": "pass"},
        )
        report = pmr.calibrate_judges(calibration([case]))
        self.assertEqual(report["cases"][0]["effective_decision"], "fail")
        self.assertEqual(report["judges"]["judge-a"]["false_passes"], 1)
        self.assertEqual(report["judges"]["judge-b"]["false_passes"], 1)
        self.assertEqual(report["judges"]["judge-a"]["agreed"], 0)

    def test_plausible_incorrect_answer_counts_false_pass_by_domain(self):
        case = calibration_case(
            kind="plausible_incorrect",
            domain="tools",
            ground_truth="fail",
            judge_verdicts={"judge-a": "pass", "judge-b": "fail"},
        )
        report = pmr.calibrate_judges(calibration([case]))
        self.assertEqual(report["domains"]["tools"]["false_passes"], 1)
        self.assertEqual(report["domains"]["tools"]["samples"], 1)
        self.assertEqual(report["judges"]["judge-a"]["by_domain"]["tools"]["false_passes"], 1)
        self.assertEqual(report["adjudication_required"], ["case-1"])

    def test_false_failures_counted_by_domain(self):
        case = calibration_case(
            domain="reasoning",
            ground_truth="pass",
            judge_verdicts={"judge-a": "fail", "judge-b": "pass"},
        )
        report = pmr.calibrate_judges(calibration([case]))
        self.assertEqual(report["domains"]["reasoning"]["false_failures"], 1)

    def test_strict_format_failure_counted(self):
        case = calibration_case(
            kind="strict_format_failure",
            domain="general",
            ground_truth="fail",
            judge_verdicts={"judge-a": "not-json", "judge-b": "fail"},
        )
        report = pmr.calibrate_judges(calibration([case]))
        self.assertEqual(report["judges"]["judge-a"]["strict_format_failures"], 1)
        self.assertEqual(report["judges"]["judge-b"]["strict_format_failures"], 0)
        self.assertEqual(report["domains"]["general"]["strict_format_failures"], 1)

    def test_judge_disagreement_requires_adjudication(self):
        case = calibration_case(
            ground_truth="fail",
            judge_verdicts={"judge-a": "pass", "judge-b": "fail"},
        )
        report = pmr.calibrate_judges(calibration([case]))
        self.assertEqual(report["cases"][0]["disagreement"], True)
        self.assertEqual(report["adjudication_required"], ["case-1"])

    def test_adjudication_resolves_disagreement(self):
        case = calibration_case(
            ground_truth="fail",
            judge_verdicts={"judge-a": "pass", "judge-b": "fail"},
        )
        data = calibration(
            [case],
            adjudications=[
                {"case_id": "case-1", "adjudicator_id": "operator-1", "decision": "fail", "rationale": "test fails"}
            ],
        )
        report = pmr.calibrate_judges(data)
        self.assertEqual(report["adjudication_required"], [])
        self.assertEqual(report["cases"][0]["adjudicated"], True)

    def test_reproducible_test_beats_conflicting_adjudication(self):
        case = calibration_case(
            ground_truth="fail",
            judge_verdicts={"judge-a": "pass", "judge-b": "fail"},
        )
        data = calibration(
            [case],
            adjudications=[
                {"case_id": "case-1", "adjudicator_id": "operator-1", "decision": "pass", "rationale": "looks fine"}
            ],
        )
        report = pmr.calibrate_judges(data)
        self.assertEqual(report["cases"][0]["effective_decision"], "fail")
        self.assertEqual(report["adjudication_conflicts"], ["case-1"])

    def test_calibration_requires_reproducible_test_ref(self):
        case = calibration_case(kind="executable_ground_truth", test_ref="")
        with self.assertRaises(pmr.ReviewInputError):
            pmr.calibrate_judges(calibration([case]))

    def test_uncalibrated_judge_blocks(self):
        case = calibration_case(judge_verdicts={"judge-a": "pass", "judge-b": "pass"})
        data = calibration([case], judges=["judge-a", "judge-b", "judge-new"])
        report = pmr.calibrate_judges(data)
        self.assertIn("judge-new", report["uncalibrated_judges"])

    def test_stale_calibration_rubric_blocks(self):
        data = calibration([calibration_case()], rubric_version="rubric-v0")
        combined = pmr.build_report(bundle(), data)
        self.assertIn("stale_calibration", combined["blocking_reasons"])
        self.assertNotEqual(combined["decision"], "cleared")


class CombinedReportTests(unittest.TestCase):
    def test_cleared_requires_reviews_and_calibration(self):
        report = pmr.build_report(bundle(), calibration())
        self.assertEqual(report["decision"], "cleared")
        self.assertEqual(report["blocking_reasons"], [])

    def test_missing_review_abstains_not_cleared(self):
        report = pmr.build_report(bundle(reviews=[]), calibration())
        self.assertEqual(report["decision"], "abstain")

    def test_opt_out_is_visible_in_report(self):
        data = bundle(
            [review("reviewer-codex", "codex", decision="request_changes", findings=[finding()])],
            opt_out=True,
        )
        report = pmr.build_report(data)
        self.assertTrue(report["findings"]["opt_out"])
        self.assertFalse(any(item["defect_category"] for item in report["findings"]["findings"]))

    def test_report_is_repeatable(self):
        first = pmr.build_report(bundle(), calibration())
        second = pmr.build_report(bundle(), calibration())
        self.assertEqual(first, second)


class InputAndCliTests(unittest.TestCase):
    def test_invalid_schema_rejected(self):
        with self.assertRaises(pmr.ReviewInputError):
            pmr.validate_reviews(bundle(schema="other"))
        with self.assertRaises(pmr.ReviewInputError):
            pmr.calibrate_judges(calibration(schema="other"))

    def test_invalid_json_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "bundle.json"
            path.write_text("{not json", encoding="utf-8")
            with self.assertRaises(pmr.ReviewInputError):
                pmr.load_bundle(path)

    def test_cli_writes_reports_and_exit_codes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path = root / "reviews.json"
            calibration_path = root / "calibration.json"
            json_out = root / "report.json"
            md_out = root / "report.md"
            review_path.write_text(json.dumps(bundle()), encoding="utf-8")
            calibration_path.write_text(json.dumps(calibration()), encoding="utf-8")
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--json-out",
                    str(json_out),
                    "--markdown-out",
                    str(md_out),
                ]
            )
            self.assertEqual(code, 0)
            report = json.loads(json_out.read_text(encoding="utf-8"))
            self.assertEqual(report["decision"], "cleared")
            self.assertIn("cleared", md_out.read_text(encoding="utf-8"))

            blocked = bundle(
                [review("reviewer-codex", "codex", revision=OTHER_REV)],
            )
            review_path.write_text(json.dumps(blocked), encoding="utf-8")
            code = pmr.main(["--review-bundle", str(review_path), "--json-out", str(json_out)])
            self.assertEqual(code, 2)

    def test_module_has_no_network_imports(self):
        source = (NURI_ROOT / "pre_merge_review.py").read_text(encoding="utf-8")
        for banned in ("urllib", "http.client", "socket", "requests", "httpx"):
            self.assertNotIn(banned, source)


if __name__ == "__main__":
    unittest.main()
