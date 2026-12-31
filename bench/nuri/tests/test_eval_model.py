from __future__ import annotations

import asyncio
import io
import json
import os
import shutil
import statistics
import sys
import tempfile
import unittest
from collections import Counter
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

NURI_ROOT = Path(__file__).resolve().parents[1]
REPO_ROOT = NURI_ROOT.parents[1]
sys.path.insert(0, str(NURI_ROOT))

import eval_model  # noqa: E402
from latency import balanced_sample  # noqa: E402


class EvalModelTests(unittest.TestCase):
    def test_dry_run_all_enabled_updates_skills_without_network_or_secrets(self):
        with tempfile.TemporaryDirectory() as directory:
            config = Path(directory) / "models.yaml"
            shutil.copyfile(REPO_ROOT / "config" / "nuri-models.yaml", config)
            output = Path(directory) / "report.json"
            stdout = io.StringIO()
            with patch.dict(os.environ, {"WEAVE_ROUTER_KEY": "never-write-this-key"}):
                with patch.object(
                    eval_model, "post_json", side_effect=AssertionError("network used")
                ):
                    with redirect_stdout(stdout):
                        result = eval_model.main(
                            [
                                "--all-enabled",
                                "--dry-run",
                                "--limit",
                                "6",
                                "--concurrency",
                                "2",
                                "--update-config",
                                str(config),
                                "--output",
                                str(output),
                            ]
                        )
            self.assertEqual(result, 0)
            report = json.loads(stdout.getvalue())
            self.assertEqual(report, json.loads(output.read_text(encoding="utf-8")))
            enabled = eval_model.enabled_models(eval_model.load_config(REPO_ROOT / "config" / "nuri-models.yaml"))
            self.assertEqual(len(report["models"]), len(enabled) + 1)
            self.assertEqual(len(report["results"]), (len(enabled) + 1) * 6)
            self.assertEqual(
                report["judge_models"], list(eval_model.DEFAULT_JUDGE_MODELS)
            )
            self.assertIn("anti_collapse", report)
            self.assertIn("promotion_proof", report)
            self.assertTrue(report["promotion_proof"]["all_enabled_evaluated"])
            self.assertFalse(report["promotion_proof"]["promotion_passed"])
            self.assertEqual(set(report["paired_quality"]), set(enabled))
            self.assertEqual(sum(report["sample_domains"].values()), 6)
            self.assertNotIn("never-write-this-key", stdout.getvalue())
            calibrated = eval_model.load_config(config)
            for model in eval_model.enabled_models(calibrated):
                skills = calibrated["models"][model]["skills"]
                self.assertIn("overall_win_rate", skills)
                self.assertTrue(0 <= skills["overall_win_rate"] <= 1)

    def test_live_requests_force_single_models_and_read_router_model_header(self):
        calls = []

        class Response:
            status = 200

            def __init__(self, payload, served_model):
                self.body = json.dumps(payload).encode("utf-8")
                self.headers = {"X-RoUtEr-MoDel": served_model}

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return None

            def read(self):
                return self.body

        def urlopen(request, timeout):
            payload = json.loads(request.data.decode("utf-8"))
            model = payload["model"]
            headers = {key.lower(): value for key, value in request.header_items()}
            calls.append((payload, headers))
            served = "a" if model in ("a", "auto", eval_model.AUTO_MODEL) else model
            content = '{"score": 0.8}' if payload["max_tokens"] == 512 else "answer"
            response = {
                "model": model if model in ("auto", eval_model.AUTO_MODEL) else served,
                "choices": [{"message": {"content": content}, "finish_reason": "stop"}],
                "usage": {"prompt_tokens": 3, "completion_tokens": 2},
            }
            return Response(response, served)

        async def evaluate(model):
            return await eval_model.evaluate_one(
                self.prompt(),
                model,
                {"models": {"a": self.entry(0.8, 1.0)}},
                self.live_args(),
                "secret",
                asyncio.Semaphore(1),
            )

        config = {"models": {"a": self.entry(0.8, 1.0)}}
        results = []
        with patch("urllib.request.urlopen", side_effect=urlopen):
            for model in ("a", eval_model.AUTO_MODEL, "auto"):
                with self.subTest(model=model):
                    results.append(asyncio.run(evaluate(model)))

        for result in results:
            self.assertIsNone(result["error"])
            self.assertEqual(result["selected_model"], "a")
        self.assertEqual(len(calls), 12)
        for payload, headers in calls:
            if payload["model"] in ("auto", eval_model.AUTO_MODEL):
                self.assertNotIn("x-weave-force-model", headers)
            else:
                self.assertEqual(headers.get("x-weave-force-model"), payload["model"])
                self.assertEqual(headers.get("x-weave-model-passthrough"), "strict")
        self.assertEqual(
            eval_model.anti_collapse_check(results, config)["route_share"], {"a": 1.0}
        )

    def test_single_model_rejects_mismatched_router_model_header(self):
        async def mismatched_post(*args, **kwargs):
            response = {
                "choices": [{"message": {"content": "answer"}}],
                "usage": {"prompt_tokens": 3, "completion_tokens": 2},
            }
            return 200, response, {"X-ROUTER-MODEL": "b"}

        async def evaluate():
            return await eval_model.evaluate_one(
                self.prompt(),
                "a",
                {"models": {"a": self.entry(0.8, 1.0)}},
                self.live_args(),
                "secret",
                asyncio.Semaphore(1),
            )

        with patch.object(eval_model, "_post", new=mismatched_post):
            result = asyncio.run(evaluate())
        self.assertEqual(result["selected_model"], "b")
        self.assertIn("served b instead of requested a", result["error"])

    def test_small_evaluations_cover_tools_without_losing_tier_balance(self):
        prompts = eval_model.load_prompts(eval_model.DEFAULT_PROMPTS)
        for limit in (12, 30, 60, 300):
            sample = eval_model.evaluation_sample(prompts, limit)
            self.assertEqual(len({p["id"] for p in sample}), limit)
            self.assertEqual({eval_model.prompt_domain(p) for p in sample}, set(eval_model.DOMAINS))
            self.assertEqual(Counter(p["expected_tier"] for p in sample),
                             {"low": limit // 3, "medium": limit // 3, "high": limit // 3})
            self.assertEqual(sample, eval_model.evaluation_sample(prompts, limit))
        self.assertEqual(sample, eval_model.balanced_sample(prompts, 300))

    def test_judge_identity_is_required_and_only_answer_time_counts(self):
        clock = [0.0]

        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            clock[0] += 1 if model == "a" else 10
            body = {"choices": [{"message": {"content": '{"score": 0.8}'}, "finish_reason": "stop"}]}
            if model == "judge-b":
                return 200, {**body, **identity}, response_headers
            return 200, body, {"X-Router-Model": model}

        async def evaluate():
            return await eval_model.evaluate_one(
                self.prompt(), "a", {"models": {"a": self.entry(0.8, 1.0)}},
                self.live_args(), "secret", asyncio.Semaphore(1),
            )

        for identity, response_headers, valid in (
            ({"model": "judge-b"}, {}, True),
            ({"model": "other"}, {}, False),
            ({"model": "judge-b"}, {"x-router-model": "other"}, False),
            ({}, {}, False),
        ):
            with self.subTest(identity=identity, headers=response_headers), patch.object(
                eval_model, "post_json", side_effect=post
            ), patch.object(eval_model.time, "perf_counter", side_effect=lambda: clock[0]):
                result = asyncio.run(evaluate())
                self.assertEqual(result["latency_ms"], 1000)
                self.assertEqual(result["error"] is None, valid)
                self.assertEqual(len(result["judge_scores"]), 3 if valid else 0)
                if not valid:
                    self.assertIn("judge-b", result["error"])
                    config = {"models": {"a": self.entry(0.8, 1.0)}}
                    self.assertEqual(eval_model.update_config_skills(config, [result]), [])

    def test_substituted_judge_invalidates_panel_without_penalizing_inference(self):
        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            served = "other" if model == "judge-b" else model
            body = {"choices": [{"message": {"content": '{"score": 0.9}'}, "finish_reason": "stop"}]}
            return 200, body, {"X-Router-Model": served}

        args = self.live_args()
        args.min_valid_judges = 2
        config = {"models": {"a": self.entry(0.8, 1.0)}}
        with patch.object(eval_model, "post_json", side_effect=post):
            row = asyncio.run(eval_model.evaluate_one(
                self.prompt(), "a", config, args, None, asyncio.Semaphore(1)
            ))
        self.assertIn("judge-b", row["error"])
        self.assertIsNone(row["quality"])
        self.assertEqual(eval_model.update_config_skills(config, [row]), [])
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["succeeded"], 1)
        self.assertEqual(summary["ungraded"], 1)
        self.assertEqual(summary["errors"], 1)
        self.assertIsNone(summary["mean_quality"])
        self.assertEqual([f["model"] for f in row["judge_failures"]], ["judge-b"])

    def test_judge_exception_text_is_not_in_the_report(self):
        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            if model == "judge-a":
                raise eval_model.RequestError("synthetic-private-diagnostic", 503)
            body = {"choices": [{"message": {"content": '{"score": 0.9}'}, "finish_reason": "stop"}]}
            return 200, body, {"X-Router-Model": model}

        with patch.object(eval_model, "post_json", side_effect=post):
            row = asyncio.run(eval_model.evaluate_one(
                self.prompt(), "a", {}, self.live_args(), None, asyncio.Semaphore(1)
            ))
        self.assertNotIn("synthetic-private-diagnostic", json.dumps(row))
        self.assertEqual(row["judge_failures"][0]["model"], "judge-a")

    def test_one_failed_judge_keeps_valid_scores_when_minimum_allows(self):
        scores = {"judge-a": 0.4, "judge-b": 0.6, "judge-c": 0.8}

        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            if model == "a":
                return 200, {
                    "model": "a",
                    "choices": [{"message": {"content": "answer"}}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 2},
                }, {"X-Router-Model": "a"}
            if model == self.failing_judge:
                raise eval_model.RequestError("judge unavailable", 503)
            return 200, {
                "choices": [
                    {
                        "message": {"content": json.dumps({"score": scores[model]})},
                        "finish_reason": "stop",
                    }
                ]
            }, {"X-Router-Model": model}

        for failing in ("judge-a", "judge-b", "judge-c"):
            with self.subTest(failing=failing):
                self.failing_judge = failing
                args = self.live_args()
                args.min_valid_judges = 2
                with patch.object(eval_model, "post_json", side_effect=post):
                    result = asyncio.run(
                        eval_model.evaluate_one(
                            self.prompt(), "a", {"models": {"a": self.entry(0.8, 1.0)}},
                            args, "secret", asyncio.Semaphore(1),
                        )
                    )
                remaining = [value for model, value in scores.items() if model != failing]
                self.assertIsNone(result["error"])
                self.assertEqual(result["status"], 200)
                self.assertTrue(result["graded"])
                self.assertEqual(result["quality"], statistics.median(remaining))
                self.assertEqual(sorted(result["judge_scores"]), sorted(remaining))
                self.assertEqual(
                    [failure["model"] for failure in result["judge_failures"]], [failing]
                )

    def test_judge_outage_below_minimum_is_ungraded_not_zero_or_error(self):
        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            if model == "a":
                return 200, {
                    "model": "a",
                    "choices": [{"message": {"content": "answer"}}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 2},
                }, {"X-Router-Model": "a"}
            if model == "judge-b":
                raise eval_model.RequestError("judge unavailable", 503)
            return 200, {
                "choices": [{"message": {"content": '{"score": 0.8}'}, "finish_reason": "stop"}]
            }, {"X-Router-Model": model}

        config = {"models": {"a": self.entry(0.8, 1.0)}}
        # An explicit minimum of three: one failed judge leaves the row ungraded.
        args = self.live_args()
        args.min_valid_judges = 3
        with patch.object(eval_model, "post_json", side_effect=post):
            result = asyncio.run(
                eval_model.evaluate_one(
                    self.prompt(), "a", config, args, "secret", asyncio.Semaphore(1)
                )
            )
        self.assertIsNone(result["error"])
        self.assertEqual(result["status"], 200)
        self.assertFalse(result["graded"])
        self.assertIsNone(result["quality"])
        self.assertEqual(len(result["judge_scores"]), 2)
        self.assertEqual(
            [failure["model"] for failure in result["judge_failures"]], ["judge-b"]
        )
        summary = eval_model.summarize_results([result], ["a"])["a"]
        self.assertEqual(summary["succeeded"], 1)
        self.assertEqual(summary["errors"], 0)
        self.assertEqual(summary["graded"], 0)
        self.assertEqual(summary["ungraded"], 1)
        self.assertIsNone(summary["mean_quality"])
        self.assertIsNone(summary["overall_win_rate"])
        self.assertIsNone(summary["quality_cost_score"])
        self.assertEqual(eval_model.update_config_skills(config, [result]), [])
        self.assertEqual(config["models"]["a"], self.entry(0.8, 1.0))

    def test_no_valid_judges_preserves_outcome_and_guards_promotion(self):
        def post(url, payload, api_key, timeout, headers):
            model = payload["model"]
            if model == "a":
                return 200, {
                    "model": "a",
                    "choices": [{"message": {"content": "answer"}}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 2},
                }, {"X-Router-Model": "a"}
            raise eval_model.RequestError("judge unavailable", 503)

        config = {"models": {"a": self.entry(0.8, 1.0)}}
        with patch.object(eval_model, "post_json", side_effect=post):
            result = asyncio.run(
                eval_model.evaluate_one(
                    self.prompt(), "a", config, self.live_args(), "secret", asyncio.Semaphore(1)
                )
            )
        self.assertIsNone(result["error"])
        self.assertEqual(result["status"], 200)
        self.assertIsNone(result["quality"])
        self.assertEqual(result["judge_scores"], [])
        self.assertEqual(eval_model.update_config_skills(config, [result]), [])
        self.assertEqual(config["models"]["a"], self.entry(0.8, 1.0))
        summaries = eval_model.summarize_results([result], ["a"])
        summaries[eval_model.AUTO_MODEL] = dict(summaries["a"], quality_cost_score=0.5)
        proof = eval_model.promotion_proof(summaries, ["a"], {"collapse_warning": False})
        self.assertFalse(proof["promotion_passed"])
        self.assertFalse(proof["beats_every_single_model"])

    def test_ungraded_rows_do_not_dilute_graded_quality(self):
        rows = [
            {"model": "a", "domain": "coding", "quality": 0.8, "error": None,
             "cost_usd": 0.1, "latency_ms": 1.0},
            {"model": "a", "domain": "coding", "quality": None, "error": None,
             "cost_usd": 0.1, "latency_ms": 1.0},
            {"model": "a", "domain": "coding", "quality": 0.0, "error": "upstream failed",
             "latency_ms": 1.0},
        ]
        summary = eval_model.summarize_results(rows, ["a"])["a"]
        self.assertEqual(summary["graded"], 1)
        self.assertEqual(summary["ungraded"], 1)
        self.assertEqual(summary["errors"], 1)
        self.assertEqual(summary["succeeded"], 2)
        self.assertAlmostEqual(summary["mean_quality"], 0.4)
        self.assertEqual(summary["skill_win_rates"], {"coding": 0.8})

    def test_min_valid_judges_configuration_is_validated(self):
        with tempfile.TemporaryDirectory() as directory:
            config = Path(directory) / "models.yaml"
            shutil.copyfile(REPO_ROOT / "config" / "nuri-models.yaml", config)
            for value in ("0", "1", "4"):
                with self.subTest(value=value), redirect_stderr(io.StringIO()), patch.object(
                    eval_model, "run_evaluation", side_effect=AssertionError("ran invalid minimum")
                ), self.assertRaises(SystemExit):
                    eval_model.main(
                        ["--all-enabled", "--dry-run", "--min-valid-judges", value]
                    )
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                result = eval_model.main(
                    ["--all-enabled", "--dry-run", "--limit", "3", "--min-valid-judges", "2"]
                )
            self.assertEqual(result, 0)
            report = json.loads(stdout.getvalue())
            self.assertEqual(report["min_valid_judges"], 2)
            payload = eval_model.load_config(config)
            payload["judge_min_valid"] = 2
            eval_model.write_config(config, payload)
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                result = eval_model.main(
                    ["--all-enabled", "--dry-run", "--limit", "3", "--config", str(config)]
                )
            self.assertEqual(result, 0)
            self.assertEqual(json.loads(stdout.getvalue())["min_valid_judges"], 2)

    def test_invalid_panel_stops_before_requests(self):
        for panel in (["a", "a", "b"], ["a", "b", "auto"], ["a", " ", "c"]):
            with self.subTest(panel=panel), redirect_stderr(io.StringIO()), patch.object(
                eval_model, "run_evaluation", side_effect=AssertionError("ran invalid panel")
            ), self.assertRaises(SystemExit):
                eval_model.main(["--all-enabled", "--dry-run", "--judge-models", *panel])

    def test_prompt_ids_are_unique_as_recorded_before_evaluation(self):
        with tempfile.TemporaryDirectory() as directory:
            prompts = Path(directory) / "prompts.jsonl"
            for ids in ((1, "1"), ("a", None), ("a", " ")):
                rows = [dict(self.prompt(), expected_tier="low", id=value) for value in ids]
                prompts.write_text("".join(json.dumps(row) + "\n" for row in rows))
                with self.subTest(ids=ids), redirect_stderr(io.StringIO()), patch.object(
                    eval_model, "run_evaluation", side_effect=AssertionError("accepted invalid IDs")
                ), self.assertRaises(SystemExit):
                    eval_model.main(["--all-enabled", "--dry-run", "--prompts", str(prompts)])

    def test_paired_results_match_prompt_ids_and_separate_incomplete_grades(self):
        def row(prompt, model, selected, score, error=None):
            return dict(id=prompt, model=model, selected_model=selected, quality=score, error=error)

        auto = eval_model.AUTO_MODEL
        rows = [
            row("p1", auto, "judge-a", 1.0), row("p2", auto, "b", 0.3),
            row("p3", auto, "b", 0.5), row("p4", auto, "b", 0.0, "judge failed"),
            row("p4", "a", "a", 0.6), row("p2", "a", "a", 0.4),
            row("p1", "a", "a", 0.3), row("p3", "a", "a", 0.5),
        ]
        comparison = eval_model.paired_quality(rows, ["a"], self.live_args().judge_models)["a"]
        self.assertEqual(comparison["auto_wins"], 1)
        self.assertEqual(comparison["ties"], 1)
        self.assertEqual(comparison["auto_losses"], 1)
        self.assertEqual(comparison["ungraded_pairs"], 1)
        self.assertEqual(comparison["judge_overlap_pairs"], 1)
        self.assertAlmostEqual(comparison["mean_auto_minus_pinned"], 0.2)

    def test_incomplete_measurement_cannot_claim_a_win(self):
        summaries = {
            eval_model.AUTO_MODEL: {"quality_cost_score": 0.8, "errors": 0},
            "a": {"quality_cost_score": 0.1, "errors": 1},
        }
        proof = eval_model.promotion_proof(summaries, ["a"], {"collapse_warning": False})
        self.assertFalse(proof["promotion_passed"])
        self.assertFalse(proof["beats_every_single_model"])

    def test_run_evaluation_prints_progress_to_stderr(self):
        async def evaluate(prompt, model, config, args, api_key, semaphore):
            return {
                "model": model,
                "domain": "general",
                "quality": 0.81,
                "cost_usd": 0.0012,
                "latency_ms": 1.0,
                "error": None,
            }

        stderr = io.StringIO()
        with patch.object(eval_model, "evaluate_one", new=evaluate):
            with redirect_stderr(stderr):
                asyncio.run(
                    eval_model.run_evaluation(
                        [self.prompt()],
                        ["a"],
                        {"models": {"a": self.entry(0.8, 1.0)}},
                        self.live_args(),
                        "secret",
                    )
                )
        self.assertEqual(
            stderr.getvalue(), "[eval] a: ok=1/1 qual=0.81 cost=$0.0012\n"
        )

    def test_near_tie_mock_router_uses_cheapest_model_inside_band(self):
        config = {
            "models": {
                "best": self.entry(0.90, 10.0),
                "near-cheap": self.entry(0.895, 1.0),
                "outside-cheapest": self.entry(0.85, 0.01),
            }
        }
        prompt = {
            "id": "p1",
            "category": "simple_qa",
            "target_difficulty": 0.5,
            "consecutive_tool_errors": 0,
            "messages": [{"role": "user", "content": "Explain a fact."}],
        }
        self.assertEqual(eval_model.choose_dry_run_model(config, prompt), "near-cheap")

    def test_anti_collapse_threshold_is_strict_and_zero_winners_drop(self):
        config = {"models": {"a": {"enabled": True}, "b": {"enabled": True}}}
        rows = [
            {"model": eval_model.AUTO_MODEL, "selected_model": "a" if i < 80 else "b"}
            for i in range(100)
        ]
        check = eval_model.anti_collapse_check(rows, config)
        self.assertEqual(check["route_share"], {"a": 0.8, "b": 0.2})
        self.assertFalse(check["collapse_warning"])
        rows.append({"model": eval_model.AUTO_MODEL, "selected_model": "a"})
        self.assertTrue(eval_model.anti_collapse_check(rows, config)["collapse_warning"])
        config["models"]["a"]["skills"] = {"overall_win_rate": 0.0}
        self.assertEqual(
            eval_model.anti_collapse_check(rows, config)["zero_winners_dropped"], ["a"]
        )

    def test_promotion_proof_requires_all_models_strict_wins_and_no_collapse(self):
        summaries = {
            eval_model.AUTO_MODEL: {"quality_cost_score": 0.8},
            "a": {"quality_cost_score": 0.7},
            "b": {"quality_cost_score": 0.6},
        }
        healthy = {"collapse_warning": False}
        proof = eval_model.promotion_proof(summaries, ["a", "b"], healthy)
        self.assertTrue(proof["beats_every_single_model"])
        self.assertTrue(proof["promotion_passed"])
        incomplete = eval_model.promotion_proof(summaries, ["a", "b", "c"], healthy)
        self.assertTrue(incomplete["beats_every_evaluated_model"])
        self.assertFalse(incomplete["beats_every_single_model"])
        collapsed = eval_model.promotion_proof(
            summaries, ["a", "b"], {"collapse_warning": True}
        )
        self.assertFalse(collapsed["promotion_passed"])
        summaries["a"]["quality_cost_score"] = 0.8
        self.assertFalse(
            eval_model.promotion_proof(summaries, ["a", "b"], healthy)[
                "beats_every_single_model"
            ]
        )

    def test_outages_reduce_total_success_but_not_learned_skill(self):
        rows = [
            {
                "model": "a",
                "domain": "coding",
                "quality": 1.0,
                "error": None,
                "answer_complete": True,
                "finish_reason": "stop",
                "cost_usd": 0.125,
                "latency_ms": 1.0,
            }
        ] + [
            {
                "model": "a",
                "domain": "coding",
                "quality": 0.0,
                "error": "connection failed",
                "answer_complete": True,
                "finish_reason": "stop",
                "latency_ms": 1.0,
            }
            for _ in range(3)
        ]
        summary = eval_model.summarize_results(rows, ["a"])["a"]
        self.assertEqual(summary["requests"], 4)
        self.assertEqual(summary["succeeded"], 1)
        self.assertEqual(summary["errors"], 3)
        self.assertEqual(summary["total_cost_usd"], 0.125)
        self.assertEqual(summary["overall_win_rate"], 0.25)
        self.assertEqual(summary["skill_win_rates"], {"coding": 1.0})
        config = {"models": {"a": self.entry(0.8, 1.0)}}
        self.assertEqual(eval_model.update_config_skills(config, rows), ["a"])
        self.assertEqual(config["models"]["a"]["capability"], 1.0)
        self.assertEqual(config["models"]["a"]["skills"]["coding"], 1.0)
        self.assertEqual(config["models"]["a"]["skills"]["overall_win_rate"], 1.0)

        rows[1]["error"] = None
        self.assertEqual(eval_model.update_config_skills(config, rows), ["a"])
        self.assertEqual(config["models"]["a"]["skills"]["coding"], 0.5)
        summary = eval_model.summarize_results(rows, ["a"])["a"]
        self.assertEqual(summary["skill_win_rates"], {"coding": 0.5})

    def test_ungraded_domains_retain_prior_skill(self):
        config = {"models": {"a": self.entry(0.8, 1.0)}}
        row = {
            "model": "a",
            "domain": "general",
            "latency_ms": 1.0,
            "answer_complete": True,
            "finish_reason": "stop",
        }
        rows = [dict(row, error="judge failed", quality=0.0), dict(row, quality=None)]
        self.assertEqual(eval_model.update_config_skills(config, rows), [])
        self.assertEqual(config["models"]["a"], self.entry(0.8, 1.0))

        rows.append(dict(row, domain="coding", quality=1.0))
        self.assertEqual(eval_model.update_config_skills(config, rows), ["a"])
        self.assertEqual(config["models"]["a"]["skills"]["general"], 0.8)
        summary = eval_model.summarize_results(rows, ["a"])["a"]
        self.assertEqual(summary["skill_win_rates"], {"coding": 1.0})

    def test_zero_judged_quality_is_calibrated_as_zero_winner(self):
        config = {"models": {"a": self.entry(0.8, 1.0)}}
        rows = [
            {
                "model": "a",
                "domain": "coding",
                "quality": 0.0,
                "error": None,
                "answer_complete": True,
                "finish_reason": "stop",
            }
        ]
        self.assertEqual(eval_model.update_config_skills(config, rows), ["a"])
        self.assertEqual(config["models"]["a"]["capability"], 0.0)
        self.assertEqual(
            config["models"]["a"]["skills"]["overall_win_rate"], 0.0
        )

    def test_median_judge_score_parser_is_bounded(self):
        self.assertEqual(eval_model._judge_score('{"score": 0.75}'), 0.75)
        self.assertEqual(eval_model._judge_score("1.0"), 1.0)
        for invalid in ("0.2 0.9", '{"score": 2}', "unscorable", '{"score": true}', 'score "score": 10'):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                eval_model._judge_score(invalid)

    def test_url_report_strips_credentials_and_query(self):
        self.assertEqual(
            eval_model._safe_url("https://user:secret@example.test/v1/chat?key=secret"),
            "https://example.test/v1/chat",
        )

    @staticmethod
    def prompt() -> dict:
        return {
            "id": "p1",
            "category": "simple_qa",
            "messages": [{"role": "user", "content": "Explain a fact."}],
        }

    @staticmethod
    def live_args() -> SimpleNamespace:
        return SimpleNamespace(
            dry_run=False,
            url="https://example.test/v1/chat/completions",
            timeout=1.0,
            concurrency=1,
            judge_models=["judge-a", "judge-b", "judge-c"],
        )

    @staticmethod
    def entry(skill: float, price: float) -> dict:
        return {
            "enabled": True,
            "provider": "openrouter",
            "capability": 0.5,
            "difficulty_center": 0.5,
            "input_usd": price,
            "output_usd": price,
            "skills": {"general": skill, "overall_win_rate": 0.5},
        }


class TerminationEvidenceTests(unittest.TestCase):
    """#421: HTTP 200 is not evidence of a complete answer or a valid grade.

    Two answers reached the 1,024 token limit and one judge returned empty
    content after 512 tokens, all with HTTP 200. The evaluator used to read
    answer text without checking finish_reason, so truncation was invisible
    and a single exhausted judge budget erased the whole row as an error.
    """

    _MISSING = object()

    @staticmethod
    def completion(content, finish_reason=_MISSING):
        choice = {"message": {"content": content}}
        if finish_reason is not TerminationEvidenceTests._MISSING:
            choice["finish_reason"] = finish_reason
        return {"choices": [choice], "usage": {"prompt_tokens": 11, "completion_tokens": 7}}

    @staticmethod
    def config():
        return {"models": {"a": EvalModelTests.entry(0.8, 1.0)}}

    def run_live(self, answer, judges, config=None):
        calls = []

        async def fake_post(url, payload, api_key, timeout, request_headers=None):
            calls.append(payload)
            identity = {"x-router-model": payload["model"]}
            if payload["max_tokens"] == 512:
                return 200, judges[payload["model"]], identity
            return 200, answer, identity

        with patch.object(eval_model, "_post", new=fake_post):
            row = asyncio.run(
                eval_model.evaluate_one(
                    EvalModelTests.prompt(),
                    "a",
                    config if config is not None else self.config(),
                    EvalModelTests.live_args(),
                    "secret",
                    asyncio.Semaphore(1),
                )
            )
        return row, calls

    @staticmethod
    def judges(first=0.4, second=0.6, third=0.8):
        return {
            "judge-a": TerminationEvidenceTests.completion(f'{{"score": {first}}}', "stop"),
            "judge-b": TerminationEvidenceTests.completion(f'{{"score": {second}}}', "stop"),
            "judge-c": TerminationEvidenceTests.completion(f'{{"score": {third}}}', "stop"),
        }

    @staticmethod
    def proof(summary):
        summaries = {eval_model.AUTO_MODEL: {"quality_cost_score": 2.0}, "a": summary}
        return eval_model.promotion_proof(summaries, ["a"], {"collapse_warning": False})

    def test_successful_completion_is_complete_evidence(self):
        row, calls = self.run_live(self.completion("full answer", "stop"), self.judges())
        self.assertIsNone(row["error"])
        self.assertEqual(row["finish_reason"], "stop")
        self.assertIs(row["answer_complete"], True)
        self.assertEqual(row["quality"], 0.6)
        self.assertEqual(row["judge_scores"], [0.4, 0.6, 0.8])
        self.assertEqual([v["failure"] for v in row["judge_results"]], [None, None, None])
        self.assertEqual(row["answer_input_tokens"], 11)
        self.assertEqual(row["answer_output_tokens"], 7)
        # The row total counts the answer call and the three judge calls.
        self.assertEqual(row["input_tokens"], 11 + 3 * 11)
        self.assertEqual(row["output_tokens"], 7 + 3 * 7)
        self.assertGreaterEqual(row["latency_ms"], 0.0)
        self.assertEqual(len(calls), 4)  # one answer plus three judges, never a retry
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["requests"], 1)
        self.assertEqual(summary["succeeded"], 1)
        self.assertEqual(summary["graded"], 1)
        self.assertEqual(summary["ungraded"], 0)
        self.assertEqual(summary["incomplete_answers"], 0)
        self.assertEqual(summary["missing_finish_metadata"], 0)
        self.assertEqual(summary["judge_failures"], 0)
        self.assertEqual(summary["mean_quality"], 0.6)
        proof = self.proof(summary)
        self.assertTrue(proof["complete_evidence"])
        self.assertTrue(proof["beats_every_single_model"])
        self.assertTrue(proof["promotion_passed"])
        self.assertEqual(eval_model.update_config_skills(self.config(), [row]), ["a"])

    def test_length_answer_is_visible_graded_and_blocks_promotion(self):
        row, calls = self.run_live(
            self.completion("partial answer", "length"), self.judges(0.8, 0.8, 0.8)
        )
        self.assertIsNone(row["error"])
        self.assertEqual(row["finish_reason"], "length")
        self.assertIs(row["answer_complete"], False)
        self.assertEqual(row["quality"], 0.8)  # the partial text is still measured
        self.assertEqual(row["answer_output_tokens"], 7)  # usage survives the flag
        self.assertEqual(len(calls), 4)
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["incomplete_answers"], 1)
        self.assertEqual(summary["missing_finish_metadata"], 0)
        self.assertEqual(summary["graded"], 1)
        self.assertEqual(summary["mean_quality"], 0.8)  # denominator keeps the row
        proof = self.proof(summary)
        self.assertTrue(proof["beats_every_single_model"])
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        self.assertIn("a", proof["incomplete_evidence"])
        # A truncated answer is measured, but it never teaches the pool config.
        self.assertEqual(eval_model.update_config_skills(self.config(), [row]), [])

    def test_missing_finish_metadata_is_visible_and_blocks_promotion(self):
        row, _ = self.run_live(self.completion("full answer"), self.judges(0.8, 0.8, 0.8))
        self.assertIsNone(row["error"])
        self.assertIsNone(row["finish_reason"])
        self.assertIs(row["answer_complete"], False)
        self.assertEqual(row["quality"], 0.8)
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["missing_finish_metadata"], 1)
        self.assertEqual(summary["incomplete_answers"], 0)
        self.assertEqual(summary["mean_quality"], 0.8)
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        self.assertEqual(eval_model.update_config_skills(self.config(), [row]), [])

    def test_empty_judge_output_at_budget_keeps_quorum_and_is_counted(self):
        judges = self.judges()
        judges["judge-b"] = self.completion("", "length")  # 512 tokens, no content
        row, calls = self.run_live(self.completion("full answer", "stop"), judges)
        self.assertIsNone(row["error"])
        self.assertEqual(row["judge_scores"], [0.4, 0.8])
        self.assertAlmostEqual(row["quality"], 0.6)  # median of the surviving quorum
        exhausted = [v for v in row["judge_results"] if v["model"] == "judge-b"][0]
        self.assertEqual(exhausted["failure"], "length")
        self.assertIsNone(exhausted["score"])
        self.assertEqual(exhausted["finish_reason"], "length")
        self.assertEqual(len(calls), 4)  # an exhausted budget is never retried
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["judge_failures"], 1)
        self.assertEqual(summary["graded"], 1)
        self.assertEqual(summary["ungraded"], 0)

    def test_missing_quorum_abstains_and_is_excluded_from_the_mean(self):
        # #206 supersedes #421's "stays in the denominator": an ungraded answer
        # is neither poor quality nor credit. It stays visible in `ungraded`
        # and blocks promotion, but it never lowers the mean.
        judges = self.judges()
        judges["judge-a"] = self.completion("", "length")
        judges["judge-b"] = self.completion("", "length")
        row, calls = self.run_live(self.completion("full answer", "stop"), judges)
        self.assertIsNone(row["error"])
        self.assertIs(row["answer_complete"], True)
        self.assertIsNone(row["quality"])  # abstain, never a fabricated zero grade
        self.assertEqual(row["judge_scores"], [0.8])
        self.assertEqual(len(calls), 4)
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["requests"], 1)
        self.assertEqual(summary["succeeded"], 1)
        self.assertEqual(summary["graded"], 0)
        self.assertEqual(summary["ungraded"], 1)
        self.assertEqual(summary["judge_failures"], 2)
        self.assertIsNone(summary["mean_quality"])  # no grade: no mean, not a zero
        self.assertIsNone(summary["overall_win_rate"])
        self.assertEqual(eval_model.update_config_skills(self.config(), [row]), [])
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])

    def test_judge_without_termination_metadata_fails_closed(self):
        # #421 review: a judge that returns a score but no finish_reason
        # claims nothing about its own termination. The answer side already
        # failed closed on that; the judge side must fail closed too, so no
        # score is trusted and the row never earns a promotion.
        judges = {
            model: self.completion('{"score": 0.9}')
            for model in ("judge-a", "judge-b", "judge-c")
        }
        row, calls = self.run_live(self.completion("full answer", "stop"), judges)
        self.assertIsNone(row["error"])
        self.assertEqual(row["judge_scores"], [])
        self.assertIsNone(row["quality"])
        self.assertEqual(
            [v["failure"] for v in row["judge_results"]], ["missing_metadata"] * 3
        )
        self.assertEqual([v["score"] for v in row["judge_results"]], [None] * 3)
        self.assertEqual(len(calls), 4)  # never retried
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["judge_failures"], 3)
        self.assertEqual(summary["graded"], 0)
        self.assertEqual(summary["ungraded"], 1)
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        self.assertEqual(eval_model.update_config_skills(self.config(), [row]), [])

    def test_judge_with_a_non_stop_reason_is_a_judge_failure(self):
        # #421 review: a judge that stopped for another reason (a content
        # filter, a tool call) is not a trusted grade either.
        judges = self.judges(0.8, 0.8, 0.8)
        judges["judge-a"] = self.completion('{"score": 0.9}', "content_filter")
        row, _ = self.run_live(self.completion("full answer", "stop"), judges)
        self.assertIsNone(row["error"])
        self.assertEqual(row["judge_scores"], [0.8, 0.8])
        failed = [v for v in row["judge_results"] if v["model"] == "judge-a"][0]
        self.assertEqual(failed["failure"], "content_filter")
        self.assertIsNone(failed["score"])

    def test_legacy_rows_without_completion_metadata_never_promote(self):
        # #421 review: a replay row that omits answer_complete and
        # finish_reason makes no claim about termination. It stays measured,
        # but it never promotes, never teaches the pool config and never
        # verifies a lifecycle.
        legacy = {
            "model": "a",
            "domain": "coding",
            "quality": 0.9,
            "error": None,
            "input_tokens": 11,
            "output_tokens": 7,
            "cost_usd": 0.001,
            "latency_ms": 1.0,
        }
        summary = eval_model.summarize_results([legacy], ["a"])["a"]
        self.assertEqual(summary["unclaimed_termination"], 1)
        self.assertEqual(summary["incomplete_answers"], 0)
        self.assertEqual(summary["missing_finish_metadata"], 0)
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        self.assertIn("a", proof["incomplete_evidence"])
        config = self.config()
        self.assertEqual(eval_model.update_config_skills(config, [legacy]), [])
        self.assertNotIn("coding", config["models"]["a"]["skills"])
        self.assertEqual(config["models"]["a"]["capability"], 0.5)
        # An explicit null is the same claim: no claim at all.
        explicit_null = dict(legacy, answer_complete=None, finish_reason=None)
        summary = eval_model.summarize_results([explicit_null], ["a"])["a"]
        self.assertEqual(summary["unclaimed_termination"], 1)
        self.assertFalse(self.proof(summary)["complete_evidence"])
        self.assertEqual(
            eval_model.update_config_skills(self.config(), [explicit_null]), []
        )
        # A row that claims completion explicitly still promotes.
        claimed = dict(legacy, answer_complete=True, finish_reason="stop")
        summary = eval_model.summarize_results([claimed], ["a"])["a"]
        self.assertEqual(summary["unclaimed_termination"], 0)
        self.assertTrue(self.proof(summary)["complete_evidence"])
        self.assertEqual(eval_model.update_config_skills(self.config(), [claimed]), ["a"])

    def test_empty_content_keeps_the_usage_and_cost_of_the_served_response(self):
        # #421 review: HTTP 200 with no text still spent its tokens. The
        # error row keeps the response usage and its cost instead of
        # reporting a free request.
        row, calls = self.run_live(self.completion("", "stop"), self.judges())
        self.assertIsNotNone(row["error"])
        self.assertEqual(row["status"], 200)
        self.assertEqual(row["answer_input_tokens"], 11)
        self.assertEqual(row["answer_output_tokens"], 7)
        self.assertEqual(row["input_tokens"], 11)
        self.assertEqual(row["output_tokens"], 7)
        self.assertAlmostEqual(row["answer_cost_usd"], 18e-6)
        self.assertAlmostEqual(row["cost_usd"], 18e-6)
        self.assertEqual(row["judge_cost_usd"], 0.0)
        self.assertEqual(len(calls), 1)  # no judge ran without an answer

    def test_judge_calls_are_costed_and_counted(self):
        # #421 review: four calls (one answer, three judges) and four
        # costed. The judge spend is part of the row, not a hidden cost.
        config = {
            "models": dict(
                {"a": EvalModelTests.entry(0.8, 1.0)},
                **{
                    model: EvalModelTests.entry(0.8, 1.0)
                    for model in ("judge-a", "judge-b", "judge-c")
                },
            )
        }
        row, calls = self.run_live(
            self.completion("full answer", "stop"), self.judges(), config=config
        )
        self.assertEqual(len(calls), 4)
        self.assertEqual(row["answer_input_tokens"], 11)
        self.assertEqual(row["answer_output_tokens"], 7)
        self.assertAlmostEqual(row["answer_cost_usd"], 18e-6)
        self.assertEqual(row["judge_input_tokens"], 33)
        self.assertEqual(row["judge_output_tokens"], 21)
        self.assertAlmostEqual(row["judge_cost_usd"], 54e-6)
        self.assertEqual(row["input_tokens"], 44)
        self.assertEqual(row["output_tokens"], 28)
        self.assertAlmostEqual(row["cost_usd"], 72e-6)
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["judge_calls"], 3)
        self.assertEqual(summary["total_calls"], 4)
        self.assertAlmostEqual(summary["judge_cost_usd"], 54e-6)
        self.assertAlmostEqual(summary["total_cost_usd"], 72e-6)

    def test_mixed_judge_row_keeps_quorum_but_never_promotes_or_teaches(self):
        # #421 re-review: two good judges and one exhausted judge still form
        # a quorum, so the row keeps its median grade in the report. The
        # failed judge is incomplete evidence all the same: it can never
        # promote and never teach the pool config.
        judges = self.judges()
        judges["judge-b"] = self.completion("", "length")
        row, _ = self.run_live(self.completion("full answer", "stop"), judges)
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["judge_failures"], 1)
        self.assertEqual(summary["graded"], 1)
        self.assertEqual(summary["ungraded"], 0)
        proof = self.proof(summary)
        self.assertTrue(proof["beats_every_single_model"])
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        self.assertEqual(proof["incomplete_evidence"]["a"]["judge_failures"], 1)
        config = self.config()
        self.assertEqual(eval_model.update_config_skills(config, [row]), [])
        self.assertEqual(config["models"]["a"], EvalModelTests.entry(0.8, 1.0))

    def test_error_rows_block_promotion_even_when_the_score_wins(self):
        # #421 re-review: a run with request errors is incomplete evidence.
        # The successful rows may outscore every peer, but an errored request
        # never promotes, whether it failed before a response or served an
        # HTTP 200 with no content.
        good, _ = self.run_live(self.completion("full answer", "stop"), self.judges())
        empty, _ = self.run_live(self.completion("", "stop"), self.judges())
        self.assertEqual(empty["status"], 200)
        self.assertIsNotNone(empty["error"])
        for rows in ([empty], [good, empty]):
            with self.subTest(rows=len(rows)):
                summary = eval_model.summarize_results(rows, ["a"])["a"]
                self.assertEqual(summary["errors"], 1)
                proof = self.proof(summary)
                self.assertFalse(proof["complete_evidence"])
                self.assertFalse(proof["promotion_passed"])
                self.assertEqual(proof["incomplete_evidence"]["a"]["errors"], 1)
        # A request that never reached a response is the same refusal, with
        # or without termination metadata on the error row.
        for metadata in (
            {},
            {"answer_complete": None, "finish_reason": None},
            {"answer_complete": True, "finish_reason": "stop"},
        ):
            with self.subTest(metadata=metadata):
                failed = dict(good, error="connection failed", quality=0.0, **metadata)
                summary = eval_model.summarize_results([good, failed], ["a"])["a"]
                self.assertEqual(summary["errors"], 1)
                proof = self.proof(summary)
                self.assertFalse(proof["complete_evidence"])
                self.assertFalse(proof["promotion_passed"])

    def test_partial_completion_metadata_claims_nothing(self):
        # #421 re-review: answer_complete=True without a finish_reason is a
        # partial claim, not evidence. It must fail closed exactly like the
        # lifecycle's row_claims_complete_answer: no promotion, no teaching.
        partial = {
            "model": "a",
            "domain": "coding",
            "quality": 0.9,
            "error": None,
            "answer_complete": True,
            "latency_ms": 1.0,
        }
        self.assertNotEqual(eval_model.termination_state(partial), "complete")
        self.assertFalse(eval_model.claims_complete_answer(partial))
        summary = eval_model.summarize_results([partial], ["a"])["a"]
        self.assertEqual(summary["missing_finish_metadata"], 1)
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertFalse(proof["promotion_passed"])
        config = self.config()
        self.assertEqual(eval_model.update_config_skills(config, [partial]), [])
        self.assertEqual(config["models"]["a"], EvalModelTests.entry(0.8, 1.0))
        # An explicit null reason is the same partial claim; naming an
        # accepted stop reason is what makes the claim complete.
        self.assertFalse(
            eval_model.claims_complete_answer(dict(partial, finish_reason=None))
        )
        self.assertTrue(
            eval_model.claims_complete_answer(dict(partial, finish_reason="stop"))
        )

    def test_dry_run_rows_are_complete_evidence(self):
        args = SimpleNamespace(dry_run=True, judge_models=list(eval_model.DEFAULT_JUDGE_MODELS))
        row = asyncio.run(
            eval_model.evaluate_one(
                EvalModelTests.prompt(), "a", self.config(), args, None, asyncio.Semaphore(1)
            )
        )
        self.assertEqual(row["finish_reason"], "stop")
        self.assertIs(row["answer_complete"], True)
        self.assertEqual(
            [verdict["score"] for verdict in row["judge_results"]], row["judge_scores"]
        )
        self.assertEqual(
            [verdict["model"] for verdict in row["judge_results"]], args.judge_models
        )
        summary = eval_model.summarize_results([row], ["a"])["a"]
        self.assertEqual(summary["incomplete_answers"], 0)
        self.assertEqual(summary["missing_finish_metadata"], 0)
        self.assertEqual(summary["judge_failures"], 0)
        self.assertEqual(summary["ungraded"], 0)

    def test_non_list_judge_results_fail_closed_in_the_report(self):
        # #421 final review: a present judge_results that is not a list is a
        # malformed verdict record. It fails closed as a judge failure in
        # the summary instead of crashing the report, and it never promotes
        # or teaches the pool config. An absent or explicit null record
        # still makes no judge claim (older replays).
        base = {
            "model": "a",
            "domain": "coding",
            "quality": 0.9,
            "error": None,
            "finish_reason": "stop",
            "answer_complete": True,
            "input_tokens": 11,
            "output_tokens": 7,
            "cost_usd": 0.001,
            "latency_ms": 1.0,
        }
        for malformed in ({"failure": None}, "length", 3, True):
            with self.subTest(judge_results=malformed):
                row = dict(base, judge_results=malformed)
                self.assertTrue(eval_model._judge_failed(row))
                summary = eval_model.summarize_results([row], ["a"])["a"]
                self.assertEqual(summary["judge_failures"], 1)
                proof = self.proof(summary)
                self.assertFalse(proof["complete_evidence"])
                self.assertFalse(proof["promotion_passed"])
                self.assertEqual(
                    proof["incomplete_evidence"]["a"]["judge_failures"], 1
                )
                config = self.config()
                self.assertEqual(eval_model.update_config_skills(config, [row]), [])
        for absent in ({}, {"judge_results": None}):
            with self.subTest(judge_results=absent):
                row = dict(base, **absent)
                self.assertFalse(eval_model._judge_failed(row))
                summary = eval_model.summarize_results([row], ["a"])["a"]
                self.assertEqual(summary["judge_failures"], 0)
                self.assertTrue(self.proof(summary)["complete_evidence"])

    def test_promotion_proof_requires_exact_int_evidence_counters(self):
        # #421 final review: evidence counters must be exact ints. A
        # fractional value like 0.9 was truncated to 0 by int(), hiding
        # incomplete evidence and promoting a run that must fail closed.
        # Booleans are not counters either.
        fields = (
            "errors",
            "ungraded",
            "judge_failures",
            "incomplete_answers",
            "missing_finish_metadata",
            "unclaimed_termination",
        )
        healthy = {field: 0 for field in fields}
        healthy["quality_cost_score"] = 0.7
        self.assertTrue(self.proof(healthy)["complete_evidence"])
        for field in fields:
            for bad in (0.9, 1.5, "1", True):
                with self.subTest(field=field, value=bad):
                    summary = dict(healthy)
                    summary[field] = bad
                    proof = self.proof(summary)
                    self.assertFalse(proof["complete_evidence"])
                    self.assertFalse(proof["promotion_passed"])
                    self.assertIn(field, proof["incomplete_evidence"]["a"])
        # An exact int counter still blocks promotion with its own value.
        summary = dict(healthy, errors=2)
        proof = self.proof(summary)
        self.assertFalse(proof["complete_evidence"])
        self.assertEqual(proof["incomplete_evidence"]["a"]["errors"], 2)
        # An absent or explicit null counter makes no claim (older
        # summaries); it is not a malformed count.
        self.assertTrue(self.proof({"quality_cost_score": 0.7})["complete_evidence"])
        self.assertTrue(
            self.proof(dict(healthy, errors=None))["complete_evidence"]
        )


