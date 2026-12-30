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
# Panel 60 with seed 2 selects 6 matched replay tasks (2 per band) whose
# categories span at least two issue clusters in both classes.
SUPPORTED_FLAGS = BASE_FLAGS + ["--panel-size", "60", "--seed", "2"]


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


def forecast_trials(plan, *, panel="primary", tasks=None, evidence_source="live", outcomes=None, with_panel=True):
    """Build synthetic trial rows for one panel; outcomes maps (task_id, role) -> status."""
    cp = plan["comparison_plan"]
    if tasks is None:
        tasks = cp["primary"]["tasks"] if panel == "primary" else cp["weave_replay"]["tasks"]
    arms = plan["arms"]
    outcomes = outcomes or {}
    rows = []
    for task in tasks:
        for role, policy in arms.items():
            outcome = outcomes.get((task["task_id"], role), "success")
            for trial in task["trial_indices"]:
                row = {
                    "task_id": task["task_id"],
                    "policy": policy,
                    "trial": trial,
                    "status": outcome,
                    "first_pass": outcome == "success",
                    "elapsed_ms": 1200.0,
                    "corrections": 0 if outcome == "success" else 1,
                    "cost_usd": 1.5 if role == "baseline" else 1.0,
                    "served_model": plan["baseline_model"] if role == "baseline" else "served-open",
                    "issue_id": task["issue_id"],
                    "task_class": task["task_class"],
                    "domain": task["domain"],
                    "window_id": plan["window_id"],
                    "judge_version": plan["judge_version"],
                    "harness_version": plan["harness_version"],
                }
                if outcome == "failed":
                    row["failure_kind"] = "wrong_answer"
                if with_panel:
                    row["panel"] = panel
                if evidence_source is not None:
                    row["evidence_source"] = evidence_source
                row["prompt_sha256"] = task["prompt_sha256"]
                rows.append(row)
    return rows


def better_outcomes(plan):
    """Candidate succeeds everywhere; controls fail most primary tasks and all replay tasks."""
    cp = plan["comparison_plan"]
    outcomes = {}
    for index, task in enumerate(sorted(cp["primary"]["tasks"], key=lambda t: t["task_id"])):
        for role in ("incumbent", "baseline"):
            outcomes[(task["task_id"], role)] = "failed" if index % 4 != 0 else "success"
    for task in cp["weave_replay"]["tasks"]:
        for role in ("incumbent", "baseline"):
            outcomes[(task["task_id"], role)] = "failed"
    return outcomes


def write_plan(directory: Path, *extra):
    plan_path = directory / "plan.json"
    code, _, err = run_cli(["--json-out", str(plan_path), *(extra or BASE_FLAGS)])
    if code != 0:
        raise AssertionError(f"plan failed ({code}): {err}")
    return plan_path, json.loads(plan_path.read_text(encoding="utf-8"))


