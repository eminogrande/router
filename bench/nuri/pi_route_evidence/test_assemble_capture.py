"""Offline tests for the route evidence assembler (nuri_auto_capture_v1 contract).

Synthetic fixtures only: no network, no live inference, no prompts, answers or
credentials. Run:
    python3 -m unittest discover -s bench/nuri/pi_route_evidence -p 'test_*.py'
"""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import assemble_capture as ac  # noqa: E402
import auto_worker_report as awr  # noqa: E402

TASK_ID = "t-434-pilot"
REVISION = "r1"


def _task(**overrides):
    row = {
        "task_id": TASK_ID,
        "requested": "auto",
        "submission_revision": REVISION,
        "elapsed_ms": 1000,
        "cost_usd": None,
        "checks": [{"revision": REVISION, "suite": "independent", "kind": "test", "result": "pass"}],
        "fixes": [],
    }
    row.update(overrides)
    return row


def _turn(turn: int = 0, **overrides):
    row = {
        "task_id": TASK_ID,
        "submission_revision": REVISION,
        "turn": turn,
        "status": 200,
        "decision": "route_selection",
        "model": "m-a",
        "provider": "prov-a",
        "switch_reason": None,
        "fallback_from": None,
        "input_tokens": 3000,
        "output_tokens": 400,
    }
    row.update(overrides)
    return row


class AssembleCaptureTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.dir = Path(self._tmp.name)

    def _write(self, name: str, content) -> Path:
        path = self.dir / name
        path.write_text(content if isinstance(content, str) else json.dumps(content), encoding="utf-8")
        return path

    def _evidence(self, turns) -> Path:
        return self._write("turns.jsonl", "\n".join(json.dumps(t) for t in turns) + "\n")

    def _tasks(self, rows) -> Path:
        return self._write("tasks.json", rows)

    def _report(self, turns, tasks=(_task(),)):
        capture = ac.assemble(self._evidence(turns), self._tasks(list(tasks)))
        return awr.build_report(awr.load_capture_from(capture))

    def _row(self, report):
        return next(r for r in report["rows"] if r["task_id"] == TASK_ID)

    def test_clean_turns_join_to_task_and_credit_single_model(self):
        report = self._report([_turn(0), _turn(1)])
        row = self._row(report)
        self.assertEqual(row["attribution"], "single_model")
        self.assertEqual(row["unknown_reason"], None)
        self.assertEqual(row["evidence"], "router_reported_dispatch")
        self.assertEqual(row["turns"], 2)
        self.assertEqual(row["tokens"], {"input": 6000, "output": 800})
        self.assertEqual(row["decision_reason"], "route_selection")

    def test_explicit_fallback_marker_moves_attribution_off_single_model(self):
        report = self._report([_turn(0, switch_reason="fallback", fallback_from="prov-a")])
        row = self._row(report)
        self.assertEqual(row["attribution"], "fallback")
        self.assertEqual(row["verified_serving"], [{"provider": "prov-a", "model": "m-a"}])

    def test_failed_http_status_is_failed_not_served(self):
        report = self._report([_turn(0, status=503)])
        row = self._row(report)
        self.assertEqual(row["attribution"], "unknown")
        self.assertEqual(row["unknown_reason"], "failed_turn")
        self.assertEqual(row["verified_serving"], [])

    def test_unknown_status_and_missing_headers_stay_unknown(self):
        for overrides in ({"status": None}, {"model": None}, {"provider": None}):
            with self.subTest(overrides=overrides):
                report = self._report([_turn(0, **overrides)])
                row = self._row(report)
                self.assertEqual(row["attribution"], "unknown")
                self.assertEqual(row["unknown_reason"], "unknown_turn")
                self.assertEqual(row["verified_serving"], [])

    def test_outcome_is_never_fabricated_without_independent_checks(self):
        report = self._report([_turn(0)], tasks=[_task(checks=[])])
        row = self._row(report)
        self.assertEqual(row["outcome"], "unknown")
        self.assertEqual(row["attribution"], "single_model")

    def test_non_allowlisted_evidence_keys_are_refused(self):
        evidence = self._evidence([{**_turn(0), "prompt": "SECRET-PROMPT-BODY"}])
        with self.assertRaises(ac.AssembleError) as ctx:
            ac.assemble(evidence, self._tasks([_task()]))
        self.assertIn("prompt", str(ctx.exception))
        self.assertNotIn("SECRET-PROMPT-BODY", str(ctx.exception))

    def test_nested_extra_keys_never_reach_the_written_capture(self):
        """A nested secret in checks[]/fixes[] must not be written to the capture."""
        tasks = [_task(
            checks=[{"revision": REVISION, "suite": "independent", "kind": "test", "result": "pass",
                     "prompt": "NESTED-SECRET"}],
            fixes=[{"revision": REVISION, "by": "fresh_worker", "note": "NESTED-SECRET"}],
        )]
        capture = ac.assemble(self._evidence([_turn(0)]), self._tasks(tasks))
        serialized = json.dumps(capture)
        self.assertNotIn("NESTED-SECRET", serialized)
        self.assertNotIn("prompt", serialized)
        self.assertNotIn("note", serialized)
        self.assertEqual(set(capture["tasks"][0]["checks"][0]), {"revision", "suite", "kind", "result"})
        self.assertEqual(set(capture["tasks"][0]["fixes"][0]), {"revision", "by"})

    def test_deeply_nested_extra_keys_never_reach_the_written_capture(self):
        tasks = [_task(
            checks=[{"revision": REVISION, "suite": "independent", "kind": "test", "result": "pass",
                     "meta": {"secret": "NESTED-SECRET", "list": ["NESTED-SECRET"]}}],
            fixes=[{"revision": REVISION, "by": "reviewer", "meta": {"secret": "NESTED-SECRET"}}],
        )]
        capture = ac.assemble(self._evidence([_turn(0)]), self._tasks(tasks))
        self.assertNotIn("NESTED-SECRET", json.dumps(capture))
        self.assertNotIn("meta", json.dumps(capture))

    def test_cli_writes_no_nested_secret(self):
        tasks = [_task(checks=[{"revision": REVISION, "suite": "independent", "kind": "test",
                                "result": "pass", "prompt": "NESTED-SECRET"}])]
        evidence = self._evidence([_turn(0)])
        task_file = self._tasks(tasks)
        out = self.dir / "capture.json"
        self.assertEqual(ac.main(["--evidence", str(evidence), "--tasks", str(task_file), "--out", str(out)]), 0)
        written = out.read_text(encoding="utf-8")
        self.assertNotIn("NESTED-SECRET", written)
        self.assertNotIn("prompt", written)

    def test_evidence_for_an_unknown_revision_is_refused(self):
        with self.assertRaises(awr.InvalidCapture):
            ac.assemble(self._evidence([_turn(0, submission_revision="r9")]), self._tasks([_task()]))

    def test_blank_lines_are_ignored(self):
        evidence = self._write("turns.jsonl", "\n\n" + json.dumps(_turn(0)) + "\n\n")
        capture = ac.assemble(evidence, self._tasks([_task()]))
        self.assertEqual(len(capture["turns"]), 1)

    def test_cli_writes_a_capture_and_refuses_to_overwrite_inputs(self):
        evidence = self._evidence([_turn(0)])
        tasks = self._tasks([_task()])
        out = self.dir / "capture.json"
        self.assertEqual(ac.main(["--evidence", str(evidence), "--tasks", str(tasks), "--out", str(out)]), 0)
        written = json.loads(out.read_text(encoding="utf-8"))
        self.assertEqual(written["schema"], awr.SCHEMA)
        self.assertEqual(len(written["turns"]), 1)

        self.assertEqual(ac.main(["--evidence", str(evidence), "--tasks", str(tasks), "--out", str(evidence)]), 2)
        self.assertEqual(ac.main(["--evidence", str(self.dir / "missing.jsonl"), "--tasks", str(tasks),
                                  "--out", str(out)]), 2)
        bad = self._write("bad.jsonl", "{not json}\n")
        self.assertEqual(ac.main(["--evidence", str(bad), "--tasks", str(tasks), "--out", str(out)]), 1)

    def test_assembled_capture_is_the_contract_shape_only(self):
        capture = ac.assemble(self._evidence([_turn(0)]), self._tasks([_task()]))
        self.assertEqual(set(capture), {"schema", "tasks", "turns"})
        self.assertEqual(set(capture["turns"][0]) <= ac.TURN_ROW_FIELDS, True)


if __name__ == "__main__":
    unittest.main()
