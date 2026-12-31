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
import types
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

# The script's shared Python helpers, loaded once as a module so tests can ask
# the guard directly what the shipped pool's classes are.
def _helpers():
    namespace: dict = {}
    exec(compile(HELPERS, "nuri_auto.py", "exec"), namespace)  # noqa: S102 - the code under test
    return types.SimpleNamespace(**namespace)


HELPERS_NS = _helpers()


def na_last_route_classes(config: dict, model: str) -> list:
    return HELPERS_NS.last_route_classes(config, model)


def helper_confirmed_classes(entry: dict) -> set:
    return HELPERS_NS.confirmed_classes(entry)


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
counter_path = Path(os.environ["PROBE_LOG"] + ".counts")
counts = json.loads(counter_path.read_text(encoding="utf-8")) if counter_path.exists() else {}
call_index = int(counts.get(model, 0)) + 1
counts[model] = call_index
counter_path.write_text(json.dumps(counts), encoding="utf-8")
attempts = []
served = None
served_funding = None
answer = None
status = 0
result = "unknown_model"
if entry is None:
    status = 404
else:
    result = "refused"
    for binding in entry.get("bindings", []):
        statuses = binding.get("statuses")
        if isinstance(statuses, list) and statuses:
            code = int(statuses[min(call_index - 1, len(statuses) - 1)])
        else:
            code = int(binding.get("status", 0))
        attempts.append({
            "binding": binding.get("binding"),
            "status": code,
            "funding": binding.get("funding", "deployment"),
        })
        status = code
        if code == 200:
            served = binding.get("binding")
            served_funding = binding.get("funding", "deployment")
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
        "served_funding": served_funding,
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


# A pool entry with text skills only: its skills carry no `tools` domain, so
# nothing in the entry hints at tool use; the tools class can only come from
# an explicit `capabilities` declaration.
TEXT_ONLY_SKILLS = {
    "coding": 0.7,
    "reasoning": 0.7,
    "general": 0.7,
    "overall_win_rate": 0.7,
}


