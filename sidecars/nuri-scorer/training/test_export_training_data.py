"""Offline regressions for the privacy-safe telemetry training export (issue #516).

Synthetic rows only: no production data, no credentials, no network.
"""

import importlib.util
import io
import json
import pathlib
import random
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from datetime import datetime, timezone

MODULE = pathlib.Path(__file__).with_name("export_training_data.py")
SPEC = importlib.util.spec_from_file_location("export_training_data", MODULE)
export_training_data = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(export_training_data)

SIDECAR_ROOT = pathlib.Path(__file__).resolve().parents[1]
for _path in (SIDECAR_ROOT, MODULE.parent):
    if str(_path) not in sys.path:
        sys.path.insert(0, str(_path))

NOW = datetime(2026, 12, 30, 12, 0, 0, tzinfo=timezone.utc)
SALT = "test-salt"
INSTALLATION = "0b6d1c2e-aaaa-bbbb-cccc-0123456789ab"
RAW_KEY = "rk_" + "a1b2c3d4" * 6
# Analytics and session-issued credentials carry the same 24-character
# alphanumeric body as routing keys (internal/auth/id.go), behind "ra_"/"rs_".
RAW_ANALYTICS_KEY = "ra_" + "a1b2c3d4" * 3
RAW_SESSION_KEY = "rs_" + "e5f6a7b8" * 3
RAW_SK = "sk-" + "e5f6a7b8" * 6
BEARER = "Bearer " + "z9y8x7w6" * 5
PROMPT_TEXT = "please repair the failing parser in my private project"
RESPONSE_TEXT = "the parser is fixed and the tests pass"


def telemetry_row(session_id="sess-alpha", ts="2026-12-30T10:00:00Z", **overrides):
    """One synthetic analytics-export row shaped like model_router_request_telemetry."""
    row = {
        "installation_id": INSTALLATION,
        "request_id": "req-" + session_id + "-" + ts,
        "session_id": session_id,
        "timestamp": ts,
        "span_type": "router.upstream",
        "requested_model": "auto",
        "decision_model": "glm-5.4",
        "decision_provider": "zhipu",
        "plan_model": "kimi-k3.1",
        "estimated_input_tokens": 1200,
        "input_tokens": 1100,
        "output_tokens": 250,
        "actual_input_cost_usd": 1500,
        "actual_output_cost_usd": 3000,
        "total_latency_ms": 800,
        "upstream_status_code": 200,
        "upstream_finish_reason": "stop",
        "chosen_score": 0.42,
        "classifier_predicted_label": "coding",
        "tool_use_blocks": 1,
        "capture_mode": "off",
        "failover_used": False,
        "spiral_err_streak": 0,
        "spiral_message_count": 6,
        "spiral_tool_call_count": 2,
        "spiral_errored_results": 0,
        "training_allowed": True,
        "credential_key_prefix": "rk_ab12",
        "credential_key_suffix": "9f3c",
    }
    row.update(overrides)
    return row


def export(rows, **kwargs):
    options = {"salt": SALT, "now": NOW}
    options.update(kwargs)
    return export_training_data.export_rows(rows, **options)


def rendered(rows):
    return "\n".join(json.dumps(row, sort_keys=True) for row in rows)


