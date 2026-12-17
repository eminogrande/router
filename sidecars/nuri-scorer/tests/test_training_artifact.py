import json
import pathlib
import sys
import tempfile
import unittest

SIDECAR = pathlib.Path(__file__).resolve().parents[1]
sys.path[:0] = [str(SIDECAR), str(SIDECAR / "training")]

import train_xgboost as training  # noqa: E402
from artifacts import load_artifact  # noqa: E402
from stage1 import FEATURE_NAMES  # noqa: E402


class TrainingArtifactTest(unittest.TestCase):
    def test_training_needs_no_sklearn_and_round_trips(self):
        rows = training.bootstrap_examples(24)
        matrix, targets = training.feature_matrix(rows)
        model = training.train(matrix, targets)
        self.assertEqual(model.num_features(), len(FEATURE_NAMES))
        with tempfile.TemporaryDirectory() as directory:
            training.write_artifact(
                model, output_root=directory, version="v9.9.9", training_rows=len(rows), bootstrap=True
            )
            artifact = load_artifact(directory, "v9.9.9")
            self.assertEqual(artifact.artifact_id, "v9.9.9")
            predictions = artifact.model.inplace_predict(matrix)
            self.assertEqual(len(predictions), len(rows))
            self.assertTrue(all(0.0 <= float(value) <= 1.0 for value in predictions))

    def test_iter_jsonl_matches_read_jsonl(self):
        rows = training.bootstrap_examples(12)
        with tempfile.TemporaryDirectory() as directory:
            path = pathlib.Path(directory) / "rows.jsonl"
            path.write_text(
                "".join(json.dumps(row) + "\n" for row in rows) + "\n", encoding="utf-8"
            )
            self.assertEqual(list(training.iter_jsonl(path)), training.read_jsonl(path))
            self.assertEqual(
                list(training.iter_jsonl(path))[:2], training.read_jsonl(path)[:2]
            )


if __name__ == "__main__":
    unittest.main()
