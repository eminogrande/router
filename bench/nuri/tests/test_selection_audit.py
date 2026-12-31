import io
import json
import sys
import unittest
from collections import Counter
from contextlib import redirect_stdout
from dataclasses import replace
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import selection_audit as audit
from scorer import NEAR_TIE_MIN_SAMPLES, NEAR_TIE_SPEED_RATIO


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

    def test_shipped_report_explains_every_candidate(self):
        # #534 review (ThinkPad): `explain_candidates` was only ever called
        # from tests, so the shipped `--json` / Markdown report left every
        # non-selected candidate as `pending_explanation` with an empty
        # `selection_reason`, contradicting SELECTION_AUDIT.md. Drive the real
        # `build_report()` / `replay()` path, not the helper directly.
        outcomes = Counter(
            row["outcome"]
            for decision in self.report["baseline"]["decisions"]
            for row in decision["candidates"]
        )
        self.assertNotIn("pending_explanation", outcomes)
        self.assertEqual(outcomes["selected"], len(self.report["baseline"]["decisions"]))
        for decision in self.report["baseline"]["decisions"]:
            for row in decision["candidates"]:
                self.assertTrue(row["selection_reason"], (decision["prompt_id"], row["catalog_id"]))
        # The #534 behavior the audit documents is now visible in the shipped
        # output: the prior-capped newcomer loses ranking on the medium
        # reasoning turns, naming the cold-start prior.
        newcomers = [
            row
            for decision in self.report["baseline"]["decisions"]
            for row in decision["candidates"]
            if row["cold_start"] and decision["domain"] == "reasoning" and row["outcome"] != "selected"
        ]
        self.assertEqual(22, len(newcomers))
        for row in newcomers:
            self.assertIn(row["outcome"], {"lost_ranking", "lost_near_tie_ranking"})
            self.assertIn("cold-start prior", row["selection_reason"])
        # A guarded near-tie loss carries the guard's concrete reason.
        guarded = [
            row
            for decision in self.report["baseline"]["decisions"]
            for row in decision["candidates"]
            if row["outcome"] == "lost_near_tie_guard"
        ]
        for row in guarded:
            self.assertRegex(row["selection_reason"], r"lost near-tie guard: .*(sample|speed)")

    def test_medium_band_newcomer_loses_ranking_under_the_prior_not_a_price_tie(self):
        # #534 review: on the medium reasoning turns the prior moves, the
        # newcomer's ranking quality is capped below the measured pool, so it
        # loses ranking — the audit must not reconstruct an un-capped top rank
        # and label the loss "lost near-tie cost".
        routing = audit.load_routing_prefs(audit.DEFAULT_CONFIG)
        features = SimpleNamespace(has_images=False, consecutive_tool_errors=0)
        moved = 0
        for decision in self.report["baseline"]["decisions"]:
            if decision["domain"] != "reasoning":
                continue
            factors = [dict(row) for row in decision["candidates"]]
            newcomer = next(f for f in factors if f["cold_start"])
            if newcomer["outcome"] == "selected":
                continue
            moved += 1
            audit.explain_candidates(factors, features, routing)
            self.assertIn(newcomer["outcome"], {"lost_ranking", "lost_near_tie_ranking"})
            self.assertIn("cold-start prior", newcomer["selection_reason"])
            self.assertNotIn("lost near-tie cost", newcomer["selection_reason"])
            selectable = [
                f for f in factors if f["scorer_eligible"] and not f["over_diversity_cap"]
            ]
            top = max(f["ranking_quality"] for f in selectable)
            inside_band = newcomer["ranking_quality"] >= top - newcomer["near_tie_band"] - 1e-12
            if inside_band:
                # Capped at the prior floor: same cost as the winner, lower
                # ranking quality — it loses the tie-break on ranking.
                self.assertEqual("lost_near_tie_ranking", newcomer["outcome"])
                self.assertIn("tied at cost", newcomer["selection_reason"])
            else:
                self.assertEqual("lost_ranking", newcomer["outcome"])
                self.assertLess(newcomer["ranking_quality"], top - newcomer["near_tie_band"])
            selected = next(f for f in factors if f["outcome"] == "selected")
            self.assertIn(f"top {top:.6f}", selected["selection_reason"])
        self.assertEqual(22, moved)

    def test_guarded_near_tie_losses_name_the_guard(self):
        # A candidate excluded from the price tie by the sample-depth or the
        # measured-latency guard loses to the guard, not to a lower price.
        routing = audit.load_routing_prefs(audit.DEFAULT_CONFIG)

        def cap(model, *, skill, speed, price, samples):
            return audit.ModelCapability(
                model=model,
                provider="openrouter",
                tier="balanced",
                capability=skill,
                input_usd=price,
                output_usd=price,
                difficulty_center=0.5,
                skills={domain: skill for domain in audit.SKILL_DOMAINS},
                overall_win_rate=0.8,
                speed_score=speed,
                measured_samples=samples,
            )

        def offered(*models):
            return [
                {"roster_id": m, "catalog_id": m, "provider": "openrouter"}
                for m in models
            ]

        def explain(table, candidates):
            features = audit.extract_stage1({"estimated_input_tokens": 1000})
            difficulty = 0.50
            decision = audit.score_candidates(
                difficulty, features, candidates, 0.5, table=table,
                reason="synthetic", task_domain="coding",
            )
            stats = {"route_share": {}, "route_count": 0}
            observations = audit.candidate_observations(
                {}, features, difficulty, "synthetic", candidates, table, routing, stats
            )
            cold_start, prior, hard_turn, capped = audit.ranking_qualities(
                candidates, table, observations, difficulty=difficulty,
                domain=decision.domain, features=features, routing=routing,
                refusal_detected=False,
            )
            factors = [
                audit.candidate_factors(
                    c, table, domain=decision.domain, difficulty=difficulty,
                    decision=decision, observation=o, estimated_input_tokens=1000,
                    features=features, refusal_detected=False, forced_model=None,
                    preferred_models=[], route_share={}, route_count=0,
                    eligible_count=sum(x is not None for x in observations),
                    routing=routing, cold_start=cold_start[i], cold_start_prior=prior,
                    hard_turn=hard_turn, capped_quality=capped[i],
                )
                for i, (c, o) in enumerate(zip(candidates, observations))
            ]
            audit.explain_candidates(factors, features, routing)
            return {f["resolved_profile_key"]: f for f in factors}

        fast = cap("measured/fast", skill=0.90, speed=0.95, price=5.0, samples=50)
        thin = cap("measured/thin", skill=0.91, speed=0.95, price=0.5, samples=NEAR_TIE_MIN_SAMPLES - 1)
        rows = explain(
            {"measured/fast": fast, "measured/thin": thin},
            offered("measured/thin", "measured/fast"),
        )
        self.assertLess(
            abs(rows["measured/thin"]["ranking_quality"] - rows["measured/fast"]["ranking_quality"]),
            routing.near_tie_width,
        )
        self.assertEqual("selected", rows["measured/fast"]["outcome"])
        self.assertEqual("lost_near_tie_guard", rows["measured/thin"]["outcome"])
        self.assertIn("sample", rows["measured/thin"]["selection_reason"])

        sluggish = cap("measured/sluggish", skill=0.93, speed=0.40, price=0.5, samples=50)
        self.assertLess(0.40, 0.95 * NEAR_TIE_SPEED_RATIO)
        rows = explain(
            {"measured/fast": fast, "measured/sluggish": sluggish},
            offered("measured/sluggish", "measured/fast"),
        )
        self.assertLess(
            abs(rows["measured/sluggish"]["ranking_quality"] - rows["measured/fast"]["ranking_quality"]),
            routing.near_tie_width,
        )
        self.assertEqual("selected", rows["measured/fast"]["outcome"])
        self.assertEqual("lost_near_tie_guard", rows["measured/sluggish"]["outcome"])
        self.assertIn("speed", rows["measured/sluggish"]["selection_reason"])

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