class PrivacyTest(unittest.TestCase):
    def test_zero_leakage_when_capture_off(self):
        row = telemetry_row(
            prompt_text=PROMPT_TEXT,
            response_text=RESPONSE_TEXT,
            latest_user_text=PROMPT_TEXT,
            messages=[{"role": "user", "content": PROMPT_TEXT}],
            embed_input=PROMPT_TEXT,
            request_body={"authorization": BEARER, "prompt": PROMPT_TEXT},
            api_key=RAW_KEY,
            authorization=BEARER,
        )
        for include_content in (False, True):
            calls, sessions, summary = export([row], include_content=include_content)
            self.assertEqual(len(calls), 1)
            text = rendered(calls) + rendered(sessions) + json.dumps(summary)
            for secret in (
                RAW_KEY, RAW_SK, BEARER, PROMPT_TEXT, RESPONSE_TEXT,
                "sess-alpha", row["request_id"], row["installation_id"],
                "rk_ab12", "9f3c", "Bearer",
            ):
                self.assertNotIn(secret, text)
            self.assertNotIn("prompt_text", calls[0])
            self.assertNotIn("response_text", calls[0])
            self.assertFalse(calls[0]["content_capture"])
            self.assertGreaterEqual(summary["content_fields_dropped"], 2)

    def test_analytics_and_session_keys_never_survive_captured_content(self):
        """``ra_``/``rs_`` credentials are scrubbed like ``rk_`` before export.

        Both share the routing key's 24-character alphanumeric body, which is
        too short for the generic 48-character token detector, so they must be
        matched by prefix in both scrubber lists (CWE-312).
        """
        for raw in (RAW_ANALYTICS_KEY, RAW_SESSION_KEY):
            with self.subTest(prefix=raw[:3]):
                scrubbed, changed = export_training_data.scrub(raw)
                self.assertTrue(changed)
                self.assertNotIn(raw, scrubbed)
                self.assertNotIn(raw[3:], scrubbed)
        dirty = "analytics %s session %s" % (RAW_ANALYTICS_KEY, RAW_SESSION_KEY)
        row = telemetry_row(capture_mode="full", prompt_text=dirty, response_text=dirty)
        calls, sessions, summary = export([row], include_content=True)
        text = rendered(calls) + rendered(sessions) + json.dumps(summary)
        for raw in (RAW_ANALYTICS_KEY, RAW_SESSION_KEY):
            self.assertNotIn(raw, text)
            self.assertNotIn(raw[3:], text)
        # The keys are removed by the prefix rule, so the fields are still
        # exported in redacted form rather than dropped whole.
        self.assertEqual(summary["content_fields_redacted"], 2)
        self.assertEqual(summary["content_fields_dropped"], 0)
        self.assertIn("<api-key>", calls[0]["prompt_text"])

    def test_captured_content_needs_flag_and_opt_in_and_is_scrubbed(self):
        dirty = "use %s and %s with %s to call the api" % (RAW_KEY, RAW_SK, BEARER)
        opted_in = telemetry_row(
            capture_mode="full", prompt_text=dirty, response_text=RESPONSE_TEXT
        )
        opted_out = telemetry_row(
            session_id="sess-beta", prompt_text=dirty, response_text=RESPONSE_TEXT
        )
        calls, _, summary = export(
            [opted_in, opted_out], include_content=True
        )
        by_session = {call["session_hash"]: call for call in calls}
        self.assertEqual(len(by_session), 2)
        included = next(c for c in calls if c["content_capture"])
        excluded = next(c for c in calls if not c["content_capture"])
        self.assertIn("prompt_text", included)
        self.assertIn("response_text", included)
        self.assertEqual(included["response_text"], RESPONSE_TEXT)
        for secret in (RAW_KEY, RAW_SK, "z9y8x7w6"):
            self.assertNotIn(secret, included["prompt_text"])
        self.assertNotIn("prompt_text", excluded)
        self.assertNotIn("response_text", excluded)
        self.assertGreaterEqual(summary["content_fields_redacted"], 1)
        self.assertGreaterEqual(summary["content_fields_dropped"], 2)

        calls, _, _ = export([opted_in], include_content=False)
        self.assertNotIn("prompt_text", calls[0])
        self.assertNotIn("response_text", calls[0])

    def test_content_capture_boolean_true_is_opt_in(self):
        row = telemetry_row(content_capture=True, prompt_text=PROMPT_TEXT)
        calls, _, _ = export([row], include_content=True)
        self.assertTrue(calls[0]["content_capture"])
        self.assertEqual(calls[0]["prompt_text"], PROMPT_TEXT)

    def test_private_key_block_never_survives(self):
        block = (
            "-----BEGIN RSA PRIVATE KEY-----\n"
            "MIIEpAIBAAKCAQEA0123456789abcdef0123456789abcdef\n"
            "-----END RSA PRIVATE KEY-----"
        )
        row = telemetry_row(capture_mode="full", prompt_text="key: " + block)
        calls, _, _ = export([row], include_content=True)
        text = calls[0].get("prompt_text", "")
        self.assertNotIn("BEGIN RSA PRIVATE KEY", text)
        self.assertNotIn("MIIEpAIBAAKCAQEA", text)

    def test_training_not_allowed_rows_are_dropped(self):
        calls, sessions, summary = export([telemetry_row(training_allowed=False)])
        self.assertEqual(calls, [])
        self.assertEqual(sessions, [])
        self.assertEqual(summary["dropped_not_allowed"], 1)

    def test_training_allowed_fails_closed_for_null_or_absent_consent(self):
        """Only an explicit ``training_allowed: true`` opts a row in.

        Legacy rows written before the column existed carry NULL (or no key at
        all); an absent consent must never be read as consent, including for
        content capture.
        """
        def captured_row(**training_allowed: object) -> dict:
            """A content-captured, opted-in row whose consent is set per variant."""
            row = telemetry_row(
                capture_mode="full", prompt_text=PROMPT_TEXT, response_text=RESPONSE_TEXT,
                training_allowed=True,
            )
            if training_allowed:
                row.update(training_allowed)
            else:
                del row["training_allowed"]
            return row

        variants = {
            "NULL": captured_row(training_allowed=None),
            "absent": captured_row(),
        }
        self.assertNotIn("training_allowed", variants["absent"])
        self.assertIn("training_allowed", variants["NULL"])
        for label, row in variants.items():
            with self.subTest(training_allowed=label):
                for include_content in (False, True):
                    calls, sessions, summary = export([row], include_content=include_content)
                    self.assertEqual(calls, [])
                    self.assertEqual(sessions, [])
                    self.assertEqual(summary["input_rows"], 1)
                    self.assertEqual(summary["dropped_not_allowed"], 1)
                    self.assertEqual(summary["exported_calls"], 0)
                    self.assertNotIn(PROMPT_TEXT, rendered(calls) + json.dumps(summary))

    def test_training_allowed_true_still_exports(self):
        calls, _, summary = export([telemetry_row(training_allowed=True)])
        self.assertEqual(len(calls), 1)
        self.assertEqual(summary["dropped_not_allowed"], 0)
        # Only the literal boolean ``true`` is consent: no other value,
        # truthy or falsy ("true", "false", 1, 0, [], {}), opts a row in.
        for value in ("true", "false", 1, 0, "yes", [], {}):
            with self.subTest(training_allowed=value):
                calls, _, summary = export([telemetry_row(training_allowed=value)])
                self.assertEqual(calls, [])
                self.assertEqual(summary["dropped_not_allowed"], 1)


