"""Offline tests for the refresh checklist (#388). Stdlib only, no network.

Fixtures follow the real producers: discovery findings (cmd/model-discovery),
coverage (#403, linked by inputs.findings_sha256, no timestamp), the lifecycle
summary (no timestamp), eval_model, baseline.py and a release record.
"""

from __future__ import annotations

import copy
import hashlib
import json
import tempfile
import unittest
from pathlib import Path

from scripts import nuri_refresh_checklist as rc

AS_OF = "2026-12-30T06:00:00Z"
FRESH = "2026-12-30T05:30:00Z"
OLD = "2026-12-20T05:30:00Z"


def findings(generated_at=FRESH, status="listed", provider="alpha"):
    return {"schema_version": "nuri-model-discovery-findings-v1", "generated_at": generated_at,
            "providers": [{"provider": provider, "status": status, "known": [], "unbound": [], "dropped": []}]}


def coverage(complete=True, findings_sha256="auto", **counts):
    base = {k: 0 for k in ("measured", "awaiting_measurement", "verified_fold", "unpriced", "needs_review",
                            "disabled", "policy_skipped", "unavailable", "unknown_listing")}
    base.update(counts or {"measured": 1})
    offers = [{"endpoint": "alpha", "upstream_id": f"{kind}-{i}", "outcome": kind,
               "provider": "alpha", "binding": "m" if i == 0 else f"m{i}"}
              for kind, count in base.items() for i in range(count)]
    return {"schema_version": "nuri-model-coverage-v1", "inputs": {"findings_sha256": findings_sha256},
            "scope": {"expected_endpoints": ["alpha"], "unexpected_endpoints": [], "global_only_endpoints": []},
            "complete": complete, "problems": [], "endpoints": [{"endpoint": "alpha", "listing": "listed", "offers": len(offers)}],
            "counts": base, "offers": offers}


def evaluation(dry_run=False, created_at=FRESH, errors=0, rows=1, passed=True):
    return {"schema_version": "nuri-model-evaluation-v1", "dry_run": dry_run, "created_at": created_at,
            "judge_models": ["j1", "j2", "j3"],
            "results": [{"model": "m", "error": "x" if i < errors else None, "judge_scores": [0.8, 0.9, 0.7]}
                        for i in range(rows)],
            "promotion_proof": {"promotion_passed": passed, "anti_collapse_passed": True}}


def baseline(created_at=FRESH, requests=5, errors=0, dry_run=False):
    return {"schema_version": "nuri-baseline-v1", "created_at": created_at, "target": "router", "dry_run": dry_run,
            "summary": {"requests": requests, "succeeded": requests - errors, "errors": errors},
            "results": [{"model": "m", "error": "x" if i < errors else None} for i in range(requests)]}


def probe_row(binding="alpha/m", verified_served="alpha/m", result="served", generated_at=FRESH):
    return {"binding": binding, "generated_at": generated_at, "verified_served": verified_served, "result": result}


def probe_report(*rows):
    return {"schema_version": "nuri-binding-evidence-v1", "dry_run": False, "complete": True,
            "snapshot": {"findings_sha256": "auto"}, "inputs": {"coverage_sha256": "auto"},
            "bindings": list(rows), "problems": [], "coverage_problems": []}


def metrics(score):
    return {"quality_cost_score": score, "p95_ms": 10.0}


LIFECYCLE = {"bound": 1, "folded": 0, "offered": 1, "retired": 0, "pool_rows_removed": 0, "left_for_a_person": 0}


def pull_request(**kw):
    """A lifecycle PR block as an operator saves it from `gh pr view`."""
    pr = {"number": 388, "state": "merged", "draft": False, "mergeable": "mergeable",
          "checks": "passing", "review_required": False}
    pr.update(kw)
    return pr


HEALTHY_PR = pull_request()
COMPARABLE = {"holdout_sha256": "a" * 64, "tasks": 40, "judge_models": ["j1", "j2", "j3"]}
RELEASE = {"version": "402-v0.3.41", "released_at": FRESH, "dry_run": False, "status": "released"}

GOOD = {
    "discover": findings(),
    "normalize": coverage(),
    "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": HEALTHY_PR},
    "probe": probe_report(probe_row()),
    "benchmark": evaluation(),
    "simulate": baseline(),
    "compare": {"generated_at": FRESH, **COMPARABLE,
                "current": metrics(1.0), "baseline": metrics(0.9), "candidate": metrics(1.1)},
    "publish": RELEASE,
}


