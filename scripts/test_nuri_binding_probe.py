#!/usr/bin/env python3
"""Offline tests for the per-binding probe plan and evidence verifier (#382).

The coverage fixture is the real output of scripts/nuri_model_coverage.py
--endpoint-names (#403 at 647c0b57a) over its own synthetic findings; nothing
here calls a provider.
"""

from __future__ import annotations

import contextlib
import io
import json
import os
import re
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_binding_probe as probe  # noqa: E402

HERE = Path(__file__).resolve().parent
FIXTURE = HERE / "fixtures" / "nuri_binding_probe" / "coverage.json"
AS_OF = "2026-06-02T12:00:00Z"
SNAPSHOT = "203bd80f1ad86a9f77ca729137fa87c35d2a2375306db44bcb513f0e7a4f91aa"  # fixture inputs.findings_sha256
FRESH = "2026-06-02T11:00:00Z"
OLD = "2026-05-01T11:00:00Z"


def coverage():
    return json.loads(FIXTURE.read_text(encoding="utf-8"))


def write_coverage(doc):
    tmp = tempfile.TemporaryDirectory()
    path = Path(tmp.name) / "cov.json"
    path.write_text(json.dumps(doc), encoding="utf-8")
    return tmp, path


def sample(binding, **fields):
    return {"binding": binding, "snapshot_sha256": SNAPSHOT, "generated_at": FRESH, "http": 200,
            "latency_ms": 321, "served": None, "empty": False, **fields}


def served(binding, **fields):
    provider, model = binding.split("/", 1)
    return sample(binding, served={"provider": provider, "model": model}, **fields)


def verify(samples, attestations=None, **kwargs):
    kwargs.setdefault("as_of", probe.parse_time(AS_OF))
    kwargs.setdefault("max_age", 24.0)
    kwargs.setdefault("generated_at", AS_OF)
    if isinstance(attestations, dict):
        attestations = [attestations]
    return probe.verify(probe.load_coverage(FIXTURE), samples, attestations=attestations, **kwargs)


def attestation(**overrides):
    """Operator-supplied trusted alias proof matching AliasTests' pair."""
    proof = {"verified": True, "provider": "beta_forge", "requested_model": "glorp-3",
             "observed_model": "glorp-3-0614", "build_id": "glorp-3-0614", "settings_sha256": "a" * 64}
    proof.update(overrides)
    return proof


def unescaped_pipes(line):
    """Count pipes not preceded by an odd number of backslashes (GFM table rules)."""
    backslashes, count = 0, 0
    for char in line:
        if char == "\\":
            backslashes += 1
        else:
            count += char == "|" and backslashes % 2 == 0
            backslashes = 0
    return count


def md_escape(value):
    """Independent reference for the renderer's escaping."""
    text = re.sub(r"[\r\n]+", " ", str(value))
    return re.sub(r"(\\*)\|", lambda m: "\\" * (2 * len(m.group(1)) + 1) + "|", text)


def row(report, binding):
    return next(r for r in report["bindings"] if r["binding"] == binding)


def planned_bindings():
    return [b["binding"] for b in probe.plan(probe.load_coverage(FIXTURE), AS_OF)["bindings"]]


