import importlib.util
import pathlib
import tempfile
import unittest

MODULE = pathlib.Path(__file__).with_name("session_labels.py")
SPEC = importlib.util.spec_from_file_location("session_labels", MODULE)
session_labels = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(session_labels)


def candidate(**overrides):
    row = {
        "source": session_labels.SOURCE_PI,
        "session_id": "session-1",
        "prompt": "Implement the requested change and run the focused test.",
        "user_prompts": ["Implement the requested change and run the focused test."],
        "routed_models": ["open/model"],
        "turn_features": [{"model": "open/model"}],
        "tool_error_count": 0,
        "max_consecutive_tool_errors": 0,
        "upstream_error_count": 0,
        "refusal_count": 0,
        "model_switch_after_failure": False,
        "abandoned": False,
        "finished": True,
        "tool_call_count": 1,
    }
    row.update(overrides)
    return session_labels.finish_candidate(row)


class SessionLabelsTest(unittest.TestCase):
    def test_outcome_uses_real_failure_signals(self):
        good = candidate()
        self.assertEqual(good["outcome"], "good")
        self.assertEqual(good["failure_modes"], [])

        loop = candidate(tool_error_count=3, max_consecutive_tool_errors=3)
        self.assertEqual(loop["outcome"], "bad")
        self.assertIn("repeated_tool_errors", loop["failure_modes"])

        corrected = candidate(user_prompts=["Implement the change.", "No, that is wrong. Try again."])
        self.assertEqual(corrected["outcome"], "bad")
        self.assertIn("user_correction", corrected["failure_modes"])

        abandoned = candidate(abandoned=True)
        self.assertEqual(abandoned["outcome"], "bad")
        self.assertIn("abandoned_mid_task", abandoned["failure_modes"])

    def test_row_id_is_stable_per_session(self):
        first = candidate()
        second = candidate(turn_features=[{"model": "open/model"}, {"model": "open/model"}])
        self.assertEqual(first["row_id"], second["row_id"])
        self.assertEqual(first["session_hash"], second["session_hash"])

    def test_report_redacts_private_content(self):
        row = candidate(prompt="Email me at person@example.com from /Users/person/private with nuri_sk_1234567890abcdef")
        row["outcome"] = "bad"
        row["failure_modes"] = ["explicit_complaint"]
        with tempfile.TemporaryDirectory() as directory:
            path = pathlib.Path(directory) / "behaviour.md"
            session_labels.write_report(path, [row])
            report = path.read_text(encoding="utf-8")
        self.assertNotIn("person@example.com", report)
        self.assertNotIn("/Users/person", report)
        self.assertNotIn("nuri_sk_1234567890abcdef", report)
        self.assertIn("<email>", report)


if __name__ == "__main__":
    unittest.main()
