import contextlib
import importlib.util
import io
import json
import os
import pathlib
import statistics
import sys
import tempfile
import unittest
import urllib.error
from unittest import mock

MODULE = pathlib.Path(__file__).with_name("collect_labels.py")
SPEC = importlib.util.spec_from_file_location("collect_labels", MODULE)
collect_labels = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(collect_labels)


class CollectLabelsTest(unittest.TestCase):
    def test_difficulty_mapping_is_monotonic(self):
        easy, _ = collect_labels.prompt_difficulty([("cheap", "pass", "fast")])
        hard, _ = collect_labels.prompt_difficulty(
            [("cheap", "fail", "fast"), ("strong", "pass", "strong")]
        )
        unsolved, _ = collect_labels.prompt_difficulty([("strong", "fail", "strong")])
        self.assertLess(easy, hard)
        self.assertLess(hard, unsolved)

    def test_existing_row_ids_prevents_duplicate_append(self):
        with tempfile.TemporaryDirectory() as directory:
            labelled = pathlib.Path(directory)
            row = {
                "row_id": "stable-digest",
                "source": "real_work",
                "prompt": "test prompt",
                "model": "model",
                "outcome": "pass",
            }
            path = labelled / "real_work.jsonl"
            self.assertEqual(collect_labels.append_rows(path, [row]), 1)
            seen = collect_labels.existing_row_ids(labelled)
            self.assertIn("stable-digest", seen)
            fresh = [candidate for candidate in [row] if candidate["row_id"] not in seen]
            self.assertEqual(fresh, [])
            self.assertEqual(len(path.read_text(encoding="utf-8").splitlines()), 1)

    def test_capture_off_never_samples_prompt_text(self):
        original_capture = collect_labels.capture_is_full
        original_sample = collect_labels.sample_turns
        called = False

        def fail_sample(*_args, **_kwargs):
            nonlocal called
            called = True
            raise AssertionError("prompt query must not run")

        collect_labels.capture_is_full = lambda _container: False
        collect_labels.sample_turns = fail_sample
        try:
            with tempfile.TemporaryDirectory() as directory:
                args = type(
                    "Args",
                    (),
                    {
                        "force_production": True,
                        "pg_container": "postgres",
                        "sample": 200,
                    },
                )()
                result = collect_labels.collect_production(
                    args,
                    embedder=None,
                    seen={},
                    labelled=pathlib.Path(directory),
                    state_path=pathlib.Path(directory) / "state.json",
                )
            self.assertEqual(result["new"], 0)
            self.assertIn("capture is off", result["note"])
            self.assertFalse(called)
        finally:
            collect_labels.capture_is_full = original_capture
            collect_labels.sample_turns = original_sample

    def test_router_aliases_cover_current_and_historical_auto_names(self):
        pool = {"vendor/model-a": {"difficulty_center": 0.5}}
        for alias in ("402-router/auto", "x402-router/auto", "weave-auto", "weave/auto", "auto", ""):
            self.assertEqual(collect_labels.normalize_model(alias, pool), ("", None), alias)
        self.assertEqual(
            collect_labels.models_of({"routed_models": ["402-router/auto", "vendor/model-a", "402-router/auto"]}),
            ["vendor/model-a"],
        )



JUDGES = ("judge-a", "judge-b", "judge-c")
JUDGE_SCORES = {"judge-a": 0.2, "judge-b": 0.5, "judge-c": 0.8}
SYNTHETIC_PROMPT = "synthetic prompt: write a tiny parser and explain its edge cases"


def synthetic_turns(count):
    return [
        {
            "request_id": "synthetic-request-%d" % index,
            "prompt": "%s number %d" % (SYNTHETIC_PROMPT, index),
            "decision_model": "synthetic/decision-model",
        }
        for index in range(count)
    ]


def synthetic_args(**overrides):
    values = {
        "force_production": True,
        "pg_container": "postgres",
        "sample": 200,
        "base_url": "http://127.0.0.1:8080",
        "judge_models": list(JUDGES),
        "judge_timeout": 30,
        "judge_concurrency": 1,
        "dry_run": False,
        "min_valid_judges": 3,
    }
    values.update(overrides)
    return type("Args", (), values)()