class PlanTests(unittest.TestCase):
    def test_real_coverage_plans_one_row_per_wire_identity_across_endpoints(self):
        report = probe.plan(probe.load_coverage(FIXTURE), AS_OF)
        self.assertEqual(report["schema_version"], "nuri-binding-evidence-v1")
        self.assertEqual([b["endpoint"] for b in report["bindings"]].count("endpoint-01"), 6)
        self.assertEqual({b["requested"]["provider"] for b in report["bindings"]},
                         {"alpha_gateway", "beta_forge", "delta_relay"})
        talios = row(report, "alpha_gateway/talios-2")
        self.assertEqual(talios["offers"], ["payg:talios-2", "talios-2"])  # fold shares one binding
        self.assertEqual(talios["requested"], {"provider": "alpha_gateway", "model": "talios-2", "canonical_id": "talios-2"})
        self.assertEqual(len({b["binding"] for b in report["bindings"]}), len(report["bindings"]))
        self.assertEqual(report["counts"], {"planned": 9})

    def test_dry_run_never_reports_served_or_success(self):
        report = probe.plan(probe.load_coverage(FIXTURE), AS_OF)
        self.assertTrue(report["dry_run"])
        self.assertIsNone(report["verified_served"])
        self.assertNotIn("complete", report)
        for r in report["bindings"]:
            self.assertEqual(r["result"], "planned")
            self.assertIsNone(r["verified_served"])
            self.assertIsNone(r["observed"])
        self.assertNotIn("served", json.dumps(report["counts"]))
        md = probe.render_markdown(report)
        self.assertIn("Dry run", md)
        self.assertNotIn("PASS", md)

    def test_global_only_offers_are_never_probe_targets(self):
        doc = coverage()
        doc["global_only"] = {"offers": [
            {"provider": "shared_pool", "binding": "g-%d" % i, "upstream_id": "g-%d" % i,
             "endpoint": "endpoint-%d" % (i % 3), "outcome": "awaiting_measurement", "listed": True}
            for i in range(50)]}
        tmp, path = write_coverage(doc)
        with tmp:
            report = probe.plan(probe.load_coverage(path), AS_OF)
        self.assertEqual(len(report["bindings"]), 9)
        self.assertFalse({b["binding"] for b in report["bindings"]} & {"shared_pool/g-%d" % i for i in range(50)})
        self.assertEqual(sorted(o for b in report["bindings"] for o in b["offers"]),
                         sorted(o["upstream_id"] for o in doc["offers"] if o["binding"] and o["provider"]))
        self.assertIn("sunder-1", [o for b in report["bindings"] for o in b["offers"]])  # delta_relay bound offer
        self.assertEqual(sorted(e["upstream_id"] for e in report["not_planned"]),
                         ["curio-1", "mumble-x", "sunder-1", "syn:mumble-x", "whatever-1"])

    def test_incomplete_or_problem_coverage_fails_closed(self):
        for mutate in (lambda d: d.update(complete=False), lambda d: d.update(complete=None),
                       lambda d: d.update(problems=[{"kind": "x"}]), lambda d: d.pop("offers"),
                       lambda d: d["offers"].append("not-a-row")):
            with self.subTest(mutate=mutate):
                doc = coverage()
                mutate(doc)
                tmp, path = write_coverage(doc)
                with tmp, self.assertRaises(probe.InputError):
                    probe.load_coverage(path)

    def test_bound_row_without_provider_fails_closed(self):
        doc = coverage()
        for offer in doc["offers"]:
            if offer["binding"]:
                offer.pop("provider")
        tmp, path = write_coverage(doc)
        with tmp, self.assertRaisesRegex(probe.InputError, "--endpoint-names"):
            probe.load_coverage(path)

    def test_no_probe_targets_fails_closed(self):
        doc = coverage()
        doc["offers"] = [o for o in doc["offers"] if not o["binding"]]
        tmp, path = write_coverage(doc)
        with tmp, self.assertRaisesRegex(probe.InputError, "no probe targets"):
            probe.load_coverage(path)

    def test_coverage_without_a_snapshot_hash_fails_closed(self):
        doc = coverage()
        doc["inputs"]["findings_sha256"] = None
        tmp, path = write_coverage(doc)
        with tmp, self.assertRaisesRegex(probe.InputError, "findings hash"):
            probe.load_coverage(path)

    def test_malformed_identity_and_snapshot_cannot_be_planned(self):
        for key, value in (("binding", "  "), ("provider", " "), ("binding", 123), ("findings_sha256", "bad")):
            with self.subTest(key=key, value=value):
                doc = coverage()
                if key == "findings_sha256":
                    doc["inputs"][key] = value
                else:
                    next(r for r in doc["offers"] if r["binding"])[key] = value
                tmp, path = write_coverage(doc)
                with tmp, self.assertRaises(probe.InputError):
                    probe.load_coverage(path)

    def test_cli_writes_plan_without_samples(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "plan.json"
            md = Path(tmp) / "plan.md"
            code = probe.main(["--coverage", str(FIXTURE), "--json-out", str(out), "--markdown-out", str(md), "--generated-at", AS_OF])
            self.assertEqual(code, 0)
            self.assertIn("Dry run", md.read_text())
            self.assertTrue(json.loads(out.read_text())["dry_run"])


class IdentityTests(unittest.TestCase):
    def test_exact_identity_is_verified_and_retains_latency(self):
        report = verify([served("beta_forge/glorp-3", latency_ms=87)])
        r = row(report, "beta_forge/glorp-3")
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["observed"], {"provider": "beta_forge", "model": "glorp-3"})
        self.assertEqual(r["latency_ms"], 87)
        self.assertEqual(r["reason"], probe.REASONS["served"])

    def test_no_inferred_equivalence_across_wire_names(self):
        cases = {
            # same provider, different response id: not a verified rescue, an identity mismatch
            "alpha_gateway/zorblatt-9": {"provider": "alpha_gateway", "model": "hf:zorblatt-9"},
            "alpha_gateway/talios-2": {"provider": "alpha_gateway", "model": "payg:talios-2"},
            "beta_forge/beta-talios-2": {"provider": "beta_forge", "model": "talios-2"},
            "alpha_gateway/vendorx/quix-1017": {"provider": "alpha_gateway", "model": "vendorx/quix-1214"},
        }
        for binding, observed in cases.items():
            with self.subTest(binding=binding):
                r = row(verify([sample(binding, served=observed)]), binding)
                self.assertEqual(r["result"], "identity_mismatch")
                self.assertIsNone(r["verified_served"])
                self.assertEqual(r["observed"], observed)
                self.assertEqual(r["requested"], {"provider": binding.split("/")[0], "model": binding.split("/", 1)[1],
                                                 "canonical_id": r["requested"]["canonical_id"]})

    def test_same_model_name_on_another_endpoint_is_a_fallback(self):
        r = row(verify([sample("alpha_gateway/zz-orp-1", served={"provider": "beta_forge", "model": "zz-orp-1"})]),
                "alpha_gateway/zz-orp-1")
        self.assertEqual(r["result"], "fallback")
        self.assertIsNone(r["verified_served"])
        self.assertEqual(r["observed"]["provider"], "beta_forge")

    def test_missing_attribution(self):
        r = row(verify([sample("alpha_gateway/zz-orp-1"), sample("alpha_gateway/zz-orp-2", served={"provider": "alpha_gateway", "model": None})]),
                "alpha_gateway/zz-orp-1")
        self.assertEqual((r["result"], r["verified_served"]), ("missing_attribution", None))
        r2 = row(verify([sample("alpha_gateway/zz-orp-2", served={"provider": "alpha_gateway", "model": None})]), "alpha_gateway/zz-orp-2")
        self.assertEqual(r2["result"], "missing_attribution")


