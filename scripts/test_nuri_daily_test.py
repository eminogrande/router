#!/usr/bin/env python3
"""Red-first tests for the daily live-router test (issue #87, also #79).

Unit tests pin the availability classification, key/model selection and the
report gates; synthetic ThreadingHTTPServer tests run the real ``main`` against
a local router stand-in, including the #87 acceptance: one model unreachable,
exit 0, and the report names every other model. Nothing here calls a provider.
"""

from __future__ import annotations

import contextlib
import io
import json
import os
import re
import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_daily_test as daily  # noqa: E402

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
DAILY_WORKFLOW = REPO / ".github/workflows/daily-router-test.yml"
CI_WORKFLOW = REPO / ".github/workflows/nuri-ci.yml"

CONFIG_TEXT = """schema_version: nuri_live_pool_v1
models:
  synth/alpha:
    enabled: true
    provider: synth
  synth/beta:
    enabled: true
    provider: synth
  synth/gamma:
    enabled: true
    provider: synth
  synth/disabled:
    enabled: false
    provider: synth
"""
ALL_ENABLED = ["synth/alpha", "synth/beta", "synth/gamma"]
REPORT_DATE = "2026-12-30"

# #79: a refusal-only pool row is deliberately unreachable for ordinary
# traffic, so the probe battery must not force it by name.
REFUSAL_CONFIG_TEXT = """schema_version: nuri_live_pool_v1
models:
  synth/alpha:
    enabled: true
    provider: synth
  synth/uncensored:
    enabled: true
    refusal_only: true
    provider: synth
  synth/off-uncensored:
    enabled: false
    refusal_only: true
    provider: synth
"""
REFUSAL_ENABLED = ["synth/alpha", "synth/uncensored"]
REFUSAL_ONLY = ["synth/uncensored"]


# --- synthetic router --------------------------------------------------------


class RouterHandler(BaseHTTPRequestHandler):
    """A stand-in for the public router: /readyz, /v1/models, /v1/route and
    /v1/chat/completions with per-model scripted behavior and a bearer gate."""

    def log_message(self, *args):
        pass

    def _send(self, code, payload):
        body = json.dumps(payload).encode("utf-8")
        self.send_response(code)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _authed(self):
        auth = self.headers.get("authorization", "")
        return any(auth == "Bearer " + token for token in self.server.state.good_tokens)

    def _spec(self, spec, model):
        if spec == "ok":
            self._send(200, {"model": model, "choices": [{"message": {"content": "OK"}}]})
        elif spec == "empty":
            self._send(200, {"model": model, "choices": [{"message": {"content": ""}}]})
        elif spec == "dict_choices":
            self._send(200, {"model": model, "choices": {"unexpected": "shape"}})
        elif spec == "drop":
            self.close_connection = True  # no answer at all: connection failure
        elif isinstance(spec, tuple) and spec[0] == "http":
            self._send(spec[1], {"error": "synthetic"})
        elif isinstance(spec, tuple) and spec[0] == "sleep":
            time.sleep(spec[1])
            self._send(200, {"model": model, "choices": [{"message": {"content": "OK"}}]})
        else:
            raise AssertionError(f"unknown spec {spec!r}")

    def do_GET(self):
        state = self.server.state
        if self.path == "/readyz":
            state.calls.append({"path": "/readyz"})
            self._send(state.readyz_code, {"status": "ok" if state.readyz_code == 200 else "down"})
            return
        if self.path == "/v1/models":
            state.calls.append({"path": "/v1/models", "auth": self.headers.get("authorization", "")})
            if not self._authed():
                self._send(401, {"error": "invalid key"})
                return
            if state.models_code == 200:
                self._send(200, {"object": "list", "data": [{"id": m, "object": "model"} for m in state.live_models]})
            else:
                self._send(state.models_code, {"error": "synthetic"})
            return
        self._send(404, {"error": "not found"})

    def do_POST(self):
        state = self.server.state
        length = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(length) or b"{}")
        auth = self.headers.get("authorization", "")
        if self.path == "/v1/chat/completions":
            model = body.get("model", "")
            state.calls.append({"path": "/v1/chat/completions", "model": model, "auth": auth, "body": body})
            if not self._authed():
                self._send(401, {"error": "invalid key"})
                return
            self._spec(state.model_behavior.get(model, "ok"), model)
            return
        if self.path == "/v1/route":
            index = sum(1 for call in state.calls if call["path"] == "/v1/route")
            state.calls.append({"path": "/v1/route", "auth": auth, "body": body})
            if not self._authed():
                self._send(401, {"error": "invalid key"})
                return
            spec = "ok" if state.route_specs is None else state.route_specs[index % len(state.route_specs)]
            if isinstance(spec, tuple) and spec[0] == "http":
                self._send(spec[1], {"error": "synthetic"})
                return
            if isinstance(spec, tuple) and spec[0] == "sleep":
                time.sleep(spec[1])
            models = state.route_model if isinstance(state.route_model, list) else [state.route_model]
            self._send(200, {"model": models[index % len(models)], "effort": "medium"})
            return
        self._send(404, {"error": "not found"})


