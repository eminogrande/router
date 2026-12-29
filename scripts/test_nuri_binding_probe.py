#!/usr/bin/env python3
"""Offline tests for the per-binding probe plan and evidence verifier (#382).

The coverage fixture is the real output of scripts/nuri_model_coverage.py
--endpoint-names (#403 at 647c0b57a) over its own synthetic findings; nothing
here calls a provider.
"""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_binding_probe as probe  # noqa: E402

HERE = Path(__file__).resolve().parent
FIXTURE = HERE / "fixtures" / "nuri_binding_probe" / "coverage.json"
AS_OF = "2026-06-02T12:00:00Z"
SNAPSHOT = "203bd80f1ad86a9f77ca729137fa87c35d2a2375306db44bcb513f0e7a4f91aa"  # fixture inputs.findings_sha256
FRESH = "2026-06-02T11:00:00Z"
OLD = "2026-05-01T11:00:00Z"


def coverage():
    return json.loads(FIXTURE.read_text(encoding="utf-8"))


def sample(binding, **fields):
    return {"binding": binding, "snapshot_sha256": SNAPSHOT, "generated_at": FRESH, "http": 200,
            "latency_ms": 321, "served": None, **fields}


def served(binding, **fields):
    provider, model = binding.split("/", 1)
    return sample(binding, served={"provider": provider, "model": model}, **fields)


def verify(samples, **kwargs):
    doc = coverage()
    kwargs.setdefault("as_of", probe.parse_time(AS_OF))
    kwargs.setdefault("max_age", 24.0)
    kwargs.setdefault("generated_at", AS_OF)
    return probe.verify(probe.load_coverage(FIXTURE), samples, **kwargs)


def row(report, binding):
    return next(r for r in report["bindings"] if r["binding"] == binding)


def checklist_state(doc):
    """The #414 check_probe predicate: dry plans and unattributed rows can never pass."""
    rows = doc["bindings"]
    if any(r["result"] not in ("served", "unavailable") for r in rows):
        return "review"
    if any(r["verified_served"] is None and r["result"] == "served" for r in rows):
        return "review"
    return "pass"


class PlanTests(unittest.TestCase):
    def test_real_coverage_plans_one_row_per_wire_identity_across_endpoints(self):
        report = probe.plan(probe.load_coverage(FIXTURE), AS_OF)
        self.assertEqual(report["schema_version"], "nuri-binding-evidence-v1")
        self.assertEqual([b["endpoint"] for b in report["bindings"]].count("endpoint-01"), 6)
        self.assertEqual({b["requested"]["provider"] for b in report["bindings"]},
                         {"alpha_gateway", "beta_forge", "delta_relay"})
        talios = row(report, "alpha_gateway/talios-2")
        self.assertEqual(talios["offers"], ["payg:talios-2", "talios-2"])  # fold shares one binding
        self.assertEqual(talios["requested"], {"provider": "alpha_gateway", "model": "talios-2", "canonical_id": "talios-2"})
        self.assertEqual(len({b["binding"] for b in report["bindings"]}), len(report["bindings"]))
        self.assertEqual(report["counts"], {"planned": 9})

    def test_dry_run_never_reports_served_or_success(self):
        report = probe.plan(probe.load_coverage(FIXTURE), AS_OF)
        self.assertTrue(report["dry_run"])
        self.assertIsNone(report["verified_served"])
        for r in report["bindings"]:
            self.assertEqual(r["result"], "planned")
            self.assertIsNone(r["verified_served"])
            self.assertIsNone(r["observed"])
        self.assertEqual(checklist_state(report), "review")
        self.assertNotIn("served", json.dumps(report["counts"]))

    def test_coverage_without_provider_names_fails_closed(self):
        doc = coverage()
        for offer in doc["offers"]:
            for entry in (doc.get("global_only") or {}).get("offers") or []:
                entry.pop("provider", None)
            offer.pop("provider", None)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "cov.json"
            path.write_text(json.dumps(doc))
            with self.assertRaisesRegex(probe.InputError, "--endpoint-names"):
                probe.load_coverage(path)

    def test_coverage_without_a_snapshot_hash_fails_closed(self):
        doc = coverage()
        doc["inputs"]["findings_sha256"] = None
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "cov.json"
            path.write_text(json.dumps(doc))
            with self.assertRaisesRegex(probe.InputError, "findings hash"):
                probe.load_coverage(path)

    def test_cli_writes_plan_without_samples(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "plan.json"
            md = Path(tmp) / "plan.md"
            code = probe.main(["--coverage", str(FIXTURE), "--json-out", str(out), "--markdown-out", str(md), "--generated-at", AS_OF])
            self.assertIn("Dry run", md.read_text())
            self.assertEqual(code, 0)
            self.assertTrue(json.loads(out.read_text())["dry_run"])


class IdentityTests(unittest.TestCase):
    def test_exact_identity_is_verified_and_retains_latency(self):
        report = verify([served("beta_forge/glorp-3", latency_ms=87)])
        r = row(report, "beta_forge/glorp-3")
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["observed"], {"provider": "beta_forge", "model": "glorp-3"})
        self.assertEqual(r["latency_ms"], 87)
        self.assertEqual(r["reason"], probe.REASONS["served"])

    def test_no_inferred_equivalence_across_wire_names(self):
        # hf:zorblatt-9 and zorblatt-9 are one binding, but a different wire id is another model.
        cases = {
            "alpha_gateway/zorblatt-9": {"provider": "alpha_gateway", "model": "hf:zorblatt-9"},
            "alpha_gateway/talios-2": {"provider": "alpha_gateway", "model": "payg:talios-2"},
            "beta_forge/beta-talios-2": {"provider": "beta_forge", "model": "talios-2"},
            "alpha_gateway/vendorx/quix-1017": {"provider": "alpha_gateway", "model": "vendorx/quix-1214"},
        }
        for binding, observed in cases.items():
            with self.subTest(binding=binding):
                r = row(verify([sample(binding, served=observed)]), binding)
                self.assertEqual(r["result"], "fallback")
                self.assertIsNone(r["verified_served"])
                self.assertEqual(r["observed"], observed)

    def test_same_model_name_on_another_endpoint_is_a_fallback(self):
        r = row(verify([sample("alpha_gateway/zz-orp-1", served={"provider": "beta_forge", "model": "zz-orp-1"})]),
                "alpha_gateway/zz-orp-1")
        self.assertEqual(r["result"], "fallback")
        self.assertIsNone(r["verified_served"])
        self.assertEqual(r["observed"]["provider"], "beta_forge")

    def test_missing_attribution(self):
        r = row(verify([sample("alpha_gateway/zz-orp-1"), sample("alpha_gateway/zz-orp-2", served={"provider": "alpha_gateway", "model": None})]),
                "alpha_gateway/zz-orp-1")
        self.assertEqual((r["result"], r["verified_served"]), ("missing_attribution", None))
        r2 = row(verify([sample("alpha_gateway/zz-orp-2", served={"provider": "alpha_gateway", "model": None})]), "alpha_gateway/zz-orp-2")
        self.assertEqual(r2["result"], "missing_attribution")