class AliasTests(unittest.TestCase):
    """#420: a different response id alone is not a verified rescue."""
    BINDING = "beta_forge/glorp-3"
    ALIAS = {"provider": "beta_forge", "model": "glorp-3-0614"}

    def attested(self, served=None, sample_fields=None, **overrides):
        """A sample claiming an alias; ``overrides`` change the claim, ``sample_fields`` the record."""
        served = served or self.ALIAS
        claim = {"verified": True, "provider": "beta_forge", "requested_model": "glorp-3",
                 "observed_model": "glorp-3-0614", "build_id": "glorp-3-0614", "settings_sha256": "a" * 64}
        claim.update(overrides)
        return sample(self.BINDING, served=served, attestation=claim, **(sample_fields or {}))

    def test_reversible_namespace_without_evidence_is_an_identity_mismatch(self):
        r = row(verify([sample("alpha_gateway/zorblatt-9", served={"provider": "alpha_gateway", "model": "hf:zorblatt-9"})]),
                "alpha_gateway/zorblatt-9")
        self.assertEqual((r["result"], r["verified_served"]), ("identity_mismatch", None))
        self.assertEqual((r["requested"]["model"], r["observed"]["model"]), ("zorblatt-9", "hf:zorblatt-9"))
        self.assertNotIn("alias_evidence", r)

    def test_in_sample_attestation_alone_never_verifies_an_alias(self):
        # #454: a claim inside the untrusted sample is not independent verification.
        r = row(verify([self.attested()]), self.BINDING)
        self.assertEqual((r["result"], r["verified_served"]), ("identity_mismatch", None))
        self.assertNotIn("alias_evidence", r)
        self.assertFalse(verify([self.attested()])["complete"])
        for attestation in ({"build_id": None}, {"settings_sha256": ""}, {"verified": False}, {"observed_model": "glorp-4"}):
            # in-sample variants are equally ignored, whatever they claim
            self.assertEqual(row(verify([self.attested(**attestation)]), self.BINDING)["result"], "identity_mismatch")
        for bad in ("yes", 1, [], None):
            r = row(verify([sample(self.BINDING, served=self.ALIAS, attestation=bad)]), self.BINDING)
            self.assertEqual(r["result"], "identity_mismatch")

    def test_unknown_attribution_is_not_an_alias(self):
        r = row(verify([sample(self.BINDING, attestation={"verified": True})], attestation()), self.BINDING)
        self.assertEqual((r["result"], r["verified_served"]), ("missing_attribution", None))

    def test_operator_attestation_matching_the_sample_verifies_an_alias(self):
        r = row(verify([self.attested()], attestation()), self.BINDING)
        self.assertEqual((r["result"], r["verified_served"]), ("served", self.BINDING))
        self.assertEqual(r["observed"], self.ALIAS)  # raw ids kept, nothing stripped
        self.assertEqual(r["reason"], probe.REASONS["alias_served"])
        self.assertEqual(r["alias_evidence"], {"build_id": "glorp-3-0614", "settings_sha256": "a" * 64})
        # other bindings have no record, so the report is never complete
        self.assertFalse(verify([self.attested()], attestation())["complete"])

    def test_operator_attestation_must_match_the_sample_evidence(self):
        for proof in (attestation(build_id="other"), attestation(settings_sha256="b" * 64),
                      attestation(observed_model="glorp-4"), attestation(requested_model="glorp-4"),
                      attestation(provider="delta_relay"), attestation(verified=False), attestation(verified="true")):
            with self.subTest(proof=proof):
                report = verify([self.attested()], proof)
                r = row(report, self.BINDING)
                self.assertEqual((r["result"], r["verified_served"]), ("identity_mismatch", None))
                self.assertNotIn("alias_evidence", r)
                self.assertNotIn("other", json.dumps(report))

    def test_operator_attestation_is_not_a_free_pass_without_a_matching_sample(self):
        # trusted proof names a pair the record does not show: no alias credit; exact id still served directly
        self.assertEqual(row(verify([served(self.BINDING)], attestation(observed_model="glorp-3")), self.BINDING)["result"], "served")
        r = row(verify([sample(self.BINDING, served={"provider": "beta_forge", "model": "beta-talios-2"})], attestation()), self.BINDING)
        self.assertEqual((r["result"], r["verified_served"]), ("identity_mismatch", None))

    def test_malformed_digest_or_build_is_rejected_and_not_echoed(self):
        for proof in (attestation(settings_sha256="x"), attestation(settings_sha256="a" * 63), attestation(settings_sha256="g" * 64),
                      attestation(settings_sha256="A" * 64), attestation(build_id="x\nprivate note"),
                      attestation(build_id="a b"), attestation(build_id="a" * 129), attestation(build_id=""), attestation(build_id=None)):
            with self.subTest(proof=proof):
                report = verify([self.attested()], proof)
                self.assertEqual(row(report, self.BINDING)["result"], "identity_mismatch")
                self.assertNotIn("private", json.dumps(report))

    def test_operator_attestation_duplicates_conflict(self):
        r = row(verify([self.attested()], [attestation(), attestation(build_id="other")]), self.BINDING)
        self.assertEqual((r["result"], r["verified_served"]), ("conflicting", None))
        self.assertNotIn("alias_evidence", r)
        # an exact duplicate is one proof, not a conflict
        self.assertEqual(row(verify([self.attested()], [attestation(), attestation()]), self.BINDING)["result"], "served")

    def test_same_time_samples_with_differing_evidence_conflict(self):
        # #454: identical wire ids but differing build or digest, either order: no winner
        other = self.attested(build_id="glorp-3-0615")
        for records in ([self.attested(), other], [other, self.attested()]):
            with self.subTest(order=records[0]["attestation"]["build_id"]):
                r = row(verify(records, attestation()), self.BINDING)
                self.assertEqual((r["result"], r["verified_served"], r["observed"]), ("conflicting", None, None))
                self.assertNotIn("alias_evidence", r)
                self.assertFalse(verify(records, attestation())["complete"])

    def test_failover_flag_marks_a_known_rescue_within_the_provider(self):
        for flag in (True, "true", 1, "yes"):
            with self.subTest(flag=flag):
                for record in (self.attested(sample_fields={"failover_used": flag}), served(self.BINDING, failover_used=flag)):
                    r = row(verify([record], attestation()), self.BINDING)
                    # a real boolean true is a known rescue; a non-boolean flag makes the record invalid
                    want = "fallback" if flag is True else "invalid_record"
                    self.assertEqual((r["result"], r["verified_served"]), (want, None))
                    self.assertNotIn("alias_evidence", r)
        # an explicit false is a statement, not a rescue; omitted is unchanged
        self.assertEqual(row(verify([served(self.BINDING, failover_used=False)]), self.BINDING)["result"], "served")

    def test_served_build_or_digest_disagreeing_with_the_proof_rejects_the_alias(self):
        for served_extra, want in (({"build_id": "other"}, "identity_mismatch"), ({"settings_sha256": "b" * 64}, "identity_mismatch"),
                                   ({"build_id": "glorp-3-0614", "settings_sha256": "a" * 64}, "served")):
            with self.subTest(served_extra=served_extra):
                r = row(verify([self.attested(served={**self.ALIAS, **served_extra})], attestation()), self.BINDING)
                self.assertEqual(r["result"], want)
                self.assertEqual(r["verified_served"], self.BINDING if want == "served" else None)

    def test_alias_evidence_is_provider_scoped_per_record_not_shared(self):
        report = verify([self.attested(), sample("alpha_gateway/zz-orp-1", served={"provider": "alpha_gateway", "model": "zz-orp-1-pro"})], attestation())
        self.assertEqual(row(report, "alpha_gateway/zz-orp-1")["result"], "identity_mismatch")
        self.assertFalse(report["complete"])


