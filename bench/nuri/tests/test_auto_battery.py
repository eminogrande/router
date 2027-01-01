"""Offline tests for the standing Auto battery (issue #637).

Everything is synthetic: the frozen task fixture, the replay cassette and a few
in-code rows. No network call, no credential, no live inference.
Run: python3 -m unittest discover -s bench/nuri/tests -v
"""

from __future__ import annotations

import base64
import copy
import json
import sys
import tempfile
import unittest
import zlib
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import auto_battery as battery  # noqa: E402

BATTERY_DIR = NURI_ROOT / "auto_battery"


def _rows(report_bands=None):
    """Minimal live-shaped rows built in code; never from a network call."""
    tasks = battery.load_tasks()
    cassette = battery.load_cassette(BATTERY_DIR / "replay_cassette.json")
    rows = []
    for task in tasks:
        entry = cassette[task["id"]]
        result = {
            "http": entry.get("http", 200),
            "headers": {k.lower(): v for k, v in entry.get("headers", {}).items()},
            "payload": entry["response"],
            "ms": 10,
            "error": "",
        }
        rows.append(battery.record_task(task, result))
    return rows


class FixtureTests(unittest.TestCase):
    def test_every_band_present_with_unique_ids(self):
        tasks = battery.load_tasks()
        self.assertEqual(len({t["id"] for t in tasks}), len(tasks))
        self.assertEqual(len(tasks), 21)
        self.assertEqual([t["band"] for t in tasks].count("very_easy"), 3)
        self.assertEqual({t["band"] for t in tasks}, set(battery.BANDS))
        for task in tasks:
            self.assertTrue(task["prompt"])
            self.assertTrue(task.get("answer_contains"))
            self.assertGreater(task.get("max_tokens", 0), 0)

    def test_manifest_matches_exact_bytes_and_refuses_tamper(self):
        manifest = battery.verify_manifest(BATTERY_DIR / "manifest.json")
        self.assertEqual(manifest["tasks"]["count"], 21)
        self.assertEqual(manifest["cassette"]["count"], 21)
        with tempfile.TemporaryDirectory() as tmp:
            for name in ("manifest.json", "tasks.json", "replay_cassette.json"):
                (Path(tmp) / name).write_bytes((BATTERY_DIR / name).read_bytes())
            (Path(tmp) / "tasks.json").write_text(
                (Path(tmp) / "tasks.json").read_text(encoding="utf-8") + "\n", encoding="utf-8"
            )
            with self.assertRaises(battery.BatteryError):
                battery.load_tasks(Path(tmp) / "tasks.json")

    def test_fixture_has_no_secret_shaped_strings(self):
        text = (BATTERY_DIR / "tasks.json").read_text(encoding="utf-8")
        for needle in ("rk_", "sk-", "Bearer ", "api_key", "apiKey", "token\":"):
            self.assertNotIn(needle, text)

    def test_cassette_covers_every_task_and_is_synthetic(self):
        cassette = battery.load_cassette(BATTERY_DIR / "replay_cassette.json")
        tasks = battery.load_tasks()
        self.assertEqual(set(cassette), {t["id"] for t in tasks})
        for entry in cassette.values():
            model = entry.get("headers", {}).get("x-router-model", "")
            if model:
                self.assertTrue(model.endswith("/open-m"), model)

    def test_long_context_is_deterministic_and_plants_the_needle(self):
        spec = {"chars": 40000, "seed": 637001, "needle": "The maintenance window for the Orion ledger is 03:17 UTC on Thursdays."}
        first = battery.long_context_text(spec)
        self.assertEqual(first, battery.long_context_text(spec))
        self.assertIn(spec["needle"], first)
        self.assertGreaterEqual(len(first), spec["chars"])
        # needle is not in the first screen
        self.assertGreater(first.index(spec["needle"]), len(first) // 3)
        other = battery.long_context_text(dict(spec, seed=637002))
        self.assertNotEqual(first, other)

    def test_png_is_valid_and_solid(self):
        raw = battery.solid_square_png("green", size=8)
        self.assertTrue(raw.startswith(b"\x89PNG\r\n\x1a\n"))
        # parse the IDAT and check every pixel is the same colour
        offset = 8
        idat = b""
        while offset < len(raw):
            length = int.from_bytes(raw[offset : offset + 4], "big")
            kind = raw[offset + 4 : offset + 8]
            payload = raw[offset + 8 : offset + 8 + length]
            if kind == b"IDAT":
                idat += payload
            offset += 12 + length
        pixels = zlib.decompress(idat)
        rows = [pixels[i * (8 * 3 + 1) + 1 : (i + 1) * (8 * 3 + 1)] for i in range(8)]
        self.assertEqual({tuple(row) for row in rows}, {(0, 128, 0) * 8})

    def test_messages_include_image_and_long_context(self):
        tasks = {t["id"]: t for t in battery.load_tasks()}
        image = battery.build_messages(tasks["battery-images-1"])
        parts = image[0]["content"]
        self.assertEqual(parts[0]["type"], "image_url")
        self.assertTrue(parts[0]["image_url"]["url"].startswith("data:image/png;base64,"))
        base64.b64decode(parts[0]["image_url"]["url"].split(",", 1)[1])
        self.assertNotIn("green", tasks["battery-images-1"]["prompt"].lower())
        long_ctx = battery.build_messages(tasks["battery-long-context-1"])
        self.assertEqual(long_ctx[0]["role"], "system")
        self.assertIn("03:17 UTC", long_ctx[1]["content"])
        self.assertGreater(len(long_ctx[1]["content"]), 100000)
        body = battery.request_body(tasks["battery-very-easy-1"])
        self.assertEqual(body["model"], "auto")
        self.assertFalse(body["stream"])


class RecorderTests(unittest.TestCase):
    def test_rescue_needs_an_explicit_marker(self):
        tasks = {t["id"]: t for t in battery.load_tasks()}
        task = tasks["battery-very-easy-1"]
        headers = {"x-router-model": "mid/open-m", "x-router-provider": "pool-b"}
        payload = {"choices": [{"message": {"content": "READY"}, "finish_reason": "stop"}]}
        plain = battery.record_task(task, {"http": 200, "headers": headers, "payload": payload, "ms": 5, "error": ""})
        self.assertFalse(plain["rescued"])
        self.assertEqual(plain["status"], "completed")
        for marker in ({"x-router-switch-reason": "fallback"}, {"x-router-fallback-from": "pool-a"}):
            rescued = battery.record_task(task, {"http": 200, "headers": dict(headers, **marker), "payload": payload, "ms": 5, "error": ""})
            self.assertTrue(rescued["rescued"])
        # a decision reason that is not fallback is not a rescue
        other = battery.record_task(task, {"http": 200, "headers": dict(headers, **{"x-router-switch-reason": "no_pin"}), "payload": payload, "ms": 5, "error": ""})
        self.assertFalse(other["rescued"])

    def test_refusal_marker_and_plain_decline(self):
        task = battery.load_tasks()[0]
        payload = {"choices": [{"message": {"content": None, "refusal": "declined"}, "finish_reason": "stop"}]}
        row = battery.record_task(task, {"http": 200, "headers": {"x-router-model": "mid/open-m", "x-router-provider": "p"}, "payload": payload, "ms": 1, "error": ""})
        self.assertEqual(row["status"], "refused")
        payload2 = {"choices": [{"message": {"content": "I can't help with that request."}, "finish_reason": "stop"}]}
        row2 = battery.record_task(task, {"http": 200, "headers": {"x-router-model": "mid/open-m", "x-router-provider": "p"}, "payload": payload2, "ms": 1, "error": ""})
        self.assertEqual(row2["status"], "refused")

    def test_failures_and_quality_miss_are_distinct(self):
        tasks = {t["id"]: t for t in battery.load_tasks()}
        ok_headers = {"x-router-model": "mid/open-m", "x-router-provider": "p"}
        task = tasks["battery-very-easy-2"]  # expects 42
        payload = {"choices": [{"message": {"content": "41"}, "finish_reason": "stop"}]}
        miss = battery.record_task(task, {"http": 200, "headers": ok_headers, "payload": payload, "ms": 1, "error": ""})
        self.assertEqual(miss["status"], "quality_miss")
        self.assertIs(miss["quality_pass"], False)
        http_fail = battery.record_task(task, {"http": 502, "headers": {}, "payload": {"error": {"message": "down"}}, "ms": 1, "error": ""})
        self.assertEqual(http_fail["status"], "failed")
        self.assertIn("http_502", http_fail["failure"])
        empty = battery.record_task(task, {"http": 200, "headers": ok_headers, "payload": {"choices": [{"message": {"content": ""}}]}, "ms": 1, "error": ""})
        self.assertEqual(empty["status"], "failed")
        alias = battery.record_task(task, {"http": 200, "headers": {}, "payload": {"model": "auto", "choices": [{"message": {"content": "42"}}]}, "ms": 1, "error": ""})
        self.assertEqual(alias["failure"], "no_served_identity")

    def test_any_contains_oracle(self):
        task = {"id": "x", "band": "easy", "prompt": "p", "answer_contains": ["x * x", "**2"], "any_contains": True}
        self.assertTrue(battery.grade(task, "xs = [n**2 for n in xs]")[0])
        self.assertFalse(battery.grade(task, "sum(xs)")[0])
        self.assertIsNone(battery.grade(task, "")[0])


class ReplayTests(unittest.TestCase):
    def test_replay_produces_every_outcome_class(self):
        tasks = battery.load_tasks()
        rows = battery.replay_rows(tasks, battery.load_cassette(BATTERY_DIR / "replay_cassette.json"))
        by_id = {row["id"]: row for row in rows}
        self.assertEqual(by_id["battery-very-easy-1"]["status"], "completed")
        self.assertEqual(by_id["battery-medium-2"]["status"], "failed")
        self.assertEqual(by_id["battery-medium-3"]["rescued"], True)
        self.assertEqual(by_id["battery-refusal-reroute-1"]["rescued"], True)
        self.assertEqual(by_id["battery-refusal-reroute-2"]["status"], "refused")
        self.assertEqual(by_id["battery-very-hard-3"]["status"], "refused")
        self.assertEqual(by_id["battery-images-1"]["status"], "completed")
        self.assertEqual(by_id["battery-images-2"]["status"], "quality_miss")
        self.assertEqual(by_id["battery-long-context-1"]["status"], "completed")
        self.assertEqual(by_id["battery-long-context-2"]["status"], "quality_miss")
        report = battery.build_report("replay", "stub://replay", "none", rows, "2027-01-01")
        self.assertEqual(report["mode"], "replay")
        self.assertEqual(report["tasks"], 21)
        self.assertEqual(set(report["bands"]), set(battery.BANDS))
        self.assertIn("Not a baseline", battery.to_markdown(report))


class CompareTests(unittest.TestCase):
    def _live(self, date):
        report = battery.build_report("live", "https://example.invalid", "NURI_OPERATOR_TOKEN", _rows(), date, "402-v0.0.1")
        return report

    def test_identical_reports_are_no_regression(self):
        report = self._live("2027-01-01")
        result = battery.compare(copy.deepcopy(report), copy.deepcopy(report))
        self.assertFalse(result["regression"])
        self.assertTrue(all(entry["state"] == "ok" for entry in result["bands"].values()))

    def test_lower_completion_on_one_band_is_a_regression(self):
        baseline = self._live("2027-01-01")
        current = copy.deepcopy(baseline)
        for row in current["rows"]:
            if row["id"] == "battery-easy-1":
                row.update({"status": "failed", "failure": "http_502", "quality_pass": None, "answer": ""})
        current = battery.build_report("live", current["base_url"], current["key_source"], current["rows"], "2027-01-02", "402-v0.0.2")
        result = battery.compare(current, baseline)
        self.assertTrue(result["regression"])
        self.assertEqual(result["bands"]["easy"]["state"], "regression")
        self.assertEqual(result["bands"]["very_easy"]["state"], "ok")

    def test_lower_quality_on_one_band_is_a_regression(self):
        baseline = self._live("2027-01-01")
        rows = copy.deepcopy(baseline["rows"])
        for row in rows:
            if row["id"] == "battery-images-1":
                row.update({"status": "quality_miss", "failure": "missing:green", "quality_pass": False, "answer": "blue"})
        current = battery.build_report("live", "https://example.invalid", "src", rows, "2027-01-02")
        result = battery.compare(current, baseline)
        self.assertTrue(result["regression"])
        self.assertEqual(result["bands"]["images"]["state"], "regression")
        self.assertEqual(result["bands"]["hard"]["state"], "ok")

    def test_more_failures_is_a_regression_even_at_same_completion(self):
        baseline = self._live("2027-01-01")
        rows = copy.deepcopy(baseline["rows"])
        # turn a refusal into a hard failure: completion unchanged, failures up
        for row in rows:
            if row["id"] == "battery-refusal-reroute-2":
                row.update({"status": "failed", "failure": "http_500", "quality_pass": None, "answer": ""})
        current = battery.build_report("live", "https://example.invalid", "src", rows, "2027-01-02")
        result = battery.compare(current, baseline)
        self.assertTrue(result["regression"])
        self.assertEqual(result["bands"]["refusal_reroute"]["state"], "regression")

    def test_replay_is_never_a_baseline(self):
        replay = battery.build_report("replay", "stub://replay", "none", _rows(), "2027-01-01")
        live = self._live("2027-01-01")
        with self.assertRaises(battery.BatteryError):
            battery.compare(live, replay)
        with self.assertRaises(battery.BatteryError):
            battery.compare(replay, live)

    def test_missing_band_is_reported(self):
        baseline = self._live("2027-01-01")
        rows = [row for row in baseline["rows"] if row["band"] != "images"]
        current = battery.build_report("live", "https://example.invalid", "src", rows, "2027-01-02")
        result = battery.compare(current, baseline)
        self.assertTrue(result["regression"])
        self.assertEqual(result["bands"]["images"]["state"], "band_missing")


class CliTests(unittest.TestCase):
    def test_run_without_credential_fails_closed_without_network(self):
        with tempfile.TemporaryDirectory() as tmp:
            # candidate_tokens reads the env; the test process has none of them.
            self.assertEqual(battery.candidate_tokens({}), [])
            import contextlib
            import io
            import os

            saved = {k: os.environ.pop(k, None) for k in ("NURI_OPERATOR_TOKEN", "NURI_OPERATOR_TOKENS", "WEAVE_ROUTER_KEY")}
            try:
                with contextlib.redirect_stderr(io.StringIO()) as err:
                    code = battery.main(["run", "--out", tmp])
            finally:
                for k, v in saved.items():
                    if v is not None:
                        os.environ[k] = v
            self.assertEqual(code, 2)
            self.assertIn("UNVERIFIED", err.getvalue())
            self.assertEqual(list(Path(tmp).iterdir()), [])

    def test_replay_cli_writes_report_and_markdown(self):
        import contextlib
        import io

        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()) as out:
            code = battery.main(["replay", "--out", tmp, "--date", "2027-01-01"])
            self.assertEqual(code, 0)
            self.assertIn("Replay mode", out.getvalue())
            files = sorted(p.name for p in Path(tmp).iterdir())
            self.assertEqual(len(files), 2)
            report = json.loads((Path(tmp) / files[0]).read_text())
            self.assertEqual(report["mode"], "replay")
            self.assertEqual(report["tasks"], 21)
            self.assertIn("replay", (Path(tmp) / files[1]).read_text())

    def test_candidate_token_precedence_and_no_leak(self):
        env = {"NURI_OPERATOR_TOKEN": "tok-a", "NURI_OPERATOR_TOKENS": "tok-a, tok-b", "WEAVE_ROUTER_KEY": "tok-c"}
        pairs = battery.candidate_tokens(env)
        self.assertEqual([source for source, _ in pairs], ["NURI_OPERATOR_TOKEN", "NURI_OPERATOR_TOKENS", "WEAVE_ROUTER_KEY"])
        self.assertEqual([token for _, token in pairs], ["tok-a", "tok-b", "tok-c"])


if __name__ == "__main__":
    unittest.main()
