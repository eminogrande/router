from __future__ import annotations

import json
import sys
import tempfile
import unittest
from collections import Counter
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import domain_audit  # noqa: E402


class DomainAuditTests(unittest.TestCase):
    def test_baseline_reproduces_frozen_holdout_confusion(self):
        records = domain_audit.load_prompts(domain_audit.HOLDOUT)
        rows = domain_audit.classification_rows(records, "baseline")
        self.assertEqual(
            Counter(row["expected"] for row in rows),
            {"coding": 160, "general": 65, "reasoning": 50, "tools": 25},
        )
        self.assertEqual(
            Counter(row["predicted"] for row in rows),
            {"general": 157, "coding": 94, "tools": 25, "reasoning": 24},
        )
        report = domain_audit.metrics(rows)
        self.assertEqual(report["confusion_matrix"]["coding"]["coding"], 79)
        self.assertEqual(report["confusion_matrix"]["coding"]["general"], 79)
        self.assertEqual(report["confusion_matrix"]["coding"]["reasoning"], 2)
        self.assertEqual(report["count"], 300)

    def test_evaluation_labels_stay_out_of_scorer_request(self):
        record = json.loads(domain_audit.HOLDOUT.read_text(encoding="utf-8").splitlines()[0])
        request = domain_audit.build_request(record)
        for key in ("category", "expected_tier", "target_difficulty"):
            self.assertNotIn(key, request)

    def test_go_tasks_are_reported_separately(self):
        report = domain_audit.baseline_report(
            domain_audit.HOLDOUT, domain_audit.GO_TASKS
        )
        self.assertEqual(report["holdout"]["count"], 300)
        self.assertEqual(report["go_tasks"]["count"], 8)
        self.assertEqual(
            Counter(row["category"] for row in report["go_tasks"]["rows"]),
            {
                "quick_edit": 1,
                "test_writing": 1,
                "bug_fix": 1,
                "concurrency_debugging": 1,
                "multi_step_refactor": 1,
                "api_wiring": 1,
                "distributed_systems_design": 1,
                "tool_session": 1,
            },
        )

    def test_schema_only_tools_do_not_force_tools_domain(self):
        controls = {case["name"]: case for case in domain_audit.synthetic_controls()}
        for name in (
            "schema_only_sql",
            "schema_only_general",
            "schema_only_reasoning",
            "schema_only_quick_edit",
        ):
            case = controls[name]
            self.assertTrue(case["stage1_has_tools"])
            self.assertEqual(case["baseline"], "tools")
            self.assertEqual(case["candidate"], case["expected"])
        for name in ("actual_tool_errors", "actual_tool_call", "mixed_tool_activity_sql"):
            self.assertEqual(controls[name]["candidate"], "tools")
        self.assertEqual(controls["no_tools_coding"]["candidate"], "coding")
        self.assertEqual(
            sum(case["candidate"] == case["expected"] for case in controls.values()), 8
        )

    def test_candidate_comparison_and_independent_label_validation(self):
        report = domain_audit.compare_report(
            domain_audit.HOLDOUT,
            None,
            bootstrap_samples=50,
            include_go=True,
        )
        self.assertFalse(report["evaluation_labels_independent"])
        self.assertGreater(
            report["candidate_metrics"]["macro_f1"],
            report["baseline"]["macro_f1"],
        )
        self.assertEqual(report["negative_controls"]["candidate_passed"], 8)
        self.assertLess(report["negative_controls"]["baseline_passed"], 8)
        self.assertIn("ci95_low", report["paired_uncertainty"])
        self.assertTrue(report["changed_predictions"])
        self.assertIn("added_mean_us", report["latency"])

        labels = [
            {"id": row["id"], "domain": row["expected"]}
            for row in domain_audit.classification_rows(
                domain_audit.load_prompts(domain_audit.GO_TASKS), "baseline"
            )
        ]
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "labels.jsonl"
            path.write_text(
                "".join(json.dumps(item) + "\n" for item in labels), encoding="utf-8"
            )
            loaded = domain_audit.load_independent_labels(path)
            self.assertEqual(len(loaded), 8)
            report = domain_audit.compare_report(
                domain_audit.GO_TASKS, path, bootstrap_samples=20
            )
            self.assertTrue(report["evaluation_labels_independent"])

            duplicate = path.read_text(encoding="utf-8") + json.dumps(labels[0]) + "\n"
            path.write_text(duplicate, encoding="utf-8")
            with self.assertRaises(ValueError):
                domain_audit.load_independent_labels(path)

    def test_independent_primary_labels_do_not_cover_go_tasks(self):
        with tempfile.TemporaryDirectory() as directory:
            prompts = Path(directory) / "unseen.jsonl"
            prompts.write_text(
                json.dumps(
                    {
                        "id": "unseen-1",
                        "category": "simple_qa",
                        "messages": [{"role": "user", "content": "What is 2 + 2?"}],
                    }
                )
                + "\n",
                encoding="utf-8",
            )
            labels = Path(directory) / "labels.jsonl"
            labels.write_text(
                json.dumps({"id": "unseen-1", "domain": "general"}) + "\n",
                encoding="utf-8",
            )
            report = domain_audit.compare_report(
                prompts,
                labels,
                include_go=True,
                bootstrap_samples=10,
            )
            self.assertTrue(report["evaluation_labels_independent"])
            self.assertEqual(
                report["go_tasks"]["label_source"], "evaluator_prompt_domain_only"
            )
            self.assertEqual(report["go_tasks"]["baseline"]["count"], 8)
            self.assertEqual(report["go_tasks"]["candidate"]["count"], 8)

    def test_prompt_ids_must_be_present_unique_and_valid(self):
        with tempfile.TemporaryDirectory() as directory:
            cases = {
                "missing.jsonl": [{"messages": []}],
                "blank.jsonl": [{"id": "   ", "messages": []}],
                "nonstring.jsonl": [{"id": 7, "messages": []}],
                "duplicate.jsonl": [{"id": "same"}, {"id": "same"}],
            }
            for name, rows in cases.items():
                path = Path(directory) / name
                path.write_text(
                    "".join(json.dumps(row) + "\n" for row in rows),
                    encoding="utf-8",
                )
                with self.subTest(name=name):
                    with self.assertRaises(ValueError):
                        domain_audit.load_prompts(path)

    def test_labels_validate_ids_domains_and_prompt_coverage(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name, text in {
                "missing_id.jsonl": json.dumps({"domain": "general"}) + "\n",
                "blank_id.jsonl": json.dumps({"id": " ", "domain": "general"}) + "\n",
                "bad_domain.jsonl": json.dumps({"id": "p1", "domain": "unknown"}) + "\n",
            }.items():
                path = root / name
                path.write_text(text, encoding="utf-8")
                with self.subTest(name=name):
                    with self.assertRaises(ValueError):
                        domain_audit.load_independent_labels(path)

            prompts = root / "prompts.jsonl"
            prompts.write_text(
                json.dumps({"id": "p1", "messages": []})
                + "\n"
                + json.dumps({"id": "p2", "messages": []})
                + "\n",
                encoding="utf-8",
            )
            labels = root / "labels.jsonl"
            labels.write_text(
                json.dumps({"id": "p1", "domain": "general"}) + "\n",
                encoding="utf-8",
            )
            with self.assertRaises(ValueError):
                domain_audit.compare_report(prompts, labels, bootstrap_samples=10)

    def test_nonpositive_bootstrap_samples_rejected(self):
        rows = [
            {
                "id": "p1",
                "category": "simple_qa",
                "expected": "general",
                "predicted": "general",
            }
        ]
        for samples in (0, -1, True):
            with self.subTest(samples=samples):
                with self.assertRaises(ValueError):
                    domain_audit.paired_uncertainty(rows, rows, samples=samples)
                with self.assertRaises(ValueError):
                    domain_audit.compare_report(
                        domain_audit.HOLDOUT, None, bootstrap_samples=samples
                    )
        with tempfile.TemporaryDirectory() as directory:
            prompts = Path(directory) / "prompts.jsonl"
            prompts.write_text("{}\n", encoding="utf-8")
            with self.assertRaises(SystemExit) as caught:
                domain_audit.main(
                    ["compare", "--prompts", str(prompts), "--bootstrap-samples", "0"]
                )
            self.assertEqual(caught.exception.code, 2)

    def test_cli_rejects_output_aliasing_inputs_and_manifests(self):
        with tempfile.TemporaryDirectory() as directory:
            prompts = Path(directory) / "prompts.jsonl"
            prompts.write_text("{}\n", encoding="utf-8")
            labels = Path(directory) / "labels.jsonl"
            labels.write_text("{}\n", encoding="utf-8")
            manifest = prompts.with_name("manifest.json")
            for argv in (
                ["sample", "--prompts", str(prompts), "--out", str(prompts)],
                ["predict", "--prompts", str(prompts), "--out", str(prompts)],
                [
                    "compare",
                    "--prompts",
                    str(prompts),
                    "--out",
                    str(prompts),
                ],
                [
                    "baseline",
                    "--prompts",
                    str(prompts),
                    "--out",
                    str(manifest),
                ],
                [
                    "compare",
                    "--prompts",
                    str(prompts),
                    "--labels",
                    str(labels),
                    "--out",
                    str(labels.with_name("manifest.json")),
                ],
            ):
                with self.assertRaises(SystemExit) as caught:
                    domain_audit.main(argv)
                self.assertEqual(caught.exception.code, 2)

    def test_predict_output_contains_no_gold_labels(self):
        rows = domain_audit.predict_rows(domain_audit.GO_TASKS, "candidate")
        self.assertEqual(len(rows), 8)
        for row in rows:
            self.assertEqual(set(row), {"id", "predicted", "candidate"})

    def test_stratified_sample_covers_rubric_and_is_deterministic(self):
        records = domain_audit.load_prompts(domain_audit.HOLDOUT)
        first = domain_audit.stratified_audit_sample(records)
        second = domain_audit.stratified_audit_sample(records)
        self.assertEqual(first, second)
        self.assertEqual(len(first), 36)
        self.assertEqual(
            Counter(row["category"] for row in first),
            {
                "sql_query": 6,
                "bug_fix": 3,
                "concurrency_debugging": 3,
                "quick_edit": 6,
                "simple_qa": 3,
                "formatting": 3,
                "tool_session": 6,
                "multi_step_refactor": 3,
                "api_wiring": 3,
            },
        )


if __name__ == "__main__":
    unittest.main()