class OutcomeTests(unittest.TestCase):
    def test_status_codes_separate_from_model_quality(self):
        cases = {
            0: "timeout", 401: "credential", 403: "credential", 402: "entitlement", 404: "unavailable",
            410: "unavailable", 429: "capacity", 503: "capacity", 529: "capacity", 400: "incompatible_request",
            422: "incompatible_request",
        }
        for http, expected in cases.items():
            with self.subTest(http=http):
                r = row(verify([sample("beta_forge/glorp-3", http=http)]), "beta_forge/glorp-3")
                self.assertEqual(r["result"], expected)
                self.assertIsNone(r["verified_served"])
        self.assertEqual(probe.status_result({"http": 403, "error_class": "entitlement"}), "entitlement")

    def test_http_200_needs_explicit_empty_false_and_no_error(self):
        binding = "beta_forge/glorp-3"
        cases = [
            served(binding, empty=True),
            {k: v for k, v in served(binding).items() if k != "empty"},
            served(binding, empty=None),
            served(binding, error="upstream said no"),
        ]
        for record in cases:
            with self.subTest(record=record):
                r = row(verify([record]), binding)
                self.assertEqual(r["result"], "empty_answer")
                self.assertIsNone(r["verified_served"])
        self.assertEqual(row(verify([served(binding)]), binding)["result"], "served")

    def test_no_samples_is_no_sample_even_when_the_listing_says_unavailable(self):
        report = verify([])
        sunder = row(report, "delta_relay/sunder-1")
        self.assertEqual((sunder["result"], sunder["reason"], sunder["listing"]), ("no_sample", probe.REASONS["no_sample"], ["unknown_listing"]))
        self.assertTrue(all(r["result"] == "no_sample" for r in report["bindings"]))
        self.assertFalse(report["complete"])
        self.assertEqual(report["counts"]["no_sample"], 9)
        unplanned = {e["upstream_id"] for e in report["not_planned"]}
        self.assertIn("sunder-1", unplanned)  # beta_forge's confirmed drop has no binding to probe

    def test_unavailable_rows_never_pass(self):
        binding = "beta_forge/glorp-3"
        all_down = verify([sample(b, http=404) for b in planned_bindings()])
        self.assertFalse(all_down["complete"])
        self.assertEqual(all_down["counts"]["unavailable"], 9)
        one_down = verify([served(b) if b != binding else sample(b, http=404) for b in planned_bindings()])
        self.assertFalse(one_down["complete"])
        self.assertEqual(one_down["counts"]["served"], 8)


