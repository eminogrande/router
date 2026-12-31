"""Red-first tests for the offline plan-mix spend comparison (issue #337).

Every test runs against the synthetic fixtures in ``tests/fixtures/plan_mix``:
a hand-authored usage export and a hand-authored copy of the calculator's data
shapes. No network, no credentials, no production data, no live pricing.
"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import plan_mix_compare as pmc  # noqa: E402

FIXTURES = Path(__file__).resolve().parent / "fixtures" / "plan_mix"
PLAN_DATA = FIXTURES / "plan_data"
USAGE = FIXTURES / "usage.ndjson"

# Demand priced at the fixture assumptions' reference model (GPT-6.1 Terra:
# $2/M fresh input, $0.2/M cached, $12/M output). Both demand and every plan
# allowance are expressed in these reference dollars, so they are comparable.
DEMAND = {
    "claude-sonnet-5-5": 62.4,
    "gpt-6-1-terra": 171.2,
    "qwen3-8-max": 1.06,
    "mystery-model-9": 0.032,
}
TOTAL_DEMAND = 234.692
# Sum of the export's actual_input_cost_usd + actual_output_cost_usd.
TODAY_USD = 266.65
UNSERVED = DEMAND["qwen3-8-max"] + DEMAND["mystery-model-9"]  # 1.092
# Fresh input tokens worth $1 at the fixture reference rates ($2/M).
TOKENS_PER_USD = 500_000


def demand_row(model: str, usd: float) -> dict:
    """A usage row whose reference-priced demand is exactly ``usd`` dollars."""
    return {
        "decision_model": model,
        "decision_provider": "openai",
        "input_tokens": int(usd * TOKENS_PER_USD),
        "cache_creation_tokens": 0,
        "cache_read_tokens": 0,
        "output_tokens": 0,
    }


def credit_plan(plan_id: str, lineup: list[str], allowance_usd: float, cost_usd: float) -> dict:
    """A plan whose included credit allowance is published in benchmark dollars."""
    return {
        "id": plan_id,
        "name": plan_id,
        "provider": "fixture",
        "cost": cost_usd,
        "quota_basis": "credit_allowance",
        "lineup": lineup,
        "rows": [{"solution": plan_id, "model": "", "benchmark_value_usd": allowance_usd}],
    }


class FixtureCase(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.plans, cls.models, cls.assumptions = pmc.load_plan_data(PLAN_DATA)
        cls.rows = pmc.load_usage(USAGE)
        cls.groups = pmc.group_demand(cls.rows, cls.models, cls.assumptions)
        cls.ranked = pmc.best_mixes(cls.plans, cls.groups, cls.assumptions, max_plans=2)

    def plan(self, plan_id):
        return next(plan for plan in self.plans if plan["id"] == plan_id)

    def group(self, model):
        return next(group for group in self.groups if group["model"] == model)


class GroupingTest(FixtureCase):
    def test_groups_by_canonical_model_with_token_totals(self):
        claude = self.group("claude-sonnet-5-5")
        self.assertEqual(claude["turns"], 4)
        self.assertEqual(claude["fresh_input_tokens"], 20_000_000)
        self.assertEqual(claude["cached_input_tokens"], 100_000_000)
        self.assertEqual(claude["output_tokens"], 200_000)
        self.assertTrue(claude["matched"])

    def test_anthropic_input_tokens_are_already_cache_exclusive(self):
        # Anthropic reports fresh input directly; every other provider reports a
        # cache-inclusive count. Both fixture rows carry 20M fresh plus cache reads.
        self.assertEqual(self.group("claude-sonnet-5-5")["fresh_input_tokens"], 20_000_000)
        self.assertEqual(self.group("gpt-6-1-terra")["fresh_input_tokens"], 80_000_000)

    def test_demand_is_priced_at_the_reference_model(self):
        priced = {
            group["model"]: pmc.reference_cost_usd(
                group["fresh_input_tokens"],
                group["cached_input_tokens"],
                group["output_tokens"],
                self.assumptions,
            )
            for group in self.groups
        }
        for model, expected in DEMAND.items():
            self.assertAlmostEqual(priced[model], expected, places=6)
        self.assertAlmostEqual(sum(priced.values()), TOTAL_DEMAND, places=6)

    def test_cost_today_comes_from_the_export_actuals(self):
        self.assertAlmostEqual(sum(group["cost_today_usd"] for group in self.groups), TODAY_USD, places=6)

    def test_negative_token_counts_are_clamped_to_zero(self):
        # Regression (review N4 on PR #528): ``fresh`` was clamped but cached and
        # output were not, so a negative counter in an export row produced
        # negative demand and a plan "saving" that never existed.
        row = {
            "decision_model": "glm-5-3",
            "decision_provider": "openai",
            "input_tokens": 0,
            "cache_creation_tokens": -50,
            "cache_read_tokens": -1_000,
            "output_tokens": -5,
        }
        self.assertEqual(pmc._int(row, "cache_read_tokens"), 0)
        self.assertEqual(pmc._int(row, "output_tokens"), 0)
        self.assertEqual(pmc._int(row, "cache_creation_tokens"), 0)
        [group] = pmc.group_demand([row], {}, self.assumptions)
        self.assertEqual(
            (group["fresh_input_tokens"], group["cached_input_tokens"], group["output_tokens"]),
            (0, 0, 0),
        )
        self.assertGreaterEqual(group["api_usd"], 0.0)

    def test_models_absent_from_the_plan_data_are_reported_not_dropped(self):
        unmatched = sorted(group["model"] for group in self.groups if not group["matched"])
        self.assertEqual(unmatched, ["mystery-model-9", "qwen3-8-max"])


class AllowanceTest(FixtureCase):
    def test_dollar_allowance_is_read_directly_in_reference_dollars(self):
        allowance = pmc.plan_allowance_usd(self.plan("cheap-claude"), self.assumptions)
        self.assertAlmostEqual(allowance["usd"], 400.0, places=6)
        self.assertTrue(allowance["basis"])

    def test_plan_without_a_convertible_allowance_is_not_comparable(self):
        opaque = {
            "id": "opaque",
            "name": "Opaque",
            "cost": 10.0,
            "provider": "fixture",
            "lineup": ["claude-sonnet-5-5"],
            "rows": [{"solution": "Opaque", "provider": "fixture"}],
        }
        allowance = pmc.plan_allowance_usd(opaque, self.assumptions)
        self.assertIsNone(allowance["usd"])
        self.assertTrue(allowance["reason"])

    def test_metered_usage_cap_is_not_credited_as_an_included_allowance(self):
        # Regression (review B1 on PR #528): a plan shaped like the calculator's
        # OpenCode Go entry publishes a monthly *usage limit* and a *usage
        # budget* -- metered caps on what you may spend at the plan's own
        # per-token rates, not dollars included in the price. Crediting them as
        # free allowance ranked a metered plan as if it absorbed $60 of demand.
        metered = {
            "id": "metered-go",
            "name": "Metered Go",
            "provider": "fixture",
            "cost": 10.0,
            "quota_basis": "published_model_estimate",
            "lineup": ["glm-5-3"],
            "rows": [
                {
                    "solution": "Metered Go (GLM)",
                    "model": "GLM",
                    "usage_limit_monthly_usd": 60.0,
                    "usage_budget_usd": 15.0,
                },
            ],
        }
        allowance = pmc.plan_allowance_usd(metered, self.assumptions)
        self.assertIsNone(allowance["usd"], "a metered cap must not be read as a free allowance")
        self.assertTrue(allowance["reason"])
        # ... and so it is not a candidate: it could only add its own price.
        groups = pmc.group_demand(
            [demand_row("glm-5-3", 100.0)], {"glm-5-3": {}}, self.assumptions
        )
        self.assertEqual(pmc.best_mixes([metered], groups, self.assumptions), [])

    def test_only_the_benchmark_value_of_a_credit_allowance_is_read(self):
        # The one field that is an included allowance in reference dollars is
        # ``benchmark_value_usd``; it is read regardless of which row carries it.
        for field in ("usage_limit_monthly_usd", "usage_budget_usd"):
            plan = credit_plan(f"cap-{field}", ["glm-5-3"], 50.0, 5.0)
            plan["rows"][0] = {field: 60.0}
            with self.subTest(field=field):
                self.assertIsNone(pmc.plan_allowance_usd(plan, self.assumptions)["usd"])


class CheapestMixTest(FixtureCase):
    def test_cheapest_mix_is_the_pair_of_single_family_plans(self):
        self.assertEqual(self.ranked[0]["plan_ids"], ["cheap-claude", "cheap-terra"])

    def test_the_pair_beats_every_single_plan(self):
        pairs = [mix for mix in self.ranked if len(mix["plan_ids"]) == 2]
        singles = [mix for mix in self.ranked if len(mix["plan_ids"]) == 1]
        self.assertTrue(pairs and singles)
        best_pair = min(mix["total_usd"] for mix in pairs)
        best_single = min(mix["total_usd"] for mix in singles)
        self.assertLess(best_pair, best_single)
        self.assertAlmostEqual(best_pair, 100.0 + UNSERVED, places=6)
        self.assertAlmostEqual(best_single, 60.0 + DEMAND["claude-sonnet-5-5"] + UNSERVED, places=6)

    def test_a_plan_covering_both_families_loses_to_two_single_family_plans(self):
        ranked = {tuple(mix["plan_ids"]): mix for mix in self.ranked}
        self.assertLess(
            ranked[("cheap-claude", "cheap-terra")]["total_usd"],
            ranked[("combined-both",)]["total_usd"],
        )

    def test_a_small_allowance_spills_into_api_cost(self):
        tiny = pmc.score_mix([self.plan("tiny-claude")], self.groups, self.assumptions)
        self.assertGreater(tiny["total_usd"], 5.0)
        self.assertAlmostEqual(dict(tiny["uncovered"])["claude-sonnet-5-5"], 62.4 - 10.0, places=6)

    def test_plan_without_a_lineup_cannot_absorb_demand(self):
        scored = pmc.score_mix([self.plan("no-lineup")], self.groups, self.assumptions)
        self.assertEqual(scored["served"], [])
        self.assertAlmostEqual(scored["total_usd"], 10.0 + TOTAL_DEMAND, places=6)

    def test_coverage_is_the_absorbed_share_and_uncovered_is_the_rest(self):
        best = self.ranked[0]
        self.assertAlmostEqual(best["coverage"], (TOTAL_DEMAND - UNSERVED) / TOTAL_DEMAND, places=6)
        self.assertAlmostEqual(best["spill_usd"], UNSERVED, places=6)
        self.assertEqual(sorted(model for model, _ in best["uncovered"]), ["mystery-model-9", "qwen3-8-max"])

    def test_a_partly_covered_mix_reports_the_shortfall_as_coverage(self):
        # Cheap Terra alone covers the Terra family but not Claude, so coverage
        # is the absorbed share of demand, not "does the lineup overlap".
        terra = pmc.score_mix([self.plan("cheap-terra")], self.groups, self.assumptions)
        self.assertAlmostEqual(terra["coverage"], (DEMAND["gpt-6-1-terra"]) / TOTAL_DEMAND, places=6)
        self.assertIn("claude-sonnet-5-5", dict(terra["uncovered"]))

    def test_savings_are_measured_against_the_pay_as_you_go_baseline(self):
        # The mix and the baseline are both reference-priced, so the saving is a
        # like-for-like number. The window's billed total is carried alongside,
        # never subtracted from a reference-priced mix.
        best = self.ranked[0]
        self.assertAlmostEqual(best["baseline_usd"], TOTAL_DEMAND, places=6)
        self.assertAlmostEqual(best["cost_today_usd"], TODAY_USD, places=6)
        self.assertAlmostEqual(best["savings_usd"], TOTAL_DEMAND - best["total_usd"], places=6)
        self.assertGreater(best["savings_usd"], 0.0)

    def test_billed_spend_never_leaks_into_the_reference_priced_ranking(self):
        # Regression: the ranking must be identical when every row's billed
        # actuals are replaced by zeros. Billed dollars and reference dollars are
        # different units, and mixing them produced nonsense savings on real data.
        zeroed = [{**row, "actual_input_cost_usd": 0.0, "actual_output_cost_usd": 0.0} for row in self.rows]
        groups = pmc.group_demand(zeroed, self.models, self.assumptions)
        mixes = pmc.best_mixes(self.plans, groups, self.assumptions, max_plans=2)
        self.assertEqual([mix["plan_ids"] for mix in mixes], [mix["plan_ids"] for mix in self.ranked])
        self.assertEqual([mix["total_usd"] for mix in mixes], [mix["total_usd"] for mix in self.ranked])
        self.assertEqual([mix["savings_usd"] for mix in mixes], [mix["savings_usd"] for mix in self.ranked])

    def test_ranking_is_deterministic_and_sorted_by_cost(self):
        again = pmc.best_mixes(self.plans, self.groups, self.assumptions, max_plans=2)
        self.assertEqual([mix["plan_ids"] for mix in self.ranked], [mix["plan_ids"] for mix in again])
        totals = [mix["total_usd"] for mix in self.ranked]
        self.assertEqual(totals, sorted(totals))

    def test_max_plans_bounds_the_search(self):
        singles = pmc.best_mixes(self.plans, self.groups, self.assumptions, max_plans=1)
        self.assertTrue(all(len(mix["plan_ids"]) == 1 for mix in singles))


class OverlappingLineupAllocationTest(unittest.TestCase):
    """The allocator must not strand a dedicated plan's allowance (review B2).

    Draining each model's demand from the covering plan with the largest
    remaining allowance first lets a broad plan eat the demand a dedicated plan
    could have served, after which the dedicated allowance is stranded and the
    broad plan has nothing left for its exclusive models.
    """

    @classmethod
    def setUpClass(cls):
        _, _, cls.assumptions = pmc.load_plan_data(PLAN_DATA)
        # dedicated-a covers model-a only ($50); broad covers both ($120).
        cls.dedicated = credit_plan("dedicated-a", ["model-a"], 50.0, 5.0)
        cls.broad = credit_plan("broad", ["model-a", "model-b"], 120.0, 5.0)
        # $100 of demand for each model: $200 in total against $170 of allowance.
        cls.groups = pmc.group_demand(
            [demand_row("model-a", 100.0), demand_row("model-b", 100.0)], {}, cls.assumptions
        )

    def test_the_dedicated_allowance_is_spent_before_the_broad_one(self):
        scored = pmc.score_mix([self.dedicated, self.broad], self.groups, self.assumptions)
        # Optimum: $170 of allowance is fully spent against $200 of demand, so
        # exactly $30 spills, of one model or the other. The greedy order let
        # broad take all of model-a, stranding dedicated-a's $50: $80 spilled.
        self.assertAlmostEqual(scored["spill_usd"], 30.0, places=6)
        self.assertAlmostEqual(scored["total_usd"], 5.0 + 5.0 + 30.0, places=6)
        self.assertAlmostEqual(scored["coverage"], 170.0 / 200.0, places=6)
        self.assertAlmostEqual(sum(amount for _, amount in scored["served"]), 170.0, places=6)
        # Exactly one model's shortfall makes up the whole spill.
        self.assertEqual(len(scored["uncovered"]), 1)
        self.assertAlmostEqual(dict(scored["uncovered"]).popitem()[1], 30.0, places=6)

    def test_allocation_does_not_depend_on_the_order_plans_are_listed(self):
        forward = pmc.score_mix([self.dedicated, self.broad], self.groups, self.assumptions)
        backward = pmc.score_mix([self.broad, self.dedicated], self.groups, self.assumptions)
        self.assertAlmostEqual(forward["spill_usd"], backward["spill_usd"], places=6)

    def test_the_pair_beats_each_single_plan_alternative(self):
        broad_alone = pmc.score_mix([self.broad], self.groups, self.assumptions)
        dedicated_alone = pmc.score_mix([self.dedicated], self.groups, self.assumptions)
        self.assertAlmostEqual(broad_alone["total_usd"], 5.0 + 80.0, places=6)
        self.assertAlmostEqual(dedicated_alone["total_usd"], 5.0 + 150.0, places=6)
        ranked = pmc.best_mixes([self.dedicated, self.broad], self.groups, self.assumptions, max_plans=2)
        self.assertEqual(sorted(ranked[0]["plan_ids"]), ["broad", "dedicated-a"])
        self.assertAlmostEqual(ranked[0]["total_usd"], 40.0, places=6)

    def test_shared_demand_is_served_after_each_plan_s_exclusive_demand(self):
        # Two equally broad plans that overlap on one model: the shared demand
        # must not be served before the demand only one of them can serve, or
        # the first plan fills on shared demand and its exclusive model spills.
        left = credit_plan("left", ["model-a", "model-b"], 100.0, 5.0)
        right = credit_plan("right", ["model-a", "model-c"], 100.0, 5.0)
        groups = pmc.group_demand(
            [demand_row("model-a", 100.0), demand_row("model-b", 50.0), demand_row("model-c", 50.0)],
            {},
            self.assumptions,
        )
        scored = pmc.score_mix([left, right], groups, self.assumptions)
        self.assertAlmostEqual(scored["spill_usd"], 0.0, places=6)
        self.assertAlmostEqual(scored["total_usd"], 10.0, places=6)


class ReportTest(FixtureCase):
    def test_markdown_names_the_winner_the_basis_and_the_uncovered_models(self):
        markdown = pmc.render_markdown(self.ranked, self.groups)
        self.assertIn("cheap-claude", markdown)
        self.assertIn("cheap-terra", markdown)
        self.assertIn("mystery-model-9", markdown)
        self.assertIn("Coverage", markdown)

    def test_writes_csv_and_markdown(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            pmc.write_report(self.ranked, self.groups, out / "mix.csv", out / "mix.md")
            header = (out / "mix.csv").read_text().splitlines()[0]
            markdown = (out / "mix.md").read_text()
        self.assertIn("plan_ids", header)
        self.assertIn("cheap-claude", markdown)

    def test_headline_crowns_no_plan_when_nothing_beats_pay_as_you_go(self):
        # Regression (review N3 on PR #528): with no savings, the headline used
        # to crown the cheapest paid plan and print a negative saving.
        empty = pmc.group_demand([], self.models, self.assumptions)
        tiny = pmc.group_demand([demand_row("claude-sonnet-5-5", 1.0)], self.models, self.assumptions)
        for label, groups in (("zero traffic", empty), ("traffic cheaper than any plan", tiny)):
            with self.subTest(case=label):
                mixes = pmc.best_mixes(self.plans, groups, self.assumptions, max_plans=2)
                self.assertTrue(mixes)
                self.assertLessEqual(mixes[0]["savings_usd"], 0.0)
                markdown = pmc.render_markdown(mixes, groups)
                self.assertIn("No plan beats pay-as-you-go", markdown)
                headline = [line for line in markdown.splitlines() if line.startswith("- ")]
                self.assertFalse(any(line.startswith("- Best mix:") for line in headline), headline)
                self.assertFalse(
                    any(line.startswith("- Saving vs pay-as-you-go:") for line in headline), headline
                )


class CliTest(FixtureCase):
    def test_cli_runs_offline_and_writes_both_reports(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp)
            code = pmc.main(
                [
                    "--usage", str(USAGE),
                    "--plan-data", str(PLAN_DATA),
                    "--csv-out", str(out / "mix.csv"),
                    "--markdown-out", str(out / "mix.md"),
                ]
            )
            self.assertEqual(code, 0)
            self.assertTrue((out / "mix.csv").exists())
            self.assertTrue((out / "mix.md").exists())


class OfflineTest(unittest.TestCase):
    def test_module_imports_no_network_or_process_client(self):
        source = (NURI_ROOT / "plan_mix_compare.py").read_text()
        for forbidden in ("urllib", "requests", "socket", "http.client", "subprocess"):
            self.assertNotIn(forbidden, source)


if __name__ == "__main__":
    unittest.main()
