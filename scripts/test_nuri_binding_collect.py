#!/usr/bin/env python3
"""Offline tests for the opt-in binding collector: no test reaches a network."""

from __future__ import annotations

import datetime
import io
import json
import os
import socket
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_binding_collect as bc  # noqa: E402

FIXTURE = Path(__file__).resolve().parent / "fixtures/nuri_binding_collect/plan.json"
TOKEN = "rk_synthetic_operator_token"
BODY = b'{"choices":[{"message":{"content":"OK"}}],"model":"talios-2"}'


def response(status=200, body=BODY, provider="alpha_gateway", model="talios-2", cost="0.0012", extra=None):
    headers = {"Content-Type": "application/json"}
    if provider is not None:
        headers["x-router-provider"] = provider
    if model is not None:
        headers["x-router-model"] = model
    if cost is not None:
        headers["x-router-cost-usd"] = cost
    headers.update(extra or {})
    return status, headers, body


class FakeTransport:
    """Stands in for the urllib opener: records requests, advances a fake clock."""

    def __init__(self, outcomes, clock):
        self.outcomes = list(outcomes)
        self.clock = clock
        self.requests = []

    def __call__(self, request, timeout):
        self.requests.append({"url": request.full_url, "headers": {k.lower(): v for k, v in request.headers.items()}, "body": request.data,
                              "timeout": timeout})
        self.clock[0] += 0.4
        outcome = self.outcomes.pop(0)
        if isinstance(outcome, BaseException):
            raise outcome
        return outcome


def opts(**overrides):
    """The opt-in arguments a preview of this fixture confirms."""
    args = {"--allow-binding": ["alpha_gateway/talios-2"], "--max-calls": "1", "--deadline-seconds": "60",
            "--max-cost-usd": "0.01"}
    for key, value in overrides.items():
        args["--" + key.replace("_", "-")] = value
    return [f"{k}={v}" for k, v in args.items() for v in (v if isinstance(v, list) else [v])]


THREE = ("alpha_gateway/talios-2", "alpha_gateway/zorblatt-9", "beta_forge/quasar-1")
ALL = THREE + ("gamma_curated/delta-2",)


def verifier_present():
    try:
        load_verifier()
    except unittest.SkipTest:
        return False
    return True


def load_verifier():
    """The #382 verifier and its coverage fixture, or skip when that branch is not merged."""
    try:
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        import nuri_binding_probe as verifier
    except ImportError:
        raise unittest.SkipTest("scripts/nuri_binding_probe.py (#382) is not on this branch")
    coverage = Path(__file__).resolve().parent / "fixtures/nuri_binding_probe/coverage.json"
    if not coverage.exists():
        raise unittest.SkipTest("the #382 coverage fixture is not on this branch")
    return verifier, verifier.load_coverage(coverage)


def verifier_results(samples):
    verifier, coverage = load_verifier()
    as_of = max(datetime.datetime.fromisoformat(s["generated_at"].replace("Z", "+00:00")) for s in samples["samples"])
    report = verifier.verify(coverage, samples["samples"], as_of, 24.0, "now")
    return {r["binding"]: r["result"] for r in report["bindings"]}


class NoNetwork(unittest.TestCase):
    def setUp(self):
        super().setUp()
        for name in ("getaddrinfo", "create_connection"):
            patcher = mock.patch("socket." + name, side_effect=AssertionError("network access in test"))
            patcher.start()
            self.addCleanup(patcher.stop)
        self.clock = [1_800_000_000.0]
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.out = Path(self.tmp.name) / "samples.json"

    def run_tool(self, *extra, transport, env):
        argv = ["--plan", str(FIXTURE), "--generated-at", "2026-06-02T11:00:00Z", "--json-out", str(self.out), *extra]
        code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env=env)
        return code, json.loads(self.out.read_text()) if self.out.exists() else None

    def preview(self, *extra):
        transport = FakeTransport([], self.clock)
        code, report = self.run_tool(*extra, transport=transport, env={})
        self.assertEqual((code, transport.requests), (0, []), "preview must not call the router")
        return report

    def live(self, *extra, outcomes=(), env=None, url="http://127.0.0.1:8080", generated_at="2026-06-02T11:00:00Z"):
        transport = FakeTransport(outcomes, self.clock)
        env = {"ROUTER_BASE_URL": url, "ROUTER_TOKEN": TOKEN, **(env or {})}
        if self.out.exists():
            self.out.unlink()
        code, report = self.run_tool("--live", "--generated-at=" + generated_at, *extra, transport=transport, env=env)
        return code, transport, report

    def confirmed(self, *extra, outcomes=(), **run):
        digest = self.preview(*extra)["preview_sha256"]
        return self.live(*extra, "--preview-sha256=" + digest, outcomes=outcomes, **run)


