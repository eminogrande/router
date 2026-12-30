"""Offline tests for the tool-output compression benchmark.

Stdlib only: no RTK binary, no headroom install, no network, no tokenizer
download. They pin the fixture properties, the shared fallback policy, the
blocked-dependency reporting and the report shape.
"""

from __future__ import annotations

import json
import os
import socket
import sys
import tempfile
import time
import types
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

import fixtures  # noqa: E402
import run  # noqa: E402


def offline_tokenizer() -> run.Tokenizer:
    """A tokenizer that never imports tiktoken and never downloads anything."""
    return run.Tokenizer(offline=True)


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

    def test_blocked_dependency_is_not_swallowed_by_the_guard(self):
        def blocked():
            raise run.Blocked("dependency missing")

        with self.assertRaises(run.Blocked):
            run.guard("keep", blocked)

    def test_changed_json_value_keeps_the_original_bytes(self):
        result = run.guard('{"truth": true}', lambda: "{}")
        self.assertEqual(result["output"], '{"truth": true}')
        self.assertEqual(result["fallback"], "json-changed")

    def test_reformatted_json_keeps_the_original_bytes(self):
        result = run.guard('{"a": 1}', lambda: '{"a":1}')
        self.assertEqual(result["output"], '{"a": 1}')
        self.assertEqual(result["fallback"], "json-changed")

    def test_byte_identical_json_is_kept(self):
        result = run.guard('{"a": 1}', lambda: '{"a": 1}')
        self.assertEqual(result["output"], '{"a": 1}')
        self.assertIsNone(result["fallback"])

    def test_empty_output_from_nonempty_input_is_not_a_saving(self):
        original = "ERROR something failed\n"
        result = run.guard(original, lambda: "")
        self.assertEqual(result["output"], original)
        self.assertEqual(result["fallback"], "empty")

    def test_whitespace_output_from_nonempty_input_is_not_a_saving(self):
        original = "ERROR something failed\n"
        result = run.guard(original, lambda: "  \n")
        self.assertEqual(result["output"], original)
        self.assertEqual(result["fallback"], "empty")

    def test_empty_output_from_empty_input_is_allowed(self):
        result = run.guard("", lambda: "")
        self.assertEqual(result["output"], "")
        self.assertIsNone(result["fallback"])


class RetentionTests(unittest.TestCase):
    def test_missing_markers_are_reported(self):
        result = run.check_retention("no markers here", ["gone", "also_gone"])
        self.assertEqual(result["markers_total"], 2)
        self.assertEqual(result["markers_missing"], ["gone", "also_gone"])

    def test_present_markers_are_not_reported(self):
        result = run.check_retention("has gone", ["gone"])
        self.assertEqual(result["markers_missing"], [])


class BlockedDependencyTests(unittest.TestCase):
    def test_missing_9router_reports_blocked_without_numbers(self):
        name, spec = next(iter(fixtures.build_fixtures().items()))
        with mock.patch.dict(os.environ, {run.NINEROUTER_RTK_DIR_ENV: ""}), tempfile.TemporaryDirectory() as tmp:
            row = run.run_fixture(name, spec, "9router-rtk-port", offline_tokenizer(), Path(tmp))
        self.assertEqual(row["status"], "blocked")
        self.assertIn(run.NINEROUTER_RTK_DIR_ENV, row["reason"])
        for key in ("tokens_before", "tokens_after", "bytes_before", "bytes_after", "elapsed_ms", "fallback"):
            self.assertNotIn(key, row)

    def test_missing_rtk_binary_reports_blocked_without_numbers(self):
        name, spec = next(iter(fixtures.build_fixtures().items()))
        with mock.patch.dict(os.environ, {"RTK_BIN": "/nonexistent/rtk-binary"}), tempfile.TemporaryDirectory() as tmp:
            row = run.run_fixture(name, spec, "rtk-log", offline_tokenizer(), Path(tmp))
        self.assertEqual(row["status"], "blocked")
        self.assertIn("rtk", row["reason"])
        self.assertNotIn("tokens_after", row)

    def test_missing_headroom_reports_blocked_without_numbers(self):
        name, spec = next(iter(fixtures.build_fixtures().items()))
        with mock.patch.dict(sys.modules, {"headroom": None}), tempfile.TemporaryDirectory() as tmp:
            row = run.run_fixture(name, spec, "headroom", offline_tokenizer(), Path(tmp))
        self.assertEqual(row["status"], "blocked")
        self.assertIn("headroom", row["reason"])
        self.assertNotIn("tokens_after", row)