def run_report(plan_path, rows):
    trials_path = plan_path.parent / "trials.jsonl"
    trials_path.write_text("".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8")
    return paired_report.build_report(trials_path, plan_path)


class ComparisonPlanTest(unittest.TestCase):
    def test_default_plan_is_ready_to_run_but_weave_underpowered_and_never_promotable(self):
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

            # Ready to run is separate from a supported conclusion.
            self.assertTrue(cp["planning"]["ready_to_run"])
            self.assertEqual(cp["planning"]["blocking"], [])
            self.assertFalse(cp["conclusion"]["supported"])
            self.assertFalse(cp["promotion"]["allowed"])

            primary = cp["primary"]
            self.assertEqual(primary["selected"], 30)
            self.assertEqual(primary["trials_per_task"], 2)
            counts = [primary["bands"][band]["selected"] for band in comparison_plan.BAND_ORDER]
            self.assertEqual(counts, [10, 10, 10])
            self.assertEqual(primary["classes"], {"difficult": 10, "simple": 20})
            self.assertEqual(cp["allocation"]["sum"], 1.0)
            self.assertEqual(cp["allocation"]["applied"], {"auto": 27, "pinned_included_open": 3})
            self.assertEqual(cp["weave_replay"]["selected"], 3)
            self.assertEqual(cp["weave_replay"]["bands"], {"easy": 1, "medium": 1, "hard": 1})

            support = cp["conclusion"]["planned_support"]
            self.assertTrue(support["primary"]["sufficient"])
            self.assertEqual(support["primary"]["distinct_tasks"], 30)
            self.assertFalse(support["weave_replay"]["sufficient"])
            self.assertEqual(support["weave_replay"]["distinct_tasks"], 3)
            self.assertEqual(support["weave_replay"]["by_band"], {"easy": 1, "medium": 1, "hard": 1})
            self.assertEqual(support["weave_replay"]["by_class"], {"difficult": 1, "simple": 2})
            for flag in (
                "too_few_distinct_tasks",
                "band_underpowered:easy",
                "band_underpowered:medium",
                "band_underpowered:hard",
                "class_underpowered:difficult",
            ):
                self.assertIn(flag, support["weave_replay"]["shortfalls"])

            # Planned live calls per route vs offline combinations.
            calls = cp["call_plan"]
            self.assertEqual(calls["offline_combinations"]["primary"]["per_arm"], {arm: 60 for arm in plan["arms"].values()})
            self.assertEqual(calls["offline_combinations"]["primary"]["total"], 180)
            self.assertEqual(calls["offline_combinations"]["weave_replay"]["per_arm"], {arm: 6 for arm in plan["arms"].values()})
            self.assertEqual(calls["offline_combinations"]["weave_replay"]["total"], 18)
            self.assertEqual(calls["offline_combinations"]["total"], 198)
            live = calls["planned_live_calls"]
            self.assertEqual(live["primary"]["auto"], {"share": 0.9, "tasks": 27, "trials_per_task": 2, "calls": 54})
            self.assertEqual(
                live["primary"]["pinned_included_open"],
                {"share": 0.1, "model": "pinned-open-v1", "tasks": 3, "trials_per_task": 2, "calls": 6},
            )
            self.assertEqual(live["primary"]["total"], 60)
            self.assertEqual(live["weave_replay"]["per_arm"], {"auto": 6, "pinned_included_open": 6})
            self.assertEqual(live["weave_replay"]["total"], 12)
            self.assertEqual(live["total"], 72)

            arms = set(plan["arms"].values())
            tasks_by_id = {}
            for task in primary["tasks"]:
                tasks_by_id[task["task_id"]] = task
                self.assertEqual(task["trial_indices"], [0, 1])
                for order in task["arm_order"]:
                    self.assertEqual(set(order), arms)
                    self.assertEqual(len(order), len(arms))
                self.assertEqual(len(task["prompt_sha256"]), 64)
                self.assertIn(task["live_arm"], {"auto", "pinned_included_open"})
                self.assertEqual(task["task_class"], comparison_plan.TASK_CLASS_BY_BAND[task["band"]])
            for replay_task in cp["weave_replay"]["tasks"]:
                self.assertEqual(replay_task, tasks_by_id[replay_task["task_id"]])
            self.assertEqual(cp["budget"]["equal_across_arms"], True)
            self.assertEqual(cp["budget"]["equal_prompts"], True)

    def test_panel_60_meets_planned_floors_but_plan_still_never_promotes(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            cp = plan["comparison_plan"]
            support = cp["conclusion"]["planned_support"]
            self.assertTrue(support["primary"]["sufficient"])
            self.assertEqual(support["primary"]["by_band"], {"easy": 20, "medium": 20, "hard": 20})
            self.assertTrue(support["weave_replay"]["sufficient"])
            self.assertEqual(support["weave_replay"]["distinct_tasks"], 6)
            self.assertEqual(support["weave_replay"]["by_band"], {"easy": 2, "medium": 2, "hard": 2})
            self.assertEqual(support["weave_replay"]["by_class"], {"difficult": 2, "simple": 4})
            self.assertEqual(support["weave_replay"]["shortfalls"], [])
            # A plan is ready to run and meets planned floors, yet never promotes itself.
            self.assertTrue(cp["planning"]["ready_to_run"])
            self.assertFalse(cp["conclusion"]["supported"])
            self.assertFalse(cp["promotion"]["allowed"])
            calls = cp["call_plan"]
            self.assertEqual(calls["offline_combinations"]["total"], 396)
            self.assertEqual(calls["planned_live_calls"]["primary"]["total"], 120)
            self.assertEqual(calls["planned_live_calls"]["weave_replay"]["total"], 24)
            self.assertEqual(calls["planned_live_calls"]["total"], 144)

    def test_live_evidence_supports_conclusion_and_only_live_weave_promotes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            plan_path, plan = write_plan(root, *SUPPORTED_FLAGS)
            cp = plan["comparison_plan"]

            # Tied live evidence across both panels: supported, no_change.
            tied = forecast_trials(plan, panel="primary") + forecast_trials(plan, panel="weave_replay")
            report, code = run_report(plan_path, tied)
            self.assertEqual(code, 0)
            self.assertEqual(report["decision"], "no_change")
            evidence = report["evidence"]
            self.assertTrue(evidence["supported"])
            self.assertEqual(evidence["shortfalls"], [])
            primary_inc = evidence["scopes"]["primary"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(primary_inc["distinct_matched_tasks"], 60)
            self.assertEqual(primary_inc["live_matched_tasks"], 60)
            self.assertEqual(primary_inc["by_band"], {"easy": 20, "medium": 20, "hard": 20})
            replay_inc = evidence["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(replay_inc["distinct_matched_tasks"], 6)
            self.assertEqual(replay_inc["live_matched_tasks"], 6)
            self.assertEqual(replay_inc["by_band"], {"easy": 2, "medium": 2, "hard": 2})
            self.assertEqual(report["comparisons"]["weave_replay_candidate_vs_incumbent"]["pairs"], 6)
            self.assertEqual(report["comparisons"]["weave_replay_candidate_vs_baseline"]["pairs"], 6)

            # Live evidence with a real candidate gain promotes.
            outcomes = better_outcomes(plan)
            better = forecast_trials(plan, panel="primary", outcomes=outcomes) + forecast_trials(
                plan, panel="weave_replay", outcomes=outcomes
            )
            report, code = run_report(plan_path, better)
            self.assertEqual(code, 0)
            self.assertEqual(report["decision"], "promote_candidate")
            self.assertTrue(report["evidence"]["supported"])

    def test_default_30_sample_cannot_support_a_weave_verdict_in_actual_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            plan_path, plan = write_plan(root, *BASE_FLAGS)
            rows = forecast_trials(plan, panel="primary") + forecast_trials(plan, panel="weave_replay")
            report, code = run_report(plan_path, rows)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            evidence = report["evidence"]
            self.assertFalse(evidence["supported"])
            replay = evidence["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(replay["distinct_matched_tasks"], 3)
            self.assertEqual(replay["live_matched_tasks"], 3)
            self.assertIn("distinct_tasks_below_min_pairs:3<4", replay["shortfalls"])
            self.assertIn("band_underpowered:easy:1<2", replay["shortfalls"])
            self.assertIn("weave_replay: candidate_vs_incumbent: distinct_tasks_below_min_pairs:3<4", evidence["shortfalls"])

    def test_missing_weave_replay_evidence_never_promotes(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            outcomes = better_outcomes(plan)
            rows = forecast_trials(plan, panel="primary", outcomes=outcomes)
            report, code = run_report(plan_path, rows)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            evidence = report["evidence"]
            self.assertFalse(evidence["supported"])
            replay = evidence["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(replay["distinct_matched_tasks"], 0)
            self.assertIn("weave_replay_missing", replay["shortfalls"])
            self.assertTrue(any("weave_replay" in flag and "weave_replay_missing" in flag for flag in evidence["shortfalls"]))

    def test_synthetic_only_or_unattributed_weave_evidence_never_promotes(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            outcomes = better_outcomes(plan)
            primary = forecast_trials(plan, panel="primary", outcomes=outcomes)
            for label, source in (("synthetic", "synthetic"), ("unattributed", None)):
                with self.subTest(provenance=label):
                    replay = forecast_trials(plan, panel="weave_replay", evidence_source=source, outcomes=outcomes)
                    report, code = run_report(plan_path, primary + replay)
                    self.assertEqual(code, 2)
                    self.assertEqual(report["decision"], "insufficient_evidence")
                    evidence = report["evidence"]
                    self.assertFalse(evidence["supported"])
                    replay_stats = evidence["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
                    self.assertEqual(replay_stats["distinct_matched_tasks"], 6)
                    self.assertEqual(replay_stats["live_matched_tasks"], 0)
                    expected = "synthetic_only_evidence" if label == "synthetic" else "unattributed_evidence"
                    self.assertIn(expected, replay_stats["shortfalls"])
                    self.assertIn("live_distinct_tasks_below_min_pairs:0<4", replay_stats["shortfalls"])

    def test_evidence_counts_distinct_matched_tasks_not_trials_or_metadata(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            cp = plan["comparison_plan"]
            # Only two planned tasks actually ran, each with 2 trials and 3 arms
            # (12 primary rows), plus one unplanned task that must not count.
            two_tasks = cp["primary"]["tasks"][:2]
            primary = forecast_trials(plan, panel="primary", tasks=two_tasks)
            unplanned = dict(cp["primary"]["tasks"][2], task_id="unplanned-task", issue_id="category:unplanned")
            primary += forecast_trials(plan, panel="primary", tasks=[unplanned])
            report, code = run_report(plan_path, primary)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            stats = report["evidence"]["scopes"]["primary"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(stats["distinct_matched_tasks"], 2)
            self.assertEqual(stats["live_matched_tasks"], 2)
            self.assertEqual(stats["unplanned_matched_tasks"], 1)
            self.assertIn("distinct_tasks_below_min_pairs:2<4", stats["shortfalls"])

    def test_underpowered_weave_tasks_not_inflated_by_trials_or_bands(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            cp = plan["comparison_plan"]
            primary = forecast_trials(plan, panel="primary", outcomes=better_outcomes(plan))

            # 3 distinct replay tasks x 2 trials = 6 replay rows per arm, but only
            # 3 distinct matched tasks (< 4 floor).
            three = cp["weave_replay"]["tasks"][:3]
            replay = forecast_trials(plan, panel="weave_replay", tasks=three)
            report, code = run_report(plan_path, primary + replay)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            stats = report["evidence"]["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(stats["distinct_matched_tasks"], 3)
            self.assertEqual(stats["live_matched_tasks"], 3)
            self.assertIn("distinct_tasks_below_min_pairs:3<4", stats["shortfalls"])

            # 4 distinct replay tasks meet min_pairs but miss a whole band/class.
            four = [task for task in cp["weave_replay"]["tasks"] if task["band"] != "hard"][:4]
            self.assertEqual(len(four), 4)
            replay = forecast_trials(plan, panel="weave_replay", tasks=four)
            report, code = run_report(plan_path, primary + replay)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            stats = report["evidence"]["scopes"]["weave_replay"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(stats["distinct_matched_tasks"], 4)
            self.assertIn("band_underpowered:hard:0<2", stats["shortfalls"])
            self.assertIn("class_underpowered:difficult:0<2", stats["shortfalls"])

    def test_partial_panel_execution_never_promotes(self):
        # Reviewer repro: keep only 4 of the planned tasks (no medium band, no
        # replay). Floors alone (min_pairs=4) would pass; planned coverage,
        # per-band floors and the missing Weave panel must all fail closed.
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            cp = plan["comparison_plan"]
            four = [t for t in cp["primary"]["tasks"] if t["band"] == "easy"][:2] + [
                t for t in cp["primary"]["tasks"] if t["band"] == "hard"
            ][:2]
            outcomes = {}
            for index, task in enumerate(four):
                for role in ("incumbent", "baseline"):
                    outcomes[(task["task_id"], role)] = "failed" if index % 4 != 0 else "success"
            rows = forecast_trials(plan, panel="primary", tasks=four, outcomes=outcomes)
            report, code = run_report(plan_path, rows)
            self.assertEqual(code, 2)
            self.assertEqual(report["decision"], "insufficient_evidence")
            self.assertEqual(report["comparisons"]["candidate_vs_incumbent"]["pairs"], 4)
            evidence = report["evidence"]
            self.assertFalse(evidence["supported"])
            stats = evidence["scopes"]["primary"]["comparisons"]["candidate_vs_incumbent"]
            self.assertEqual(stats["distinct_matched_tasks"], 4)
            self.assertEqual(stats["missing_planned_tasks"], 56)
            self.assertIn("planned_tasks_not_matched:56", stats["shortfalls"])
            self.assertIn("band_underpowered:medium:0<2", stats["shortfalls"])
            self.assertTrue(any("weave_replay_missing" in flag for flag in evidence["shortfalls"]))

    def test_placeholder_served_identity_fails_closed_in_both_panels(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            outcomes = better_outcomes(plan)
            for placeholder in ("unknown-model", "n/a", "none", "UNKNOWN-xyz"):
                with self.subTest(placeholder=placeholder, panel="primary"):
                    rows = forecast_trials(plan, panel="primary", outcomes=outcomes) + forecast_trials(
                        plan, panel="weave_replay", outcomes=outcomes
                    )
                    next(r for r in rows if r["panel"] == "primary" and r["policy"] == plan["arms"]["candidate"])[
                        "served_model"
                    ] = placeholder
                    report, code = run_report(plan_path, rows)
                    self.assertEqual(code, 2)
                    self.assertNotEqual(report["decision"], "promote_candidate")
                    self.assertIn("unknown served model identity", " ".join(report["reasons"]))
                with self.subTest(placeholder=placeholder, panel="weave_replay"):
                    rows = forecast_trials(plan, panel="primary", outcomes=outcomes) + forecast_trials(
                        plan, panel="weave_replay", outcomes=outcomes
                    )
                    next(r for r in rows if r["panel"] == "weave_replay" and r["policy"] == plan["arms"]["candidate"])[
                        "served_model"
                    ] = placeholder
                    report, code = run_report(plan_path, rows)
                    self.assertEqual(code, 2)
                    self.assertEqual(report["decision"], "insufficient_evidence")
                    self.assertTrue(
                        any("weave_replay: unknown_serving_identity" in flag for flag in report["evidence"]["shortfalls"])
                    )

    def test_null_baseline_or_replay_cost_never_promotes(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            outcomes = better_outcomes(plan)
            for panel, role in (("primary", "baseline"), ("weave_replay", "baseline"), ("weave_replay", "candidate")):
                with self.subTest(panel=panel, role=role):
                    rows = forecast_trials(plan, panel="primary", outcomes=outcomes) + forecast_trials(
                        plan, panel="weave_replay", outcomes=outcomes
                    )
                    next(
                        r
                        for r in rows
                        if r["panel"] == panel and r["policy"] == plan["arms"][role]
                    )["cost_usd"] = None
                    report, code = run_report(plan_path, rows)
                    self.assertEqual(code, 2)
                    self.assertNotEqual(report["decision"], "promote_candidate")
                    self.assertTrue(
                        any(f"{panel}: unknown_cost_trials" in flag for flag in report["evidence"]["shortfalls"])
                    )

    def test_prompt_hash_mismatch_against_frozen_plan_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path, plan = write_plan(Path(tmp), *SUPPORTED_FLAGS)
            rows = forecast_trials(plan, panel="primary") + forecast_trials(plan, panel="weave_replay")
            rows[0]["prompt_sha256"] = "0" * 64
            with self.assertRaises(ValueError) as ctx:
                run_report(plan_path, rows)
            self.assertIn("prompt_sha256", str(ctx.exception))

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
            third = root / "seed-a-again.json"
            self.assertEqual(run_cli(["--json-out", str(third), "--seed", "387", *BASE_FLAGS])[0], 0)
            self.assertEqual(first.read_bytes(), third.read_bytes())

    def test_small_complete_batches_are_ready_but_planned_support_is_underpowered(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            tasks, manifest = write_inventory(root, three_band_rows(count_per_band=2))
            out = root / "plan.json"
            code, _, _ = run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))
            self.assertEqual(code, 0)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertTrue(cp["planning"]["ready_to_run"])
            self.assertFalse(cp["conclusion"]["supported"])
            self.assertFalse(cp["promotion"]["allowed"])
            self.assertTrue(cp["conclusion"]["planned_support"]["primary"]["sufficient"])
            self.assertFalse(cp["conclusion"]["planned_support"]["weave_replay"]["sufficient"])
            self.assertIn("too_few_distinct_tasks", cp["conclusion"]["planned_support"]["weave_replay"]["shortfalls"])

            tasks3, manifest3 = write_inventory(root, three_band_rows(count_per_band=1))
            out3 = root / "plan3.json"
            code, _, _ = run_cli(plan_argv(tasks3, manifest3, out3, "--panel-size", "3"))
            # Three tasks cannot carry the 90/10 live mix (zero pinned slots):
            # readiness fails closed while the planned shortfalls stay visible.
            self.assertEqual(code, 2)
            plan3 = json.loads(out3.read_text(encoding="utf-8"))
            cp3 = plan3["comparison_plan"]
            self.assertFalse(cp3["planning"]["ready_to_run"])
            self.assertIn("pinned_assignment_shortfall", cp3["planning"]["blocking"])
            support = cp3["conclusion"]["planned_support"]["primary"]
            self.assertFalse(support["sufficient"])
            self.assertIn("too_few_distinct_tasks", support["shortfalls"])
            self.assertIn("band_underpowered:easy", support["shortfalls"])
            self.assertIn("class_underpowered:difficult", support["shortfalls"])

    def test_truncation_blocks_readiness(self):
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
            self.assertFalse(cp["planning"]["ready_to_run"])
            self.assertIn("panel_truncated", cp["planning"]["blocking"])
            self.assertFalse(cp["conclusion"]["supported"])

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
        self.assertFalse(cp["planning"]["ready_to_run"])
        self.assertIn("panel_truncated", cp["planning"]["blocking"])

    def test_missing_inventory_evidence_is_recorded_and_blocks_readiness(self):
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
            self.assertFalse(cp["planning"]["ready_to_run"])
            self.assertIn("missing_inventory_evidence", cp["planning"]["blocking"])
            self.assertFalse(cp["conclusion"]["supported"])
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

            code, _, _ = run_cli(plan_argv(tasks, None, out, "--panel-size", "6"))
            self.assertEqual(code, 2)
            plan = json.loads(out.read_text(encoding="utf-8"))
            cp = plan["comparison_plan"]
            self.assertFalse(cp["planning"]["ready_to_run"])
            self.assertIn("inventory_manifest_unverified", cp["planning"]["blocking"])
            self.assertFalse(cp["inventory"]["manifest"]["verified"])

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
            self.assertFalse(cp["planning"]["ready_to_run"])
            self.assertIn("inventory_rows_truncated", cp["planning"]["blocking"])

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

    def test_public_benchmark_compatibility_reuses_public_scores(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            self.assertEqual(run_cli(["--json-out", str(out), *BASE_FLAGS])[0], 0)
            plan = json.loads(out.read_text(encoding="utf-8"))
            block = plan["comparison_plan"]["public_benchmark_compatibility"]
            self.assertEqual(block["comparable_settings"], list(public_scores.SETTING_FIELDS))
            self.assertEqual(block["identity_review_flags"], sorted(public_scores.IDENTITY_REVIEW_FLAGS))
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
            self.assertEqual(run_cli(plan_argv(tasks, manifest, out, "--panel-size", "6"))[0], 0)
            text = out.read_text(encoding="utf-8")
            self.assertNotIn("UNIQUE_SYNTHETIC_PROMPT", text)
            plan = json.loads(text)
            hashes = {task["task_id"]: task["prompt_sha256"] for task in plan["comparison_plan"]["primary"]["tasks"]}

            reordered = three_band_rows(count_per_band=2)
            for row in reordered:
                row["messages"][0]["content"] = f"UNIQUE_SYNTHETIC_PROMPT_{row['id']}_DO_NOT_LEAK"
                message = row["messages"][0]
                row["messages"] = [{"content": message["content"], "role": message["role"]}]
            second = root / "second"
            second.mkdir()
            tasks2, manifest2 = write_inventory(second, reordered)
            out2 = root / "plan2.json"
            self.assertEqual(run_cli(plan_argv(tasks2, manifest2, out2, "--panel-size", "6"))[0], 0)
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
            code, _, err = run_cli(
                plan_argv(comparison_plan.DEFAULT_TASKS, comparison_plan.DEFAULT_MANIFEST, comparison_plan.DEFAULT_TASKS)
            )
            self.assertEqual(code, 1)
            self.assertIn("aliases", err)


if __name__ == "__main__":
    unittest.main()