class QuietServer(ThreadingHTTPServer):
    daemon_threads = True

    def handle_error(self, request, client_address):
        pass  # scripted drops/reset connections are expected, not tracebacks


@contextlib.contextmanager
def synthetic_router(**overrides):
    state = SimpleNamespace(
        readyz_code=200,
        models_code=200,
        live_models=["auto", *ALL_ENABLED],
        good_tokens={"good-token"},
        model_behavior={},
        route_specs=None,
        route_model=["synth/alpha", "synth/beta"],  # balanced mix by default
        calls=[],
    )
    for name, value in overrides.items():
        setattr(state, name, value)
    server = QuietServer(("127.0.0.1", 0), RouterHandler)
    server.state = state
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


def write_config(directory, text=CONFIG_TEXT):
    path = Path(directory) / "nuri-models.yaml"
    path.write_text(text, encoding="utf-8")
    return path


def run_daily(server, config, work, env=None, argv=()):
    base = f"http://127.0.0.1:{server.server_address[1]}"
    full_env = {"NURI_OPERATOR_TOKEN": "good-token"}
    full_env.update(env or {})
    full_argv = [
        "--base-url", base,
        "--config", str(config),
        "--work-dir", str(work),
        "--date", REPORT_DATE,
        *argv,
    ]
    with mock.patch.dict(os.environ, full_env, clear=True), contextlib.redirect_stdout(io.StringIO()):
        return daily.main(full_argv)


def read_report(work):
    return json.loads((Path(work) / "report.json").read_text(encoding="utf-8"))


def read_summary(work):
    return (Path(work) / "summary.md").read_text(encoding="utf-8")


def calls_of(state, path, model=None):
    return [c for c in state.calls if c["path"] == path and (model is None or c.get("model") == model)]


# --- report row builders (pure gate tests) ------------------------------------


def model_row(model, status="reachable", reason="", http=200, ms=100, chars=2):
    return {
        "model": model, "status": status, "reason": reason, "http": http,
        "ms": ms, "served": model if http == 200 else "", "answer_chars": chars,
    }


def skipped_row(model, reason="http_503", http=503):
    return model_row(model, status="skipped_unavailable", reason=reason, http=http, chars=0)


def route_row(model="synth/alpha", http=200, ms=50):
    return {"http": http, "route_ms": ms, "model": model if http == 200 else "", "effort": "medium" if http == 200 else ""}


def chat_row(answered=True, http=200):
    return {
        "http": http, "ms": 100, "model": "synth/alpha" if answered else "",
        "answer_chars": 2 if answered else 0, "reasoning_chars": 0, "answered": answered,
    }


def build(model_rows, route_rows=None, chat_rows=None, p95_limit=300.0, live_listing=True):
    if route_rows is None:
        route_rows = [route_row("synth/alpha" if i % 2 else "synth/beta") for i in range(20)]
    return daily.build_report(
        date=REPORT_DATE,
        base_url="http://synthetic",
        readyz_http=200,
        key_source="NURI_OPERATOR_TOKEN",
        model_rows=model_rows,
        route_rows=route_rows,
        chat_rows=chat_rows if chat_rows is not None else [chat_row() for _ in range(10)],
        route_calls=20,
        chat_calls=10,
        p95_limit=p95_limit,
        live_listing=live_listing,
    )


# --- unit tests ---------------------------------------------------------------


class EnabledModelsTest(unittest.TestCase):
    def test_yaml_and_fallback_agree(self):
        self.assertEqual(daily.enabled_models(CONFIG_TEXT), ALL_ENABLED)
        with mock.patch.object(daily, "yaml", None):
            self.assertEqual(daily.enabled_models(CONFIG_TEXT), ALL_ENABLED)

    def test_disabled_and_malformed_entries_are_not_enabled(self):
        text = (
            "models:\n"
            "  synth/ok:\n    enabled: true\n"
            "  synth/off:\n    enabled: false\n"
            "  synth/string: not-a-dict\n"
            "  synth/noflag:\n    provider: synth\n"
        )
        self.assertEqual(daily.enabled_models(text), ["synth/ok"])
        with mock.patch.object(daily, "yaml", None):
            self.assertEqual(daily.enabled_models(text), ["synth/ok"])

    def test_empty_config(self):
        self.assertEqual(daily.enabled_models(""), [])
        with mock.patch.object(daily, "yaml", None):
            self.assertEqual(daily.enabled_models(""), [])