class RecordingEmbedder:
    def __init__(self):
        self.calls = []

    def embed(self, texts):
        wanted = list(dict.fromkeys(texts))
        self.calls.append(wanted)
        return {text: [0.25] * 4 for text in wanted}


class FakeResponse:
    def __init__(self, payload, headers=None):
        self._body = json.dumps(payload).encode("utf-8")
        self.headers = dict(headers or {})

    def read(self):
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, *_exc):
        return False


def read_rows(labelled):
    rows = []
    for path in sorted(labelled.glob("*.jsonl")):
        rows.extend(
            json.loads(line)
            for line in path.read_text(encoding="utf-8").splitlines()
            if line.strip()
        )
    return rows


def run_collection(root, turns, judge, *, args=None, seen=None, embedder=None):
    """Run production_judged offline with a patched judge endpoint."""
    root = pathlib.Path(root)
    labelled = root / "labelled"
    state_path = root / "state.json"
    embedder = embedder or RecordingEmbedder()
    args = args if args is not None else synthetic_args()
    with (
        mock.patch.dict(os.environ, {"NURI_OPERATOR_TOKEN": "synthetic-token"}),
        mock.patch.object(collect_labels, "capture_is_full", lambda _container: True),
        mock.patch.object(collect_labels, "sample_turns", lambda *_a, **_k: list(turns)),
        mock.patch.object(collect_labels, "judge_prompt", side_effect=judge),
    ):
        result = collect_labels.collect_production(
            args, embedder, seen if seen is not None else {}, labelled, state_path
        )
    return result, read_rows(labelled), embedder, state_path