class PreviewTests(NoNetwork):
    def test_preview_is_default_offline_and_deterministic(self):
        first = self.preview()
        text = self.out.read_text()
        second = self.preview()
        self.assertEqual(first, second)
        self.assertEqual(text, self.out.read_text())
        self.assertEqual(first["dry_run"], True)
        self.assertEqual(first["projected_calls"], 3)
        self.assertEqual([r["binding"] for r in first["bindings"]], list(ALL))
        self.assertEqual(first["bindings"][0]["request_model"], "talios-2")
        self.assertIsNone(first["cost_bound_usd"])
        self.assertIn("cannot pin", first["funding"])

    def test_preview_projects_authorized_calls_and_cost_bound(self):
        report = self.preview(*opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2"))
        self.assertEqual(report["projected_calls"], 2)
        self.assertEqual([r["binding"] for r in report["bindings"] if r["authorized"]],
                         ["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"])
        self.assertEqual(report["cost_bound_usd"], 0.01)
        self.assertEqual(len(report["preview_sha256"]), 64)

    def test_preview_flags_bindings_the_router_cannot_attribute(self):
        rows = {r["binding"]: r for r in self.preview()["bindings"]}
        self.assertEqual(rows["alpha_gateway/talios-2"]["attribution"], "exact")
        self.assertEqual(rows["alpha_gateway/zorblatt-9"]["attribution"], "catalog_id_differs")
        self.assertEqual(rows["beta_forge/quasar-1"]["requestable"], True)
        self.assertEqual(rows["gamma_curated/delta-2"]["requestable"], False)
        self.assertIn("no catalog id", rows["gamma_curated/delta-2"]["note"])


class OptInTests(NoNetwork):

    def test_live_refuses_without_every_limit_and_calls_nothing(self):
        full = opts()
        for drop in full:
            with self.subTest(drop=drop):
                self.out.unlink(missing_ok=True)
                code, transport, report = self.live(*[a for a in full if a != drop], outcomes=[response()])
                self.assertEqual((code, transport.requests, report), (1, [], None))

    def test_live_refuses_unconfirmed_preview(self):
        code, transport, _ = self.live(*opts(), "--preview-sha256=" + "0" * 64, outcomes=[response()])
        self.assertEqual((code, transport.requests), (1, []))

    def test_live_refuses_binding_outside_the_plan_or_not_requestable(self):
        for binding in ("gamma_curated/other-1", "gamma_curated/delta-2"):
            with self.subTest(binding=binding):
                code, transport, _ = self.live(*opts(allow_binding=[binding]), outcomes=[response()])
                self.assertEqual((code, transport.requests), (1, []))

    def test_live_refuses_non_loopback_plain_http_and_missing_token(self):
        code, transport, _ = self.live(*opts(), outcomes=[response()], url="http://router.example")
        self.assertEqual((code, transport.requests), (1, []))
        code, transport, _ = self.live(*opts(), outcomes=[response()], env={"ROUTER_TOKEN": ""})
        self.assertEqual((code, transport.requests), (1, []))

    def test_confirmed_preview_runs_only_authorized_bindings(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[response(), response(model="zorblatt-9")])
        self.assertEqual(code, 0)
        self.assertEqual([r["url"] for r in transport.requests], ["http://127.0.0.1:8080/v1/chat/completions"] * 2)
        self.assertEqual([s["binding"] for s in report["samples"]], ["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"])
        self.assertEqual(json.loads(transport.requests[1]["body"])["model"], "alpha_gateway/zorblatt-9")
        self.assertEqual(report["collection"]["stopped_because"], "completed")
        self.assertAlmostEqual(report["collection"]["cost_usd"], 0.0024)


class RecordTests(NoNetwork):
    def sample(self, outcome):
        code, transport, report = self.confirmed(*opts(), outcomes=[outcome])
        self.assertEqual(code, 0)
        return report["samples"][0], transport.requests[0]

    def test_exact_service_records_served_identity_from_headers_only(self):
        sample, request = self.sample(response())
        self.assertEqual(sample["served"], {"provider": "alpha_gateway", "model": "talios-2"})
        self.assertEqual(sample["snapshot_sha256"], "203bd80f1ad86a9f77ca729137fa87c35d2a2375306db44bcb513f0e7a4f91aa")
        self.assertEqual((sample["http"], sample["empty"], sample["error_class"]), (200, False, None))
        self.assertEqual(sample["generated_at"], "2026-06-02T11:00:00Z")
        self.assertEqual(request["headers"]["x-weave-allowed-models"], "talios-2")
        self.assertEqual(request["headers"]["authorization"], "Bearer " + TOKEN)
        self.assertEqual(json.loads(request["body"])["max_tokens"], 16)
        self.assertNotIn(TOKEN, self.out.read_text())

    def test_rescued_request_is_recorded_as_the_route_that_answered(self):
        sample, _ = self.sample(response(provider="openrouter", extra={"x-router-fallback-from": "alpha_gateway"}))
        self.assertEqual(sample["served"], {"provider": "openrouter", "model": "talios-2"})
        sample, _ = self.sample(response(model="talios-2-large"))
        self.assertEqual(sample["served"]["model"], "talios-2-large")

    def test_missing_attribution_stays_unknown(self):
        self.assertIsNone(self.sample(response(provider=None, model=None))[0]["served"])
        self.assertIsNone(self.sample(response(extra={"x-router-provider": ""}))[0]["served"])

    def test_empty_answer_and_partial_outage_are_recorded_without_stopping(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[response(body=b'{"choices":[{"message":{"content":"  "}}]}'), response(status=503, body=b"busy", cost=None)])
        self.assertEqual(code, 0)
        self.assertEqual([(s["http"], s["empty"]) for s in report["samples"]], [(200, True), (503, None)])
        self.assertEqual(len(transport.requests), 2)
        self.assertNotIn("busy", self.out.read_text())

    def test_quota_exhaustion_is_recorded_and_payment_required_stops_the_run(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[response(status=429, body=b"slow down", cost=None), response()])
        self.assertEqual((code, report["samples"][0]["http"]), (0, 429))
        code, transport, report = self.confirmed(*two, outcomes=[response(status=402, body=b"pay", cost=None)])
        self.assertEqual((code, len(transport.requests)), (0, 1))
        self.assertEqual(report["collection"]["stopped_because"], "payment_required")
        self.assertEqual([s["binding"] for s in report["samples"]], ["alpha_gateway/talios-2"])

    def test_transport_failure_is_http_zero_with_a_bounded_class(self):
        sample, _ = self.sample(socket.timeout("timed out"))
        self.assertEqual((sample["http"], sample["error_class"]), (0, "timeout"))
        sample, _ = self.sample(OSError("connection refused: " + TOKEN))
        self.assertEqual((sample["http"], sample["error_class"]), (0, None))
        self.assertNotIn(TOKEN, self.out.read_text())

    def test_later_recovery_is_a_second_record_not_an_overwrite(self):
        first = self.confirmed(*opts(), outcomes=[response(status=503, body=b"down", cost=None)])[2]
        self.clock[0] += 60
        second = self.confirmed(*opts(), outcomes=[response()], generated_at="2026-06-02T11:02:00Z")[2]
        self.assertGreater(second["samples"][0]["generated_at"], first["samples"][0]["generated_at"])
        merged = {"samples": first["samples"] + second["samples"]}
        self.assertEqual([s["http"] for s in merged["samples"]], [503, 200])
        if verifier_present():
            self.assertEqual(verifier_results(merged)["alpha_gateway/talios-2"], "served")


class LimitTests(NoNetwork):
    def collect(self, outcomes, **limits):
        merged = {"max_calls": "3", "max_cost_usd": "1", "deadline_seconds": "60"}
        merged.update(limits)
        return self.confirmed(*opts(allow_binding=list(THREE), **merged), outcomes=outcomes)

    def test_call_cap_stops_before_an_extra_call(self):
        code, transport, report = self.collect([response()] * 3, max_calls="2")
        self.assertEqual((code, len(transport.requests), report["collection"]["stopped_because"]), (0, 2, "max_calls"))

    def test_deadline_cancels_the_remaining_bindings(self):
        code, transport, report = self.collect([response()] * 3, deadline_seconds="0.5")
        self.assertEqual((len(transport.requests), report["collection"]["stopped_because"]), (2, "deadline"))
        self.assertLess(transport.requests[1]["timeout"], 0.5)

    def test_spend_cap_stops_and_unknown_spend_fails_safe(self):
        code, transport, report = self.collect([response(cost="0.007"), response(cost="0.007"), response()], max_cost_usd="0.01")
        self.assertEqual((len(transport.requests), report["collection"]["stopped_because"]), (2, "max_cost"))
        code, transport, report = self.collect([response(cost=None)], max_calls="2")
        self.assertEqual((len(transport.requests), report["collection"]["stopped_because"]), (1, "spend_unknown"))

    def test_refuses_redirects(self):
        self.assertIsNone(bc.NoRedirect().redirect_request(None, None, 302, "Found", {}, "http://127.0.0.1:8080/elsewhere"))


class OutputAliasTests(NoNetwork):
    """--json-out must never alias the plan file, even through a hard link."""

    def plan_copy(self, name):
        path = Path(self.tmp.name) / name
        path.write_bytes(FIXTURE.read_bytes())
        return path

    def preview_of(self, plan, *extra, capture=None):
        transport = FakeTransport([], self.clock)
        out = Path(self.tmp.name) / ("preview-" + plan.name)
        argv = ["--plan", str(plan), "--json-out", str(out), "--generated-at", "2026-06-02T11:00:00Z", *extra]
        if capture is None:
            code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        else:
            with redirect_stderr(capture):
                code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        self.assertEqual(code, 0)
        return json.loads(out.read_text())

    def test_hardlink_output_alias_is_refused_in_live_mode_and_the_plan_stays_intact(self):
        plan = self.plan_copy("plan.json")
        before = plan.read_bytes()
        digest = self.preview_of(plan, *opts())["preview_sha256"]
        alias = Path(self.tmp.name) / "samples.json"
        os.link(plan, alias)
        transport = FakeTransport([response()], self.clock)
        env = {"ROUTER_BASE_URL": "http://127.0.0.1:8080", "ROUTER_TOKEN": TOKEN}
        argv = ["--plan", str(plan), "--json-out", str(alias), "--live",
                "--generated-at", "2026-06-02T11:00:00Z", "--preview-sha256", digest, *opts()]
        code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env=env)
        self.assertEqual((code, transport.requests), (1, []), "a hard-linked output must be refused before any call")
        self.assertEqual(plan.read_bytes(), before, "the plan must survive a refused hard-linked output")

    def test_hardlink_output_alias_is_refused_in_preview_mode_too(self):
        plan = self.plan_copy("plan.json")
        before = plan.read_bytes()
        alias = Path(self.tmp.name) / "preview.json"
        os.link(plan, alias)
        transport = FakeTransport([], self.clock)
        argv = ["--plan", str(plan), "--json-out", str(alias), "--generated-at", "2026-06-02T11:00:00Z"]
        code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        self.assertEqual((code, transport.requests), (1, []))
        self.assertEqual(plan.read_bytes(), before, "a preview must not overwrite its plan through a hard link")

    def test_plain_distinct_output_still_works(self):
        plan = self.plan_copy("plan.json")
        before = plan.read_bytes()
        report = self.preview_of(plan, *opts())
        self.assertEqual(report["projected_calls"], 1)
        self.assertEqual(plan.read_bytes(), before)


