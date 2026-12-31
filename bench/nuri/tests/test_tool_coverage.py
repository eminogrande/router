from __future__ import annotations

import hashlib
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

import yaml

NURI_ROOT = Path(__file__).resolve().parents[1]
REPO_ROOT = NURI_ROOT.parents[1]
sys.path.insert(0, str(NURI_ROOT))

import eval_model  # noqa: E402
import latency  # noqa: E402
import tool_coverage  # noqa: E402
import nuri_model_coverage as coverage  # noqa: E402
from eval_model import coverage_sample  # noqa: E402

HOLDOUT = NURI_ROOT / "holdout" / "prompts.jsonl"
TASKS = NURI_ROOT / "repo_tasks" / "tasks.json"
SUBMISSIONS = NURI_ROOT / "repo_tasks" / "submissions"
MODEL = "synthetic/model-a"


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def pool_yaml(models: dict) -> str:
    return yaml.safe_dump({"schema_version": "nuri_live_pool_v1", "models": models}, sort_keys=True)


def entry(enabled: bool = True, skills: dict | None = None, refusal_only: bool = False) -> dict:
    raw = {
        "enabled": enabled,
        "provider": "synthetic",
        "tier": "balanced/coding",
        "capability": 0.5,
        "difficulty_center": 0.5,
        "speed_score": 0.5,
        "input_usd": 1.0,
        "output_usd": 2.0,
    }
    if skills is not None:
        raw["skills"] = skills
    if refusal_only:
        raw["refusal_only"] = True
    return raw


def write_pool(path: Path, models: dict) -> Path:
    path.write_text(pool_yaml(models), encoding="utf-8")
    return path


def tool_prompt(prompt_id: str, observed: bool = False) -> dict:
    messages = [{"role": "user", "content": "Recover the stalled deployment."}]
    if observed:
        messages.append({"role": "tool", "content": "list_dir returned docs/"})
    return {
        "id": prompt_id,
        "category": "tool_session",
        "expected_tier": "high",
        "target_difficulty": 0.7,
        "has_tools": True,
        "consecutive_tool_errors": 0,
        "turn_index": 2,
        "messages": messages,
    }


def control_prompt(prompt_id: str) -> dict:
    return {
        "id": prompt_id,
        "category": "simple_qa",
        "expected_tier": "low",
        "target_difficulty": 0.05,
        "has_tools": False,
        "consecutive_tool_errors": 0,
        "turn_index": 1,
        "messages": [{"role": "user", "content": "What does HTTP 404 mean?"}],
    }


def write_prompts(path: Path, prompts: list[dict]) -> Path:
    path.write_text(
        "\n".join(json.dumps(prompt, sort_keys=True) for prompt in prompts) + "\n",
        encoding="utf-8",
    )
    return path


def four_domain_prompts() -> list[dict]:
    """Twelve prompts covering every domain and band, three tools with activity."""
    categories = {
        "coding": "bug_fix",
        "reasoning": "distributed_systems_design",
        "tools": "tool_session",
        "general": "simple_qa",
    }
    prompts = []
    for domain, category in categories.items():
        for index, difficulty in enumerate((0.1, 0.5, 0.8)):
            messages = [{"role": "user", "content": "%s task %d" % (domain, index)}]
            if domain == "tools":
                messages.append({"role": "tool", "content": "list_dir returned docs/"})
            prompts.append(
                {
                    "id": "%s-%d" % (domain[:3], index),
                    "category": category,
                    "expected_tier": "medium",
                    "target_difficulty": difficulty,
                    "has_tools": domain == "tools",
                    "consecutive_tool_errors": 0,
                    "turn_index": 2,
                    "messages": messages,
                }
            )
    return prompts


def graded_report(model: str, prompt_ids: list[str], domain: str = "tools") -> dict:
    rows = []
    for prompt_id in prompt_ids:
        scores = [0.5, 0.7, 0.9]
        rows.append(
            {
                "id": prompt_id,
                "model": model,
                "selected_model": model,
                "domain": domain,
                "status": 200,
                "finish_reason": "stop",
                "quality": 0.7,
                "judge_scores": scores,
                "error": None,
            }
        )
    return {
        "schema_version": "nuri-model-evaluation-v1",
        "dry_run": False,
        "judge_models": ["judge/one", "judge/two", "judge/three"],
        "results": rows,
    }


def submission_with_claim(path: Path, served_model: str | None) -> Path:
    payload = json.loads((SUBMISSIONS / "known_good.json").read_text(encoding="utf-8"))
    payload["metadata"] = {"served_model": served_model}
    path.write_text(json.dumps(payload), encoding="utf-8")
    return path


class ToolCoverageTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.addCleanup(self.directory.cleanup)

    def build(self, **kwargs):
        arguments = {
            "prompts_path": HOLDOUT,
            "pools": [("checkout", REPO_ROOT / "config" / "nuri-models.yaml")],
            "report_paths": [],
            "tasks_path": TASKS,
            "submission_path": None,
            "limit": None,
            "sample_mode": "coverage",
        }
        arguments.update(kwargs)
        return tool_coverage.build_report(**arguments)

    # -- sample selection ------------------------------------------------------

    def test_default_sample_is_the_lifecycle_coverage_plan(self):
        report = self.build(limit=12)
        sample = report["sample"]
        self.assertEqual(sample["mode"], "coverage")
        self.assertEqual(sample["limit"], 12)
        self.assertEqual(sample["sampled"], 12)
        self.assertEqual(sample["tool_labelled"], 3)
        self.assertTrue(sample["complete"])
        self.assertEqual(sample["shortfalls"], [])
        self.assertEqual(len(sample["planned"]["domains"]), 4)

    def test_balanced_comparison_is_kept_explicitly(self):
        report = self.build(limit=12)
        comparison = report["comparison"]
        self.assertEqual(comparison["mode"], "balanced")
        self.assertEqual(comparison["sampled"], 12)
        self.assertEqual(comparison["tool_labelled"], 0)

    def test_balanced_mode_makes_the_tier_round_robin_primary(self):
        report = self.build(limit=12, sample_mode="balanced")
        self.assertEqual(report["sample"]["mode"], "balanced")
        self.assertEqual(report["comparison"]["mode"], "coverage")
        self.assertEqual(report["comparison"]["tool_labelled"], 3)
        self.assertEqual(
            report["sample"]["selected_ids"],
            sorted(str(p["id"]) for p in latency.balanced_sample(latency.load_prompts(HOLDOUT), 12)),
        )

    def test_coverage_matches_the_lifecycle_plan(self):
        report = self.build(limit=12)
        prompts = latency.load_prompts(HOLDOUT)
        expected, _ = coverage_sample(list(prompts), 12)
        self.assertEqual(
            sorted(str(p["id"]) for p in expected),
            sorted(report["sample"]["selected_ids"]),
        )

    def test_full_mode_uses_the_whole_holdout(self):
        report = self.build(limit=None)
        self.assertEqual(report["sample"]["sampled"], 300)
        self.assertEqual(report["sample"]["tool_labelled"], 25)
        self.assertEqual(report["sample"]["tool_executable"], 0)
        self.assertEqual(report["sample"]["non_tool_control"], 275)

    # -- labels vs execution ---------------------------------------------------

    def test_a_tools_label_alone_is_not_an_executable_task(self):
        prompts = write_prompts(self.root / "prompts.jsonl", [tool_prompt("p-1")])
        report = self.build(prompts_path=prompts, limit=10)
        self.assertEqual(report["sample"]["tool_labelled"], 1)
        self.assertEqual(report["sample"]["tool_declared"], 1)
        self.assertEqual(report["sample"]["tool_executable"], 0)
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertIn("no_executable_tool_task", codes)

    def test_declared_tool_schema_is_not_execution_evidence(self):
        prompt = tool_prompt("p-1")
        prompt["tools"] = [{"name": "shell", "input_schema": {"type": "object"}}]
        prompts = write_prompts(self.root / "prompts.jsonl", [prompt])
        activity = tool_coverage.tool_activity(prompt)
        self.assertTrue(activity["declared"])
        self.assertFalse(activity["observed"])
        report = self.build(prompts_path=prompts, limit=10)
        self.assertEqual(report["sample"]["tool_executable"], 0)

    def test_observed_tool_activity_makes_a_task_executable(self):
        prompts = write_prompts(self.root / "prompts.jsonl", [tool_prompt("p-1", observed=True)])
        report = self.build(prompts_path=prompts, limit=10)
        self.assertEqual(report["sample"]["tool_executable"], 1)
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertNotIn("no_executable_tool_task", codes)

    # -- per-entry evidence ----------------------------------------------------

    def test_pool_entry_without_tools_skill_is_unmeasured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report = self.build(pools=[("checkout", pool)])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_evidence"], "unmeasured")
        self.assertIsNone(row["tools_skill"])
        self.assertEqual(row["tools_measurement"], "deferred")

    def test_numeric_tools_skill_without_report_stays_provisional(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5, "tools": 0.8})})
        report = self.build(pools=[("checkout", pool)])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_evidence"], "provisional")
        self.assertEqual(row["tools_skill"], 0.8)

    def test_verified_report_marks_the_entry_measured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(graded_report(MODEL, ["p-1", "p-2", "p-3"])), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_evidence"], "measured")
        self.assertEqual(row["verified_tools_grades"], 3)
        self.assertEqual(row["tools_measurement"], "verified")

    def test_two_graded_prompts_are_not_measured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(graded_report(MODEL, ["p-1", "p-2"])), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_evidence"], "unmeasured")
        self.assertEqual(row["verified_tools_grades"], 0)

    def test_dry_run_report_is_never_measured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        payload = graded_report(MODEL, ["p-1", "p-2", "p-3"])
        payload["dry_run"] = True
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(payload), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        self.assertEqual(report["snapshots"][0]["entries"][0]["tools_evidence"], "unmeasured")

    def test_missing_grade_is_not_a_missing_prompt(self):
        prompts = write_prompts(self.root / "prompts.jsonl", [tool_prompt("p-1"), control_prompt("p-2")])
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report = self.build(prompts_path=prompts, pools=[("checkout", pool)], limit=10)
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["deferred_reason"], "missing_grade_evidence")
        self.assertEqual(report["sample"]["tool_labelled"], 1)

    def test_no_prompt_is_reported_separately_from_missing_grades(self):
        prompts = write_prompts(self.root / "prompts.jsonl", [control_prompt("p-1")])
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report = self.build(prompts_path=prompts, pools=[("checkout", pool)], limit=10)
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["deferred_reason"], "no_tool_prompt_in_sample")
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertIn("no_tool_prompt_in_sample", codes)

    def test_refusal_only_and_disabled_entries_stay_separate(self):
        pool = write_pool(
            self.root / "pool.yaml",
            {
                MODEL: entry(skills={"coding": 0.5}, refusal_only=True),
                "synthetic/model-b": entry(enabled=False, skills={"coding": 0.5}),
            },
        )
        report = self.build(pools=[("checkout", pool)])
        rows = {row["model_id"]: row for row in report["snapshots"][0]["entries"]}
        self.assertEqual(rows[MODEL]["serving"], "enabled")
        self.assertTrue(rows[MODEL]["refusal_only"])
        self.assertEqual(rows[MODEL]["deferred_reason"], "refusal_gated")
        self.assertEqual(rows["synthetic/model-b"]["serving"], "disabled")
        self.assertEqual(rows["synthetic/model-b"]["deferred_reason"], "disabled_in_pool")
        self.assertEqual(report["snapshots"][0]["enabled"], 1)

    def test_refusal_only_entry_is_deferred_as_refusal_gated(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5}, refusal_only=True)})
        report = self.build(pools=[("checkout", pool)])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["deferred_reason"], "refusal_gated")
        self.assertEqual(report["calibration_plan"]["targets"], [])

    # -- credited answers vs grades ---------------------------------------------

    def test_credited_answers_reject_reroutes_unknown_identity_and_truncation(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        payload = graded_report(MODEL, ["p-1", "p-2", "p-3"])
        payload["results"].extend(
            [
                {**payload["results"][0], "id": "p-rerouted", "selected_model": "synthetic/model-b"},
                {**payload["results"][0], "id": "p-unknown", "selected_model": None},
                {**payload["results"][0], "id": "p-truncated", "finish_reason": "length"},
                {**payload["results"][0], "id": "p-ok", "finish_reason": "stop"},
            ]
        )
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(payload), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_rows_seen"], 7)
        self.assertEqual(row["tools_credited"], 4)
        self.assertEqual(row["tools_rejected"], 3)

    def test_credited_answers_require_a_completed_stop_finish_reason(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        payload = graded_report(MODEL, ["p-1"])
        base = payload["results"][0]
        missing = {key: value for key, value in base.items() if key != "finish_reason"}
        missing["id"] = "p-missing"
        payload["results"] = [
            base,
            missing,
            {**base, "id": "p-null", "finish_reason": None},
            {**base, "id": "p-filtered", "finish_reason": "content_filter"},
            {**base, "id": "p-end-turn", "finish_reason": "end_turn"},
        ]
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(payload), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_rows_seen"], 5)
        self.assertEqual(row["tools_credited"], 2)
        self.assertEqual(row["tools_rejected"], 3)
        self.assertEqual(row["verified_tools_grades"], 0)

    def census_rows(self, rows: list[dict]) -> dict[str, dict[str, int]]:
        payload = graded_report(MODEL, ["p-base"])
        payload["results"] = rows or payload["results"]
        return tool_coverage.tools_row_census([payload])

    def test_credited_answers_follow_the_coverage_owner_completion_rule(self):
        base = graded_report(MODEL, ["p-1"])["results"][0]
        cases = {
            "p-stop": ({"finish_reason": "stop"}, True),
            "p-end-turn": ({"finish_reason": "end_turn"}, True),
            "p-claimed-stop": ({"finish_reason": "stop", "answer_complete": True}, True),
            "p-empty": ({"finish_reason": ""}, False),
            "p-tool-calls": ({"finish_reason": "tool_calls"}, False),
            "p-length": ({"finish_reason": "length"}, False),
            "p-null": ({"finish_reason": None}, False),
            "p-missing": ({"finish_reason": None, "id": "p-missing"}, False),
            "p-unclaimed-stop": ({"finish_reason": "stop", "answer_complete": False}, False),
            "p-null-claim": ({"finish_reason": "stop", "answer_complete": None}, False),
            "p-reasonless-claim": ({"finish_reason": None, "answer_complete": True}, False),
        }
        rows = []
        expected = {}
        for prompt_id, (override, credited) in cases.items():
            row = {**base, **override, "id": prompt_id}
            if prompt_id == "p-missing":
                row.pop("finish_reason")
            rows.append(row)
            expected[prompt_id] = credited
        census = self.census_rows(rows)[MODEL]
        self.assertEqual(census["rows"], len(cases))
        self.assertEqual(census["credited"], sum(1 for credited in expected.values() if credited))
        self.assertEqual(census["rejected"], sum(1 for credited in expected.values() if not credited))
        for row in rows:
            self.assertEqual(
                coverage.actor.row_claims_complete_answer(row),
                expected[row["id"]],
                row["id"],
            )

    def test_credited_answers_require_an_exact_200_status(self):
        base = graded_report(MODEL, ["p-1"])["results"][0]
        rows = [
            {**base, "id": "p-200", "status": 200},
            {**base, "id": "p-absent"},
            {**base, "id": "p-201", "status": 201},
            {**base, "id": "p-204", "status": 204},
            {**base, "id": "p-500", "status": 500},
            {**base, "id": "p-string", "status": "200"},
            {**base, "id": "p-bool", "status": True},
            {**base, "id": "p-null", "status": None},
        ]
        rows[1].pop("status")
        census = self.census_rows(rows)[MODEL]
        self.assertEqual(census["rows"], 8)
        self.assertEqual(census["credited"], 2)
        self.assertEqual(census["rejected"], 6)
        for row in rows:
            owner_status = row.get("status", 200) == 200
            self.assertEqual(owner_status, row["id"] in {"p-200", "p-absent"}, row["id"])

    def test_credited_answers_require_the_exact_selected_model(self):
        base = graded_report(MODEL, ["p-1"])["results"][0]
        rows = [
            {**base, "id": "p-exact", "selected_model": MODEL},
            {**base, "id": "p-absent"},
            {**base, "id": "p-null", "selected_model": None},
            {**base, "id": "p-empty", "selected_model": ""},
            {**base, "id": "p-padded", "selected_model": " %s " % MODEL},
            {**base, "id": "p-rerouted", "selected_model": "synthetic/model-b"},
        ]
        rows[1].pop("selected_model")
        census = self.census_rows(rows)[MODEL]
        self.assertEqual(census["rows"], 6)
        self.assertEqual(census["credited"], 1)
        self.assertEqual(census["rejected"], 5)
        for row in rows:
            self.assertEqual(row.get("selected_model") == MODEL, row["id"] == "p-exact", row["id"])
            self.assertEqual(
                coverage.valid_graded_row(row, MODEL), row["id"] == "p-exact", row["id"]
            )

    def test_successful_answers_are_counted_apart_from_verified_grades(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        payload = graded_report(MODEL, ["p-1", "p-2", "p-3"])
        payload["results"].append(
            {
                "id": "p-4",
                "model": MODEL,
                "selected_model": MODEL,
                "domain": "tools",
                "status": 500,
                "finish_reason": "stop",
                "quality": 0.0,
                "judge_scores": [0.0, 0.0, 0.0],
                "error": "upstream refused",
            }
        )
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(payload), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_rows_seen"], 4)
        self.assertEqual(row["tools_credited"], 3)
        self.assertEqual(row["verified_tools_grades"], 0)
        self.assertEqual(row["tools_evidence"], "unmeasured")

    # -- snapshot comparison ---------------------------------------------------

    def test_snapshots_are_compared_by_revision_and_domain_evidence(self):
        first = write_pool(self.root / "one.yaml", {MODEL: entry(skills={"coding": 0.5})})
        second = write_pool(
            self.root / "two.yaml",
            {MODEL: entry(skills={"coding": 0.5, "tools": 0.9}), "synthetic/model-b": entry()},
        )
        report = self.build(pools=[("checkout", first), ("proposed", second)])
        difference = report["snapshot_differences"][0]
        self.assertFalse(difference["revision_matches"])
        self.assertTrue(difference["sample_matches"])
        self.assertEqual(difference["added_models"], ["synthetic/model-b"])
        self.assertEqual(difference["tools_evidence_changed"][MODEL]["to"], "provisional")
        self.assertEqual(
            difference["domain_skills_changed"][MODEL]["tools"], {"from": None, "to": 0.9}
        )

    def test_identical_revisions_are_reported_as_matching(self):
        first = write_pool(self.root / "one.yaml", {MODEL: entry(skills={"coding": 0.5})})
        second = write_pool(self.root / "two.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report = self.build(pools=[("checkout", first), ("mounted", second)])
        difference = report["snapshot_differences"][0]
        self.assertTrue(difference["revision_matches"])
        self.assertEqual(difference["added_models"], [])
        self.assertEqual(difference["tools_evidence_changed"], {})

    # -- pilot ------------------------------------------------------------------

    def test_pilot_without_submission_reports_unknown_execution(self):
        report = self.build()
        pilot = report["pilot"]
        self.assertIsNone(pilot["verified_executions"])
        self.assertIsNone(pilot["control_verified"])
        self.assertFalse(pilot["execution_verified"])
        self.assertFalse(pilot["binding_attested"])
        self.assertEqual(pilot["binding_attestation"], "unknown")
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertIn("no_execution_evidence", codes)

    def test_known_good_submission_verifies_execution_but_never_serving(self):
        report = self.build(submission_path=SUBMISSIONS / "known_good.json")
        pilot = report["pilot"]
        self.assertEqual(pilot["verified_executions"], 1)
        self.assertEqual(pilot["successful_tool_calls"], 2)
        self.assertTrue(pilot["control_verified"])
        self.assertTrue(pilot["execution_verified"])
        self.assertFalse(pilot["binding_attested"])
        self.assertFalse(pilot["tool_task_win"]["verified"])
        self.assertIn("no_served_model_claim", pilot["tool_task_win"]["reasons"])

    def test_tool_task_win_needs_an_enabled_claimed_model(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        report = self.build(pools=[("checkout", pool)], submission_path=submission)
        pilot = report["pilot"]
        self.assertTrue(pilot["tool_task_win"]["verified"])
        self.assertEqual(pilot["claimed_served_model"], MODEL)
        self.assertFalse(pilot["binding_attested"])
        self.assertEqual(report["snapshots"][0]["entries"][0]["execution_verified"], True)

    def test_tool_task_win_rejects_a_refusal_only_claim(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5}, refusal_only=True)})
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        report = self.build(pools=[("checkout", pool)], submission_path=submission)
        self.assertFalse(report["pilot"]["tool_task_win"]["verified"])
        self.assertIn("claimed_model_refusal_only", report["pilot"]["tool_task_win"]["reasons"])

    def test_tool_task_win_rejects_an_unknown_claim(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        submission = submission_with_claim(self.root / "submission.json", "synthetic/model-z")
        report = self.build(pools=[("checkout", pool)], submission_path=submission)
        self.assertFalse(report["pilot"]["tool_task_win"]["verified"])
        self.assertIn("claimed_model_not_enabled", report["pilot"]["tool_task_win"]["reasons"])

    def test_prose_grades_cannot_remove_a_target(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(graded_report(MODEL, ["p-1", "p-2", "p-3"])), encoding="utf-8")
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path], limit=12)
        targets = report["calibration_plan"]["targets"]
        self.assertEqual([target["model_id"] for target in targets], [MODEL])
        self.assertEqual(targets[0]["prose_grades"], 3)
        self.assertFalse(targets[0]["execution_verified"])
        self.assertFalse(targets[0]["binding_attested"])

    # -- budget ------------------------------------------------------------------

    def test_budget_covers_targets_auto_and_judges_per_answer(self):
        report = self.build(limit=12)
        plan = report["calibration_plan"]
        self.assertTrue(plan["dry_run"])
        self.assertFalse(plan["authorized"])
        self.assertEqual(plan["spend_usd"], 0.0)
        per_model = plan["tool_prompts_per_model"]
        self.assertEqual(per_model, 3)
        runs = len(plan["targets"])
        self.assertEqual(plan["budget"]["target_requests"], per_model * runs)
        self.assertEqual(plan["budget"]["auto_requests"], per_model * runs)
        self.assertEqual(plan["budget"]["answers"], 2 * per_model * runs)
        self.assertEqual(plan["budget"]["judge_requests"], 3 * 2 * per_model * runs)
        self.assertEqual(plan["budget"]["total_requests"], 2 * per_model * runs * 4)
        tokens = plan["budget"]["tokens"]
        self.assertGreater(tokens["prompt_tokens"], 0)
        prompts = {str(p["id"]): p for p in latency.load_prompts(HOLDOUT)}
        tool_ids = report["sample"]["tool_prompt_ids"]
        self.assertEqual(
            tokens["prompt_tokens"],
            sum(eval_model._input_tokens(prompts[i]) for i in tool_ids) * 2 * runs,
        )
        self.assertEqual(tokens["max_output_tokens_total"], 2 * per_model * runs * 1024)
        self.assertEqual(tokens["max_output_tokens_per_answer"], 1024)
        self.assertEqual(tokens["judge_max_output_tokens"], 512)
        unknown = plan["budget"]["unknown"]
        self.assertEqual(unknown["judge_cost_usd"], None)
        self.assertEqual(unknown["auto_cost_usd"], None)
        self.assertEqual(unknown["retry_count"], 0)
        self.assertIsNone(unknown["retry_amplification"])
        self.assertIsNone(unknown["rate_limit_backoff"])

    def test_budget_reports_and_matches_the_selected_sample_limit(self):
        short = self.build(limit=12)["calibration_plan"]
        default = self.build(limit=30)["calibration_plan"]
        self.assertEqual(short["tool_prompts_per_model"], 3)
        self.assertEqual(default["tool_prompts_per_model"], 7)
        self.assertEqual(short["budget"]["sample_limit"], 12)
        self.assertEqual(default["budget"]["sample_limit"], 30)
        self.assertEqual(short["budget"]["sample_mode"], "coverage")
        self.assertEqual(short["budget"]["auto_requests"], 3 * len(short["targets"]))
        self.assertEqual(default["budget"]["auto_requests"], 7 * len(default["targets"]))
        self.assertIn("--sample coverage --limit 12", short["operator_action"])
        self.assertIn("--sample coverage --limit 30", default["operator_action"])
        self.assertIn("eval_model.py defaults to --limit 30", short["operator_action"])

    def test_balanced_sample_budgets_no_tool_prompts_and_says_so(self):
        report = self.build(limit=12, sample_mode="balanced")
        plan = report["calibration_plan"]
        self.assertEqual(report["sample"]["tool_labelled"], 0)
        self.assertEqual(plan["tool_prompts_per_model"], 0)
        self.assertEqual(plan["budget"]["sample_mode"], "balanced")
        self.assertEqual(plan["budget"]["answers"], 0)
        self.assertEqual(plan["budget"]["total_requests"], 0)
        self.assertEqual(plan["budget"]["target_upper_bound_usd"], 0.0)
        self.assertIn("no tools prompt", plan["operator_action"])
        self.assertIn("--sample coverage", plan["operator_action"])
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertIn("no_tool_prompt_in_sample", codes)
        markdown = tool_coverage.render_markdown(report)
        self.assertIn("no tools prompt", markdown)

    def test_budget_counts_auto_once_per_prescribed_target_run(self):
        pool = write_pool(
            self.root / "pool.yaml", {MODEL: entry(), "synthetic/model-b": entry()}
        )
        prompts = write_prompts(self.root / "prompts.jsonl", four_domain_prompts())
        report = self.build(prompts_path=prompts, pools=[("checkout", pool)], limit=12)
        plan = report["calibration_plan"]
        self.assertEqual(len(plan["targets"]), 2)
        self.assertEqual(plan["tool_prompts_per_model"], 3)
        budget = plan["budget"]
        # One eval_model.py run per target; each run appends the Auto route.
        self.assertEqual(budget["target_requests"], 6)
        self.assertEqual(budget["auto_requests"], 6)
        self.assertEqual(budget["answers"], 12)
        self.assertEqual(budget["judge_requests"], 36)
        self.assertEqual(budget["total_requests"], 48)
        tool_prompts = [p for p in four_domain_prompts() if p["category"] == "tool_session"]
        self.assertEqual(
            budget["tokens"]["prompt_tokens"],
            sum(eval_model._input_tokens(p) for p in tool_prompts) * 4,
        )
        self.assertEqual(budget["tokens"]["max_output_tokens_total"], 12 * 1024)
        self.assertIn("Auto", plan["operator_action"])
        self.assertIn("--sample coverage --limit 12", plan["operator_action"])
        self.assertNotIn("--all-enabled, which", plan["operator_action"].split("do not use")[0])

    def test_operator_action_prescribes_a_per_target_model_run(self):
        # eval_model.py exits 2 without --model or --all-enabled, and the
        # per-target Auto budget (auto_requests = per_model * runs) only holds
        # for per-target --model runs, so the prescription must carry --model.
        plan = self.build(limit=12)["calibration_plan"]
        action = plan["operator_action"]
        self.assertIn("eval_model.py --model <target_id> --sample coverage --limit 12", action)
        self.assertIn("--sample", action)
        self.assertIn("--limit", action)
        self.assertIn("once per target", action)
        self.assertIn("--all-enabled", action)
        self.assertNotRegex(action, r"eval_model\.py --all-enabled")
        self.assertRegex(action, r"not --all-enabled|never --all-enabled|do not use --all-enabled")
        self.assertIn("--evaluation-report", action)
        target_runs = plan["budget"]["auto_requests"] == plan["tool_prompts_per_model"] * len(plan["targets"])
        self.assertTrue(target_runs)

    def test_disabled_or_refusal_only_entry_with_grades_is_measured(self):
        # A deferred reason applies only to an entry that is not measured:
        # verified grades promote a disabled or refusal-only entry too.
        pool = write_pool(
            self.root / "pool.yaml",
            {
                MODEL: entry(enabled=False),
                "synthetic/model-b": entry(refusal_only=True),
                "synthetic/model-c": entry(),
            },
        )
        report_path = self.root / "report.json"
        results = graded_report(MODEL, ["a", "b", "c"])["results"] + graded_report(
            "synthetic/model-b", ["a", "b", "c"]
        )["results"]
        document = graded_report(MODEL, ["a", "b", "c"])
        document["results"] = results
        report_path.write_text(json.dumps(document), encoding="utf-8")
        report = self.build(
            pools=[("checkout", pool)],
            report_paths=[report_path],
            limit=12,
        )
        rows = {row["model_id"]: row for row in report["snapshots"][0]["entries"]}
        for model in (MODEL, "synthetic/model-b"):
            self.assertEqual(rows[model]["tools_evidence"], "measured", model)
            self.assertEqual(rows[model]["tools_measurement"], "verified", model)
            self.assertIsNone(rows[model]["deferred_reason"], model)
        self.assertEqual(rows[MODEL]["serving"], "disabled")
        self.assertTrue(rows["synthetic/model-b"]["refusal_only"])
        self.assertEqual(rows["synthetic/model-c"]["tools_evidence"], "unmeasured")
        self.assertEqual(rows["synthetic/model-c"]["deferred_reason"], "missing_grade_evidence")
        # Grades do not make a non-serving entry a calibration target.
        targets = [target["model_id"] for target in report["calibration_plan"]["targets"]]
        self.assertEqual(targets, ["synthetic/model-c"])

    def test_budget_with_no_eligible_target_sizes_nothing(self):
        pool = write_pool(
            self.root / "pool.yaml",
            {MODEL: entry(refusal_only=True), "synthetic/model-b": entry(enabled=False)},
        )
        report = self.build(pools=[("checkout", pool)], limit=12)
        plan = report["calibration_plan"]
        self.assertEqual(plan["targets"], [])
        budget = plan["budget"]
        self.assertEqual(budget["target_requests"], 0)
        self.assertEqual(budget["auto_requests"], 0)
        self.assertEqual(budget["answers"], 0)
        self.assertEqual(budget["judge_requests"], 0)
        self.assertEqual(budget["total_requests"], 0)
        self.assertEqual(budget["tokens"]["prompt_tokens"], 0)
        self.assertEqual(budget["tokens"]["max_output_tokens_total"], 0)
        self.assertEqual(budget["target_upper_bound_usd"], 0.0)
        self.assertIn("sizes nothing", plan["operator_action"])

    def test_calibration_plan_skips_disabled_and_refusal_only_entries(self):
        pool = write_pool(
            self.root / "pool.yaml",
            {
                MODEL: entry(skills={"coding": 0.5}),
                "synthetic/model-b": entry(enabled=False),
                "synthetic/model-c": entry(skills={"coding": 0.5}, refusal_only=True),
            },
        )
        report = self.build(pools=[("checkout", pool)], limit=12)
        self.assertEqual([target["model_id"] for target in report["calibration_plan"]["targets"]], [MODEL])

    # -- misc ---------------------------------------------------------------------

    def test_report_is_deterministic_and_carries_no_timestamp(self):
        first = json.dumps(self.build(), sort_keys=True)
        second = json.dumps(self.build(), sort_keys=True)
        self.assertEqual(first, second)
        self.assertNotIn("created_at", first)

    def test_check_reads_only_and_never_calls_the_network(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        before = sha256(pool)
        with patch("urllib.request.urlopen", side_effect=AssertionError("network used")):
            report = self.build(pools=[("checkout", pool)])
        self.assertEqual(sha256(pool), before)
        self.assertTrue(report["read_only"])
        self.assertFalse(report["network"])
        self.assertFalse(report["score_writes"])

    def test_exit_codes_report_gaps_and_input_errors(self):
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            code = tool_coverage.main(["--json-out", str(self.root / "out.json")])
        self.assertEqual(code, 2)
        self.assertEqual(tool_coverage.main(["--pool", "missing-equals"]), 1)
        self.assertEqual(tool_coverage.main(["--prompts", str(self.root / "absent.jsonl")]), 1)

    def test_complete_coverage_exits_zero(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        prompts = write_prompts(self.root / "prompts.jsonl", four_domain_prompts())
        report_path = self.root / "report.json"
        report_path.write_text(json.dumps(graded_report(MODEL, ["too-0", "too-1", "too-2"])), encoding="utf-8")
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            code = tool_coverage.main(
                [
                    "--prompts", str(prompts),
                    "--pool", "checkout=%s" % pool,
                    "--evaluation-report", str(report_path),
                    "--submission", str(submission),
                    "--full",
                    "--json-out", str(self.root / "out.json"),
                ]
            )
        self.assertEqual(code, 0)

    # -- output paths and CLI exit codes -----------------------------------------

    def alias_fixture(self):
        """Inputs entirely inside the temp dir, so a bad write cannot touch the repo."""
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry()})
        prompts = write_prompts(self.root / "prompts.jsonl", four_domain_prompts())
        report_path = self.root / "report.json"
        report_path.write_text(
            json.dumps(graded_report(MODEL, ["too-0", "too-1", "too-2"])), encoding="utf-8"
        )
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        tasks = self.root / "tasks.json"
        tasks.write_bytes(TASKS.read_bytes())
        # The manifest resolves its fixtures relative to its own directory.
        shutil.copytree(TASKS.parent / "fixtures", self.root / "fixtures", dirs_exist_ok=True)
        base = [
            "--prompts", str(prompts),
            "--pool", "checkout=%s" % pool,
            "--evaluation-report", str(report_path),
            "--submission", str(submission),
            "--tasks", str(tasks),
            "--full",
        ]
        return base, [pool, prompts, report_path, submission, tasks]

    def test_output_paths_must_not_alias_inputs_or_each_other(self):
        for flag in ("--json-out", "--markdown-out"):
            for index in range(5):
                base, inputs = self.alias_fixture()
                before = {path: sha256(path) for path in inputs}
                stdout = io.StringIO()
                with redirect_stdout(stdout):
                    code = tool_coverage.main(base + [flag, str(inputs[index])])
                self.assertEqual(code, 1, (flag, inputs[index]))
                for path, digest in before.items():
                    self.assertEqual(sha256(path), digest, (flag, path))
        base, inputs = self.alias_fixture()
        out = self.root / "out.json"
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            code = tool_coverage.main(
                base + ["--json-out", str(out), "--markdown-out", str(out)]
            )
        self.assertEqual(code, 1)
        self.assertFalse(out.exists())
        for path in inputs:
            self.assertTrue(path.exists(), path)

    def test_output_path_guards_catch_symlinks_hard_links_and_resolved_aliases(self):
        base, inputs = self.alias_fixture()
        pool, report_path = inputs[0], inputs[2]
        before = {path: sha256(path) for path in inputs}
        link = self.root / "link.yaml"
        link.symlink_to(pool)
        hard = self.root / "hard.json"
        os.link(report_path, hard)
        resolved = self.root / "sub" / ".." / "pool.yaml"
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            for target in (link, hard, resolved):
                self.assertEqual(
                    tool_coverage.main(base + ["--json-out", str(target)]), 1, target
                )
            self.assertEqual(
                tool_coverage.main(base + ["--markdown-out", str(link)]), 1
            )
        for path, digest in before.items():
            self.assertEqual(sha256(path), digest, path)

    def test_reports_may_overwrite_an_earlier_report_at_the_same_output_path(self):
        base, _ = self.alias_fixture()
        out = self.root / "out.json"
        out.write_text("stale report\n", encoding="utf-8")
        markdown = self.root / "out.md"
        markdown.write_text("stale markdown\n", encoding="utf-8")
        code = tool_coverage.main(
            base + ["--json-out", str(out), "--markdown-out", str(markdown)]
        )
        self.assertEqual(code, 0)  # this fixture is coverage complete
        report = json.loads(out.read_text(encoding="utf-8"))
        self.assertEqual(report["schema_version"], "nuri-tool-coverage-v1")
        self.assertIn("# Nuri tool-skill coverage", markdown.read_text(encoding="utf-8"))

    def test_argument_errors_exit_one_and_help_exits_zero(self):
        for argv in (["--sample", "unsupported"], ["--limit", "not-an-int"], ["--nope"]):
            with self.assertRaises(SystemExit) as caught:
                tool_coverage.main(argv)
            self.assertEqual(caught.exception.code, 1, argv)
        stdout = io.StringIO()
        with redirect_stdout(stdout), self.assertRaises(SystemExit) as caught:
            tool_coverage.main(["--help"])
        self.assertEqual(caught.exception.code, 0)
        self.assertIn("--sample", stdout.getvalue())

    def test_real_pool_records_no_tools_skill_for_enabled_entries(self):
        report = self.build(limit=12)
        snapshot = report["snapshots"][0]
        self.assertEqual(snapshot["enabled_tools_skill_present"], 0)
        self.assertEqual(snapshot["enabled_tools_skill_missing"], snapshot["enabled"])
        self.assertEqual(snapshot["enabled_measured"], 0)

    def test_markdown_lists_the_missing_coverage(self):
        markdown = tool_coverage.render_markdown(self.build(limit=12))
        self.assertIn("Missing coverage", markdown)
        self.assertIn("no_executable_tool_task", markdown)
        self.assertIn("Calibration (dry run, not authorized)", markdown)
        self.assertIn("Credited answers are not verified grades", markdown)


if __name__ == "__main__":
    unittest.main()
