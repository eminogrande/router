import importlib.util
import pathlib
import tempfile
import unittest

MODULE = pathlib.Path(__file__).with_name("collect_labels.py")
SPEC = importlib.util.spec_from_file_location("collect_labels", MODULE)
collect_labels = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(collect_labels)


class CollectLabelsTest(unittest.TestCase):
    def test_difficulty_mapping_is_monotonic(self):
        easy, _ = collect_labels.prompt_difficulty([("cheap", "pass", "fast")])
        hard, _ = collect_labels.prompt_difficulty(
            [("cheap", "fail", "fast"), ("strong", "pass", "strong")]
        )
        unsolved, _ = collect_labels.prompt_difficulty([("strong", "fail", "strong")])
        self.assertLess(easy, hard)
        self.assertLess(hard, unsolved)

    def test_existing_row_ids_prevents_duplicate_append(self):
        with tempfile.TemporaryDirectory() as directory:
            labelled = pathlib.Path(directory)
            row = {
                "row_id": "stable-digest",
                "source": "real_work",
                "prompt": "test prompt",
                "model": "model",
                "outcome": "pass",
            }
            path = labelled / "real_work.jsonl"
            self.assertEqual(collect_labels.append_rows(path, [row]), 1)
            seen = collect_labels.existing_row_ids(labelled)
            self.assertIn("stable-digest", seen)
            fresh = [candidate for candidate in [row] if candidate["row_id"] not in seen]
            self.assertEqual(fresh, [])
            self.assertEqual(len(path.read_text(encoding="utf-8").splitlines()), 1)

    def test_capture_off_never_samples_prompt_text(self):
        original_capture = collect_labels.capture_is_full
        original_sample = collect_labels.sample_turns
        called = False

        def fail_sample(*_args, **_kwargs):
            nonlocal called
            called = True
            raise AssertionError("prompt query must not run")

        collect_labels.capture_is_full = lambda _container: False
        collect_labels.sample_turns = fail_sample
        try:
            with tempfile.TemporaryDirectory() as directory:
                args = type(
                    "Args",
                    (),
                    {
                        "force_production": True,
                        "pg_container": "postgres",
                        "sample": 200,
                    },
                )()
                result = collect_labels.collect_production(
                    args,
                    embedder=None,
                    seen={},
                    labelled=pathlib.Path(directory),
                    state_path=pathlib.Path(directory) / "state.json",
                )
            self.assertEqual(result["new"], 0)
            self.assertIn("capture is off", result["note"])
            self.assertFalse(called)
        finally:
            collect_labels.capture_is_full = original_capture
            collect_labels.sample_turns = original_sample

    def test_router_aliases_cover_current_and_historical_auto_names(self):
        pool = {"vendor/model-a": {"difficulty_center": 0.5}}
        for alias in ("402-router/auto", "x402-router/auto", "weave-auto", "weave/auto", "auto", ""):
            self.assertEqual(collect_labels.normalize_model(alias, pool), ("", None), alias)
        self.assertEqual(
            collect_labels.models_of({"routed_models": ["402-router/auto", "vendor/model-a", "402-router/auto"]}),
            ["vendor/model-a"],
        )


if __name__ == "__main__":
    unittest.main()