class OutcomeTests(unittest.TestCase):
    def test_status_codes_separate_from_model_quality(self):
        cases = {
            0: "timeout", 401: "credential", 403: "credential", 402: "entitlement", 404: "unavailable",
            410: "unavailable", 429: "capacity", 503: "capacity", 529: "capacity", 400: "incompatible_request",
            422: "incompatible_request",
        }
        for http, expected in cases.items():
            with self.subTest(http=http):
                r = row(verify([sample("beta_forge/glorp-3", http=http)]), "beta_forge/glorp-3")
                self.assertEqual(r["result"], expected)
                self.assertIsNone(r["verified_served"])
        self.assertEqual(probe.status_result({"http": 403, "error_class": "entitlement"}), "entitlement")

    def test_empty_answer(self):
        r = row(verify([served("beta_forge/glorp-3", empty=True)]), "beta_forge/glorp-3")
        self.assertEqual(r["result"], "empty_answer")
        self.assertIsNone(r["verified_served"])

    def test_listing_results_without_samples(self):
        report = verify([])
        self.assertEqual(row(report, "delta_relay/sunder-1")["result"], "no_sample")
        self.assertIn("unknown, not evidence of deletion", row(report, "delta_relay/sunder-1")["reason"])
        unplanned = {e["upstream_id"] for e in report["not_planned"]}
        self.assertIn("sunder-1", unplanned)  # beta_forge's confirmed drop has no binding to probe
        self.assertFalse(report["complete"])