class CoverageSampleTests(unittest.TestCase):
    """The lifecycle measurement sample (#384): every domain and band planned.

    Before this class, ``balanced_sample`` on the frozen holdout at ``--limit
    12`` planned 8 easy, 0 mid and 4 hard prompts (coding 6, reasoning 4,
    general 2, tools 0), so #455 could never support the mid band of a newly
    measured model.
    """

    @classmethod
    def setUpClass(cls):
        cls.holdout = eval_model.load_prompts(eval_model.DEFAULT_PROMPTS)

    @staticmethod
    def counts(selected):
        return (
            Counter(eval_model.difficulty_band(p["target_difficulty"]) for p in selected),
            Counter(eval_model.prompt_domain(p) for p in selected),
        )

    def test_real_holdout_plans_every_domain_and_every_band_at_limit_12(self):
        selected, plan = eval_model.coverage_sample(self.holdout, 12)
        bands, domains = self.counts(selected)
        self.assertEqual(12, len(selected))
        self.assertEqual(12, len({p["id"] for p in selected}), "no duplicate prompt")
        self.assertEqual({"coding": 3, "reasoning": 3, "tools": 3, "general": 3}, dict(domains))
        self.assertGreaterEqual(bands["easy"], 2)
        self.assertGreaterEqual(bands["mid"], 2)
        self.assertGreaterEqual(bands["hard"], 2)
        self.assertEqual([], plan["shortfalls"])
        self.assertTrue(plan["complete"])
        self.assertEqual([p["id"] for p in selected], plan["selected_ids"])
        self.assertEqual(
            {band: plan["planned"]["bands"][band]["selected"] for band in eval_model.BAND_ORDER},
            dict(bands),
        )
        self.assertEqual(
            {domain: plan["planned"]["domains"][domain]["selected"] for domain in eval_model.DOMAINS},
            dict(domains),
        )
        # The legacy tier round-robin is pinned as the baseline it replaces.
        legacy_bands, legacy_domains = self.counts(balanced_sample(self.holdout, 12))
        self.assertEqual({"easy": 8, "hard": 4}, dict(legacy_bands))
        self.assertNotIn("tools", legacy_domains)

    def test_real_limit_twelve_sample_is_not_easy_biased(self):
        # A lowest-id tiebreak used to fill each band with its easiest prompts,
        # which made an equally graded sample centre on easy and misreport a
        # model's difficulty centre. Uniform grades must now land near the
        # balanced full-band centre (the equal-weight mean of the holdout band
        # means), within 0.04.
        selected, plan = eval_model.coverage_sample(self.holdout, 12)
        self.assertEqual([], plan["shortfalls"])
        band_means = []
        for band in eval_model.BAND_ORDER:
            values = [p["target_difficulty"] for p in selected if eval_model.difficulty_band(p["target_difficulty"]) == band]
            band_means.append(sum(values) / len(values))
        observed = sum(band_means) / len(band_means)
        expected = sum(
            statistics.fmean(
                p["target_difficulty"]
                for p in self.holdout
                if eval_model.difficulty_band(p["target_difficulty"]) == band
            )
            for band in eval_model.BAND_ORDER
        ) / len(eval_model.BAND_ORDER)
        self.assertLessEqual(abs(observed - expected), 0.04, (observed, expected))

    def test_plan_is_stable_across_repeats_and_input_order(self):
        first, plan = eval_model.coverage_sample(self.holdout, 12)
        ids = [p["id"] for p in first]
        for _ in range(5):
            again, again_plan = eval_model.coverage_sample(self.holdout, 12)
            self.assertEqual(ids, [p["id"] for p in again])
            self.assertEqual(plan, again_plan)
        shuffled, _ = eval_model.coverage_sample(list(reversed(self.holdout)), 12)
        self.assertEqual(ids, [p["id"] for p in shuffled])

    def test_limit_caps_the_sample_without_duplicates(self):
        for limit in (1, 2, 3, 5, 6, 11, 13, 299, 300, 301):
            with self.subTest(limit=limit):
                selected, plan = eval_model.coverage_sample(self.holdout, limit)
                self.assertEqual(min(limit, 300), len(selected))
                self.assertEqual(len(selected), len({p["id"] for p in selected}))
                self.assertLessEqual(len(selected), limit)
                self.assertEqual(limit, plan["limit"])
                self.assertEqual(len(plan["selected_ids"]), len(selected))

    def test_partial_fixture_reports_shortfalls_instead_of_inventing_coverage(self):
        def prompt(index, category, difficulty):
            return {
                "id": "p-%02d" % index,
                "category": category,
                "target_difficulty": difficulty,
                "messages": [{"role": "user", "content": "q"}],
            }

        only_easy = [prompt(i, "simple_qa", 0.1) for i in range(5)]
        selected, plan = eval_model.coverage_sample(only_easy, 6)
        self.assertEqual(5, len(selected))
        self.assertEqual(
            [
                "band mid: planned 0 of minimum 2",
                "band hard: planned 0 of minimum 2",
                "domain coding: planned 0 of target 2",
                "domain reasoning: planned 0 of target 2",
                "domain tools: planned 0 of target 1",
            ],
            plan["shortfalls"],
        )
        self.assertFalse(plan["complete"])
        self.assertEqual(1, plan["planned"]["domains"]["general"]["target"])
        self.assertEqual(5, plan["planned"]["domains"]["general"]["selected"])
        self.assertEqual(5, plan["planned"]["bands"]["easy"]["selected"])

        unlabelled = prompt(9, "simple_qa", "n/a")
        no_tools = only_easy + [prompt(i, "bug_fix", 0.5) for i in (5, 6)] + [unlabelled]
        selected, plan = eval_model.coverage_sample(no_tools, 6)
        self.assertEqual(6, len(selected))
        self.assertEqual(
            ["band hard: planned 0 of minimum 2", "domain reasoning: planned 0 of target 2", "domain tools: planned 0 of target 1"],
            plan["shortfalls"],
        )
        self.assertEqual(0, plan["planned"]["bands"]["hard"]["selected"])
        self.assertEqual(2, plan["planned"]["bands"]["mid"]["selected"])
        self.assertEqual(1, plan["unlabelled"])
        # An unlabelled prompt is never planned as band support; it only fills
        # the budget once every labelled prompt has been considered.
        self.assertNotIn("p-09", plan["selected_ids"])

    def test_limit_four_covers_every_domain_and_reports_the_band_shortfall(self):
        selected, plan = eval_model.coverage_sample(self.holdout, 4)
        self.assertEqual(4, len(selected))
        self.assertEqual(4, len({p["id"] for p in selected}))
        domains, bands = Counter(), Counter()
        for prompt in selected:
            domains[eval_model.prompt_domain(prompt)] += 1
            bands[eval_model.difficulty_band(prompt["target_difficulty"])] += 1
        # Every domain gets one prompt; the scarce hard band gets the spare one.
        self.assertEqual({"coding": 1, "reasoning": 1, "tools": 1, "general": 1}, dict(domains))
        self.assertEqual({"easy": 1, "mid": 1, "hard": 2}, dict(bands))
        # The real requirement stays two per band; four prompts cannot meet it.
        for band in eval_model.BAND_ORDER:
            self.assertEqual(eval_model.MIN_BAND_SAMPLES, plan["planned"]["bands"][band]["minimum"])
        self.assertEqual(
            ["band easy: planned 1 of minimum 2", "band mid: planned 1 of minimum 2"],
            plan["shortfalls"],
        )
        self.assertFalse(plan["complete"])
        # The plan reports its own ids in fill order and never repeats one.
        self.assertEqual(plan["selected_ids"], [p["id"] for p in selected])
        self.assertEqual(4, len(set(plan["selected_ids"])))

    def test_limit_six_fills_every_band_and_every_domain_before_the_domain_remainder(self):
        # Two per band and all four domains are feasible at limit 6 on the real
        # holdout (2 easy, 2 mid, 2 hard across coding, general, reasoning and
        # tools); band coverage wins over the domain remainder target.
        selected, plan = eval_model.coverage_sample(self.holdout, 6)
        self.assertEqual(6, len(selected))
        self.assertEqual(6, len({p["id"] for p in selected}))
        bands, domains = self.counts(selected)
        self.assertEqual({"easy": 2, "mid": 2, "hard": 2}, dict(bands))
        self.assertEqual(4, len(domains))
        self.assertTrue(all(count >= 1 for count in domains.values()), dict(domains))
        self.assertEqual(2, plan["planned"]["bands"]["easy"]["selected"])
        self.assertEqual(2, plan["planned"]["bands"]["mid"]["selected"])
        self.assertEqual(2, plan["planned"]["bands"]["hard"]["selected"])
        # Every band requirement is met; band coverage outranks the per-domain
        # remainder target, so any shortfall left is a domain remainder and is
        # reported as one, never hidden.
        self.assertEqual([], [line for line in plan["shortfalls"] if line.startswith("band ")])
        for line in plan["shortfalls"]:
            self.assertTrue(line.startswith("domain "), line)

    def test_huge_int_difficulty_is_unlabelled_and_never_crashes(self):
        # A huge int used to raise OverflowError inside math.isfinite before the
        # numeric bounds were checked; bounds now come first, so it is simply
        # unlabelled (out of [0, 1]).
        rows = [
            {
                "id": "huge",
                "category": "bug_fix",
                "target_difficulty": 10**400,
                "messages": [{"role": "user", "content": "q"}],
            },
            {
                "id": "easy-1",
                "category": "simple_qa",
                "target_difficulty": 0.1,
                "messages": [{"role": "user", "content": "q"}],
            },
            {
                "id": "mid-1",
                "category": "bug_fix",
                "target_difficulty": 0.5,
                "messages": [{"role": "user", "content": "q"}],
            },
            {
                "id": "hard-1",
                "category": "security_audit",
                "target_difficulty": 0.9,
                "messages": [{"role": "user", "content": "q"}],
            },
        ]
        selected, plan = eval_model.coverage_sample(rows, 3)
        self.assertEqual(3, len(selected))
        self.assertEqual(1, plan["unlabelled"])
        # The huge-int row is unlabelled, so it defers past every labelled row.
        self.assertNotIn("huge", [p["id"] for p in selected])
        self.assertEqual(3, sum(cell["available"] for cell in plan["planned"]["bands"].values()))
        # It is reported as unlabelled and never as band support.
        self.assertEqual(1, plan["planned"]["bands"]["easy"]["selected"])
        self.assertEqual(1, plan["planned"]["bands"]["mid"]["selected"])
        self.assertEqual(1, plan["planned"]["bands"]["hard"]["selected"])
        self.assertFalse(plan["complete"])
        # It is still selectable once the labelled rows are spent.
        selected, plan = eval_model.coverage_sample(rows, 4)
        self.assertEqual(4, len(selected))
        self.assertIn("huge", [p["id"] for p in selected])

    def test_every_limit_from_four_covers_all_four_domains(self):
        for limit in range(4, 13):
            with self.subTest(limit=limit):
                selected, plan = eval_model.coverage_sample(self.holdout, limit)
                self.assertEqual(limit, len(selected))
                self.assertEqual(limit, len({p["id"] for p in selected}))
                domains = Counter(eval_model.prompt_domain(p) for p in selected)
                self.assertEqual(4, len(domains), dict(domains))
                self.assertTrue(all(count >= 1 for count in domains.values()))
                for band in eval_model.BAND_ORDER:
                    cell = plan["planned"]["bands"][band]
                    self.assertEqual(2, cell["minimum"])
                    self.assertEqual(
                        cell["selected"] >= 2,
                        "band %s: planned %d of minimum 2" % (band, cell["selected"]) not in plan["shortfalls"],
                    )
                bands = Counter(eval_model.difficulty_band(p["target_difficulty"]) for p in selected)
                self.assertTrue(all(bands[band] >= 1 for band in eval_model.BAND_ORDER), dict(bands))

    def test_tiny_limits_report_the_real_band_requirement(self):
        for limit in (1, 2, 3, 5):
            with self.subTest(limit=limit):
                selected, plan = eval_model.coverage_sample(self.holdout, limit)
                self.assertEqual(limit, len(selected))
                self.assertEqual(limit, len({p["id"] for p in selected}))
                bands = Counter(eval_model.difficulty_band(p["target_difficulty"]) for p in selected)
                for band in eval_model.BAND_ORDER:
                    cell = plan["planned"]["bands"][band]
                    self.assertEqual(2, cell["minimum"], "the band requirement never shrinks with the limit")
                    self.assertEqual(bands[band], cell["selected"])
                    expected = (
                        ["band %s: planned %d of minimum 2" % (band, bands[band])]
                        if bands[band] < 2
                        else []
                    )
                    self.assertEqual(expected, [line for line in plan["shortfalls"] if line.startswith("band %s:" % band)])
                self.assertFalse(plan["complete"], "a tiny budget cannot complete every band")
                self.assertTrue(any(line.startswith("band ") for line in plan["shortfalls"]))
                # A tiny budget must not spend itself on easy prompts alone;
                # only a single-prompt budget can hold a single band.
                self.assertEqual(1 if limit == 1 else len(bands), len(bands))
                if limit > 1:
                    self.assertGreater(len(bands), 1, dict(bands))

    def test_two_unlabelled_rows_are_never_complete_coverage(self):
        rows = [
            {"id": "u-1", "category": "simple_qa", "messages": [{"role": "user", "content": "q"}]},
            {"id": "u-2", "category": "simple_qa", "messages": [{"role": "user", "content": "q"}]},
        ]
        selected, plan = eval_model.coverage_sample(rows, 2)
        self.assertEqual(2, len(selected))
        self.assertEqual(2, plan["unlabelled"])
        self.assertFalse(plan["complete"])
        for band in eval_model.BAND_ORDER:
            self.assertEqual(2, plan["planned"]["bands"][band]["minimum"])
            self.assertEqual(0, plan["planned"]["bands"][band]["selected"])
            self.assertIn("band %s: planned 0 of minimum 2" % band, plan["shortfalls"])

    def test_conflicting_duplicate_ids_are_rejected_not_resolved_by_order(self):
        def row(difficulty, content="q"):
            return {
                "id": "dup-1",
                "category": "bug_fix",
                "target_difficulty": difficulty,
                "messages": [{"role": "user", "content": content}],
            }

        conflicting = [row(0.1), row(0.9)]
        for rows in (conflicting, list(reversed(conflicting))):
            with self.assertRaises(ValueError) as caught:
                eval_model.coverage_sample(rows, 1)
            self.assertIn("conflicting duplicate prompt id", str(caught.exception))
            self.assertIn("dup-1", str(caught.exception))

        identical = [row(0.5), row(0.5)]
        selected, plan = eval_model.coverage_sample(identical, 2)
        self.assertEqual(1, len(selected))
        self.assertEqual(["dup-1"], plan["selected_ids"])

        missing = [{"category": "bug_fix", "target_difficulty": 0.5, "messages": []}]
        with self.assertRaises(ValueError):
            eval_model.coverage_sample(missing, 1)

    def test_unlabelled_defers_globally_past_every_labelled_option(self):
        # 16 coding easy labelled rows plus one unlabelled general row: the
        # unlabelled row must not be picked to serve the general domain's
        # shortfall, because labelled options still exist in another domain.
        def labelled(index):
            return {
                "id": "lab-%02d" % index,
                "category": "bug_fix",
                "target_difficulty": 0.1,
                "messages": [{"role": "user", "content": "q"}],
            }

        rows = [labelled(i) for i in range(16)]
        rows.append(
            {
                "id": "aaa-unlabelled-general",
                "category": "simple_qa",
                "messages": [{"role": "user", "content": "q"}],
            }
        )
        selected, plan = eval_model.coverage_sample(rows, 16)
        ids = [p["id"] for p in selected]
        self.assertEqual(16, len(ids))
        self.assertNotIn("aaa-unlabelled-general", ids)
        self.assertEqual(sorted("lab-%02d" % i for i in range(16)), sorted(ids))
        self.assertEqual(1, plan["unlabelled"])
        # The general domain is honestly reported as short of its target.
        self.assertIn("domain general: planned 0 of target 4", plan["shortfalls"])
        self.assertFalse(plan["complete"])

    def test_unlabelled_prompts_never_outrank_labelled_ones(self):
        def labelled(index, difficulty):
            return {
                "id": "lab-%02d" % index,
                "category": "bug_fix",
                "target_difficulty": difficulty,
                "messages": [{"role": "user", "content": "q"}],
            }

        rows = [labelled(i, 0.1) for i in range(4)] + [labelled(i, 0.5) for i in range(4, 8)]
        rows.append(
            {
                "id": "aaa-unlabelled",
                "category": "fresh_category",
                "messages": [{"role": "user", "content": "q"}],
            }
        )
        labelled_ids = sorted("lab-%02d" % i for i in range(8))
        # A budget that fits every labelled row never spends it on the
        # unlabelled one, whatever domain the unlabelled row would serve.
        selected, plan = eval_model.coverage_sample(rows, 8)
        self.assertEqual(labelled_ids, sorted(p["id"] for p in selected))
        self.assertNotIn("aaa-unlabelled", [p["id"] for p in selected])
        self.assertEqual(1, plan["unlabelled"])
        self.assertFalse(plan["complete"], "the hard band is unlabelled and missing")
        # Only once every labelled row is spent does the unlabelled row fill.
        selected, plan = eval_model.coverage_sample(rows, 9)
        self.assertEqual(9, len(selected))
        self.assertIn("aaa-unlabelled", [p["id"] for p in selected])
        self.assertEqual(
            8,
            sum(cell["selected"] for cell in plan["planned"]["bands"].values()),
            "an unlabelled row never stands for a band",
        )

    @staticmethod
    def dry_run(extra):
        model = eval_model.enabled_models(eval_model.load_config(REPO_ROOT / "config" / "nuri-models.yaml"))[0]
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "report.json"
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                result = eval_model.main(
                    [
                        "--model",
                        model,
                        "--config",
                        str(REPO_ROOT / "config" / "nuri-models.yaml"),
                        "--prompts",
                        str(eval_model.DEFAULT_PROMPTS),
                        "--dry-run",
                        "--limit",
                        "12",
                        "--output",
                        str(output),
                    ]
                    + extra
                )
            report = json.loads(output.read_text(encoding="utf-8"))
        return model, result, report

    def test_dry_run_coverage_report_lists_the_plan_separately_from_grades(self):
        with patch.object(eval_model, "post_json", side_effect=AssertionError("network used")):
            model, result, report = self.dry_run(["--sample", "coverage"])
        self.assertEqual(0, result)
        sampling = report["sampling"]
        self.assertEqual("coverage", sampling["mode"])
        self.assertEqual(12, sampling["limit"])
        self.assertEqual(12, len(sampling["selected_ids"]))
        self.assertEqual(
            sorted(row["id"] for row in report["results"] if row["model"] == model),
            sorted(sampling["selected_ids"]),
        )
        self.assertEqual(
            {domain: 3 for domain in eval_model.DOMAINS},
            {domain: cell["selected"] for domain, cell in sampling["planned"]["domains"].items()},
        )
        self.assertTrue(all(cell["selected"] >= 2 for cell in sampling["planned"]["bands"].values()))
        self.assertEqual([], sampling["shortfalls"])
        self.assertIn("not graded", sampling["note"])
        self.assertNotIn("graded_support", sampling)
        text = json.dumps(sampling)
        for prompt in self.holdout:
            for message in prompt["messages"]:
                self.assertNotIn(str(message["content"])[:40], text)

    def test_default_sampling_keeps_the_legacy_tier_round_robin(self):
        _model, result, report = self.dry_run([])
        self.assertEqual(0, result)
        self.assertEqual("balanced", report["sampling"]["mode"])
        self.assertEqual(24, len(report["results"]))  # the model and weave-auto
        self.assertEqual(
            [p["id"] for p in balanced_sample(self.holdout, 12)],
            [row["id"] for row in report["results"] if row["model"] == _model],
        )
        self.assertNotIn("planned", report["sampling"])