class RtkSubprocessTests(unittest.TestCase):
    """Pin the RTK exit-code policy without needing the binary."""

    def _run(self, returncode: int, stdout: str, stderr: str = ""):
        proc = types.SimpleNamespace(returncode=returncode, stdout=stdout, stderr=stderr)
        with (
            mock.patch.dict(os.environ, {"RTK_BIN": "/fake/rtk"}),
            mock.patch.object(run.shutil, "which", return_value="/fake/rtk"),
            mock.patch.object(run.subprocess, "run", return_value=proc) as called,
            tempfile.TemporaryDirectory() as tmp,
        ):
            out = run.rtk_err("INFO a\nERROR b\n", Path(tmp))
        return out, called

    def test_zero_exit_returns_stdout(self):
        out, _ = self._run(0, "ERROR b\n")
        self.assertEqual(out, "ERROR b\n")

    def test_nonzero_exit_with_stdout_is_a_failure_not_a_saving(self):
        for code in (1, 3, 7):
            with self.subTest(code=code), self.assertRaises(RuntimeError):
                self._run(code, "ERROR b\n", "child failed")

    def test_failure_banner_with_stdout_is_a_failure(self):
        with self.assertRaises(RuntimeError):
            self._run(1, "[FAIL] Command failed (exit code: 1)\n  cat: nope\n")

    def test_refused_input_shape_is_unsupported(self):
        proc = types.SimpleNamespace(returncode=1, stdout="", stderr="rtk: f.json is not a JSON file")
        with (
            mock.patch.dict(os.environ, {"RTK_BIN": "/fake/rtk"}),
            mock.patch.object(run.shutil, "which", return_value="/fake/rtk"),
            mock.patch.object(run.subprocess, "run", return_value=proc),
            tempfile.TemporaryDirectory() as tmp,
        ):
            with self.assertRaises(run.UnsupportedInput):
                run.rtk_json('{"a": 1}', Path(tmp))

    def test_fixture_path_with_spaces_is_passed_intact(self):
        proc = types.SimpleNamespace(returncode=0, stdout="ERROR b\n", stderr="")
        with tempfile.TemporaryDirectory(prefix="tool output compress ") as tmp:
            workdir = Path(tmp) / "fixture dir"
            workdir.mkdir()
            with (
                mock.patch.dict(os.environ, {"RTK_BIN": "/fake/rtk"}),
                mock.patch.object(run.shutil, "which", return_value="/fake/rtk"),
                mock.patch.object(run.subprocess, "run", return_value=proc) as called,
            ):
                run.rtk_err("INFO a\nERROR b\n", workdir)
            argv = called.call_args.args[0]
            path = str(workdir / "fixture.txt")
            self.assertIn(path, argv, f"path must be one intact argv element: {argv}")
            self.assertNotIn("--shell", argv)
            self.assertTrue((workdir / "fixture.txt").is_file())


class HeadroomTimingTests(unittest.TestCase):
    def test_elapsed_ms_is_subprocess_wall_not_internal_compress_ms(self):
        def fake_headroom(content: str, workdir: Path) -> str:
            run.HEADROOM_REPORT.clear()
            run.HEADROOM_REPORT.update({"tokens_before": 10, "tokens_after": 5, "compress_ms": 0.01})
            time.sleep(0.05)
            return content[:5]

        name, spec = next(iter(fixtures.build_fixtures().items()))
        with mock.patch.dict(run.MODES, {"headroom": fake_headroom}), tempfile.TemporaryDirectory() as tmp:
            row = run.run_fixture(name, spec, "headroom", offline_tokenizer(), Path(tmp))
        self.assertEqual(row["status"], "ok")
        self.assertEqual(row["headroom_reported"]["compress_ms"], 0.01)
        self.assertGreater(row["elapsed_ms"], 0.01, "elapsed_ms must be the wall clock, not compress_ms")


