"""Offline tests for the bounded upstream-only comparison runner (#432, #387).

No network, no credentials: every request goes through an injected fake
transport. Nothing here ever contacts router.weaveos.com.
"""

from __future__ import annotations

import json
import os
import stat
import sys
import tempfile
import unittest
from decimal import Decimal
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import repo_tasks  # noqa: E402
import upstream_runner as runner  # noqa: E402

TASKS = repo_tasks.load_tasks(runner.DEFAULT_TASKS)
KNOWN_GOOD = repo_tasks.load_submission(NURI_ROOT / "repo_tasks" / "submissions" / "known_good.json")["responses"]
PROMPT_TO_TASK = {runner.build_prompt(task): task["id"] for task in TASKS}


def _chat_body(task_id: str, content: str, model: str = "pinned/open-v1") -> bytes:
    return json.dumps(
        {
            "id": "chatcmpl-synthetic",
            "object": "chat.completion",
            "model": model,
            "choices": [
                {
                    "index": 0,
                    "message": {"role": "assistant", "content": content},
                    "finish_reason": "stop",
                }
            ],
            "usage": {"prompt_tokens": 11, "completion_tokens": 22, "total_tokens": 33},
        }
    ).encode("utf-8")


class FakeTransport:
    """Records every request and replays canned responses."""

    def __init__(self, *, pool_status: int = 200, pool_body: bytes = b"[]") -> None:
        self.pool_status = pool_status
        self.pool_body = pool_body
        self.calls: list[dict] = []
        self.chat_status = 200
        self.chat_headers = {
            "x-router-model": "pinned/open-v1",
            "x-router-provider": "pinned-provider",
            "x-router-cost-usd": "0.0012",
        }
        self.chat_body: bytes | None = None
        self.raise_kind: str | None = None
        self.pool_raise_kind: str | None = None
        self.on_chat = None

    def __call__(self, method, url, headers, body, timeout):
        self.calls.append(
            {
                "method": method,
                "url": url,
                "headers": dict(headers),
                "body": body,
                "timeout": timeout,
            }
        )
        if method == "GET":
            if self.pool_raise_kind is not None:
                raise runner.TransportError(self.pool_raise_kind)
            return runner.TransportResponse(self.pool_status, {}, self.pool_body)
        if self.raise_kind is not None:
            raise runner.TransportError(self.raise_kind)
        if self.on_chat is not None:
            result = self.on_chat(method, url, headers, body, timeout)
            if isinstance(result, bytes):
                return runner.TransportResponse(200, dict(self.chat_headers), result)
            return result
        return runner.TransportResponse(200, dict(self.chat_headers), self.chat_body or b"{}")

    def chat_calls(self) -> list[dict]:
        return [call for call in self.calls if call["method"] == "POST"]


def _known_good_reply(method=None, url=None, headers=None, body=None, timeout=None) -> bytes:
    payload = json.loads(body.decode("utf-8"))
    prompt = payload["messages"][0]["content"]
    task_id = PROMPT_TO_TASK[prompt]
    return _chat_body(task_id, json.dumps(KNOWN_GOOD[task_id]))


class RunnerTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.key_path = self.root / "router.key"
        self.key_path.write_text("rk_synthetic_operator_key\n", encoding="ascii")
        self.key_path.chmod(0o600)
        self.ledger = self.root / "ledger.json"

    def argv(self, *extra: str) -> list[str]:
        return [
            "run",
            "--key-file",
            str(self.key_path),
            "--ledger",
            str(self.ledger),
            "--attest-credits-only",
            *extra,
        ]

    def report(self, transport: FakeTransport, *extra: str) -> tuple[int, dict]:
        import contextlib
        import io

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = runner.main(self.argv(*extra), transport=transport)
        payload = json.loads(buffer.getvalue())
        return code, payload


