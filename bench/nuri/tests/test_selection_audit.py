import io
import json
import sys
import unittest
from contextlib import redirect_stdout
from dataclasses import replace
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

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
        # #534: the target is a catalog revision with no pool row, i.e. an
        # unmeasured newcomer. All 24 frozen reasoning turns sit at difficulty
        # 0.425-0.43 (medium band), so the extended cold-start prior caps it
        # below the measured pool rows: 22 of its 24 baseline wins move to
        # measured models. The near-tie guards change no baseline winner on
        # this pool (no measured_samples and no >2x measured speed gap inside
        # a band), and the sensitivity replay, where the target carries an
        # in-memory measured value, keeps its counts.
        self.assertEqual(sensitivity["target_baseline_wins"], {"reasoning": 2})
        self.assertEqual(sensitivity["target_override_wins"], {"coding": 24, "reasoning": 24})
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

    def test_missing_domain_skill_with_provenance_queues_measurement(self):
        candidate = audit.offered_bindings(self.catalog)[0][0]
        key = candidate["roster_id"]
        table = dict(self.table)
        table[key] = replace(table[key], skills={})
        metadata = {key: {"measured_at": {"coding": "2026-12-29T00:00:00Z"}, "grade_counts": {"coding": 3}}}
        as_of = datetime(2026, 12, 30, tzinfo=timezone.utc)

        profile = audit.profile_diagnostic(candidate, table, "coding", profile_metadata=metadata, as_of=as_of)
        queue = audit.evaluation_queue([profile])

        self.assertEqual(profile["value_origin"], "aggregate_fallback")
        self.assertFalse(profile["domain_skill_configured"])
        self.assertEqual(queue[0]["proposed_action"], "measure_domain_skill")
        self.assertIn("missing_domain_skill", queue[0]["reasons"])

    def test_invalid_provenance_does_not_verify_existing_skill(self):
        candidate = audit.offered_bindings(self.catalog)[0][0]
        key = candidate["roster_id"]
        as_of = datetime(2026, 12, 30, tzinfo=timezone.utc)
        cases = [
            (0, "2026-12-29T00:00:00Z"),
            (True, "2026-12-29T00:00:00Z"),
            (-1, "2026-12-29T00:00:00Z"),
            (3, "2026-12-31T00:00:00Z"),
            (3, "not-a-date"),
        ]
        for grade_count, measured_at in cases:
            with self.subTest(grade_count=grade_count, measured_at=measured_at):
                metadata = {key: {"measured_at": {"coding": measured_at}, "grade_counts": {"coding": grade_count}}}
                profile = audit.profile_diagnostic(candidate, self.table, "coding", profile_metadata=metadata, as_of=as_of)
                queue = audit.evaluation_queue([profile])
                self.assertEqual(profile["value_origin"], "configured")
                self.assertEqual(profile["value_state"], "unverified")
                self.assertEqual(queue[0]["proposed_action"], "verify_existing_quality_evidence")

    def test_json_cli_emits_full_per_turn_factors(self):
        output = io.StringIO()
        with (
            mock.patch.object(audit, "build_report", return_value=self.report),
            mock.patch.object(sys, "argv", ["selection_audit.py", "--json"]),
            redirect_stdout(output),
        ):
            self.assertEqual(audit.main(), 0)
        payload = json.loads(output.getvalue())
        self.assertEqual(len(payload["baseline"]["decisions"]), 308)
        factors = payload["baseline"]["decisions"][0]["candidates"]
        self.assertEqual(len(factors), 5)
        self.assertIn("ranking_quality", factors[0])
        self.assertIn("selection_reason", factors[0])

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