class CapabilityClassTests(unittest.TestCase):
    """The probe's capability classes come from pool metadata, never model IDs."""

    @classmethod
    def setUpClass(cls) -> None:
        namespace: dict = {}
        exec(compile(HELPERS, "nuri_auto.py", "exec"), namespace)
        cls.na = namespace

    def classes(self, entry: dict) -> set:
        return set(self.na["capability_classes"](entry))

    def test_declared_classes_are_read_from_the_entry(self) -> None:
        self.assertEqual(self.classes({"capabilities": ["text"]}), {"text"})
        self.assertEqual(
            self.classes({"capabilities": ["text", "vision", "tools"]}),
            {"text", "image", "tools"},
        )
        self.assertEqual(
            self.classes({"input_capabilities": ["TEXT", "Multi-Modal", "tool_use"]}),
            {"text", "image", "tools"},
        )

    def test_explicit_tools_token_confirms_tools_coverage(self) -> None:
        # Only a `tools` token on a well-formed list declares the tools class.
        self.assertEqual(
            self.classes({"capabilities": ["text", "tools"]}), {"text", "tools"}
        )
        self.assertEqual(
            self.classes({"input_capabilities": ["TEXT", "function_calling"]}),
            {"text", "tools"},
        )

    def test_numeric_tool_skill_never_confirms_tools_coverage(self) -> None:
        # #583: `skills.tools` is a quality score the scorer reads for
        # escalation. It is not a declaration, so no value of it (high, zero,
        # false, null, negative) adds the tools class to a text-only list, and
        # on its own it leaves the entry unknown, serving every class.
        for skills in (
            {"tools": 0.4},
            {"tools": 0.95},
            {"tools": 0.0},
            {"tools": False},
            {"tools": None},
            {"tools": -1},
            TEXT_ONLY_SKILLS,
        ):
            with self.subTest(skills=skills):
                self.assertEqual(self.classes({"capabilities": ["text"], "skills": skills}), {"text"})
                self.assertEqual(self.classes({"skills": skills}), {"text", "tools", "image"})
        self.assertEqual(
            helper_confirmed_classes({"capabilities": ["text"], "skills": {"tools": 0.95}}),
            {"text"},
        )

    def test_unknown_or_malformed_declarations_fail_closed_to_every_class(self) -> None:
        # Independent of the default pool fixture: an entry with no usable list
        # is unknown whatever its skills say, with or without a tool score.
        every = {"text", "tools", "image"}
        for skills in (TEXT_ONLY_SKILLS, {"tools": 0.95}, {}):
            with self.subTest(skills=skills):
                self.assertEqual(self.classes({"skills": skills}), every)
                self.assertEqual(
                    self.classes(pool_entry("alpha_gateway", skills=skills)), every
                )
                self.assertEqual(self.classes({"capabilities": ["text", "quantum"], "skills": skills}), every)
                self.assertEqual(self.classes({"capabilities": "text", "skills": skills}), every)
                self.assertEqual(self.classes({"capabilities": [], "skills": skills}), every)
                self.assertEqual(self.classes({"capabilities": ["text", ""], "skills": skills}), every)
        self.assertEqual(self.classes(pool_entry("alpha_gateway")), every)

    def test_last_route_classes_lists_classes_with_no_other_enabled_route(self) -> None:
        config = {
            "models": {
                "vision-model": pool_entry("alpha_gateway", capabilities=["text", "image"]),
                "text-model": pool_entry("beta_forge", capabilities=["text"]),
                "off-model": pool_entry(
                    "gamma_gateway", enabled=False, capabilities=["text", "image"]
                ),
            }
        }
        self.assertEqual(self.na["last_route_classes"](config, "vision-model"), ["image"])
        self.assertEqual(self.na["last_route_classes"](config, "text-model"), [])

    def test_last_route_classes_is_empty_when_a_peer_shares_every_class(self) -> None:
        config = {
            "models": {
                "vision-a": pool_entry("alpha_gateway", capabilities=["text", "image"]),
                "vision-b": pool_entry("beta_forge", capabilities=["text", "image"]),
            }
        }
        self.assertEqual(self.na["last_route_classes"](config, "vision-a"), [])

    def test_last_route_classes_ignores_peers_with_unknown_capabilities(self) -> None:
        # An undeclared peer is unknown, and unknown confirms nothing: a text
        # probe passing there says nothing about image input or tool use.
        config = {"models": {
            "vision-model": pool_entry(
                "alpha_gateway", capabilities=["text", "image"], skills=TEXT_ONLY_SKILLS
            ),
            "u1": pool_entry("beta_forge", skills=TEXT_ONLY_SKILLS),
            "u2": pool_entry("gamma_gateway", skills=TEXT_ONLY_SKILLS),
            "u3": pool_entry("delta_forge", skills=TEXT_ONLY_SKILLS),
        }}
        self.assertEqual(
            self.na["last_route_classes"](config, "vision-model"), ["image", "text"]
        )

    def test_last_route_classes_requires_confirmed_peer_coverage(self) -> None:
        # A declared text-only peer with a zero tool skill does not cover tools.
        config = {"models": {
            "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
            "peer": pool_entry("beta_forge", capabilities=["text"], skills={"tools": 0.0}),
        }}
        self.assertEqual(self.na["last_route_classes"](config, "tool-model"), ["tools"])
        # A malformed peer declaration covers nothing either, whatever its
        # `skills.tools` score.
        config["models"]["peer"] = pool_entry(
            "beta_forge", capabilities="text, tools", skills={"tools": 0.95}
        )
        self.assertEqual(
            self.na["last_route_classes"](config, "tool-model"), ["text", "tools"]
        )

    def test_undeclared_pool_keeps_every_failing_route(self) -> None:
        # Today's pool: every entry undeclared. Each one serves every class and
        # no peer confirms any, so nothing is ever the redundant route.
        config = {"models": {
            "a": pool_entry("alpha_gateway", skills=TEXT_ONLY_SKILLS),
            "b": pool_entry("beta_forge", skills=TEXT_ONLY_SKILLS),
        }}
        self.assertEqual(self.na["last_route_classes"](config, "a"), ["image", "text", "tools"])

    def test_numeric_tool_skill_peer_cannot_stand_in_for_tools_coverage(self) -> None:
        # #583: a text-only peer with a high numeric `skills.tools` does not
        # cover tools, so the last declared tools route stays last; only an
        # explicit tools token on the peer's list frees it.
        config = {"models": {
            "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
            "peer": pool_entry("beta_forge", capabilities=["text"], skills={"tools": 0.95}),
        }}
        self.assertEqual(self.na["last_route_classes"](config, "tool-model"), ["tools"])
        # The pool's default tool score on the peer changes nothing.
        config["models"]["peer"] = pool_entry("beta_forge", capabilities=["text"])
        self.assertEqual(self.na["last_route_classes"](config, "tool-model"), ["tools"])
        config["models"]["peer"] = pool_entry(
            "beta_forge", capabilities=["text", "tools"], skills=TEXT_ONLY_SKILLS
        )
        self.assertEqual(self.na["last_route_classes"](config, "tool-model"), [])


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
        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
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

    def test_included_plan_429_is_a_funding_signal_not_a_failure(self) -> None:
        # An included-plan 429 is the plan/funding signal owned by #379, not a
        # provider or transport failure. It must not increment fail_streak or
        # disable the route (#410); the model stays enabled and, once the plan
        # answers again, passes accrue normally.
        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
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
        for _ in (1, 2, 3, 4):
            trace = self.run_round(refused)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state.get("fail_streak", 0), 0)
            self.assertEqual(state.get("pass_streak", 0), 0)
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            self.assertFalse(state.get("auto_disabled"))
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["status"] for call in calls}, {429})
            self.assertEqual({call["served"] for call in calls}, {None})
            self.assertEqual({call["served_funding"] for call in calls}, {None})
            self.assertEqual(
                {tuple(a["binding"] for a in call["attempts"]) for call in calls},
                {("alpha_gateway/talios-vision",)},
            )
            self.assertEqual(
                {a["funding"] for call in calls for a in call["attempts"]},
                {"included_plan"},
            )
            self.assertNotIn("disabled:", trace["pool_line"])
            # A rate-limited round writes no pool change at all.
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
            self.assertIn("vision-model", trace["probe"]["rate_limited"])
        self.assertIn("vision-model", trace["probe"]["rate_limited"])
        self.assertIn("429", trace["probe_line"])
        for pass_number in (1, 2):
            trace = self.run_round(recovered)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["pass_streak"], pass_number)
            self.assertEqual(state["fail_streak"], 0)
            # Never disabled, so there is nothing to re-enable.
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            self.assertFalse(state.get("auto_disabled"))
            self.assertNotIn("re-enabled", trace["pool_line"])
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["served"] for call in calls}, {"alpha_gateway/talios-vision"})
            self.assertEqual({call["status"] for call in calls}, {200})
            self.assertEqual({call["served_funding"] for call in calls}, {"included_plan"})
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
        self.assertEqual(trace["state"]["models"]["text-model"]["pass_streak"], 6)

    def test_connection_error_with_survivor_counts_and_all_down_changes_nothing(self) -> None:
        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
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

        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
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

    def test_all_rate_limited_cycle_reports_classifications_without_writing(self) -> None:
        # Every probe 429: the every-probe-failed guard fires and writes nothing,
        # but the infrastructure report still classifies the refusals (#410).
        self.set_pool({
            "plan-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "peer-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        before_state = self.state_path.read_text(encoding="utf-8")
        scenario = {"models": {
            "plan-model": routed(binding("alpha_gateway/plan", 429, funding="included_plan")),
            "peer-model": routed(binding("beta_forge/peer", 429, funding="included_plan")),
        }}
        trace = self.run_round(scenario)
        self.assertIn(
            "every probe failed; treated as infrastructure, nothing changed",
            trace["probe_line"],
        )
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.state_path.read_text(encoding="utf-8"), before_state)
        self.assertEqual(trace["state"]["models"], {})
        self.assertEqual(trace["probe"]["disabled"], [])
        self.assertEqual(trace["probe"]["reenabled"], [])
        self.assertEqual(trace["probe"]["rejected"], [])
        self.assertEqual(sorted(trace["probe"]["rate_limited"]), ["peer-model", "plan-model"])
        self.assertIn("rate-limited (funding signal, not counted)", trace["probe_line"])
        self.assertIn("plan-model(429)", trace["probe_line"])
        self.assertIn("peer-model(429)", trace["probe_line"])
        self.assertNotIn("disabled:", trace["pool_line"])

    def test_mixed_rejected_and_rate_limited_cycle_reports_classifications_without_writing(self) -> None:
        # A stale-discovery 404 plus a plan 429 and nothing else: the guard fires,
        # writes nothing, and still reports both classifications (#410).
        self.set_pool({
            "stale-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "plan-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        before_state = self.state_path.read_text(encoding="utf-8")
        scenario = {"models": {
            # stale-model is absent from the router catalog: 404 before dispatch.
            "plan-model": routed(binding("beta_forge/plan", 429, funding="included_plan")),
        }}
        trace = self.run_round(scenario)
        self.assertIn(
            "every probe failed; treated as infrastructure, nothing changed",
            trace["probe_line"],
        )
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.state_path.read_text(encoding="utf-8"), before_state)
        self.assertEqual(trace["state"]["models"], {})
        self.assertEqual(trace["probe"]["disabled"], [])
        self.assertEqual(trace["probe"]["reenabled"], [])
        self.assertEqual(trace["probe"]["rejected"], ["stale-model"])
        self.assertEqual(trace["probe"]["rate_limited"], ["plan-model"])
        self.assertIn("rejected (router-side, not counted): stale-model(404)", trace["probe_line"])
        self.assertIn("rate-limited (funding signal, not counted): plan-model(429)", trace["probe_line"])
        self.assertNotIn("disabled:", trace["pool_line"])

    def test_stale_discovery_404_is_not_a_provider_failure(self) -> None:
        # A model the router catalog no longer knows is rejected before any
        # binding is dispatched: a router-side rejection (stale discovery), not
        # a provider or transport failure. It must not increment fail_streak or
        # disable the route (#410), and is surfaced in the report instead.
        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        missing = {"models": {"text-model": routed(binding("beta_forge/text-1", 200))}}
        for _ in (1, 2, 3, 4):
            trace = self.run_round(missing)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state.get("fail_streak", 0), 0)
            self.assertEqual(state.get("pass_streak", 0), 0)
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            self.assertFalse(state.get("auto_disabled"))
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["result"] for call in calls}, {"unknown_model"})
            self.assertEqual({call["status"] for call in calls}, {404})
            self.assertEqual({call["served"] for call in calls}, {None})
            for call in calls:
                self.assertEqual(call["attempts"], [], "an unknown catalog model is never dispatched")
            self.assertNotIn("disabled:", trace["pool_line"])
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
            self.assertIn("vision-model", trace["probe"]["rejected"])
            self.assertIn("vision-model(404)", trace["probe_line"])
        self.assertNotIn("vision-model", trace["probe"]["rate_limited"])
        # Discovery refresh: once the model answers, the model was never
        # disabled, so the very first pass is a pass and nothing is re-enabled.
        refreshed = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 200)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for pass_number in (1, 2):
            trace = self.run_round(refreshed)
            state = trace["state"]["models"]["vision-model"]
            self.assertEqual(state["pass_streak"], pass_number)
            self.assertEqual(state["fail_streak"], 0)
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            self.assertFalse(state.get("auto_disabled"))
            self.assertNotIn("re-enabled", trace["pool_line"])
            calls = self.calls_for(trace["calls"], "vision-model")
            self.assertEqual({call["served"] for call in calls}, {"alpha_gateway/vision-1"})

    def test_router_rejections_and_rate_limits_never_increment_fail_streak(self) -> None:
        # 400 and 404 are router-side request/model rejections (stale discovery),
        # 429 is the plan/funding signal owned by #379. None is a provider or
        # transport failure, so none may increment fail_streak or disable the
        # route, even across many rounds with a healthy text peer defeating the
        # every-probe-failed guard (#410).
        self.set_pool({
            "bad-request": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "stale-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "limited-model": pool_entry("gamma_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("delta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        scenario = {"models": {
            "bad-request": routed(binding("alpha_gateway/bad", 400)),
            # stale-model is absent from the router catalog, so the router
            # rejects it with 404 before dispatching any binding.
            "limited-model": routed(binding("gamma_gateway/limited", 429, funding="included_plan")),
            "text-model": routed(binding("delta_forge/text-1", 200)),
        }}
        for _ in (1, 2, 3, 4):
            trace = self.run_round(scenario)
            for name in ("bad-request", "stale-model", "limited-model"):
                state = trace["state"]["models"][name]
                self.assertEqual(state.get("fail_streak", 0), 0, name)
                self.assertEqual(state.get("pass_streak", 0), 0, name)
                self.assertTrue(trace["config"]["models"][name]["enabled"], name)
                self.assertFalse(state.get("auto_disabled"), name)
            self.assertNotIn("disabled:", trace["pool_line"])
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
        self.assertIn("bad-request(400)", trace["probe_line"])
        self.assertIn("stale-model(404)", trace["probe_line"])
        self.assertIn("limited-model(429)", trace["probe_line"])
        self.assertEqual(sorted(trace["probe"]["rejected"]), ["bad-request", "stale-model"])
        self.assertEqual(trace["probe"]["rate_limited"], ["limited-model"])
        stale_calls = self.calls_for(trace["calls"], "stale-model")
        self.assertTrue(stale_calls)
        for call in stale_calls:
            self.assertEqual(call["attempts"], [])
            self.assertEqual(call["status"], 404)

    def test_only_provider_and_transport_failures_increment_fail_streak(self) -> None:
        # 5xx, connection/timeout (status 0) and an empty/unusable 200 are
        # genuine provider or transport failures and keep counting toward
        # fail_streak, so such a route is still disabled after three rounds
        # when a confirmed peer covers every class it serves.
        self.set_pool({
            "server-error": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "empty-answer": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "timeout-model": pool_entry("gamma_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("delta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state()
        scenario = {"models": {
            "server-error": routed(binding("alpha_gateway/err", 500)),
            "empty-answer": routed(binding("beta_forge/empty", 200, answer="")),
            "timeout-model": routed(binding("gamma_gateway/timeout", 0)),
            "text-model": routed(binding("delta_forge/text-1", 200)),
        }}
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            for name in ("server-error", "empty-answer", "timeout-model"):
                state = trace["state"]["models"][name]
                self.assertEqual(state["fail_streak"], round_number, name)
                self.assertEqual(state["pass_streak"], 0, name)
                self.assertEqual(
                    trace["config"]["models"][name]["enabled"], round_number < 3, name
                )
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
        self.assertIn("disabled:", trace["pool_line"])
        for name in ("server-error", "empty-answer", "timeout-model"):
            self.assertIn(name, trace["pool_line"])
            self.assertEqual(trace["probe"]["rejected"], [])
            self.assertEqual(trace["probe"]["rate_limited"], [])

    def test_uncounted_refusal_neither_advances_nor_cancels_a_fail_streak(self) -> None:
        # A rate-limited or rejected round is no health evidence: it neither
        # adds to fail_streak nor resets a genuine streak. A model sitting at
        # fail_streak 2 is not disabled by a 429; the next genuine provider
        # failure reaches 3 and disables it.
        self.set_pool({
            "flaky-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
        self.set_state({"models": {"flaky-model": {
            "fail_streak": 2, "pass_streak": 0, "last_probe": "2026-01-01T00:00:00+00:00",
        }}})
        limited = {"models": {
            "flaky-model": routed(binding("alpha_gateway/flaky", 429)),
            "text-model": routed(binding("beta_forge/text-1", 200)),
        }}
        trace = self.run_round(limited)
        state = trace["state"]["models"]["flaky-model"]
        self.assertEqual(state["fail_streak"], 2)
        self.assertEqual(state["pass_streak"], 0)
        self.assertTrue(trace["config"]["models"]["flaky-model"]["enabled"])
        self.assertFalse(state.get("auto_disabled"))
        self.assertNotIn("disabled:", trace["pool_line"])
        failing = {"models": {
            "flaky-model": routed(binding("alpha_gateway/flaky", 503)),
            "text-model": routed(binding("beta_forge/text-1", 200)),
        }}
        trace = self.run_round(failing)
        state = trace["state"]["models"]["flaky-model"]
        self.assertEqual(state["fail_streak"], 3)
        self.assertFalse(trace["config"]["models"]["flaky-model"]["enabled"])
        self.assertTrue(state.get("auto_disabled"))
        self.assertIn("disabled: flaky-model", trace["pool_line"])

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

        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
            "text-model": pool_entry("beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS),
        })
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

    def test_last_image_capable_route_is_not_disabled_by_a_text_probe(self) -> None:
        import sys

        scorer_dir = str(REPO / "sidecars/nuri-scorer")
        if scorer_dir not in sys.path:
            sys.path.insert(0, scorer_dir)
        from capability_table import load_capability_table

        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text", "image"]),
            "text-model": pool_entry("beta_forge", capabilities=["text"]),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        scenario = {
            "models": {
                "vision-model": routed(binding("alpha_gateway/vision-1", 503)),
                "text-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3, 4):
            trace = self.run_round(scenario)
            vision_state = trace["state"]["models"]["vision-model"]
            self.assertEqual(vision_state["fail_streak"], round_number)
            self.assertEqual(vision_state["pass_streak"], 0)
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            self.assertFalse(vision_state.get("auto_disabled"))
            self.assertTrue(trace["config"]["models"]["text-model"]["enabled"])
            if round_number < 3:
                self.assertNotIn("kept_last_route", vision_state)
            else:
                self.assertEqual(vision_state["kept_last_route"], ["image"])
                self.assertIn("kept last route", trace["probe_line"])
                self.assertIn("image", trace["probe_line"])
            self.assertNotIn("disabled:", trace["pool_line"])
            # A refused disable writes no pool change at all.
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        table = load_capability_table(self.config_path)
        self.assertIn("vision-model", table)
        self.assertNotIn("vision-model", table.disabled)

    def test_last_image_route_survives_undeclared_peers(self) -> None:
        # The undeclared peers carry the fixture's default `skills.tools`: the
        # score is not a declaration, so they stay unknown and confirm nothing.
        # The target declares text and image (its own tool score adds no class,
        # #583), so it is last for exactly those two classes and stays enabled.
        self.set_pool({
            "vision-model": pool_entry("alpha_gateway", capabilities=["text", "image"]),
            "u1": pool_entry("beta_forge"),
            "u2": pool_entry("gamma_gateway"),
            "u3": pool_entry("delta_forge"),
        })
        self.set_state()
        self.assertEqual(na_last_route_classes(self.pool(), "vision-model"), ["image", "text"])
        before_config = self.config_path.read_text(encoding="utf-8")
        scenario = {"models": {
            "vision-model": routed(binding("alpha_gateway/vision-1", 503)),
            **{name: routed(binding(f"{pool}/text-1", 200)) for name, pool in (
                ("u1", "beta_forge"), ("u2", "gamma_gateway"), ("u3", "delta_forge"))},
        }}
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            self.assertTrue(trace["config"]["models"]["vision-model"]["enabled"])
            if round_number == 3:
                self.assertEqual(
                    trace["state"]["models"]["vision-model"]["kept_last_route"],
                    ["image", "text"],
                )
                self.assertIn("kept last route for image/text: vision-model", trace["probe_line"])
        self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)

    def test_non_last_image_peer_disables_while_the_last_image_route_stays(self) -> None:
        # #577 acceptance: two declared peers. The non-last image-capable route
        # fails; after the configured streak it is disabled, and the route that
        # is then last for image and text stays enabled and untouched.
        self.set_pool({
            "spare-vision": pool_entry("alpha_gateway", capabilities=["text", "image"]),
            "last-vision": pool_entry("beta_forge", capabilities=["text", "image"]),
            "plain": pool_entry("gamma_gateway", capabilities=["text"]),
        })
        self.set_state()
        scenario = {"models": {
            "spare-vision": routed(binding("alpha_gateway/vision-2", 503)),
            "last-vision": routed(binding("beta_forge/vision-1", 200)),
            "plain": routed(binding("gamma_gateway/text-1", 200)),
        }}
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            models = trace["config"]["models"]
            self.assertEqual(models["spare-vision"]["enabled"], round_number < 3)
            self.assertEqual(trace["state"]["models"]["spare-vision"]["fail_streak"], round_number)
            self.assertNotIn("kept_last_route", trace["state"]["models"]["spare-vision"])
            self.assertTrue(models["last-vision"]["enabled"])
            self.assertTrue(models["plain"]["enabled"])
        self.assertIn("disabled: spare-vision", trace["pool_line"])
        self.assertTrue(trace["state"]["models"]["spare-vision"]["auto_disabled"])
        self.assertEqual(trace["state"]["models"]["spare-vision"]["disabled_at"],
                         trace["state"]["models"]["spare-vision"]["last_probe"])
        # The survivor now serves image and text alone; nothing about it changed.
        self.assertEqual(na_last_route_classes(self.pool(), "last-vision"), ["image"])
        self.assertEqual(models["last-vision"]["provider"], "beta_forge")
        self.assertNotIn("spare-vision", self.state()["models"]["last-vision"])

    def test_unverified_quality_fields_never_stand_in_for_a_class_declaration(self) -> None:
        # #577: the real pool's shape. A peer carrying only a numeric `capability`
        # prior, a tier and measured skills (no `capabilities` list) is unknown;
        # a high score must never masquerade as confirmed image coverage, so the
        # declared last image route stays protected through the streak.
        unverified = pool_entry(
            "beta_forge", tier="frontier", capability=0.95,
            skills={"coding": 0.9, "reasoning": 0.9, "general": 0.9},
        )
        self.assertNotIn("capabilities", unverified)
        self.set_pool({
            "last-vision": pool_entry("alpha_gateway", capabilities=["text", "image"]),
            "scored-peer": unverified,
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        scenario = {"models": {
            "last-vision": routed(binding("alpha_gateway/vision-1", 503)),
            "scored-peer": routed(binding("beta_forge/text-1", 200)),
        }}
        for round_number in (1, 2, 3, 4):
            trace = self.run_round(scenario)
            vision = trace["state"]["models"]["last-vision"]
            self.assertEqual(vision["fail_streak"], round_number)
            self.assertTrue(trace["config"]["models"]["last-vision"]["enabled"])
            self.assertFalse(vision.get("auto_disabled"))
            if round_number >= 3:
                # Unknown covers every class and confirms nothing, so the streak
                # cannot free text either. The route is last for the two classes
                # it declares; its own default `skills.tools` adds no tools
                # class (#583).
                self.assertEqual(vision["kept_last_route"], ["image", "text"])
                self.assertIn(
                    "kept last route for image/text: last-vision", trace["probe_line"]
                )
            self.assertNotIn("disabled:", trace["pool_line"])
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)

    def test_shipped_pool_has_no_class_evidence_and_keeps_every_failing_route(self) -> None:
        # The pool the nightly loop actually reads (config/nuri-models.yaml)
        # declares no capability classes: `capability`, `tier` and `skills` are
        # quality fields. Pin that, so a change that starts reading one of them
        # as a class fails here before it can auto-disable a real route.
        shipped = yaml.safe_load((REPO / "config/nuri-models.yaml").read_text(encoding="utf-8"))
        helper = HELPERS_NS
        models = shipped["models"]
        enabled = {name for name, entry in models.items() if entry.get("enabled") is True}
        self.assertTrue(enabled)
        for name, entry in models.items():
            with self.subTest(model=name):
                self.assertNotIn("capabilities", entry)
                self.assertNotIn("input_capabilities", entry)
                self.assertIsInstance(entry["capability"], (int, float))
                self.assertEqual(helper.confirmed_classes(entry), set())
                self.assertEqual(
                    helper.capability_classes(entry), set(helper.CAPABILITY_CLASSES)
                )
        for name in sorted(enabled):
            with self.subTest(last_route=name):
                self.assertEqual(
                    helper.last_route_classes(shipped, name), ["image", "text", "tools"]
                )

    def test_text_only_peer_with_tool_score_cannot_free_the_last_tools_route(self) -> None:
        # #583 regression. The #581 fixture: the last route declared for tools
        # fails, and its only peer carries `capabilities: [text]` plus a high
        # numeric `skills.tools` (the pool's default, and higher). The score is
        # quality, not a declaration, so the peer does not cover tools and the
        # last tools route is kept through and past the streak; nothing is
        # written to the pool file.
        for peer_skills in ({"tools": 0.7}, {"tools": 0.95}, TEXT_ONLY_SKILLS):
            with self.subTest(peer_skills=peer_skills):
                self.set_pool({
                    "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
                    "peer": pool_entry("beta_forge", capabilities=["text"], skills=peer_skills),
                })
                self.set_state()
                self.assertEqual(
                    na_last_route_classes(self.pool(), "tool-model"), ["tools"]
                )
                before_config = self.config_path.read_text(encoding="utf-8")
                scenario = {"models": {
                    "tool-model": routed(binding("alpha_gateway/tools-1", 503)),
                    "peer": routed(binding("beta_forge/text-1", 200)),
                }}
                for round_number in (1, 2, 3, 4):
                    trace = self.run_round(scenario)
                    tool_state = trace["state"]["models"]["tool-model"]
                    self.assertEqual(tool_state["fail_streak"], round_number)
                    self.assertTrue(trace["config"]["models"]["tool-model"]["enabled"])
                    self.assertFalse(tool_state.get("auto_disabled"))
                    self.assertTrue(trace["config"]["models"]["peer"]["enabled"])
                    self.assertNotIn("disabled:", trace["pool_line"])
                    self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
                    if round_number < 3:
                        self.assertNotIn("kept_last_route", tool_state)
                    else:
                        self.assertEqual(tool_state["kept_last_route"], ["tools"])
                        self.assertIn("kept last route for tools: tool-model", trace["probe_line"])
                # The scorer's field is untouched on both entries.
                pool = yaml.safe_load(self.config_path.read_text(encoding="utf-8"))
                self.assertEqual(pool["models"]["peer"]["skills"], peer_skills)
                self.assertEqual(pool["models"]["tool-model"]["skills"], POOL_FIELDS["skills"])

    def test_explicit_tools_peer_frees_the_last_tools_route(self) -> None:
        # The same setup, but the peer declares `tools` explicitly: the failing
        # route is no longer last for any class and disables on the streak,
        # with no `kept_last_route` marker.
        self.set_pool({
            "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
            "peer": pool_entry(
                "beta_forge", capabilities=["text", "tools"], skills=TEXT_ONLY_SKILLS
            ),
        })
        self.set_state()
        self.assertEqual(na_last_route_classes(self.pool(), "tool-model"), [])
        scenario = {"models": {
            "tool-model": routed(binding("alpha_gateway/tools-1", 503)),
            "peer": routed(binding("beta_forge/tools-1", 200)),
        }}
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            self.assertEqual(trace["config"]["models"]["tool-model"]["enabled"], round_number < 3)
            self.assertNotIn("kept_last_route", trace["state"]["models"]["tool-model"])
        self.assertIn("disabled: tool-model", trace["pool_line"])
        self.assertTrue(trace["state"]["models"]["tool-model"]["auto_disabled"])
        self.assertTrue(trace["config"]["models"]["peer"]["enabled"])

    def test_last_tool_capable_route_is_not_disabled_by_a_text_probe(self) -> None:
        self.set_pool({
            "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
            "plain-model": pool_entry(
                "beta_forge", capabilities=["text"], skills=TEXT_ONLY_SKILLS
            ),
        })
        self.set_state()
        before_config = self.config_path.read_text(encoding="utf-8")
        scenario = {
            "models": {
                "tool-model": routed(binding("alpha_gateway/tools-1", 0)),
                "plain-model": routed(binding("beta_forge/text-1", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            tool_state = trace["state"]["models"]["tool-model"]
            self.assertEqual(tool_state["fail_streak"], round_number)
            self.assertTrue(trace["config"]["models"]["tool-model"]["enabled"])
            self.assertFalse(tool_state.get("auto_disabled"))
            self.assertTrue(trace["config"]["models"]["plain-model"]["enabled"])
            if round_number == 3:
                self.assertEqual(tool_state["kept_last_route"], ["tools"])
                self.assertIn("kept last route", trace["probe_line"])
                self.assertIn("tools", trace["probe_line"])
            self.assertNotIn("disabled:", trace["pool_line"])
            self.assertEqual(self.config_path.read_text(encoding="utf-8"), before_config)
        self.assertEqual(self.calls_for(trace["calls"], "tool-model")[0]["status"], 0)

    def test_zero_tool_skill_peer_does_not_free_the_last_tool_route(self) -> None:
        self.set_pool({
            "tool-model": pool_entry("alpha_gateway", capabilities=["text", "tools"]),
            "peer": pool_entry("beta_forge", capabilities=["text"], skills={"tools": 0.0}),
        })
        self.set_state()
        scenario = {"models": {
            "tool-model": routed(binding("alpha_gateway/tools-1", 0)),
            "peer": routed(binding("beta_forge/text-1", 200)),
        }}
        for _ in (1, 2, 3):
            trace = self.run_round(scenario)
        self.assertTrue(trace["config"]["models"]["tool-model"]["enabled"])
        self.assertEqual(trace["state"]["models"]["tool-model"]["kept_last_route"], ["tools"])
        self.assertNotIn("disabled:", trace["pool_line"])

    def test_shared_capability_classes_still_disable_and_three_passes_restore(self) -> None:
        shared = ["text", "image", "tools"]
        self.set_pool({
            "failing-model": pool_entry("alpha_gateway", capabilities=shared),
            "peer-model": pool_entry("beta_forge", capabilities=shared),
            "third-model": pool_entry("gamma_gateway", capabilities=shared),
        })
        self.set_state()
        refused = {
            "models": {
                "failing-model": routed(binding("alpha_gateway/failing", 503)),
                "peer-model": routed(binding("beta_forge/peer", 200)),
                "third-model": routed(binding("gamma_gateway/third", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(refused)
            self.assertEqual(
                trace["config"]["models"]["failing-model"]["enabled"], round_number < 3
            )
            self.assertEqual(
                trace["state"]["models"]["failing-model"]["fail_streak"], round_number
            )
        self.assertIn("disabled: failing-model", trace["pool_line"])
        self.assertTrue(trace["state"]["models"]["failing-model"]["auto_disabled"])
        self.assertNotIn("kept_last_route", trace["state"]["models"]["failing-model"])
        recovered = {
            "models": {
                "failing-model": routed(binding("alpha_gateway/failing", 200)),
                "peer-model": routed(binding("beta_forge/peer", 200)),
                "third-model": routed(binding("gamma_gateway/third", 200)),
            }
        }
        for pass_number in (1, 2, 3):
            trace = self.run_round(recovered)
            self.assertEqual(
                trace["config"]["models"]["failing-model"]["enabled"], pass_number == 3
            )
            self.assertEqual(
                trace["state"]["models"]["failing-model"]["pass_streak"], pass_number
            )
            self.assertEqual(trace["state"]["models"]["failing-model"]["fail_streak"], 0)
        self.assertIn("re-enabled: failing-model", trace["pool_line"])

    def test_last_enabled_model_is_kept_while_an_auto_disabled_peer_passes(self) -> None:
        self.set_pool({
            "only-enabled": pool_entry("alpha_gateway"),
            "sleeper": pool_entry("beta_forge", enabled=False),
        })
        self.set_state({
            "models": {"sleeper": {"auto_disabled": True, "fail_streak": 0, "pass_streak": 0}}
        })
        scenario = {
            "models": {
                "only-enabled": routed(binding("alpha_gateway/only", 503)),
                "sleeper": routed(binding("beta_forge/sleeper", 200)),
            }
        }
        for round_number in (1, 2, 3):
            trace = self.run_round(scenario)
            self.assertTrue(trace["config"]["models"]["only-enabled"]["enabled"])
            self.assertEqual(
                trace["state"]["models"]["only-enabled"]["fail_streak"], round_number
            )
        # Undeclared models are unknown, so every class fails closed.
        self.assertEqual(
            trace["state"]["models"]["only-enabled"]["kept_last_route"],
            ["image", "text", "tools"],
        )
        self.assertTrue(trace["config"]["models"]["sleeper"]["enabled"])
        self.assertIn("kept last route", trace["probe_line"])

    def test_probe_retries_exactly_once(self) -> None:
        self.set_pool({
            "flaky-model": pool_entry("alpha_gateway"),
            "never-model": pool_entry("beta_forge"),
        })
        self.set_state()
        scenario = {
            "models": {
                "flaky-model": {"bindings": [{
                    "binding": "alpha_gateway/flaky",
                    "status": 503,
                    "statuses": [503, 200],
                    "answer": "OK",
                    "funding": "deployment",
                }]},
                "never-model": {"bindings": [{
                    "binding": "beta_forge/never",
                    "status": 503,
                    "statuses": [503, 503, 200],
                    "answer": "OK",
                    "funding": "deployment",
                }]},
            }
        }
        trace = self.run_round(scenario)
        flaky = self.calls_for(trace["calls"], "flaky-model")
        self.assertEqual([call["status"] for call in flaky], [503, 200])
        self.assertEqual(flaky[1]["served"], "alpha_gateway/flaky")
        self.assertEqual(trace["state"]["models"]["flaky-model"]["fail_streak"], 0)
        self.assertEqual(trace["state"]["models"]["flaky-model"]["pass_streak"], 1)
        never = self.calls_for(trace["calls"], "never-model")
        self.assertEqual(
            [call["status"] for call in never],
            [503, 503],
            "the probe must retry once and never a second time",
        )
        self.assertEqual(trace["state"]["models"]["never-model"]["fail_streak"], 1)
        self.assertEqual(trace["state"]["models"]["never-model"]["pass_streak"], 0)
        self.assertTrue(trace["config"]["models"]["never-model"]["enabled"])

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