class RefusalOnlyModelsTest(unittest.TestCase):
    """#79: refusal-only rows are enabled but must never be forced by name."""

    def test_yaml_and_fallback_agree(self):
        self.assertEqual(daily.refusal_only_models(REFUSAL_CONFIG_TEXT), REFUSAL_ONLY)
        with mock.patch.object(daily, "yaml", None):
            self.assertEqual(daily.refusal_only_models(REFUSAL_CONFIG_TEXT), REFUSAL_ONLY)

    def test_disabled_and_malformed_entries_are_ignored(self):
        text = (
            "models:\n"
            "  synth/uncensored:\n    enabled: true\n    refusal_only: true\n"
            "  synth/censored:\n    enabled: true\n    refusal_only: false\n"
            "  synth/off:\n    enabled: false\n    refusal_only: true\n"
            "  synth/string: not-a-dict\n"
            "  synth/noflag:\n    enabled: true\n"
        )
        self.assertEqual(daily.refusal_only_models(text), ["synth/uncensored"])
        with mock.patch.object(daily, "yaml", None):
            self.assertEqual(daily.refusal_only_models(text), ["synth/uncensored"])

    def test_empty_and_missing_config(self):
        for text in ("", "models:\n"):
            self.assertEqual(daily.refusal_only_models(text), [])
            with mock.patch.object(daily, "yaml", None):
                self.assertEqual(daily.refusal_only_models(text), [])

    def test_pool_config_marks_every_abliterated_row_refusal_only(self):
        # The shipped pool keeps its abliterated rows enabled; all of them are
        # refusal-only, so the daily probe must skip all of them.
        text = (REPO / "config/nuri-models.yaml").read_text(encoding="utf-8")
        enabled = daily.enabled_models(text)
        refusal = set(daily.refusal_only_models(text))
        abliterated = {name for name in enabled if "abliterated" in name}
        self.assertTrue(abliterated)  # the pool still ships them
        self.assertEqual(abliterated, refusal)


class CandidateTokensTest(unittest.TestCase):
    def test_order_dedup_and_sources(self):
        env = {
            "NURI_OPERATOR_TOKEN": "tok-a",
            "NURI_OPERATOR_TOKENS": "tok-a, tok-b\ntok-c ",
            "NURI_OPERATOR_TOKEN_VARS": "EXTRA_KEY MISSING_KEY",
            "EXTRA_KEY": "tok-d",
        }
        self.assertEqual(
            daily.candidate_tokens(env),
            [
                ("NURI_OPERATOR_TOKEN", "tok-a"),
                ("NURI_OPERATOR_TOKENS[1]", "tok-b"),
                ("NURI_OPERATOR_TOKENS[2]", "tok-c"),
                ("EXTRA_KEY", "tok-d"),
            ],
        )

    def test_empty_env_yields_no_candidates(self):
        self.assertEqual(daily.candidate_tokens({}), [])
        self.assertEqual(daily.candidate_tokens({"NURI_OPERATOR_TOKEN": "  ", "NURI_OPERATOR_TOKENS": ", ,"}), [])


class UnavailableReasonTest(unittest.TestCase):
    def test_unavailable_http_codes(self):
        self.assertEqual(daily.UNAVAILABLE_HTTP_CODES, (401, 402, 403, 404, 502, 503, 504))
        for code in daily.UNAVAILABLE_HTTP_CODES:
            self.assertEqual(daily.unavailable_reason(code, ""), f"http_{code}")

    def test_network_and_timeout(self):
        self.assertEqual(daily.unavailable_reason(0, "network"), "network")
        self.assertEqual(daily.unavailable_reason(0, "timeout"), "timeout")

    def test_reachable_and_per_response_failures_are_not_unavailable(self):
        # 400/429/500 are per-response failures (collect_labels semantics); a
        # reachable 200 is never a skip, even when its answer is empty.
        for code in (200, 400, 429, 500):
            self.assertIsNone(daily.unavailable_reason(code, ""))


