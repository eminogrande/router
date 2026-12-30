"""Offline tests for the tool-output compression benchmark.

Stdlib only: no RTK binary, no headroom install, no network. They pin the
fixture properties, the shared fallback policy and the report shape.
"""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

import fixtures  # noqa: E402
import run  # noqa: E402


class FixtureTests(unittest.TestCase):
    def test_every_fixture_has_content_and_markers(self):
        for name, spec in fixtures.build_fixtures().items():
            self.assertTrue(spec["content"], name)
            self.assertTrue(spec["markers"], name)
            for marker in spec["markers"]:
                self.assertIn(marker, spec["content"], f"{name}: {marker}")

    def test_fixtures_are_deterministic(self):
        self.assertEqual(fixtures.build_fixtures(), fixtures.build_fixtures())

    def test_fixtures_cover_the_required_shapes(self):
        specs = fixtures.build_fixtures()
        kinds = {spec["kind"] for spec in specs.values()}
        self.assertEqual(kinds, {"log", "text", "json"})
        self.assertTrue(any("marker_mid" in " ".join(s["markers"]) for s in specs.values()))
        self.assertTrue(any("marker_end" in " ".join(s["markers"]) for s in specs.values()))
        self.assertTrue(any(s["kind"] == "json" for s in specs.values()))

    def test_json_fixtures_are_valid_json(self):
        for name, spec in fixtures.build_fixtures().items():
            if spec["kind"] == "json":
                self.assertTrue(run.is_json(spec["content"]), name)


class GuardTests(unittest.TestCase):
    def test_transform_is_used_when_safe(self):
        result = run.guard("hello world", lambda: "hello")
        self.assertEqual(result["output"], "hello")
        self.assertIsNone(result["fallback"])

    def test_expansion_keeps_the_original(self):
        result = run.guard("hi", lambda: "hi there, much longer")
        self.assertEqual(result["output"], "hi")
        self.assertEqual(result["fallback"], "expansion")

    def test_error_keeps_the_original(self):
        def boom():
            raise ValueError("nope")

        result = run.guard("keep me", boom)
        self.assertEqual(result["output"], "keep me")
        self.assertTrue(result["fallback"].startswith("error:"))

    def test_unsupported_input_keeps_the_original(self):
        def unsupported():
            raise run.UnsupportedInput("not a JSON file")

        result = run.guard('{"a": 1}', unsupported)
        self.assertEqual(result["output"], '{"a": 1}')
        self.assertIn("unsupported-input", result["fallback"])

    def test_timeout_keeps_the_original(self):
        result = run.guard("keep", lambda: "x", timeout_s=0.0)
        self.assertEqual(result["output"], "keep")
        self.assertEqual(result["fallback"], "timeout")

    def test_json_must_stay_valid_json(self):
        result = run.guard('{"a": 1}', lambda: "not json")
        self.assertEqual(result["output"], '{"a": 1}')
        self.assertEqual(result["fallback"], "json-invalid")

    def test_valid_json_transform_is_kept(self):
        result = run.guard('{"a": 1}', lambda: '{"a": 2}')
        self.assertEqual(result["output"], '{"a": 2}')
        self.assertIsNone(result["fallback"])


class RetentionTests(unittest.TestCase):
    def test_missing_markers_are_reported(self):
        result = run.check_retention("no markers here", ["gone", "also_gone"])
        self.assertEqual(result["markers_total"], 2)
        self.assertEqual(result["markers_missing"], ["gone", "also_gone"])

    def test_present_markers_are_not_reported(self):
        result = run.check_retention("has gone", ["gone"])
        self.assertEqual(result["markers_missing"], [])


class ReportTests(unittest.TestCase):
    def test_blocked_mode_is_reported_without_numbers(self):
        specs = fixtures.build_fixtures()
        name, spec = next(iter(specs.items()))
        with tempfile.TemporaryDirectory() as tmp:
            row = run.run_fixture(name, spec, "headroom", run.Tokenizer(), Path(tmp))
        if row["status"] == "blocked":
            self.assertIn("headroom", row["reason"])
            self.assertNotIn("tokens_after", row)
        else:
            self.assertEqual(row["status"], "ok")

    def test_markdown_lists_every_mode_row(self):
        report = {"tokenizer": "none", "timeout_s": 30.0, "versions": {}, "platform": "linux", "rows": []}
        specs = fixtures.build_fixtures()
        for name, spec in specs.items():
            report["rows"].append({**run.baseline(spec, run.Tokenizer()), "fixture": name})
            report["rows"].append(
                {
                    "fixture": name,
                    "mode": "rtk-log",
                    "status": "ok",
                    "tokens_before": 100,
                    "tokens_after": 50,
                    "elapsed_ms": 1.0,
                    "fallback": None,
                    "markers_missing": [],
                }
            )
        text = run.markdown(report)
        self.assertIn("| fixture | mode |", text)
        self.assertIn("rtk-log", text)
        self.assertIn("50.0%", text)

    def test_results_file_is_valid_json_when_present(self):
        path = ROOT / "evidence" / "results.json"
        if not path.exists():
            self.skipTest("no recorded results")
        report = json.loads(path.read_text(encoding="utf-8"))
        self.assertIn("rows", report)
        for row in report["rows"]:
            self.assertIn(row["status"], {"ok", "blocked"})


if __name__ == "__main__":
    unittest.main()