class PlanTests(RunnerTestCase):
    def test_plan_is_offline_and_deterministic(self) -> None:
        transport = FakeTransport()
        import contextlib
        import io

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = runner.main(["plan"], transport=transport)
        payload = json.loads(buffer.getvalue())
        self.assertEqual(code, 0)
        self.assertEqual(transport.calls, [])
        self.assertEqual(payload["model"], "weave-auto")
        self.assertEqual(payload["endpoint"], runner.CHAT_URL)
        self.assertEqual(payload["requests"], len(TASKS))
        self.assertEqual(payload["judges"], 0)
        self.assertEqual(payload["retries"], 0)

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            runner.main(["plan"], transport=transport)
        again = json.loads(buffer.getvalue())
        self.assertEqual(again["plan_sha256"], payload["plan_sha256"])
        self.assertEqual(
            [t["trial_id"] for t in again["targets"]],
            [t["trial_id"] for t in payload["targets"]],
        )

    def test_seeded_order_is_stable_and_seed_sensitive(self) -> None:
        ids = [task["id"] for task in TASKS]
        first = runner.seeded_order(ids, 432)
        self.assertEqual(first, runner.seeded_order(list(reversed(ids)), 432))
        self.assertNotEqual(first, runner.seeded_order(ids, 433))
        self.assertEqual(sorted(first), sorted(ids))

    def test_plan_reports_worst_case_cost(self) -> None:
        report = runner.build_plan_report(
            runner.build_plan(TASKS, seed=432, trials_per_task=1),
            request_ceiling_usd="0.05",
        )
        self.assertEqual(
            report["preflight"]["worst_case_usd"],
            runner._money_str(Decimal("0.05") * len(TASKS)),
        )
        self.assertEqual(report["preflight"]["auto_calls"], len(TASKS))


class GuardTests(RunnerTestCase):
    def test_default_allowance_is_zero_spend(self) -> None:
        transport = FakeTransport()
        code, report = self.report(transport)
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "budget_exhausted")
        self.assertEqual(report["abort_reason"], "no_run_allowance")
        self.assertEqual(transport.calls, [])
        self.assertTrue(report["budget"]["budget_exhausted"])
        self.assertEqual(report["quality"]["completed"], 0)

    def test_attestation_is_required(self) -> None:
        transport = FakeTransport()
        import contextlib
        import io

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = runner.main(
                [
                    "run",
                    "--key-file",
                    str(self.key_path),
                    "--ledger",
                    str(self.ledger),
                    "--allow-requests",
                    "3",
                    "--allow-cost-usd",
                    "1",
                ],
                transport=transport,
            )
        payload = json.loads(buffer.getvalue())
        self.assertEqual(code, 2)
        self.assertEqual(payload["status"], "error")
        self.assertIn("credits-only", payload["error"])
        self.assertEqual(transport.calls, [])

    def test_allowance_below_worst_case_refuses_before_dispatch(self) -> None:
        transport = FakeTransport()
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "0.01")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "budget_exhausted")
        self.assertEqual(report["abort_reason"], "allowance_below_worst_case")
        self.assertEqual(transport.calls, [])
        self.assertFalse(self.ledger.exists())

    def test_key_file_inside_repository_is_refused(self) -> None:
        inside = runner.REPO_ROOT / "bench" / "nuri" / "synthetic.key"
        transport = FakeTransport()
        import contextlib
        import io

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = runner.main(
                [
                    "run",
                    "--key-file",
                    str(inside),
                    "--ledger",
                    str(self.ledger),
                    "--attest-credits-only",
                    "--allow-requests",
                    "3",
                    "--allow-cost-usd",
                    "1",
                ],
                transport=transport,
            )
        payload = json.loads(buffer.getvalue())
        self.assertEqual(code, 2)
        self.assertEqual(payload["status"], "error")
        self.assertEqual(transport.calls, [])

    def test_world_readable_key_file_is_refused(self) -> None:
        self.key_path.chmod(0o644)
        transport = FakeTransport()
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "error")
        self.assertEqual(transport.calls, [])

    def test_non_empty_subscription_pool_aborts_the_run(self) -> None:
        transport = FakeTransport(pool_body=b'[{"provider":"codex","tier":"pro"}]')
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_not_empty")
        self.assertEqual(transport.chat_calls(), [])

    def test_subscription_pool_auth_failure_aborts(self) -> None:
        transport = FakeTransport(pool_status=401)
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "auth")
        self.assertEqual(transport.chat_calls(), [])


