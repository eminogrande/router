from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Sequence

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import promote  # noqa: E402


class HoldoutScoreTests(unittest.TestCase):
    def test_mae_maps_to_higher_is_better_score(self):
        self.assertEqual(promote.holdout_score(0.0), 1.0)
        self.assertAlmostEqual(promote.holdout_score(0.1983), 1 - 0.1983)
        self.assertEqual(promote.holdout_metrics(0.25, 12.5), {
            "quality_cost_score": 0.75,
            "p95_ms": 12.5,
        })
        self.assertEqual(promote.holdout_metrics(0.25), {"quality_cost_score": 0.75})

    def test_malformed_holdout_metrics_fail_closed(self):
        for value in (None, "0.2", True, -0.1, 1.1, float("nan"), float("inf")):
            with self.subTest(value=value):
                with self.assertRaises(ValueError):
                    promote.holdout_score(value)
        for latency in ("12", True, float("nan"), float("inf")):
            with self.subTest(latency=latency):
                with self.assertRaises(ValueError):
                    promote.holdout_metrics(0.2, latency)


class PromotionDecisionTests(unittest.TestCase):
    def setUp(self):
        self.current = {"quality_cost_score": 0.80}
        self.baseline = {"quality_cost_score": 0.70}

    def test_candidate_beats_both_inside_latency_budget(self):
        allowed, reason = promote.promotion_decision(
            {"quality_cost_score": 0.81, "p95_ms": 49.9}, self.current, self.baseline
        )
        self.assertTrue(allowed)
        self.assertIn("beats", reason)

    def test_tie_loss_and_budget_breach_fail_closed(self):
        cases = (
            ({"quality_cost_score": 0.80, "p95_ms": 1.0}, "tie with current"),
            ({"quality_cost_score": 0.79, "p95_ms": 1.0}, "worse than current"),
            ({"quality_cost_score": 0.70, "p95_ms": 1.0}, "tie with baseline"),
            ({"quality_cost_score": 0.90, "p95_ms": 50.0}, "p95 at budget"),
            ({"quality_cost_score": 0.90, "p95_ms": 50.1}, "p95 over budget"),
            ({"quality_cost_score": 0.90, "p95_ms": -1.0}, "negative latency"),
            ({"quality_cost_score": 0.90}, "missing latency"),
            ({}, "empty candidate"),
        )
        for candidate, label in cases:
            with self.subTest(label=label):
                allowed, reason = promote.promotion_decision(
                    candidate, self.current, self.baseline
                )
                self.assertFalse(allowed)
                self.assertTrue(reason)

    def test_non_finite_and_missing_comparisons_fail_closed(self):
        for candidate in (
            {"quality_cost_score": float("nan"), "p95_ms": 1.0},
            {"quality_cost_score": float("inf"), "p95_ms": 1.0},
            {"quality_cost_score": True, "p95_ms": 1.0},
            {"quality_cost_score": "0.9", "p95_ms": 1.0},
        ):
            with self.subTest(candidate=candidate):
                self.assertFalse(
                    promote.promotion_decision(candidate, self.current, self.baseline)[0]
                )
        self.assertFalse(
            promote.promotion_decision(
                {"quality_cost_score": 0.9, "p95_ms": 1.0}, {}, self.baseline
            )[0]
        )
        self.assertFalse(
            promote.promotion_decision(
                {"quality_cost_score": 0.9, "p95_ms": 1.0},
                self.current,
                {"quality_cost_score": float("nan")},
            )[0]
        )

    def test_non_mapping_metrics_fail_closed(self):
        for candidate, current, baseline in (
            (None, self.current, self.baseline),
            ({"quality_cost_score": 0.9, "p95_ms": 1.0}, "0.8", self.baseline),
            ({"quality_cost_score": 0.9, "p95_ms": 1.0}, self.current, [0.7]),
        ):
            with self.subTest(candidate=candidate, current=current):
                self.assertFalse(promote.promotion_decision(candidate, current, baseline)[0])

    def test_budget_is_configurable_and_strict(self):
        candidate = {"quality_cost_score": 0.9, "p95_ms": 20.0}
        self.assertTrue(
            promote.promotion_decision(candidate, self.current, self.baseline, 20.1)[0]
        )
        self.assertFalse(
            promote.promotion_decision(candidate, self.current, self.baseline, 20.0)[0]
        )


