"""Offline tests for the refresh checklist (#388). Stdlib only, no network."""

from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from scripts import nuri_refresh_checklist as rc

AS_OF = "2026-12-30T06:00:00Z"
FRESH = "2026-12-30T05:30:00Z"
OLD = "2026-12-20T05:30:00Z"


def findings(generated_at=FRESH, status="listed"):
    return {"schema_version": "nuri-model-discovery-findings-v1", "generated_at": generated_at,
            "providers": [{"provider": "alpha", "status": status, "known": [], "unbound": []}]}


def coverage(complete=True, **counts):
    base = {k: 0 for k in ("measured", "awaiting_measurement", "verified_fold", "unpriced", "needs_review",
                            "disabled", "policy_skipped", "unavailable", "unknown_listing")}
    base.update(counts)
    return {"schema_version": "nuri-model-coverage-v1", "complete": complete, "problems": [], "counts": base}


def evaluation(dry_run=True, created_at=FRESH, errors=0, proved=True):
    return {"schema_version": "nuri-model-evaluation-v1", "dry_run": dry_run, "created_at": created_at,
            "results": [{"error": "x"} for _ in range(errors)] + [{"model": "m", "error": None}],
            "promotion_proof": {"proved": proved}}


def metrics(score):
    return {"quality_cost_score": score, "p95_ms": 10.0}


GOOD = {
    "discover": findings(),
    "normalize": coverage(),
    "reconcile": {"bound": 1, "folded": 0, "offered": 1, "retired": 0, "pool_rows_removed": 0, "left_for_a_person": 0},
    "probe": [{"binding": "alpha/m", "generated_at": FRESH, "verified_served": "alpha/m", "result": "served"}],
    "benchmark": evaluation(dry_run=False),
    "simulate": {"summary": {"requests": 5, "errors": 0}},
    "compare": {"current": metrics(1.0), "baseline": metrics(0.9), "candidate": metrics(1.1)},
    "publish": {"version": "402-v0.3.41", "released_at": FRESH, "dry_run": False},
}


class ChecklistTest(unittest.TestCase):
    def run_with(self, docs, as_of=AS_OF, max_age=24.0):
        with tempfile.TemporaryDirectory() as tmp:
            paths, argv = {}, ["--as-of", as_of, "--max-age-hours", str(max_age), "--json-out", "out.json"]
            for step, doc in docs.items():
                paths[step] = Path(tmp) / ("%s.json" % step)
                paths[step].write_text(json.dumps(doc), encoding="utf-8")
                argv += ["--%s" % step, str(paths[step])]
            report = rc.evaluate(rc.CHECKS, paths, rc.parse_time(as_of), max_age)
            return report, argv

    def states(self, docs, **kw):
        report, _ = self.run_with(docs, **kw)
        return {row["step"]: row["state"] for row in report["steps"]}, report

    def test_all_good_passes(self):
        states, report = self.states(GOOD)
        self.assertEqual(set(states.values()), {"pass"}, states)
        self.assertEqual(report["overall"], "pass")
        self.assertIsNone(report["verified_served"])
        self.assertFalse(report["release_ready"])

    def test_missing_step_is_missing_not_pass(self):
        docs = {k: v for k, v in GOOD.items() if k != "probe"}
        states, report = self.states(docs)
        self.assertEqual(states["probe"], "missing")
        self.assertEqual(report["overall"], "failed")
        self.assertEqual(report["steps"][3]["next_action"], rc.NEXT_ACTION["missing"])

    def test_no_inputs_is_overall_missing(self):
        report = rc.evaluate(rc.CHECKS, {}, rc.parse_time(AS_OF), 24.0)
        self.assertEqual(report["overall"], "missing")
        self.assertEqual(report["counts"]["missing"], 8)

    def test_stale_evidence_is_stale_not_pass(self):
        docs = {**GOOD, "discover": findings(generated_at=OLD), "benchmark": evaluation(dry_run=False, created_at=OLD)}
        states, _ = self.states(docs)
        self.assertEqual(states["discover"], "stale")
        self.assertEqual(states["benchmark"], "stale")

    def test_future_timestamp_is_stale(self):
        states, _ = self.states({**GOOD, "publish": {**GOOD["publish"], "released_at": "2027-01-05T00:00:00Z"}})
        self.assertEqual(states["publish"], "stale")

    def test_dry_run_benchmark_and_publish_cannot_pass(self):
        states, report = self.states({**GOOD, "benchmark": evaluation(dry_run=True), "publish": {"version": "x", "dry_run": True}})
        self.assertEqual(states["benchmark"], "failed")
        self.assertEqual(states["publish"], "failed")
        self.assertEqual(report["overall"], "failed")

    def test_failed_listing_and_incomplete_coverage(self):
        states, _ = self.states({**GOOD, "discover": findings(status="error"), "normalize": coverage(complete=False)})
        self.assertEqual(states["discover"], "review")
        self.assertEqual(states["normalize"], "failed")

    def test_repeat_and_reversed_input_are_deterministic(self):
        docs = {**GOOD, "probe": [
            {"binding": "alpha/m", "generated_at": FRESH, "verified_served": "alpha/m", "result": "served"},
            {"binding": "beta/m", "generated_at": FRESH, "verified_served": "beta/m", "result": "unavailable"},
        ]}
        first, _ = self.states(docs)
        docs["probe"] = list(reversed(docs["probe"])) + [docs["probe"][0]]
        second, report = self.states(docs)
        self.assertEqual(first, second)
        self.assertEqual(report["counts"]["pass"], 8)
        self.assertEqual([r["step"] for r in report["steps"]], list(rc.STEPS))

    def test_changed_winner_in_compare_is_review(self):
        worse = {"current": metrics(1.1), "baseline": metrics(0.9), "candidate": metrics(1.0)}
        states, _ = self.states({**GOOD, "compare": worse})
        self.assertEqual(states["compare"], "review")

    def test_unattributed_probe_is_review(self):
        states, _ = self.states({**GOOD, "probe": [{"binding": "a/m", "generated_at": FRESH, "verified_served": None, "result": "served"}]})
        self.assertEqual(states["probe"], "review")

    def test_malformed_file_is_failed_not_crash(self):
        docs = {**GOOD, "normalize": {"schema_version": "other"}}
        states, _ = self.states(docs)
        self.assertEqual(states["normalize"], "failed")

    def test_cli_exit_codes_and_outputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "report.json"
            md = Path(tmp) / "report.md"
            argv = ["--as-of", AS_OF, "--json-out", str(out), "--markdown-out", str(md)]
            self.assertEqual(rc.main(argv), 3)
            report = json.loads(out.read_text())
            self.assertEqual(report["overall"], "missing")
            self.assertIn("pass 0, review 0, failed 0, missing 8, stale 0", md.read_text())
            self.assertEqual(rc.main(["--as-of", "not-a-date", "--json-out", str(out)]), 2)
            argv += ["--discover", str(out)]
            self.assertEqual(rc.main(argv), 2)  # output may not overwrite an input


if __name__ == "__main__":
    unittest.main()