class MalformedBodyTests(NoNetwork):
    """A malformed 200 body is recorded as empty, never aborts or drops records."""

    def test_malformed_choices_shapes_are_answered_false(self):
        bodies = [b'{"choices":{"a":1}}', b'{"choices":5}', b'{"choices":[5]}',
                  b'{"choices":[null]}', b'{"choices":[{"message":"x"}]}',
                  b'[]', b'"text"', b'{"choices":null}', b'not json', b'']
        for body in bodies:
            with self.subTest(body=body):
                self.assertFalse(bc.answered(body))

    def test_malformed_second_200_is_recorded_without_aborting_or_dropping_earlier_records(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[
            response(), response(body=b'{"choices":{"a":1}}')])
        self.assertEqual((code, len(transport.requests)), (0, 2))
        self.assertEqual([(s["http"], s["empty"]) for s in report["samples"]], [(200, False), (200, True)])
        self.assertEqual(report["collection"]["stopped_because"], "completed")
        self.assertNotIn('"a":1', self.out.read_text(), "no response content is stored")

    def test_malformed_int_choices_second_200_is_recorded_without_aborting(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[
            response(), response(body=b'{"choices":5}')])
        self.assertEqual((code, len(transport.requests)), (0, 2))
        self.assertEqual([(s["http"], s["empty"]) for s in report["samples"]], [(200, False), (200, True)])


