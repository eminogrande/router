from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import maintenance  # noqa: E402


class MaintenanceTests(unittest.TestCase):
    def test_checklist_uses_only_enabled_entries_and_counts_zero_as_measured(self):
        bench = maintenance.bench
        config = {"models": {
            bench.DEFAULT_JUDGE_MODELS[0]: {"skills": {"tools": 0.0}},
            bench.DEFAULT_JUDGE_MODELS[1]: {"enabled": False, "skills": {"coding": 0.9}},
            "new": {},
        }}
        prompts = bench.load_prompts(bench.DEFAULT_PROMPTS)
        weekly = maintenance.checklist(config, prompts, monthly=False)
        self.assertIn("| tools | 1/2 |", weekly)
        self.assertIn("| coding | 0/2 |", weekly)
        self.assertIn("exact ID: 1/3", weekly)
        self.assertIn("360 calls", weekly)
        self.assertNotIn("held-out agent tasks", weekly)
        self.assertIn("held-out agent tasks", maintenance.checklist(config, prompts, monthly=True))
