#!/usr/bin/env python3
"""The scorer's capability-variant contract must stay derived from config.

``config/nuri-lifecycle.json`` is the single source of truth for which model
id suffixes name a capability variant (#351/#352). The scorer reads it at
runtime when the config directory is mounted and otherwise uses the resource
generated from it (``sidecars/nuri-scorer/capability_variants.json``), because
the release image ships no config mount.

These tests enforce that contract in PR CI: the generated resource is current,
it carries exactly the tokens the policy file yields, a drifted or malformed
policy is refused, and the scorer keeps no second hand-written token list.
"""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import generate_scorer_contract as generator  # noqa: E402
import nuri_model_lifecycle as actor  # noqa: E402

REPO = Path(__file__).resolve().parents[1]
POLICY = REPO / actor.POLICY_PATH
CONTRACT = REPO / generator.OUTPUT
SCORER = REPO / "sidecars" / "nuri-scorer" / "scorer.py"


class ScorerContractTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory()
        self.addCleanup(self.work.cleanup)
        self.root = Path(self.work.name)
        (self.root / "config").mkdir(parents=True, exist_ok=True)

    def policy_root(self, document) -> Path:
        (self.root / "config" / "nuri-lifecycle.json").write_text(
            json.dumps(document), encoding="utf-8"
        )
        return self.root

    def test_committed_contract_is_current(self):
        """The strict drift check: the committed resource equals the policy."""
        self.assertEqual(generator.main(["--check", "--root", str(REPO)]), 0)

    def test_contract_carries_exactly_the_policy_tokens(self):
        document = json.loads(CONTRACT.read_text(encoding="utf-8"))
        self.assertEqual(document["schema_version"], generator.SCHEMA)
        self.assertEqual(document["source"], generator.SOURCE)
        self.assertEqual(
            document["capability_variants"], sorted(actor.capability_tokens(actor.POLICY))
        )
        self.assertNotIn("none", document["capability_variants"])
        self.assertNotIn("", document["capability_variants"])

    def test_drift_is_reported(self):
        """A hand-edited resource fails the check."""
        stale = self.root / "stale.json"
        stale.write_text(
            json.dumps(
                {
                    "schema_version": generator.SCHEMA,
                    "source": generator.SOURCE,
                    "capability_variants": ["vision", "smuggled"],
                }
            ),
            encoding="utf-8",
        )
        self.assertNotEqual(
            generator.main(["--check", "--root", str(REPO), "--output", str(stale)]), 0
        )

    def test_malformed_policy_is_refused(self):
        """A policy with null or blank tokens yields no contract at all."""
        for variants in ([None, ""], [""], ["  "], [], "vision"):
            with self.subTest(variants=variants):
                root = self.policy_root(
                    {
                        "schema_version": actor.POLICY_SCHEMA,
                        "skip_providers": [],
                        "curated_providers": [],
                        "capability_variants": variants,
                    }
                )
                output = self.root / "out" / "contract.json"
                self.assertNotEqual(
                    generator.main(["--root", str(root), "--output", str(output)]), 0
                )
                self.assertFalse(output.exists())

    def test_policy_file_is_required(self):
        """Without the policy file there is no contract to derive."""
        output = self.root / "out" / "contract.json"
        self.assertNotEqual(
            generator.main(["--root", str(self.root), "--output", str(output)]), 0
        )
        self.assertFalse(output.exists())

    def test_generated_contract_matches_the_actor_normalisation(self):
        """The generated tokens are the actor's compacted variant tokens."""
        tokens = generator.derive_tokens(REPO)
        self.assertEqual(tokens, sorted(actor.capability_tokens(actor.POLICY)))
        for token in tokens:
            self.assertEqual(token, actor.compact(token))

    def test_scorer_keeps_no_second_token_list(self):
        """The scorer loads the generated contract; it hardcodes no tokens."""
        source = SCORER.read_text(encoding="utf-8")
        self.assertNotIn("_LIFECYCLE_FALLBACK", source)
        self.assertIn("capability_variants.json", source)


if __name__ == "__main__":
    unittest.main()