class NonStringContentTests(NoNetwork):
    """Truthy non-string message content is not answer text: it reads as empty."""

    def test_non_string_content_reasoning_fields_are_answered_false(self):
        for value in (5, True, {"a": 1}, ["x"]):
            for key in ("content", "reasoning", "reasoning_content"):
                with self.subTest(value=value, key=key):
                    body = json.dumps({"choices": [{"message": {key: value}}]}).encode()
                    self.assertFalse(bc.answered(body))

    def test_non_string_content_200_is_recorded_as_empty(self):
        two = opts(allow_binding=["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"], max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[
            response(), response(body=b'{"choices":[{"message":{"content":5}}]}')])
        self.assertEqual((code, len(transport.requests)), (0, 2))
        self.assertEqual([(s["http"], s["empty"]) for s in report["samples"]], [(200, False), (200, True)])


class CancellationTests(NoNetwork):
    """An interrupt keeps the records already made and writes them like any bounded stop."""

    TWO = ["alpha_gateway/talios-2", "alpha_gateway/zorblatt-9"]

    def test_interrupt_on_second_probe_keeps_the_first_record(self):
        two = opts(allow_binding=self.TWO, max_calls="2")
        code, transport, report = self.confirmed(*two, outcomes=[response(), KeyboardInterrupt()])
        self.assertEqual((code, len(transport.requests)), (0, 2))
        self.assertEqual([s["binding"] for s in report["samples"]], ["alpha_gateway/talios-2"])
        self.assertEqual(report["collection"]["stopped_because"], "cancelled")
        self.assertEqual(report["collection"]["calls"], 1)
        self.assertAlmostEqual(report["collection"]["cost_usd"], 0.0012)

    def test_interrupt_between_probes_also_keeps_the_records(self):
        two = opts(allow_binding=self.TWO, max_calls="2")
        digest = self.preview(*two)["preview_sha256"]
        seen = []

        def interrupting_log(line):
            seen.append(line)
            if len(seen) == 1:
                raise KeyboardInterrupt()

        with mock.patch.object(bc, "log", interrupting_log):
            code, transport, report = self.live(*two, "--preview-sha256=" + digest,
                                                outcomes=[response(), response()])
        self.assertEqual((code, len(transport.requests)), (0, 1))
        self.assertEqual([s["binding"] for s in report["samples"]], ["alpha_gateway/talios-2"])
        self.assertEqual(report["collection"]["stopped_because"], "cancelled")


