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


def run_tool(findings, catalog=None, confirmation=None, root=ROOT, names=False):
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
        proc = subprocess.run(args, capture_output=True, text=True)
        return proc.returncode, load(out), proc.stdout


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

    def test_usage_matches_fixture_expectations(self):
        code, report, _ = run_tool(FIXTURE / "findings.json", FIXTURE / "catalog.json", names=True)
        self.assertEqual(0, code)
        by = {(row["provider"], row["upstream_id"]): row for row in report["offers"]}
        self.assertEqual("measured", by[("alpha_gateway", "talios-2")]["outcome"])
        self.assertIsNone(by[("alpha_gateway", "talios-2")]["verified_served"])
        self.assertEqual("verified_fold", by[("alpha_gateway", "payg:talios-2")]["outcome"])
        self.assertEqual("talios-2", by[("alpha_gateway", "payg:talios-2")]["canonical_id"])
        self.assertEqual("measured", by[("beta_forge", "beta-talios-2")]["outcome"])
        self.assertEqual("talios-2", by[("beta_forge", "beta-talios-2")]["canonical_id"])
        self.assertEqual("awaiting_measurement", by[("alpha_gateway", "zorblatt-9")]["outcome"])
        self.assertEqual("awaiting_measurement", by[("alpha_gateway", "hf:zorblatt-9")]["outcome"])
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
            for enabled, expected in (("false", "disabled"), ("true", "awaiting_measurement")):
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


if __name__ == "__main__":
    unittest.main()