class DeterminismTest(unittest.TestCase):
    def test_export_is_deterministic_and_order_independent(self):
        rows = [
            telemetry_row(session_id="sess-a", ts="2026-12-30T10:00:0%dZ" % i)
            for i in range(4)
        ] + [
            telemetry_row(session_id="sess-b", ts="2026-12-30T11:00:0%dZ" % i)
            for i in range(3)
        ]
        calls_a, sessions_a, summary_a = export(rows)
        calls_b, sessions_b, summary_b = export(rows)
        self.assertEqual(rendered(calls_a), rendered(calls_b))
        self.assertEqual(rendered(sessions_a), rendered(sessions_b))
        self.assertEqual(summary_a, summary_b)
        shuffled = list(rows)
        random.Random(7).shuffle(shuffled)
        calls_c, sessions_c, _ = export(shuffled)
        self.assertEqual(rendered(calls_a), rendered(calls_c))
        self.assertEqual(rendered(sessions_a), rendered(sessions_c))

    def test_session_hash_is_salted_sha256_and_stable(self):
        import hashlib

        calls, _, _ = export([telemetry_row()])
        sid, inst = "sess-alpha", INSTALLATION
        # Length-prefixed compound identity: salt, session, installation.
        expected = hashlib.sha256(
            ("%s|%d:%s|%d:%s" % (SALT, len(sid), sid, len(inst), inst)).encode("utf-8")
        ).hexdigest()
        self.assertEqual(calls[0]["session_hash"], expected)
        # The installation is part of the input, not just the session ID.
        self.assertNotEqual(calls[0]["session_hash"], export_training_data.session_hash(sid, SALT))
        other, _, _ = export([telemetry_row()], salt="other-salt")
        self.assertNotEqual(calls[0]["session_hash"], other[0]["session_hash"])

    def test_same_session_id_across_installations_stays_separate(self):
        """Client session IDs are not globally scoped (CodeRabbit, data integrity).

        Two installations that reuse one ``session_id`` must never merge into
        a single session, and neither may inherit the other's served model as
        its predecessor.
        """
        rows = [
            telemetry_row(
                session_id="shared", installation_id="inst-one", request_id="req-one",
                ts="2026-12-30T10:00:00Z", decision_model="model-one",
            ),
            telemetry_row(
                session_id="shared", installation_id="inst-two", request_id="req-two",
                ts="2026-12-30T10:00:01Z", decision_model="model-two",
            ),
        ]
        for order in (rows, list(reversed(rows))):
            calls, sessions, summary = export(order)
            hashes = {call["session_hash"] for call in calls}
            self.assertEqual(len(hashes), 2)
            self.assertEqual(summary["exported_sessions"], 2)
            self.assertEqual([s["turns"] for s in sessions], [1, 1])
            for call in calls:
                self.assertEqual(call["previous_served_model"], "")
            self.assertEqual(
                {call["served_model"] for call in calls}, {"model-one", "model-two"}
            )
            self.assertNotIn("inst-one", rendered(calls) + rendered(sessions))
            self.assertNotIn("inst-two", rendered(calls) + rendered(sessions))
        self.assertNotEqual(
            export_training_data.session_hash("shared", SALT, "inst-one"),
            export_training_data.session_hash("shared", SALT, "inst-two"),
        )

    def test_session_hash_identity_is_unambiguous(self):
        """No separator inside a raw ID can make two identities collide."""
        # A plain ``salt|installation|session`` join would render both as
        # ``salt|a|b|c``.
        self.assertNotEqual(
            export_training_data.session_hash("a|b", SALT, "c"),
            export_training_data.session_hash("a", SALT, "b|c"),
        )
        self.assertNotEqual(
            export_training_data.session_hash("a|b", SALT),
            export_training_data.session_hash("a", SALT, "b"),
        )
        # A missing installation is its own identity, never an empty string.
        self.assertEqual(
            export_training_data.session_hash("s", SALT, None),
            export_training_data.session_hash("s", SALT),
        )