class MarkdownTests(unittest.TestCase):
    def _report(self, rows):
        return {"tokenizer": "tiktoken 0.14.0 o200k_base", "timeout_s": 30.0, "versions": {}, "platform": "linux", "rows": rows}

    def _ok_row(self, fixture="f", mode="rtk-log", before=100, after=50):
        return {
            "fixture": fixture, "mode": mode, "status": "ok", "tokens_before": before, "tokens_after": after,
            "elapsed_ms": 1.0, "fallback": None, "markers_missing": [],
        }

    def test_markdown_renders_a_blocked_row_without_crashing(self):
        rows = [
            self._ok_row(),
            {"fixture": "f", "mode": "headroom", "status": "blocked", "reason": "headroom-ai==0.46.0 not importable"},
        ]
        text = run.markdown(self._report(rows))
        self.assertIn("blocked", text)
        self.assertIn("not importable", text)

    def test_aggregate_excludes_blocked_modes_and_names_the_reason(self):
        rows = [
            self._ok_row(mode="rtk-log"),
            {"fixture": "f", "mode": "headroom", "status": "blocked", "reason": "headroom-ai==0.46.0 not importable"},
        ]
        text = run.markdown(self._report(rows))
        aggregate = text.split("## Aggregate")[1]
        headroom_line = next(line for line in aggregate.splitlines() if line.startswith("| headroom"))
        self.assertIn("blocked", headroom_line)
        self.assertNotIn("100", headroom_line)
        rtk_line = next(line for line in aggregate.splitlines() if line.startswith("| rtk-log"))
        self.assertIn("50.0%", rtk_line)

    def test_missing_tokenizer_reports_no_zero_token_totals(self):
        rows = [self._ok_row(before=None, after=None)]
        report = self._report(rows)
        report["tokenizer"] = "none (bytes only)"
        text = run.markdown(report)
        self.assertNotIn("| 0 | 0 |", text)
        self.assertIn("bytes only", text)
        aggregate = text.split("## Aggregate")[1]
        rtk_line = next(line for line in aggregate.splitlines() if line.startswith("| rtk-log"))
        self.assertIn("-", rtk_line)
        self.assertNotIn("0.0%", rtk_line)

    def test_markdown_lists_every_mode_row(self):
        report = self._report([])
        specs = fixtures.build_fixtures()
        for name, spec in specs.items():
            report["rows"].append({**run.baseline(spec, offline_tokenizer()), "fixture": name})
            report["rows"].append(self._ok_row(fixture=name))
        text = run.markdown(report)
        self.assertIn("| fixture | mode |", text)
        self.assertIn("rtk-log", text)
        self.assertIn("50.0%", text)


class OfflineTests(unittest.TestCase):
    def test_offline_tokenizer_never_downloads(self):
        def no_network(*args, **kwargs):
            raise AssertionError("tests must never open a socket")

        with mock.patch.object(socket, "socket", no_network), mock.patch.object(socket, "create_connection", no_network):
            tok = run.Tokenizer(offline=True)
            self.assertIsNone(tok.name)
            self.assertIsNone(tok.count("hello world"))
            name, spec = next(iter(fixtures.build_fixtures().items()))
            with tempfile.TemporaryDirectory() as tmp:
                row = run.run_fixture(name, spec, "9router-rtk-port", tok, Path(tmp))
            self.assertIn(row["status"], {"ok", "blocked"})

    def test_recorded_markdown_matches_recorded_json(self):
        json_path = ROOT / "evidence" / "results.json"
        md_path = ROOT / "evidence" / "RESULTS.md"
        if not json_path.exists() or not md_path.exists():
            self.skipTest("no recorded results")
        report = json.loads(json_path.read_text(encoding="utf-8"))
        self.assertEqual(run.markdown(report), md_path.read_text(encoding="utf-8"))


class EvidenceTests(unittest.TestCase):
    def test_results_file_is_valid_json_when_present(self):
        path = ROOT / "evidence" / "results.json"
        if not path.exists():
            self.skipTest("no recorded results")
        report = json.loads(path.read_text(encoding="utf-8"))
        self.assertIn("rows", report)
        for row in report["rows"]:
            self.assertIn(row["status"], {"ok", "blocked"})
            if row["status"] == "blocked":
                self.assertIn("reason", row)
                self.assertNotIn("tokens_after", row)
            elif row["mode"] != "baseline":
                for key in ("tokens_before", "tokens_after", "elapsed_ms", "fallback", "markers_missing"):
                    self.assertIn(key, row)


if __name__ == "__main__":
    unittest.main()