class HistoryTests(unittest.TestCase):
    def test_stale_and_future_records(self):
        for stamp in (OLD, "", "not-a-time", "2027-01-01T00:00:00Z"):
            with self.subTest(stamp=stamp):
                r = row(verify([served("beta_forge/glorp-3", generated_at=stamp)]), "beta_forge/glorp-3")
                self.assertEqual(r["result"], "stale")
                self.assertIsNone(r["verified_served"])

    def test_partial_outage_reports_each_binding_independently(self):
        report = verify([served("alpha_gateway/zz-orp-1"), sample("alpha_gateway/zz-orp-2", http=503)])
        self.assertEqual(row(report, "alpha_gateway/zz-orp-1")["result"], "served")
        self.assertEqual(row(report, "alpha_gateway/zz-orp-2")["result"], "capacity")
        self.assertEqual(row(report, "beta_forge/glorp-3")["result"], "no_sample")

    def test_contradictory_records_at_the_same_time(self):
        records = [served("beta_forge/glorp-3"), sample("beta_forge/glorp-3", http=404)]
        r = row(verify(records), "beta_forge/glorp-3")
        self.assertEqual(r["result"], "conflicting")
        self.assertIsNone(r["verified_served"])

    def test_latest_record_decides_and_keeps_history(self):
        down = sample("beta_forge/glorp-3", http=404, generated_at="2026-06-02T10:00:00Z")
        up = served("beta_forge/glorp-3", generated_at=FRESH)
        r = row(verify([up, down]), "beta_forge/glorp-3")  # input order must not matter
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["samples"]["total"], 2)
        self.assertEqual(r["samples"]["history"], [{"generated_at": "2026-06-02T10:00:00Z", "result": "unavailable"}])
        r2 = row(verify([served("beta_forge/glorp-3", generated_at="2026-06-02T10:00:00Z"), sample("beta_forge/glorp-3", http=404)]),
                 "beta_forge/glorp-3")
        self.assertEqual(r2["result"], "unavailable")

    def test_wrong_snapshot_then_recovery_on_the_current_snapshot(self):
        wrong = served("beta_forge/glorp-3", snapshot_sha256="0" * 64, generated_at="2026-06-02T10:00:00Z")
        self.assertEqual(row(verify([wrong]), "beta_forge/glorp-3")["result"], "wrong_snapshot")
        current = served("beta_forge/glorp-3", snapshot_sha256=SNAPSHOT)
        r = row(verify([wrong, current]), "beta_forge/glorp-3")
        self.assertEqual((r["result"], r["verified_served"]), ("served", "beta_forge/glorp-3"))
        self.assertEqual(r["samples"]["history"][0]["result"], "wrong_snapshot")

    def test_record_without_http_status_is_invalid_not_evidence(self):
        report = verify([{"binding": "beta_forge/glorp-3", "generated_at": FRESH}])
        self.assertEqual(report["problems"], [])
        r = row(report, "beta_forge/glorp-3")
        self.assertEqual((r["result"], r["verified_served"]), ("invalid_record", None))
        self.assertFalse(report["complete"])

    def test_unplanned_record_is_a_problem_not_evidence(self):
        report = verify([served("beta_forge/unknown-9")])
        self.assertEqual(report["problems"], [{"kind": "unplanned_sample", "binding": "beta_forge/unknown-9",
                                              "reason": "record names a binding the coverage report does not plan"}])
        self.assertFalse(report["complete"])


