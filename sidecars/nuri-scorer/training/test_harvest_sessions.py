import importlib.util
import json
import pathlib
import tempfile
import unittest
from unittest import mock

MODULE = pathlib.Path(__file__).with_name("harvest_sessions.py")
SPEC = importlib.util.spec_from_file_location("harvest_sessions", MODULE)
harvest_sessions = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(harvest_sessions)


def pi_session(session_id, turns, model="test-model", tool_error=False):
    events = [
        {"type": "session", "id": session_id, "timestamp": "2026-01-01T00:00:00Z"},
        {"type": "model_change", "modelId": model, "provider": "test-provider",
         "timestamp": "2026-01-01T00:00:01Z"},
    ]
    for index, text in enumerate(turns):
        events.append({
            "type": "message",
            "timestamp": "2026-01-01T00:0%d:00Z" % (index + 2),
            "message": {"role": "user", "content": [{"type": "text", "text": text}]},
        })
        events.append({
            "type": "message",
            "timestamp": "2026-01-01T00:0%d:30Z" % (index + 2),
            "message": {
                "role": "assistant",
                "model": model,
                "provider": "test-provider",
                "stopReason": "stop",
                "content": [{"type": "text", "text": "done"}],
            },
        })
    if tool_error:
        events.append({
            "type": "message",
            "timestamp": "2026-01-01T00:09:00Z",
            "message": {"role": "toolResult", "isError": True, "content": []},
        })
    return events


class ScrubTest(unittest.TestCase):
    def test_known_secret_shapes_are_removed(self):
        text = (
            "key sk-abcdefghijklmnop and rk_abcdefghijklmnop and nuri_sk_abcdefghijklmnop "
            "and ghp_abcdefghijklmnop and AKIAIOSFODNN7EXAMPLE mail person@example.com "
            "call +1 415 555 0132 home /Users/eminmahrt/code "
            "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk"
        )
        scrubbed, changed = harvest_sessions.scrub(text)
        self.assertTrue(changed)
        for secret in (
            "sk-abcdefghijklmnop", "rk_abcdefghijklmnop", "nuri_sk_abcdefghijklmnop",
            "ghp_abcdefghijklmnop", "AKIAIOSFODNN7EXAMPLE", "person@example.com",
            "415 555 0132", "/Users/eminmahrt", "eyJhbGciOiJIUzI1NiJ9",
        ):
            self.assertNotIn(secret, scrubbed)
        self.assertIn("~", scrubbed)
        self.assertFalse(harvest_sessions.has_unremovable_secret(scrubbed))

    def test_private_key_block_is_removed(self):
        text = "before -----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY----- after"
        scrubbed, changed = harvest_sessions.scrub(text)
        self.assertTrue(changed)
        self.assertNotIn("MIIEow", scrubbed)
        self.assertFalse(harvest_sessions.has_unremovable_secret(scrubbed))

    def test_unknown_credential_shape_is_reported(self):
        self.assertTrue(
            harvest_sessions.has_unremovable_secret("token Xq7Zt0Lm9Pq2Rs5Tv8Wx1Yz3Bc4Df6Gh8Ij0Kl2Mn4Op6Qr8")
        )
        self.assertFalse(harvest_sessions.has_unremovable_secret("a normal sentence about ~/code/router"))
        self.assertFalse(harvest_sessions.has_unremovable_secret("commit " + "a" * 40))