class HistoryTests(unittest.TestCase):
    def test_stale_and_future_records(self):
        for stamp in (OLD, "", "not-a-time", "2027-01-01T00:00:00Z"):
            with self.subTest(stamp=stamp):
                r = row(verify([served("beta_forge/glorp-3", generated_at=stamp)]), "beta_forge/glorp-3")
                self.assertEqual(r["result"], "stale")
                self.assertIsNone(r["verified_served"])

    def test_partial_outage_reports_each_binding_independently(self):
        report = verify([served("alpha_gateway/zz-orp-1"), sample("alpha_gateway/zz-orp-2", http=503)])
        self.assertEqual(row(report, "alpha_gateway/zz-orp-1")["result"], "served")
        self.assertEqual(row(report, "alpha_gateway/zz-orp-2")["result"], "capacity")
        self.assertEqual(row(report, "beta_forge/glorp-3")["result"], "no_sample")

    def test_contradictory_records_at_the_same_time(self):
        records = [served("beta_forge/glorp-3"), sample("beta_forge/glorp-3", http=404)]
        r = row(verify(records), "beta_forge/glorp-3")
        self.assertEqual(r["result"], "conflicting")
        self.assertIsNone(r["verified_served"])

    def test_latest_record_decides_and_keeps_history(self):
        down = sample("beta_forge/glorp-3", http=404, generated_at="2026-06-02T10:00:00Z")
        up = served("beta_forge/glorp-3", generated_at=FRESH)
        r = row(verify([up, down]), "beta_forge/glorp-3")  # input order must not matter
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["samples"]["total"], 2)
        self.assertEqual(r["samples"]["history"], [{"generated_at": "2026-06-02T10:00:00Z", "result": "unavailable"}])
        r2 = row(verify([served("beta_forge/glorp-3", generated_at="2026-06-02T10:00:00Z"), sample("beta_forge/glorp-3", http=404)]),
                 "beta_forge/glorp-3")
        self.assertEqual(r2["result"], "unavailable")

    def test_wrong_snapshot_then_recovery_on_the_current_snapshot(self):
        wrong = served("beta_forge/glorp-3", snapshot_sha256="0" * 64, generated_at="2026-06-02T10:00:00Z")
        self.assertEqual(row(verify([wrong]), "beta_forge/glorp-3")["result"], "wrong_snapshot")
        current = served("beta_forge/glorp-3", snapshot_sha256=SNAPSHOT)
        r = row(verify([wrong, current]), "beta_forge/glorp-3")
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["samples"]["history"][0]["result"], "wrong_snapshot")

    def test_unusable_record_is_a_problem_not_evidence(self):
        report = verify([{"binding": "beta_forge/glorp-3", "generated_at": FRESH}])
        self.assertEqual(report["problems"], [{"kind": "unusable_record", "binding": "beta_forge/glorp-3",
                                              "reason": "record has no http status"}])
        self.assertEqual(row(report, "beta_forge/glorp-3")["result"], "no_sample")
        self.assertFalse(report["complete"])

    def test_unplanned_record_is_a_problem_not_evidence(self):
        report = verify([served("beta_forge/unknown-9")])
        self.assertEqual(report["problems"], [{"kind": "unplanned_sample", "binding": "beta_forge/unknown-9",
                                              "reason": "record names a binding the coverage report does not plan"}])
        self.assertFalse(report["complete"])


class SafetyTests(unittest.TestCase):
    def test_evidence_rows_match_the_checklist_contract(self):
        samples = [served(b["binding"]) for b in probe.plan(probe.load_coverage(FIXTURE), AS_OF)["bindings"]]
        report = verify(samples)
        self.assertTrue(report["complete"])
        for r in report["bindings"]:
            for key in ("binding", "generated_at", "result", "verified_served"):
                self.assertIn(key, r)
        self.assertEqual(checklist_state(report), "pass")  # only a fully attributed report may pass

    def test_sample_free_text_never_reaches_the_report(self):
        records = [sample("beta_forge/glorp-3", http=401, error="Authorization: Bearer sk-synthetic-secret",
                          served={"provider": "beta_forge", "model": "glorp-3", "note": "private"}, prompt="hi")]
        report = verify(records)
        text = json.dumps(report)
        self.assertNotIn("sk-synthetic-secret", text)
        self.assertNotIn("Bearer", text)
        self.assertNotIn("private", text)
        self.assertNotIn('"prompt"', text)
        self.assertEqual(row(report, "beta_forge/glorp-3")["reason"], probe.REASONS["credential"])

    def test_verify_cli_exit_codes(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "s.json").write_text(json.dumps({"samples": [served("beta_forge/glorp-3")]}))
            args = ["--coverage", str(FIXTURE), "--samples", str(tmp / "s.json"), "--as-of", AS_OF,
                    "--json-out", str(tmp / "e.json"), "--markdown-out", str(tmp / "e.md")]
            self.assertEqual(probe.main(args), 2)  # other bindings have no sample: attention
            report = json.loads((tmp / "e.json").read_text())
            self.assertFalse(report["dry_run"])
            self.assertEqual(report["inputs"]["coverage_sha256"], probe.sha256(FIXTURE))
            self.assertEqual(row(report, "beta_forge/glorp-3")["result"], "served")
            self.assertEqual(probe.main(args[:-4] + ["--json-out", str(FIXTURE)]), 1)  # output over an input


if __name__ == "__main__":
    unittest.main()