class SafetyTests(unittest.TestCase):
    def test_only_a_fully_verified_report_is_complete(self):
        report = verify([served(b) for b in planned_bindings()])
        self.assertTrue(report["complete"])
        self.assertEqual(report["problems"], [])
        for r in report["bindings"]:
            self.assertEqual(r["verified_served"], r["binding"])
            for key in ("binding", "generated_at", "result", "verified_served", "requested", "observed", "reason"):
                self.assertIn(key, r)
        self.assertIn("PASS", probe.render_markdown(report))
        report = verify([served(b) for b in planned_bindings() if b != "delta_relay/sunder-1"])
        self.assertFalse(report["complete"])
        self.assertNotIn("PASS", probe.render_markdown(report))

    def test_coverage_problems_block_direct_verification(self):
        inventory = probe.load_coverage(FIXTURE)
        inventory["problems"] = [{"kind": "missing_endpoint"}]
        report = probe.verify(inventory, [served(b) for b in planned_bindings()], probe.parse_time(AS_OF), 24, AS_OF)
        self.assertFalse(report["complete"])
        self.assertNotIn("PASS", probe.render_markdown(report))

    def test_malformed_measurements_never_verify(self):
        binding = "beta_forge/glorp-3"
        for fields in ({"latency_ms": -1}, {"latency_ms": True}, {"latency_ms": float("nan")},
                       {"latency_ms": float("inf")}, {"error_class": {}}):
            with self.subTest(fields=fields):
                report = verify([served(binding, **fields)])
                self.assertEqual(row(report, binding)["result"], "invalid_record")
                json.dumps(report, allow_nan=False)

    def test_flagged_or_unknown_records_never_verify(self):
        binding = "beta_forge/glorp-3"
        for record in (served(binding, dry_run=True), served(binding, skipped=True), served(binding, skipped=False, dry_run=1),
                       served(binding, error_class="mystery"), served(binding, http="200"), {**served(binding), "binding": ""}, "garbage"):
            with self.subTest(record=record):
                report = verify([record])
                r = row(report, binding)
                self.assertNotEqual(r["result"], "served")
                self.assertIsNone(r["verified_served"])
                self.assertFalse(report["complete"])
        self.assertEqual(row(verify([served(binding, skipped=False)]), binding)["result"], "served")
        self.assertEqual(row(verify([served(binding, error_class=None)]), binding)["result"], "served")
        self.assertEqual(row(verify([served(binding, error_class="")]), binding)["result"], "served")

    def test_flagged_sample_envelope_never_verifies(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            for envelope in ({"dry_run": True, "samples": []}, {"skipped": True, "samples": []},
                             {"samples": {"binding": "beta_forge/glorp-3"}}, ["not", "an", "envelope"]):
                with self.subTest(envelope=envelope):
                    (tmp / "s.json").write_text(json.dumps(envelope))
                    code = probe.main(["--coverage", str(FIXTURE), "--samples", str(tmp / "s.json"), "--as-of", AS_OF,
                                       "--json-out", str(tmp / "e.json"), "--markdown-out", str(tmp / "e.md")])
                    self.assertEqual(code, 1)
                    self.assertFalse((tmp / "e.json").exists())

    def test_invalid_max_age_is_a_usage_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "s.json").write_text(json.dumps({"samples": [served(b) for b in planned_bindings()]}))
            for value in ("0", "-1", "nan", "inf", "-inf"):
                with self.subTest(value=value):
                    code = probe.main(["--coverage", str(FIXTURE), "--samples", str(tmp / "s.json"), "--as-of", AS_OF,
                                       "--max-age-hours=%s" % value, "--json-out", str(tmp / "e.json")])
                    self.assertEqual(code, 1)
                    self.assertFalse((tmp / "e.json").exists())

    def test_sample_free_text_never_reaches_the_report(self):
        records = [sample("beta_forge/glorp-3", http=401, error="Authorization: Bearer sk-synthetic-secret",
                          served={"provider": "beta_forge", "model": "glorp-3", "note": "private"}, prompt="hi")]
        report = verify(records)
        text = json.dumps(report)
        self.assertNotIn("sk-synthetic-secret", text)
        self.assertNotIn("Bearer", text)
        self.assertNotIn("private", text)
        self.assertNotIn('"prompt"', text)
        self.assertEqual(row(report, "beta_forge/glorp-3")["reason"], probe.REASONS["credential"])

    def test_verify_cli_exit_codes(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / "s.json").write_text(json.dumps({"samples": [served(b) for b in planned_bindings()]}))
            args = ["--coverage", str(FIXTURE), "--samples", str(tmp / "s.json"), "--as-of", AS_OF,
                    "--json-out", str(tmp / "e.json"), "--markdown-out", str(tmp / "e.md")]
            self.assertEqual(probe.main(args), 0)
            report = json.loads((tmp / "e.json").read_text())
            self.assertFalse(report["dry_run"])
            self.assertTrue(report["complete"])
            self.assertEqual(report["inputs"]["coverage_sha256"], probe.sha256(FIXTURE))
            (tmp / "s.json").write_text(json.dumps({"samples": [served("beta_forge/glorp-3")]}))
            self.assertEqual(probe.main(args), 2)  # other bindings have no sample
            self.assertEqual(probe.main(args[:-4] + ["--json-out", str(FIXTURE)]), 1)  # output over an input