class StructureTest(unittest.TestCase):
    def test_session_grouping_turn_index_and_previous_model(self):
        rows = [
            telemetry_row(ts="2026-12-30T10:00:02Z", decision_model="glm-5.4"),
            telemetry_row(ts="2026-12-30T10:00:00Z", decision_model="kimi-k3.1"),
            telemetry_row(ts="2026-12-30T10:00:01Z", decision_model="minimax-m4"),
        ]
        calls, sessions, _ = export(rows)
        self.assertEqual([c["turn_index"] for c in calls], [0, 1, 2])
        self.assertEqual([c["served_model"] for c in calls], ["kimi-k3.1", "minimax-m4", "glm-5.4"])
        self.assertEqual(calls[0]["previous_served_model"], "")
        self.assertEqual(calls[1]["previous_served_model"], "kimi-k3.1")
        self.assertEqual(calls[2]["previous_served_model"], "minimax-m4")
        self.assertEqual(len(sessions), 1)
        session = sessions[0]
        self.assertEqual(session["row_type"], "session")
        self.assertEqual(session["turns"], 3)
        self.assertEqual(session["served_models"], ["glm-5.4", "kimi-k3.1", "minimax-m4"])
        self.assertEqual(session["total_input_tokens"], 3300)
        self.assertEqual(session["total_output_tokens"], 750)
        self.assertAlmostEqual(session["total_cost_usd"], 0.0135)
        self.assertEqual(session["first_timestamp"], "2026-12-30T10:00:00Z")
        self.assertEqual(session["last_timestamp"], "2026-12-30T10:00:02Z")

    def test_session_timestamp_bounds_ignore_turn_order(self):
        """``first_timestamp``/``last_timestamp`` are min/max over the calls.

        Explicit ``turn_index`` values order the emitted rows and the
        previous-model chain, but they can disagree with chronological order;
        the time bounds must not inherit that order.
        """
        rows = [
            telemetry_row(request_id="late", ts="2026-12-30T11:00:00Z", decision_model="late-model", turn_index=0),
            telemetry_row(request_id="early", ts="2026-12-30T10:00:00Z", decision_model="early-model", turn_index=1),
        ]
        calls, sessions, _ = export(rows)
        # Turn order (and the chain) still follows turn_index.
        self.assertEqual([c["served_model"] for c in calls], ["late-model", "early-model"])
        self.assertEqual([c["previous_served_model"] for c in calls], ["", "late-model"])
        self.assertEqual(sessions[0]["first_timestamp"], "2026-12-30T10:00:00Z")
        self.assertEqual(sessions[0]["last_timestamp"], "2026-12-30T11:00:00Z")

    def test_session_timestamp_bounds_compare_as_datetimes(self):
        """Bounds are compared chronologically, not as ISO strings.

        ``10:00:00.5Z`` sorts before ``10:00:00Z`` as text (``.`` < ``Z``) but
        is later in time.
        """
        rows = [
            telemetry_row(ts="2026-12-30T10:00:00.500000Z", turn_index=0),
            telemetry_row(ts="2026-12-30T10:00:00Z", turn_index=1),
        ]
        _, sessions, _ = export(rows)
        self.assertEqual(sessions[0]["first_timestamp"], "2026-12-30T10:00:00Z")
        self.assertEqual(sessions[0]["last_timestamp"], "2026-12-30T10:00:00.500000Z")

    def test_explicit_turn_index_is_respected(self):
        calls, _, _ = export([telemetry_row(turn_index=5)])
        self.assertEqual(calls[0]["turn_index"], 5)

    def test_previous_served_model_follows_the_emitted_turn_order(self):
        """``previous_served_model`` must describe the row before it in output order.

        Explicit ``turn_index`` values reorder rows away from timestamp order;
        the chain is then built in that same order, so the first emitted row is
        never attributed a predecessor.
        """
        rows = [
            # Timestamp order is ``first`` -> ``late`` -> ``middle``; explicit
            # ``turn_index`` says ``first`` -> ``middle`` -> ``late``. The two
            # orders disagree, so a chain built before the final sort would
            # attribute the wrong predecessor to the row emitted first.
            telemetry_row(request_id="first", ts="2026-12-30T10:00:00Z", decision_model="first-model", turn_index=0),
            telemetry_row(request_id="late", ts="2026-12-30T10:00:01Z", decision_model="late-model", turn_index=2),
            telemetry_row(request_id="middle", ts="2026-12-30T10:00:05Z", decision_model="middle-model", turn_index=1),
        ]
        calls, _, _ = export(rows)
        self.assertEqual([c["turn_index"] for c in calls], [0, 1, 2])
        self.assertEqual([c["served_model"] for c in calls], ["first-model", "middle-model", "late-model"])
        self.assertEqual(
            [c["previous_served_model"] for c in calls],
            ["", "first-model", "middle-model"],
        )
        # Without explicit turn_index values the chain follows timestamp order.
        implicit = [{k: v for k, v in row.items() if k != "turn_index"} for row in rows]
        calls, _, _ = export(implicit)
        self.assertEqual([c["served_model"] for c in calls], ["first-model", "late-model", "middle-model"])
        self.assertEqual(
            [c["previous_served_model"] for c in calls],
            ["", "first-model", "late-model"],
        )

    def test_routing_and_execution_fields(self):
        calls, _, _ = export([telemetry_row(failover_used=True)])
        call = calls[0]
        self.assertEqual(call["row_type"], "call")
        self.assertEqual(call["requested_model"], "auto")
        self.assertEqual(call["initial_model"], "kimi-k3.1")
        self.assertEqual(call["served_model"], "glm-5.4")
        self.assertEqual(call["provider"], "zhipu")
        self.assertEqual(call["predicted_difficulty"], 0.42)
        self.assertEqual(call["domain"], "coding")
        self.assertEqual(call["estimated_input_tokens"], 1200)
        self.assertTrue(call["has_tools"])
        self.assertFalse(call["has_images"])
        self.assertEqual(call["finish_reason"], "stop")
        self.assertEqual(call["latency_ms"], 800)
        self.assertEqual(call["input_tokens"], 1100)
        self.assertEqual(call["output_tokens"], 250)
        self.assertAlmostEqual(call["cost_usd"], 0.0045)
        self.assertEqual(call["http_status"], 200)
        self.assertEqual(call["fallback_count"], 1)
        self.assertEqual(call["message_count"], 6)
        self.assertEqual(call["tool_call_count"], 2)

    def test_malformed_rows_are_dropped(self):
        rows = [
            telemetry_row(),
            # Explicitly consented so it reaches the shape check being tested.
            {"timestamp": "2026-12-30T10:00:00Z", "training_allowed": True},  # no session id
            telemetry_row(session_id="sess-x", timestamp="not-a-date"),
            "not even an object",
        ]
        calls, _, summary = export(rows)
        self.assertEqual(len(calls), 1)
        self.assertEqual(summary["input_rows"], 4)
        self.assertEqual(summary["dropped_malformed"], 3)
        self.assertEqual(summary["dropped_not_allowed"], 0)

    def test_consent_is_checked_before_shape(self):
        """A row without consent is dropped as not-allowed even if also malformed.

        Consent is the first gate, so no unconsented row is parsed further.
        """
        _, _, summary = export([{"timestamp": "2026-12-30T10:00:00Z"}])
        self.assertEqual(summary["dropped_not_allowed"], 1)
        self.assertEqual(summary["dropped_malformed"], 0)
        self.assertEqual(summary["exported_calls"], 0)


