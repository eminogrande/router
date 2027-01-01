"""Offline tests for the #456 reply-guidance five-arm plan and report.

Every example is synthetic and built in-code or from the authored synthetic
manifest. No network call, no live benchmark, no candidate code is executed.
Run: python3 -m unittest bench.nuri.tests.test_reply_guidance_plan -v
"""

from __future__ import annotations

import contextlib
import copy
import io
import json
import re
import shutil
import socket
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

NURI_ROOT = Path(__file__).resolve().parents[1]
REPO_ROOT = NURI_ROOT.parents[1]
sys.path.insert(0, str(NURI_ROOT))

import reply_guidance_plan as plan_mod  # noqa: E402

MANIFEST = NURI_ROOT / "reply_guidance_tasks.json"
PLAN_FILE = NURI_ROOT / "reply_guidance_plan.json"
GO_SOURCE = REPO_ROOT / "internal/translate/reply_guidance.go"
OFF = plan_mod.ARM_OFF
ARMS = plan_mod.ARMS
GUIDED = plan_mod.GUIDED_ARMS

GO_CONST_RE = re.compile(
    r"(ReplyGuidance\w+|replyGuidancePreserve)\s*=\s*(\"(?:[^\"\\]|\\.)*\")(?:\s*\+\s*(\w+))?"
)
GO_NAME_TO_ARM = {
    "ReplyGuidanceActionFirst": plan_mod.ARM_ACTION_FIRST,
    "ReplyGuidanceTerse": plan_mod.ARM_TERSE,
    "ReplyGuidanceMinimalChanges": plan_mod.ARM_MINIMAL_CHANGES,
}


def load_plan() -> dict:
    return json.loads(PLAN_FILE.read_text(encoding="utf-8"))


def task_by_id(plan: dict) -> dict[str, dict]:
    return {task["task_id"]: task for task in plan["tasks"]}


def run_cli(argv: list[str]) -> tuple[int, str, str]:
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = plan_mod.main(argv)
    return code, out.getvalue(), err.getvalue()


def worker_record(plan: dict, arm: str, task_id: str, attempt: int = 1, passed: bool = True, **overrides) -> dict:
    """One valid worker attempt for a task/arm, overridable per test."""
    task = task_by_id(plan)[task_id]
    applied = arm != OFF and task["output_mode"] == "text"
    attempts = [{"status": 200, "model": "served-model-v1", "provider": "served-provider"}]
    if task["scenario"] == "model_switch":
        attempts = [
            {"status": 503, "model": "served-model-v1", "provider": "served-provider-a"},
            {
                "status": 200,
                "model": "served-model-v2",
                "provider": "served-provider-b",
                "switch_reason": "fallback",
            },
        ]
    served_model = "served-model-v2" if len(attempts) > 1 else "served-model-v1"
    row = {
        "source": "worker",
        "arm": arm,
        "task_id": task_id,
        "attempt": attempt,
        "status": "completed",
        "response": plan_mod.demo_response(task, passed),
        "guidance_applied": applied,
        "guidance_sha256": plan_mod.fragment_digest(arm) if applied else None,
        "request_sha256": plan_mod._sha(
            f"{task_id}::{task['output_mode']}::{'' if task['output_mode'] == 'strict' else arm}"
        ),
        "upstream_attempts": attempts,
        "served_model": served_model,
        "serving_route_verified": True,
        "measured_on_router": True,
        "compliance": {key: "compliant" for key in plan_mod.ARM_FRAGMENT_KEYS[arm]} if applied else {},
        "tool_calls": 3 if task["oracle_type"] == "tool_recovery" else 0,
        "tool_calls_ok": 3 if task["oracle_type"] == "tool_recovery" else 0,
        "input_tokens": 900 + (19 if applied else 0),
        "output_tokens": 200,
        "guidance_input_tokens": 19 if applied else 0,
        "elapsed_ms": 1000.0,
        "cost_usd": 0.01,
        "fix_rounds": {"fresh_worker": 0, "reviewer": 0},
    }
    row.update(overrides)
    return row


