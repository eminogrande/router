#!/usr/bin/env python3
"""Regression tests for the authoritative recurring-chores document."""

from __future__ import annotations

import json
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

    def test_chores_pi_auto_entry_advertises_image_input(self) -> None:
        """pi drops image blocks unless the advertised Auto entry lists "image".

        A text-only Auto hides every media turn from the router's has_images
        path, so the client replaces the image with an omission placeholder and
        the scorer never gets to pick an image-capable model. (router #640)
        """
        section = self.text.split("### Pi configuration for chores", 1)[1]
        block = re.search(r"```json\n(.*?)\n```", section, re.DOTALL)
        self.assertIsNotNone(block, "the chores Pi models.json example must stay a json block")
        config = json.loads(block.group(1))
        autos = [
            model
            for provider in config["providers"].values()
            for model in provider["models"]
            if model["id"] == "auto"
        ]
        self.assertTrue(autos, "the chores Pi config must still offer auto")
        for model in autos:
            self.assertIn("image", model["input"], "chores Auto must accept images")
            self.assertIn("text", model["input"], "chores Auto must still accept text")


if __name__ == "__main__":
    unittest.main()
