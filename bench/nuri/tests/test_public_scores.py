"""Offline checks for public_scores.py. Fixtures are synthetic; no live sources."""
from __future__ import annotations

import json
import sys
import tempfile
from typing import Any
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import public_scores as ps  # noqa: E402

FIX = NURI_ROOT / "leaderboards" / "fixtures"
CATALOG = NURI_ROOT / "leaderboards" / "catalog_frozen.json"
EVIDENCE = FIX / "local_evidence_fixture.json"
BENCHLM = FIX / "benchlm_coding_2026-12-28.json"
AS_OF = "2026-12-30"


def run(out: Path, *snapshots: Path, extra: tuple[str, ...] = ()) -> int:
    argv = ["report", "--catalog", str(CATALOG), "--local-evidence", str(EVIDENCE), "--out", str(out), "--as-of", AS_OF]
    for snap in snapshots:
        argv += ["--snapshot", str(snap)]
    return ps.main(argv + list(extra))


def row(report: dict, model_id: str, domain: str = "coding") -> dict:
    return next(r for r in report["domains"][domain]["rows"] if r["model_id"] == model_id)


class PublicScoresTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def report(self, *snapshots: Path, extra: tuple[str, ...] = ()) -> dict:
        self.assertEqual(run(self.tmp / "out", *snapshots, extra=extra), 0)
        return json.loads((self.tmp / "out" / "report.json").read_text())

    def test_fixtures_report_is_deterministic(self) -> None:
        snaps = [FIX / n for n in ("benchlm_coding_2026-12-28.json", "opencode_coding_2026-12-20.json", "latency_reasoning_2026-12-15.json", "vendor_report_fixture.json")]
        a, b = self.tmp / "a", self.tmp / "b"
        self.assertEqual(run(a, *snaps), 0)
        self.assertEqual(run(b, *snaps), 0)
        for name in ("report.json", "report.md", "priority.json"):
            self.assertEqual((a / name).read_bytes(), (b / name).read_bytes(), name)

    def test_source_outage_keeps_eligible_routes(self) -> None:
        code = run(self.tmp / "out", BENCHLM, self.tmp / "missing.json")
        self.assertEqual(code, 3)
        report = json.loads((self.tmp / "out" / "report.json").read_text())
        self.assertEqual(report["inputs"]["unavailable"][0]["file"], "missing.json")
        self.assertEqual(len(report["inputs"]["snapshots"]), 1)  # the good source is retained
        pool_ids = set(json.loads(CATALOG.read_text())["pool"])
        for domain_report in report["domains"].values():
            self.assertEqual({r["model_id"] for r in domain_report["rows"] if r["in_pool"]}, pool_ids, domain_report)
        self.assertTrue(report["eligible_routes"])
        self.assertTrue(all(r["eligible"] is None or r["enabled"] for r in report["domains"]["coding"]["rows"]))

    def test_lower_is_better_metric_ranks_smallest_first(self) -> None:
        snap = json.loads(BENCHLM.read_text())
        snap["metric"] = {"name": "latency p50", "direction": "lower", "scale": [0, 100]}
        for entry, score in zip(snap["entries"], (90.0, 10.0, 50.0)):
            entry["score"] = score
        path = self.tmp / "lower.json"
        path.write_text(json.dumps(snap))
        rows = self.report(path)["domains"]["coding"]["rows"]
        ranked = sorted((r for r in rows if r["public_rank"]), key=lambda r: r["public_rank"])
        # Scores are reported normalized to 0..100 higher-is-better: the lowest latency ranks first.
        self.assertEqual([r["public_score"] for r in ranked[:2]], [90.0, 50.0])

    def test_changed_ranking_changes_public_rank_only(self) -> None:
        base = self.report(BENCHLM)
        snap = json.loads(BENCHLM.read_text())
        by_id = {e["model_id"]: e for e in snap["entries"]}  # keyed by source id
        first, last = "qwen4-max", "glm-5.4"  # catalog ids: qwen/qwen4-max, z-ai/glm-5.4
        by_id[first]["score"], by_id[last]["score"] = by_id[last]["score"], by_id[first]["score"]
        path = self.tmp / "swapped.json"
        path.write_text(json.dumps(snap))
        swapped = self.report(path)
        catalog = {"qwen4-max": "qwen/qwen4-max", "glm-5.4": "z-ai/glm-5.4"}
        self.assertEqual(row(base, catalog[first])["public_rank"], row(swapped, catalog[last])["public_rank"])
        self.assertEqual(row(base, catalog[last])["public_rank"], row(swapped, catalog[first])["public_rank"])
        for model_id in catalog.values():
            self.assertEqual(row(base, model_id)["local_skill"], row(swapped, model_id)["local_skill"])

    def test_tau_a_counts_ties_in_denominator(self) -> None:
        self.assertEqual(ps._tau([(1, 1), (1, 2), (2, 3)])["tau"], round(2 / 3, 4))
        self.assertEqual(ps._tau([(1, 1), (2, 2), (3, 3)])["pairs"], 3)

    def _snap(self, name: str, entries: list[dict], **overrides) -> Path:
        snap = json.loads(BENCHLM.read_text())
        snap.update(overrides)
        snap["entries"] = entries
        path = self.tmp / name
        path.write_text(json.dumps(snap))
        return path

    def test_revision_name_only_and_unknown_settings_are_leads_not_stats(self) -> None:
        snap = json.loads(BENCHLM.read_text())
        entries = snap["entries"]
        flash = next(e for e in entries if e["model_id"] == "deepseek/deepseek-v4.1-flash")
        flash["revision"] = "1214"
        glm = next(e for e in entries if e["model_id"] == "glm-5.4")
        glm["model_id"], glm["name"] = "unknown-source-id", "GLM 5.4"
        report = self.report(self._snap("leads.json", entries))
        bad = row(report, "deepseek/deepseek-v4.1-flash")
        self.assertIn("revision_mismatch", bad["flags"])
        self.assertIsNone(bad["public_score"])
        named = row(report, "z-ai/glm-5.4")
        self.assertIn("name_match", named["flags"])
        self.assertIsNone(named["public_rank"])
        self.assertIsNone(row(report, "moonshotai/kimi-k3.1-pro-abliterated")["public_rank"])
        for model_id in ("deepseek/deepseek-v4.1-flash", "z-ai/glm-5.4"):
            item = next(p for p in report["priority"] if p["model_id"] == model_id and p["domain"] == "coding")
            self.assertEqual(item["tier"], "needs_review")
            self.assertIsNone(item["public_percentile"])
        self.assertFalse(any(p["model_id"] in ("deepseek/deepseek-v4.1-flash", "z-ai/glm-5.4") for p in report["proposals"]))

    def test_public_score_is_newest_comparable_source_not_file_order(self) -> None:
        older = json.loads(BENCHLM.read_text())
        older["source"]["name"] = "aaa-old"
        older["source"]["retrieved_at"] = "2026-11-01"
        older["metric"]["scale"] = [0, 1]
        for e in older["entries"]:
            if e["score"] is not None and e["score"] < 100:
                e["score"] = e["score"] / 100 - 0.01  # agrees within the conflict margin
        old_path = self.tmp / "old.json"
        old_path.write_text(json.dumps(older))
        forward = self.report(old_path, BENCHLM)
        reverse = self.report(BENCHLM, old_path)
        for report in (forward, reverse):
            self.assertEqual(row(report, "qwen/qwen4-max")["public_source"], "benchlm")
            self.assertEqual(row(report, "qwen/qwen4-max")["public_score"], 64.0)

    def test_stale_conflicting_and_undeclared_components(self) -> None:
        stale = FIX / "stale_general_2025-01-10.json"
        report = self.report(stale)
        stale_row = row(report, "deepseek/deepseek-v4.1-flash", "general")
        self.assertIsNone(stale_row["public_score"])
        self.assertIn("stale_evidence", stale_row["flags"])
        self.assertEqual(stale_row["public"]["oldboard"]["score"], 99.0)
        benchlm = json.loads(BENCHLM.read_text())
        undeclared = self._snap("nocomp.json", benchlm["entries"], source={**benchlm["source"], "name": "nocomp"}, task={**benchlm["task"], "components": []})
        records = self.report(BENCHLM, undeclared)["domains"]["coding"]["cross_source"]
        self.assertTrue(records)
        self.assertTrue(all(r["independent"] is None for r in records))
        disagree = json.loads(BENCHLM.read_text())
        disagree["source"]["name"] = "other"
        for e in disagree["entries"]:
            if e["score"] is not None and e["score"] < 100:
                e["score"] = 5.0
        both = self.report(BENCHLM, self._snap("other.json", disagree["entries"], source=disagree["source"]))
        self.assertIn("conflict", row(both, "qwen/qwen4-max")["flags"])
        self.assertIsNone(row(both, "qwen/qwen4-max")["public_score"])

    def test_incompatible_settings_and_duplicate_benchmarks(self) -> None:
        snap = json.loads((FIX / "opencode_coding_2026-12-20.json").read_text())
        for entry in snap["entries"]:  # the fixtures share settings; force one to differ
            entry["reasoning_effort"] = "low"
        report = self.report(BENCHLM, self._snap("opencode.json", snap["entries"], source=snap["source"], task=snap["task"]))
        cross = report["domains"]["coding"]["cross_source"]
        self.assertTrue(cross)
        self.assertTrue(any(r.get("settings_conflict") for r in cross))
        self.assertTrue(any("incompatible_settings" in r["flags"] for r in report["domains"]["coding"]["rows"]))
        for record in cross:
            self.assertEqual(set(record["retrieved_at"]), set(record["sources"]))
            self.assertTrue({"swe-bench-verified", "livecodebench"} & set(record["shared_components"]))
            self.assertFalse(record["independent"])
            if record.get("settings_conflict"):
                self.assertNotIn("difference", record)
                self.assertFalse(record["comparable"])

    def test_stale_and_vendor_evidence_are_labeled(self) -> None:
        report = self.report(BENCHLM, FIX / "stale_general_2025-01-10.json", FIX / "vendor_report_fixture.json")
        stale = [r for r in report["domains"]["reasoning"]["rows"] if "stale_evidence" in r["flags"]] if "reasoning" in report["domains"] else []
        self.assertTrue(stale or any("stale_evidence" in r["flags"] for d in report["domains"].values() for r in d["rows"]))
        vendor = report["inputs"]["snapshots"]
        self.assertTrue(any(s.get("kind") == "vendor_report" for s in vendor) or any(s["source"]["kind"] == "vendor_report" for s in vendor))

    def test_unknown_build_is_flagged_and_priority_is_ranked(self) -> None:
        report = self.report(BENCHLM)
        self.assertTrue(any("unknown_build" in u["flags"] for u in report["unknown_builds"]))
        tiers = [p["tier"] for p in report["priority"]]
        self.assertEqual(tiers, sorted(tiers, key=ps.TIER_ORDER.index))
        self.assertTrue(all("reason" in p and p["public_rank"] is not None for p in report["priority"] if p["tier"] == "test_first"))

    def _study(
        self, filename: str, source: str, when: str, benchmark: str, *scores: tuple[str, float], components: list[str] | None = None, **overrides: Any
    ) -> Path:
        snap = json.loads(BENCHLM.read_text())
        snap["source"] = {**snap["source"], "name": source, "retrieved_at": when}
        snap["task"] = {**snap["task"], "benchmark": benchmark}
        if components is not None:
            snap["task"]["components"] = components
        template = next(e for e in snap["entries"] if e["model_id"] == "qwen4-max")
        snap["entries"] = [{**template, "model_id": model_id, "name": model_id, "score": score, **overrides} for model_id, score in scores]
        return self._snap(filename, snap["entries"], source=snap["source"], task=snap["task"])

    def test_older_same_source_snapshot_does_not_touch_fresh_ranks(self) -> None:
        pair = (("qwen4-max", 74.5), ("glm-5.4", 67.8))
        fresh = self._study("fresh.json", "benchlm", "2026-12-28", "BenchLM Coding", *pair)
        old = self._study("old.json", "benchlm", "2025-11-28", "BenchLM Coding", ("qwen4-max", 99.9), ("glm-5.4", 99.9))
        report = self.report(old, fresh)
        qwen, glm = row(report, "qwen/qwen4-max"), row(report, "z-ai/glm-5.4")
        self.assertEqual([(r["public_rank"], r["public_score"], r["public_source"]) for r in (qwen, glm)], [(1, 74.5, "benchlm"), (2, 67.8, "benchlm")])
        for r in (qwen, glm):
            self.assertNotIn("stale_evidence", r["flags"])
            self.assertEqual(len(r["public"]), 2)  # both studies stay visible
            stale = next(v for k, v in r["public"].items() if k.startswith("benchlm ("))
            self.assertEqual((stale["score"], stale["rank"]), (99.9, None))
            self.assertIn("stale_evidence", stale["flags"])
        # An excluded observation of the first model leaves the second model's rank intact.
        snap = json.loads(fresh.read_text())
        snap["entries"][0]["revision"] = "1214"
        report = self.report(old, self._snap("rev.json", snap["entries"], source=snap["source"], task=snap["task"]))
        self.assertIn("revision_mismatch", row(report, "qwen/qwen4-max")["flags"])
        self.assertIsNone(row(report, "qwen/qwen4-max")["public_rank"])
        self.assertEqual(row(report, "z-ai/glm-5.4")["public_rank"], 1)

    def test_one_model_studies_are_never_ranked_or_paired_together(self) -> None:
        qwen, glm = ("qwen4-max", 74.5), ("glm-5.4", 67.8)
        for second_source in ("benchlm", "other"):
            first = self._study("a.json", "benchlm", "2026-12-28", "Bench A", qwen)
            second = self._study("b.json", second_source, "2026-12-20", "Bench B", glm)
            report = self.report(first, second)
            ranks = {r["model_id"]: r["public_rank"] for r in report["domains"]["coding"]["rows"] if r["public_rank"] is not None}
            self.assertEqual(ranks, {"qwen/qwen4-max": 1, "z-ai/glm-5.4": 1})
            agreement = report["domains"]["coding"]["pairwise"]["public_score_vs_local_skill"]
            self.assertEqual((agreement["groups"], agreement["tau"]), (2, None))
            self.assertEqual([g["models"] for g in agreement["per_group"]], [1, 1])
            # Aggregate counts are sums over studies: two singletons form no pair at all.
            self.assertEqual((agreement["pairs"], agreement["concordant"], agreement["discordant"], agreement["models"]), (0, 0, 0, 2))
            self.assertEqual({(g["source"], g["benchmark"]) for g in agreement["per_group"]}, {("benchlm", "Bench A"), (second_source, "Bench B")})
        # Two studies of two models each (each model's chosen study differs): one pair
        # per study, never the six of a flattened set.
        four = (("qwen4-max", 74.5), ("glm-5.4", 67.8)), (("qwen4-35b-a3b", 71.2), ("kimi-k3.1", 65.0))
        report = self.report(self._study("a2.json", "benchlm", "2026-12-28", "Bench A", *four[0]), self._study("b2.json", "other", "2026-12-20", "Bench B", *four[1]))
        agreement = report["domains"]["coding"]["pairwise"]["public_score_vs_local_skill"]
        self.assertEqual((agreement["groups"], agreement["models"], agreement["pairs"]), (2, 4, 2))
        self.assertEqual(agreement["concordant"] + agreement["discordant"], 2)
        # The same build in two studies with nothing in common is not a conflict either.
        first = self._study("a.json", "benchlm", "2026-12-28", "Bench A", qwen)
        second = self._study("b.json", "other", "2026-12-20", "Bench B", ("qwen4-max", 10.0), components=["other"])
        report = self.report(first, second)
        self.assertEqual(set(row(report, "qwen/qwen4-max")["flags"]) & {"conflict", "duplicate_benchmark"}, set())
        self.assertEqual(row(report, "qwen/qwen4-max")["public_score"], 74.5)

    def test_excluded_observation_from_another_source_never_poisons_a_valid_score(self) -> None:
        fresh = self._study("fresh.json", "benchlm", "2026-12-28", "BenchLM Coding", ("qwen4-max", 74.5))
        for label, bad in (
            ("stale", self._study("stale.json", "other", "2025-06-01", "BenchLM Coding", ("qwen4-max", 1.0))),
            ("name-only", self._study("named.json", "other", "2026-12-20", "BenchLM Coding", ("unknown-source-id", 1.0), name="qwen4-max")),
        ):
            with self.subTest(label):
                report = self.report(fresh, bad)
                qwen = row(report, "qwen/qwen4-max")
                self.assertEqual((qwen["public_score"], qwen["public_rank"]), (74.5, 1))
                self.assertNotIn("conflict", qwen["flags"])
                self.assertTrue(all("difference" not in r for r in report["domains"]["coding"]["cross_source"]))

    def test_distinct_benchmarks_sharing_a_component_are_never_compared(self) -> None:
        first = self._study("a.json", "benchlm", "2026-12-28", "Bench A", ("qwen4-max", 74.5), components=["swe-bench-verified"])
        for label, patch in (("benchmark", {"task": {"benchmark": "Bench B", "components": ["swe-bench-verified"]}}), ("metric", {"metric": {"name": "accuracy", "direction": "higher", "scale": [0, 100]}})):
            with self.subTest(label):
                snap = json.loads(first.read_text())
                snap.update({k: {**snap[k], **v} if isinstance(v, dict) else v for k, v in patch.items()})
                report = self.report(first, self._snap(label + ".json", snap["entries"], source={**snap["source"], "name": "other"}, task=snap["task"], metric=snap["metric"]))
                qwen = row(report, "qwen/qwen4-max")
                self.assertEqual((qwen["public_score"], qwen["public_rank"]), (74.5, 1))
                self.assertNotIn("conflict", qwen["flags"])
                self.assertIn("duplicate_benchmark", qwen["flags"])  # overlap stays visible
                records = report["domains"]["coding"]["cross_source"]
                self.assertEqual(len(records), 1)
                self.assertEqual((records[0]["shared_components"], records[0]["independent"], records[0]["comparable"]), (["swe-bench-verified"], False, False))
                self.assertNotIn("difference", records[0])

    def test_local_evidence_domain_outside_pool_and_snapshots_is_listed(self) -> None:
        evidence = json.loads(EVIDENCE.read_text())
        model = "deepseek/deepseek-v4.1-flash"
        evidence["models"][model]["domains"]["tool_use"] = {"eligible": 60, "fresh_selections": 5, "sticky_repeats": 0, "verified_outcomes": {}}
        path = self.tmp / "evidence.json"
        path.write_text(json.dumps(evidence))
        code = run(self.tmp / "out", BENCHLM, extra=("--local-evidence", str(path)))
        self.assertEqual(code, 0)
        report = json.loads((self.tmp / "out" / "report.json").read_text())
        self.assertIn("tool_use", report["domains"])
        item = row(report, model, "tool_use")
        self.assertEqual((item["in_pool"], item["fresh_selections"], item["public_score"]), (True, 5, None))
        self.assertIn("missing_public_score", item["flags"])

    def test_same_source_date_and_benchmark_with_two_settings_keeps_every_observation(self) -> None:
        first = self._study("a.json", "benchlm", "2026-12-28", "BenchLM Coding", ("qwen4-max", 74.5), ("glm-5.4", 67.8))
        second = self._study("b.json", "benchlm", "2026-12-28", "BenchLM Coding", ("qwen4-max", 60.0), budget="none")
        keys = []
        for order in ((first, second), (second, first)):
            qwen = row(self.report(*order), "qwen/qwen4-max")
            public = qwen["public"]
            self.assertEqual(len(public), 2, order)
            self.assertEqual(sorted(v["settings"]["budget"] for v in public.values()), ["none", "unlimited"])
            self.assertEqual(sorted(v["score"] for v in public.values()), [60.0, 74.5])
            self.assertEqual(qwen["public_source"], "benchlm")
            keys.append(sorted(public))
        self.assertEqual(keys[0], keys[1])
        self.assertTrue(all(k.startswith("benchlm (") for k in keys[0]), keys[0])
        self.assertEqual(sum(k.endswith(" #2") for k in keys[0]), 1)

    def test_revision_substring_does_not_prove_the_build(self) -> None:
        snap = json.loads(BENCHLM.read_text())
        dated = next(e for e in snap["entries"] if e["model_id"] == "deepseek/deepseek-v4.1-flash-1214")
        dated["revision"] = "121"
        report = self.report(self._snap("rev.json", snap["entries"]))
        self.assertIn("revision_mismatch", row(report, "deepseek/deepseek-v4.1-flash-1214")["flags"])

    def test_unranked_public_model_outside_pool_stays_in_the_queue(self) -> None:
        report = self.report(self._study("new.json", "benchlm", "2026-12-28", "Bench A", ("claude-opus-5-6", 70.0), budget=None))
        item = next(p for p in report["priority"] if p["model_id"] == "claude-opus-5-6")
        self.assertEqual((item["tier"], item["public_rank"]), ("catalog_review", None))
        self.assertIn("settings_unknown", item["reason"])

    def test_never_writes_into_pool_directory(self) -> None:
        out = self.tmp / "pool"
        out.mkdir()
        (out / "nuri-models.yaml").write_text("models: {}\n")
        self.assertEqual(run(out, BENCHLM), 2)
        self.assertEqual([p.name for p in out.iterdir()], ["nuri-models.yaml"])

    def test_malformed_snapshot_is_listed_not_fatal(self) -> None:
        bad = self.tmp / "bad.json"
        bad.write_text(json.dumps({**json.loads(BENCHLM.read_text()), "task": {"domain": "coding"}}))
        self.assertEqual(run(self.tmp / "out", BENCHLM, bad), 3)
        report = json.loads((self.tmp / "out" / "report.json").read_text())
        self.assertIn("task.benchmark is required", report["inputs"]["unavailable"][0]["error"])
        self.assertEqual([s["name"] for s in report["inputs"]["snapshots"]], ["benchlm"])
        self.assertEqual(report["inputs"]["catalog"]["file"], CATALOG.name)
        # A snapshot without metric.name is listed, never a KeyError; good sources survive.
        no_name = self.tmp / "no_name.json"
        no_name.write_text(json.dumps({**json.loads(BENCHLM.read_text()), "metric": {"direction": "higher", "scale": [0, 100]}, "source": {**json.loads(BENCHLM.read_text())["source"], "name": "no-name"}}))
        self.assertEqual(run(self.tmp / "out2", BENCHLM, no_name), 3)
        report = json.loads((self.tmp / "out2" / "report.json").read_text())
        self.assertIn("metric.name", report["inputs"]["unavailable"][0]["error"])
        self.assertEqual([s["name"] for s in report["inputs"]["snapshots"]], ["benchlm"])

    def test_validation_rejects_structured_junk(self) -> None:
        snap = json.loads(BENCHLM.read_text())
        cases = {
            "task.components must list": {"task": {**snap["task"], "components": ["swe-bench", 7]}},
            "must be scalar or null": {"entries": [{**snap["entries"][0], "budget": {"tokens": 1}}]},
            "duplicate entry": {"entries": [snap["entries"][0], snap["entries"][0]]},
        }
        # Budget is part of the settings key: a different budget is a separate observation, not a duplicate.
        ps.validate_snapshot({**snap, "entries": [snap["entries"][0], {**snap["entries"][0], "budget": "none"}]})
        for message, patch in cases.items():
            with self.subTest(message=message), self.assertRaisesRegex(ps.InputError, message):
                ps.validate_snapshot({**snap, **patch})

    def test_invalid_as_of_exits_2_without_traceback(self) -> None:
        self.assertEqual(run(self.tmp / "out", BENCHLM, extra=("--as-of", "yesterday")), 2)
        self.assertFalse((self.tmp / "out").exists())

    def test_local_only_domains_are_listed(self) -> None:
        report = self.report(BENCHLM)  # coding only
        self.assertEqual(set(report["domains"]), {"coding", "general", "reasoning"})
        self.assertTrue(all("missing_public_score" in r["flags"] and r["public_score"] is None for r in report["domains"]["reasoning"]["rows"] if r["in_pool"]))


if __name__ == "__main__":
    unittest.main()