class LiveModelsTest(unittest.TestCase):
    def test_openai_list_shape_drops_auto_alias(self):
        payload = {"object": "list", "data": [{"id": "auto"}, {"id": "synth/alpha"}, {"id": "synth/beta"}]}
        self.assertEqual(daily.live_model_ids(payload), ["synth/alpha", "synth/beta"])

    def test_empty_list_is_a_valid_empty_offering(self):
        self.assertEqual(daily.live_model_ids({"data": []}), [])

    def test_unknown_shape_means_no_listing(self):
        for payload in ({}, {"models": []}, {"data": "nope"}, {"data": [1, 2]}):
            self.assertIsNone(daily.live_model_ids(payload))

    def test_select_probe_targets_intersects_in_config_order(self):
        targets, not_offered, refusal = daily.select_probe_targets(
            ALL_ENABLED, set(), ["synth/gamma", "synth/alpha", "auto"]
        )
        self.assertEqual(targets, ["synth/alpha", "synth/gamma"])
        self.assertEqual(not_offered, ["synth/beta"])
        self.assertEqual(refusal, [])

    def test_select_probe_targets_without_listing_probes_everything(self):
        targets, not_offered, refusal = daily.select_probe_targets(ALL_ENABLED, set(), None)
        self.assertEqual(targets, ALL_ENABLED)
        self.assertEqual(not_offered, [])
        self.assertEqual(refusal, [])

    def test_select_probe_targets_removes_refusal_only_from_every_partition(self):
        # A refusal-only row is reported once, under its own reason, whether or
        # not the live listing offers it.
        for live in (["synth/alpha", "synth/beta", "synth/gamma"], ["synth/alpha"], None):
            with self.subTest(live=live):
                targets, not_offered, refusal = daily.select_probe_targets(
                    ALL_ENABLED, {"synth/beta"}, live
                )
                self.assertEqual(refusal, ["synth/beta"])
                self.assertNotIn("synth/beta", targets)
                self.assertNotIn("synth/beta", not_offered)


class P95Test(unittest.TestCase):
    def test_nearest_rank_ceiling_matches_workflow(self):
        self.assertEqual(daily.p95(list(range(1, 21))), 19)
        self.assertEqual(daily.p95(list(range(1, 11))), 10)
        self.assertEqual(daily.p95([5]), 5)
        self.assertEqual(daily.p95([]), 0.0)


class AnswerTest(unittest.TestCase):
    def test_non_list_choices_returns_empty_strings(self):
        self.assertEqual(daily.answer({"choices": {"unexpected": "shape"}}), ("", ""))
        self.assertEqual(daily.answer({"choices": "not-a-list"}), ("", ""))


class PromptBatteryTest(unittest.TestCase):
    def test_battery_shape_matches_workflow(self):
        self.assertEqual(len(daily.ROUTE_PROMPTS), 20)
        self.assertEqual(len(daily.CHAT_PROMPTS), 10)


