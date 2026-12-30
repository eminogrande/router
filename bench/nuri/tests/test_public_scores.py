"""Offline checks for public_scores.py. Fixtures are synthetic; no live sources."""
from __future__ import annotations

import copy
import json
import sys
import tempfile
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
        scores = [e["score"] for e in snap["entries"]]
        snap["entries"][0]["score"], snap["entries"][-1]["score"] = scores[-1], scores[0]
        path = self.tmp / "swapped.json"
        path.write_text(json.dumps(snap))
        swapped = self.report(path)
        first, last = snap["entries"][-1]["model_id"], snap["entries"][0]["model_id"]
        self.assertEqual(row(base, first)["public_rank"], row(swapped, last)["public_rank"])
        for model_id in (first, last):
            self.assertEqual(row(base, model_id)["local_skill"], row(swapped, model_id)["local_skill"])

    def test_incompatible_settings_and_duplicate_benchmarks(self) -> None:
        report = self.report(BENCHLM, FIX / "opencode_coding_2026-12-20.json")
        cross = report["domains"]["coding"]["cross_source"]
        self.assertTrue(cross)
        for record in cross:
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

    def test_never_writes_into_pool_directory(self) -> None:
        out = self.tmp / "pool"
        out.mkdir()
        (out / "nuri-models.yaml").write_text("models: {}\n")
        self.assertEqual(run(out, BENCHLM), 2)
        self.assertEqual([p.name for p in out.iterdir()], ["nuri-models.yaml"])


if __name__ == "__main__":
    unittest.main()
