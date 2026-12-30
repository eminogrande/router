"""Offline regression tests for the #387 comparison plan.

All fixtures are synthetic and built in-code or read from the frozen synthetic
holdout; no live calls, no production data, no secrets. Run:
    python3 -m unittest bench.nuri.tests.test_comparison_plan -v
"""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import comparison_plan  # noqa: E402
import paired_report  # noqa: E402
import public_scores  # noqa: E402

BASE_FLAGS = [
    "--baseline-model",
    "pinned-open-v1",
    "--window-id",
    "2026-w50",
    "--judge-version",
    "judge-v1",
    "--harness-version",
    "harness-v1",
]


def run_cli(argv):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = comparison_plan.main(argv)
    return code, out.getvalue(), err.getvalue()


def make_row(task_id="t1", category="quick_edit", difficulty=0.1, text="Synthetic prompt one"):
    return {
        "id": task_id,
        "category": category,
        "target_difficulty": difficulty,
        "messages": [{"role": "user", "content": text}],
        "expected_tier": "low",
    }


def write_inventory(directory: Path, rows, *, manifest=True, extra_lines=()):
    tasks = directory / "tasks.jsonl"
    text = "".join(json.dumps(row) + "\n" for row in rows) + "".join(extra_lines)
    tasks.write_text(text, encoding="utf-8")
    manifest_path = None
    if manifest:
        manifest_path = directory / "manifest.json"
        manifest_path.write_text(
            json.dumps(
                {
                    "schema_version": "nuri-holdout-manifest-v1",
                    "count": len([line for line in text.splitlines() if line.strip()]),
                    "frozen": True,
                    "provenance": "synthetic-test-v1",
                    "sha256": hashlib.sha256(text.encode("utf-8")).hexdigest(),
                }
            ),
            encoding="utf-8",
        )
    return tasks, manifest_path


def three_band_rows(count_per_band=2, prefix="t"):
    rows = []
    index = 0
    for band, difficulty in (("easy", 0.1), ("medium", 0.5), ("hard", 0.9)):
        for _ in range(count_per_band):
            index += 1
            rows.append(
                make_row(
                    task_id=f"{prefix}{index:03d}",
                    category=("quick_edit", "bug_fix", "security_audit")[index % 3],
                    difficulty=difficulty,
                    text=f"Synthetic prompt {band} {index}",
                )
            )
    return rows


def plan_argv(tasks, manifest, json_out, *extra):
    argv = ["--tasks", str(tasks), "--json-out", str(json_out)]
    if manifest is not None:
        argv += ["--manifest", str(manifest)]
    return argv + BASE_FLAGS + list(extra)


def trial_rows_from_plan(plan, *, candidate_served="served-open", candidate_cost=1.0):
    cp = plan["comparison_plan"]
    arms = plan["arms"]
    rows = []
    for task in cp["primary"]["tasks"]:
        for role, policy in arms.items():
            for trial in task["trial_indices"]:
                served = plan["baseline_model"] if role == "baseline" else candidate_served
                rows.append(
                    {
                        "task_id": task["task_id"],
                        "policy": policy,
                        "trial": trial,
                        "status": "success",
                        "first_pass": True,
                        "elapsed_ms": 1200.0,
                        "corrections": 0,
                        "cost_usd": candidate_cost if role != "baseline" else 1.5,
                        "served_model": served,
                        "issue_id": task["issue_id"],
                        "task_class": task["task_class"],
                        "domain": task["domain"],
                        "window_id": plan["window_id"],
                        "judge_version": plan["judge_version"],
                        "harness_version": plan["harness_version"],
                    }
                )
    return rows