def full_worker_records(plan: dict, failing: dict[str, set[str]] | None = None) -> list[dict]:
    """A complete five-arm worker record set, passed unless a task is listed as failing."""
    failing = failing or {}
    rows: list[dict] = []
    for task in plan["tasks"]:
        task_id = task["task_id"]
        for arm in ARMS:
            passed = task_id not in failing.get(arm, set())
            if task["scenario"] == "upstream_failure":
                failed = worker_record(
                    plan,
                    arm,
                    task_id,
                    attempt=1,
                    status="failed",
                    failure_kind="provider",
                    response=None,
                    served_model=None,
                    serving_route_verified=False,
                    upstream_attempts=[{"status": 503, "model": "served-model-v1", "provider": "served-provider"}],
                    compliance={},
                    input_tokens=120,
                    output_tokens=0,
                    guidance_input_tokens=0,
                    cost_usd=0.0,
                    elapsed_ms=200.0,
                )
                rows.append(failed)
                rows.append(worker_record(plan, arm, task_id, attempt=2, passed=passed))
                continue
            rows.append(worker_record(plan, arm, task_id, passed=passed))
    return rows


def report_for(plan: dict, records: list[dict]) -> tuple[dict, int]:
    return plan_mod.build_report(plan, records, MANIFEST)


def write_jsonl(path: Path, rows: list[dict]) -> None:
    path.write_text("\n".join(json.dumps(row, sort_keys=True) for row in rows) + "\n", encoding="utf-8")