class BuildReportTest(unittest.TestCase):
    def test_one_unreachable_model_passes_and_names_every_model(self):
        rows = [model_row("synth/alpha"), model_row("synth/beta"), skipped_row("synth/gamma")]
        report, markdown, passed = build(rows)
        self.assertTrue(passed)
        self.assertEqual(report["status"], "pass")
        for name in ALL_ENABLED:
            self.assertIn(name, markdown)
        self.assertIn("http_503", markdown)
        self.assertTrue(report["gates"]["models_reachable"])
        self.assertTrue(report["gates"]["models_healthy"])

    def test_zero_reachable_models_fails(self):
        rows = [skipped_row(m) for m in ALL_ENABLED]
        report, _, passed = build(rows)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["models_reachable"])

    def test_empty_answer_on_reachable_model_is_a_real_failure(self):
        rows = [model_row("synth/alpha"), model_row("synth/beta", status="failed", reason="empty_answer", chars=0)]
        report, markdown, passed = build(rows)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["models_healthy"])
        self.assertTrue(report["gates"]["models_reachable"])
        self.assertIn("empty_answer", markdown)
        self.assertNotIn("skipped_unavailable", json.dumps(report["models"][1]))

    def test_per_response_probe_failure_is_not_a_skip(self):
        rows = [model_row("synth/alpha"), model_row("synth/beta", status="failed", reason="http_500", http=500, chars=0)]
        report, _, passed = build(rows)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["models_healthy"])

    def test_collapse_fails_with_two_reachable_models(self):
        rows = [model_row("synth/alpha"), model_row("synth/beta")]
        routes = [route_row("synth/alpha") for _ in range(20)]  # 20/20 share
        report, _, passed = build(rows, route_rows=routes)
        self.assertFalse(passed)
        self.assertTrue(report["collapse"]["warning"])
        self.assertTrue(report["collapse"]["applicable"])
        self.assertFalse(report["gates"]["collapse_warning_clear"])

    def test_collapse_not_applicable_with_one_reachable_model(self):
        # #87: a 1-working-provider live pool must not false-fail on collapse.
        rows = [model_row("synth/alpha"), skipped_row("synth/beta"), skipped_row("synth/gamma")]
        report, markdown, passed = build(rows)
        self.assertTrue(passed)
        self.assertFalse(report["collapse"]["applicable"])
        self.assertFalse(report["collapse"]["warning"])
        self.assertTrue(report["gates"]["collapse_warning_clear"])
        self.assertIn("n/a", markdown)

    def test_balanced_mix_passes_collapse(self):
        rows = [model_row("synth/alpha"), model_row("synth/beta")]
        routes = [route_row("synth/alpha" if i % 2 else "synth/beta") for i in range(20)]
        report, _, passed = build(rows, route_rows=routes)
        self.assertTrue(passed)
        self.assertFalse(report["collapse"]["warning"])

    def test_route_failure_fails(self):
        routes = [route_row() for _ in range(19)] + [route_row(http=500)]
        report, _, passed = build([model_row("synth/alpha")], route_rows=routes)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["routes_resolved"])

    def test_empty_auto_answer_fails(self):
        chats = [chat_row() for _ in range(9)] + [chat_row(answered=False)]
        report, _, passed = build([model_row("synth/alpha")], chat_rows=chats)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["answers_non_empty"])

    def test_p95_over_limit_fails(self):
        report, _, passed = build([model_row("synth/alpha")], p95_limit=10.0)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["route_p95_within_limit"])

    def test_refusal_only_rows_are_named_and_do_not_gate(self):
        # #79: a refusal-only row is neither reachable evidence nor a failure.
        rows = [
            model_row("synth/alpha"),
            model_row("synth/uncensored", status="skipped_refusal_only", reason="refusal_only", http=0, chars=0),
        ]
        report, markdown, passed = build(rows)
        self.assertTrue(passed)
        self.assertTrue(report["gates"]["models_reachable"])
        self.assertTrue(report["gates"]["models_healthy"])
        self.assertIn("synth/uncensored", markdown)
        self.assertIn("refusal_only", markdown)
        self.assertIn("Skipped refusal-only", markdown)

    def test_only_refusal_only_rows_fail_the_reachable_gate(self):
        rows = [model_row("synth/uncensored", status="skipped_refusal_only", reason="refusal_only", http=0, chars=0)]
        report, _, passed = build(rows)
        self.assertFalse(passed)
        self.assertFalse(report["gates"]["models_reachable"])

    def test_not_offered_models_are_named_with_reason(self):
        rows = [
            model_row("synth/alpha"),
            model_row("synth/beta", status="skipped_not_offered", reason="not_in_v1_models", http=0, chars=0),
        ]
        report, markdown, passed = build(rows)
        self.assertTrue(passed)
        self.assertIn("synth/beta", markdown)
        self.assertIn("not_in_v1_models", markdown)
        self.assertEqual(report["models"][1]["status"], "skipped_not_offered")

    def test_report_never_carries_token_material(self):
        report, markdown, _ = build([model_row("synth/alpha")])
        blob = json.dumps(report) + markdown
        self.assertNotIn("good-token", blob)
        self.assertNotIn("Bearer", blob)
        self.assertEqual(report["key"]["source"], "NURI_OPERATOR_TOKEN")


# --- synthetic-server acceptance tests ----------------------------------------


class DailyRunTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        self.config = write_config(self.dir)
        self.work = self.dir / "work"
        for name in ("READYZ_TIMEOUT_S", "KEY_TIMEOUT_S", "PROBE_TIMEOUT_S", "ROUTE_TIMEOUT_S", "CHAT_TIMEOUT_S"):
            patcher = mock.patch.object(daily, name, 5.0)
            patcher.start()
            self.addCleanup(patcher.stop)

    def test_87_acceptance_one_unreachable_model_exit_0_names_the_rest(self):
        for spec in (("http", 503), ("http", 502), ("http", 504), ("http", 401), ("http", 402), ("http", 403), ("http", 404), "drop"):
            with self.subTest(spec=spec), synthetic_router(model_behavior={"synth/gamma": spec}) as server:
                work = self.dir / f"work-{len(os.listdir(self.dir))}"
                code = run_daily(server, self.config, work)
                self.assertEqual(code, 0)
                report = read_report(work)
                self.assertEqual(report["status"], "pass")
                rows = {row["model"]: row for row in report["models"]}
                self.assertEqual(rows["synth/alpha"]["status"], "reachable")
                self.assertEqual(rows["synth/beta"]["status"], "reachable")
                self.assertEqual(rows["synth/gamma"]["status"], "skipped_unavailable")
                self.assertTrue(rows["synth/gamma"]["reason"])
                self.assertEqual(len(calls_of(server.state, "/v1/chat/completions", "synth/gamma")), 1)
                summary = read_summary(work)
                for name in ALL_ENABLED:
                    self.assertIn(name, summary)
                self.assertIn("PASS", summary)

    def test_unreachable_model_absent_from_live_listing_is_named_not_probed(self):
        with synthetic_router(live_models=["auto", "synth/alpha", "synth/beta"]) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            rows = {row["model"]: row for row in report["models"]}
            self.assertEqual(rows["synth/gamma"]["status"], "skipped_not_offered")
            self.assertEqual(rows["synth/gamma"]["reason"], "not_in_v1_models")
            self.assertEqual(calls_of(server.state, "/v1/chat/completions", "synth/gamma"), [])
            self.assertIn("synth/gamma", read_summary(self.work))

    def test_refusal_only_model_is_named_and_never_forced(self):
        """#79: a refusal-only row is excluded from the forced probe battery.

        The scorer drops abliterated rows from every turn without a refusal
        signal, so a forced probe of one is refused rather than served. The run
        must name the model, skip it and still pass.
        """
        config = write_config(self.dir, REFUSAL_CONFIG_TEXT)
        with synthetic_router(
            live_models=["auto", *REFUSAL_ENABLED],
            model_behavior={"synth/uncensored": ("http", 503)},
        ) as server:
            code = run_daily(server, config, self.work)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            self.assertEqual(report["status"], "pass")
            rows = {row["model"]: row for row in report["models"]}
            self.assertEqual(rows["synth/alpha"]["status"], "reachable")
            self.assertEqual(rows["synth/uncensored"]["status"], "skipped_refusal_only")
            self.assertEqual(rows["synth/uncensored"]["reason"], "refusal_only")
            # Never forced by name: the router would refuse it, and a refusal
            # is not evidence that the pool is unhealthy.
            self.assertEqual(calls_of(server.state, "/v1/chat/completions", "synth/uncensored"), [])
            summary = read_summary(self.work)
            self.assertIn("synth/uncensored", summary)
            self.assertIn("refusal_only", summary)
            self.assertIn("PASS", summary)

    def test_disabled_refusal_only_model_stays_disabled(self):
        config = write_config(
            self.dir,
            "models:\n"
            "  synth/alpha:\n    enabled: true\n    provider: synth\n"
            "  synth/off-uncensored:\n    enabled: false\n    refusal_only: true\n    provider: synth\n",
        )
        with synthetic_router(live_models=["auto", "synth/alpha", "synth/off-uncensored"]) as server:
            code = run_daily(server, config, self.work)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            self.assertEqual([row["model"] for row in report["models"]], ["synth/alpha"])

    def test_a_pool_of_only_refusal_only_models_fails_closed(self):
        # Nothing was actually probed, so the run cannot claim the pool works.
        config = write_config(
            self.dir,
            "models:\n  synth/uncensored:\n    enabled: true\n    refusal_only: true\n    provider: synth\n",
        )
        with synthetic_router(live_models=["auto", "synth/uncensored"]) as server:
            code = run_daily(server, config, self.work)
            self.assertEqual(code, 1)
            report = read_report(self.work)
            self.assertFalse(report["gates"]["models_reachable"])
            self.assertEqual(calls_of(server.state, "/v1/chat/completions", "synth/uncensored"), [])

    def test_refusal_only_reason_wins_over_absent_listing(self):
        # A row that is both refusal-only and absent from /v1/models is named
        # refusal_only: that is the config-level reason the battery excludes
        # it, and it holds whatever the live listing says.
        config = write_config(self.dir, REFUSAL_CONFIG_TEXT)
        with synthetic_router(live_models=["auto", "synth/alpha"]) as server:
            code = run_daily(server, config, self.work)
            self.assertEqual(code, 0)
            rows = {row["model"]: row for row in read_report(self.work)["models"]}
            self.assertEqual(rows["synth/uncensored"]["status"], "skipped_refusal_only")
            self.assertEqual(rows["synth/uncensored"]["reason"], "refusal_only")

    def test_server_without_models_endpoint_probes_config_models(self):
        with synthetic_router(models_code=404) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            self.assertEqual([row["model"] for row in report["models"]], ALL_ENABLED)
            for name in ALL_ENABLED:
                self.assertEqual(len(calls_of(server.state, "/v1/chat/completions", name)), 1)

    def test_probe_timeout_is_skipped_and_run_continues(self):
        with mock.patch.object(daily, "PROBE_TIMEOUT_S", 0.2):
            with synthetic_router(model_behavior={"synth/beta": ("sleep", 1.0)}) as server:
                code = run_daily(server, self.config, self.work)
                self.assertEqual(code, 0)
                rows = {row["model"]: row for row in read_report(self.work)["models"]}
                self.assertEqual(rows["synth/beta"]["status"], "skipped_unavailable")
                self.assertEqual(rows["synth/beta"]["reason"], "timeout")
                self.assertEqual(rows["synth/alpha"]["status"], "reachable")

    def test_empty_answer_on_reachable_model_fails(self):
        with synthetic_router(model_behavior={"synth/beta": "empty"}) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            rows = {row["model"]: row for row in read_report(self.work)["models"]}
            self.assertEqual(rows["synth/beta"]["status"], "failed")
            self.assertEqual(rows["synth/beta"]["reason"], "empty_answer")
            self.assertIn("empty_answer", read_summary(self.work))

    def test_all_models_unreachable_fails_closed(self):
        behavior = {name: ("http", 503) for name in ALL_ENABLED}
        with synthetic_router(model_behavior=behavior) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            report = read_report(self.work)
            self.assertFalse(report["gates"]["models_reachable"])

    def test_key_fallback_picks_first_working_key(self):
        env = {"NURI_OPERATOR_TOKEN": "bad-token", "NURI_OPERATOR_TOKENS": "bad-token, good-token"}
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env=env)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            self.assertEqual(report["key"]["source"], "NURI_OPERATOR_TOKENS[1]")
            self.assertNotIn("bad-token", json.dumps(report))
            self.assertNotIn("good-token", json.dumps(report))

    def test_named_fallback_var_works(self):
        env = {"NURI_OPERATOR_TOKEN": "", "NURI_OPERATOR_TOKEN_VARS": "EXTRA_KEY", "EXTRA_KEY": "good-token"}
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env=env)
            self.assertEqual(code, 0)
            self.assertEqual(read_report(self.work)["key"]["source"], "EXTRA_KEY")

    def test_all_keys_refused_exit_2_with_summary(self):
        env = {"NURI_OPERATOR_TOKEN": "bad-token", "NURI_OPERATOR_TOKENS": "also-bad"}
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env=env)
            self.assertEqual(code, 2)
            report = read_report(self.work)
            self.assertEqual(report["status"], "setup_fail")
            # #79: even a setup failure must leave a summary for the issue step.
            self.assertIn("SETUP FAIL", read_summary(self.work))
            self.assertEqual(calls_of(server.state, "/v1/chat/completions"), [])

    def test_no_token_exit_2(self):
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env={"NURI_OPERATOR_TOKEN": ""})
            self.assertEqual(code, 2)
            self.assertIn("SETUP FAIL", read_summary(self.work))

    def test_readyz_down_exit_2_before_any_key_probe(self):
        with synthetic_router(readyz_code=503) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 2)
            self.assertIn("readyz", read_summary(self.work).lower())
            self.assertEqual(calls_of(server.state, "/v1/models"), [])
            self.assertEqual(calls_of(server.state, "/v1/chat/completions"), [])

    def test_no_enabled_models_exit_2(self):
        config = write_config(self.dir, "models:\n  synth/off:\n    enabled: false\n")
        with synthetic_router() as server:
            code = run_daily(server, config, self.work)
            self.assertEqual(code, 2)
            self.assertIn("SETUP FAIL", read_summary(self.work))

    def test_missing_config_exit_2(self):
        with synthetic_router() as server:
            code = run_daily(server, self.dir / "absent.yaml", self.work)
            self.assertEqual(code, 2)
            self.assertIn("SETUP FAIL", read_summary(self.work))

    def test_route_failure_fails(self):
        specs = ["ok"] * 19 + [("http", 500)]
        with synthetic_router(route_specs=specs) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            self.assertFalse(read_report(self.work)["gates"]["routes_resolved"])

    def test_empty_auto_answer_fails(self):
        with synthetic_router(model_behavior={"auto": "empty"}) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            self.assertFalse(read_report(self.work)["gates"]["answers_non_empty"])

    def test_p95_limit_gate(self):
        with synthetic_router(route_specs=[("sleep", 0.015)]) as server:
            code = run_daily(server, self.config, self.work, argv=("--p95-limit-ms", "1"))
            self.assertEqual(code, 1)
            self.assertFalse(read_report(self.work)["gates"]["route_p95_within_limit"])

    def test_malformed_dict_choices_fails_closed_with_summary(self):
        with synthetic_router(model_behavior={"synth/beta": "dict_choices"}) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            report = read_report(self.work)
            rows = {row["model"]: row for row in report["models"]}
            self.assertEqual(rows["synth/beta"]["status"], "failed")
            self.assertEqual(rows["synth/beta"]["reason"], "empty_answer")
            self.assertIn("empty_answer", read_summary(self.work))

    def test_invalid_p95_limit_env_writes_setup_fail_summary(self):
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env={"NURI_ROUTE_P95_LIMIT_MS": "not-a-number"})
            self.assertEqual(code, 2)
            self.assertEqual(read_report(self.work)["status"], "setup_fail")
            self.assertIn("SETUP FAIL", read_summary(self.work))
            self.assertEqual(server.state.calls, [])

    def test_collapse_with_two_reachable_models_fails(self):
        with synthetic_router(route_model="synth/alpha") as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 1)
            report = read_report(self.work)
            self.assertTrue(report["collapse"]["warning"])
            self.assertFalse(report["gates"]["collapse_warning_clear"])

    def test_collapse_with_one_reachable_model_passes(self):
        behavior = {"synth/beta": ("http", 503), "synth/gamma": ("http", 503)}
        with synthetic_router(route_model="synth/alpha", model_behavior=behavior) as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 0)
            report = read_report(self.work)
            self.assertFalse(report["collapse"]["applicable"])
            self.assertTrue(report["gates"]["collapse_warning_clear"])

    def test_battery_shape_and_single_pass(self):
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work)
            self.assertEqual(code, 0)
            state = server.state
            for name in ALL_ENABLED:
                probes = calls_of(state, "/v1/chat/completions", name)
                self.assertEqual(len(probes), 1)  # probed exactly once
                self.assertEqual(probes[0]["body"]["max_tokens"], 160)
            routes = calls_of(state, "/v1/route")
            self.assertEqual(len(routes), 20)
            for index, call in enumerate(routes):
                self.assertEqual(call["body"]["model"], "auto")
                self.assertEqual("tools" in call["body"], index % 5 == 4)
            chats = calls_of(state, "/v1/chat/completions", "auto")
            self.assertEqual(len(chats), 10)
            self.assertTrue(all(call["body"]["max_tokens"] == 200 for call in chats))
            report = read_report(self.work)
            self.assertEqual(report["routes"]["calls"], 20)
            self.assertEqual(report["chats"]["calls"], 10)
            self.assertEqual(report["date"], REPORT_DATE)

    def test_github_step_summary_is_appended(self):
        step_summary = self.dir / "step-summary.md"
        step_summary.write_text("previous step\n", encoding="utf-8")
        with synthetic_router() as server:
            code = run_daily(server, self.config, self.work, env={"GITHUB_STEP_SUMMARY": str(step_summary)})
            self.assertEqual(code, 0)
        text = step_summary.read_text(encoding="utf-8")
        self.assertTrue(text.startswith("previous step\n"))
        self.assertIn("# Nuri daily test", text)


