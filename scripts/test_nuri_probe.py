"""Run only the nightly probe loop, offline, with synthetic status codes."""

import os
import subprocess
import tempfile
import unittest
from pathlib import Path


class ProbeTests(unittest.TestCase):
    def test_payment_challenge_stops_before_retry_or_model_scoring(self):
        script = (Path(__file__).resolve().parents[1] / "deploy/nuri/auto-improve.sh").read_text()
        start = script.index('for model in "${PROBE_MODELS[@]}"')
        loop = script[start:script.index("\ndone\n", start) + 6]
        harness = """
set -uo pipefail
PROBE_MODELS=(funded blocked untouched)
BASE_URL=http://example.invalid TOKEN=synthetic PROBE_TIMEOUT=1 index=0
curl() { echo "$model" >> "$WORK/calls"; if [ "$model" = funded ]; then echo 200; else echo 402; fi; }
sleep() { :; }
report() { echo "$STATUS: $PROBE_LINE"; }
"""
        with tempfile.TemporaryDirectory() as work:
            result = subprocess.run(
                ["bash", "-c", harness + loop + 'echo "scoring"'],
                env={"PATH": os.environ["PATH"], "WORK": work},
                capture_output=True, text=True, check=True, timeout=10,
            )
            self.assertEqual((Path(work) / "calls").read_text().splitlines(), ["funded", "blocked"])
            self.assertIn("402", result.stdout)
            self.assertNotIn("scoring", result.stdout)
            self.assertNotIn("synthetic", result.stdout + result.stderr)