class RunTests(RunnerTestCase):
    def _run_all(self, transport: FakeTransport, *extra: str) -> tuple[int, dict]:
        transport.on_chat = _known_good_reply
        return self.report(
            transport,
            "--allow-requests",
            str(len(TASKS)),
            "--allow-cost-usd",
            "1",
            *extra,
        )

    def test_successful_run_grades_offline_and_charges_reconciled_cost(self) -> None:
        transport = FakeTransport()
        code, report = self._run_all(transport)
        self.assertEqual(code, 0)
        self.assertEqual(report["status"], "complete")
        self.assertEqual(report["quality"]["completed"], len(TASKS))
        self.assertEqual(report["quality"]["passed"], len(TASKS))
        self.assertEqual(report["quality"]["pass_rate"], 1.0)
        self.assertEqual(report["budget"]["charged_usd"], "0.0072")
        self.assertEqual(report["budget"]["reserved_usd"], "0.3")
        self.assertEqual(len(transport.chat_calls()), len(TASKS))

    def test_requests_target_only_the_official_host_and_pinned_model(self) -> None:
        transport = FakeTransport()
        self._run_all(transport)
        for call in transport.chat_calls():
            self.assertEqual(call["url"], "https://router.weaveos.com/v1/chat/completions")
            payload = json.loads(call["body"].decode("utf-8"))
            self.assertEqual(payload["model"], "weave-auto")
            self.assertFalse(payload["stream"])
            self.assertEqual(payload["temperature"], 0)
        self.assertEqual(transport.calls[0]["method"], "GET")
        self.assertEqual(transport.calls[0]["url"], "https://router.weaveos.com/v1/subscriptions/pool")

    def test_ledger_reserves_before_the_call_and_persists_after(self) -> None:
        transport = FakeTransport()
        seen: list[str] = []

        def _observe(method, url, headers, body, timeout):
            entries = json.loads(self.ledger.read_text())["entries"]
            in_flight = [e["trial_id"] for e in entries if e["state"] == "in_flight"]
            self.assertEqual(len(in_flight), 1)
            seen.append(in_flight[0])
            return _known_good_reply(method, url, headers, body, timeout)

        transport.on_chat = _observe
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        self.assertEqual(len(seen), len(TASKS))
        self.assertEqual(len(set(seen)), len(TASKS))
        ledger = json.loads(self.ledger.read_text())
        self.assertTrue(all(entry["state"] == "completed" for entry in ledger["entries"]))
        self.assertTrue(all(entry["reconciled"] for entry in ledger["entries"]))

    def test_resume_does_not_resend_completed_trials(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        code, _ = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        first_round = len(transport.chat_calls())

        second = FakeTransport()
        second.on_chat = _known_good_reply
        code, report = self.report(second, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        self.assertEqual(second.chat_calls(), [])
        self.assertEqual(report["status"], "complete")
        self.assertEqual(report["quality"]["completed"], len(TASKS))
        self.assertEqual(first_round, len(TASKS))

    def test_payment_signal_aborts_and_stops_further_spend(self) -> None:
        transport = FakeTransport()
        transport.chat_status = 402

        def _payment(method, url, headers, body, timeout):
            return runner.TransportResponse(402, {}, b"")

        transport.on_chat = _payment
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "payment")
        self.assertEqual(len(transport.chat_calls()), 1)
        self.assertEqual(report["entries"][0]["failure_class"], "payment")
        self.assertEqual(report["entries"][0]["charged_usd"], "0.05")

    def test_quota_signal_records_retry_after(self) -> None:
        transport = FakeTransport()

        def _quota(method, url, headers, body, timeout):
            return runner.TransportResponse(429, {"retry-after": "120"}, b"")

        transport.on_chat = _quota
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "quota")
        self.assertEqual(report["entries"][0]["retry_after_seconds"], 120)

    def test_auth_signal_aborts(self) -> None:
        transport = FakeTransport()
        transport.on_chat = lambda *a: runner.TransportResponse(401, {}, b"")
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "auth")

    def test_redirect_is_refused_not_followed(self) -> None:
        transport = FakeTransport()
        transport.raise_kind = "redirect_refused"
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "redirect")
        self.assertEqual(report["entries"][0]["failure_class"], "redirect")

    def test_timeout_is_bounded_and_recorded(self) -> None:
        transport = FakeTransport()
        transport.raise_kind = "timeout"
        code, report = self.report(
            transport,
            "--allow-requests",
            str(len(TASKS)),
            "--allow-cost-usd",
            "1",
            "--timeout-seconds",
            "5",
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "timeout")
        self.assertEqual(transport.chat_calls()[0]["timeout"], 5.0)

    def test_cost_above_the_per_request_ceiling_aborts(self) -> None:
        transport = FakeTransport()
        transport.chat_headers = {
            "x-router-model": "pinned/open-v1",
            "x-router-provider": "pinned-provider",
            "x-router-cost-usd": "0.9",
        }
        transport.on_chat = _known_good_reply
        code, report = self.report(
            transport, "--allow-requests", "3", "--allow-cost-usd", "1", "--request-ceiling-usd", "0.05"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "cost_ceiling_exceeded")

    def test_interrupted_attempt_keeps_its_charge_and_is_not_refunded(self) -> None:
        transport = FakeTransport()
        code, _ = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        ledger = json.loads(self.ledger.read_text())
        entry = ledger["entries"][0]
        entry["state"] = "in_flight"
        entry["cost_status"] = "unknown"
        entry["reconciled"] = False
        entry["cost_usd"] = None
        entry["charged_usd"] = "0"
        self.ledger.write_text(json.dumps(ledger))

        second = FakeTransport()
        code, report = self.report(second, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "interrupted")
        self.assertEqual(second.chat_calls(), [])
        recovered = json.loads(self.ledger.read_text())
        self.assertEqual(recovered["entries"][0]["state"], "interrupted")
        self.assertEqual(recovered["entries"][0]["charged_usd"], "0.05")

    def test_corrupt_ledger_is_never_overwritten(self) -> None:
        self.ledger.write_text('{"schema": "nuri_upstream_ledger_v1", "entries": 3}')
        transport = FakeTransport()
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 3)
        self.assertEqual(report["status"], "error")
        self.assertEqual(transport.chat_calls(), [])
        self.assertIn("entries", self.ledger.read_text())

    def test_secret_and_raw_reply_never_reach_the_report_or_ledger(self) -> None:
        transport = FakeTransport()
        secret = "rk_synthetic_operator_key"
        transport.on_chat = _known_good_reply
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        serialized_report = json.dumps(report)
        serialized_ledger = self.ledger.read_text()
        self.assertNotIn(secret, serialized_report)
        self.assertNotIn(secret, serialized_ledger)
        self.assertNotIn("alias_map", serialized_ledger)
        self.assertNotIn("alias_map", serialized_report)

    def test_reply_content_is_never_executed(self) -> None:
        marker = self.root / "executed.marker"
        payload = json.dumps({"cmd": f"touch {marker}"})
        transport = FakeTransport()
        transport.on_chat = lambda *a: runner.TransportResponse(
            200,
            {"x-router-model": "pinned/open-v1", "x-router-cost-usd": "0.001"},
            _chat_body("rt-alias-01", payload),
        )
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        self.assertFalse(marker.exists())
        self.assertEqual(report["quality"]["passed"], 0)
        self.assertEqual(report["quality"]["completed"], len(TASKS))

    def test_wrong_answer_fails_the_grade_without_crashing(self) -> None:
        wrong = json.dumps(KNOWN_GOOD["rt-alias-01"])
        wrong = wrong.replace("model-new-v2", "model-wrong-v9")
        transport = FakeTransport()
        transport.on_chat = lambda *a: runner.TransportResponse(
            200,
            {"x-router-model": "pinned/open-v1", "x-router-cost-usd": "0.001"},
            _chat_body("rt-alias-01", wrong),
        )
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        self.assertEqual(report["quality"]["passed"], 0)
        self.assertEqual(report["quality"]["completed"], len(TASKS))

    def test_redirect_handler_refuses_every_3xx(self) -> None:
        handler = runner.NoRedirectHandler()
        with self.assertRaises(runner.TransportError) as caught:
            handler.redirect_request(None, None, 302, "Found", {}, "https://elsewhere.example/")
        self.assertEqual(caught.exception.kind, "redirect_refused")

    def test_deadline_stops_before_the_next_dispatch(self) -> None:
        transport = FakeTransport()
        ticks = iter([0.0, 0.0, 0.0, 999.0])
        transport.on_chat = _known_good_reply
        report, code = runner._run(
            runner.build_parser().parse_args(
                [
                    "run",
                    "--key-file",
                    str(self.key_path),
                    "--ledger",
                    str(self.ledger),
                    "--attest-credits-only",
                    "--allow-requests",
                    str(len(TASKS)),
                    "--allow-cost-usd",
                    "1",
                ]
            ),
            transport=transport,
            clock=lambda: next(ticks, 999.0),
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "deadline_exceeded")
        self.assertLess(len(transport.chat_calls()), len(TASKS))

    def test_second_run_on_the_same_ledger_is_refused(self) -> None:
        lock_path = self.ledger.with_name(self.ledger.name + ".run.lock")
        lock_path.parent.mkdir(parents=True, exist_ok=True)
        import fcntl

        fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            transport = FakeTransport()
            code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
            self.assertEqual(code, 2)
            self.assertIn("another run", report["error"])
            self.assertEqual(transport.chat_calls(), [])
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
            os.close(fd)

    def test_missing_served_model_is_reported_not_hidden(self) -> None:
        transport = FakeTransport()
        transport.on_chat = lambda *a: runner.TransportResponse(
            200, {"x-router-cost-usd": "0.001"}, _chat_body("rt-alias-01", "{}", model="")
        )
        code, report = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        self.assertEqual(report["quality"]["missing_served_model"], len(TASKS))
        self.assertIsNone(report["entries"][0]["attribution"]["served_model"])


