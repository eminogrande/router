#!/usr/bin/env python3
"""Offline regression tests for the read-only discovery coverage report (#375)."""

from __future__ import annotations

import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_model_coverage as coverage  # noqa: E402
import nuri_model_lifecycle as actor  # noqa: E402

HERE = Path(__file__).resolve().parent
FIXTURE = HERE / "fixtures" / "nuri_model_coverage"
ROOT = FIXTURE / "testdata" / "root"


def load(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def eval_row(prompt, model="talios-2", selected="talios-2", scores=(0.8, 0.9, 0.7), quality=0.8, error=None):
    # #421: a row is graded evidence only when it explicitly claims a normally
    # terminated answer, so every valid fixture carries the completion claim.
    return {"id": prompt, "model": model, "selected_model": selected, "judge_scores": list(scores),
            "quality": quality, "error": error, "finish_reason": "stop", "answer_complete": True}


def eval_report(rows, judges=("j1", "j2", "j3"), **extra):
    document = {"schema_version": "nuri-model-evaluation-v1", "dry_run": False,
                "judge_models": list(judges), "models": {"talios-2": {"succeeded": 3}},
                "results": rows}
    document.update(extra)
    return document


SCOPE_ENDPOINTS = ["alpha_gateway", "beta_forge", "delta_relay", "gamma_curated", "openrouter"]


def run_tool(findings, catalog=None, confirmation=None, root=ROOT, names=False, expected=None, reports=None):
    with tempfile.TemporaryDirectory() as tmp:
        out = Path(tmp) / "report.json"
        args = [sys.executable, str(HERE / "nuri_model_coverage.py"),
                "--root", str(root), "--findings", str(findings), "--json-out", str(out)]
        if catalog:
            args += ["--catalog", str(catalog)]
        if confirmation:
            args += ["--confirmation", str(confirmation)]
        if names:
            args.append("--endpoint-names")
        if expected:
            args += ["--expected-endpoints", str(expected)]
        for report in reports or []:
            args += ["--evaluation-report", str(report)]
        proc = subprocess.run(args, capture_output=True, text=True)
        return proc.returncode, load(out), proc.stdout


def add_global_only(catalog):
    catalog["models"].extend([
        {
            "id": "orbit-7",
            "tier": "unknown",
            "bindings": [{
                "provider": "global_vault", "upstream_id": "orbit-7",
                "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0,
            }],
        },
        {
            "id": "global-a",
            "tier": "unknown",
            "bindings": [{
                "provider": "global_vault2", "upstream_id": "dup-1",
                "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0,
            }],
        },
        {
            "id": "global-b",
            "tier": "unknown",
            "bindings": [{
                "provider": "global_vault2", "upstream_id": "dup-1",
                "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0,
            }],
        },
    ])


def write_scope(tmp, lines):
    path = Path(tmp) / "expected-endpoints.txt"
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return path


class CoverageReportTest(unittest.TestCase):
    def test_every_offer_has_exactly_one_outcome_and_report_is_deterministic(self):
        code, report, markdown = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        self.assertEqual(0, code)
        self.assertTrue(report["complete"])
        self.assertEqual([], report["problems"])
        first = json.dumps(report, sort_keys=True)
        code2, report2, markdown2 = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        self.assertEqual(code, code2)
        self.assertEqual(first, json.dumps(report2, sort_keys=True))
        self.assertEqual(markdown, markdown2)
        keys = [(row["endpoint"], row["upstream_id"]) for row in report["offers"]]
        self.assertEqual(len(keys), len(set(keys)))
        self.assertEqual(len(report["offers"]), sum(report["counts"].values()))
        self.assertIn("Completeness: PASS", markdown)

    def test_markdown_separates_advertised_ids_from_unconfirmed_catalog_rows(self):
        with tempfile.TemporaryDirectory() as tmp:
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            code, _, markdown = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json", expected=scope)
        self.assertEqual(0, code)
        self.assertIn("| endpoint-02 | listed | 2 | 1 |", markdown)
        self.assertIn("| endpoint-03 | unauthorized | 0 | 1 |", markdown)
        self.assertIn("| unknown_listing | 0 | 1 |", markdown)
        self.assertIn("| **Total** | | **14** | **2** |", markdown)

    def test_usage_matches_fixture_expectations(self):
        code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json", names=True)
        self.assertEqual(0, code)
        by = {(row["provider"], row["upstream_id"]): row for row in report["offers"]}
        self.assertEqual("provisional", by[("alpha_gateway", "talios-2")]["outcome"])
        self.assertIsNone(by[("alpha_gateway", "talios-2")]["verified_served"])
        self.assertEqual("verified_fold", by[("alpha_gateway", "payg:talios-2")]["outcome"])
        self.assertEqual("talios-2", by[("alpha_gateway", "payg:talios-2")]["canonical_id"])
        self.assertEqual("provisional", by[("beta_forge", "beta-talios-2")]["outcome"])
        self.assertEqual("talios-2", by[("beta_forge", "beta-talios-2")]["canonical_id"])
        self.assertEqual("unknown", by[("alpha_gateway", "zorblatt-9")]["outcome"])
        self.assertEqual("unknown", by[("alpha_gateway", "hf:zorblatt-9")]["outcome"])
        self.assertEqual(by[("alpha_gateway", "zorblatt-9")]["canonical_id"],
                         by[("alpha_gateway", "hf:zorblatt-9")]["canonical_id"])
        # distinct builds stay separate models
        self.assertNotEqual(by[("alpha_gateway", "vendorx/quix-1017")]["canonical_id"],
                            by[("alpha_gateway", "vendorx/quix-1214")]["canonical_id"])
        # two unpriced aliases in one group: both accounted, both explicit
        self.assertEqual("unpriced", by[("alpha_gateway", "mumble-x")]["outcome"])
        self.assertEqual("unpriced", by[("alpha_gateway", "syn:mumble-x")]["outcome"])
        self.assertEqual("disabled", by[("openrouter", "whatever-1")]["outcome"])
        self.assertEqual("policy_skipped", by[("gamma_curated", "curio-1")]["outcome"])
        # failed listing: unknown, never deletion
        delta = by[("delta_relay", "sunder-1")]
        self.assertEqual("unknown_listing", delta["outcome"])
        self.assertEqual("sunder-1", delta["canonical_id"])
        self.assertFalse(delta["listed"])

    def test_opaque_endpoint_labels_hide_provider_keys(self):
        code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        self.assertEqual(0, code)
        for name in ("alpha_gateway", "beta_forge", "delta_relay", "gamma_curated", "openrouter"):
            self.assertEqual([], [e for e in report["endpoints"] if name in e["endpoint"]])
            self.assertEqual([], [r for r in report["offers"] if name in r["endpoint"]])
        self.assertTrue(all(row["endpoint"].startswith("endpoint-") for row in report["offers"]))
        self.assertTrue(all("provider" not in row for row in report["offers"]))

    def test_reordered_rows_and_repeated_pages_produce_same_report(self):
        base_code, base, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        self.assertEqual(0, base_code)
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        findings["providers"].reverse()
        for provider in findings["providers"]:
            for field in ("known", "unbound", "dropped"):
                rows = provider.get(field)
                if rows:
                    rows.reverse()
            # repeated pages: duplicate every row
            for field in ("known", "unbound", "dropped"):
                rows = provider.get(field)
                if rows:
                    provider[field] = rows + rows
        catalog["models"].reverse()
        for model in catalog["models"]:
            model["bindings"].reverse()
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            code, reordered, _ = run_tool(fpath, cpath)
        self.assertEqual(0, code)
        for report in (base, reordered):
            report.pop("inputs")
        self.assertEqual(json.dumps(base, sort_keys=True), json.dumps(reordered, sort_keys=True))

    def test_confirmed_drop_is_unavailable_but_unconfirmed_is_review(self):
        _, pending, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json", names=True)
        row = next(r for r in pending["offers"] if r.get("provider") == "beta_forge" and r["upstream_id"] == "sunder-1")
        self.assertEqual("needs_review", row["outcome"])
        code, confirmed, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                      FIXTURE / "confirmation.json", names=True)
        self.assertEqual(0, code)
        row = next(r for r in confirmed["offers"] if r.get("provider") == "beta_forge" and r["upstream_id"] == "sunder-1")
        self.assertEqual("unavailable", row["outcome"])
        self.assertEqual("sunder-1", row["canonical_id"])

    def test_conflicting_rows_fail_completeness(self):
        findings = load(FIXTURE / "findings.json")
        alpha = findings["providers"][0]
        alpha["known"].append({"model_id": "talios-2", "upstream_id": "zorblatt-9", "tier": "high"})
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "findings.json"
            path.write_text(json.dumps(findings), encoding="utf-8")
            code, report, markdown = run_tool(path, FIXTURE / "catalog.json", names=True)
        self.assertEqual(2, code)
        self.assertFalse(report["complete"])
        self.assertTrue(any(p["kind"] == "conflicting_rows" for p in report["problems"]))
        row = next(r for r in report["offers"] if r.get("provider") == "alpha_gateway"
                   and r["upstream_id"] == "zorblatt-9")
        self.assertEqual("needs_review", row["outcome"])
        self.assertIn("Completeness: FAIL", markdown)

    def test_endpoint_absent_from_snapshot_fails_completeness(self):
        catalog = load(FIXTURE / "catalog.json")
        catalog["models"][0]["bindings"].append({
            "provider": "epsilon_shard", "upstream_id": "orphan-7",
            "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0,
        })
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "catalog.json"
            path.write_text(json.dumps(catalog), encoding="utf-8")
            code, report, _ = run_tool(FIXTURE / "findings.json", path, names=True)
        self.assertEqual(2, code)
        self.assertFalse(report["complete"])
        kinds = {p["kind"] for p in report["problems"]}
        self.assertIn("endpoint_absent", kinds)
        orphan = next(r for r in report["offers"] if r["upstream_id"] == "orphan-7")
        self.assertEqual("unknown_listing", orphan["outcome"])
        self.assertIn("endpoint-06", {e["endpoint"] for e in report["endpoints"]})

    def test_missing_outcome_is_detected(self):
        rows = [{"endpoint": "endpoint-01", "upstream_id": "a", "outcome": "measured"}]
        expected = [("endpoint-01", "a"), ("endpoint-01", "b")]
        self.assertEqual([("endpoint-01", "b")], coverage.missing_outcomes(rows, expected))

    def test_copied_skills_are_provisional_until_an_offline_report_proves_the_exact_id(self):
        good = [eval_row("p1"), eval_row("p2"), eval_row("p3")]
        invalid = {
            "dry_run": {**eval_report(good), "dry_run": True},
            "no_results": {"schema_version": "nuri-model-evaluation-v1", "dry_run": False,
                           "judge_models": ["j1", "j2", "j3"],
                           "models": {"talios-2": {"succeeded": 3, "overall_win_rate": 0.8}}},
            "duplicate_judges": eval_report(good, judges=("j1", "j1", "j2")),
            "blank_judge": eval_report(good, judges=("j1", " ", "j2")),
            "two_judges": eval_report(good, judges=("j1", "j2")),
            "four_judges": eval_report(good, judges=("j1", "j2", "j3", "j4")),
            "complete_false": {**eval_report(good), "complete": False},
            "incomplete_true": {**eval_report(good), "incomplete": True},
            "failed_status": {**eval_report(good), "status": "failed"},
            "incomplete_status": {**eval_report(good), "status": "incomplete"},
            "wrong_selected": eval_report([eval_row("p%d" % i, selected="payg:talios-2") for i in (1, 2, 3)]),
            "working_alias_only": eval_report([eval_row("p%d" % i, model="payg:talios-2", selected="payg:talios-2")
                                               for i in (1, 2, 3)]),
            "duplicate_prompts": eval_report([eval_row("p1")] * 3),
            "two_scores": eval_report([eval_row("p%d" % i, scores=(0.8, 0.9)) for i in (1, 2, 3)]),
            "bad_score": eval_report([eval_row("p%d" % i, scores=(0.8, 1.2, 0.7)) for i in (1, 2, 3)]),
            "bool_score": eval_report([eval_row("p%d" % i, scores=(True, 0.9, 0.7)) for i in (1, 2, 3)]),
            "nan_quality": eval_report([eval_row("p%d" % i, quality=float("nan")) for i in (1, 2, 3)]),
            "huge_score": eval_report([eval_row("p%d" % i, scores=(10 ** 400, 0.9, 0.7)) for i in (1, 2, 3)]),
            "huge_quality": eval_report([eval_row("p%d" % i, quality=10 ** 400) for i in (1, 2, 3)]),
            "errored_prompt": eval_report([eval_row("p1"), eval_row("p2"), eval_row("p3", error="timeout")]),
            "two_prompts": eval_report([eval_row("p1"), eval_row("p2")]),
        }
        with tempfile.TemporaryDirectory() as tmp:
            for name, document in invalid.items():
                path = Path(tmp) / (name + ".json")
                path.write_text(json.dumps(document), encoding="utf-8")
                with self.subTest(case=name):
                    code, result, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                               names=True, reports=[path])
                    self.assertEqual(0, code)
                    by = {(r["provider"], r["upstream_id"]): r for r in result["offers"]}
                    self.assertEqual("provisional", by[("alpha_gateway", "talios-2")]["outcome"])
                    self.assertIn("talios-2", {e["model_id"] for e in result["evaluation_plan"]})
            good_path = Path(tmp) / "good.json"
            good_path.write_text(json.dumps({**eval_report(good), "complete": True, "status": "complete"}),
                                 encoding="utf-8")
            code, result, markdown = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                              names=True, reports=[good_path])
        self.assertEqual(0, code)
        by = {(r["provider"], r["upstream_id"]): r for r in result["offers"]}
        self.assertEqual("measured", by[("alpha_gateway", "talios-2")]["outcome"])
        self.assertEqual("measured", by[("beta_forge", "beta-talios-2")]["outcome"])
        self.assertNotIn("talios-2", {e["model_id"] for e in result["evaluation_plan"]})
        self.assertIn("Incremental evaluation plan", markdown)

    def test_malformed_result_rows_reject_the_whole_report(self):
        good = [eval_row("p1"), eval_row("p2"), eval_row("p3")]
        malformed = {
            "null_row": good + [None],
            "non_dict_row": good + ["not-a-row"],
            "absent_model": good + [{"id": "p4", "selected_model": "talios-2",
                                      "judge_scores": [0.8, 0.9, 0.7], "quality": 0.8, "error": None}],
            "non_string_model": good + [{"id": "p4", "model": 7, "selected_model": "talios-2",
                                         "judge_scores": [0.8, 0.9, 0.7], "quality": 0.8, "error": None}],
            "empty_model": good + [{"id": "p4", "model": "", "selected_model": "",
                                    "judge_scores": [0.8, 0.9, 0.7], "quality": 0.8, "error": None}],
            "whitespace_model": good + [{"id": "p4", "model": "   ", "selected_model": "   ",
                                         "judge_scores": [0.8, 0.9, 0.7], "quality": 0.8, "error": None}],
        }
        with tempfile.TemporaryDirectory() as tmp:
            for name, rows in malformed.items():
                path = Path(tmp) / (name + ".json")
                path.write_text(json.dumps(eval_report(rows)), encoding="utf-8")
                with self.subTest(case=name):
                    code, result, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                               names=True, reports=[path])
                    self.assertEqual(0, code)
                    by = {(r["provider"], r["upstream_id"]): r for r in result["offers"]}
                    self.assertEqual("provisional", by[("alpha_gateway", "talios-2")]["outcome"])
                    entry = next(e for e in result["evaluation_plan"] if e["model_id"] == "talios-2")
                    self.assertNotIn("review", entry)

    def test_domain_means_require_one_complete_panel_and_distinct_prompts(self):
        coding = [dict(eval_row(p), domain="coding") for p in ("a", "b", "c")]
        tools = [dict(r, domain="tools", id="tool-" + r["id"]) for r in coding]
        tools[0]["error"] = "timeout"
        good = eval_report(coding + tools)
        self.assertEqual({"talios-2": {"coding": {"graded": 3, "mean": 0.8}}},
                         coverage.domain_evidence([good]))
        for bad in (eval_report(coding[:2]), eval_report(coding + coding[:1]),
                    eval_report(coding, dry_run=True), eval_report(coding, judges=("talios-2", "b", "c")),
                    eval_report(coding + [dict(coding[0], id="d", selected_model="other")]),
                    eval_report(coding + [dict(coding[0], id="d", status=429)]),
                    eval_report(coding + [dict(coding[0], id="d", quality=1)]),
                    eval_report(coding + [dict(coding[0], id="d", finish_reason="length")])):
            self.assertEqual({}, coverage.domain_evidence([bad]))
        self.assertEqual({}, coverage.domain_evidence([good, good]))
        self.assertEqual({}, coverage.domain_evidence([eval_report(coding[:2]), eval_report(coding[2:])]))

    def test_coverage_exposes_complete_domains_for_review_without_automatic_promotion(self):
        rows = [dict(eval_row(p), domain="coding") for p in ("a", "b", "c")]
        rows.append(dict(eval_row("d", error="timeout"), domain="tools"))
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "evaluation.json"
            path.write_text(json.dumps(eval_report(rows)), encoding="utf-8")
            code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                       names=True, reports=[path])
        self.assertEqual(0, code)
        offer = next(o for o in report["offers"] if o["upstream_id"] == "talios-2"
                     and o["provider"] == "alpha_gateway")
        self.assertEqual({"coding": {"graded": 3, "mean": 0.8}}, offer["domain_evidence"])
        self.assertIsNone(offer["verified_served"])
        self.assertIn("talios-2", {e["model_id"] for e in report["evaluation_plan"]})

    def test_attributable_failures_keep_a_per_model_review(self):
        rows = [eval_row("p1"), eval_row("p2"), eval_row("p3"), eval_row("p4", error="timeout")]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "partial.json"
            path.write_text(json.dumps(eval_report(rows)), encoding="utf-8")
            code, result, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                       names=True, reports=[path])
        self.assertEqual(0, code)
        by = {(r["provider"], r["upstream_id"]): r for r in result["offers"]}
        self.assertEqual("measured", by[("alpha_gateway", "talios-2")]["outcome"])
        entry = next(e for e in result["evaluation_plan"] if e["model_id"] == "talios-2")
        self.assertEqual("measured", entry["evidence"])
        self.assertIn("1 failed or ungraded", entry["review"])

    def test_evidence_is_not_pooled_across_unlike_reports(self):
        with tempfile.TemporaryDirectory() as tmp:
            paths = []
            for name, prompts in (("a", ("p1", "p2")), ("b", ("p3", "p4"))):
                path = Path(tmp) / (name + ".json")
                path.write_text(json.dumps(eval_report([eval_row(p) for p in prompts])), encoding="utf-8")
                paths.append(path)
            code, pooled, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                       names=True, reports=paths)
            self.assertEqual(0, code)
            by = {(r["provider"], r["upstream_id"]): r for r in pooled["offers"]}
            self.assertEqual("provisional", by[("alpha_gateway", "talios-2")]["outcome"])
            self.assertIn("talios-2", {e["model_id"] for e in pooled["evaluation_plan"]})
            single = Path(tmp) / "single.json"
            single.write_text(json.dumps(eval_report([eval_row("p%d" % i) for i in (1, 2, 3)])), encoding="utf-8")
            code, proved, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                       names=True, reports=[single])
        self.assertEqual(0, code)
        by = {(r["provider"], r["upstream_id"]): r for r in proved["offers"]}
        self.assertEqual("measured", by[("alpha_gateway", "talios-2")]["outcome"])

    def test_incomplete_termination_is_not_verified_evaluation_evidence(self):
        # #421: the evaluator records finish_reason even when the provider
        # omits it. An explicit null or a truncated answer is incomplete
        # evidence: it never proves a model, however the judges scored it,
        # and it stays visible as a row left for review.
        rows = [eval_row("p1"), eval_row("p2"), eval_row("p3")]
        for reason in (None, "length", "content_filter"):
            rows[2]["finish_reason"] = reason
            with self.subTest(finish_reason=reason):
                proved, review = coverage.evaluation_evidence([eval_report(rows)])
                self.assertEqual(set(), proved)
                self.assertEqual(1, review["talios-2"])
        rows[2]["finish_reason"] = "stop"
        proved, review = coverage.evaluation_evidence([eval_report(rows)])
        self.assertEqual({"talios-2"}, proved)
        self.assertEqual(0, review["talios-2"])

    def test_legacy_rows_without_completion_metadata_prove_nothing(self):
        # #421 review: a row that omits answer_complete and finish_reason
        # makes no claim about termination, so it is never valid graded
        # evidence and never proves a model as measured.
        legacy = [dict(eval_row(p)) for p in ("p1", "p2", "p3")]
        for row in legacy:
            row.pop("finish_reason", None)
            row.pop("answer_complete", None)
        self.assertFalse(coverage.valid_graded_row(legacy[0], "talios-2"))
        proved, review = coverage.evaluation_evidence([eval_report(legacy)])
        self.assertEqual(set(), proved)
        self.assertEqual(3, review["talios-2"])

        # An explicit null on either field is the same: no claim at all.
        for override in ({"answer_complete": None}, {"finish_reason": None}, {"answer_complete": False}):
            with self.subTest(override=override):
                rows = [dict(eval_row(p)) for p in ("p1", "p2", "p3")]
                rows[0].update(override)
                self.assertFalse(coverage.valid_graded_row(rows[0], "talios-2"))

    def test_failed_or_malformed_judge_verdicts_are_not_graded_evidence(self):
        # #421 final review: a row whose recorded judge verdicts failed (or
        # whose verdict record is malformed) is incomplete evidence. It is
        # never a valid graded row and never proves a model as measured,
        # however healthy the remaining quorum scored it.
        failed = {"model": "j1", "score": None, "failure": "length"}
        healthy = {"model": "j2", "score": 0.8, "failure": None}
        for verdicts in (
            [healthy, failed, healthy],
            {"failure": None},
            "length",
            3,
        ):
            with self.subTest(judge_results=verdicts):
                rows = [eval_row("p1"), eval_row("p2"), eval_row("p3")]
                rows[0]["judge_results"] = verdicts
                self.assertFalse(coverage.valid_graded_row(rows[0], "talios-2"))
                proved, review = coverage.evaluation_evidence([eval_report(rows)])
                self.assertEqual(set(), proved)
                self.assertEqual(1, review["talios-2"])
        # A healthy verdict record still proves the model.
        rows = [eval_row("p1"), eval_row("p2"), eval_row("p3")]
        rows[0]["judge_results"] = [healthy, healthy, healthy]
        self.assertTrue(coverage.valid_graded_row(rows[0], "talios-2"))
        proved, _ = coverage.evaluation_evidence([eval_report(rows)])
        self.assertEqual({"talios-2"}, proved)

    def test_partial_report_keeps_measured_model_visible_for_review(self):
        rows = [eval_row("p1"), eval_row("p2"), eval_row("p3"), eval_row("p4", error="timeout"),
                eval_row("p5", scores=())]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "partial.json"
            path.write_text(json.dumps(eval_report(rows)), encoding="utf-8")
            code, result, markdown = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                              names=True, reports=[path])
        self.assertEqual(0, code)
        by = {(r["provider"], r["upstream_id"]): r for r in result["offers"]}
        self.assertEqual("measured", by[("alpha_gateway", "talios-2")]["outcome"])
        entry = next(e for e in result["evaluation_plan"] if e["model_id"] == "talios-2")
        self.assertEqual("measured", entry["evidence"])
        self.assertIn("2 failed or ungraded", entry["review"])
        self.assertIn("2 failed or ungraded", markdown)
        self.assertNotIn("Every eligible active listed bound canonical model has verified", markdown)

    def test_markdown_avoids_full_verified_claim_without_eligible_rows_or_on_incomplete_report(self):
        base = {"complete": True, "offers": [], "endpoints": [], "counts": {}, "problems": [],
                "evaluation_plan": []}
        empty = coverage.render_markdown(base)
        self.assertIn("No eligible active listed bound canonical models", empty)
        self.assertNotIn("Every eligible", empty)
        incomplete = coverage.render_markdown({**base, "complete": False})
        self.assertIn("completeness problems", incomplete)
        self.assertNotIn("Every eligible", incomplete)
        one = dict(base, offers=[{"endpoint": "endpoint-01", "upstream_id": "m", "outcome": "measured",
                                  "listed": True, "binding": "m", "reason": ""}],
                   endpoints=[{"endpoint": "endpoint-01", "listing": "listed", "offers": 1}],
                   counts={"measured": 1})
        verified = coverage.render_markdown(one)
        self.assertIn("Every eligible active listed bound canonical model has verified evaluation evidence.", verified)

    def test_evaluation_plan_deduplicates_aliases_keeps_builds_and_flags_refusal_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = shutil.copytree(ROOT, Path(tmp) / "root")
            pool = root / actor.POOL_PATH
            pool.write_text(pool.read_text().replace(
                "  talios-2:\n    enabled: true\n", "  talios-2:\n    enabled: true\n    refusal_only: true\n"),
                encoding="utf-8")
            catalog = load(FIXTURE / "catalog.json")
            catalog["models"].append({
                "id": "static-9", "tier": "balanced",
                "bindings": [{"provider": "alpha_gateway", "upstream_id": "static-9",
                              "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0}],
            })
            findings = load(FIXTURE / "findings.json")
            findings["providers"][0]["known"].append(
                {"model_id": "static-9", "upstream_id": "static-9", "tier": "balanced"})
            cpath = Path(tmp) / "catalog.json"
            fpath = Path(tmp) / "findings.json"
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            code, report, markdown = run_tool(fpath, cpath, root=root, names=True)
        self.assertEqual(0, code)
        plan_ids = [entry["model_id"] for entry in report["evaluation_plan"]]
        self.assertEqual(len(plan_ids), len(set(plan_ids)))
        self.assertEqual(1, plan_ids.count("talios-2"))
        by_model = {entry["model_id"]: entry for entry in report["evaluation_plan"]}
        self.assertEqual(["beta-talios-2", "payg:talios-2", "talios-2"], by_model["talios-2"]["upstream_ids"])
        self.assertEqual("provisional", by_model["talios-2"]["evidence"])
        self.assertTrue(by_model["talios-2"]["refusal_only"])
        self.assertIn("vendorx/quix-1017", by_model)
        self.assertIn("vendorx/quix-1214", by_model)
        self.assertEqual("unknown", by_model["static-9"]["evidence"])
        self.assertFalse(by_model["talios-2"]["binding_planned"])
        self.assertTrue(by_model["alpha_gateway/zorblatt-9"]["binding_planned"])
        self.assertFalse(by_model["static-9"]["binding_planned"])
        self.assertIn("| `static-9` | unknown | bound |", markdown)
        self.assertIn("| `talios-2` | provisional | bound | yes |", markdown)
        self.assertIn("| `alpha_gateway/zorblatt-9` | unknown | planned (unbound) |", markdown)

    def test_report_is_read_only(self):
        before = {p: p.read_bytes() for p in ROOT.rglob("*") if p.is_file()}
        code, _, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        self.assertEqual(0, code)
        after = {p: p.read_bytes() for p in ROOT.rglob("*") if p.is_file()}
        self.assertEqual(before, after)

    def test_planned_binding_is_not_proof_of_service(self):
        _, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json")
        planned = next(r for r in report["offers"] if r["upstream_id"] == "beta-talios-2")
        self.assertIsNone(planned["verified_served"])
        self.assertIsNone(planned["eligible"])
        self.assertTrue(planned["planned"])
        self.assertNotIn("alpha_gateway", json.dumps(report))

    def test_disabled_and_empty_skills(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = shutil.copytree(ROOT, Path(tmp) / "root")
            path = root / actor.POOL_PATH
            empty = path.read_text().replace("      coding: 0.8\n      reasoning: 0.7\n", "")
            for enabled, expected in (("false", "disabled"), ("true", "unknown")):
                path.write_text(empty.replace("enabled: true", "enabled: " + enabled))
                _, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json", root=root)
                row = next(r for r in report["offers"] if r["upstream_id"] == "talios-2")
                self.assertEqual(expected, row["outcome"])
                self.assertIs(row["eligible"], False if enabled == "false" else None)

    def test_contradictory_listing_and_missing_binding_fail(self):
        for case in ("partial", "conflict", "dropped_and_unbound"):
            with self.subTest(case=case):
                data = load(FIXTURE / "findings.json")
                provider = data["providers"][0]
                if case == "partial":
                    provider["known"] = []
                elif case == "conflict":
                    data["providers"].append({"provider": provider["provider"], "status": "failed"})
                else:
                    provider["dropped"] = [{"model_id": "other", "upstream_id": "zorblatt-9"}]
                catalog = load(FIXTURE / "catalog.json")
                report = coverage.coverage(data, None, catalog, ROOT, {})
                self.assertFalse(report["complete"])
                data["providers"].reverse()
                self.assertEqual(report, coverage.coverage(data, None, catalog, ROOT, {}))

    def test_contradictory_confirmation_cannot_retire(self):
        data = load(FIXTURE / "findings.json")
        confirmation = load(FIXTURE / "confirmation.json")
        confirmation["providers"][1]["known"] = confirmation["providers"][1]["dropped"]
        report = coverage.coverage(data, confirmation, load(FIXTURE / "catalog.json"), ROOT, {})
        self.assertFalse(report["complete"])
        self.assertEqual(0, report["counts"]["unavailable"])

    def test_modality_offers_are_accounted_separately(self):
        data = load(FIXTURE / "findings.json")
        ids = ["vendor/new-text", "vendor/new-vision"]
        data["providers"][0]["unbound"].extend(
            {"id": name, "priced": True, "input_usd_per_1m": 1, "output_usd_per_1m": 2} for name in ids
        )
        report = coverage.coverage(data, None, load(FIXTURE / "catalog.json"), ROOT, {})
        variants = [row for row in report["offers"] if row["upstream_id"] in ids]
        self.assertEqual(2, len(variants))
        self.assertEqual(2, len({r["canonical_id"] for r in variants}))

    def test_one_snapshot_cannot_confirm_itself(self):
        code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                   FIXTURE / "findings.json")
        self.assertEqual(2, code)
        self.assertEqual(0, report["counts"]["unavailable"])

    def test_hardlinked_reports_are_rejected_before_any_write(self):
        for source, target in (("input", "json"), ("input", "markdown"), ("json", "markdown")):
            with self.subTest(source=source, target=target), tempfile.TemporaryDirectory() as tmp:
                paths = {key: Path(tmp) / key for key in ("input", "json", "markdown")}
                shutil.copyfile(FIXTURE / "findings.json", paths["input"])
                if source == "json":
                    paths[source].write_text("existing report", encoding="utf-8")
                paths[target].hardlink_to(paths[source])
                before = {p: p.read_bytes() for p in paths.values() if p.exists()}
                args = ["--findings", str(paths["input"]), "--root", str(ROOT),
                        "--json-out", str(paths["json"]), "--markdown-out", str(paths["markdown"])]
                with self.assertRaises(ValueError):
                    coverage.run(coverage.build_parser().parse_args(args))
                self.assertEqual(before, {p: p.read_bytes() for p in paths.values() if p.exists()})

    def test_output_must_not_overwrite_an_input(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "snapshot.json"
            shutil.copyfile(FIXTURE / "findings.json", path)
            before = path.read_bytes()
            with self.assertRaises(ValueError):
                coverage.run(coverage.build_parser().parse_args([
                    "--findings", str(path), "--root", str(ROOT), "--json-out", str(path),
                ]))
            self.assertEqual(before, path.read_bytes())

    def test_duplicate_outcome_is_detected(self):
        row = {"endpoint": "endpoint-01", "upstream_id": "a", "outcome": "measured"}
        expected = [("endpoint-01", "a")]
        self.assertEqual(expected, coverage.missing_outcomes([row, row], expected))

    def test_explicit_scope_separates_global_only_diagnostics(self):
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        add_global_only(catalog)
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            strict_code, strict, _ = run_tool(fpath, cpath, names=True)
            code, scoped, markdown = run_tool(fpath, cpath, names=True, expected=scope)
        self.assertEqual(2, strict_code)
        self.assertFalse(strict["complete"])
        self.assertNotIn("global_only", strict)
        self.assertNotIn("scope", strict)
        strict_kinds = {p["kind"] for p in strict["problems"]}
        self.assertIn("endpoint_absent", strict_kinds)
        self.assertIn("conflicting_rows", strict_kinds)

        self.assertEqual(0, code)
        self.assertTrue(scoped["complete"])
        self.assertEqual([], scoped["problems"])
        self.assertEqual("expected_endpoints", scoped["scope"]["mode"])
        self.assertEqual(sorted(SCOPE_ENDPOINTS), sorted(scoped["scope"]["expected_providers"]))
        self.assertEqual([], scoped["scope"]["unexpected_providers"])
        self.assertEqual(["global_vault", "global_vault2"], sorted(scoped["scope"]["global_only_providers"]))
        global_only = scoped["global_only"]
        self.assertEqual({"global_vault", "global_vault2"},
                         {e["provider"] for e in global_only["endpoints"]})
        self.assertIn("conflicting_rows", {p["kind"] for p in global_only["problems"]})
        self.assertEqual(1, scoped["global_only"]["counts"]["needs_review"])
        by_key = {(r["provider"], r["upstream_id"]): r for r in scoped["offers"]}
        self.assertEqual({"alpha_gateway", "beta_forge", "delta_relay", "gamma_curated", "openrouter"},
                         {r["provider"] for r in scoped["offers"]})
        global_by_key = {(r["provider"], r["upstream_id"]): r for r in global_only["offers"]}
        self.assertEqual("unknown_listing", global_by_key[("global_vault", "orbit-7")]["outcome"])
        self.assertEqual("orbit-7", global_by_key[("global_vault", "orbit-7")]["canonical_id"])
        dup = global_by_key[("global_vault2", "dup-1")]
        self.assertEqual("needs_review", dup["outcome"])
        self.assertIn("different catalog models", dup["reason"])
        self.assertTrue(all(r["verified_served"] is None for r in scoped["offers"]))
        self.assertTrue(all(r["verified_served"] is None for r in global_only["offers"]))
        strict_scope_rows = {(r["provider"], r["upstream_id"]): r for r in strict["offers"]
                             if r["provider"] in SCOPE_ENDPOINTS}
        for key, strict_row in strict_scope_rows.items():
            self.assertEqual(strict_row["outcome"], by_key[key]["outcome"])
            self.assertEqual(strict_row["canonical_id"], by_key[key]["canonical_id"])
            self.assertEqual(strict_row["listed"], by_key[key]["listed"])
            self.assertIsNone(by_key[key]["verified_served"])
        self.assertIn("Completeness: PASS", markdown)
        self.assertIn("Global-only", markdown)

    def test_scoped_default_labels_stay_opaque(self):
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        add_global_only(catalog)
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            code, report, markdown = run_tool(fpath, cpath, expected=scope)
        self.assertEqual(0, code)
        rendered = json.dumps(report) + markdown
        for name in list(SCOPE_ENDPOINTS) + ["global_vault", "global_vault2"]:
            self.assertNotIn(name, rendered)
        self.assertTrue(all(label.startswith("endpoint-") for label in report["scope"]["expected_endpoints"]))
        self.assertTrue(all(label.startswith("endpoint-") for label in report["scope"]["global_only_endpoints"]))
        self.assertTrue(all(e["endpoint"].startswith("endpoint-")
                            for e in report["global_only"]["endpoints"]))

    def test_global_identity_evidence_reaches_lifecycle_matching(self):
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        add_global_only(catalog)
        findings["providers"][0]["unbound"].append({
            "id": "orbit-7", "priced": True, "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0,
        })
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            code, report, _ = run_tool(fpath, cpath, names=True, expected=scope)
        self.assertEqual(0, code)
        row = next(r for r in report["offers"]
                   if r.get("provider") == "alpha_gateway" and r["upstream_id"] == "orbit-7")
        self.assertEqual("orbit-7", row["canonical_id"])
        self.assertEqual("unknown", row["outcome"])
        self.assertIsNone(row["verified_served"])
        global_row = next(r for r in report["global_only"]["offers"]
                          if r.get("provider") == "global_vault" and r["upstream_id"] == "orbit-7")
        self.assertEqual("unknown_listing", global_row["outcome"])

    def test_scope_active_conflict_fails_but_outside_conflict_is_isolated(self):
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        add_global_only(catalog)
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            cpath.write_text(json.dumps(catalog), encoding="utf-8")
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            outside_code, outside, _ = run_tool(fpath, cpath, names=True, expected=scope)
            self.assertEqual(0, outside_code)
            self.assertTrue(outside["complete"])
            self.assertTrue(any(p["kind"] == "conflicting_rows"
                                for p in outside["global_only"]["problems"]))

            findings["providers"][0]["known"].append({
                "model_id": "talios-2", "upstream_id": "zorblatt-9", "tier": "high",
            })
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            active_code, active, _ = run_tool(fpath, cpath, names=True, expected=scope)
        self.assertEqual(2, active_code)
        self.assertFalse(active["complete"])
        problems = [p for p in active["problems"] if p["kind"] == "conflicting_rows"]
        self.assertEqual(1, len(problems))
        row = next(r for r in active["offers"]
                   if r.get("provider") == "alpha_gateway" and r["upstream_id"] == "zorblatt-9")
        self.assertEqual("needs_review", row["outcome"])
        self.assertEqual(row["endpoint"], problems[0]["endpoint"])
        self.assertTrue(any(p["kind"] == "conflicting_rows"
                            for p in active["global_only"]["problems"]))

    def test_missing_expected_endpoint_fails_and_unexpected_is_flagged(self):
        findings = load(FIXTURE / "findings.json")
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            scope = write_scope(tmp, SCOPE_ENDPOINTS + ["missing_shard"])
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            code, report, _ = run_tool(fpath, FIXTURE / "catalog.json", names=True, expected=scope)
        self.assertEqual(2, code)
        self.assertFalse(report["complete"])
        self.assertIn("endpoint_absent", {p["kind"] for p in report["problems"]})

        findings["providers"].append({
            "provider": "rogue_relay", "status": "listed",
            "unbound": [{"id": "rogue-1", "priced": True,
                         "input_usd_per_1m": 1.0, "output_usd_per_1m": 2.0}],
        })
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            code, report, markdown = run_tool(fpath, FIXTURE / "catalog.json", names=True, expected=scope)
        self.assertEqual(0, code)
        self.assertTrue(report["complete"])
        self.assertEqual(["rogue_relay"], report["scope"]["unexpected_providers"])
        endpoint = next(e for e in report["endpoints"] if e.get("provider") == "rogue_relay")
        self.assertFalse(endpoint["expected"])
        rogue = next(r for r in report["offers"] if r.get("provider") == "rogue_relay")
        self.assertEqual("policy_skipped", rogue["outcome"])
        self.assertIn("Unexpected endpoint", markdown)

    def test_scope_rejects_empty_or_malformed_lists(self):
        cases = {
            "empty": "",
            "comments": "\n# no endpoints\n",
            "json_empty": "[]",
            "duplicate": "alpha_gateway\nalpha_gateway\n",
            "space": "alpha_gateway\nbad name\n",
            "comma": "alpha_gateway,beta_forge\n",
            "json_object": '{"a": 1}',
            "json_number": "[1]",
        }
        with tempfile.TemporaryDirectory() as tmp:
            scope = Path(tmp) / "scope.txt"
            out = Path(tmp) / "report.json"
            for name, content in cases.items():
                with self.subTest(case=name):
                    scope.write_text(content, encoding="utf-8")
                    proc = subprocess.run([
                        sys.executable, str(HERE / "nuri_model_coverage.py"),
                        "--root", str(ROOT), "--findings", str(FIXTURE / "findings.json"),
                        "--catalog", str(FIXTURE / "catalog.json"),
                        "--expected-endpoints", str(scope), "--json-out", str(out),
                    ], capture_output=True, text=True)
                    self.assertEqual(1, proc.returncode, proc.stderr)
                    self.assertFalse(out.exists())

    def test_scoped_failed_and_partial_listings_are_visible_not_healthy_or_deleted(self):
        with tempfile.TemporaryDirectory() as tmp:
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json",
                                       FIXTURE / "confirmation.json", names=True, expected=scope)
        self.assertEqual(0, code)
        delta = next(e for e in report["endpoints"] if e.get("provider") == "delta_relay")
        self.assertEqual("unauthorized", delta["listing"])
        self.assertEqual("auth", delta["error_class"])
        delta_offer = next(r for r in report["offers"]
                           if r.get("provider") == "delta_relay" and r["upstream_id"] == "sunder-1")
        self.assertEqual("unknown_listing", delta_offer["outcome"])
        self.assertFalse(delta_offer["listed"])
        self.assertNotEqual("unavailable", delta_offer["outcome"])
        self.assertIsNone(delta_offer["eligible"])
        self.assertIsNone(delta_offer["verified_served"])

        findings = load(FIXTURE / "findings.json")
        findings["providers"][0]["known"] = []
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            code, report, _ = run_tool(fpath, FIXTURE / "catalog.json", names=True, expected=scope)
        self.assertEqual(2, code)
        self.assertFalse(report["complete"])
        partial = next(r for r in report["offers"]
                       if r.get("provider") == "alpha_gateway" and r["upstream_id"] == "talios-2")
        self.assertEqual("needs_review", partial["outcome"])
        self.assertFalse(partial["listed"])
        self.assertIsNone(partial["verified_served"])

    def test_scoped_reordered_rows_and_expected_lines_are_deterministic(self):
        findings = load(FIXTURE / "findings.json")
        catalog = load(FIXTURE / "catalog.json")
        add_global_only(catalog)
        base_findings = json.loads(json.dumps(findings))
        base_catalog = json.loads(json.dumps(catalog))
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            cpath = Path(tmp) / "catalog.json"
            scope = write_scope(tmp, SCOPE_ENDPOINTS)
            fpath.write_text(json.dumps(base_findings), encoding="utf-8")
            cpath.write_text(json.dumps(base_catalog), encoding="utf-8")
            base_code, base, _ = run_tool(fpath, cpath, names=True, expected=scope)

            reordered_findings = json.loads(json.dumps(base_findings))
            reordered_findings["providers"].reverse()
            for provider in reordered_findings["providers"]:
                for field in ("known", "unbound", "dropped"):
                    rows = provider.get(field)
                    if rows:
                        provider[field] = list(reversed(rows)) + list(rows)
            reordered_catalog = json.loads(json.dumps(base_catalog))
            reordered_catalog["models"].reverse()
            for model in reordered_catalog["models"]:
                model["bindings"].reverse()
            fpath.write_text(json.dumps(reordered_findings), encoding="utf-8")
            cpath.write_text(json.dumps(reordered_catalog), encoding="utf-8")
            scope = write_scope(tmp, list(reversed(SCOPE_ENDPOINTS)))
            code, reordered, _ = run_tool(fpath, cpath, names=True, expected=scope)
        self.assertEqual(0, base_code)
        self.assertEqual(0, code)
        for report in (base, reordered):
            report.pop("inputs")
        self.assertEqual(json.dumps(base, sort_keys=True), json.dumps(reordered, sort_keys=True))

    def test_scope_provider_free_json_list_and_rejects_duplicates(self):
        findings = load(FIXTURE / "findings.json")
        with tempfile.TemporaryDirectory() as tmp:
            fpath = Path(tmp) / "findings.json"
            fpath.write_text(json.dumps(findings), encoding="utf-8")
            scope = Path(tmp) / "scope.json"
            scope.write_text(json.dumps(SCOPE_ENDPOINTS), encoding="utf-8")
            code, report, _ = run_tool(fpath, FIXTURE / "catalog.json", names=True, expected=scope)
        self.assertEqual(0, code)
        self.assertTrue(report["complete"])


if __name__ == "__main__":
    unittest.main()