class FinaliseTest(unittest.TestCase):
    def base_record(self, **overrides):
        record = {
            "source_store": "pi",
            "session_id": "s1",
            "prompt": "please refactor the parser and run the tests",
            "model": "test-model",
            "provider": "test-provider",
            "user_turns": 2,
            "user_chars": 400,
            "tool_error_count": 0,
            "tool_call_count": 1,
            "correction_count": 0,
            "upstream_error_count": 0,
            "abandoned": False,
            "derivable": True,
            "end_reason": "",
            "timestamp": "2026-01-01T00:00:00Z",
            "prompt_truncated": False,
        }
        record.update(overrides)
        return record

    def test_row_carries_the_required_fields(self):
        row, status = harvest_sessions.finalise(self.base_record())
        self.assertEqual(status, "ok")
        for field in (
            "prompt", "model", "provider", "tool_error_count", "correction_count",
            "abandoned", "outcome", "source_store", "timestamp",
        ):
            self.assertIn(field, row)
        self.assertEqual(row["outcome"], "good")

    def test_trivial_records_are_dropped(self):
        self.assertEqual(harvest_sessions.finalise(self.base_record(user_turns=1))[1], "trivial")
        self.assertEqual(harvest_sessions.finalise(self.base_record(user_chars=10))[1], "trivial")
        self.assertEqual(harvest_sessions.finalise(self.base_record(prompt="   "))[1], "empty")

    def test_unknown_credential_shape_is_scrubbed_not_written(self):
        record = self.base_record(
            prompt="please use Xq7Zt0Lm9Pq2Rs5Tv8Wx1Yz3Bc4Df6Gh8Ij0Kl2Mn4Op6Qr8 for the deploy step now"
        )
        row, status = harvest_sessions.finalise(record)
        self.assertEqual(status, "ok")
        self.assertNotIn("Xq7Zt0Lm9Pq2Rs5Tv8Wx1Yz3Bc4Df6Gh8Ij0Kl2Mn4Op6Qr8", row["prompt"])
        self.assertIn("<token>", row["prompt"])

    def test_residual_secret_after_scrubbing_drops_the_row(self):
        # Safety net: if scrubbing ever fails to remove a credential shape, the
        # row is dropped and counted instead of written.
        record = self.base_record(prompt="please use Xq7Zt0Lm9Pq2Rs5Tv8Wx1Yz3Bc4Df6Gh8Ij0Kl2Mn4Op6Qr8 now")
        with mock.patch.object(harvest_sessions, "scrub", lambda text: (text, False)):
            self.assertEqual(harvest_sessions.finalise(record)[1], "secret")

    def test_outcome_signals(self):
        self.assertEqual(harvest_sessions.classify(self.base_record(tool_error_count=2))[0], "bad")
        # Two errors across 200 tool-calling turns is normal work, not a failure.
        self.assertEqual(
            harvest_sessions.classify(self.base_record(tool_error_count=2, tool_call_count=200))[0], "good"
        )
        self.assertEqual(harvest_sessions.classify(self.base_record(correction_count=1))[0], "bad")
        self.assertEqual(harvest_sessions.classify(self.base_record(abandoned=True))[0], "bad")
        self.assertEqual(harvest_sessions.classify(self.base_record(derivable=False))[0], "unknown")

    def test_correction_regex_ignores_ordinary_task_text(self):
        for text in (
            "actually I wanted to fix that into the article template",
            "the pipe is the wrong size, please size it correctly",
            "don't do that anymore is one of the reverse signals",
        ):
            self.assertIsNone(harvest_sessions.CORRECTION.search(text), text)
        for text in ("no, that is wrong, try again", "still broken after the last run", "you broke the build"):
            self.assertIsNotNone(harvest_sessions.CORRECTION.search(text), text)


class HarvestTest(unittest.TestCase):
    def test_pi_store_is_normalised_deduped_and_scrubbed(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            long_prompt = (
                "please refactor the parser module in the router sidecar and then run the focused unit tests "
                "so we can see whether the normalisation still behaves the way the callers expect"
            )
            second = (
                "no, that is wrong, try again and keep the public interface stable because three other "
                "packages depend on the current signature and the release goes out tomorrow morning"
            )
            (root / "one.jsonl").write_text(
                "\n".join(json.dumps(event) for event in pi_session("one", [long_prompt, second])),
                encoding="utf-8",
            )
            # Same first prompt in another file: must be dropped as a duplicate.
            (root / "two.jsonl").write_text(
                "\n".join(json.dumps(event) for event in pi_session("two", [
                    long_prompt,
                    "and also update the docs afterwards so the next person can follow the same steps "
                    "without reading the whole diff first",
                ])),
                encoding="utf-8",
            )
            # Single user turn: trivial.
            (root / "three.jsonl").write_text(
                "\n".join(json.dumps(event) for event in pi_session("three", [long_prompt])),
                encoding="utf-8",
            )
            # Secret in the prompt: must be scrubbed, not written.
            secret_turn = (
                "here is my key sk-abcdefghijklmnop please use it for the deploy step and then report back "
                "with the test output so I can paste it into the release notes before the deadline"
            )
            (root / "four.jsonl").write_text(
                "\n".join(json.dumps(event) for event in pi_session("four", [secret_turn, second], tool_error=True)),
                encoding="utf-8",
            )
            rows, stats = harvest_sessions.harvest(["pi"], paths={"pi": root})

        self.assertEqual(len(rows), 2)
        self.assertEqual(stats["pi"]["scanned"], 4)
        self.assertEqual(stats["pi"]["duplicate"], 1)
        self.assertEqual(stats["pi"]["trivial"], 1)
        self.assertEqual(stats["pi"]["scrubbed"], 1)
        self.assertEqual(stats["pi"]["secret"], 0)
        written = {row["source_store"] for row in rows}
        self.assertEqual(written, {"pi"})
        self.assertTrue(any("sk-abcdefghijklmnop" not in row["prompt"] for row in rows))
        self.assertIn("bad", {row["outcome"] for row in rows})


if __name__ == "__main__":
    unittest.main()