class ComparisonPlanTest(unittest.TestCase):
    def test_default_plan_is_deterministic_balanced_and_paired(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out_a, out_b = root / "a.json", root / "b.json"
            code, _, err = run_cli(["--json-out", str(out_a), *BASE_FLAGS])
            self.assertEqual(code, 0, err)
            code_b, _, _ = run_cli(["--json-out", str(out_b), *BASE_FLAGS])
            self.assertEqual(code_b, 0)
            self.assertEqual(out_a.read_bytes(), out_b.read_bytes())

            plan = json.loads(out_a.read_text(encoding="utf-8"))
            paired_report.validate_plan(plan)
            cp = plan["comparison_plan"]
            self.assertEqual(cp["schema"], "nuri_comparison_plan_v1")
            self.assertEqual(plan["arms"], {"candidate": "auto-candidate", "incumbent": "auto-current", "baseline": "pinned-open-v1"})
            primary = cp["primary"]
            self.assertEqual(primary["selected"], 30)
            self.assertEqual(primary["trials_per_task"], 2)
            counts = [primary["bands"][band]["selected"] for band in comparison_plan.BAND_ORDER]
            self.assertEqual(counts, [10, 10, 10])
            self.assertEqual(max(counts) - min(counts), 0)
            self.assertEqual(primary["classes"], {"difficult": 10, "simple": 20})
            self.assertEqual(cp["allocation"]["sum"], 1.0)
            self.assertEqual(cp["allocation"]["applied"], {"auto": 27, "pinned_included_open": 3})
            self.assertEqual(cp["weave_replay"]["selected"], 3)
            self.assertEqual(cp["weave_replay"]["bands"], {"easy": 1, "medium": 1, "hard": 1})
            self.assertEqual(cp["weave_replay"]["matched"], True)
            self.assertTrue(cp["promotion"]["allowed"])
            self.assertEqual(cp["promotion"]["uncertainty"], [])

            arms = set(plan["arms"].values())
            tasks_by_id = {}
            for task in primary["tasks"]:
                tasks_by_id[task["task_id"]] = task
                self.assertEqual(task["trial_indices"], [0, 1])
                self.assertEqual(len(task["arm_order"]), 2)
                for order in task["arm_order"]:
                    self.assertEqual(set(order), arms)
                    self.assertEqual(len(order), len(arms))
                self.assertEqual(len(task["prompt_sha256"]), 64)
                self.assertIn(task["live_arm"], {"auto", "pinned_included_open"})
                self.assertEqual(task["task_class"], comparison_plan.TASK_CLASS_BY_BAND[task["band"]])
            for replay_task in cp["weave_replay"]["tasks"]:
                self.assertEqual(replay_task, tasks_by_id[replay_task["task_id"]])
                self.assertEqual(len(replay_task["trial_indices"]), primary["trials_per_task"])
            self.assertEqual(cp["budget"]["equal_across_arms"], True)
            self.assertEqual(cp["budget"]["equal_prompts"], True)

    def test_seed_changes_pairing_deterministically(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            first = root / "seed-a.json"
            second = root / "seed-b.json"
            self.assertEqual(run_cli(["--json-out", str(first), "--seed", "387", *BASE_FLAGS])[0], 0)
            self.assertEqual(run_cli(["--json-out", str(second), "--seed", "388", *BASE_FLAGS])[0], 0)
            plan_a = json.loads(first.read_text(encoding="utf-8"))["comparison_plan"]
            plan_b = json.loads(second.read_text(encoding="utf-8"))["comparison_plan"]
            ids_a = [task["task_id"] for task in plan_a["primary"]["tasks"]]
            ids_b = [task["task_id"] for task in plan_b["primary"]["tasks"]]
            self.assertNotEqual(ids_a, ids_b)
            self.assertEqual(plan_a["primary"]["bands"], plan_b["primary"]["bands"])
            # Same seed reproduces byte-for-byte (deterministic pairing).
            third = root / "seed-a-again.json"
            self.assertEqual(run_cli(["--json-out", str(third), "--seed", "387", *BASE_FLAGS])[0], 0)
            self.assertEqual(first.read_bytes(), third.read_bytes())

    def test_small_batches_flag_uncertainty_and_never_promote(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            tasks, manifest = write_inventory(root, three_band_rows(count_per_band=2))
            out = root / "plan.json"
            code, _, _ = run_cli(
                plan_argv(tasks, manifest, out, "--panel-size", "6", "--replay-share", "0.1")
            )
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertFalse(cp["promotion"]["allowed"])
            self.assertIn("replay_band_shortfall:medium", cp["promotion"]["uncertainty"])
            self.assertIn("replay_band_shortfall:hard", cp["promotion"]["uncertainty"])
            self.assertGreaterEqual(plan["min_pairs"], comparison_plan.MIN_PAIRS_FLOOR)

            # Three tasks (one per band) meets min_pairs? no -> insufficient pairs and class.
            tasks3, manifest3 = write_inventory(root, three_band_rows(count_per_band=1))
            out3 = root / "plan3.json"
            code, _, _ = run_cli(plan_argv(tasks3, manifest3, out3, "--panel-size", "10"))
            self.assertEqual(code, 2)
            plan3 = json.loads(out3.read_text(encoding="utf-8"))
            flags = plan3["comparison_plan"]["promotion"]["uncertainty"]
            self.assertIn("too_few_pairs", flags)
            self.assertIn("class_unsupported:difficult", flags)

    def test_truncation_is_explicit_and_blocks_promotion(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            tasks, manifest = write_inventory(root, three_band_rows(count_per_band=2))
            out = root / "plan.json"
            code, _, _ = run_cli(plan_argv(tasks, manifest, out, "--panel-size", "9"))
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertTrue(cp["primary"]["truncated"])
            self.assertEqual(cp["primary"]["requested"], 9)
            self.assertEqual(cp["primary"]["selected"], 6)
            self.assertIn("panel_truncated", cp["promotion"]["uncertainty"])
            self.assertFalse(cp["promotion"]["allowed"])

        # The hard MAX_PANEL cap truncates an oversized request and still validates.
        plan, code = comparison_plan.build_plan(
            tasks=comparison_plan.DEFAULT_TASKS,
            manifest=comparison_plan.DEFAULT_MANIFEST,
            panel_size=comparison_plan.MAX_PANEL + 1,
            trials=1,
            seed=387,
            baseline_model="pinned-open-v1",
            window_id="w1",
            judge_version="j1",
            harness_version="h1",
            stopping_rule="frozen",
            primary_comparison="candidate_vs_incumbent",
            auto_share=0.9,
            pinned_share=0.1,
            replay_share=0.1,
            reliability_margin=0.05,
            quality_margin=0.05,
            bootstrap_replicates=200,
            min_pairs=4,
            min_pairs_per_class=2,
            min_pairs_per_band=2,
            policy_revision="rev",
            model_build="build",
            provider_availability="frozen",
            pricing_mode="included-first",
            max_output_tokens=512,
            max_tool_calls=4,
            timeout_ms=60000,
            retry_limit=1,
        )
        self.assertEqual(code, 2)
        cp = plan["comparison_plan"]
        self.assertTrue(cp["primary"]["truncated"])
        self.assertEqual(cp["primary"]["selected"], comparison_plan.MAX_PANEL)
        self.assertIn("panel_truncated", cp["promotion"]["uncertainty"])

    def test_missing_inventory_evidence_is_recorded_and_fails_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            rows = three_band_rows(count_per_band=2)
            missing = make_row(task_id="t-missing-difficulty", difficulty=None)
            del missing["target_difficulty"]
            missing_category = make_row(task_id="t-missing-category")
            del missing_category["category"]
            missing_prompt = make_row(task_id="t-missing-prompt")
            missing_prompt["messages"] = []
            no_id = make_row(task_id="")
            rows += [missing, missing_category, missing_prompt, no_id]
            tasks, manifest = write_inventory(root, rows)
            out = root / "plan.json"
            code, _, _ = run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertIn("missing_inventory_evidence", cp["promotion"]["uncertainty"])
            reasons = cp["inventory"]["excluded_reasons"]
            self.assertEqual(reasons["missing_difficulty"], 1)
            self.assertEqual(reasons["missing_category"], 1)
            self.assertEqual(reasons["missing_prompt"], 1)
            self.assertEqual(reasons["missing_id"], 1)
            self.assertEqual(cp["primary"]["selected"], 6)
            self.assertNotIn("Synthetic prompt one", out.read_text(encoding="utf-8"))

    def test_manifest_and_unverified_inventory_fail_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            tasks, manifest = write_inventory(root, three_band_rows(count_per_band=2))
            manifest.write_text(
                json.dumps(
                    {
                        "schema_version": "nuri-holdout-manifest-v1",
                        "count": 6,
                        "frozen": True,
                        "provenance": "synthetic-test-v1",
                        "sha256": "0" * 64,
                    }
                ),
                encoding="utf-8",
            )
            out = root / "plan.json"
            code, _, err = run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))
            self.assertEqual(code, 1)
            self.assertIn("manifest sha256", err)
            self.assertFalse(out.exists())

            # No manifest at all: plan is emitted but cannot be promoted.
            code, _, _ = run_cli(plan_argv(tasks, None, out, "--panel-size", "6"))
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            self.assertIn("inventory_manifest_unverified", plan["comparison_plan"]["promotion"]["uncertainty"])
            self.assertFalse(plan["comparison_plan"]["inventory"]["manifest"]["verified"])

    def test_inventory_row_cap_is_reported_as_truncation(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            rows = three_band_rows(count_per_band=2)
            extra = "".join(json.dumps(make_row(task_id=f"extra-{i}")) + "\n" for i in range(comparison_plan.MAX_INVENTORY_ROWS))
            tasks, manifest = write_inventory(root, rows, extra_lines=(extra,))
            out = root / "plan.json"
            code, _, _ = run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertTrue(cp["inventory"]["truncated"])
            self.assertIn("inventory_rows_truncated", cp["promotion"]["uncertainty"])

    def test_secret_or_session_fields_are_rejected_without_echo(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            row = make_row(task_id="t1")
            row["session_id"] = "private-session-value-123"
            tasks, manifest = write_inventory(root, [row])
            out = root / "plan.json"
            code, _, err = run_cli(plan_argv(tasks, manifest, out))
            self.assertEqual(code, 1)
            self.assertIn("session", err)
            self.assertNotIn("private-session-value-123", err)
            self.assertFalse(out.exists())

            row = make_row(task_id="t1")
            row["api_key"] = "sk-not-a-real-key"
            tasks, manifest = write_inventory(root, [row])
            code, _, err = run_cli(plan_argv(tasks, manifest, out))
            self.assertEqual(code, 1)
            self.assertIn("api_key", err)
            self.assertNotIn("sk-not-a-real-key", err)

    def test_plan_runs_through_paired_report_and_preserves_unknowns(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            plan_path = root / "plan.json"
            code, _, err = run_cli(["--json-out", str(plan_path), *BASE_FLAGS])
            self.assertEqual(code, 0, err)
            plan = json.loads(plan_path.read_text(encoding="utf-8"))
            rows = trial_rows_from_plan(plan)
            trials_path = root / "trials.jsonl"

            def run_report(trial_rows):
                trials_path.write_text("".join(json.dumps(row) + "\n" for row in trial_rows), encoding="utf-8")
                return paired_report.build_report(trials_path, plan_path)

            report, report_code = run_report(rows)
            self.assertEqual(report_code, 0)
            self.assertEqual(report["decision"], "no_change")

            # Unknown served model identity is preserved and fails closed.
            unknown_rows = [dict(row) for row in rows]
            candidate_row = next(row for row in unknown_rows if row["policy"] == "auto-candidate")
            candidate_row["served_model"] = "unknown"
            report, report_code = run_report(unknown_rows)
            self.assertEqual(report_code, 2)
            self.assertEqual(report["decision"], "inconclusive")
            self.assertEqual(report["arms"]["candidate"]["unknown_serving_identity"], 1)
            self.assertIn("unknown served model identity", " ".join(report["reasons"]))

            # Unknown cost (null) is preserved, never imputed, and fails closed.
            cost_rows = [dict(row) for row in rows]
            candidate_row = next(row for row in cost_rows if row["policy"] == "auto-candidate")
            candidate_row["cost_usd"] = None
            report, report_code = run_report(cost_rows)
            self.assertEqual(report_code, 2)
            self.assertEqual(report["decision"], "inconclusive")
            self.assertEqual(report["arms"]["candidate"]["unknown_cost_trials"], 1)
            self.assertIsNone(report["arms"]["candidate"]["cost_per_success"])
            self.assertIn("billing unverified", " ".join(report["reasons"]))

    def test_public_benchmark_compatibility_reuses_public_scores(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            self.assertEqual(run_cli(["--json-out", str(out), *BASE_FLAGS])[0], 0)
            plan = json.loads(out.read_text(encoding="utf-8"))
            block = plan["comparison_plan"]["public_benchmark_compatibility"]
            self.assertEqual(block["comparable_settings"], list(public_scores.SETTING_FIELDS))
            self.assertEqual(
                block["identity_review_flags"], sorted(public_scores.IDENTITY_REVIEW_FLAGS)
            )
            self.assertEqual(block["excluded_from_stats"], sorted(public_scores.EXCLUDED_FROM_STATS))
            self.assertEqual(set(block["evidence_kinds"]), set(public_scores.EVIDENCE_KINDS))
            self.assertGreaterEqual(len(block["rules"]), 4)

    def test_band_and_domain_constants_match_existing_modules(self):
        sys.path.insert(0, str(NURI_ROOT))
        try:
            import eval_model
        except ImportError as exc:  # optional yaml dependency
            self.skipTest(f"eval_model not importable: {exc}")
        bands = {name: (low, high) for name, low, high in comparison_plan.BANDS}
        self.assertEqual(bands["easy"], eval_model.EASY_BAND)
        self.assertEqual(bands["medium"], eval_model.MID_BAND)
        self.assertEqual(bands["hard"], eval_model.HARD_BAND)
        self.assertEqual(comparison_plan.CATEGORY_DOMAINS, eval_model.CATEGORY_DOMAINS)

    def test_plan_contains_no_prompt_text_and_hashes_canonical_prompts(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            rows = three_band_rows(count_per_band=2)
            for row in rows:
                row["messages"][0]["content"] = f"UNIQUE_SYNTHETIC_PROMPT_{row['id']}_DO_NOT_LEAK"
            tasks, manifest = write_inventory(root, rows)
            out = root / "plan.json"
            self.assertEqual(run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))[0], 2)
            text = out.read_text(encoding="utf-8")
            self.assertNotIn("UNIQUE_SYNTHETIC_PROMPT", text)
            plan = json.loads(text)
            hashes = {task["task_id"]: task["prompt_sha256"] for task in plan["comparison_plan"]["primary"]["tasks"]}

            # Reordered message keys hash identically.
            reordered = three_band_rows(count_per_band=2)
            for row in reordered:
                row["messages"][0]["content"] = f"UNIQUE_SYNTHETIC_PROMPT_{row['id']}_DO_NOT_LEAK"
                message = row["messages"][0]
                row["messages"] = [{"content": message["content"], "role": message["role"]}]
            second = root / "second"
            second.mkdir()
            tasks2, manifest2 = write_inventory(second, reordered)
            out2 = root / "plan2.json"
            self.assertEqual(run_cli(plan_argv(tasks2, manifest2, out2, "--panel-size", "6"))[0], 2)
            plan2 = json.loads(out2.read_text(encoding="utf-8"))
            hashes2 = {task["task_id"]: task["prompt_sha256"] for task in plan2["comparison_plan"]["primary"]["tasks"]}
            self.assertEqual(hashes, hashes2)

    def test_different_baseline_rosters_change_arms_and_order(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            first, second = root / "a.json", root / "b.json"
            self.assertEqual(run_cli(["--json-out", str(first), *BASE_FLAGS])[0], 0)
            argv = [flag if flag != "pinned-open-v1" else "pinned-open-v2" for flag in BASE_FLAGS]
            self.assertEqual(run_cli(["--json-out", str(second), *argv])[0], 0)
            plan_a = json.loads(first.read_text(encoding="utf-8"))
            plan_b = json.loads(second.read_text(encoding="utf-8"))
            self.assertEqual(plan_a["arms"]["baseline"], "pinned-open-v1")
            self.assertEqual(plan_b["arms"]["baseline"], "pinned-open-v2")
            cp_a, cp_b = plan_a["comparison_plan"], plan_b["comparison_plan"]
            self.assertEqual(cp_a["primary"]["bands"], cp_b["primary"]["bands"])
            self.assertEqual(
                [t["prompt_sha256"] for t in cp_a["primary"]["tasks"]],
                [t["prompt_sha256"] for t in cp_b["primary"]["tasks"]],
            )
            orders = [order for task in cp_b["primary"]["tasks"] for order in task["arm_order"]]
            self.assertTrue(all("pinned-open-v2" in order for order in orders))

    def test_cli_input_validation_and_output_aliasing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            self.assertEqual(run_cli(["--json-out", str(out), "--baseline-model", "auto", *BASE_FLAGS[2:]])[0], 1)
            self.assertEqual(run_cli(["--json-out", str(out), *BASE_FLAGS, "--min-pairs", "1"])[0], 1)
            self.assertEqual(
                run_cli(["--json-out", str(out), *BASE_FLAGS, "--auto-share", "0.5", "--pinned-share", "0.1"])[0],
                1,
            )
            self.assertEqual(run_cli(["--json-out", str(out), *BASE_FLAGS, "--replay-share", "0"])[0], 1)
            # Output may not overwrite the tasks input.
            code, _, err = run_cli(
                plan_argv(comparison_plan.DEFAULT_TASKS, comparison_plan.DEFAULT_MANIFEST, comparison_plan.DEFAULT_TASKS)
            )
            self.assertEqual(code, 1)
            self.assertIn("aliases", err)


if __name__ == "__main__":
    unittest.main()
