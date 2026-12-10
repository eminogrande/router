from __future__ import annotations

import hashlib
import json
import sys
import unittest
from collections import Counter
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import baseline  # noqa: E402
import gates  # noqa: E402
import latency  # noqa: E402

HOLDOUT = NURI_ROOT / "holdout"


class HoldoutTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.raw = (HOLDOUT / "prompts.jsonl").read_bytes()
        cls.manifest = json.loads((HOLDOUT / "manifest.json").read_text(encoding="utf-8"))
        cls.prompts = [json.loads(line) for line in cls.raw.decode("utf-8").splitlines()]

    def test_manifest_matches_exact_bytes(self):
        self.assertEqual(hashlib.sha256(self.raw).hexdigest(), self.manifest["sha256"])
        self.assertEqual(self.manifest["count"], 300)
        self.assertEqual(self.manifest["file"], "prompts.jsonl")
        self.assertEqual(self.manifest["provenance"], "synthetic-nuri-v1")
        self.assertEqual(self.manifest["license"], "Apache-2.0")
        self.assertTrue(self.manifest["frozen"])
        self.assertEqual(latency.load_prompts(HOLDOUT / "prompts.jsonl"), self.prompts)

    def test_300_valid_prompts_balanced_by_tier_and_category(self):
        self.assertEqual(len(self.prompts), 300)
        self.assertEqual([p["id"] for p in self.prompts], ["nuri-%03d" % i for i in range(1, 301)])
        self.assertEqual(Counter(p["expected_tier"] for p in self.prompts), {"low": 100, "medium": 100, "high": 100})
        self.assertEqual(
            Counter(p["category"] for p in self.prompts),
            {
                "simple_qa": 25,
                "quick_edit": 25,
                "formatting": 25,
                "short_explanation": 25,
                "bug_fix": 20,
                "api_wiring": 20,
                "sql_query": 20,
                "test_writing": 20,
                "multi_step_refactor": 20,
                "distributed_systems_design": 25,
                "concurrency_debugging": 25,
                "security_audit": 25,
                "tool_session": 25,
            },
        )
        required = {
            "id",
            "category",
            "expected_tier",
            "target_difficulty",
            "has_tools",
            "consecutive_tool_errors",
            "turn_index",
            "messages",
        }
        for prompt in self.prompts:
            with self.subTest(prompt=prompt["id"]):
                self.assertEqual(set(prompt), required)
                self.assertIsInstance(prompt["category"], str)
                self.assertTrue(prompt["category"])
                self.assertIsInstance(prompt["target_difficulty"], (int, float))
                self.assertNotIsInstance(prompt["target_difficulty"], bool)
                self.assertGreaterEqual(prompt["target_difficulty"], 0)
                self.assertLessEqual(prompt["target_difficulty"], 1)
                if prompt["expected_tier"] == "low":
                    self.assertLess(prompt["target_difficulty"], 0.34)
                elif prompt["expected_tier"] == "medium":
                    self.assertGreaterEqual(prompt["target_difficulty"], 0.34)
                    self.assertLess(prompt["target_difficulty"], 0.67)
                else:
                    self.assertGreaterEqual(prompt["target_difficulty"], 0.67)
                self.assertIsInstance(prompt["has_tools"], bool)
                self.assertIsInstance(prompt["consecutive_tool_errors"], int)
                self.assertGreaterEqual(prompt["consecutive_tool_errors"], 0)
                self.assertIsInstance(prompt["turn_index"], int)
                self.assertGreaterEqual(prompt["turn_index"], 1)
                self.assertTrue(prompt["messages"])
                self.assertEqual(prompt["messages"][0]["role"], "user")
                self.assertEqual(prompt["messages"][-1]["role"], "user")
                self.assertEqual(sum(m["role"] == "user" for m in prompt["messages"]), prompt["turn_index"])
                for message in prompt["messages"]:
                    self.assertIn(message["role"], ("user", "assistant"))
                    self.assertIsInstance(message["content"], str)
                    self.assertTrue(message["content"].strip())

    def test_tool_sessions_have_matching_simulated_error_traces(self):
        sessions = [p for p in self.prompts if p["category"] == "tool_session"]
        self.assertEqual(len(sessions), 25)
        self.assertEqual(Counter(p["consecutive_tool_errors"] for p in sessions), {2: 20, 3: 5})
        for prompt in sessions:
            self.assertTrue(prompt["has_tools"])
            self.assertGreaterEqual(len(prompt["messages"]), 5)
            traces = sum("is_error=true" in m["content"] for m in prompt["messages"])
            self.assertEqual(traces, prompt["consecutive_tool_errors"])
        self.assertFalse(any(p["has_tools"] for p in self.prompts if p["category"] != "tool_session"))

    def test_final_prompts_are_unique(self):
        self.assertEqual(len({p["messages"][-1]["content"] for p in self.prompts}), 300)