class MalformedPlanTests(NoNetwork):
    """A malformed plan row is a clean input error, never an uncaught traceback."""

    def plan_with(self, mutate):
        doc = json.loads(FIXTURE.read_text())
        mutate(doc)
        path = Path(self.tmp.name) / "plan.json"
        path.write_text(json.dumps(doc))
        return path

    def run_plan(self, path):
        stderr = io.StringIO()
        transport = FakeTransport([], self.clock)
        argv = ["--plan", str(path), "--json-out", str(self.out)]
        with redirect_stderr(stderr):
            code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        return code, transport, stderr.getvalue()

    def test_non_dict_requested_is_a_clean_input_error(self):
        for bad in ("bad", None, 5, []):
            with self.subTest(requested=bad):
                self.out.unlink(missing_ok=True)
                path = self.plan_with(lambda doc: doc["bindings"][0].__setitem__("requested", bad))
                code, transport, text = self.run_plan(path)
                self.assertEqual((code, transport.requests, self.out.exists()), (1, [], False))
                self.assertNotIn("Traceback", text)
                self.assertIn("plan", text)

    def test_non_dict_row_is_a_clean_input_error(self):
        for bad in ("bad", None, 5):
            with self.subTest(row=bad):
                self.out.unlink(missing_ok=True)
                path = self.plan_with(lambda doc: doc["bindings"].__setitem__(0, bad))
                code, transport, text = self.run_plan(path)
                self.assertEqual((code, transport.requests, self.out.exists()), (1, [], False))
                self.assertNotIn("Traceback", text)


