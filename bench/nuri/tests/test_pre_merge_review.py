"""Offline regression tests for independent pre-merge review verification (#435).

Synthetic in-code fixtures only: no network, no live inference, no prompts,
completions, patches, production data or credentials. Run:
    python3 -m unittest bench.nuri.tests.test_pre_merge_review -v
"""

from __future__ import annotations

import json
import os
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


class ReviewHardeningTests(unittest.TestCase):
    """Regressions for the independent pre-merge review fail-open defects."""

    def test_expected_reviewer_rejected_is_not_present_and_never_clears(self):
        for overrides, reason in (
            ({"independent": False}, "not_independent"),
            ({"served_by": "auto"}, "auto_fallback"),
            ({"revision": OTHER_REV}, "stale_revision"),
        ):
            data = bundle(
                [review(), review("reviewer-antigravity", "antigravity", **overrides)],
                expected_reviewers=["reviewer-codex", "reviewer-antigravity"],
            )
            validation = pmr.validate_reviews(data)
            self.assertEqual(validation["decision"], "abstain", reason)
            self.assertEqual(validation["rejected"][0]["reason"], reason)
            self.assertIn(
                {"reviewer_id": "reviewer-antigravity", "reason": "missing_reviewer"},
                validation["abstains"],
            )
            report = pmr.build_report(data, calibration())
            self.assertEqual(report["decision"], "abstain", reason)

    def test_expected_reviewer_abstaining_is_missing_evidence_and_never_clears(self):
        data = bundle([review(), review("reviewer-antigravity", "antigravity", decision="abstain")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["decision"], "abstain")
        self.assertIn(
            {"reviewer_id": "reviewer-antigravity", "reason": "reviewer_abstained"},
            validation["abstains"],
        )
        report = pmr.build_report(data, calibration())
        self.assertEqual(report["decision"], "abstain")
        self.assertIn(
            {"reviewer_id": "reviewer-antigravity", "reason": "reviewer_abstained"},
            report["visible_abstains"],
        )

    def test_non_expected_reviewer_abstaining_keeps_gate_clear(self):
        # An extra, non-expected reviewer abstaining is visible but is not missing evidence.
        data = bundle(
            [review(), review("reviewer-antigravity", "antigravity"), review("reviewer-extra", "extra", decision="abstain")],
            expected_reviewers=["reviewer-codex", "reviewer-antigravity"],
        )
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["decision"], "cleared")
        self.assertIn({"reviewer_id": "reviewer-extra", "reason": "reviewer_abstained"}, validation["abstains"])

    def test_open_finding_with_withdraws_keeps_its_own_status(self):
        # A reviewer files an open defect and withdraws another finding in the same review.
        review_c = review(
            decision="request_changes",
            findings=[
                finding(finding_id="f-1", withdraws="f-0"),
                finding(finding_id="f-2", evidence="second defect"),
            ],
        )
        first = review(
            reviewer_id="reviewer-antigravity",
            family="antigravity",
            decision="approve",
            findings=[finding(finding_id="f-0", evidence="zeroth defect")],
        )
        attached = pmr.attach_findings(pmr.validate_reviews(bundle([first, review_c])), None)
        statuses = {item["finding_id"]: item["status"] for item in attached["findings"] + attached["withdrawn"]}
        self.assertEqual(statuses["f-1"], "open")
        self.assertEqual(statuses["f-0"], "withdrawn")
        self.assertEqual(statuses["f-2"], "open")
        self.assertEqual(attached["counts"]["open"], 2)
        self.assertEqual(attached["counts"]["withdrawn"], 1)

    def test_open_finding_with_withdraws_also_collapses_as_repeat(self):
        first = review(decision="request_changes", findings=[finding(finding_id="f-1")])
        second = review(
            reviewer_id="reviewer-antigravity",
            family="antigravity",
            decision="request_changes",
            findings=[finding(finding_id="f-9", withdraws="f-2")],
        )
        attached = pmr.attach_findings(pmr.validate_reviews(bundle([first, second])), None)
        self.assertEqual(attached["counts"]["repeats_collapsed"], 1)
        self.assertEqual(attached["counts"]["open"], 1)
        self.assertEqual(attached["counts"]["withdrawn"], 0)

    def test_product_defect_beats_infrastructure_failure_in_any_order(self):
        for entries in (
            (
                review(decision="request_changes", findings=[finding(infrastructure_failure=True)]),
                review(
                    "reviewer-antigravity",
                    "antigravity",
                    decision="request_changes",
                    findings=[finding(infrastructure_failure=False)],
                ),
            ),
            (
                review(decision="request_changes", findings=[finding(infrastructure_failure=False)]),
                review(
                    "reviewer-antigravity",
                    "antigravity",
                    decision="request_changes",
                    findings=[finding(infrastructure_failure=True)],
                ),
            ),
        ):
            attached = pmr.attach_findings(pmr.validate_reviews(bundle(list(entries))), None)
            self.assertEqual(attached["counts"]["open"], 1)
            self.assertEqual(attached["counts"]["repeats_collapsed"], 1)
            self.assertEqual(attached["counts"]["product_defects"], 1)
            self.assertEqual(attached["counts"]["infrastructure_failures"], 0)

    def test_auto_detection_rejects_aliases_tokenization_and_non_strings(self):
        for served_by in (
            "auto",
            "AUTO",
            "Auto ",
            "weave-auto",
            "402-router/auto",
            "auto-rescue",
            "auto-fallback",
            "weave-auto-rescue",
            "auto/anything",
            "router.auto",
            "auto_candidate",
            "codex (auto rescue)",
        ):
            data = bundle([review(served_by=served_by)])
            validation = pmr.validate_reviews(data)
            self.assertEqual(validation["accepted"], [], served_by)
            self.assertEqual(validation["rejected"][0]["reason"], "auto_fallback", served_by)
        for served_by in (None, True, False, 7, 1.5, ["codex"], {"name": "codex"}, "", "   "):
            data = bundle([review(served_by=served_by)])
            validation = pmr.validate_reviews(data)
            self.assertEqual(validation["accepted"], [], repr(served_by))
            self.assertEqual(validation["rejected"][0]["reason"], "auto_fallback", repr(served_by))

    def test_auto_detection_keeps_legitimate_names(self):
        for served_by in ("codex", "antigravity", "Codex ", "autonomy", "cairo", "weave", "automerge-model"):
            validation = pmr.validate_reviews(bundle([review(served_by=served_by)]))
            self.assertEqual(validation["rejected"], [], served_by)
            self.assertEqual(len(validation["accepted"]), 1, served_by)

    def test_served_by_matching_author_identity_is_rejected(self):
        for served_by in ("author-pi", "Author-Pi", " author-pi "):
            data = bundle([review(served_by=served_by)])
            validation = pmr.validate_reviews(data)
            self.assertEqual(validation["accepted"], [], served_by)
            self.assertEqual(validation["rejected"][0]["reason"], "self_review", served_by)
        for served_by in ("pi", "PI"):
            data = bundle([review(served_by=served_by)])
            validation = pmr.validate_reviews(data)
            self.assertEqual(validation["accepted"], [], served_by)
            self.assertEqual(validation["rejected"][0]["reason"], "not_independent", served_by)

    def test_self_review_and_family_checks_are_case_insensitive(self):
        data = bundle([review("Author-Pi", "codex")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "self_review")
        data = bundle([review("reviewer-pi", "Pi", served_by="other")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["accepted"], [])
        self.assertEqual(validation["rejected"][0]["reason"], "not_independent")
        data = bundle([review(" Reviewer-Codex ", "codex")])
        validation = pmr.validate_reviews(data)
        self.assertEqual(len(validation["accepted"]), 1)
        self.assertEqual(validation["accepted"][0]["reviewer_id"], "Reviewer-Codex")

    def test_duplicate_reviewer_detection_is_case_insensitive(self):
        entries = [review("Reviewer-Codex", "codex"), review("reviewer-codex", "codex", served_by="other")]
        validation = pmr.validate_reviews(bundle(entries))
        self.assertEqual(len(validation["accepted"]), 1)
        self.assertEqual(validation["rejected"][0]["reason"], "duplicate")

    def test_expected_reviewer_matching_is_case_insensitive(self):
        for expected in (["Reviewer-Codex", "reviewer-antigravity"], ["REVIEWER-CODEX", "reviewer-antigravity"]):
            validation = pmr.validate_reviews(bundle(expected_reviewers=expected))
            self.assertEqual(validation["decision"], "cleared", expected)
            self.assertEqual(validation["abstains"], [], expected)

    def test_target_revision_requires_exact_40_hex_sha(self):
        for bad in ("abc123", "g" * 40, "a" * 39, "a" * 41, "0x" + "a" * 38, "a" * 40 + "\n", 12345, None, ""):
            data = bundle()
            data["target"]["revision"] = bad
            with self.assertRaises(pmr.ReviewInputError, msg=repr(bad)):
                pmr.validate_reviews(data)

    def test_review_revision_requires_exact_40_hex_sha(self):
        for bad in ("abc123", "g" * 40, "a" * 39, "a" * 41, "a" * 40 + "\n", "0x" + "a" * 38):
            with self.assertRaises(pmr.ReviewInputError, msg=repr(bad)):
                pmr.validate_reviews(bundle([review(revision=bad)]))
        # A non-string revision is missing metadata, not a crash, and never counts as present.
        validation = pmr.validate_reviews(bundle([review(), review("reviewer-antigravity", "antigravity", revision=12345)]))
        self.assertEqual(validation["decision"], "abstain")
        self.assertEqual(validation["rejected"][0]["reason"], "missing_metadata")

    def test_uppercase_revision_is_lowercased_before_compare(self):
        upper = REV.upper()  # "A" * 40
        data = bundle(
            [review(revision=upper), review("reviewer-antigravity", "antigravity", revision=upper)],
        )
        data["target"]["revision"] = upper
        validation = pmr.validate_reviews(data)
        self.assertEqual(validation["decision"], "cleared")
        self.assertEqual(validation["target"]["revision"], REV)
        self.assertEqual(validation["accepted"][0]["revision"], REV)

    def test_attach_findings_without_bundle_preserves_policy(self):
        data = bundle(retention_days=30, deletion={"requested": ["finding:f-1"], "policy": "drop-on-request"})
        validation = pmr.validate_reviews(data)
        attached = pmr.attach_findings(validation, None)
        self.assertEqual(attached["retention_days"], 30)
        self.assertEqual(attached["deletion"]["policy"], "drop-on-request")
        self.assertEqual(attached["deletion"]["requested"], ["finding:f-1"])
        opt_out = pmr.validate_reviews(bundle(opt_out=True))
        attached = pmr.attach_findings(opt_out, None)
        self.assertTrue(attached["opt_out"])


class CalibrationHardeningTests(unittest.TestCase):
    def test_adjudication_requires_nonempty_rationale(self):
        for rationale in (None, "", "   ", 7, True):
            data = calibration(
                [calibration_case(ground_truth="fail", judge_verdicts={"judge-a": "pass", "judge-b": "fail"})],
                adjudications=[
                    {"case_id": "case-1", "adjudicator_id": "operator-1", "decision": "fail", "rationale": rationale}
                ],
            )
            with self.assertRaises(pmr.ReviewInputError, msg=repr(rationale)):
                pmr.calibrate_judges(data)

    def test_duplicate_adjudication_rejected(self):
        entry = {"case_id": "case-1", "adjudicator_id": "operator-1", "decision": "fail", "rationale": "test fails"}
        for duplicates in ([entry, dict(entry)], [entry, dict(entry, case_id=" Case-1 ")]):
            with self.assertRaises(pmr.ReviewInputError):
                pmr.calibrate_judges(calibration(adjudications=duplicates))

    def test_unknown_case_adjudication_rejected(self):
        entry = {"case_id": "case-404", "adjudicator_id": "operator-1", "decision": "fail", "rationale": "test fails"}
        with self.assertRaises(pmr.ReviewInputError):
            pmr.calibrate_judges(calibration(adjudications=[entry]))

    def test_missing_or_malformed_rubric_version_rejected(self):
        for value in (None, "", "   ", 7, True):
            data = calibration(rubric_version=value)
            data.pop("rubric_version", None) if value is None else None
            with self.assertRaises(pmr.ReviewInputError, msg=repr(value)):
                pmr.calibrate_judges(data)
        data = calibration()
        data.pop("rubric_version")
        with self.assertRaises(pmr.ReviewInputError):
            pmr.calibrate_judges(data)

    def test_adjudicator_matching_author_or_reviewer_rejected(self):
        data = bundle(
            [review(), review("reviewer-antigravity", "antigravity")],
        )
        data["calibration"] = calibration(
            [calibration_case(ground_truth="fail", judge_verdicts={"judge-a": "pass", "judge-b": "fail"})],
            adjudications=[
                {"case_id": "case-1", "adjudicator_id": "Author-Pi", "decision": "fail", "rationale": "test fails"}
            ],
        )
        # calibrate_judges learns the author/reviewer identities from the review bundle.
        with self.assertRaises(pmr.ReviewInputError):
            pmr.build_report(data, data["calibration"])
        data["calibration"]["adjudications"][0]["adjudicator_id"] = " Reviewer-Codex "
        with self.assertRaises(pmr.ReviewInputError):
            pmr.build_report(data, data["calibration"])


class OutputPathSafetyTests(unittest.TestCase):
    def _write_inputs(self, root):
        review_path = root / "reviews.json"
        calibration_path = root / "calibration.json"
        review_path.write_text(json.dumps(bundle()), encoding="utf-8")
        calibration_path.write_text(json.dumps(calibration()), encoding="utf-8")
        return review_path, calibration_path

    def test_output_colliding_with_input_rejected_before_writing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            before = review_path.read_bytes()
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--json-out",
                    str(review_path),
                ]
            )
            self.assertEqual(code, 1)
            self.assertEqual(review_path.read_bytes(), before)
            self.assertEqual(json.loads(review_path.read_text(encoding="utf-8"))["schema"], REVIEW_SCHEMA)

    def test_json_and_markdown_outputs_colliding_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            out = root / "report"
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--json-out",
                    str(out),
                    "--markdown-out",
                    str(out),
                ]
            )
            self.assertEqual(code, 1)
            self.assertFalse(out.exists())

    def test_output_colliding_via_symlink_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            link = root / "link.json"
            link.symlink_to(review_path)
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--json-out",
                    str(link),
                ]
            )
            self.assertEqual(code, 1)
            self.assertEqual(json.loads(review_path.read_text(encoding="utf-8"))["schema"], REVIEW_SCHEMA)

    def test_output_colliding_via_hardlink_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            link = root / "hard.json"
            os.link(review_path, link)
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--markdown-out",
                    str(link),
                ]
            )
            self.assertEqual(code, 1)
            self.assertEqual(json.loads(review_path.read_text(encoding="utf-8"))["schema"], REVIEW_SCHEMA)

    def test_output_colliding_via_dotted_path_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            dotted = root / "sub" / ".." / "reviews.json"
            code = pmr.main(["--review-bundle", str(review_path), "--json-out", str(dotted)])
            self.assertEqual(code, 1)
            self.assertEqual(json.loads(review_path.read_text(encoding="utf-8"))["schema"], REVIEW_SCHEMA)

    def test_distinct_paths_still_write(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            review_path, calibration_path = self._write_inputs(root)
            code = pmr.main(
                [
                    "--review-bundle",
                    str(review_path),
                    "--calibration",
                    str(calibration_path),
                    "--json-out",
                    str(root / "r.json"),
                    "--markdown-out",
                    str(root / "r.md"),
                ]
            )
            self.assertEqual(code, 0)
            self.assertTrue((root / "r.json").exists())
            self.assertTrue((root / "r.md").exists())


if __name__ == "__main__":
    unittest.main()