class PlanTests(unittest.TestCase):
    def test_committed_plan_is_reproducible_and_verifies(self):
        expected = plan_mod.build_plan(plan_mod.load_manifest(MANIFEST), plan_mod.DEFAULT_SEED)
        self.assertEqual(load_plan(), expected)
        self.assertEqual(plan_mod.verify_plan(load_plan()), load_plan())

    def test_five_arms_run_every_task_with_a_shared_brief(self):
        plan = load_plan()
        self.assertEqual(plan["arms"].keys(), set(ARMS))
        self.assertEqual(set(plan["arms"]), set(ARMS))
        self.assertEqual(plan["balance"]["tasks_per_arm"], {arm: len(plan["tasks"]) for arm in ARMS})
        self.assertEqual(len(plan["runs"]), len(plan["tasks"]) * len(ARMS))
        seen: set[tuple[str, str]] = set()
        for run in plan["runs"]:
            seen.add((run["task_id"], run["arm"]))
        self.assertEqual(len(seen), len(plan["runs"]))
        # The user brief, model and budget never change; only the router flags differ.
        briefs: dict[str, set[str]] = {}
        for run in plan["runs"]:
            briefs.setdefault(run["task_id"], set()).add(run["user_brief"])
        self.assertTrue(all(len(values) == 1 for values in briefs.values()))
        # Every arm takes the first slot the same number of times.
        counts = plan["balance"]["arm_first_counts"]
        self.assertEqual(len(set(counts.values())), 1, counts)
        for run in plan["runs"]:
            flags = run["flags"]
            self.assertEqual(set(flags), {
                "reply_guidance_action_first",
                "reply_guidance_terse",
                "reply_guidance_minimal_changes",
            })

    def test_arm_fragments_are_concatenated_once_each(self):
        plan = load_plan()
        self.assertEqual(plan_mod.fragment_text(OFF), "")
        for arm in GUIDED:
            keys = plan_mod.ARM_FRAGMENT_KEYS[arm]
            expected = "\n\n".join(plan_mod.FRAGMENTS[key] for key in keys)
            self.assertEqual(plan_mod.fragment_text(arm), expected)
            self.assertEqual(plan["arms"][arm]["guidance_digest"], plan_mod.fragment_digest(arm))
            flags = plan["arms"][arm]["flags"]
            self.assertEqual(flags["reply_guidance_action_first"], plan_mod.ARM_ACTION_FIRST in keys)
            self.assertEqual(flags["reply_guidance_terse"], plan_mod.ARM_TERSE in keys)
            self.assertEqual(flags["reply_guidance_minimal_changes"], plan_mod.ARM_MINIMAL_CHANGES in keys)
        self.assertEqual(plan_mod.ARM_FRAGMENT_KEYS[plan_mod.ARM_COMBINED], plan_mod.FRAGMENT_KEYS)

    def test_fragments_match_the_go_source_and_carry_the_guardrails(self):
        source = GO_SOURCE.read_text(encoding="utf-8")
        parsed: dict[str, str] = {}
        pending: dict[str, tuple[str, str | None]] = {}
        for name, literal, reference in GO_CONST_RE.findall(source):
            pending[name] = (json.loads(literal), reference)
        for name, (literal, reference) in pending.items():
            if reference:
                self.assertIn(reference, pending, f"unresolved Go const reference {reference}")
                literal = literal + pending[reference][0]
            parsed[name] = literal
        self.assertIsNotNone(parsed.get("replyGuidancePreserve"))
        for go_name, arm in GO_NAME_TO_ARM.items():
            self.assertEqual(
                parsed.get(go_name),
                plan_mod.FRAGMENTS[arm],
                f"{go_name} drifted from bench/nuri/reply_guidance_plan.py",
            )
            self.assertTrue(
                plan_mod.FRAGMENTS[arm].endswith(parsed["replyGuidancePreserve"]),
                "every fragment ends with the shared preservation sentence",
            )
        # Each fragment is self-sufficient: any subset is the only guidance a request gets.
        markers = ("requested language", "complete answers", "explicit task requirement", "tool call", "safety")
        for arm in plan_mod.FRAGMENT_KEYS:
            text = plan_mod.FRAGMENTS[arm].lower()
            for marker in markers:
                self.assertIn(marker, text, f"{arm} fragment must preserve {marker!r}")
            self.assertLessEqual(len(plan_mod.FRAGMENTS[arm].split()), 80, f"{arm} fragment stays short")
            self.assertNotIn("regenerate", text)
        # The plan freezes the same text it pins above.
        self.assertEqual(load_plan()["fragments"], plan_mod.FRAGMENTS)

    def test_strict_tasks_suppress_guidance_in_every_arm(self):
        plan = load_plan()
        strict = [task for task in plan["tasks"] if task["output_mode"] == "strict"]
        self.assertEqual(len(strict), 3)
        self.assertGreaterEqual(len([task for task in plan["tasks"] if task["scenario"] == "upstream_failure"]), 1)
        self.assertGreaterEqual(len([task for task in plan["tasks"] if task["scenario"] == "model_switch"]), 1)
        self.assertGreaterEqual(len([task for task in plan["tasks"] if task["oracle_type"] == "tool_recovery"]), 1)
        for run in plan["runs"]:
            task = task_by_id(plan)[run["task_id"]]
            self.assertEqual(run["request_strict"], task["output_mode"] == "strict")
            self.assertEqual(run["expected_guidance_applied"], run["arm"] != OFF and task["output_mode"] == "text")
            if task["output_mode"] == "strict":
                self.assertFalse(run["expected_guidance_applied"], "strict tasks expect guidance suppressed")
            if run["arm"] == OFF:
                self.assertEqual(run["expected_guidance"], "")
                self.assertEqual(run["expected_guidance_digest"], plan_mod.EMPTY_DIGEST)

    def test_manifest_rejects_missing_coverage(self):
        manifest = json.loads(MANIFEST.read_text(encoding="utf-8"))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for fixture in (NURI_ROOT / "self_check_fixtures").glob("*.json"):
                (root / "self_check_fixtures").mkdir(exist_ok=True)
                shutil.copy(fixture, root / "self_check_fixtures" / fixture.name)
            for mutate, message in (
                (lambda data: [task.update({"output_mode": "text"}) for task in data["tasks"]], "strict"),
                (lambda data: [task.update({"scenario": "plain"}) for task in data["tasks"]], "upstream_failure"),
                (lambda data: [task.pop("variant") for task in data["tasks"]], "variant"),
                (lambda data: data["tasks"].pop(), "variants a and b"),
            ):
                data = copy.deepcopy(manifest)
                mutate(data)
                path = root / "tasks.json"
                path.write_text(json.dumps(data), encoding="utf-8")
                with self.assertRaises(plan_mod.InputError) as caught:
                    plan_mod.load_manifest(path)
                self.assertIn(message, str(caught.exception).lower())