class PreviewHashTests(NoNetwork):
    def plan_with_snapshot(self, digest, name):
        doc = json.loads(FIXTURE.read_text())
        doc["snapshot"]["findings_sha256"] = digest
        path = Path(self.tmp.name) / name
        path.write_text(json.dumps(doc))
        return path

    def preview_digest(self, plan):
        transport = FakeTransport([], self.clock)
        out = Path(self.tmp.name) / ("preview-" + plan.name)
        argv = ["--plan", str(plan), "--json-out", str(out), "--generated-at", "2026-06-02T11:00:00Z", *opts()]
        code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        self.assertEqual(code, 0)
        return json.loads(out.read_text())["preview_sha256"]

    def test_preview_hash_binds_the_plan_snapshot_digest(self):
        first = self.preview_digest(self.plan_with_snapshot("a" * 64, "plan-a.json"))
        second = self.preview_digest(self.plan_with_snapshot("b" * 64, "plan-b.json"))
        self.assertNotEqual(first, second, "a preview of another snapshot must not confirm a live run")

    def test_same_snapshot_and_arguments_keep_the_same_preview_hash(self):
        first = self.preview_digest(self.plan_with_snapshot("a" * 64, "plan-a.json"))
        second = self.preview_digest(self.plan_with_snapshot("a" * 64, "plan-a2.json"))
        self.assertEqual(first, second)


class SpendBoundTests(NoNetwork):
    def collect(self, outcomes, **limits):
        merged = {"max_calls": "3", "max_cost_usd": "1", "deadline_seconds": "60"}
        merged.update(limits)
        return self.confirmed(*opts(allow_binding=list(THREE), **merged), outcomes=outcomes)

    def test_one_call_can_overshoot_the_cap_and_the_true_spend_is_reported(self):
        code, transport, report = self.collect([response(cost="0.02")], max_cost_usd="0.01")
        self.assertEqual((code, len(transport.requests), report["collection"]["stopped_because"]),
                         (0, 1, "max_cost"))
        self.assertAlmostEqual(report["collection"]["cost_usd"], 0.02)

    def test_preview_wording_states_the_one_call_overshoot_caveat(self):
        stderr = io.StringIO()
        transport = FakeTransport([], self.clock)
        argv = ["--plan", str(FIXTURE), "--json-out", str(self.out), "--generated-at", "2026-06-02T11:00:00Z", *opts()]
        with redirect_stderr(stderr):
            code = bc.main(argv, transport=transport, clock=lambda: self.clock[0], env={})
        self.assertEqual((code, transport.requests), (0, []))
        text = stderr.getvalue()
        self.assertIn("stop threshold", text)
        self.assertIn("overshoot", text)