class PromotionGateTests(unittest.TestCase):
    def setUp(self):
        self.current = {"quality_cost_score": 0.70}
        self.baseline = {"quality_cost_score": 0.65}

    def test_candidate_must_beat_both_scores_and_latency(self):
        self.assertTrue(
            gates.promotion_gate(
                {"quality_cost_score": 0.80, "p95_ms": 49.999},
                self.current,
                self.baseline,
            )
        )

    def test_current_tie_or_loss_fails(self):
        for score in (0.70, 0.69):
            with self.subTest(score=score):
                self.assertFalse(
                    gates.promotion_gate(
                        {"quality_cost_score": score, "p95_ms": 1},
                        self.current,
                        self.baseline,
                    )
                )

    def test_weave_tie_or_loss_fails(self):
        for score in (0.65, 0.64):
            with self.subTest(score=score):
                self.assertFalse(
                    gates.promotion_gate(
                        {"quality_cost_score": score, "p95_ms": 1},
                        self.current,
                        self.baseline,
                    )
                )

    def test_p95_threshold_is_strict_and_configurable(self):
        self.assertFalse(
            gates.promotion_gate(
                {"quality_cost_score": 0.8, "p95_ms": 50},
                self.current,
                self.baseline,
            )
        )
        self.assertFalse(
            gates.promotion_gate(
                {"quality_cost_score": 0.8, "p95_ms": 10},
                self.current,
                self.baseline,
                max_p95_ms=10,
            )
        )
        self.assertTrue(
            gates.promotion_gate(
                {"quality_cost_score": 0.8, "p95_ms": 9.99},
                self.current,
                self.baseline,
                max_p95_ms=10,
            )
        )

    def test_malformed_metrics_fail_closed(self):
        bad_candidates = (
            {},
            {"quality_cost_score": 0.8},
            {"quality_cost_score": 0.8, "p95_ms": -1},
            {"quality_cost_score": 0.8, "p95_ms": float("nan")},
            {"quality_cost_score": 0.8, "p95_ms": float("inf")},
            {"quality_cost_score": True, "p95_ms": 1},
            {"quality_cost_score": "0.8", "p95_ms": 1},
        )
        for candidate in bad_candidates:
            with self.subTest(candidate=candidate):
                self.assertFalse(gates.promotion_gate(candidate, self.current, self.baseline))
        self.assertFalse(gates.promotion_gate({"quality_cost_score": 0.8, "p95_ms": 1}, {}, self.baseline))
        self.assertFalse(
            gates.promotion_gate(
                {"quality_cost_score": 0.8, "p95_ms": 1},
                self.current,
                {"quality_cost_score": float("nan")},
            )
        )


class LatencyMathTests(unittest.TestCase):
    def test_nearest_rank_percentiles_and_summary(self):
        values = [40, 10, 30, 20]
        self.assertEqual(latency.percentile(values, 0), 10)
        self.assertEqual(latency.percentile(values, 0.50), 20)
        self.assertEqual(latency.percentile(values, 0.95), 40)
        self.assertEqual(latency.percentile(values, 0.99), 40)
        self.assertEqual(latency.percentile(values, 1), 40)
        summary = latency.summarize_latencies(values)
        self.assertEqual(summary["count"], 4)
        self.assertEqual(summary["mean_ms"], 25)
        self.assertEqual(summary["p50_ms"], 20)
        self.assertEqual(summary["p95_ms"], 40)
        self.assertEqual(summary["p99_ms"], 40)
        self.assertEqual(summary["min_ms"], 10)
        self.assertEqual(summary["max_ms"], 40)
        self.assertEqual(values, [40, 10, 30, 20], "percentile must not mutate inputs")

    def test_empty_and_invalid_percentiles(self):
        with self.assertRaises(ValueError):
            latency.percentile([], 0.95)
        with self.assertRaises(ValueError):
            latency.percentile([1], 1.01)
        empty = latency.summarize_latencies([])
        self.assertEqual(empty["count"], 0)
        self.assertIsNone(empty["p95_ms"])

    def test_failures_count_toward_latency_and_never_pass_gate(self):
        results = [
            latency.RequestResult("cold", "nuri-001", 1, 10, model=latency.MODELS[0], status=200),
            latency.RequestResult("cold", "nuri-002", 1, 100, status=500, error="HTTP 500"),
        ]
        summary = latency.summarize_results(results)
        self.assertEqual(summary["requests"], 2)
        self.assertEqual(summary["errors"], 1)
        self.assertEqual(summary["latency_ms"]["p95_ms"], 100)
        self.assertFalse(summary["gate_passed"])
        self.assertEqual(summary["model_distribution"][latency.MODELS[0]], 1)
        self.assertEqual(set(latency.MODELS), set(summary["model_distribution"]))

    def test_successful_p95_gate(self):
        results = [
            latency.RequestResult("cold", "nuri-%03d" % i, 1, float(i), model=latency.MODELS[i % 3], status=200)
            for i in range(1, 21)
        ]
        summary = latency.summarize_results(results, max_p95_ms=20)
        self.assertEqual(summary["latency_ms"]["p95_ms"], 19)
        self.assertTrue(summary["gate_passed"])

    def test_small_samples_stay_tier_balanced(self):
        prompts = latency.load_prompts(HOLDOUT / "prompts.jsonl")
        selected = latency.balanced_sample(prompts, 6)
        self.assertEqual(Counter(p["expected_tier"] for p in selected), {"low": 2, "medium": 2, "high": 2})

    def test_requests_do_not_leak_evaluation_labels(self):
        prompt = next(p for p in latency.load_prompts(HOLDOUT / "prompts.jsonl") if p["has_tools"])
        router_payload = latency.anthropic_payload(prompt, prompt["messages"], "session", "weave-auto")
        policy_payload = baseline.scorer_payload(prompt, "route-id", "nuri", "policy_router_v4")
        for payload in (router_payload, policy_payload):
            rendered = json.dumps(payload)
            self.assertNotIn("expected_tier", rendered)
            self.assertNotIn("target_difficulty", rendered)
            self.assertNotIn(str(prompt["target_difficulty"]), rendered)


if __name__ == "__main__":
    unittest.main()