class ValidationFailClosedTests(unittest.TestCase):
    def setUp(self):
        self.plan = load_plan()
        self.records = full_worker_records(self.plan)

    def test_plan_digest_mismatch_is_rejected(self):
        plan = copy.deepcopy(self.plan)
        plan["freeze"]["acceptance_checks"]["digest"] = "0" * 16
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(plan, self.records)
        self.assertIn("digest mismatch", str(caught.exception))

    def test_plan_must_match_manifest_and_seed(self):
        plan = copy.deepcopy(self.plan)
        plan["tasks"][0]["oracle"]["expected"] = {"tampered": True}
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(plan, self.records)
        self.assertIn("does not match", str(caught.exception))
        plan = copy.deepcopy(self.plan)
        plan["notes"] = ["edited after freezing"]
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(plan, self.records)
        self.assertIn("does not match", str(caught.exception))
        plan = copy.deepcopy(self.plan)
        plan["seed"] = 1
        with self.assertRaises(plan_mod.InputError):
            report_for(plan, self.records)

    def test_shape_defects_are_input_errors(self):
        cases = (
            ("unknown arm", "rg-alias-a", OFF, {"arm": "turbo"}, "arm must be one of"),
            ("unknown task", "rg-alias-a", OFF, {"task_id": "rg-nope"}, "outside the plan"),
            ("unknown field", "rg-alias-a", OFF, {"mystery": 1}, "unknown record fields"),
            ("bad status", "rg-alias-a", OFF, {"status": "done"}, "status must be one of"),
            ("failure kind off failed", "rg-alias-a", OFF, {"failure_kind": "provider"}, "only valid on failed runs"),
            ("bad guidance flag", "rg-alias-a", OFF, {"guidance_applied": "yes"}, "guidance_applied must be a boolean"),
            ("bad request digest", "rg-alias-a", OFF, {"request_sha256": "x"}, "request_sha256"),
            ("completed without model", "rg-alias-a", OFF, {"served_model": None}, "needs a served_model"),
            ("negative tokens", "rg-alias-a", OFF, {"input_tokens": -1}, "non-negative integer"),
            ("ok exceeds calls", "rg-alias-a", OFF, {"tool_calls": 1, "tool_calls_ok": 2}, "cannot exceed"),
            ("bad compliance verdict", "rg-parse-a", plan_mod.ARM_TERSE, {"compliance": {"terse": "perfect"}}, "compliance.terse"),
            ("compliance for another arm", "rg-parse-a", plan_mod.ARM_TERSE, {"compliance": {"action_first": "compliant"}}, "not a fragment of arm"),
            ("compliance on off", "rg-parse-a", OFF, {"compliance": {"terse": "compliant"}}, "not a fragment of arm"),
            ("bad upstream status", "rg-alias-a", OFF, {"upstream_attempts": [{"status": 42, "model": "m", "provider": "p"}]}, "HTTP status"),
            ("empty upstream attempts", "rg-alias-a", OFF, {"upstream_attempts": []}, "upstream_attempts"),
            ("unknown fix rounds", "rg-alias-a", OFF, {"fix_rounds": {"robot": 1}}, "fix_rounds has unknown keys"),
        )
        for name, task_id, arm, override, message in cases:
            with self.subTest(name):
                rows = copy.deepcopy(self.records)
                target = next(row for row in rows if row["task_id"] == task_id and row["arm"] == arm)
                target.update(override)
                with self.assertRaises(plan_mod.InputError) as caught:
                    report_for(self.plan, rows)
                self.assertIn(message, str(caught.exception))

    def test_missing_record_fields_are_rejected(self):
        rows = copy.deepcopy(self.records)
        del rows[0]["request_sha256"]
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(self.plan, rows)
        self.assertIn("missing record fields", str(caught.exception))

    def test_attempts_must_be_contiguous_and_unique(self):
        rows = copy.deepcopy(self.records)
        duplicate = copy.deepcopy(rows[0])
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(self.plan, rows + [duplicate])
        self.assertIn("duplicate attempt", str(caught.exception))
        gap = copy.deepcopy(rows)
        retry = next(row for row in gap if row["task_id"] == "rg-config-a" and row["arm"] == OFF and row["attempt"] == 2)
        retry["attempt"] = 3
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(self.plan, gap)
        self.assertIn("contiguous from 1", str(caught.exception))

    def test_simulated_and_worker_records_never_mix(self):
        rows = copy.deepcopy(self.records)
        mixed = [row for row in rows if row["arm"] == OFF and row["task_id"] == "rg-alias-a"]
        mixed.append(plan_mod.demo_records(self.plan)[0])
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(self.plan, mixed)
        self.assertIn("mix simulated and worker", str(caught.exception))

    def test_no_records_is_rejected(self):
        with self.assertRaises(plan_mod.InputError):
            report_for(self.plan, [])

    def test_output_paths_must_not_alias_inputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            plan_path = Path(tmp) / "plan.json"
            shutil.copy(PLAN_FILE, plan_path)
            code, _out, err = run_cli(["demo", "--plan", str(plan_path), "--json-out", str(plan_path)])
            self.assertEqual(code, 1)
            self.assertIn("aliases", err)


