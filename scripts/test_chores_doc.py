#!/usr/bin/env python3
"""Regression tests for the authoritative recurring-chores document."""

from __future__ import annotations

import re
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
CHORES = REPO / "docs" / "CHORES.md"


class ChoresDocumentTests(unittest.TestCase):
    def setUp(self) -> None:
        self.text = CHORES.read_text(encoding="utf-8")

    def test_all_required_chore_prompts_are_present_and_closed(self) -> None:
        opened = re.findall(r"<!-- prompt:([a-z0-9_-]+) -->", self.text)
        closed = re.findall(r"<!-- /prompt:([a-z0-9_-]+) -->", self.text)
        self.assertEqual(opened, closed)
        self.assertEqual(len(opened), len(set(opened)))
        self.assertTrue(
            {
                "_common",
                "error-digest",
                "credit-watch",
                "pool-measure",
                "retrain",
                "latency-budget",
                "upstream-sync",
                "pr-watch",
                "session-forensics",
                "ab",
                "hygiene",
                "weekly-summary",
                "changelog",
                "readme-status",
                "release",
                "deploy",
            }.issubset(opened)
        )

    def test_cron_references_only_documented_prompts(self) -> None:
        prompt_ids = set(re.findall(r"<!-- prompt:([a-z0-9_-]+) -->", self.text))
        cron = re.search(
            r"<!-- cron:nuri-chores -->\n(.*?)\n<!-- /cron:nuri-chores -->",
            self.text,
            re.DOTALL,
        )
        self.assertIsNotNone(cron)
        referenced = set(re.findall(r"@/opt/nuri-chores/prompts/([a-z0-9_-]+)\.md", cron.group(1)))
        self.assertIn("_common", referenced)
        self.assertTrue(referenced.issubset(prompt_ids))

    def test_hosted_weave_delegation_is_bounded_and_observational(self) -> None:
        section = self.text.split("## Delegating work to the hosted Weave box", 1)[1]
        self.assertIn("ssh code.emin.de", section)
        self.assertIn("docker exec weave-ab-box", section)
        self.assertIn("flock -n /var/lock/weave-ab-box.lock", section)
        self.assertIn("Never train on their outputs", section)


if __name__ == "__main__":
    unittest.main()
