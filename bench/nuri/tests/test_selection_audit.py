import sys
import unittest
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import selection_audit as audit


class SelectionAuditTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.catalog = audit.load_catalog(audit.CATALOG)
        cls.table = audit.load_capability_table(audit.DEFAULT_CONFIG)
        cls.report = audit.build_report(audit.CATALOG, audit.DEFAULT_CONFIG)

    def test_frozen_replay_and_sensitivity(self):
        baseline = self.report["baseline"]
        sensitivity = self.report["sensitivity"]
        self.assertEqual(len(baseline["decisions"]), 308)
        self.assertEqual([r["source"] for r in baseline["decisions"]].count("go_tasks"), 8)
        self.assertNotIn("coding", sensitivity["target_baseline_wins"])
        self.assertEqual(sensitivity["target_baseline_wins"], {"reasoning": 24})
        self.assertEqual(sensitivity["target_override_wins"]["coding"], 24)
        self.assertFalse(sensitivity["automatic_score_write"])

    def test_identity_and_missing_profile_probes(self):
        probes = self.report["identity_probes"]
        self.assertEqual(len(set(probes["two_revisions"])), 2)
        self.assertFalse(probes["ambiguous_response_alias"]["equivalent"])
        self.assertTrue(probes["verified_equivalent_alias"]["equivalent"])
        self.assertEqual(probes["absent_tier"]["value"], 0.76)
        self.assertEqual(probes["explicitly_unknown_tier"]["value"], 0.62)
        for key in ("missing_domain", "new_endpoint_no_profile"):
            self.assertEqual(probes[key]["value_state"], "default")
            self.assertEqual(probes[key]["freshness"], "unknown")
            self.assertIsNone(probes[key]["grade_count"])

    def test_profile_provenance_and_staleness(self):
        candidate = audit.offered_bindings(self.catalog)[0][0]
        key = candidate["roster_id"]
        metadata = {key: {"measured_at": {"coding": "2026-12-01T00:00:00Z"}, "grade_counts": {"coding": 3}}}
        as_of = datetime(2026, 12, 30, tzinfo=timezone.utc)
        fresh = audit.profile_diagnostic(candidate, self.table, "coding", profile_metadata=metadata, as_of=as_of)
        stale = audit.profile_diagnostic(candidate, self.table, "coding", profile_metadata=metadata, stale_after_days=10, as_of=as_of)
        self.assertEqual((fresh["value_origin"], fresh["grade_count"]), ("measured", 3))
        self.assertEqual(stale["value_state"], "stale")

    def test_last_route_availability_and_credential_boundary(self):
        provider = self.catalog["audit"]["binding_provider"]
        allowed, excluded = audit.offered_bindings(self.catalog, credential_provider="other")
        self.assertFalse(allowed)
        self.assertTrue(all(row["reason"] == "wrong_credential" for row in excluded))
        survivor = audit.offered_bindings(self.catalog)[0][-1]
        availability = {
            (row["provider"], row["upstream_id"]): row == survivor
            for row in audit.offered_bindings(self.catalog)[0]
        }
        allowed, excluded = audit.offered_bindings(self.catalog, availability=availability)
        self.assertEqual(len(allowed), 1)
        self.assertEqual(excluded[0]["reason"], "unavailable")
        self.assertEqual(excluded[0]["provider"], provider)

    def test_exactly_once_accounting(self):
        ledger = audit.AccountingLedger()
        decision = SimpleNamespace(provider="p", selected_roster_id="m")
        ledger.record("one", decision, {"upstream_id": "build-1"})
        with self.assertRaisesRegex(ValueError, "duplicate accounting"):
            ledger.record("one", decision, {"upstream_id": "build-1"})
        self.assertEqual(len(ledger.rows), 1)

    def test_queue_is_deduplicated_and_binding_scoped(self):
        queue = self.report["evaluation_queue"]
        keys = [(row["catalog_id"], row["model_revision"], row["domain"]) for row in queue]
        self.assertEqual(len(keys), len(set(keys)))
        self.assertTrue(all(not row["share_quality_evidence"] for row in queue))
        self.assertTrue(all(row["availability"] == "unknown_offline" for row in queue))


if __name__ == "__main__":
    unittest.main()
