#!/usr/bin/env python3
"""Offline regression tests for the read-only discovery coverage report (#375)."""

from __future__ import annotations

import copy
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
        self.assertTrue(by[("alpha_gateway", "talios-2")]["verified_served"])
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

    def test_actor_gap_before_fix_unaccounted_offers(self):
        """Before evidence: the lifecycle plan summary does not account per offer."""
        findings = actor.load_findings(FIXTURE / "findings.json")
        catalog = actor.load_catalog(FIXTURE / "catalog.json")
        state = actor.parse_generated((ROOT / actor.GENERATED_PATH).read_text(encoding="utf-8"))
        pool_text = (ROOT / actor.POOL_PATH).read_text(encoding="utf-8")
        constants = actor.provider_constants(ROOT)
        saved = (actor.SKIP_PROVIDERS, actor.CURATED_PROVIDERS)
        policy = actor.load_policy(ROOT)
        actor.SKIP_PROVIDERS = tuple(policy["skip_providers"])
        actor.CURATED_PROVIDERS = tuple(policy["curated_providers"])
        try:
            plan = actor.plan(findings, None, copy.deepcopy(state), actor.Pool(pool_text), constants, (), catalog)
        finally:
            actor.SKIP_PROVIDERS, actor.CURATED_PROVIDERS = saved
        unpriced = [s for s in plan["skipped"] if s.get("reason", "").startswith("no published price")]
        self.assertEqual(1, len(unpriced))
        self.assertEqual("mumble-x", unpriced[0]["model"])
        # syn:mumble-x is absent from the plan's skipped rows: the per-offer gap this report closes.
        self.assertNotIn("syn:mumble-x", json.dumps(plan))


if __name__ == "__main__":
    unittest.main()
