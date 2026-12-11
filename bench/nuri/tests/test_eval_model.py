from __future__ import annotations

import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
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
            self.assertEqual(len(report["models"]), 9)
            self.assertEqual(len(report["results"]), 54)
            self.assertEqual(
                report["judge_models"], list(eval_model.DEFAULT_JUDGE_MODELS)
            )
            self.assertIn("anti_collapse", report)
            self.assertIn("promotion_proof", report)
            self.assertTrue(report["promotion_proof"]["all_enabled_evaluated"])
            self.assertNotIn("never-write-this-key", stdout.getvalue())
            calibrated = eval_model.load_config(config)
            for model in eval_model.enabled_models(calibrated):
                skills = calibrated["models"][model]["skills"]
                self.assertIn("overall_win_rate", skills)
                self.assertTrue(0 <= skills["overall_win_rate"] <= 1)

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
        for invalid in ("0.2 0.9", '{"score": 2}', "unscorable"):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                eval_model._judge_score(invalid)

    def test_url_report_strips_credentials_and_query(self):
        self.assertEqual(
            eval_model._safe_url("https://user:secret@example.test/v1/chat?key=secret"),
            "https://example.test/v1/chat",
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