class ProductionJudgeFailuresTest(unittest.TestCase):
    def collect(self, root, turns, judge, **kwargs):
        return run_collection(root, turns, judge, **kwargs)

    def test_one_failed_judge_keeps_valid_scores_when_minimum_allows(self):
        for failing in JUDGES:
            with self.subTest(failing=failing), tempfile.TemporaryDirectory() as directory:

                def judge(_base_url, _token, model, _prompt, _timeout, failing=failing):
                    if model == failing:
                        raise urllib.error.URLError("synthetic judge outage")
                    return JUDGE_SCORES[model]

                result, rows, embedder, state_path = self.collect(
                    directory,
                    synthetic_turns(1),
                    judge,
                    args=synthetic_args(min_valid_judges=2),
                )
                valid = [model for model in JUDGES if model != failing]
                expected = statistics.median(JUDGE_SCORES[model] for model in valid)
                self.assertEqual(result["new"], 1)
                self.assertEqual(len(rows), 1)
                self.assertEqual(rows[0]["difficulty"], round(float(expected), 4))
                self.assertEqual(rows[0]["judge_models"], valid)
                self.assertEqual(rows[0]["judge_scores"], [JUDGE_SCORES[model] for model in valid])
                self.assertEqual(rows[0]["judge_failures"], [{"model": failing, "kind": "request"}])
                self.assertEqual(result["sampled"], 1)
                self.assertEqual(result["graded"], 1)
                self.assertEqual(result["missing_grades"], 0)
                self.assertEqual(result["judge_failures"], {"request": 1})
                self.assertEqual(result["failed_judges"], {failing: 1})
                self.assertEqual(result["substitutions"], 0)
                self.assertIn("missing grades: 0", result["note"])
                self.assertEqual(embedder.calls, [[rows[0]["prompt"]]])
                self.assertTrue(state_path.exists())

    def test_partial_panel_below_minimum_stays_ungraded_without_embedding(self):
        with tempfile.TemporaryDirectory() as directory:

            def judge(_base_url, _token, model, _prompt, _timeout):
                if model == "judge-b":
                    raise urllib.error.URLError("synthetic judge outage")
                return JUDGE_SCORES[model]

            result, rows, embedder, state_path = self.collect(directory, synthetic_turns(1), judge)
            self.assertEqual(result["new"], 0)
            self.assertEqual(rows, [])
            self.assertEqual(embedder.calls, [])
            self.assertEqual(result["sampled"], 1)
            self.assertEqual(result["graded"], 0)
            self.assertEqual(result["missing_grades"], 1)
            self.assertEqual(result["judge_failures"], {"request": 1})
            self.assertIn("skipped: 0/1 turns judged", result["note"])
            self.assertIn("missing grades: 1", result["note"])
            self.assertIn("checkpoint held for retry", result["note"])
            self.assertFalse(state_path.exists())

    def test_unexpected_judge_failure_does_not_crash_collection(self):
        class Broken(Exception):
            pass

        with tempfile.TemporaryDirectory() as directory:

            def judge(_base_url, _token, model, _prompt, _timeout):
                if model == "judge-a":
                    raise Broken("synthetic judge client exploded with synthetic-token")
                return JUDGE_SCORES[model]

            result, rows, _embedder, _state = self.collect(
                directory,
                synthetic_turns(1),
                judge,
                args=synthetic_args(min_valid_judges=2),
            )
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["judge_models"], ["judge-b", "judge-c"])
            self.assertEqual(result["judge_failures"], {"request": 1})
            self.assertNotIn("synthetic-token", json.dumps(result))
            self.assertNotIn("synthetic-token", json.dumps(rows))

    def test_complete_outage_records_missing_grades_then_recovers(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            turns = synthetic_turns(2)

            def outage(_base_url, _token, _model, _prompt, _timeout):
                raise urllib.error.URLError("synthetic complete judge outage")

            first, rows, embedder, state_path = self.collect(root, turns, outage)
            self.assertEqual(first["new"], 0)
            self.assertEqual(rows, [])
            self.assertEqual(embedder.calls, [])
            self.assertEqual(first["sampled"], 2)
            self.assertEqual(first["graded"], 0)
            self.assertEqual(first["missing_grades"], 2)
            self.assertEqual(first["judge_failures"], {"request": 6})
            self.assertIn("missing grades: 2", first["note"])
            self.assertFalse(state_path.exists())

            def healthy(_base_url, _token, model, _prompt, _timeout):
                return JUDGE_SCORES[model]

            second, rows, _embedder, state_path = self.collect(
                root, turns, healthy, seen=collect_labels.existing_row_ids(root / "labelled")
            )
            self.assertEqual(second["new"], 2)
            self.assertEqual(len(rows), 2)
            self.assertEqual(second["missing_grades"], 0)
            self.assertEqual({row["difficulty"] for row in rows}, {round(statistics.median(JUDGE_SCORES.values()), 4)})
            self.assertTrue(state_path.exists())
            self.assertIn("production_judged_last_run", json.loads(state_path.read_text(encoding="utf-8")))

    def test_invalid_and_nonfinite_judge_output_is_never_used(self):
        for bad in (float("nan"), float("inf"), 1.5, -0.1, "not-a-number", True):
            with self.subTest(bad=bad), tempfile.TemporaryDirectory() as directory:

                def judge(_base_url, _token, model, _prompt, _timeout, bad=bad):
                    if model == "judge-a":
                        return bad
                    return JUDGE_SCORES[model]

                result, rows, _embedder, _state = self.collect(
                    directory,
                    synthetic_turns(1),
                    judge,
                    args=synthetic_args(min_valid_judges=2),
                )
                self.assertEqual(len(rows), 1)
                self.assertEqual(rows[0]["judge_models"], ["judge-b", "judge-c"])
                self.assertEqual(rows[0]["judge_scores"], [0.5, 0.8])
                self.assertEqual(rows[0]["difficulty"], 0.65)
                self.assertEqual(result["judge_failures"], {"invalid": 1})

    def test_partial_run_holds_checkpoint_and_next_run_retries_only_missing(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            turns = synthetic_turns(2)
            failing_prompt = turns[1]["prompt"]

            def partial(_base_url, _token, model, prompt, _timeout):
                if prompt == failing_prompt and model == "judge-c":
                    raise urllib.error.URLError("synthetic judge outage")
                return JUDGE_SCORES[model]

            first, rows, embedder, state_path = self.collect(root, turns, partial)
            self.assertEqual(first["new"], 1)
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["prompt"], turns[0]["prompt"])
            self.assertEqual(first["graded"], 1)
            self.assertEqual(first["missing_grades"], 1)
            self.assertEqual(first["judge_failures"], {"request": 1})
            self.assertEqual(embedder.calls, [[turns[0]["prompt"]]])
            self.assertFalse(state_path.exists())

            def healthy(_base_url, _token, model, _prompt, _timeout):
                return JUDGE_SCORES[model]

            second, rows, embedder, state_path = self.collect(
                root,
                turns,
                healthy,
                seen=collect_labels.existing_row_ids(root / "labelled"),
            )
            self.assertEqual(second["new"], 1)
            self.assertEqual(second["graded"], 1)
            self.assertEqual(second["missing_grades"], 0)
            self.assertEqual(embedder.calls, [[failing_prompt]])
            self.assertEqual({row["prompt"] for row in rows}, {turns[0]["prompt"], failing_prompt})
            self.assertEqual(len({row["row_id"] for row in rows}), 2)
            self.assertTrue(state_path.exists())

    def test_daily_report_records_aggregate_counts_without_prompt_or_error_text(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)

            def judge(_base_url, _token, model, _prompt, _timeout):
                if model == "judge-a":
                    raise urllib.error.URLError("provider error body synthetic-token-value")
                return JUDGE_SCORES[model]

            result, rows, _embedder, _state = self.collect(
                root, synthetic_turns(2), judge, args=synthetic_args(min_valid_judges=2)
            )
            self.assertEqual(result["new"], 2)
            report = root / "reports" / "labels-2026-01-01.md"
            collect_labels.write_report(
                report, [result], {collect_labels.SOURCE_PRODUCTION: len(rows)}
            )
            text = report.read_text(encoding="utf-8")
            self.assertIn("2/2 turns judged", text)
            self.assertIn("missing grades: 0", text)
            self.assertIn("substitutions: 0", text)
            self.assertIn("judge failures: request=2", text)
            self.assertNotIn("synthetic prompt", text)
            self.assertNotIn("synthetic-token-value", text)


class JudgedRowsTest(unittest.TestCase):
    def test_judge_score_rejects_invalid_and_nonfinite_content(self):
        for content in (
            "",
            "not json",
            '{"difficulty": "nan"}',
            '{"difficulty": NaN}',
            '{"difficulty": Infinity}',
            '{"difficulty": 1.5}',
            '{"difficulty": -0.1}',
            '{"difficulty": true}',
        ):
            with self.subTest(content=content), self.assertRaises(ValueError):
                collect_labels.judge_score(content)

    def test_judge_score_rejects_truncated_or_partial_json(self):
        # A cut-off judge answer must never be read as its numeric prefix.
        for content in (
            '{"difficulty": 0.',
            '{"difficulty": 0.4, "x":',
            '{"difficulty": 1.5',
            '{"difficulty": 10',
            '{"difficulty": 0.4} trailing',
            '[0.4]',
            '{}',
            '```json\n{"difficulty": 0.4',
        ):
            with self.subTest(content=content), self.assertRaises(ValueError):
                collect_labels.judge_score(content)
        self.assertEqual(collect_labels.judge_score('{"difficulty": 0.4}'), 0.4)
        self.assertEqual(collect_labels.judge_score('```json\n{"difficulty": 0.7}\n```'), 0.7)

    def test_judge_prompt_rejects_non_stop_finish_reason(self):
        content = '{"difficulty": 0.4}'
        cases = {
            "length": {"message": {"content": content}, "finish_reason": "length"},
            "content_filter": {"message": {"content": content}, "finish_reason": "content_filter"},
            "tool_calls": {"message": {"content": content}, "finish_reason": "tool_calls"},
            "missing": {"message": {"content": content}},
            "null": {"message": {"content": content}, "finish_reason": None},
            "no choices": None,
        }
        for name, choice in cases.items():
            with self.subTest(case=name):
                payload = {"choices": [choice]} if choice is not None else {"choices": []}
                response = FakeResponse(payload, {"x-router-model": "judge-a"})
                with mock.patch.object(collect_labels.urllib.request, "urlopen", return_value=response):
                    with self.assertRaises(ValueError):
                        collect_labels.judge_prompt(
                            "http://127.0.0.1:8080", "synthetic-token", "judge-a", "synthetic prompt", 30
                        )
        response = FakeResponse(
            {"choices": [{"message": {"content": content}, "finish_reason": "stop"}]},
            {"x-router-model": "judge-a"},
        )
        with mock.patch.object(collect_labels.urllib.request, "urlopen", return_value=response):
            self.assertEqual(
                collect_labels.judge_prompt(
                    "http://127.0.0.1:8080", "synthetic-token", "judge-a", "synthetic prompt", 30
                ),
                0.4,
            )

    def test_judge_failure_kind_only_emits_the_fixed_vocabulary(self):
        for exc in (
            collect_labels.JudgeSubstitutedError("synthetic"),
            collect_labels.JudgeUnverifiedError("synthetic"),
            ValueError("synthetic-token"),
            urllib.error.URLError("provider error body synthetic-token"),
            KeyboardInterrupt(),
        ):
            with self.subTest(exc=type(exc).__name__):
                self.assertIn(collect_labels.judge_failure_kind(exc), collect_labels.JUDGE_FAILURE_KINDS)

    def test_judge_prompt_rejects_substituted_or_unidentified_served_model(self):
        payload = {"choices": [{"message": {"content": '{"difficulty": 0.4}'}, "finish_reason": "stop"}]}
        for headers in ({"x-router-model": "judge-b"}, {"x-router-model": "auto"}, {}):
            with self.subTest(headers=headers):
                response = FakeResponse(payload, headers)
                with mock.patch.object(
                    collect_labels.urllib.request, "urlopen", return_value=response
                ):
                    with self.assertRaises(ValueError):
                        collect_labels.judge_prompt(
                            "http://127.0.0.1:8080", "synthetic-token", "judge-a", "synthetic prompt", 30
                        )

    def test_judge_prompt_rejects_router_alias_as_judge(self):
        response = FakeResponse(
            {"choices": [{"message": {"content": '{"difficulty": 0.4}'}, "finish_reason": "stop"}]},
            {"x-router-model": "auto"},
        )
        with mock.patch.object(collect_labels.urllib.request, "urlopen", return_value=response):
            with self.assertRaises(collect_labels.JudgeSubstitutedError):
                collect_labels.judge_prompt(
                    "http://127.0.0.1:8080", "synthetic-token", "auto", "synthetic prompt", 30
                )

    def test_substituted_judge_is_recorded_and_skipped(self):
        payload = {"choices": [{"message": {"content": '{"difficulty": 0.4}'}, "finish_reason": "stop"}]}

        def urlopen(request, timeout=0):
            model = json.loads(request.data.decode("utf-8"))["model"]
            served = "judge-b" if model == "judge-a" else model
            return FakeResponse(payload, {"x-router-model": served})

        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            with (
                mock.patch.dict(os.environ, {"NURI_OPERATOR_TOKEN": "synthetic-token"}),
                mock.patch.object(collect_labels, "capture_is_full", lambda _container: True),
                mock.patch.object(collect_labels, "sample_turns", lambda *_a, **_k: synthetic_turns(1)),
                mock.patch.object(collect_labels.urllib.request, "urlopen", side_effect=urlopen),
            ):
                embedder = RecordingEmbedder()
                result = collect_labels.collect_production(
                    synthetic_args(min_valid_judges=2),
                    embedder,
                    {},
                    root / "labelled",
                    root / "state.json",
                )
            rows = read_rows(root / "labelled")
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["judge_models"], ["judge-b", "judge-c"])
            self.assertEqual(rows[0]["judge_scores"], [0.4, 0.4])
            self.assertEqual(rows[0]["judge_failures"], [{"model": "judge-a", "kind": "substituted"}])
            self.assertEqual(result["substitutions"], 1)
            self.assertEqual(result["judge_failures"], {"substituted": 1})

    def test_duplicate_or_alias_judge_panel_fails_closed(self):
        # A repeated judge (even after case/whitespace normalization) or a
        # routing alias can never count twice toward the median.
        for panel in (["m1", "m1", "m2"], ["M1", "m1", "m2"], ["m1", " m1 ", "m2"]):
            with self.subTest(panel=panel):
                with self.assertRaises(ValueError):
                    collect_labels.validate_judge_models(panel)
        for alias in ("auto", "weave-auto", "402-router/auto", "x402-router/auto", "Auto"):
            with self.subTest(alias=alias):
                with self.assertRaises(ValueError):
                    collect_labels.validate_judge_models(["m1", "m2", alias])

    def test_duplicate_judge_panel_is_rejected_in_scoring(self):
        with tempfile.TemporaryDirectory() as directory:
            seen_scores = []

            def judge(_base_url, _token, model, _prompt, _timeout):
                seen_scores.append(model)
                return 0.4

            with mock.patch.dict(os.environ, {"NURI_OPERATOR_TOKEN": "synthetic-token"}), contextlib.redirect_stderr(
                io.StringIO()
            ):
                with self.assertRaises(SystemExit):
                    run_collection(
                        directory,
                        synthetic_turns(1),
                        judge,
                        args=synthetic_args(judge_models=["m1", "M1", "m2"]),
                    )
            self.assertEqual(seen_scores, [])

    def test_cli_rejects_duplicate_or_alias_judge_models(self):
        for panel in ("m1,m1,m2", "M1,m1,m2", "m1,m2,auto", "m1,m2,402-router/auto"):
            with self.subTest(panel=panel), tempfile.TemporaryDirectory() as directory:
                argv = [
                    "collect_labels.py",
                    "--root",
                    directory,
                    "--dry-run",
                    "--sources",
                    collect_labels.SOURCE_PRODUCTION,
                    "--judge-models",
                    panel,
                ]
                with mock.patch.object(sys, "argv", argv), contextlib.redirect_stderr(io.StringIO()):
                    with self.assertRaises(SystemExit):
                        collect_labels.main()

    def test_checkpoint_write_is_atomic_and_keeps_prior_state_on_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            state_path = root / "state" / "labels.json"
            collect_labels.write_state(state_path, {"production_judged_last_run": "2026-01-01T00:00:00+00:00"})
            before = state_path.read_bytes()
            with mock.patch.object(collect_labels.os, "replace", side_effect=OSError("synthetic disk failure")):
                with self.assertRaises(OSError):
                    collect_labels.write_state(state_path, {"production_judged_last_run": "2026-02-02T00:00:00+00:00"})
            self.assertEqual(state_path.read_bytes(), before)
            self.assertEqual(sorted(path.name for path in state_path.parent.iterdir()), ["labels.json"])
            collect_labels.write_state(state_path, {"production_judged_last_run": "2026-02-02T00:00:00+00:00"})
            self.assertEqual(
                json.loads(state_path.read_text(encoding="utf-8"))["production_judged_last_run"],
                "2026-02-02T00:00:00+00:00",
            )

    def test_min_valid_judges_flag_rejects_single_judge_panel(self):
        with tempfile.TemporaryDirectory() as directory:
            argv = ["collect_labels.py", "--root", directory, "--dry-run", "--sources", "", "--min-valid-judges", "1"]
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    collect_labels.main()
            argv = ["collect_labels.py", "--root", directory, "--dry-run", "--sources", "", "--min-valid-judges", "2"]
            stdout = io.StringIO()
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(stdout):
                self.assertEqual(collect_labels.main(), 0)
            self.assertIn("line", json.loads(stdout.getvalue()))