class OutcomeProxyTest(unittest.TestCase):
    def test_flags_retries_and_spiral_signals(self):
        rows = [
            telemetry_row(session_id="s1", ts="2026-12-30T10:00:00Z", upstream_finish_reason="length"),
            telemetry_row(session_id="s2", ts="2026-12-30T10:00:00Z", output_tokens=0),
            telemetry_row(session_id="s3", ts="2026-12-30T10:00:00Z", error_class="upstream_error"),
            telemetry_row(session_id="s4", ts="2026-12-30T10:00:00Z", failover_used=True),
            telemetry_row(
                session_id="s5", ts="2026-12-30T10:00:00Z",
                attempts=[{"attempt_index": 0}, {"attempt_index": 1}, {"attempt_index": 2}],
                spiral_reasons=["repeat_edit"], correction=True,
            ),
        ]
        calls, sessions, summary = export(rows)
        by_session = {c["session_hash"]: c for c in calls}
        hashes = {
            sid: export_training_data.session_hash(sid, SALT, INSTALLATION)
            for sid in ("s1", "s2", "s3", "s4", "s5")
        }
        self.assertTrue(by_session[hashes["s1"]]["truncated"])
        self.assertTrue(by_session[hashes["s2"]]["empty_response"])
        self.assertTrue(by_session[hashes["s3"]]["error_in_200"])
        self.assertEqual(by_session[hashes["s4"]]["fallback_count"], 1)
        self.assertEqual(by_session[hashes["s5"]]["retry_count"], 2)
        self.assertTrue(by_session[hashes["s5"]]["spiral_signal"])
        self.assertTrue(by_session[hashes["s5"]]["correction_signal"])
        self.assertFalse(by_session[hashes["s1"]]["empty_response"])
        self.assertAlmostEqual(summary["empty_rate"], 0.2)
        self.assertAlmostEqual(summary["truncated_rate"], 0.2)
        self.assertAlmostEqual(summary["error_in_200_rate"], 0.2)
        self.assertAlmostEqual(summary["fallback_rate"], 0.2)
        self.assertEqual(len(sessions), 5)
        spiral_session = next(s for s in sessions if s["session_hash"] == hashes["s5"])
        self.assertTrue(spiral_session["spiral_signal"])
        self.assertTrue(spiral_session["correction_signal"])
        self.assertEqual(spiral_session["retry_total"], 2)


