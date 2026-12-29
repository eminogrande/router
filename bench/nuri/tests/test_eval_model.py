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
                "choices": [{"message": {"content": content}}],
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
            body = {"choices": [{"message": {"content": '{"score": 0.8}'}}]}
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
            body = {"choices": [{"message": {"content": '{"score": 0.9}'}}]}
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
            body = {"choices": [{"message": {"content": '{"score": 0.9}'}}]}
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
                "choices": [{"message": {"content": json.dumps({"score": scores[model]})}}]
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
                "choices": [{"message": {"content": '{"score": 0.8}'}}]
            }, {"X-Router-Model": model}

        config = {"models": {"a": self.entry(0.8, 1.0)}}
        with patch.object(eval_model, "post_json", side_effect=post):
            result = asyncio.run(
                eval_model.evaluate_one(
                    self.prompt(), "a", config, self.live_args(), "secret", asyncio.Semaphore(1)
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
                "cost_usd": 0.125,
                "latency_ms": 1.0,
            }
        ] + [
            {
                "model": "a",
                "domain": "coding",
                "quality": 0.0,
                "error": "connection failed",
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
        row = {"model": "a", "domain": "general", "latency_ms": 1.0}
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
            min_valid_judges=3,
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


if __name__ == "__main__":
    unittest.main()