# --- workflow wiring ----------------------------------------------------------


class WorkflowWiringTest(unittest.TestCase):
    def test_daily_workflow_invokes_the_script(self):
        text = DAILY_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("python3 scripts/nuri_daily_test.py", text)
        self.assertNotIn("<<'PY'", text)  # no inline python left in the workflow
        self.assertIn("NURI_OPERATOR_TOKEN: ${{ secrets.NURI_OPERATOR_TOKEN }}", text)
        self.assertIn("NURI_OPERATOR_TOKENS: ${{ secrets.NURI_OPERATOR_TOKENS }}", text)
        # The artifact step and the script's default work dir must agree.
        self.assertIn("path: ${{ runner.temp }}/nuri-daily", text)
        self.assertIn("cron: '0 6 * * *'", text)  # runs once a day
        self.assertIn("cancel-in-progress: false", text)

    def test_workflow_p95_limit_clears_external_rtt(self):
        """#79: the gate bounds a public-endpoint round trip, not local serving.

        A 300 ms ceiling measured 20 curl round trips from a GitHub runner
        through the public load balancer and failed on healthy runs (observed
        p95 377-712 ms, one 503-only model on the slowest day). The gate only
        has to catch a collapse, so it must sit above observed external RTT
        while still bounding a regression.
        """
        text = DAILY_WORKFLOW.read_text(encoding="utf-8")
        match = re.search(r"NURI_ROUTE_P95_LIMIT_MS:\s*'(\d+)'", text)
        self.assertIsNotNone(match, "the workflow must pin the p95 limit explicitly")
        limit = int(match.group(1))
        self.assertGreaterEqual(limit, 2000)
        self.assertLessEqual(limit, 5000)

    def test_workflow_does_not_pin_the_script_default(self):
        # The limit lives in the workflow env, so the script's own default
        # cannot silently re-tighten the gate.
        text = (REPO / "scripts/nuri_daily_test.py").read_text(encoding="utf-8")
        self.assertIn('NURI_ROUTE_P95_LIMIT_MS", "2000"', text)

    def test_nuri_ci_runs_the_daily_test_suite(self):
        self.assertIn("scripts.test_nuri_daily_test", CI_WORKFLOW.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()