class RetentionTest(unittest.TestCase):
    def test_max_age_days_filters_old_rows(self):
        rows = [
            telemetry_row(session_id="fresh", ts="2026-12-29T00:00:00Z"),
            telemetry_row(session_id="stale", ts="2026-12-01T00:00:00Z"),
        ]
        calls, sessions, summary = export(rows, max_age_days=7)
        self.assertEqual(len(calls), 1)
        self.assertEqual(len(sessions), 1)
        self.assertEqual(summary["dropped_expired"], 1)
        self.assertEqual(summary["exported_calls"], 1)
        self.assertEqual(summary["exported_sessions"], 1)
        calls, _, summary = export(rows)
        self.assertEqual(len(calls), 2)
        self.assertEqual(summary["dropped_expired"], 0)

    def test_expired_rows_do_not_count_content_fields(self):
        """Retention runs before the content tallies (CodeRabbit, quick win).

        ``content_fields_included``/``content_fields_redacted`` describe
        exported rows only; an expired captured row must leave both at zero.
        """
        stale = "2026-12-01T00:00:00Z"
        rows = [
            telemetry_row(session_id="clean", ts=stale, capture_mode="full", prompt_text=PROMPT_TEXT, response_text=RESPONSE_TEXT),
            telemetry_row(session_id="dirty", ts=stale, capture_mode="full", prompt_text="key " + RAW_KEY, response_text=RESPONSE_TEXT),
        ]
        calls, sessions, summary = export(rows, max_age_days=7, include_content=True)
        self.assertEqual(calls, [])
        self.assertEqual(sessions, [])
        self.assertEqual(summary["exported_calls"], 0)
        self.assertEqual(summary["dropped_expired"], 2)
        self.assertEqual(summary["content_fields_included"], 0)
        self.assertEqual(summary["content_fields_redacted"], 0)
        self.assertEqual(summary["content_fields_dropped"], 0)
        # The same rows inside the window are tallied as before.
        _, _, summary = export(
            [dict(row, timestamp="2026-12-29T00:00:00Z") for row in rows],
            max_age_days=7, include_content=True,
        )
        self.assertEqual(summary["exported_calls"], 2)
        self.assertEqual(summary["content_fields_included"], 3)
        self.assertEqual(summary["content_fields_redacted"], 1)

    def test_retention_is_checked_before_shape(self):
        """An expired row counts as expired even if it is also malformed."""
        _, _, summary = export(
            [{"timestamp": "2026-12-01T00:00:00Z", "training_allowed": True}],
            max_age_days=7,
        )
        self.assertEqual(summary["dropped_expired"], 1)
        self.assertEqual(summary["dropped_malformed"], 0)