class ReviewFindingTests(unittest.TestCase):
    """Regressions for the seven review findings on #415."""

    def run_cli(self, *extra):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            return probe.main(["--coverage", str(FIXTURE), "--json-out", str(tmp / "o.json"), *extra]), tmp

    # 1. usage errors are input errors, not argparse exit 2
    def test_usage_errors_exit_1_and_help_exits_0(self):
        self.assertEqual(probe.main(["--coverage", str(FIXTURE)]), 1)  # missing --json-out
        self.assertEqual(probe.main(["--coverage", str(FIXTURE), "--json-out", "/dev/null", "--no-such-flag"]), 1)
        self.assertEqual(probe.main(["--coverage", str(FIXTURE), "--json-out", "/dev/null", "--max-age-hours=abc"]), 1)
        out = io.StringIO()
        with contextlib.redirect_stdout(out), self.assertRaises(SystemExit) as stopped:
            probe.main(["--help"])
        self.assertEqual(stopped.exception.code, 0)
        self.assertIn("--samples", out.getvalue())

    # 2. nested or malformed sample metadata never reaches a report
    def test_nested_and_malformed_metadata_is_dropped(self):
        binding = "beta_forge/glorp-3"
        nested = {"provider": {"token": "sk-synthetic-secret"}, "model": [{"id": "glorp-3"}]}
        for stamp in ({"ts": "2026-06-02T11:00:00Z"}, ["2026-06-02T11:00:00Z"], "not-a-time", "", 1751358000):
            with self.subTest(stamp=stamp):
                # a malformed timestamp is judged stale before any status is read
                for fields, expected in (({"served": nested, "generated_at": stamp, "http": 404}, "stale"),
                                         ({"served": nested, "generated_at": stamp, "http": "200"}, "invalid_record"),
                                         ({"served": nested, "generated_at": stamp, "latency_ms": -1}, "invalid_record")):
                    report = verify([sample(binding, **fields)])
                    r = row(report, binding)
                    self.assertEqual(r["result"], expected)
                    self.assertIsNone(r["generated_at"])
                    self.assertEqual(r["observed"], {"provider": None, "model": None})
                    self.assertEqual(r["samples"]["history"], [])
                    text = json.dumps(report, allow_nan=False)
                    for leak in ("sk-synthetic-secret", "token", '"ts"', "not-a-time"):
                        self.assertNotIn(leak, text)
        # malformed history timestamps are dropped too
        report = verify([served(binding, generated_at="garbage"), sample(binding, generated_at="2026-06-02T10:00:00Z", http=404),
                         served(binding)])
        self.assertEqual(row(report, binding)["samples"]["history"],
                         [{"generated_at": None, "result": "stale"}, {"generated_at": "2026-06-02T10:00:00Z", "result": "unavailable"}])

    def test_served_identity_must_be_nonempty_strings(self):
        for served_id in ({"provider": "", "model": "glorp-3"}, {"provider": "beta_forge", "model": "  "},
                          {"provider": 7, "model": "glorp-3"}, {"provider": "beta_forge", "model": None},
                          {"provider": ["beta_forge"], "model": ("glorp-3",)}, "beta_forge/glorp-3"):
            with self.subTest(served_id=served_id):
                r = row(verify([sample("beta_forge/glorp-3", served=served_id)]), "beta_forge/glorp-3")
                self.assertEqual(r["result"], "missing_attribution")
                self.assertIsNone(r["verified_served"])
                self.assertTrue(all(v is None or (isinstance(v, str) and v.strip()) for v in r["observed"].values()))
                self.assertTrue(all(isinstance(v, str) and v.strip() for v in r["observed"].values() if v is not None))

    def test_unparseable_generated_at_flag_is_rejected(self):
        for value in ("not-a-time", "", "2026-13-45T99:00:00Z"):
            with self.subTest(value=value):
                code, tmp = self.run_cli("--generated-at", value)
                self.assertEqual(code, 1)
                self.assertFalse((tmp / "o.json").exists())

    # 3. records without a usable binding string are a problem, never echoed
    def test_unusable_binding_is_a_problem_with_null_binding(self):
        for record in ({"binding": "  ", "http": 200}, {"binding": 123, "http": 200}, {"http": 200}, {"binding": None},
                       {"binding": {"provider": "x"}}, {"binding": ["beta_forge/glorp-3"]}, "garbage", None):
            with self.subTest(record=record):
                report = verify([record, served("beta_forge/glorp-3")])
                self.assertEqual(report["problems"], [{"kind": "unusable_record", "binding": None, "reason": "record names no usable binding"}])
                self.assertEqual(row(report, "beta_forge/glorp-3")["result"], "served")
                self.assertFalse(report["complete"])

    # 4. same-time records with different observed identities conflict
    def test_same_time_records_with_different_identities_conflict(self):
        binding = "beta_forge/glorp-3"
        a = sample(binding, served={"provider": "alpha_gateway", "model": "glorp-3"})
        b = sample(binding, served={"provider": "delta_relay", "model": "glorp-3"})
        c = sample(binding, served={"provider": "beta_forge", "model": "beta-talios-2"})  # identity_mismatch
        for records in ([a, b], [b, a], [a, b, c], [c, b, a], [a, c]):
            with self.subTest(records=records):
                r = row(verify(records), binding)
                self.assertEqual((r["result"], r["verified_served"], r["observed"]), ("conflicting", None, None))
                self.assertEqual(r["reason"], probe.REASONS["conflicting"])
        # duplicates and reversed order are deterministic
        for records in ([a, dict(a)], [dict(a), a], [a, dict(a), a]):
            r = row(verify(records), binding)
            self.assertEqual((r["result"], r["observed"]), ("fallback", {"provider": "alpha_gateway", "model": "glorp-3"}))
        self.assertEqual(row(verify([a, a]), binding), row(verify([dict(a), a]), binding))
        up = served(binding)
        for records in ([up, b], [b, up]):
            r = row(verify(records), binding)
            self.assertEqual((r["result"], r["verified_served"]), ("conflicting", None))

    # 5. as_of keeps fractional seconds and is UTC
    def test_as_of_is_utc_with_fractional_seconds(self):
        report = verify([], as_of=probe.parse_time("2026-06-02T14:00:00.123456+02:00"))
        self.assertEqual(report["as_of"], "2026-06-02T12:00:00.123456Z")
        self.assertEqual(verify([], as_of=probe.parse_time("2026-06-02T12:00:00Z"))["as_of"], "2026-06-02T12:00:00Z")

    # 6. markdown escapes dynamic values
    def test_markdown_escapes_every_dynamic_value(self):
        binding = "beta_forge/glorp-3"
        hostile = "a|b\\\\|c\nd\r\ne"  # two backslashes before a pipe, LF, CRLF, LF
        report = verify([sample(binding, served={"provider": hostile, "model": hostile}),
                         {"binding": hostile + "|x", "http": 200},
                         {**sample(binding), "binding": "  ", "note": "sk-synthetic-secret"}])
        report["not_planned"] = [{"endpoint": hostile + "|e", "upstream_id": hostile, "outcome": hostile, "reason": hostile}]
        md = probe.render_markdown(report)
        lines = md.splitlines()
        table = [line for line in lines if line.startswith("|")]
        self.assertEqual(len(table), 2 + len(report["bindings"]))
        for line in table:
            self.assertEqual(unescaped_pipes(line), 7, line)  # six cells per row
        bullets = [line for line in lines if line.startswith("- ")]
        self.assertEqual(len(bullets), 1 + len(report["problems"]))  # no injected list items
        self.assertEqual(bullets[0], "- %s `%s`: %s — %s" % tuple(
            md_escape(hostile + suffix) for suffix in ("|e", "", "", "")))
        self.assertIn("| `beta_forge/glorp-3` | fallback | null | %s/%s | 321 |" % ((md_escape(hostile),) * 2), md)
        self.assertIn("- unplanned_sample on %s: " % md_escape(hostile + "|x"), md)
        # first pipe bare (1 backslash), second preceded by two literal ones (5 backslashes)
        self.assertIn("a" + chr(92) + "|b" + chr(92) * 5 + "|c d e", md)
        for value in re.findall(r"\\\\+\|", md):
            self.assertIn(len(value) - 1, (1, 5))
        self.assertNotIn("sk-synthetic-secret", md)
        self.assertNotIn("\r", md)
        self.assertEqual(row(report, binding)["observed"]["provider"], hostile)  # JSON keeps the valid raw strings
        self.assertEqual(report["not_planned"][0]["reason"], hostile)


    # 7. hardlinked outputs are refused before any write
    # 7. --attestations is a separate trusted input, fail closed
    def test_attestations_cli_shapes_and_output_protection(self):
        binding = "beta_forge/glorp-3"
        record = sample(binding, served={"provider": "beta_forge", "model": "glorp-3-0614"},
                        attestation={"verified": True, "provider": "beta_forge", "requested_model": "glorp-3",
                                    "observed_model": "glorp-3-0614", "build_id": "glorp-3-0614",
                                    "settings_sha256": "a" * 64})

        def run(proof_doc):
            with tempfile.TemporaryDirectory() as tmp:
                tmp = Path(tmp)
                samples = tmp / "s.json"
                samples.write_text(json.dumps({"samples": [record]}), encoding="utf-8")
                out = tmp / "o.json"
                args = ["--coverage", str(FIXTURE), "--json-out", str(out), "--samples", str(samples),
                        "--as-of", AS_OF]
                if proof_doc is not None:
                    (tmp / "att.json").write_text(json.dumps(proof_doc), encoding="utf-8")
                    args += ["--attestations", str(tmp / "att.json")]
                code = probe.main(args)
                if not out.exists():
                    return code, None
                return code, json.loads(out.read_text(encoding="utf-8"))

        code, report = run(None)  # no trusted proof: mismatch, exit 2
        self.assertEqual((code, row(report, binding)["result"]), (2, "identity_mismatch"))
        code, report = run({"attestations": [attestation()]})
        self.assertEqual((code, row(report, binding)["result"]), (2, "served"))  # other bindings have no record
        self.assertRegex(report["inputs"]["attestations_sha256"], r"^[0-9a-f]{64}$")
        for doc, want in (({"attestations": [attestation(build_id="other")]}, 2),
                          ({"attestations": [attestation(), attestation(build_id="x")]}, 2)):
            with self.subTest(doc=doc):
                code, report = run(doc)
                self.assertEqual(code, want)
        for doc in ({"attestations": "private"}, {"attestations": ["private"]}, [], {}):
            with self.subTest(doc=doc):
                code, report = run(doc)
                self.assertEqual((code, report), (1, None))  # a usage error writes no report

        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            samples = tmp / "s.json"
            samples.write_text(json.dumps({"samples": [record]}), encoding="utf-8")
            att = tmp / "att.json"
            original = json.dumps({"attestations": [attestation()]})
            att.write_text(original)
            # an output path may not be the attestation input; nothing changes
            self.assertEqual(probe.main(["--coverage", str(FIXTURE), "--json-out", str(att), "--samples", str(samples),
                                         "--as-of", AS_OF, "--attestations", str(att)]), 1)
            self.assertEqual(att.read_text(encoding="utf-8"), original)
            # a hard link to the attestation input is refused too
            link = tmp / "link.json"
            os.link(att, link)
            out = tmp / "o.json"
            os.link(att, out)
            self.assertEqual(probe.main(["--coverage", str(FIXTURE), "--json-out", str(out), "--samples", str(samples),
                                         "--as-of", AS_OF, "--attestations", str(link)]), 1)
            self.assertEqual(att.read_text(encoding="utf-8"), original)

    def test_hardlinked_outputs_are_refused_and_nothing_changes(self):
        binding = "beta_forge/glorp-3"
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            cov = tmp / "cov.json"
            cov.write_bytes(FIXTURE.read_bytes())
            samples = tmp / "s.json"
            samples.write_text(json.dumps({"samples": [served(binding)]}))
            existing = tmp / "existing.md"
            existing.write_text("keep me")
            cases = [("cov-link", lambda out: os.link(cov, out)), ("sample-link", lambda out: os.link(samples, out)),
                     ("pair-link", lambda out: os.link(existing, out))]
            for name, link in cases:
                with self.subTest(name=name):
                    out = tmp / (name + ".json")
                    link(out)
                    md = out if name == "pair-link" else tmp / (name + ".md")
                    before = (cov.read_bytes(), samples.read_bytes(), existing.read_bytes())
                    code = probe.main(["--coverage", str(cov), "--samples", str(samples), "--as-of", AS_OF,
                                       "--json-out", str(out), "--markdown-out", str(md)])
                    self.assertEqual(code, 1)
                    self.assertEqual(before, (cov.read_bytes(), samples.read_bytes(), existing.read_bytes()))
                    self.assertEqual(out.read_bytes(), before[0] if name == "cov-link" else before[1] if name == "sample-link" else before[2])
                    os.unlink(out)


if __name__ == "__main__":
    unittest.main()
