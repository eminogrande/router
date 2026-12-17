import pathlib
import sys
import unittest

SIDECAR = pathlib.Path(__file__).resolve().parents[1]
sys.path[:0] = [str(SIDECAR), str(SIDECAR / "training")]

from row_filter import PENDING_STATUSES, usable_row, usable_rows  # noqa: E402


class RowFilterTest(unittest.TestCase):
    def test_pending_label_status_is_skipped(self):
        for status in PENDING_STATUSES:
            row = {"difficulty": 0.5, "label_status": status}
            self.assertFalse(usable_row(row), status)

    def test_pending_difficulty_basis_is_skipped(self):
        row = {"difficulty": 0.5, "difficulty_basis": "pi_archive_neutral_pending_judge"}
        self.assertFalse(usable_row(row))

    def test_labelled_row_is_kept(self):
        row = {"difficulty": 0.8, "difficulty_basis": "session_outcome_proxy"}
        self.assertTrue(usable_row(row))
        self.assertTrue(usable_row({"difficulty": 0.2, "label_status": "judged"}))

    def test_non_mapping_is_skipped(self):
        for value in (None, "row", 7, ["difficulty", 0.5]):
            self.assertFalse(usable_row(value), repr(value))

    def test_usable_rows_drops_only_pending_rows(self):
        kept = [{"difficulty": 0.8}, {"difficulty": 0.2, "label_status": "judged"}]
        dropped = [
            {"difficulty": 0.5, "label_status": "unlabelled_needs_judge"},
            {"difficulty": 0.5, "difficulty_basis": "pi_archive_neutral_pending_judge"},
            None,
        ]
        self.assertEqual(list(usable_rows(dropped + kept)), kept)
        self.assertEqual(list(usable_rows(iter(dropped + kept))), kept)


if __name__ == "__main__":
    unittest.main()