class LedgerTests(RunnerTestCase):
    def test_ledger_file_is_owner_only(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        mode = stat.S_IMODE(os.stat(self.ledger).st_mode)
        self.assertEqual(mode, 0o600)

    def test_reservation_and_charge_are_distinct(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        ledger = json.loads(self.ledger.read_text())
        entry = ledger["entries"][0]
        self.assertEqual(entry["reserved_usd"], "0.05")
        self.assertEqual(entry["charged_usd"], "0.0012")
        self.assertTrue(entry["reconciled"])
        self.assertEqual(entry["cost_status"], "reconciled")


KEY = "rk_synthetic_operator_key"


def _error_envelope_reply(cost: str = "0.0012"):
    def _reply(method=None, url=None, headers=None, body=None, timeout=None):
        return runner.TransportResponse(
            200,
            {
                "x-router-model": "pinned/open-v1",
                "x-router-provider": "pinned-provider",
                "x-router-cost-usd": cost,
            },
            b'{"error": {"type": "upstream_error", "message": "synthetic"}}',
        )

    return _reply



class ReviewDefectTests(RunnerTestCase):
    """Synthetic regressions for the independent review of the runner.

    Each test pins one reported defect: it failed on the reviewed revision and
    passes once the runner fails closed. Everything is offline and uses a
    synthetic key that never leaves the fake transport.
    """

    def _stdout_report(self, transport: FakeTransport, *extra: str) -> tuple[int, dict, str]:
        import contextlib
        import io

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = runner.main(self.argv(*extra), transport=transport)
        return code, json.loads(buffer.getvalue()), buffer.getvalue()

    # D1: the per-request ceiling must hold for 200 `error` envelopes too.
    def test_d1_error_envelope_cost_above_ceiling_aborts(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _error_envelope_reply(cost="0.9")
        code, report = self.report(
            transport, "--allow-requests", "3", "--allow-cost-usd", "1", "--request-ceiling-usd", "0.05"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "cost_ceiling_exceeded")
        self.assertEqual(report["entries"][0]["failure_class"], "cost_ceiling_exceeded")
        self.assertEqual(len(transport.chat_calls()), 1)

    def test_d1_error_envelope_cost_within_ceiling_is_a_recorded_failure(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _error_envelope_reply(cost="0.0012")
        code, report = self.report(
            transport,
            "--allow-requests",
            str(len(TASKS)),
            "--allow-cost-usd",
            "1",
            "--request-ceiling-usd",
            "0.05",
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "failed")
        self.assertEqual(report["entries"][0]["failure_class"], "upstream_error")
        self.assertEqual(report["entries"][0]["cost_status"], "reconciled")
        self.assertEqual(len(transport.chat_calls()), len(TASKS))

    # D2: the funding preflight fails closed unless the pool is proven empty.
    def test_d2_preflight_timeout_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport()
        transport.pool_raise_kind = "timeout"
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertIsNone(report["funding_guard"]["subscription_pool_empty"])
        self.assertEqual(transport.chat_calls(), [])

    def test_d2_preflight_network_error_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport()
        transport.pool_raise_kind = "network"
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertEqual(transport.chat_calls(), [])

    def test_d2_preflight_404_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport(pool_status=404)
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertEqual(report["funding_guard"]["subscription_pool_status"], "404")
        self.assertEqual(transport.chat_calls(), [])

    def test_d2_preflight_500_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport(pool_status=500)
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertEqual(transport.chat_calls(), [])

    def test_d2_preflight_unparseable_body_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport(pool_body=b"not json")
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertEqual(transport.chat_calls(), [])

    def test_d2_preflight_200_without_items_list_aborts_with_zero_posts(self) -> None:
        transport = FakeTransport(pool_body=b"{}")
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "aborted")
        self.assertEqual(report["abort_reason"], "subscription_pool_unverified")
        self.assertIsNone(report["funding_guard"]["subscription_pool_empty"])
        self.assertEqual(report["funding_guard"]["subscription_pool_detail"], "unparseable")
        self.assertEqual(transport.chat_calls(), [])
        self.assertEqual(len(transport.calls), 1)

    # D3: --allow-cost-usd gates dispatch on estimates; one reconciled attempt
    # can overshoot it, and the docs must say so plainly.
    def test_d3_single_reconciled_attempt_can_overshoot_the_allowance(self) -> None:
        transport = FakeTransport()
        transport.chat_headers = {
            "x-router-model": "pinned/open-v1",
            "x-router-provider": "pinned-provider",
            "x-router-cost-usd": "5.00",
        }
        transport.on_chat = _known_good_reply
        code, report = self.report(
            transport, "--allow-requests", "3", "--allow-cost-usd", "1", "--request-ceiling-usd", "0.05"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["abort_reason"], "cost_ceiling_exceeded")
        self.assertEqual(len(transport.chat_calls()), 1)
        # The reconciled value is charged as-is, above the allowance. The docs
        # name the console spend cap as the only hard bound.
        self.assertEqual(report["budget"]["charged_usd"], "5")
        self.assertEqual(report["budget"]["allow_cost_usd"], "1")

    def test_d3_docs_state_the_allowance_is_an_estimate_not_a_hard_cap(self) -> None:
        doc = (runner.REPO_ROOT / "docs" / "NURI-UPSTREAM-RUNNER.md").read_text(encoding="utf-8")
        self.assertIn("can overshoot", doc)
        self.assertIn("only hard bound", doc)
        self.assertIn("console", doc.lower())

    # D4: a run whose entries failed is never `complete` and never exits 0.
    def test_d4_all_failed_run_is_not_complete_and_exits_non_zero(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _error_envelope_reply(cost="0.0012")
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertNotEqual(code, 0)
        self.assertNotEqual(report["status"], "complete")
        self.assertEqual(report["quality"]["failed"], len(TASKS))
        self.assertEqual(report["quality"]["completed"], 0)
        self.assertIsNotNone(report["abort_reason"])
        self.assertEqual(report["budget"]["budget_exhausted"], False)
        self.assertNotIn('"status": "complete"', stdout)

    def test_d4_partially_failed_run_is_not_complete(self) -> None:
        transport = FakeTransport()
        replies = iter([_error_envelope_reply(cost="0.0012"), _known_good_reply] * len(TASKS))
        transport.on_chat = lambda *a: next(replies)(*a)
        code, report = self.report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "failed")
        self.assertGreater(report["quality"]["failed"], 0)
        self.assertGreater(report["quality"]["completed"], 0)

    def test_d4_all_completed_run_stays_complete(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 0)
        self.assertEqual(report["status"], "complete")
        self.assertIsNone(report["abort_reason"])

    # D5: a response header or envelope value containing the run key is dropped.
    def test_d5_run_key_echoed_in_attribution_headers_is_redacted(self) -> None:
        transport = FakeTransport()
        transport.chat_headers = {
            "x-router-model": KEY,
            "x-router-provider": "pinned-" + KEY + "-provider",
            "x-router-fallback-from": "pinned/open-v1",
            "x-router-cost-usd": "0.0012",
        }
        transport.on_chat = _known_good_reply
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 0)
        ledger = self.ledger.read_text()
        for entry in report["entries"]:
            self.assertIsNone(entry["attribution"]["served_model"])
            self.assertIsNone(entry["attribution"]["provider"])
            self.assertEqual(entry["attribution"]["fallback_from"], "pinned/open-v1")
        self.assertNotIn(KEY, json.dumps(report))
        self.assertNotIn(KEY, stdout)
        self.assertNotIn(KEY, ledger)
        self.assertNotIn(KEY.upper(), ledger)

    def test_d5_run_key_echoed_in_envelope_model_is_redacted(self) -> None:
        transport = FakeTransport()
        transport.chat_headers = {"x-router-cost-usd": "0.0012"}
        transport.on_chat = lambda *a: runner.TransportResponse(
            200, dict(transport.chat_headers), _chat_body("rt-alias-01", "{}", model=KEY)
        )
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 0)
        self.assertNotIn(KEY, self.ledger.read_text())
        self.assertNotIn(KEY, stdout)
        self.assertIsNone(report["entries"][0]["attribution"]["served_model"])

    def test_d5_run_key_echoed_in_finish_reason_is_redacted(self) -> None:
        transport = FakeTransport()
        transport.on_chat = lambda *a: runner.TransportResponse(
            200,
            {"x-router-model": "pinned/open-v1", "x-router-cost-usd": "0.0012"},
            b'{"model": "pinned/open-v1", "choices": [{"message": {"content": "{}"}, '
            b'"finish_reason": "' + KEY.encode("ascii") + b'"}], "usage": {}}',
        )
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 0)
        self.assertNotIn(KEY, self.ledger.read_text())
        self.assertNotIn(KEY, stdout)
        self.assertIsNone(report["entries"][0]["finish_reason"])

    def test_d5_module_docstring_states_the_redaction(self) -> None:
        self.assertIn("never written to the ledger, report or stdout", runner.__doc__)
        self.assertIn("contains it", runner.__doc__)

    def test_d5_redaction_leaves_a_passing_grade_failure_null(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        code, report, stdout = self._stdout_report(
            transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 0)
        for entry in report["entries"]:
            self.assertTrue(entry["grade"]["passed"])
            self.assertIsNone(entry["grade"]["failure"])
            self.assertEqual(entry["finish_reason"], "stop")
            self.assertEqual(entry["attribution"]["served_model"], "pinned/open-v1")
            self.assertEqual(entry["attribution"]["provider"], "pinned-provider")
            self.assertTrue(entry["grade"]["checks"])

    # D6: --report-out, --ledger and --key-file must not alias each other.
    def _refused(self, transport: FakeTransport, *extra: str) -> tuple[int, dict]:
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1", *extra)
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "error")
        self.assertEqual(transport.calls, [])
        return code, report

    def test_d6_report_out_same_path_as_key_file_is_refused(self) -> None:
        transport = FakeTransport()
        code, report = self._refused(transport, "--report-out", str(self.key_path))
        self.assertIn("must not overwrite --key-file", report["error"])
        self.assertEqual(self.key_path.read_text(), KEY + "\n")

    def test_d6_report_out_symlink_to_key_file_is_refused(self) -> None:
        link = self.root / "report-link.json"
        link.symlink_to(self.key_path)
        transport = FakeTransport()
        code, report = self._refused(transport, "--report-out", str(link))
        self.assertIn("must not overwrite --key-file", report["error"])
        self.assertEqual(self.key_path.read_text(), KEY + "\n")

    def test_d6_report_out_hardlink_to_key_file_is_refused(self) -> None:
        link = self.root / "report-hard.json"
        os.link(self.key_path, link)
        transport = FakeTransport()
        code, report = self._refused(transport, "--report-out", str(link))
        self.assertIn("must not overwrite --key-file", report["error"])
        self.assertEqual(self.key_path.read_text(), KEY + "\n")

    def test_d6_ledger_symlink_to_key_file_is_refused(self) -> None:
        link = self.root / "ledger-link.json"
        link.symlink_to(self.key_path)
        transport = FakeTransport()
        code, report = self._refused(
            transport, "--ledger", str(link), "--report-out", str(self.root / "report.json")
        )
        self.assertIn("must not overwrite --key-file", report["error"])
        self.assertEqual(self.key_path.read_text(), KEY + "\n")

    def test_d6_report_out_same_path_as_ledger_is_refused(self) -> None:
        transport = FakeTransport()
        code, report = self._refused(transport, "--report-out", str(self.ledger))
        self.assertIn("must not overwrite --ledger", report["error"])
        self.assertFalse(self.ledger.exists())

    def test_d6_report_out_hardlink_to_existing_ledger_is_refused(self) -> None:
        self.ledger.write_text("{}")
        link = self.root / "report-hard.json"
        os.link(self.ledger, link)
        transport = FakeTransport()
        code, report = self._refused(transport, "--report-out", str(link))
        self.assertIn("must not overwrite --ledger", report["error"])
        self.assertEqual(self.ledger.read_text(), "{}")

    def test_d6_ledger_relative_alias_of_key_file_is_refused(self) -> None:
        transport = FakeTransport()
        code, report = self._refused(transport, "--ledger", str(self.root / ".." / self.root.name / self.key_path.name))
        self.assertIn("must not overwrite --key-file", report["error"])

    # D7: --ledger and --report-out must stay outside the repository.
    def _inside_repo_path(self, name: str) -> Path:
        path = runner.REPO_ROOT / "bench" / "nuri" / f"{name}-{os.getpid()}.json"
        self.assertFalse(path.exists())
        for stray in (
            path,
            path.with_name(path.name + ".lock"),
            path.with_name(path.name + ".run.lock"),
        ):
            self.addCleanup(lambda p=stray: p.unlink(missing_ok=True))
        return path

    def test_d7_ledger_inside_repository_is_refused(self) -> None:
        inside = self._inside_repo_path("synthetic-ledger")
        transport = FakeTransport()
        code, report = self.report(
            transport, "--ledger", str(inside), "--allow-requests", "3", "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "error")
        self.assertIn("outside the repository", report["error"])
        self.assertEqual(transport.calls, [])
        self.assertFalse(inside.exists())

    def test_d7_report_out_inside_repository_is_refused(self) -> None:
        inside = self._inside_repo_path("synthetic-report")
        transport = FakeTransport()
        code, report = self.report(
            transport, "--report-out", str(inside), "--allow-requests", "3", "--allow-cost-usd", "1"
        )
        self.assertEqual(code, 2)
        self.assertEqual(report["status"], "error")
        self.assertIn("outside the repository", report["error"])
        self.assertEqual(transport.calls, [])
        self.assertFalse(inside.exists())
        self.assertFalse(self.ledger.exists())

    # Minor A: an existing ledger is validated before the key is sent anywhere.
    def test_minor_a_corrupt_ledger_is_rejected_before_the_preflight_get(self) -> None:
        self.ledger.write_text('{"schema": "nuri_upstream_ledger_v1", "entries": 3}')
        transport = FakeTransport()
        code, report = self.report(transport, "--allow-requests", "3", "--allow-cost-usd", "1")
        self.assertEqual(code, 3)
        self.assertEqual(report["status"], "error")
        self.assertEqual(transport.calls, [])

    def test_minor_a_mismatched_ledger_is_rejected_before_the_preflight_get(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        code, _ = self.report(
            transport,
            "--allow-requests",
            str(len(TASKS)),
            "--allow-cost-usd",
            "1",
            "--seed",
            "7",
        )
        self.assertEqual(code, 0)
        second = FakeTransport()
        second.on_chat = _known_good_reply
        code, report = self.report(
            second,
            "--allow-requests",
            str(len(TASKS)),
            "--allow-cost-usd",
            "1",
            "--seed",
            "8",
        )
        self.assertEqual(code, 2)
        self.assertIn("does not match this run", report["error"])
        self.assertEqual(second.calls, [])

    # Minor B: grown allowances are persisted on resume even with nothing to recover.
    def test_minor_b_grown_allowances_are_persisted_on_resume(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        code, _ = self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        self.assertEqual(code, 0)
        before = json.loads(self.ledger.read_text())
        self.assertEqual(before["allow_requests"], len(TASKS))
        self.assertEqual(before["allow_cost_usd"], "1")

        second = FakeTransport()
        second.on_chat = _known_good_reply
        code, report = self.report(
            second, "--allow-requests", str(len(TASKS) + 2), "--allow-cost-usd", "2"
        )
        self.assertEqual(code, 0)
        after = json.loads(self.ledger.read_text())
        self.assertEqual(after["allow_requests"], len(TASKS) + 2)
        self.assertEqual(after["allow_cost_usd"], "2")
        self.assertEqual(report["budget"]["allow_cost_usd"], "2")

    def test_minor_b_shrunken_allowances_are_still_refused(self) -> None:
        transport = FakeTransport()
        transport.on_chat = _known_good_reply
        self.report(transport, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "1")
        second = FakeTransport()
        second.on_chat = _known_good_reply
        code, report = self.report(second, "--allow-requests", str(len(TASKS)), "--allow-cost-usd", "0.5")
        self.assertEqual(code, 2)
        self.assertIn("allow_cost_usd", report["error"])


if __name__ == "__main__":
    unittest.main()