class PipelineCompatibilityTest(unittest.TestCase):
    def test_rows_feed_stage1_and_row_filter(self):
        import stage1
        import row_filter

        rows = [
            telemetry_row(ts="2026-12-30T10:00:00Z", has_images=True),
            telemetry_row(ts="2026-12-30T10:00:01Z", difficulty=0.6, spiral_err_streak=2),
        ]
        calls, _, _ = export(rows)
        first, second = calls
        features = stage1.extract_stage1(first)
        self.assertEqual(features.estimated_input_tokens, 1200)
        self.assertTrue(features.has_tools)
        self.assertTrue(features.has_images)
        self.assertEqual(features.turn_index, 0)
        self.assertEqual(features.consecutive_tool_errors, 0)
        self.assertEqual(first["message_count"], 6)
        self.assertEqual(first["tool_call_count"], 2)
        self.assertFalse(features.session_pinned)
        second_features = stage1.extract_stage1(second)
        self.assertTrue(second_features.session_pinned)
        self.assertEqual(second["consecutive_tool_errors"], 2)
        self.assertTrue(second["spiral_signal"])
        self.assertFalse(row_filter.usable_row(first))
        self.assertEqual(first["label_status"], "unlabelled_needs_judge")
        self.assertTrue(row_filter.usable_row(second))
        self.assertEqual(second["label_status"], "labelled")
        self.assertEqual(second["difficulty"], 0.6)

    def test_stage1_preserves_exported_consecutive_tool_errors(self):
        """Exported rows carry the precomputed streak; no messages to re-derive it.

        ``stage1.extract_stage1`` must read the field instead of recomputing
        from ``conversation_messages`` (which the exporter never emits), or the
        Stage 1 escalation rule is silently disabled on every training row.
        """
        import stage1

        calls, _, _ = export([telemetry_row(spiral_err_streak=3, difficulty=0.9)])
        features = stage1.extract_stage1(calls[0])
        self.assertEqual(calls[0]["consecutive_tool_errors"], 3)
        self.assertNotIn("conversation_messages", calls[0])
        self.assertEqual(features.consecutive_tool_errors, 3)
        rule = stage1.deterministic_rule(calls[0], features)
        self.assertIsNotNone(rule)
        self.assertEqual(rule.target_model, stage1.ESCALATION_MODEL)
        streak_index = stage1.NUMERIC_FEATURE_NAMES.index("consecutive_tool_errors")
        self.assertEqual(features.numeric_features()[streak_index], 3.0)

    def test_labelled_rows_train_with_synthetic_embeddings(self):
        try:
            import numpy as np
            import train_xgboost
        except ImportError:
            self.skipTest("numpy/xgboost not installed")
        calls, _, _ = export([telemetry_row(difficulty=0.6)])
        for call in calls:
            call["embedding"] = np.zeros(512).tolist()
        matrix, targets = train_xgboost.feature_matrix(calls)
        self.assertEqual(matrix.shape, (1, len(train_xgboost.FEATURE_NAMES)))
        self.assertAlmostEqual(float(targets[0]), 0.6)