class VersionImmutabilityTests(unittest.TestCase):
    def test_next_version_advances_the_highest_existing_patch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ("v0.1.0", "v0.3.0", "v0.2.9", "not-a-version", "v1.0"):
                (root / name).mkdir()
            self.assertEqual(promote.next_version(root), "v0.3.1")

    def test_next_version_requires_an_existing_artifact(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.assertRaises(ValueError):
                promote.next_version(root / "missing")
            with self.assertRaises(ValueError):
                promote.next_version(root)

    def test_existing_version_is_never_overwritten(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "v0.3.0").mkdir()
            with self.assertRaises(FileExistsError):
                promote.assert_new_version(root, "v0.3.0")
            promote.assert_new_version(root, "v0.3.1")
            for bad in ("0.3.1", "v0.3", "v0.3.1-rc1", "latest", ""):
                with self.subTest(version=bad):
                    with self.assertRaises(ValueError):
                        promote.assert_new_version(root, bad)


class SwapDefaultTests(unittest.TestCase):
    def _files(self, directory: str) -> tuple[Path, Path]:
        code = Path(directory) / "artifacts.py"
        code.write_text(
            'VERSION = os.environ.get("NURI_ARTIFACT_VERSION", "v0.3.0")\nOTHER = "v0.3.0"\n',
            encoding="utf-8",
        )
        compose = Path(directory) / "docker-compose.yml"
        compose.write_text(
            '      NURI_ARTIFACT_VERSION: "${NURI_ARTIFACT_VERSION:-v0.3.0}"\n',
            encoding="utf-8",
        )
        return code, compose

    def test_swap_rewrites_only_the_default_lines(self):
        with tempfile.TemporaryDirectory() as directory:
            code, compose = self._files(directory)
            swapped = promote.swap_default([code, compose], "v0.3.0", "v0.4.0")
            self.assertEqual(len(swapped), 2)
            self.assertIn('os.environ.get("NURI_ARTIFACT_VERSION", "v0.4.0")', code.read_text())
            self.assertIn('OTHER = "v0.3.0"', code.read_text())
            self.assertIn(":-v0.4.0", compose.read_text())

    def test_drift_and_invalid_versions_write_nothing(self):
        with tempfile.TemporaryDirectory() as directory:
            code, compose = self._files(directory)
            before = (code.read_text(), compose.read_text())
            with self.assertRaises(ValueError):
                promote.swap_default([code, compose], "v0.2.0", "v0.4.0")
            with self.assertRaises(ValueError):
                promote.swap_default([code, compose], "v0.3.0", "v0.3.0")
            with self.assertRaises(ValueError):
                promote.swap_default([code, compose], "v0.3.0", "release-4")
            with self.assertRaises(ValueError):
                promote.swap_default([], "v0.3.0", "v0.4.0")
            unrelated = Path(directory) / "notes.txt"
            unrelated.write_text("nothing to swap\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                promote.swap_default([code, unrelated], "v0.3.0", "v0.4.0")
            self.assertEqual((code.read_text(), compose.read_text()), before)

    def test_plan_swap_leaves_files_untouched(self):
        with tempfile.TemporaryDirectory() as directory:
            code, compose = self._files(directory)
            before = (code.read_text(), compose.read_text())
            plans = promote.plan_swap([code, compose], "v0.3.0", "v0.4.0")
            self.assertEqual(len(plans), 2)
            self.assertEqual((code.read_text(), compose.read_text()), before)


class PromoteCliTests(unittest.TestCase):
    def _metrics(self, directory: str, name: str, payload: dict) -> Path:
        path = Path(directory) / name
        path.write_text(json.dumps(payload), encoding="utf-8")
        return path

    def _run(self, directory: str, candidate: dict, extra: Sequence[str] = ()) -> int:
        arguments = {
            "--candidate-metrics": str(self._metrics(directory, "candidate.json", candidate)),
            "--current-metrics": str(
                self._metrics(directory, "current.json", {"holdout_mae": 0.20})
            ),
            "--baseline-metrics": str(
                self._metrics(directory, "baseline.json", {"holdout_mae": 0.30})
            ),
            "--artifact-root": directory,
            "--version": "v0.4.0",
            "--expected-current": "v0.3.0",
            "--swap-file": str(Path(directory) / "artifacts.py"),
        }
        flat = [item for pair in arguments.items() for item in pair]
        return promote.main(flat + list(extra))

    def test_apply_swaps_the_default_when_every_gate_passes(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory) / "v0.4.0").mkdir()
            target = Path(directory) / "artifacts.py"
            target.write_text('NURI_ARTIFACT_VERSION", "v0.3.0")\n', encoding="utf-8")
            self.assertEqual(
                self._run(directory, {"holdout_mae": 0.19, "p95_ms": 20.0}, ["--apply"]),
                0,
            )
            self.assertIn("v0.4.0", target.read_text())

    def test_cli_fails_closed_without_swapping(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / "artifacts.py"
            target.write_text('NURI_ARTIFACT_VERSION", "v0.3.0")\n', encoding="utf-8")
            self.assertEqual(self._run(directory, {"holdout_mae": 0.20, "p95_ms": 1.0}), 1)
            self.assertEqual(self._run(directory, {"holdout_mae": 0.10, "p95_ms": 90.0}), 1)
            self.assertEqual(self._run(directory, {"holdout_mae": 0.10, "p95_ms": 1.0}), 1)
            self.assertEqual(
                self._run(
                    directory,
                    {"holdout_mae": 0.10, "p95_ms": 1.0},
                    ["--baseline-metrics", str(Path(directory) / "absent.json")],
                ),
                1,
            )
            self.assertIn("v0.3.0", target.read_text())


if __name__ == "__main__":
    unittest.main()
