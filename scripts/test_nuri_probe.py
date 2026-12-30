"""Offline diagnostics for the nightly probe cycle (#410).

The probe stage is extracted verbatim from deploy/nuri/auto-improve.sh and run
against a synthetic router that models independent bindings, capabilities and
funding lanes. No live curl, provider, credential, state directory or
production host is touched.
"""

from __future__ import annotations

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "deploy/nuri/auto-improve.sh"


def chunk(start: str, end: str) -> str:
    text = SCRIPT.read_text(encoding="utf-8")
    begin = text.index(start)
    return text[begin:text.index(end, begin)]


# The script's shared Python helpers and its field reader, extracted verbatim.
HELPERS = chunk('cat > "$WORK/nuri_auto.py" <<\'PY\'\n', "\nPY\n").split("\n", 1)[1]
FIELD = chunk("field() {\n", "\ntraining_report() {")
PROBE_STAGE = chunk(
    "# --- 1. probe every enabled model, plus every model this loop disabled -------",
    "\n# --- 2. re-measure the pool",
)

# Synthetic curl: reads the probe request, lets the fixture's bindings answer in
# order, records every requested/served identity and returns the HTTP status the
# script reads. A status of 0 is a connection error.
CURL_STUB = """#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
out_path = None
data_path = None
index = 0
while index < len(args):
    if args[index] == "-o" and index + 1 < len(args):
        out_path = args[index + 1]
        index += 2
    elif args[index] == "--data-binary" and index + 1 < len(args):
        raw = args[index + 1]
        data_path = raw[1:] if raw.startswith("@") else raw
        index += 2
    else:
        index += 1

scenario = json.loads(Path(os.environ["PROBE_SCENARIO"]).read_text(encoding="utf-8"))
payload = json.loads(Path(data_path).read_text(encoding="utf-8"))
model = payload.get("model", "")
entry = scenario.get("models", {}).get(model)
attempts = []
served = None
answer = None
status = 0
result = "unknown_model"
if entry is None:
    status = 404
else:
    result = "refused"
    for binding in entry.get("bindings", []):
        code = int(binding.get("status", 0))
        attempts.append({"binding": binding.get("binding"), "status": code})
        status = code
        if code == 200:
            served = binding.get("binding")
            answer = binding.get("answer", "OK")
            result = "served"
            break
    if served is None and status == 0:
        result = "connection_error"

with Path(os.environ["PROBE_LOG"]).open("a", encoding="utf-8") as handle:
    handle.write(json.dumps({
        "requested": model,
        "attempts": attempts,
        "served": served,
        "status": status,
        "result": result,
    }, sort_keys=True) + "\\n")

if out_path:
    if status == 0:
        Path(out_path).unlink(missing_ok=True)
    elif served is not None:
        Path(out_path).write_text(json.dumps({
            "id": "synthetic-1",
            "model": served,
            "choices": [{"message": {"role": "assistant", "content": answer}}],
        }), encoding="utf-8")
    else:
        Path(out_path).write_text(json.dumps({
            "error": {"type": "api_error", "message": "synthetic upstream refusal"},
        }), encoding="utf-8")

print("000 0.000" if status == 0 else "%d 0.001" % status)
"""

POOL_FIELDS = {
    "tier": "balanced",
    "capability": 0.7,
    "input_usd": 1.0,
    "output_usd": 2.0,
    "difficulty_center": 0.5,
    "skills": {"coding": 0.7, "reasoning": 0.7, "tools": 0.7, "general": 0.7},
    "overall_win_rate": 0.7,
}


def pool_entry(provider: str, *, enabled: bool = True, **overrides: object) -> dict:
    return {"enabled": enabled, "provider": provider, **POOL_FIELDS, **overrides}


def binding(name: str, status: int, *, answer: str = "OK", funding: str = "deployment") -> dict:
    return {"binding": name, "status": status, "answer": answer, "funding": funding}


def routed(*bindings: dict) -> dict:
    return {"bindings": list(bindings)}


class ProbeTests(unittest.TestCase):
    def test_payment_challenge_stops_before_retry_or_model_scoring(self):
        script_text = SCRIPT.read_text(encoding="utf-8")
        start = script_text.index('for model in "${PROBE_MODELS[@]}"')
        loop = script_text[start:script_text.index("\ndone\n", start) + 6]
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