class CliTest(unittest.TestCase):
    def test_cli_writes_calls_sessions_and_summary(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            source = root / "telemetry.jsonl"
            source.write_text(
                "\n".join(
                    json.dumps(row)
                    for row in (
                        telemetry_row(ts="2026-12-30T10:00:00Z"),
                        telemetry_row(ts="2026-12-30T10:00:01Z"),
                        telemetry_row(session_id="sess-old", ts="2026-11-01T10:00:00Z"),
                    )
                )
                + "\n",
                encoding="utf-8",
            )
            output = root / "calls.jsonl"
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                code = export_training_data.main(
                    [
                        "--input", str(source),
                        "--output", str(output),
                        "--salt", SALT,
                        "--now", "2026-12-30T12:00:00Z",
                        "--max-age-days", "7",
                    ]
                )
            self.assertEqual(code, 0)
            summary = json.loads(stdout.getvalue())
            self.assertEqual(summary["exported_calls"], 2)
            self.assertEqual(summary["exported_sessions"], 1)
            self.assertEqual(summary["dropped_expired"], 1)
            calls = [json.loads(line) for line in output.read_text(encoding="utf-8").splitlines()]
            self.assertEqual(len(calls), 2)
            sessions_path = output.with_name("calls-sessions.jsonl")
            sessions = [
                json.loads(line)
                for line in sessions_path.read_text(encoding="utf-8").splitlines()
            ]
            self.assertEqual(len(sessions), 1)
            self.assertEqual(sessions[0]["turns"], 2)
            summary_path = root / "summary.json"
            with redirect_stdout(io.StringIO()):
                export_training_data.main(
                    [
                        "--input", str(source),
                        "--output", str(output),
                        "--sessions-output", str(root / "sessions.jsonl"),
                        "--summary", str(summary_path),
                        "--salt", SALT,
                        "--now", "2026-12-30T12:00:00Z",
                        "--max-age-days", "7",
                    ]
                )
            self.assertEqual(json.loads(summary_path.read_text(encoding="utf-8")), summary)
            self.assertTrue((root / "sessions.jsonl").exists())


if __name__ == "__main__":
    unittest.main()