class VerifierIntegrationTests(NoNetwork):
    """Feed collected records through the #382 verifier; skipped until #415 is merged."""

    def plan_from_coverage(self, tmp):
        verifier, coverage = load_verifier()
        doc = verifier.plan(coverage, "2026-06-02T11:00:00Z")
        path = Path(tmp) / "plan.json"
        path.write_text(json.dumps(doc))
        return verifier, coverage, path

    def collect_through(self, verifier, path, outcomes, binding="alpha_gateway/talios-2",
                        generated_at="2026-06-02T11:00:00Z"):
        args = opts(allow_binding=[binding])
        digest = None
        with tempfile.TemporaryDirectory() as work:
            out = Path(work) / "preview.json"
            argv = ["--plan", str(path), "--json-out", str(out), "--generated-at=" + generated_at, *args]
            self.assertEqual(bc.main(argv, transport=FakeTransport([], self.clock), clock=lambda: self.clock[0], env={}), 0)
            digest = json.loads(out.read_text())["preview_sha256"]
        self.out = Path(self.tmp.name) / "samples.json"
        transport = FakeTransport(outcomes, self.clock)
        env = {"ROUTER_BASE_URL": "http://127.0.0.1:8080", "ROUTER_TOKEN": TOKEN}
        code = bc.main(["--plan", str(path), "--json-out", str(self.out), "--live",
                        "--generated-at=" + generated_at, "--preview-sha256=" + digest, *args],
                       transport=transport, clock=lambda: self.clock[0], env=env)
        self.assertEqual(code, 0)
        return json.loads(self.out.read_text())

    def test_exact_service_fallback_identity_mismatch_and_missing_attribution(self):
        with tempfile.TemporaryDirectory() as work:
            verifier, coverage, path = self.plan_from_coverage(work)
            cases = [
                ("exact", [response()], "served", {"provider": "alpha_gateway", "model": "talios-2"}),
                ("other provider rescue", [response(provider="beta_forge", model="talios-2")],
                 "fallback", {"provider": "beta_forge", "model": "talios-2"}),
                ("same provider other model", [response(model="talios-2-large")],
                 "identity_mismatch", {"provider": "alpha_gateway", "model": "talios-2-large"}),
                ("no attribution", [response(provider=None, model=None)],
                 "missing_attribution", {"provider": None, "model": None}),
            ]
            for label, outcomes, expected, observed in cases:
                with self.subTest(case=label):
                    self.clock[0] += 10
                    doc = self.collect_through(verifier, path, outcomes)
                    report = verifier.verify(coverage, doc["samples"], datetime.datetime.fromisoformat(
                        doc["samples"][0]["generated_at"].replace("Z", "+00:00")), 24.0, "now")
                    row = {r["binding"]: r for r in report["bindings"]}["alpha_gateway/talios-2"]
                    self.assertEqual(row["result"], expected)
                    self.assertEqual((row["requested"]["provider"], row["requested"]["model"]),
                                     ("alpha_gateway", "talios-2"))
                    self.assertEqual(row["observed"], observed)
                    self.assertEqual(row["verified_served"], "alpha_gateway/talios-2" if expected == "served" else None)
                    if expected == "identity_mismatch":
                        # No suffix, namespace or alias inference: the raw pair and reason stay visible.
                        self.assertNotIn("alias_evidence", row)
                        self.assertEqual(row["reason"], verifier.REASONS["identity_mismatch"])

    def test_partial_outage_quota_exhaustion_and_recovery(self):
        with tempfile.TemporaryDirectory() as work:
            verifier, coverage, path = self.plan_from_coverage(work)
            outage = self.collect_through(verifier, path, [response(status=503, body=b"busy", cost=None)],
                                           generated_at="2026-06-02T11:00:00Z")
            self.assertEqual(verifier_results(outage)["alpha_gateway/talios-2"], "capacity")
            quota = self.collect_through(verifier, path, [response(status=429, body=b"slow", cost=None)],
                                          generated_at="2026-06-02T11:01:00Z")
            self.assertEqual(verifier_results(quota)["alpha_gateway/talios-2"], "capacity")
            payment = self.collect_through(verifier, path, [response(status=402, body=b"pay", cost=None)],
                                            generated_at="2026-06-02T11:02:00Z")
            self.assertEqual(verifier_results(payment)["alpha_gateway/talios-2"], "entitlement")
            recovery = self.collect_through(verifier, path, [response()], generated_at="2026-06-02T11:03:00Z")
            merged = {"samples": outage["samples"] + recovery["samples"]}
            self.assertEqual(verifier_results(merged)["alpha_gateway/talios-2"], "served")

    def test_limit_enforcement_still_feeds_the_verifier(self):
        with tempfile.TemporaryDirectory() as work:
            verifier, coverage, path = self.plan_from_coverage(work)
            doc = self.collect_through(verifier, path, [response(), response()])
            self.assertEqual(doc["collection"]["calls"], 1)
            self.assertEqual(verifier_results(doc)["alpha_gateway/talios-2"], "served")


if __name__ == "__main__":
    unittest.main()