class SemanticFailClosedTests(unittest.TestCase):
    def setUp(self):
        self.plan = load_plan()
        self.records = full_worker_records(self.plan)

    def mutate(self, predicate, field: str, value) -> list[dict]:
        rows = copy.deepcopy(self.records)
        changed = False
        for row in rows:
            if predicate(row):
                row[field] = value
                changed = True
        self.assertTrue(changed, "test mutated no record")
        return rows

    def assert_measurement_failure(self, rows: list[dict], task_id: str, arm: str, text: str) -> dict:
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2, "a measurement failure must fail the decision closed")
        arm_summary = report["arms"][arm]
        self.assertTrue(
            any(task_id in message and text in message for message in arm_summary["measurement_violations"]),
            arm_summary["measurement_violations"],
        )
        self.assertIn(task_id, report["comparisons"][arm]["missing_arm"] if arm != OFF else [])
        self.assertIn("measurement", arm_summary["failure_kinds"])
        return report

    def test_guidance_on_a_strict_task_is_a_measurement_failure(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-alias-b" and row["arm"] == plan_mod.ARM_TERSE,
            "guidance_applied",
            True,
        )
        report = self.assert_measurement_failure(rows, "rg-alias-b", plan_mod.ARM_TERSE, "guidance_applied")
        strict = report["strict_format"]
        self.assertFalse(strict["byte_identical"])
        self.assertTrue(any("rg-alias-b" == item["task_id"] for item in strict["violations"]))
        self.assertFalse(report["evidence"]["supported"])

    def test_fragment_digest_drift_is_a_measurement_failure(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_TERSE,
            "guidance_sha256",
            plan_mod._sha("a different instruction"),
        )
        self.assert_measurement_failure(rows, "rg-parse-a", plan_mod.ARM_TERSE, "frozen")

    def test_missing_guidance_on_a_text_task_is_a_measurement_failure(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_ACTION_FIRST,
            "guidance_applied",
            False,
        )
        rows = [
            {**row, "guidance_sha256": None}
            if row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_ACTION_FIRST
            else row
            for row in rows
        ]
        self.assert_measurement_failure(rows, "rg-parse-a", plan_mod.ARM_ACTION_FIRST, "guidance_applied")

    def test_guidance_text_on_the_off_arm_is_a_measurement_failure(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == OFF,
            "guidance_sha256",
            plan_mod.fragment_digest(plan_mod.ARM_TERSE),
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertTrue(any("rg-parse-a" in message for message in report["arms"][OFF]["measurement_violations"]))

    def test_strict_request_parity_violation_fails_closed(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-alias-b" and row["arm"] == plan_mod.ARM_TERSE,
            "request_sha256",
            plan_mod._sha("different request bytes"),
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertFalse(report["strict_format"]["byte_identical"])
        self.assertTrue(
            any("request bytes differ" in item["violation"] for item in report["strict_format"]["violations"])
        )
        self.assertFalse(report["evidence"]["supported"])

    def test_billed_refused_attempt_fails_closed(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-config-a"
            and row["arm"] == plan_mod.ARM_COMBINED
            and row["attempt"] == 1,
            "cost_usd",
            0.02,
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertGreaterEqual(report["billing"]["failed_attempts_billed"], 1)
        self.assertTrue(
            any("refused attempt was billed" in message for message in report["arms"][plan_mod.ARM_COMBINED]["measurement_violations"])
        )

    def test_scenario_that_did_not_switch_models_is_a_measurement_failure(self):
        rows = copy.deepcopy(self.records)
        for row in rows:
            if row["task_id"] == "rg-config-b" and row["arm"] == plan_mod.ARM_TERSE:
                row["upstream_attempts"] = [{"status": 200, "model": "served-model-v1", "provider": "p"}]
                row["served_model"] = "served-model-v1"
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertTrue(
            any(
                "model-switch task needs at least two upstream attempts" in message
                for message in report["arms"][plan_mod.ARM_TERSE]["measurement_violations"]
            )
        )

    def test_compliance_claim_without_guidance_is_a_measurement_failure(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == OFF,
            "compliance",
            {"terse": "compliant"},
        )
        with self.assertRaises(plan_mod.InputError) as caught:
            report_for(self.plan, rows)
        self.assertIn("not a fragment of arm", str(caught.exception))

    def test_truncated_or_over_budget_attempt_gets_no_credit(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_TERSE,
            "truncated",
            True,
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        arm = report["arms"][plan_mod.ARM_TERSE]
        self.assertEqual(arm["truncated"], 1)
        self.assertIn("measurement", arm["failure_kinds"])
        paired = report["comparisons"][plan_mod.ARM_TERSE]["rows"][plan_mod.ARM_TERSE]
        row = next(item for item in paired if item["task_id"] == "rg-parse-a")
        self.assertEqual(row["status"], "failed")
        self.assertEqual(row["failure_kind"], "measurement")
        self.assertEqual(report["comparisons"][plan_mod.ARM_TERSE]["decision"], "inconclusive")
        over = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_TERSE,
            "elapsed_ms",
            plan_mod.LIMITS["max_wall_time_seconds"] * 1000 + 1,
        )
        report, _code = report_for(self.plan, over)
        self.assertEqual(report["arms"][plan_mod.ARM_TERSE]["out_of_budget"], 1)

    def test_unknown_serving_identity_stays_unknown(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_TERSE,
            "serving_route_verified",
            False,
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertIn("rg-parse-a", report["comparisons"][plan_mod.ARM_TERSE]["missing_arm"])
        self.assertEqual(report["arms"][plan_mod.ARM_TERSE]["unknown_model_attribution"], 1)
        self.assertTrue(any(item["item"].startswith("missing_pairs") for item in report["remaining_uncertainty"]))

    def test_off_router_records_cannot_support_a_claim(self):
        rows = self.mutate(
            lambda row: row["task_id"] == "rg-parse-a",
            "measured_on_router",
            False,
        )
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        self.assertFalse(report["evidence"]["supported"])
        self.assertLess(report["evidence"]["measured_on_router_tasks"], report["evidence"]["tasks"])
        self.assertTrue(any(item["item"] == "off_router_requests" for item in report["remaining_uncertainty"]))


class ReportTests(unittest.TestCase):
    def setUp(self):
        self.plan = load_plan()

    def test_worker_report_generates_with_every_required_field(self):
        records = full_worker_records(self.plan)
        report, code = report_for(self.plan, records)
        self.assertIn(code, (0, 2))
        self.assertEqual(report["schema"], plan_mod.REPORT_SCHEMA)
        self.assertEqual(report["source"], "worker")
        self.assertTrue(report["evidence"]["supported"])
        self.assertEqual(report["plan"]["verified"], True)
        self.assertEqual(set(report["arms"]), set(ARMS))
        for arm in ARMS:
            summary = report["arms"][arm]
            for key in (
                "correction_rounds",
                "failed",
                "total_accepted",
                "tool_use",
                "compliance",
                "metrics",
                "fix_rounds",
                "attribution",
            ):
                self.assertIn(key, summary)
            for metric in (
                "total_tokens",
                "guidance_input_tokens",
                "tokens_without_guidance_overhead",
                "elapsed_ms",
                "cost_usd",
                "successful_tool_use_rate",
            ):
                self.assertIn(metric, summary["metrics"])
            self.assertIn("accept", "".join(summary["metrics"].keys()))
        for arm in GUIDED:
            comparison = report["comparisons"][arm]
            for key in ("pairs", "missing_off", "missing_arm", "mean_diff", "ci95", "verdict", "rows", "decision"):
                self.assertIn(key, comparison)
            self.assertEqual(comparison["pairs"], len(self.plan["tasks"]))
            self.assertIn("corrections", comparison["rows"][OFF][0])
            self.assertIn("elapsed_ms", comparison["rows"][arm][0])
        self.assertEqual(report["strict_format"]["byte_identical"], True)
        self.assertEqual(report["scenario_counts"], {"plain": 5, "upstream_failure": 2, "model_switch": 3})
        self.assertEqual({row["scenario"] for row in report["scenario_rows"]}, {"upstream_failure", "model_switch"})
        self.assertEqual(report["billing"]["failed_attempts_billed"], 0)
        self.assertTrue(any(item["item"] == "instruction_is_best_effort" for item in report["remaining_uncertainty"]))

    def test_guidance_overhead_is_included_in_total_tokens(self):
        report, _code = report_for(self.plan, full_worker_records(self.plan))
        off = report["arms"][OFF]["metrics"]
        self.assertEqual(off["guidance_input_tokens"]["value"], 0)
        self.assertEqual(off["total_tokens"]["value"], off["tokens_without_guidance_overhead"]["value"])
        for arm in GUIDED:
            metrics = report["arms"][arm]["metrics"]
            self.assertGreater(metrics["guidance_input_tokens"]["value"], 0)
            self.assertEqual(
                metrics["total_tokens"]["value"],
                metrics["tokens_without_guidance_overhead"]["value"]
                + metrics["guidance_input_tokens"]["value"],
            )
            self.assertEqual(
                metrics["tokens_without_guidance_overhead"]["value"],
                off["tokens_without_guidance_overhead"]["value"],
                "the matched brief costs the same once the guidance overhead is removed",
            )

    def test_unknown_metric_stays_unknown_and_unsupported(self):
        rows = full_worker_records(self.plan)
        target = next(
            row for row in rows if row["task_id"] == "rg-parse-a" and row["arm"] == plan_mod.ARM_TERSE
        )
        target["input_tokens"] = None
        report, _code = report_for(self.plan, rows)
        metric = report["arms"][plan_mod.ARM_TERSE]["metrics"]["total_tokens"]
        self.assertFalse(metric["known"])
        self.assertIn("rg-parse-a", metric["unknown_tasks"])
        claim = next(
            item
            for item in report["benefit_claims"]
            if item["arm"] == plan_mod.ARM_TERSE and item["metric"] == "total_tokens"
        )
        self.assertFalse(claim["supported"])
        self.assertIsNone(claim["delta"])
        self.assertTrue(any(item["item"].startswith("unknown_metric") for item in report["remaining_uncertainty"]))

    def test_compliance_rate_ignores_unknown_and_off_is_not_applicable(self):
        rows = full_worker_records(self.plan)
        first = next(
            row
            for row in rows
            if row["arm"] == plan_mod.ARM_TERSE and row["task_id"] == "rg-parse-a"
        )
        first["compliance"] = {"terse": "violated"}
        second = next(
            row
            for row in rows
            if row["arm"] == plan_mod.ARM_TERSE
            and row["task_id"] == "rg-parse-b"
            and row["attempt"] == 2
        )
        second["compliance"] = {"terse": "unknown"}
        report, _code = report_for(self.plan, rows)
        self.assertIsNone(report["arms"][OFF]["compliance"]["rate"])
        compliance = report["arms"][plan_mod.ARM_TERSE]["compliance"]
        # Terse has 10 tasks: 3 strict (guidance suppressed, so never judged), one violated,
        # one unknown and five compliant.
        self.assertEqual(compliance["violated"], 1)
        self.assertEqual(compliance["unknown"], 4)
        self.assertEqual(compliance["compliant"], 5)
        self.assertEqual(
            compliance["rate"], compliance["compliant"] / (compliance["compliant"] + compliance["violated"])
        )
        self.assertTrue(any(item["item"] == f"compliance_unknown[{plan_mod.ARM_TERSE}]" for item in report["remaining_uncertainty"]))

    def test_correction_rounds_follow_retries_and_fix_rounds_are_summed(self):
        rows = full_worker_records(self.plan)
        report, _code = report_for(self.plan, rows)
        # Two upstream-failure tasks retry in every arm, so every arm has two correction rounds.
        for arm in ARMS:
            self.assertEqual(report["arms"][arm]["correction_rounds"], 2)
            self.assertEqual(report["arms"][arm]["accepted_after_correction"], 2)
            self.assertEqual(report["arms"][arm]["fix_rounds"], {"fresh_worker": 0, "reviewer": 0})
        retry = next(
            row
            for row in rows
            if row["arm"] == plan_mod.ARM_COMBINED
            and row["task_id"] == "rg-config-a"
            and row["attempt"] == 2
        )
        retry["fix_rounds"] = {"fresh_worker": 1, "reviewer": 2}
        report, _code = report_for(self.plan, rows)
        self.assertEqual(
            report["arms"][plan_mod.ARM_COMBINED]["fix_rounds"], {"fresh_worker": 1, "reviewer": 2}
        )
        row = report["comparisons"][plan_mod.ARM_COMBINED]["rows"][plan_mod.ARM_COMBINED]
        retried = next(item for item in row if item["task_id"] == "rg-config-a")
        self.assertEqual(retried["corrections"], 1)
        self.assertFalse(retried["first_pass"])

    def test_tool_use_and_attribution_are_reported_per_arm(self):
        rows = full_worker_records(self.plan)
        report, _code = report_for(self.plan, rows)
        for arm in ARMS:
            tool = report["arms"][arm]["tool_use"]
            self.assertEqual(tool["tasks"], 2)
            self.assertEqual(tool["accepted"], 2)
            self.assertEqual(tool["calls"], 6)
            self.assertEqual(tool["rate"], 1.0)
            self.assertEqual(report["arms"][arm]["attribution"]["single_model"], 7)
            self.assertEqual(report["arms"][arm]["attribution"]["fallback"], 3)

    def test_wrong_answers_keep_their_failure_kind(self):
        rows = full_worker_records(self.plan, failing={plan_mod.ARM_COMBINED: {"rg-parse-a", "rg-parse-b"}})
        report, code = report_for(self.plan, rows)
        self.assertEqual(code, 2)
        arm = report["arms"][plan_mod.ARM_COMBINED]
        self.assertEqual(arm["failure_kinds"], {"wrong_answer": 2})
        self.assertEqual(arm["total_accepted"], len(self.plan["tasks"]) - 2)
        comparison = report["comparisons"][plan_mod.ARM_COMBINED]
        self.assertIn(comparison["verdict"], {"reject_regression", "inconclusive", "insufficient"})

    def test_simulated_demo_never_claims_a_benefit(self):
        report, code = plan_mod.build_report(self.plan, plan_mod.demo_records(self.plan), MANIFEST)
        self.assertEqual(code, 0)
        self.assertEqual(report["source"], "simulated")
        self.assertEqual(report["decision"]["recommendation"], "simulated_demo_no_conclusion")
        for arm in GUIDED:
            self.assertEqual(report["comparisons"][arm]["verdict"], "simulated_not_evaluated")
        self.assertTrue(all(not claim["supported"] for claim in report["benefit_claims"]))
        self.assertTrue(any(item["item"] == "simulated_only" for item in report["remaining_uncertainty"]))

    def test_difficulty_table_uses_the_plan_labels(self):
        report, _code = report_for(self.plan, full_worker_records(self.plan))
        self.assertEqual(set(report["by_difficulty"]), {"easy", "medium", "hard"})
        self.assertEqual(set(report["by_difficulty"]["easy"]), set(ARMS))

    def test_markdown_and_json_cli_outputs_are_written(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            results = tmp_path / "results.jsonl"
            write_jsonl(results, full_worker_records(self.plan))
            json_out = tmp_path / "report.json"
            md_out = tmp_path / "report.md"
            code, _out, err = run_cli(
                [
                    "report",
                    "--plan",
                    str(PLAN_FILE),
                    "--manifest",
                    str(MANIFEST),
                    "--results",
                    str(results),
                    "--json-out",
                    str(json_out),
                    "--markdown-out",
                    str(md_out),
                ]
            )
            self.assertIn(code, (0, 2), err)
            self.assertTrue(json_out.is_file() and md_out.is_file())
            rendered = md_out.read_text(encoding="utf-8")
            for needle in ("## Arms", "## Tool use", "## Strict format", "## Scenario rows", "## Remaining uncertainty"):
                self.assertIn(needle, rendered)
            self.assertEqual(json.loads(json_out.read_text(encoding="utf-8"))["schema"], plan_mod.REPORT_SCHEMA)

    def test_cli_rejects_bad_input_with_exit_code_one(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            bad = tmp_path / "results.jsonl"
            bad.write_text("{not json}\n", encoding="utf-8")
            code, _out, err = run_cli(["report", "--plan", str(PLAN_FILE), "--results", str(bad)])
            self.assertEqual(code, 1)
            self.assertIn("invalid JSON", err)

    def test_report_runs_with_zero_live_calls(self):
        blocked = mock.Mock(side_effect=AssertionError("offline plan/report must not open a socket"))
        with mock.patch.object(socket, "socket", blocked), mock.patch.object(
            socket, "create_connection", blocked
        ):
            with tempfile.TemporaryDirectory() as tmp:
                tmp_path = Path(tmp)
                plan_out = tmp_path / "plan.json"
                code, _out, err = run_cli(["plan", "--manifest", str(MANIFEST), "--json-out", str(plan_out)])
                self.assertEqual(code, 0, err)
                self.assertEqual(plan_out.read_text(encoding="utf-8"), PLAN_FILE.read_text(encoding="utf-8"))
                code, _out, err = run_cli(
                    [
                        "demo",
                        "--plan",
                        str(plan_out),
                        "--manifest",
                        str(MANIFEST),
                        "--json-out",
                        str(tmp_path / "demo.json"),
                        "--markdown-out",
                        str(tmp_path / "demo.md"),
                    ]
                )
                self.assertEqual(code, 0, err)
        self.assertFalse(blocked.called)


if __name__ == "__main__":
    unittest.main()
