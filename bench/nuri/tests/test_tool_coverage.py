from __future__ import annotations

import hashlib
import io
import json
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

import latency  # noqa: E402
import tool_coverage  # noqa: E402

HOLDOUT = NURI_ROOT / "holdout" / "prompts.jsonl"
TASKS = NURI_ROOT / "repo_tasks" / "tasks.json"
SUBMISSIONS = NURI_ROOT / "repo_tasks" / "submissions"
MODEL = "synthetic/model-a"


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def pool_yaml(models: dict) -> str:
    payload = {"schema_version": "nuri_live_pool_v1", "models": models}
    return yaml.safe_dump(payload, sort_keys=True)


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
            "limit": 30,
        }
        arguments.update(kwargs)
        return tool_coverage.build_report(**arguments)

    def test_short_sample_has_no_tool_prompt_and_keeps_the_control(self):
        report = self.build()
        sample = report["sample"]
        self.assertEqual(sample["mode"], "short")
        self.assertEqual(sample["sampled"], 30)
        self.assertEqual(sample["tool_labelled"], 0)
        self.assertEqual(sample["tool_executable"], 0)
        self.assertEqual(sample["non_tool_control"], 30)

    def test_full_holdout_keeps_every_tool_prompt_and_the_control(self):
        report = self.build(limit=300)
        sample = report["sample"]
        self.assertEqual(sample["mode"], "full")
        self.assertEqual(sample["tool_labelled"], 25)
        self.assertEqual(sample["tool_declared"], 25)
        self.assertEqual(sample["tool_executable"], 0)
        self.assertEqual(sample["non_tool_control"], 275)

    def test_sampler_is_the_evaluator_sampler(self):
        report = self.build(limit=60)
        expected = latency.balanced_sample(latency.load_prompts(HOLDOUT), 60)
        self.assertEqual(
            report["sample"]["tool_prompt_ids"],
            sorted(str(prompt["id"]) for prompt in expected if prompt["category"] == "tool_session"),
        )
        self.assertEqual(report["sample"]["sampled"], 60)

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
        self.assertEqual(report["snapshots"][0]["enabled_provisional"], 1)

    def test_verified_report_marks_the_entry_measured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report_path = self.root / "report.json"
        report_path.write_text(
            json.dumps(graded_report(MODEL, ["p-1", "p-2", "p-3"])), encoding="utf-8"
        )
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["tools_evidence"], "measured")
        self.assertEqual(row["verified_tools_grades"], 3)
        self.assertEqual(row["tools_measurement"], "verified")

    def test_two_graded_prompts_are_not_measured(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        report_path = self.root / "report.json"
        report_path.write_text(
            json.dumps(graded_report(MODEL, ["p-1", "p-2"])), encoding="utf-8"
        )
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
        self.assertEqual(rows["synthetic/model-b"]["serving"], "disabled")
        self.assertEqual(rows["synthetic/model-b"]["deferred_reason"], "disabled_in_pool")
        self.assertEqual(report["snapshots"][0]["enabled"], 1)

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

    def test_pilot_without_submission_reports_unknown_execution(self):
        report = self.build()
        pilot = report["pilot"]
        self.assertIsNone(pilot["verified_executions"])
        self.assertIsNone(pilot["control_verified"])
        codes = {gap["code"] for gap in report["missing_coverage"]}
        self.assertIn("no_execution_evidence", codes)

    def test_known_good_submission_verifies_the_execution_and_the_control(self):
        report = self.build(submission_path=SUBMISSIONS / "known_good.json")
        pilot = report["pilot"]
        self.assertEqual(pilot["verified_executions"], 1)
        self.assertEqual(pilot["successful_tool_calls"], 2)
        self.assertTrue(pilot["control_verified"])
        self.assertFalse(pilot["tool_task_win"]["verified"])
        self.assertIn("no_served_model_claim", pilot["tool_task_win"]["reasons"])

    def test_refusal_only_entry_is_deferred_as_refusal_gated(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5}, refusal_only=True)})
        report = self.build(pools=[("checkout", pool)])
        row = report["snapshots"][0]["entries"][0]
        self.assertEqual(row["deferred_reason"], "refusal_gated")
        self.assertEqual(report["calibration_plan"]["targets"], [])

    def test_calibration_plan_skips_disabled_and_measured_entries(self):
        pool = write_pool(
            self.root / "pool.yaml",
            {
                MODEL: entry(skills={"coding": 0.5}),
                "synthetic/model-b": entry(enabled=False),
                "synthetic/model-c": entry(skills={"coding": 0.5}),
            },
        )
        report_path = self.root / "report.json"
        report_path.write_text(
            json.dumps(graded_report("synthetic/model-c", ["p-1", "p-2", "p-3"])), encoding="utf-8"
        )
        report = self.build(pools=[("checkout", pool)], report_paths=[report_path], limit=300)
        self.assertEqual(report["calibration_plan"]["targets"], [MODEL])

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
        self.assertEqual(row["tools_answered"], 3)
        self.assertEqual(row["verified_tools_grades"], 0)
        self.assertEqual(row["tools_evidence"], "unmeasured")

    def test_pilot_labels_the_served_model_as_an_operator_claim(self):
        report = self.build(submission_path=SUBMISSIONS / "known_good.json")
        self.assertEqual(
            report["pilot"]["serving_attribution"],
            "operator_claim_not_router_attestation",
        )

    def test_tool_task_win_needs_an_enabled_claimed_model(self):
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5})})
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        report = self.build(pools=[("checkout", pool)], submission_path=submission)
        self.assertTrue(report["pilot"]["tool_task_win"]["verified"])
        self.assertEqual(report["pilot"]["claimed_served_model"], MODEL)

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

    def test_calibration_plan_is_a_dry_run_that_authorizes_nothing(self):
        report = self.build(limit=300)
        plan = report["calibration_plan"]
        self.assertTrue(plan["dry_run"])
        self.assertFalse(plan["authorized"])
        self.assertEqual(plan["spend_usd"], 0.0)
        self.assertEqual(plan["tool_prompts_per_model"], 25)
        self.assertEqual(plan["budget"]["target_requests"], 25 * plan["budget"]["models"])
        self.assertTrue(plan["budget"]["target_upper_bound_usd"] > 0)
        self.assertTrue(any("never overwrite" in item for item in plan["acceptance_criteria"]))

    def test_report_is_deterministic_and_carries_no_timestamp(self):
        first = json.dumps(self.build(), sort_keys=True)
        second = json.dumps(self.build(), sort_keys=True)
        self.assertEqual(first, second)
        self.assertNotIn("created_at", first)
        self.assertNotIn("as_of", first)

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
        pool = write_pool(self.root / "pool.yaml", {MODEL: entry(skills={"coding": 0.5, "tools": 0.8})})
        prompts = write_prompts(
            self.root / "prompts.jsonl",
            [tool_prompt("p-1", observed=True), tool_prompt("p-2", observed=True), control_prompt("p-3")],
        )
        report_path = self.root / "report.json"
        report_path.write_text(
            json.dumps(graded_report(MODEL, ["p-1", "p-2", "p-3"])), encoding="utf-8"
        )
        submission = submission_with_claim(self.root / "submission.json", MODEL)
        stdout = io.StringIO()
        with redirect_stdout(stdout):
            code = tool_coverage.main(
                [
                    "--prompts",
                    str(prompts),
                    "--pool",
                    "checkout=%s" % pool,
                    "--evaluation-report",
                    str(report_path),
                    "--submission",
                    str(submission),
                    "--full",
                    "--json-out",
                    str(self.root / "out.json"),
                ]
            )
        self.assertEqual(code, 0)

    def test_real_pool_records_no_tools_skill_for_enabled_entries(self):
        report = self.build()
        snapshot = report["snapshots"][0]
        self.assertEqual(snapshot["enabled_tools_skill_present"], 0)
        self.assertEqual(snapshot["enabled_tools_skill_missing"], snapshot["enabled"])
        self.assertEqual(snapshot["enabled_measured"], 0)

    def test_markdown_lists_the_missing_coverage(self):
        markdown = tool_coverage.render_markdown(self.build())
        self.assertIn("Missing coverage", markdown)
        self.assertIn("sample_has_no_tool_prompt", markdown)
        self.assertIn("Calibration (dry run, not authorized)", markdown)


if __name__ == "__main__":
    unittest.main()
