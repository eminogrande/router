import contextlib
import importlib.util
import io
import json
import os
import pathlib
import sys
import tempfile
import threading
import unittest
import urllib.error
from unittest import mock

MODULE = pathlib.Path(__file__).with_name("session_labels.py")
SPEC = importlib.util.spec_from_file_location("session_labels", MODULE)
session_labels = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(session_labels)


def candidate(**overrides):
    row = {
        "source": session_labels.SOURCE_PI,
        "session_id": "session-1",
        "prompt": "Implement the requested change and run the focused test.",
        "user_prompts": ["Implement the requested change and run the focused test."],
        "routed_models": ["open/model"],
        "turn_features": [{"model": "open/model"}],
        "tool_error_count": 0,
        "max_consecutive_tool_errors": 0,
        "upstream_error_count": 0,
        "refusal_count": 0,
        "model_switch_after_failure": False,
        "abandoned": False,
        "finished": True,
        "tool_call_count": 1,
    }
    row.update(overrides)
    return session_labels.finish_candidate(row)


class SessionLabelsTest(unittest.TestCase):
    def test_outcome_uses_real_failure_signals(self):
        good = candidate()
        self.assertEqual(good["outcome"], "good")
        self.assertEqual(good["failure_modes"], [])

        loop = candidate(tool_error_count=3, max_consecutive_tool_errors=3)
        self.assertEqual(loop["outcome"], "bad")
        self.assertIn("repeated_tool_errors", loop["failure_modes"])

        corrected = candidate(user_prompts=["Implement the change.", "No, that is wrong. Try again."])
        self.assertEqual(corrected["outcome"], "bad")
        self.assertIn("user_correction", corrected["failure_modes"])

        abandoned = candidate(abandoned=True)
        self.assertEqual(abandoned["outcome"], "bad")
        self.assertIn("abandoned_mid_task", abandoned["failure_modes"])

    def test_row_id_is_stable_per_session(self):
        first = candidate()
        second = candidate(turn_features=[{"model": "open/model"}, {"model": "open/model"}])
        self.assertEqual(first["row_id"], second["row_id"])
        self.assertEqual(first["session_hash"], second["session_hash"])

    def test_report_redacts_private_content(self):
        row = candidate(prompt="Email me at person@example.com from /Users/person/private with nuri_sk_1234567890abcdef")
        row["outcome"] = "bad"
        row["failure_modes"] = ["explicit_complaint"]
        with tempfile.TemporaryDirectory() as directory:
            path = pathlib.Path(directory) / "behaviour.md"
            session_labels.write_report(path, [row])
            report = path.read_text(encoding="utf-8")
        self.assertNotIn("person@example.com", report)
        self.assertNotIn("/Users/person", report)
        self.assertNotIn("nuri_sk_1234567890abcdef", report)
        self.assertIn("<email>", report)


JUDGE_PANEL = ("judge-a", "judge-b", "judge-c")
JUDGE_QUALITY = {"judge-a": 0.2, "judge-b": 0.5, "judge-c": 0.8}


def judge_args(**overrides):
    values = {
        "base_url": "http://127.0.0.1:8080",
        "judge_timeout": 30,
        "judge_concurrency": 1,
        "sample": 12,
        "force_judge": True,
        "judge_models": list(JUDGE_PANEL),
        "min_valid_judges": 3,
    }
    values.update(overrides)
    return type("Args", (), values)()


class FakeJudgeResponse:
    def __init__(self, content):
        self._payload = json.dumps({"choices": [{"message": {"content": content}}]}).encode("utf-8")

    def read(self):
        return self._payload

    def __enter__(self):
        return self

    def __exit__(self, *_exc):
        return False


def fake_judge_transport(calls, failures=None, invalid_first=None):
    """A synthetic /v1/chat/completions transport that counts calls per judge."""
    failures = failures or {}
    lock = threading.Lock()

    def urlopen(request, timeout=None):
        model = json.loads(request.data.decode("utf-8"))["model"]
        with lock:
            calls[model] = calls.get(model, 0) + 1
            count = calls[model]
        if model in failures:
            raise failures[model]
        if invalid_first is not None and model == invalid_first and count == 1:
            return FakeJudgeResponse("no score here")
        return FakeJudgeResponse(json.dumps({"quality": JUDGE_QUALITY[model]}))

    return urlopen


def run_weekly_judge(candidates, args, transport):
    state = {}
    with mock.patch.dict(os.environ, {"NURI_OPERATOR_TOKEN": "synthetic-operator-token"}), mock.patch.object(
        session_labels.urllib.request, "urlopen", transport
    ):
        judged = session_labels.weekly_judge(args, candidates, state)
    return judged, state