class MeasuredSamplesTests(unittest.TestCase):
    """#534: a calibrated row records how many graded answers back its skills.

    The scorer's near-tie sample-depth guard reads `measured_samples` from the
    pool file. Only explicit, complete, healthy-judged evidence teaches the
    config (#421), so the count is the number of rows that actually updated a
    skill, never the number of attempts.
    """

    @staticmethod
    def row(domain: str, quality, **overrides):
        row = {
            "model": "a",
            "domain": domain,
            "latency_ms": 1.0,
            "answer_complete": True,
            "finish_reason": "stop",
            "quality": quality,
        }
        row.update(overrides)
        return row

    def test_update_records_the_number_of_teaching_rows(self):
        config = {"models": {"a": EvalModelTests.entry(0.8, 1.0)}}
        rows = [
            self.row("coding", 0.6),
            self.row("coding", 1.0),
            self.row("general", 0.8),
            # Attempted, but none of these may teach the config or count.
            self.row("coding", 0.9, answer_complete=False, finish_reason="length"),
            self.row("coding", 0.9, judge_results=[{"failure": "empty"}]),
            self.row("coding", None, error="timeout"),
            self.row("coding", 0.9, model="other"),
        ]
        self.assertEqual(eval_model.update_config_skills(config, rows), ["a"])
        entry = config["models"]["a"]
        self.assertEqual(3, entry["measured_samples"])
        self.assertAlmostEqual((0.6 + 1.0 + 0.8) / 3, entry["capability"])

    def test_a_repeated_update_replaces_the_count(self):
        config = {"models": {"a": dict(EvalModelTests.entry(0.8, 1.0), measured_samples=9)}}
        self.assertEqual(
            eval_model.update_config_skills(config, [self.row("general", 0.5)]), ["a"]
        )
        self.assertEqual(1, config["models"]["a"]["measured_samples"])

    def test_no_teaching_row_leaves_the_count_untouched(self):
        entry = dict(EvalModelTests.entry(0.8, 1.0), measured_samples=4)
        config = {"models": {"a": entry}}
        self.assertEqual(
            eval_model.update_config_skills(config, [self.row("general", 0.9, error="x")]),
            [],
        )
        self.assertEqual(entry, config["models"]["a"])
        self.assertEqual(4, config["models"]["a"]["measured_samples"])

    def test_the_report_summary_states_the_same_teaching_row_count(self):
        # The lifecycle actor measures without --update-config and reads the
        # report summary instead; it must see exactly the count the
        # --update-config path would write, never the looser graded count.
        rows = [
            self.row("coding", 0.6),
            self.row("coding", 1.0),
            self.row("general", 0.8),
            self.row("coding", 0.9, answer_complete=False, finish_reason="length"),
            self.row("coding", 0.9, judge_results=[{"failure": "empty"}]),
            self.row("coding", None, error="timeout"),
        ]
        summaries = eval_model.summarize_results(rows, ["a"])
        self.assertEqual(3, summaries["a"]["measured_samples"])
        self.assertEqual(5, summaries["a"]["graded"])
        config = {"models": {"a": EvalModelTests.entry(0.8, 1.0)}}
        eval_model.update_config_skills(config, rows)
        self.assertEqual(
            config["models"]["a"]["measured_samples"], summaries["a"]["measured_samples"]
        )

    def test_a_summary_without_teaching_rows_counts_zero(self):
        rows = [self.row("coding", 0.9, answer_complete=False, finish_reason="length")]
        self.assertEqual(0, eval_model.summarize_results(rows, ["a"])["a"]["measured_samples"])
        auto = [dict(self.row("coding", 0.9), model="auto")]
        self.assertEqual(0, eval_model.summarize_results(auto, ["auto"])["auto"]["measured_samples"])


if __name__ == "__main__":
    unittest.main()