class UnavailableProviderSkipTest(unittest.TestCase):
    """Issue #87: an unavailable provider/model is skipped, not retried per prompt.

    These preserve #393/#489's fail-closed quorum and strict score validation:
    skipping an unavailable judge never fabricates a score or promotes a
    below-quorum label; it only stops calling a judge that is already down and
    records the skip in the run summary.
    """

    def collect(self, root, turns, judge, **kwargs):
        return run_collection(root, turns, judge, **kwargs)

    def test_unavailable_judge_is_skipped_and_remaining_models_complete(self):
        with tempfile.TemporaryDirectory() as directory:
            calls = {model: 0 for model in JUDGES}

            def judge(_base_url, _token, model, _prompt, _timeout):
                calls[model] += 1
                if model == "judge-c":
                    raise urllib.error.HTTPError(
                        "http://synthetic", 503, "synthetic unavailable", {}, None
                    )
                return JUDGE_SCORES[model]

            result, rows, _embedder, state_path = self.collect(
                directory,
                synthetic_turns(3),
                judge,
                args=synthetic_args(min_valid_judges=2),
            )
            # The unavailable judge is probed once, then skipped for the rest of
            # the run instead of being called (and timing out) for every prompt.
            self.assertEqual(calls["judge-c"], 1)
            self.assertEqual(calls["judge-a"], 3)
            self.assertEqual(calls["judge-b"], 3)
            self.assertEqual(result["new"], 3)
            self.assertEqual(result["graded"], 3)
            self.assertEqual(result["missing_grades"], 0)
            self.assertEqual(result["unavailable_judges"], ["judge-c"])
            self.assertIn("unavailable judges skipped: judge-c", result["note"])
            self.assertEqual(len(rows), 3)
            for row in rows:
                self.assertEqual(row["judge_models"], ["judge-a", "judge-b"])
                self.assertEqual(row["judge_scores"], [0.2, 0.5])
            self.assertTrue(state_path.exists())

    def test_all_judges_unavailable_fails_closed_without_fabricating_labels(self):
        with tempfile.TemporaryDirectory() as directory:
            calls = {model: 0 for model in JUDGES}

            def judge(_base_url, _token, model, _prompt, _timeout):
                calls[model] += 1
                if model == "judge-a":
                    raise urllib.error.HTTPError(
                        "http://synthetic", 401, "synthetic", {}, None
                    )
                if model == "judge-b":
                    raise urllib.error.HTTPError(
                        "http://synthetic", 402, "synthetic", {}, None
                    )
                raise urllib.error.URLError("synthetic network down")

            result, rows, embedder, state_path = self.collect(
                directory, synthetic_turns(2), judge
            )
            self.assertEqual(result["new"], 0)
            self.assertEqual(rows, [])
            self.assertEqual(embedder.calls, [])
            self.assertEqual(result["graded"], 0)
            self.assertEqual(result["missing_grades"], 2)
            self.assertEqual(result["unavailable_judges"], sorted(JUDGES))
            self.assertIn("checkpoint held for retry", result["note"])
            self.assertFalse(state_path.exists())
            # Each judge is probed once and then skipped; nothing is fabricated.
            for model in JUDGES:
                self.assertEqual(calls[model], 1)

    def test_unavailable_error_classification(self):
        for code in (401, 402, 403, 502, 503, 504):
            with self.subTest(code=code):
                self.assertTrue(
                    collect_labels.judge_unavailable(
                        urllib.error.HTTPError("http://synthetic", code, "synthetic", {}, None)
                    )
                )
        for code in (400, 404, 429, 500):
            with self.subTest(code=code):
                self.assertFalse(
                    collect_labels.judge_unavailable(
                        urllib.error.HTTPError("http://synthetic", code, "synthetic", {}, None)
                    )
                )
        self.assertTrue(collect_labels.judge_unavailable(urllib.error.URLError("synthetic")))
        self.assertTrue(collect_labels.judge_unavailable(ConnectionResetError("synthetic")))
        self.assertTrue(collect_labels.judge_unavailable(TimeoutError("synthetic")))
        self.assertFalse(collect_labels.judge_unavailable(ValueError("synthetic")))
        self.assertFalse(
            collect_labels.judge_unavailable(collect_labels.JudgeSubstitutedError("synthetic"))
        )

    def test_invalid_score_judge_is_not_skipped_as_unavailable(self):
        # A bad answer is a per-response validation failure, not provider
        # unavailability: the judge stays in the panel and can recover.
        with tempfile.TemporaryDirectory() as directory:
            calls = {model: 0 for model in JUDGES}
            first_prompt = synthetic_turns(2)[0]["prompt"]

            def judge(_base_url, _token, model, prompt, _timeout):
                calls[model] += 1
                if model == "judge-a" and prompt == first_prompt:
                    return float("nan")
                return JUDGE_SCORES[model]

            result, rows, _embedder, _state = self.collect(
                directory,
                synthetic_turns(2),
                judge,
                args=synthetic_args(min_valid_judges=2),
            )
            self.assertEqual(calls["judge-a"], 2)
            self.assertEqual(result["unavailable_judges"], [])
            self.assertEqual(result["graded"], 2)
            self.assertEqual(len(rows), 2)


if __name__ == "__main__":
    unittest.main()