class ProbeCycleTests(unittest.TestCase):
    """Run the real probe stage for several nightly rounds against a fixture router."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.config_path = self.root / "config/nuri-models.yaml"
        self.state_path = self.root / "state/auto-improve.json"
        self.config_path.parent.mkdir(parents=True)
        self.state_path.parent.mkdir(parents=True)
        self.rounds = 0

    def set_pool(self, models: dict) -> None:
        self.config_path.write_text(
            yaml.safe_dump({"schema_version": "nuri_live_pool_v1", "models": models}, sort_keys=False),
            encoding="utf-8",
        )

    def set_state(self, state: dict | None = None) -> None:
        payload = state if state is not None else {"models": {}}
        self.state_path.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    def pool(self) -> dict:
        return yaml.safe_load(self.config_path.read_text(encoding="utf-8"))

    def state(self) -> dict:
        return json.loads(self.state_path.read_text(encoding="utf-8"))

    @staticmethod
    def calls_for(calls: list[dict], model: str) -> list[dict]:
        return [call for call in calls if call["requested"] == model]

    def run_round(self, scenario: dict) -> dict:
        self.rounds += 1
        work = self.root / f"work-{self.rounds}"
        work.mkdir()
        (work / "nuri_auto.py").write_text(HELPERS, encoding="utf-8")
        scenario_path = work / "scenario.json"
        scenario_path.write_text(json.dumps(scenario), encoding="utf-8")
        router_log = work / "router.jsonl"
        router_log.write_text("", encoding="utf-8")
        bin_dir = work / "bin"
        bin_dir.mkdir()
        curl = bin_dir / "curl"
        curl.write_text(CURL_STUB, encoding="utf-8")
        curl.chmod(0o755)
        prelude = (
            "set -uo pipefail\n"
            f"ROOT='{self.root}' WORK='{work}' CONFIG='{self.config_path}' STATE='{self.state_path}'\n"
            "BASE_URL=http://example.invalid TOKEN=synthetic PROBE_TIMEOUT=1\n"
            "STATUS=ok PROBE_LINE=skipped POOL_LINE='no change'\n"
            "sleep() { :; }\n"
            "report() { printf '%s\\n' \"$STATUS|$PROBE_LINE|$POOL_LINE\" > \"$WORK/report.txt\"; }\n"
            + FIELD + "\n" + PROBE_STAGE + "\n"
            "printf 'PROBE_LINE=%s\\n' \"$PROBE_LINE\"\n"
            "printf 'POOL_LINE=%s\\n' \"$POOL_LINE\"\n"
        )
        result = subprocess.run(
            ["bash", "-c", prelude],
            env={
                "PATH": f"{bin_dir}:{os.environ['PATH']}",
                "PROBE_SCENARIO": str(scenario_path),
                "PROBE_LOG": str(router_log),
            },
            cwd=self.root,
            capture_output=True,
            text=True,
            timeout=30,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = [json.loads(line) for line in router_log.read_text(encoding="utf-8").splitlines() if line.strip()]
        probe_path = work / "probe.json"
        probe = json.loads(probe_path.read_text(encoding="utf-8")) if probe_path.exists() else {}
        lines = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
        report_path = work / "report.txt"
        return {
            "calls": calls,
            "probe": probe,
            "probe_line": lines.get("PROBE_LINE", ""),
            "pool_line": lines.get("POOL_LINE", ""),
            "report": report_path.read_text(encoding="utf-8").strip() if report_path.exists() else "",
            "config": self.pool(),
            "state": self.state(),
        }

    def test_alternate_binding_answer_keeps_the_model_enabled(self) -> None:
        # Two independent bindings of one model: the primary refuses, the
        # alternate answers. The probe is a model-level request and the router
        # walks both bindings, so no model-wide fail_streak is recorded.
        self.set_pool({"shared-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        scenario = {
            "models": {
                "shared-model": routed(
                    binding("alpha_gateway/talios-2", 429),
                    binding("beta_forge/talios-2", 200),
                ),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            shared = self.calls_for(trace["calls"], "shared-model")
            self.assertTrue(shared, "the probe must request shared-model")
            self.assertEqual(
                {tuple((a["binding"], a["status"]) for a in call["attempts"]) for call in shared},
                {(("alpha_gateway/talios-2", 429), ("beta_forge/talios-2", 200))},
            )
            self.assertEqual({call["served"] for call in shared}, {"beta_forge/talios-2"})
            self.assertEqual({call["status"] for call in shared}, {200})
            model_state = trace["state"]["models"]["shared-model"]
            self.assertEqual(model_state["fail_streak"], 0)
            self.assertEqual(model_state["pass_streak"], round_number)
            self.assertFalse(model_state.get("auto_disabled"))
            self.assertTrue(trace["config"]["models"]["shared-model"]["enabled"])
            self.assertIn("2/2 ok", trace["probe_line"])
            self.assertNotIn("disabled:", trace["pool_line"])

    def test_partial_outage_disables_only_the_failed_model(self) -> None:
        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        scenario = {
            "models": {
                "vision-model": routed(
                    binding("alpha_gateway/vision-1", 503),
                    binding("beta_forge/vision-1", 0),
                ),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            vision_calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual(
                {tuple((a["binding"], a["status"]) for a in call["attempts"]) for call in vision_calls},
                {(("alpha_gateway/vision-1", 503), ("beta_forge/vision-1", 0))},
            )
            self.assertEqual({call["served"] for call in vision_calls}, {None})
            self.assertEqual({call["status"] for call in vision_calls}, {0})
            text_calls = self.calls_for(trace["calls"], "text-model")
            self.assertEqual({call["served"] for call in text_calls}, {"beta_forge/text-1"})
            vision_state = trace["state"]["models"]["vision-model"]
            self.assertEqual(vision_state["fail_streak"], round_number)
            self.assertEqual(vision_state["pass_streak"], 0)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], round_number < 3)
            self.assertEqual(bool(vision_state.get("auto_disabled")), round_number == 3)
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
            self.assertEqual(trace["state"]["models"]["text-model"]["pass_streak"], round_number)
        self.assertIn("disabled: vision-model", trace["pool_line"])
        # Only enablement changes; capability, provider and prices stay untouched.
        vision = trace["config"]["models"]["vision-model"]
        self.assertEqual(vision["provider"], "alpha_gateway")
        self.assertEqual(vision["capability"], 0.7)
        self.assertEqual(vision["input_usd"], 1.0)

    def test_included_plan_429_and_quota_reset_need_three_passes_to_recover(self) -> None:
        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        refused = {
            "models": {
                "vision-model": routed(
                    binding("alpha_gateway/talios-vision", 429, funding="included_plan")
                ),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        recovered = {
            "models": {
                "vision-model": routed(
                    binding("alpha_gateway/talios-vision", 200, funding="included_plan")
                ),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(refused)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["fail_streak"], round_number)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], round_number < 3)
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["status"] for call in calls}, {429})
            self.assertEqual({call["served"] for call in calls}, {None})
            self.assertEqual(
                {tuple(a["binding"] for a in call["attempts"]) for call in calls},
                {("alpha_gateway/talios-vision",)},
            )
        self.assertIn("disabled: vision-model", trace["pool_line"])
        for pass_number in (1, 2, 3):
            trace = self.run_round(recovered)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["pass_streak"], pass_number)
            self.assertEqual(state["fail_streak"], 0)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], pass_number == 3)
            self.assertEqual(bool(state.get("auto_disabled")), pass_number < 3)
            self.assertEqual(state.get("reenabled_at") is not None, pass_number == 3)
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["served"] for call in calls}, {"alpha_gateway/talios-vision"})
            self.assertEqual({call["status"] for call in calls}, {200})
            if pass_number < 3:
                self.assertNotIn("re-enabled", trace["pool_line"])
            else:
                self.assertIn("re-enabled: vision-model", trace["pool_line"])
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
        self.assertEqual(trace["state"]["models"]["text-model"]["pass_streak"], 6)

    def test_connection_error_with_survivor_counts_and_all_down_changes_nothing(self) -> None:
        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        partial = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 0)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(partial)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["fail_streak"], round_number)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], round_number < 3)
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["result"] for call in calls}, {"connection_error"})
            self.assertEqual({call["status"] for call in calls}, {0})
            self.assertEqual({call["served"] for call in calls}, {None})
            self.assertEqual(
                {call["served"] for call in self.calls_for(trace["calls"], "text-model")},
                {"beta_forge/text-1"},
            )
        self.assertIn("disabled: vision-model", trace["pool_line"])

        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        before_state = self.state_path.read_text(encoding="utf-8")
        all_down = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 0)),
                "text-model": routed(binding("beta_forge/text-1", 0)),
            }
        }
        trace = self.run_round(all_down)
        self.assertIn("router unreachable during probes; nothing changed", trace["probe_line"])
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.state_path.read_text(encoding="utf-8"), before_state)
        self.assertEqual(trace["state"]["models"], {})
        every_refused = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 503)),
                "text-model": routed(binding("beta_forge/text-1", 429)),
            }
        }
        trace = self.run_round(every_refused)
        self.assertIn("every probe failed; treated as infrastructure, nothing changed", trace["probe_line"])
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.state_path.read_text(encoding="utf-8"), before_state)
        self.assertEqual(trace["state"]["models"], {})

    def test_stale_discovery_rejection_disables_then_recovery_waits_for_three_passes(self) -> None:
        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        missing = {"models": {"text-model": routed(binding("beta_forge/text-1", 200))}}
        for round_number in (1, 2, 3):
            trace = self.run_round(missing)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["fail_streak"], round_number)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], round_number < 3)
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["result"] for call in calls}, {"unknown_model"})
            self.assertEqual({call["status"] for call in calls}, {404})
            self.assertEqual({call["served"] for call in calls}, {None})
            for call in calls:
                self.assertEqual(call["attempts"], [], "an unknown catalog model is never dispatched")
        self.assertIn("disabled: vision-model", trace["pool_line"])
        refreshed = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 200)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for pass_number in (1, 2, 3):
            trace = self.run_round(refreshed)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["pass_streak"], pass_number)
            self.assertEqual(state["fail_streak"], 0)
            self.assertEqual(trace["config"]["models"]["vision-model"]["enabled"], pass_number == 3)
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["served"] for call in calls}, {"alpha_gateway/vision-1"})

    def test_explicit_operator_disable_is_not_probed_or_reenabled(self) -> None:
        self.set_pool({
            "operator-off-model": pool_entry("alpha_gateway", enabled=False),
            "text-model": pool_entry("beta_forge"),
        })
        self.set_state()
        scenario = {
            "models": {
                "operator-off-model": routed(binding("alpha_gateway/talios-2", 200)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for _ in range(3):
            trace = self.run_round(scenario)
            self.assertEqual(self.calls_for(trace["calls"], "operator-off-model"), [])
            self.assertFalse(trace["config"]["models"]["operator-off-model"]["enabled"])
            self.assertNotIn("operator-off-model", trace["state"]["models"])
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])

    def test_image_capable_route_disabled_by_text_probe_leaves_only_a_text_model(self) -> None:
        import sys

        scorer_dir = str(REPO / "sidecars/nuri-scorer")
        if scorer_dir not in sys.path:
            sys.path.insert(0, scorer_dir)
        from capability_table import load_capability_table

        self.set_pool({"vision-model": pool_entry("alpha_gateway"), "text-model": pool_entry("beta_forge")})
        self.set_state()
        before = load_capability_table(self.config_path)
        self.assertIn("vision-model", before)
        self.assertNotIn("vision-model", before.disabled)
        scenario = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 503)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for _ in range(3):
            trace = self.run_round(scenario)
        self.assertFalse(trace["config"]["models"]["vision-model"]["enabled"])
        self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
        after = load_capability_table(self.config_path)
        self.assertNotIn("vision-model", after)
        self.assertIn("vision-model", after.disabled)
        self.assertIn("text-model", after)
        self.assertEqual(trace["config"]["models"]["vision-model"]["capability"], 0.7)
        self.assertEqual(trace["config"]["models"]["vision-model"]["provider"], "alpha_gateway")

    def test_payment_challenge_aborts_the_probe_cycle_without_writing_state(self) -> None:
        self.set_pool({"blocked-model": pool_entry("beta_forge"), "funded-model": pool_entry("alpha_gateway")})
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        before_state = self.state_path.read_text(encoding="utf-8")
        scenario = {
            "models": {
                "blocked-model": routed(binding("beta_forge/text-1", 402)),
                "funded-model": routed(binding("alpha_gateway/talios-2", 200)),
            }
        }
        trace = self.run_round(scenario)
        self.assertTrue(trace["report"].startswith("aborted|"), trace["report"])
        self.assertIn("402", trace["report"])
        self.assertEqual([call["requested"] for call in trace["calls"]], ["blocked-model"])
        self.assertEqual(trace["config"], yaml.safe_load(before_config))
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.state_path.read_text(encoding="utf-8"), before_state)


if __name__ == "__main__":
    unittest.main()