class ChecklistTest(unittest.TestCase):
    def run_with(self, docs, as_of=AS_OF, max_age=24.0, raw=None):
        docs, raw = copy.deepcopy(docs), raw or {}
        with tempfile.TemporaryDirectory() as tmp:
            paths, argv = {}, ["--as-of", as_of, "--max-age-hours", str(max_age), "--json-out", "out.json"]
            for step, doc in docs.items():
                paths[step] = Path(tmp) / ("%s.json" % step)
                paths[step].write_text(raw[step] if step in raw else json.dumps(doc), encoding="utf-8")
                argv += ["--%s" % step, str(paths[step])]
            if "normalize" in paths and "discover" in paths \
                    and isinstance(docs.get("normalize"), dict) \
                    and docs["normalize"].get("inputs", {}).get("findings_sha256") == "auto":
                docs["normalize"]["inputs"]["findings_sha256"] = hashlib.sha256(paths["discover"].read_bytes()).hexdigest()
                paths["normalize"].write_text(json.dumps(docs["normalize"]), encoding="utf-8")
            probe = docs.get("probe")
            if isinstance(probe, dict) and "snapshot" in probe and "inputs" in probe:
                for step, section, key in (("discover", "snapshot", "findings_sha256"),
                                           ("normalize", "inputs", "coverage_sha256")):
                    if step in paths and probe[section].get(key) == "auto":
                        probe[section][key] = hashlib.sha256(paths[step].read_bytes()).hexdigest()
                paths["probe"].write_text(json.dumps(probe), encoding="utf-8")
            report = rc.evaluate(rc.CHECKS, paths, rc.parse_time(as_of), max_age)
            return report, argv, paths

    def states(self, docs, **kw):
        report, _, _ = self.run_with(docs, **kw)
        return {row["step"]: row["state"] for row in report["steps"]}, report

    def row(self, report, step):
        return next(r for r in report["steps"] if r["step"] == step)

    # --- the clean pass and the report shape ---

    def test_all_good_passes(self):
        states, report = self.states(GOOD)
        self.assertEqual(set(states.values()), {"pass"}, states)
        self.assertEqual(report["overall"], "pass")
        self.assertIsNone(report["verified_served"])
        self.assertFalse(report["release_ready"])
        self.assertAlmostEqual(self.row(report, "normalize")["age_hours"], 0.5)  # the discovery snapshot's time
        for step in ("reconcile", "compare"):
            self.assertEqual(self.row(report, step)["age_hours"], 0.5)

    def test_undated_and_stale_summaries_cannot_pass(self):
        for step in ("reconcile", "compare"):
            doc = dict(GOOD[step])
            del doc["generated_at"]
            with self.subTest(step=step):
                self.assertEqual(self.states({step: doc})[0][step], "review")
                self.assertEqual(self.states({step: {**doc, "generated_at": OLD}})[0][step], "stale")

    def test_time_boundaries_before_rounding(self):
        for stamp in ("2026-12-30T06:00:01Z", "2026-12-29T05:59:59Z"):
            with self.subTest(stamp=stamp):
                self.assertEqual(self.states({"discover": findings(stamp)})[0]["discover"], "stale")

    def test_incomplete_or_skipped_evidence_cannot_pass(self):
        cases = [
            ("normalize", {**coverage(), "counts": {}}),
            ("normalize", {**coverage(), "offers": []}),
            ("normalize", {**coverage(measured=2), "offers": coverage()["offers"] * 2}),
            ("probe", {"dry_run": True, "bindings": [probe_row()]}),
            ("probe", [probe_row(), None]),
            ("probe", [{**probe_row(), "skipped": True}]),
            ("benchmark", {**evaluation(), "results": [{}]}),
            ("benchmark", {**evaluation(), "judge_models": ["j1", "j2", "j1"]}),
            ("benchmark", {**evaluation(), "results": [{"model": "m", "error": None, "judge_scores": []}]}),
            ("simulate", {**baseline(), "results": []}),
            ("simulate", {**baseline(), "results": baseline(errors=1)["results"]}),
            ("simulate", {**baseline(), "target": "scorer"}),
            ("compare", {**GOOD["compare"], "skipped": True}),
            ("publish", {**RELEASE, "status": "cancelled"}),
            ("publish", {**RELEASE, "status": None}),
        ]
        for step, evidence in cases:
            with self.subTest(step=step, evidence=evidence):
                states, report = self.states({**GOOD, step: evidence})
                self.assertNotEqual(states[step], "pass")
                self.assertNotEqual(report["overall"], "pass")

    def test_missing_step_is_missing_not_pass(self):
        docs = {k: v for k, v in GOOD.items() if k != "probe"}
        states, report = self.states(docs)
        self.assertEqual(states["probe"], "missing")
        self.assertEqual(report["overall"], "failed")

    def test_no_inputs_is_overall_missing(self):
        report = rc.evaluate(rc.CHECKS, {}, rc.parse_time(AS_OF), 24.0)
        self.assertEqual(report["overall"], "missing")
        self.assertEqual(report["counts"]["missing"], 8)

    def test_repeat_and_reversed_input_are_deterministic(self):
        docs = {**GOOD, "normalize": coverage(measured=2),
                "probe": probe_report(probe_row(), probe_row("alpha/m1", "alpha/m1"))}
        first, _ = self.states(docs)
        docs["probe"]["bindings"].reverse()
        second, report = self.states(docs)
        self.assertEqual(first, second)
        self.assertEqual(report["counts"]["pass"], 8)
        self.assertEqual([r["step"] for r in report["steps"]], list(rc.STEPS))

    # --- 1. an explicitly supplied path that does not exist ---

    def test_nonexistent_supplied_path_is_missing_not_an_abort(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "report.json"
            argv = ["--as-of", AS_OF, "--json-out", str(out), "--probe", str(Path(tmp) / "nope.json")]
            self.assertEqual(rc.main(argv), 3)
            report = json.loads(out.read_text())
            probe = self.row(report, "probe")
            self.assertEqual((probe["state"], probe["reason"], probe["sha256"]), ("missing", "file not found", None))
            self.assertEqual(report["overall"], "missing")  # nothing present, so nothing passed

    # --- 2 and 3. discovery: no provider id, listed without an id --

    def test_discovery_rows_without_provider_id_never_pass(self):
        for provider in (None, "", "  "):
            states, _ = self.states({**GOOD, "discover": findings(provider=provider)})
            self.assertEqual(states["discover"], "review", provider)
        states, _ = self.states({**GOOD, "discover": {**findings(), "providers": [None, {"status": "listed"}]}})
        self.assertEqual(states["discover"], "review")

    def test_failed_listing_is_review(self):
        states, _ = self.states({**GOOD, "discover": findings(status="error")})
        self.assertEqual(states["discover"], "review")

    # --- 4. coverage: schema only, unlinked, incomplete, unexpected rows --

    def test_coverage_schema_without_complete_and_counts_fails(self):
        bare = {"schema_version": "nuri-model-coverage-v1"}
        states, _ = self.states({**GOOD, "normalize": bare})
        self.assertEqual(states["normalize"], "failed")
        states, _ = self.states({**GOOD, "normalize": {**bare, "complete": "yes"}})
        self.assertEqual(states["normalize"], "failed")

    def test_coverage_not_linked_to_discovery_is_review(self):
        states, report = self.states({**GOOD, "normalize": coverage(findings_sha256="0" * 64)})
        self.assertEqual(states["normalize"], "review")
        self.assertIn("not linked", self.row(report, "normalize")["reason"])
        docs = {k: v for k, v in GOOD.items() if k != "discover"}
        states, _ = self.states(docs)
        self.assertEqual(states["normalize"], "review")

    def test_coverage_follows_the_linked_snapshot_time(self):
        states, report = self.states({**GOOD, "discover": findings(generated_at=OLD)})
        self.assertEqual(states["normalize"], "stale")  # the discovery itself is stale too
        self.assertEqual(states["discover"], "stale")
        self.assertIn("discovery snapshot behind", self.row(report, "normalize")["reason"])

    def test_incomplete_coverage_and_attention_outcomes(self):
        states, _ = self.states({**GOOD, "normalize": coverage(complete=False)})
        self.assertEqual(states["normalize"], "failed")
        for outcome in ("needs_review", "unpriced", "unknown_listing"):
            states, report = self.states({**GOOD, "normalize": coverage(**{outcome: 2})})
            self.assertEqual(states["normalize"], "review", outcome)
            self.assertEqual(self.row(report, "normalize")["detail"]["attention"], {outcome: 2})

    def test_coverage_surfaces_unexpected_and_unlisted_rows(self):
        doc = coverage()
        doc["scope"]["unexpected_endpoints"] = ["gamma"]
        states, report = self.states({**GOOD, "normalize": doc})
        self.assertEqual(states["normalize"], "review")
        self.assertEqual(self.row(report, "normalize")["detail"]["unexpected_endpoints"], ["gamma"])
        doc = coverage()
        doc["endpoints"].append({"endpoint": "beta", "listing": "error", "offers": 0})
        states, report = self.states({**GOOD, "normalize": doc})
        self.assertEqual(states["normalize"], "review")
        self.assertEqual(self.row(report, "normalize")["detail"]["not_listed"], ["beta"])

    def test_inventory_counts_are_reported_not_scored(self):
        states, report = self.states({**GOOD, "normalize": coverage(
            awaiting_measurement=3, provisional=2, unknown=4)})
        self.assertEqual(states["normalize"], "pass")
        inventory = self.row(report, "normalize")["detail"]["inventory"]
        self.assertEqual(inventory["awaiting_measurement"], 3)
        self.assertEqual(inventory["provisional"], 2)
        self.assertEqual(inventory["unknown"], 4)

    # --- 5, 6, 7. probe rows --

    def test_probe_success_requires_complete_matching_deployment_evidence(self):
        for change in ({"complete": False}, {"problems": [{}]}, {"coverage_problems": [{}]},
                       {"inputs": {"coverage_sha256": "wrong"}}, {"snapshot": {"findings_sha256": "wrong"}},
                       {"bindings": [probe_row(), probe_row()]}, {"schema_version": "unknown"},
                       {"bindings": [probe_row("outside/m", "outside/m")]}):
            with self.subTest(change=change):
                states, _ = self.states({**GOOD, "probe": {**GOOD["probe"], **change}})
                self.assertNotEqual(states["probe"], "pass")
        for docs in ({"normalize": coverage(measured=2)}, {"probe": [probe_row()]}):
            with self.subTest(docs=docs):
                self.assertNotEqual(self.states({**GOOD, **docs})[0]["probe"], "pass")

    def test_all_probe_rows_unavailable_is_failed(self):
        states, _ = self.states({**GOOD, "probe": [probe_row("a/m", None, "unavailable"), probe_row("b/m", None, "unavailable")]})
        self.assertEqual(states["probe"], "failed")

    def test_served_probe_needs_exact_attribution(self):
        for verified in (None, False, "", "other/m", "alpha/M"):
            states, _ = self.states({**GOOD, "probe": [probe_row(verified_served=verified)]})
            self.assertNotEqual(states["probe"], "pass", verified)
            self.assertEqual(states["probe"], "review", verified)
        states, _ = self.states({**GOOD, "probe": [probe_row(binding=None, verified_served=None)]})
        self.assertEqual(states["probe"], "review")

    def test_stale_and_mixed_probe_rows(self):
        states, _ = self.states({**GOOD, "probe": [probe_row(generated_at=OLD)]})
        self.assertEqual(states["probe"], "stale")
        states, _ = self.states({**GOOD, "probe": [probe_row(), probe_row("b/m", "b/m", "unavailable")]})
        self.assertEqual(states["probe"], "review")

    # --- 8. benchmark --

    def test_benchmark_without_results_cannot_pass(self):
        for results in ([], None, "x"):
            states, _ = self.states({**GOOD, "benchmark": {**evaluation(), "results": results}})
            self.assertEqual(states["benchmark"], "failed", results)

    def test_benchmark_honors_the_real_proof_fields(self):
        states, _ = self.states({**GOOD, "benchmark": evaluation(passed=False)})
        self.assertEqual(states["benchmark"], "review")
        doc = evaluation()
        doc["promotion_proof"] = {"proved": True}  # not what eval_model writes
        states, _ = self.states({**GOOD, "benchmark": doc})
        self.assertEqual(states["benchmark"], "review")
        doc = evaluation()
        doc["promotion_proof"]["anti_collapse_passed"] = False
        states, _ = self.states({**GOOD, "benchmark": doc})
        self.assertEqual(states["benchmark"], "review")

    def test_benchmark_errors_are_failed(self):
        states, _ = self.states({**GOOD, "benchmark": evaluation(errors=1, rows=2)})
        self.assertEqual(states["benchmark"], "failed")

    # --- 9. reconcile --

    def test_old_reconciliation_with_timestamp_is_stale(self):
        states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": OLD}})
        self.assertEqual(states["reconcile"], "stale")
        states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": HEALTHY_PR}})
        self.assertEqual(states["reconcile"], "pass")

    def test_reconcile_decisions_left_are_review_and_bad_counts_fail(self):
        states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "left_for_a_person": 2}})
        self.assertEqual(states["reconcile"], "review")
        states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "bound": "1"}})
        self.assertEqual(states["reconcile"], "failed")

    def test_markdown_surfaces_blockage_served_and_changes(self):
        states, report = self.states(GOOD)
        text = rc.render_markdown(report)
        self.assertIn("lifecycle PR #388 merged, not blocked", text)
        self.assertIn("1 bindings selected and served as selected", text)
        self.assertIn("+0.2 vs baseline", text)
        row = {"binding": "alpha/m", "generated_at": FRESH, "verified_served": None, "result": "identity_mismatch",
               "requested": {"provider": "alpha", "model": "m"}, "observed": {"provider": "beta", "model": "x"}}
        _, report = self.states({**GOOD, "probe": probe_report(row)})
        self.assertIn("alpha/m: selected alpha/m, served beta/x", rc.render_markdown(report))
        _, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH,
                                                        "pull_request": pull_request(state="open", draft=True)}})
        self.assertIn("lifecycle PR is a draft", rc.render_markdown(report))

    # --- 9b. the lifecycle pull request ---

    def test_blocked_lifecycle_pull_request_is_review(self):
        blocked = {
            "draft": {"draft": True},
            "conflicting": {"mergeable": "conflicting"},
            "failing_checks": {"checks": "failing"},
            "pending_checks": {"checks": "pending"},
            "no_checks": {"checks": "none"},
            "review_required": {"review_required": True},
            "unknown_mergeable": {"mergeable": "unknown"},
            "unknown_review": {"review_required": None},
            "closed": {"state": "closed"},
            "unknown_state": {"state": "weird"},
        }
        for name_, change in blocked.items():
            with self.subTest(blockage=name_):
                pr = {**pull_request(), **change, "state": change.get("state", "open")}
                states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": pr}})
                self.assertEqual(states["reconcile"], "review", name_)
                self.assertTrue(self.row(report, "reconcile")["reason"])
        states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": "nonsense"}})
        self.assertEqual(states["reconcile"], "review")
        self.assertIn("unreadable", self.row(report, "reconcile")["reason"])

    def test_healthy_lifecycle_pull_request_passes(self):
        for state in ("merged", "open"):
            states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH,
                                                                "pull_request": pull_request(state=state)}})
            self.assertEqual(states["reconcile"], "pass", state)
            self.assertEqual(self.row(report, "reconcile")["detail"]["pull_request"]["state"], state)

    def test_missing_lifecycle_pull_request_state_is_review_not_pass(self):
        # A run that bound, folded or offered something opened a PR: its blockage is unknown.
        states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH}})
        self.assertEqual(states["reconcile"], "review")
        self.assertIn("PR state not supplied", self.row(report, "reconcile")["reason"])
        # No activity at all means no pull request is expected.
        quiet = {"bound": 0, "folded": 0, "offered": 0, "retired": 0, "pool_rows_removed": 0, "left_for_a_person": 0}
        states, _ = self.states({**GOOD, "reconcile": {**quiet, "generated_at": FRESH}})
        self.assertEqual(states["reconcile"], "pass")

    # --- 7b. selected versus served ---

    def test_selected_and_served_bindings_are_reported(self):
        states, report = self.states(GOOD)
        self.assertEqual(states["probe"], "pass")
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual(comparison["matched"], 1)
        self.assertEqual(comparison["mismatched"], [])
        # A row whose observed identity is another provider's binding is not served as selected.
        row = {"binding": "alpha/m", "generated_at": FRESH, "verified_served": None, "result": "identity_mismatch",
               "requested": {"provider": "alpha", "model": "m"}, "observed": {"provider": "beta", "model": "x"}}
        states, report = self.states({**GOOD, "probe": probe_report(row)})
        self.assertEqual(states["probe"], "review")
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual(comparison["matched"], 0)
        self.assertEqual(comparison["mismatched"], [{"binding": "alpha/m", "selected": "alpha/m",
                                                      "served": "beta/x", "result": "identity_mismatch"}])

    # --- 11b. comparable baseline changes ---

    def test_compare_reports_changes_from_baseline(self):
        states, report = self.states(GOOD)
        self.assertEqual(states["compare"], "pass")
        changes = self.row(report, "compare")["detail"]["changes"]
        self.assertAlmostEqual(changes["quality_cost_score"]["vs_baseline"], 0.2)
        self.assertAlmostEqual(changes["quality_cost_score"]["vs_current"], 0.1)
        self.assertAlmostEqual(changes["p95_ms"]["vs_baseline"], 0.0)

    def test_incomparable_sides_are_review(self):
        cases = {
            "no holdout": {k: v for k, v in GOOD["compare"].items() if k != "holdout_sha256"},
            "holdout differs": {**GOOD["compare"], "candidate": {**metrics(1.1), "holdout_sha256": "b" * 64}},
            "task count differs": {**GOOD["compare"], "baseline": {**metrics(0.9), "tasks": 12}},
            "judge panel differs": {**GOOD["compare"], "current": {**metrics(1.0), "judge_models": ["j1", "j2", "j9"]}},
        }
        for name_, doc in cases.items():
            with self.subTest(case=name_):
                states, report = self.states({**GOOD, "compare": doc})
                self.assertEqual(states["compare"], "review", name_)
                self.assertIn("not comparable", self.row(report, "compare")["reason"])
                self.assertEqual(report["overall"], "review")

    def test_comparable_sides_per_side_are_accepted(self):
        doc = {**GOOD["compare"], "current": {**metrics(1.0), "holdout_sha256": "a" * 64, "tasks": 40},
               "baseline": {**metrics(0.9), "holdout_sha256": "a" * 64, "tasks": 40},
               "candidate": {**metrics(1.1), "holdout_sha256": "a" * 64, "tasks": 40}}
        states, _ = self.states({**GOOD, "compare": doc})
        self.assertEqual(states["compare"], "pass")

    # --- 10, 11, 12. simulate --

    def test_pref_evidence_is_not_a_simulation(self):
        pref = json.loads((Path(__file__).resolve().parents[1] / "bench/nuri/evidence/pref_evidence.json").read_text())
        states, _ = self.states({**GOOD, "simulate": pref})
        self.assertEqual(states["simulate"], "review")

    def test_stale_and_dry_run_simulation(self):
        states, _ = self.states({**GOOD, "simulate": baseline(created_at=OLD)})
        self.assertEqual(states["simulate"], "stale")
        states, _ = self.states({**GOOD, "simulate": baseline(dry_run=True)})
        self.assertEqual(states["simulate"], "failed")
        states, _ = self.states({**GOOD, "simulate": baseline(requests=0)})
        self.assertEqual(states["simulate"], "failed")
        states, _ = self.states({**GOOD, "simulate": baseline(errors=2)})
        self.assertEqual(states["simulate"], "failed")
        states, _ = self.states({**GOOD, "simulate": {"summary": {"requests": 5, "errors": 0}}})  # no producer schema, undated
        self.assertEqual(states["simulate"], "failed")

    # --- 13. publish --

    def test_failed_release_record_with_version_and_date_is_failed(self):
        states, _ = self.states({**GOOD, "publish": {**RELEASE, "status": "failed"}})
        self.assertEqual(states["publish"], "failed")
        states, _ = self.states({**GOOD, "publish": {"tag": "402-v0.3.41", "sha": "ab", "image": "img", "stack": "s"}})
        self.assertEqual(states["publish"], "failed")  # release.py current.json: undated, no dry_run flag
        states, _ = self.states({**GOOD, "publish": {"version": "402-v0.3.41", "dry_run": False}})
        self.assertEqual(states["publish"], "review")  # a release with no date
        states, _ = self.states({**GOOD, "publish": {**RELEASE, "dry_run": True}})
        self.assertEqual(states["publish"], "failed")
        states, _ = self.states({**GOOD, "publish": {**RELEASE, "released_at": OLD, "date": OLD}})
        self.assertEqual(states["publish"], "stale")

    # --- compare and malformed input --

    def test_changed_winner_and_non_finite_metrics_in_compare(self):
        worse = {"current": metrics(1.1), "baseline": metrics(0.9), "candidate": metrics(1.0)}
        states, _ = self.states({**GOOD, "compare": worse})
        self.assertEqual(states["compare"], "review")
        nan = float("nan")
        raw = json.dumps({"current": metrics(1.0), "baseline": metrics(0.9), "candidate": metrics(nan)})
        states, _ = self.states({**GOOD, "compare": None}, raw={"compare": raw})
        self.assertNotEqual(states["compare"], "pass")

    def test_malformed_and_invalid_json_files_fail_their_step_only(self):
        states, _ = self.states({**GOOD, "normalize": {"schema_version": "other"}})
        self.assertEqual(states["normalize"], "failed")
        states, report = self.states({**GOOD, "probe": None}, raw={"probe": "{not json"})
        self.assertEqual(states["probe"], "failed")
        self.assertIn("invalid JSON", self.row(report, "probe")["reason"])
        self.assertEqual(states["discover"], "pass")

    def test_stale_and_future_evidence_is_stale_not_pass(self):
        docs = {**GOOD, "discover": findings(generated_at=OLD), "benchmark": evaluation(created_at=OLD),
                "publish": {**RELEASE, "released_at": "2027-01-05T00:00:00Z"}}
        states, _ = self.states(docs)
        self.assertEqual((states["discover"], states["benchmark"], states["publish"]), ("stale", "stale", "stale"))

    # --- time handling --

    def test_offsets_are_converted_to_utc(self):
        states, report = self.states({**GOOD, "discover": findings(generated_at="2026-12-30T06:30:00+01:00")}, as_of="2026-12-30T08:00:00+02:00")
        self.assertEqual(states["discover"], "pass")
        self.assertEqual(report["as_of"], "2026-12-30T06:00:00Z")
        self.assertAlmostEqual(self.row(report, "discover")["age_hours"], 0.5)
        self.assertEqual(self.row(report, "normalize")["age_hours"], 0.5)

    def test_nan_inf_and_non_positive_age_limits_are_rejected(self):
        for limit in ("nan", "inf", "-inf", "0", "-1"):
            self.assertEqual(rc.main(["--as-of", AS_OF, "--max-age-hours=" + limit, "--json-out=/dev/null"]), 2, limit)
        self.assertEqual(rc.main(["--as-of", AS_OF, "--json-out=/dev/null"]), 3)  # the default limit is fine

    # --- CLI --

    def test_hardlinked_reports_are_rejected_before_any_write(self):
        for source, target in (("input", "json"), ("input", "markdown"), ("json", "markdown")):
            with self.subTest(source=source, target=target), tempfile.TemporaryDirectory() as tmp:
                paths = {key: Path(tmp) / key for key in ("input", "json", "markdown")}
                paths["input"].write_text(json.dumps(findings()), encoding="utf-8")
                if source == "json":
                    paths[source].write_text("existing report", encoding="utf-8")
                paths[target].hardlink_to(paths[source])
                before = {p: p.read_bytes() for p in paths.values() if p.exists()}
                args = ["--discover", str(paths["input"]),
                        "--json-out", str(paths["json"]), "--markdown-out", str(paths["markdown"])]
                with self.assertRaises(rc.InputError):
                    rc.run(rc.build_parser().parse_args(args))
                self.assertEqual(before, {p: p.read_bytes() for p in paths.values() if p.exists()})

    def test_cli_exit_codes_and_outputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            out, md = Path(tmp) / "report.json", Path(tmp) / "report.md"
            argv = ["--as-of", AS_OF, "--json-out", str(out), "--markdown-out", str(md)]
            self.assertEqual(rc.main(argv), 3)
            report = json.loads(out.read_text())
            self.assertEqual(report["overall"], "missing")
            self.assertIn("pass 0, review 0, failed 0, missing 8, stale 0", md.read_text())
            self.assertEqual(rc.main(["--as-of", "not-a-date", "--json-out", str(out)]), 2)
            argv += ["--discover", str(out)]
            self.assertEqual(rc.main(argv), 2)  # output may not overwrite an input

    # --- F1-F5: fail-closed regressions from the independent review of #476 ---

    def test_f1_pr_draft_must_be_explicitly_false(self):
        healthy_open = pull_request(state="open")
        for draft in (None, "true", "false", "True", 1, 0):
            with self.subTest(draft=draft):
                pr = {**healthy_open, "draft": draft}
                states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": pr}})
                self.assertEqual(states["reconcile"], "review", draft)
                self.assertTrue(self.row(report, "reconcile")["reason"])
        absent = {k: v for k, v in healthy_open.items() if k != "draft"}
        states, report = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": absent}})
        self.assertEqual(states["reconcile"], "review")
        self.assertTrue(self.row(report, "reconcile")["reason"])
        # Only an explicit boolean False is a clear draft state.
        states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH, "pull_request": healthy_open}})
        self.assertEqual(states["reconcile"], "pass")

    def test_f2_spoofed_observed_never_counts_as_matched(self):
        # verified_served claims the binding, but the observed identity is another model:
        # the requested/observed pair decides, never the spoofable verified_served claim.
        spoof = {"binding": "alpha/m", "generated_at": FRESH, "verified_served": "alpha/m", "result": "served",
                 "requested": {"provider": "alpha", "model": "m"},
                 "observed": {"provider": "alpha", "model": "spoofed"}}
        states, report = self.states({**GOOD, "probe": probe_report(spoof)})
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual(comparison["matched"], 0)
        self.assertEqual(comparison["mismatched"], [{"binding": "alpha/m", "selected": "alpha/m",
                                                    "served": "alpha/spoofed", "result": "served"}])
        self.assertNotEqual(states["probe"], "pass")  # a mismatch never passes
        # A served row whose observed identity equals the request is matched.
        honest = {**spoof, "observed": {"provider": "alpha", "model": "m"}}
        states, report = self.states({**GOOD, "probe": probe_report(honest)})
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual((comparison["matched"], comparison["mismatched"]), (1, []))
        self.assertEqual(states["probe"], "pass")
        # A trusted alias attestation also matches a differing observed identity.
        aliased = {**spoof, "observed": {"provider": "alpha", "model": "alias"},
                   "alias_evidence": {"build_id": "build-1", "settings_sha256": "c" * 64}}
        _, report = self.states({**GOOD, "probe": probe_report(aliased)})
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual((comparison["matched"], comparison["mismatched"]), (1, []))
        # A producer-format row without an observed identity cannot be matched either.
        no_observed = {k: v for k, v in spoof.items() if k != "observed"}
        _, report = self.states({**GOOD, "probe": probe_report(no_observed)})
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual(comparison["matched"], 0)
        self.assertEqual(len(comparison["mismatched"]), 1)

    def test_f2_alias_evidence_requires_producer_shape(self):
        base = {"binding": "alpha/m", "generated_at": FRESH, "verified_served": "alpha/m", "result": "served",
                "requested": {"provider": "alpha", "model": "m"},
                "observed": {"provider": "alpha", "model": "alias"}}
        bad_evidence = ("yes", 123, [1], {"junk": 1},
                        {"build_id": "", "settings_sha256": "c" * 64},
                        {"build_id": "build-1", "settings_sha256": ""},
                        {"build_id": "build-1", "settings_sha256": "g" * 64},
                        {"build_id": "build-1", "settings_sha256": "C" * 64},
                        {"build_id": "build 1", "settings_sha256": "c" * 64},
                        {"build_id": 1, "settings_sha256": "c" * 64})
        for evidence in bad_evidence:
            with self.subTest(alias_evidence=evidence):
                row = {**base, "alias_evidence": evidence}
                states, report = self.states({**GOOD, "probe": probe_report(row)})
                comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
                self.assertEqual((comparison["matched"], comparison["mismatched_total"]), (0, 1))
                self.assertNotEqual(states["probe"], "pass")
        good = {"build_id": "build-1", "settings_sha256": "c" * 64}
        _, report = self.states({**GOOD, "probe": probe_report({**base, "alias_evidence": good})})
        self.assertEqual(self.row(report, "probe")["detail"]["selected_vs_served"]["matched"], 1)
        # Alias evidence on a row that did not serve never matches.
        not_served = {**base, "result": "identity_mismatch", "alias_evidence": good}
        _, report = self.states({**GOOD, "probe": probe_report(not_served)})
        self.assertEqual(self.row(report, "probe")["detail"]["selected_vs_served"]["matched"], 0)

    def test_f3_holdout_resolved_per_side_and_malformed_evidence_flagged(self):
        # Top-level holdout absent, one side without it: all three sides must resolve.
        doc = {k: v for k, v in GOOD["compare"].items() if k != "holdout_sha256"}
        doc["current"] = {**metrics(1.0), "holdout_sha256": "a" * 64}
        doc["baseline"] = {**metrics(0.9), "holdout_sha256": "a" * 64}
        states, report = self.states({**GOOD, "compare": doc})
        self.assertEqual(states["compare"], "review")
        self.assertIn("not comparable", self.row(report, "compare")["reason"])
        # Present-but-malformed tasks / judge_models are flagged, never silently dropped.
        for change in ({"tasks": "40"}, {"judge_models": "j1,j2,j3"},
                       {"candidate": {**metrics(1.1), "tasks": "40"}},
                       {"baseline": {**metrics(0.9), "judge_models": "j1"}},
                       {"tasks": True}, {"judge_models": {"j1": 1}},
                       {"tasks": -1}, {"judge_models": ["j1", 1]}):
            with self.subTest(change=change):
                states, report = self.states({**GOOD, "compare": {**GOOD["compare"], **change}})
                self.assertEqual(states["compare"], "review", change)
                self.assertIn("not comparable", self.row(report, "compare")["reason"])
        # All three sides resolving to the same holdout without a top-level value passes.
        doc = {k: v for k, v in GOOD["compare"].items() if k != "holdout_sha256"}
        for side, score in (("current", 1.0), ("baseline", 0.9), ("candidate", 1.1)):
            doc[side] = {**metrics(score), "holdout_sha256": "a" * 64}
        states, _ = self.states({**GOOD, "compare": doc})
        self.assertEqual(states["compare"], "pass")

    def test_f4_unserved_rows_excluded_and_mismatch_total_reported(self):
        def spoof(i):
            return {"binding": "alpha/m%d" % i, "generated_at": FRESH, "verified_served": "alpha/m%d" % i,
                    "result": "served", "requested": {"provider": "alpha", "model": "m%d" % i},
                    "observed": {"provider": "alpha", "model": "other"}}
        rows = [spoof(i) for i in range(7)]
        rows.append({"binding": "alpha/u", "generated_at": FRESH, "verified_served": None, "result": "unavailable",
                     "requested": {"provider": "alpha", "model": "u"}, "observed": {"provider": None, "model": None}})
        rows.append({"binding": "alpha/s", "generated_at": OLD, "verified_served": None, "result": "stale",
                     "requested": {"provider": "alpha", "model": "s"}, "observed": {"provider": "alpha", "model": "other"}})
        _, report = self.states({**GOOD, "probe": probe_report(*rows)})
        comparison = self.row(report, "probe")["detail"]["selected_vs_served"]
        self.assertEqual(comparison["matched"], 0)
        self.assertEqual(comparison["mismatched_total"], 7)  # real mismatches are never truncated away
        self.assertEqual(len(comparison["mismatched"]), 5)  # the display stays bounded
        shown = {m["binding"] for m in comparison["mismatched"]}
        self.assertNotIn("alpha/u", shown)  # unavailable rows never served anything
        self.assertNotIn("alpha/s", shown)  # stale rows are not selected-vs-served mismatches

    def test_f5_retired_and_pool_rows_removed_are_strict_ints(self):
        quiet = {"bound": 0, "folded": 0, "offered": 0, "left_for_a_person": 0}
        for key in ("retired", "pool_rows_removed"):
            for bad in ("2", "0", 2.0, True, [2], None):
                with self.subTest(key=key, bad=bad):
                    states, report = self.states({**GOOD, "reconcile": {**quiet, key: bad, "generated_at": FRESH}})
                    self.assertEqual(states["reconcile"], "failed", (key, bad))
                    self.assertTrue(self.row(report, "reconcile")["reason"])
            # A malformed count is not ignored even when a healthy PR block is supplied.
            states, _ = self.states({**GOOD, "reconcile": {**LIFECYCLE, "generated_at": FRESH,
                                                            "pull_request": HEALTHY_PR, key: "2"}})
            self.assertEqual(states["reconcile"], "failed", key)
        # Valid ints still count as activity when no PR block is supplied.
        states, report = self.states({**GOOD, "reconcile": {**quiet, "retired": 2, "generated_at": FRESH}})
        self.assertEqual(states["reconcile"], "review")
        self.assertIn("PR state not supplied", self.row(report, "reconcile")["reason"])
        states, _ = self.states({**GOOD, "reconcile": {**quiet, "retired": 0, "pool_rows_removed": 0, "generated_at": FRESH}})
        self.assertEqual(states["reconcile"], "pass")


if __name__ == "__main__":
    unittest.main()