class WeeklyJudgeUnavailableTest(unittest.TestCase):
    """Issue #87: the weekly session judge skips an unavailable provider for the
    rest of the run (the collect_labels.py PR #512 pattern), never fabricates a
    score, and keeps the fail-closed quorum."""

    def test_unavailable_judge_is_called_once_across_sessions(self):
        failures = {
            "http-503": urllib.error.HTTPError("http://synthetic", 503, "synthetic unavailable", {}, None),
            "http-403": urllib.error.HTTPError("http://synthetic", 403, "synthetic refused", {}, None),
            "url-error": urllib.error.URLError("synthetic network down"),
            "connection-reset": ConnectionResetError("synthetic reset"),
            "timeout": TimeoutError("synthetic timeout"),
        }
        for name, exc in failures.items():
            with self.subTest(failure=name):
                calls = {}
                candidates = [candidate(session_id="session-%d" % index) for index in range(3)]
                judged, state = run_weekly_judge(
                    candidates,
                    judge_args(min_valid_judges=2),
                    fake_judge_transport(calls, failures={"judge-c": exc}),
                )
                # The dead judge is probed once, then skipped for the remaining
                # sessions instead of being called (and timing out) per session.
                self.assertEqual(calls.get("judge-c"), 1)
                self.assertEqual(calls.get("judge-a"), 3)
                self.assertEqual(calls.get("judge-b"), 3)
                self.assertEqual(judged, 3)
                self.assertEqual(state["unavailable_judges"], ["judge-c"])
                for item in candidates:
                    self.assertEqual(item["judge_models"], ["judge-a", "judge-b"])
                    self.assertEqual(item["judge_scores"], [0.2, 0.5])
                    self.assertEqual(item["judge_quality"], 0.35)
                    self.assertEqual(item["difficulty"], 0.65)
                    self.assertEqual(item["difficulty_basis"], "1_minus_median_open_model_quality")

    def test_default_quorum_stays_fail_closed_but_still_skips_dead_judge(self):
        calls = {}
        candidates = [candidate(session_id="session-%d" % index) for index in range(3)]
        judged, state = run_weekly_judge(
            candidates,
            judge_args(),
            fake_judge_transport(
                calls,
                failures={"judge-c": urllib.error.HTTPError("http://synthetic", 503, "synthetic", {}, None)},
            ),
        )
        self.assertEqual(judged, 0)
        self.assertEqual(state["unavailable_judges"], ["judge-c"])
        self.assertEqual(calls.get("judge-c"), 1)
        self.assertEqual(calls.get("judge-a"), 3)
        self.assertEqual(calls.get("judge-b"), 3)
        for item in candidates:
            self.assertNotIn("judge_quality", item)
            self.assertNotIn("judge_scores", item)
            # The conservative outcome proxy is untouched; nothing is fabricated.
            self.assertEqual(item["difficulty"], 0.20)
            self.assertEqual(item["difficulty_basis"], "session_outcome_proxy")

    def test_invalid_score_does_not_blacklist_judge(self):
        calls = {}
        candidates = [candidate(session_id="session-%d" % index) for index in range(2)]
        judged, state = run_weekly_judge(
            candidates,
            judge_args(),
            fake_judge_transport(calls, invalid_first="judge-a"),
        )
        # A malformed answer is a per-response failure, not unavailability: the
        # judge stays in the panel and recovers on the next session.
        self.assertEqual(calls.get("judge-a"), 2)
        self.assertEqual(state["unavailable_judges"], [])
        self.assertEqual(judged, 1)
        # weekly_judge samples in row_id order, so find the graded session by
        # its verdict rather than by list position.
        graded = [item for item in candidates if "judge_quality" in item]
        ungraded = [item for item in candidates if "judge_quality" not in item]
        self.assertEqual(len(graded), 1)
        self.assertEqual(len(ungraded), 1)
        self.assertEqual(graded[0]["judge_models"], list(JUDGE_PANEL))
        self.assertEqual(graded[0]["judge_quality"], 0.5)
        self.assertEqual(ungraded[0]["difficulty"], 0.20)
        self.assertEqual(ungraded[0]["difficulty_basis"], "session_outcome_proxy")

    def test_weekly_judge_fails_closed_on_alias_panel(self):
        candidates = [candidate()]
        with self.assertRaises(SystemExit):
            run_weekly_judge(
                candidates,
                judge_args(judge_models=["auto", "judge-b", "judge-c"]),
                fake_judge_transport({}),
            )
        with self.assertRaises(SystemExit):
            run_weekly_judge(candidates, judge_args(min_valid_judges=4), fake_judge_transport({}))

    def test_cli_rejects_invalid_quorum_and_panel(self):
        with tempfile.TemporaryDirectory() as directory:
            base = ["session_labels.py", "--root", directory, "--dry-run", "--sources", ""]
            for extra in (
                ["--min-valid-judges", "1"],
                ["--judge-models", "auto,judge-b,judge-c"],
                ["--judge-models", "judge-a,judge-a,judge-c"],
                ["--judge-models", "judge-a,judge-b"],
            ):
                with self.subTest(extra=extra):
                    with mock.patch.object(sys, "argv", base + extra), contextlib.redirect_stderr(io.StringIO()):
                        with self.assertRaises(SystemExit):
                            session_labels.main()
            stdout = io.StringIO()
            argv = base + ["--min-valid-judges", "2"]
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
                self.assertEqual(session_labels.main(), 0)
            summary = json.loads(stdout.getvalue())
            self.assertEqual(summary["unavailable_judges"], [])


if __name__ == "__main__":
    unittest.main()
