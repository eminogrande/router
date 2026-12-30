"""The nightly loop promotes a scorer artifact through the env file, never the released Compose file."""

from __future__ import annotations

import hashlib
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "deploy/nuri/auto-improve.sh"
COMPOSE = REPO / "deploy/nuri/docker-compose.prod.yml"

# Stands in for `docker`: `compose config` prints the scorer service resolved
# from the Compose file it is given; `inspect` prints the narrowly formatted
# running-container metadata in $STUB_INSPECT (missing file = inspect fails).
DOCKER_STUB = """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STUB_DOCKER_LOG"
if [ "$1" = inspect ]; then
    if [[ "${STUB_SHADOW_POOL:-}" = 1 && "$*" == *"/config/nuri-models.yaml"* ]]; then
        echo shadowed
    fi
    cat "$STUB_INSPECT"
    exit $?
fi
if [ "$1" = exec ]; then
    # The scorer's readyz answer; a missing file is a scorer that cannot be asked.
    if [ -f "$STUB_READYZ" ]; then cat "$STUB_READYZ"; else echo '{}'; fi
    exit 0
fi
while [ $# -gt 0 ]; do
    if [ "$1" = -f ]; then compose=$2; fi
    shift
done
cat "$STUB_SCORER_JSON"
"""
# Stands in for `docker compose config` failing to resolve the scorer service:
# a non-zero exit, an unparseable body, or a config without that service. Each
# mode writes a synthetic diagnostic that must never reach the report.
DOCKER_UNRESOLVED_STUB = """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STUB_DOCKER_LOG"
case "$STUB_COMPOSE_MODE" in
  refused) echo "stub compose refused: $STUB_DIAGNOSTIC" >&2; exit 1 ;;
  unparseable) printf '%s\\n' "$STUB_DIAGNOSTIC" ;;
  no-scorer) printf '{"services": {}}\\n' ;;
esac
"""
# Synthetic only: stands in for whatever a real Compose diagnostic might carry.
STUB_DIAGNOSTIC = "synthetic-compose-diagnostic-do-not-report"
# The pool a release mounts by default: its own stack copy, never the host's.
RELEASE_CONFIG = "/var/lib/nuri-router-release/stack/" + "a" * 40 + "/config"


def chunk(start: str, end: str) -> str:
    """The script text from one marker up to the next marker after it."""
    text = SCRIPT.read_text()
    begin = text.index(start)
    return text[begin:text.index(end, begin)]


# The script's shared Python helpers, written into the work directory as it does.
HELPERS = chunk("cat > \"$WORK/nuri_auto.py\" <<'PY'\n", "\nPY\n").split("\n", 1)[1]
# The measure result block, extracted verbatim.
MEASURE = chunk(
    'python3 - "$WORK" "$CONFIG" "$MIN_MEASURE_SAMPLES" "$ROOT" "$MEASURE_CODE" \\\n',
    "\nPY\n",
).split("<<'PY'\n", 1)[1]

# The snapshot manifest block and the rollback function, extracted verbatim.
SNAPSHOT_MANIFEST = chunk('python3 - "$WORK" "$SNAP"', "\n# --- 1. probe")
# The rollback function and the post-promote health check, extracted verbatim.
# The health check is a function so the pool mount guard can run it before it
# aborts (#320).
ROLLBACK = chunk("rollback_to() {", "\n# --- 5. health check")
HEALTH_CHECK = chunk("health_check() {", "\n# --- guard: the router must be serving")


def write(path: Path, text: str, mode: int = 0o600) -> None:
    path.write_text(text)
    path.chmod(mode)


class ComposeFileTests(unittest.TestCase):
    def test_scorer_pool_and_artifacts_come_from_the_environment(self) -> None:
        compose = COMPOSE.read_text()
        scorer = compose.split("\n  nuri-scorer:\n", 1)[1].split("\n  server:\n", 1)[0]
        self.assertIn('NURI_ARTIFACT_VERSION: "${NURI_ARTIFACT_VERSION:-v0.3.0}"', scorer)
        # The long bind form keeps the colons of the default out of the short volume parse.
        self.assertIn("- type: bind\n"
                      "        source: ${NURI_ARTIFACTS_DIR:-../../sidecars/nuri-scorer/artifacts}\n"
                      "        target: /app/artifacts\n"
                      "        read_only: true\n", scorer)
        self.assertNotIn(":/app/artifacts", scorer)
        # The release ships its own pool; the host points the mount at the pool
        # the nightly loop writes, through the environment file alone.
        self.assertIn("- type: bind\n"
                      "        source: ${NURI_CONFIG_DIR:-../../config}\n"
                      "        target: /config\n"
                      "        read_only: true\n", scorer)
        self.assertNotIn(":/config", scorer)


class ReleaseComposeTests(unittest.TestCase):
    def resolve(self, root: Path, release_state: Path | None) -> subprocess.CompletedProcess:
        env = {"PATH": os.environ["PATH"], "NURI_ROOT": str(root)}
        if release_state is not None:
            env["NURI_RELEASE_STATE"] = str(release_state)
        return subprocess.run(
            ["bash", "-c", 'ROOT="$NURI_ROOT"\nRELEASE_STATE=${NURI_RELEASE_STATE:-/var/lib/nuri-router-release/current.json}\n'
             + chunk('if [ -f "$RELEASE_STATE" ]; then', "\nSTATE_DIR=")
             + '\necho "$COMPOSE"\n'],
             env=env, capture_output=True, text=True, timeout=10,
        )

    def test_active_release_stack_supplies_the_compose_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "current.json"
            stack = Path(tmp) / "stack" / ("a" * 40) / "deploy/nuri/docker-compose.prod.yml"
            stack.parent.mkdir(parents=True)
            stack.write_text("name: nuri-router\n")
            state.write_text(json.dumps({"tag": "402-v0.3.35", "sha": "a" * 40}))
            result = self.resolve(Path(tmp) / "root", state)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), str(stack))

    def test_without_a_release_the_checkout_supplies_the_compose_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            result = self.resolve(Path(tmp) / "root", None)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(),
                             str(Path(tmp) / "root/deploy/nuri/docker-compose.prod.yml"))

    def test_a_release_without_its_stack_stops_the_loop(self) -> None:
        # Falling back to the checkout would serve from a file releases do not own.
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "current.json"
            state.write_text(json.dumps({"sha": "b" * 40}))
            result = self.resolve(Path(tmp) / "root", state)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("no Compose file", result.stderr)
            self.assertEqual(result.stdout, "")


class MeasureTests(unittest.TestCase):
    """Runs the script's own measure gate with synthetic reports and no network."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.work = self.root / "work"
        (self.root / "config").mkdir(parents=True)
        self.work.mkdir()
        self.config = self.root / "config/nuri-models.yaml"
        self.work_config = self.work / "measure.yaml"
        self.work_report = self.work / "measure.json"
        (self.work / "nuri_auto.py").write_text(HELPERS)
        # JSON is valid YAML; the stub keeps these tests stdlib-only.
        (self.work / "yaml.py").write_text(
            "import json\n"
            "def safe_load(text):\n"
            "    return json.loads(text)\n"
            "def safe_dump(payload, **kwargs):\n"
            "    return json.dumps(payload, indent=2) + '\\n'\n"
        )
        scorer = self.root / "sidecars/nuri-scorer"
        scorer.mkdir(parents=True)
        (scorer / "capability_table.py").write_text(
            "def load_capability_table(path):\n"
            "    return {'models': ['synthetic']}\n"
        )

    def profile(self, coding: float, overall: float, speed: float) -> dict:
        return {
            "enabled": True,
            "provider": "synthetic",
            "tier": "tier",
            "capability": overall,
            "skills": {"coding": coding, "overall_win_rate": overall},
            "speed_score": speed,
        }

    def summary(self, graded, succeeded: int = 3, p50: float = 1000.0, **extra) -> dict:
        counts = isinstance(graded, int) and not isinstance(graded, bool)
        summary = {
            "requests": succeeded + int(extra.get("errors") or 0),
            "succeeded": succeeded,
            "errors": 0,
            "graded": graded,
            "ungraded": succeeded - graded if counts else 0,
            "mean_quality": 0.8,
            "overall_win_rate": 0.8,
            "skill_win_rates": {"coding": 0.8},
            "latency_ms": {"p50_ms": p50},
            "total_cost_usd": 0.001,
        }
        summary.update(extra)
        return summary

    def run_measure(self, before: dict, measured: dict, report: dict, min_samples: int = 3):
        self.config.write_text(json.dumps(before), encoding="utf-8")
        self.work_config.write_text(json.dumps(measured), encoding="utf-8")
        self.work_report.write_text(json.dumps(report), encoding="utf-8")
        result = subprocess.run(
            [
                sys.executable,
                "-",
                str(self.work),
                str(self.config),
                str(min_samples),
                str(self.root),
                "0",
            ],
            input=MEASURE,
            cwd=self.work,
            capture_output=True,
            text=True,
            timeout=30,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        payload = json.loads(result.stdout.strip().splitlines()[-1])
        return payload, json.loads(self.config.read_text(encoding="utf-8"))

    def test_measure_requires_enough_graded_answers_and_keeps_the_previous_profile(self):
        # #392: succeeded counts inference answers, not grades. Only the fully
        # graded healthy peer may update; the fast under-evidenced target keeps
        # its old profile and cannot set the speed reference.
        before = {
            "models": {
                "healthy": self.profile(0.1, 0.1, 0.5),
                "target": self.profile(0.2, 0.2, 0.9),
            }
        }
        measured = {
            "models": {
                "healthy": self.profile(0.88, 0.88, 0.5),
                "target": self.profile(0.77, 0.77, 0.9),
            }
        }
        legacy_errors = self.summary(2, succeeded=2)
        legacy_errors.pop("graded")
        legacy_errors.pop("ungraded")
        partial = self.summary(3)
        partial.pop("graded")
        cases = [
            ("zero graded", self.summary(0)),
            ("one graded", self.summary(1)),
            ("just under", self.summary(2)),
            ("true inference errors", self.summary(2, succeeded=3, errors=2, requests=5)),
            ("judge failure not a zero grade", self.summary(2, judge_failures=3, ungraded=1)),
            ("legacy inference errors", legacy_errors),
            ("partial report without graded", partial),
            ("graded above succeeded", self.summary(4, ungraded=0)),
            ("negative graded", self.summary(-1, ungraded=0)),
            ("non-integer graded", self.summary("3", ungraded=0)),
            ("boolean graded", self.summary(True, ungraded=0)),
        ]
        for label, target_summary in cases:
            with self.subTest(case=label):
                report = {
                    "models": {
                        "healthy": self.summary(3, p50=1000.0),
                        "target": target_summary,
                    }
                }
                payload, config = self.run_measure(before, measured, report)
                self.assertTrue(payload["applied"])
                self.assertEqual(["healthy"], payload["accepted"])
                self.assertEqual(["target"], payload["reverted"])
                self.assertIn("insufficient evidence", payload["line"])
                self.assertEqual(before["models"]["target"], config["models"]["target"])
                self.assertEqual(0.88, config["models"]["healthy"]["skills"]["coding"])
                # The rejected fast target (p50 10 ms) must not make the
                # healthy 1000 ms peer look slow.
                self.assertEqual(1.0, config["models"]["healthy"]["speed_score"])
                self.assertEqual(3, config["models"]["healthy"]["measured"]["samples"])

    def test_measure_updates_the_model_when_the_minimum_graded_answers_are_reached(self):
        before = {
            "models": {
                "healthy": self.profile(0.1, 0.1, 0.5),
                "target": self.profile(0.2, 0.2, 0.9),
            }
        }
        measured = {
            "models": {
                "healthy": self.profile(0.88, 0.88, 0.5),
                "target": self.profile(0.77, 0.77, 0.9),
            }
        }
        report = {
            "models": {
                "healthy": self.summary(3, p50=1000.0),
                "target": self.summary(3, p50=10.0),
            }
        }
        payload, config = self.run_measure(before, measured, report)
        self.assertTrue(payload["applied"])
        self.assertEqual({"healthy", "target"}, set(payload["accepted"]))
        self.assertEqual([], payload["reverted"])
        self.assertEqual(0.77, config["models"]["target"]["skills"]["coding"])
        self.assertEqual(3, config["models"]["target"]["measured"]["samples"])
        self.assertEqual(1.0, config["models"]["target"]["speed_score"])
        self.assertEqual(0.05, config["models"]["healthy"]["speed_score"])

    def test_legacy_report_without_graded_field_still_uses_succeeded(self):
        before = {"models": {"target": self.profile(0.2, 0.2, 0.9)}}
        measured = {"models": {"target": self.profile(0.77, 0.77, 0.9)}}
        summary = self.summary(3, p50=1000.0)
        summary.pop("graded")
        summary.pop("ungraded")
        payload, config = self.run_measure(before, measured, {"models": {"target": summary}})
        self.assertTrue(payload["applied"])
        self.assertEqual(["target"], payload["accepted"])
        self.assertEqual(0.77, config["models"]["target"]["skills"]["coding"])
        self.assertEqual(3, config["models"]["target"]["measured"]["samples"])

    def test_measure_reports_insufficient_evidence_without_writing(self):
        before = {"models": {"target": self.profile(0.2, 0.2, 0.9)}}
        measured = {"models": {"target": self.profile(0.77, 0.77, 0.9)}}
        report = {"models": {"target": self.summary(1)}}
        payload, config = self.run_measure(before, measured, report)
        self.assertFalse(payload["applied"])
        self.assertIn("insufficient evidence", payload["line"])
        self.assertEqual(before, config)

    def test_measure_still_keeps_a_refusal_only_model(self):
        before = {"models": {"target": dict(self.profile(0.2, 0.2, 0.9), refusal_only=True)}}
        measured = {"models": {"target": self.profile(0.77, 0.77, 0.9)}}
        report = {"models": {"target": self.summary(3, p50=1000.0)}}
        payload, config = self.run_measure(before, measured, report)
        self.assertFalse(payload["applied"])
        self.assertEqual(before, config)


class PromoteTests(unittest.TestCase):
    """Runs the script's own functions, pool guard and promote block with a stub `docker compose`."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.work = self.root / "work"
        self.snap = self.root / "history/snap"
        self.state = self.root / "state/auto-improve.json"
        self.compose = self.root / "stack/deploy/nuri/docker-compose.prod.yml"
        self.env_file = self.root / ".env.prod"
        self.artifacts = self.root / "sidecars/nuri-scorer/artifacts"
        for directory in (self.work, self.snap, self.state.parent, self.compose.parent, self.artifacts,
                          self.root / "config"):
            directory.mkdir(parents=True)
        (self.work / "nuri_auto.py").write_text(HELPERS)
        write(self.compose, "name: nuri-router\n", 0o644)
        write(self.env_file, "ROUTER_POSTGRES_PASSWORD=synthetic\nNURI_OPERATOR_TOKEN=synthetic\n")
        write(self.state, json.dumps({"last_promote": None, "candidate_version": "v0.3.1"}))
        (self.snap / "nuri-models.yaml").write_text("models: {}\n")
        write(self.root / "config/nuri-models.yaml", "models: {}\n", 0o644)
        (self.artifacts / "v0.3.0").mkdir()
        (self.artifacts / "v0.3.1").mkdir()
        self.compose_before = self.compose.read_bytes()
        # The shell still holds the version sourced at startup, as in the script.
        self.sourced = {"NURI_ARTIFACT_VERSION": "v0.3.0", "NURI_ARTIFACTS_DIR": str(self.artifacts),
                        "STUB_INSPECT": str(self.work / "inspect")}
        self.inspect("bind %s\n" % (self.root / "config"))

    def inspect(self, text: str) -> str:
        """The docker inspect stub's output: running state line plus /config mount lines."""
        write(self.work / "inspect", text, 0o644)
        return str(self.work / "inspect")

    def scorer(self, mount: str, config: str | None) -> dict:
        volumes = []
        if config is not None:
            volumes.append({"type": "bind", "source": config, "target": "/config", "read_only": True})
        volumes.append({"type": "bind", "source": mount, "target": "/app/artifacts"})
        return {"environment": {"NURI_ARTIFACT_VERSION": "v0.3.0"}, "volumes": volumes}

    def calls(self) -> list[str]:
        path = self.work / "calls"
        return path.read_text().splitlines() if path.exists() else []

    def run_bash(self, mount: str, body: str = "", extra_env: dict | None = None,
                 config: str | None = RELEASE_CONFIG,
                 docker_stub: str = DOCKER_STUB) -> subprocess.CompletedProcess:
        bin_dir = self.root / "bin"
        bin_dir.mkdir(exist_ok=True)
        docker = bin_dir / "docker"
        write(docker, docker_stub, 0o755)
        scorer_json = self.work / "scorer.json"
        write(scorer_json, json.dumps({"services": {"nuri-scorer": self.scorer(mount, config)}}))
        (self.work / "gate.json").write_text(json.dumps({"allowed": True}))
        prelude = (
            "set -uo pipefail\n"
            f"ROOT='{self.root}' WORK='{self.work}' SNAP='{self.snap}' STATE='{self.state}'\n"
            f"HISTORY='{self.root / 'history'}'\n"
            f"CONFIG='{self.root}/config/nuri-models.yaml' ENV_FILE='{self.env_file}' COMPOSE='{self.compose}'\n"
            f"ARTIFACTS='{self.artifacts}' CANDIDATE_VERSION=v0.3.1 CURRENT_VERSION=v0.3.0\n"
            "SCORER_CONTAINER=nuri-router-nuri-scorer-1\n"
            "PROMOTE_LINE=''; STATUS=ok\n"
            "recreate_scorer() { echo \"recreate:$NURI_ARTIFACT_VERSION\" >> \"$WORK/calls\"; }\n"
            "wait_for_version() { [ \"$1\" = v0.3.1 ]; }\n"
            "rollback_to() { echo \"rollback:$1\" >> \"$WORK/calls\"; }\n"
            "report() { echo \"report:$STATUS|$POOL_LINE\" >> \"$WORK/calls\"; }\n"
        )
        env = {"PATH": f"{bin_dir}:{os.environ['PATH']}", "STUB_DOCKER_LOG": str(self.work / "docker.log"),
               "STUB_SCORER_JSON": str(scorer_json), **self.sourced, **(extra_env or {})}
        # The helpers are the script's own, extracted verbatim: the readyz
        # helpers too, so a health check really asks the stub scorer.
        return subprocess.run(
            ["bash", "-c", prelude
             + chunk("scorer_ready() {", "recreate_scorer() {")
             + chunk("restore_snapshot() {", "rollback_to() {")
             + chunk("field() {\n", "training_report() {")
             + body + '\necho "promote:$PROMOTE_LINE"\n'],
            env=env, cwd=self.root, capture_output=True, text=True, timeout=30,
        )

    # The outer `if` ran the gate's docker container; the stub already passed it.
    PROMOTE = ('if true; then\n'
               + chunk('if [ "$(field gate.json allowed)" = "True" ]; then',
                       '\nelse\n  PROMOTE_LINE="kept $CURRENT_VERSION, gate could not run')
               + '\nfi\n')

    # The pool guard runs before the snapshot and every probe or measurement.
    GUARD = chunk("# --- guard: the scorer must serve the pool this loop writes", "\nSCORER_IMAGE=")
    RESOLVE = ('python3 - "$WORK" "$COMPOSE" "$ENV_FILE" <<\'PY\'\n'
               "import sys\n\nsys.path.insert(0, sys.argv[1])\nimport nuri_auto as na\n"
               'print(na.config_mount(sys.argv[2], sys.argv[3]) or "none")\nPY\n')

    def test_config_mount_resolves_the_pool_the_scorer_serves(self) -> None:
        result = self.run_bash(str(self.artifacts), self.RESOLVE, config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0], str(self.root / "config"))
        result = self.run_bash(str(self.artifacts), self.RESOLVE, config=None)
        self.assertEqual(result.stdout.splitlines()[0], "none")

    def test_guard_refuses_a_release_that_mounts_its_own_pool(self) -> None:
        # The release's default /config mount is its own pool copy: a disable or
        # a measured profile written under the host checkout never reaches the
        # scorer, so the loop changes nothing and says what to set.
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        env_before = self.env_file.read_bytes()
        result = self.run_bash(str(self.artifacts), self.GUARD)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("set NURI_CONFIG_DIR", result.stderr)
        self.assertEqual(self.calls(), [
            "report:aborted|the scorer does not mount %s; set NURI_CONFIG_DIR=%s in %s; nothing changed"
            % (self.root / "config", self.root / "config", self.env_file)
        ])
        self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
        self.assertEqual(self.env_file.read_bytes(), env_before)
        # The guard sits before the snapshot and the first probe, so a refusal
        # writes nothing but the report.
        text = SCRIPT.read_text()
        self.assertLess(text.index("# --- guard: the scorer must serve the pool"),
                        text.index("# --- snapshot:"))

    def test_guard_reports_an_unresolved_compose_as_unknown_not_as_a_missing_mount(self) -> None:
        # Compose itself failed, so the mount is unknown: telling the operator to
        # set NURI_CONFIG_DIR would send them after a directory that is not the
        # problem (#319). Every resolution failure gets the same honest line.
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        env_before = self.env_file.read_bytes()
        expected = (
            "report:aborted|compose did not resolve the scorer service; the pool mount is unknown,"
            " not missing; check %s and %s; nothing changed" % (self.compose, self.env_file)
        )
        for mode in ("refused", "unparseable", "no-scorer"):
            with self.subTest(mode=mode):
                (self.work / "calls").unlink(missing_ok=True)
                result = self.run_bash(str(self.artifacts), self.GUARD,
                                       docker_stub=DOCKER_UNRESOLVED_STUB,
                                       extra_env={"STUB_COMPOSE_MODE": mode,
                                                  "STUB_DIAGNOSTIC": STUB_DIAGNOSTIC})
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.calls(), [expected])
                self.assertNotIn("set NURI_CONFIG_DIR", result.stdout + result.stderr)
                # Only a fixed diagnostic: no Compose stderr, body or settings.
                self.assertNotIn(STUB_DIAGNOSTIC, result.stdout + result.stderr)
                self.assertIn("nothing changed", result.stderr)
                self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
                self.assertEqual(self.env_file.read_bytes(), env_before)

    def test_guard_permits_the_host_pool_and_the_existing_path_continues(self) -> None:
        # Before a release the checkout's Compose file resolves its default to
        # $ROOT/config; a host that sets NURI_CONFIG_DIR gets the same answer.
        result = self.run_bash(str(self.artifacts), self.GUARD + 'echo "continued"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("continued", result.stdout)
        self.assertEqual(self.calls(), [])

    def test_guard_accepts_the_running_scorer_mounting_the_host_pool(self) -> None:
        # Rendered Compose and the running container agree on the host pool.
        result = self.run_bash(str(self.artifacts), self.GUARD + 'echo "continued"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("continued", result.stdout)
        self.assertEqual(self.calls(), [])
        log = (self.work / "docker.log").read_text()
        self.assertIn("inspect\nnuri-router-nuri-scorer-1\n--format", log)

    def test_guard_refuses_a_file_mount_shadowing_the_running_pool(self) -> None:
        result = self.run_bash(str(self.artifacts), self.GUARD + 'echo "continued"\n',
                               extra_env={"STUB_SHADOW_POOL": "1"}, config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("continued", result.stdout)
        self.assertIn("shadowed", result.stderr)
        self.assertIn("report:aborted", self.calls()[0])

    def test_guard_refuses_a_stale_running_mount(self) -> None:
        # Compose resolves the host pool but the running scorer still mounts the
        # release pool: pool writes would be a silent no-op, so refuse.
        self.inspect("bind %s\n" % RELEASE_CONFIG)
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        env_before = self.env_file.read_bytes()
        result = self.run_bash(str(self.artifacts), self.GUARD,
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("recreate", result.stderr)
        self.assertNotEqual(self.calls(), [])
        self.assertIn("report:aborted", self.calls()[0])
        self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
        self.assertEqual(self.env_file.read_bytes(), env_before)

    def test_guard_refuses_an_unavailable_inspect(self) -> None:
        (self.work / "inspect").unlink()
        result = self.run_bash(str(self.artifacts), self.GUARD,
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("could not inspect", result.stderr)
        self.assertIn("report:aborted", self.calls()[0])

    def test_guard_refuses_a_stopped_scorer(self) -> None:
        self.inspect("not-running\nbind %s\n" % (self.root / "config"))
        result = self.run_bash(str(self.artifacts), self.GUARD,
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("not running", result.stderr)
        self.assertIn("report:aborted", self.calls()[0])

    def test_guard_refuses_ambiguous_config_mounts(self) -> None:
        self.inspect("bind %s\nbind %s\n" % (self.root / "config", RELEASE_CONFIG))
        result = self.run_bash(str(self.artifacts), self.GUARD,
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ambiguous", result.stderr)
        self.assertIn("report:aborted", self.calls()[0])

    def test_promote_writes_only_the_env_file(self) -> None:
        result = self.run_bash(str(self.artifacts), self.PROMOTE)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("promoted v0.3.1 (was v0.3.0), gate passed", result.stdout)
        self.assertEqual(self.compose.read_bytes(), self.compose_before)
        env = self.env_file.read_text()
        self.assertIn("ROUTER_POSTGRES_PASSWORD=synthetic\n", env)
        self.assertIn("NURI_OPERATOR_TOKEN=synthetic\n", env)
        self.assertNotIn("NURI_ARTIFACT_VERSION=v0.3.0", env)
        self.assertIn("NURI_ARTIFACT_VERSION=v0.3.1\n", env)
        self.assertEqual(stat.S_IMODE(self.env_file.stat().st_mode), 0o600)
        self.assertIn("last_promote", self.state.read_text())
        # The shell's stale value was not handed to Compose: recreate reads the file.
        self.assertNotIn("synthetic", result.stdout + result.stderr)

    def test_promote_replaces_an_existing_version_line_and_keeps_the_mode(self) -> None:
        write(self.env_file, "A=1\nNURI_ARTIFACT_VERSION=v0.2.0\nB=2", 0o640)
        result = self.run_bash(str(self.artifacts), self.PROMOTE)
        self.assertEqual(result.returncode, 0, result.stderr)
        # Every other line stays byte-identical, including the missing final newline.
        self.assertEqual(self.env_file.read_text(), "A=1\nNURI_ARTIFACT_VERSION=v0.3.1\nB=2")
        self.assertEqual(stat.S_IMODE(self.env_file.stat().st_mode), 0o640)

    def test_promote_refuses_when_the_release_does_not_mount_the_host_artifacts(self) -> None:
        # The release's default mount is its own copy, which never holds a version
        # trained on the host; the operator must point NURI_ARTIFACTS_DIR at it.
        result = self.run_bash("/var/lib/nuri-router-release/stack/aaa/sidecars/nuri-scorer/artifacts",
                               self.PROMOTE)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("kept v0.3.0, env file rewrite refused", result.stdout)
        self.assertIn("set NURI_ARTIFACTS_DIR", result.stderr)
        self.assertEqual(self.env_file.read_text(),
                         "ROUTER_POSTGRES_PASSWORD=synthetic\nNURI_OPERATOR_TOKEN=synthetic\n")
        self.assertFalse((self.work / "calls").exists())

    def test_promote_refuses_a_missing_artifact(self) -> None:
        shutil_rm = self.artifacts / "v0.3.1"
        shutil_rm.rmdir()
        result = self.run_bash(str(self.artifacts), self.PROMOTE)
        self.assertIn("kept v0.3.0, env file rewrite refused", result.stdout)
        self.assertIn("artifact v0.3.1 is missing", result.stderr)
        self.assertNotIn("NURI_ARTIFACT_VERSION=v0.3.1", self.env_file.read_text())

    def test_restore_puts_the_snapshotted_version_back_into_the_env_file(self) -> None:
        write(self.env_file, "A=1\nNURI_ARTIFACT_VERSION=v0.3.1\n")
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.env_file.read_text(), "A=1\nNURI_ARTIFACT_VERSION=v0.3.0\n")
        self.assertIn("v0.3.0", result.stdout)

    def test_restore_refuses_a_snapshot_without_a_version(self) -> None:
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP" || exit $?\n')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("snapshot is incomplete", result.stderr)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.1\n")

    def write_manifest(self, mount: object, digest: str | None = None) -> None:
        config = (self.snap / "nuri-models.yaml").read_bytes()
        (self.snap / "manifest.json").write_text(json.dumps({
            "created_at": "2026-01-01T00:00:00+00:00",
            "artifact_version": "v0.3.0",
            "config_sha256": digest or hashlib.sha256(config).hexdigest(),
            "config_mount": mount,
        }))

    def test_snapshot_creation_records_the_served_pool_provenance(self) -> None:
        # #321: the manifest must name the /config mount the scorer served when
        # the snapshot was taken, so a rollback can tell ownership periods apart.
        write(self.snap / "nuri-models.yaml", "models:\n  a: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        history = self.root / "history"
        old = [history / "20260101T000000Z", history / "20260102T000000Z"]
        for path in old:
            path.mkdir(parents=True, exist_ok=True)
        write(self.state, json.dumps({"last_promote": None, "candidate_version": None}))
        body = f"HISTORY='{history}'\nKEEP_HISTORY=1\n" + SNAPSHOT_MANIFEST
        result = self.run_bash(str(self.artifacts), body, config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        manifest = json.loads((self.snap / "manifest.json").read_text())
        self.assertEqual(manifest["config_mount"], str((self.root / "config").resolve()))
        self.assertEqual(manifest["artifact_version"], "v0.3.0")
        self.assertEqual(manifest["config_sha256"], hashlib.sha256(
            (self.snap / "nuri-models.yaml").read_bytes()).hexdigest())
        self.assertFalse(any(path.exists() for path in old))
        self.assertTrue(self.snap.is_dir())

    def test_restore_reverts_the_pool_config_of_a_verified_snapshot(self) -> None:
        # Valid recovery: the snapshot was taken under the mount the scorer
        # serves now and the config hashes to its manifest, so both the pool
        # config and the served artifact version come back.
        write(self.snap / "nuri-models.yaml", "models:\n  snap: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(str((self.root / "config").resolve()))
        write(self.root / "config/nuri-models.yaml", "models:\n  live: {enabled: true}\n", 0o644)
        write(self.env_file, "A=1\nNURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0], "v0.3.0")
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(),
                         "models:\n  snap: {enabled: true}\n")
        self.assertEqual(self.env_file.read_text(), "A=1\nNURI_ARTIFACT_VERSION=v0.3.0\n")
        self.assertEqual(json.loads((self.work / "restore.json").read_text())["config"], "restored")

    def test_restore_refuses_a_snapshot_taken_under_another_pool_mount(self) -> None:
        # #321 pre-switch snapshot: taken before the host bind became the served
        # pool. Its bytes must not overwrite the now-live pool, while the
        # snapshot's artifact version still comes back for recovery.
        write(self.snap / "nuri-models.yaml", "models:\n  stale: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(RELEASE_CONFIG)
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0], "v0.3.0")
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
        restore = json.loads((self.work / "restore.json").read_text())
        self.assertEqual(restore["config"], "refused")
        self.assertIn("pool mount", restore["config_reason"])

    def test_restore_refuses_a_config_whose_hash_does_not_match_its_manifest(self) -> None:
        write(self.snap / "nuri-models.yaml", "models:\n  tampered: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(str((self.root / "config").resolve()), digest="0" * 64)
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
        restore = json.loads((self.work / "restore.json").read_text())
        self.assertEqual(restore["config"], "refused")
        self.assertIn("hash", restore["config_reason"])

    def test_restore_refuses_non_string_config_mounts_without_crashing(self) -> None:
        # A malformed manifest must not crash the restore: the pool overwrite is
        # refused, while the artifact version and restore.json are still written.
        live = "models:\n  now-served: {enabled: true}\n"
        for bad_mount in (123, True, {"path": RELEASE_CONFIG}, [RELEASE_CONFIG]):
            with self.subTest(config_mount=bad_mount):
                write(self.snap / "nuri-models.yaml", "models:\n  stale: {enabled: true}\n", 0o644)
                write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
                self.write_manifest(bad_mount)
                write(self.root / "config/nuri-models.yaml", live, 0o644)
                write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
                result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                                       config=str(self.root / "config"))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout.splitlines()[0], "v0.3.0")
                self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
                self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
                restore = json.loads((self.work / "restore.json").read_text())
                self.assertEqual(restore["config"], "refused")
                self.assertIn("pool mount", restore["config_reason"])

    def test_restore_refuses_a_config_mount_with_an_embedded_nul(self) -> None:
        write(self.snap / "nuri-models.yaml", "models:\n  stale: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest("\x00")
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0], "v0.3.0")
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
        restore = json.loads((self.work / "restore.json").read_text())
        self.assertEqual(restore["config"], "refused")
        self.assertIn("pool mount", restore["config_reason"])

    def test_restore_refuses_a_pre_321_manifest_without_a_config_mount(self) -> None:
        # Snapshots taken before #321 recorded the config hash but no mount;
        # they cannot prove the served pool, so the pool overwrite is refused
        # while the artifact version still comes back.
        write(self.snap / "nuri-models.yaml", "models:\n  pre321: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        manifest = {
            "created_at": "2026-01-01T00:00:00+00:00",
            "artifact_version": "v0.3.0",
            "config_sha256": hashlib.sha256(
                (self.snap / "nuri-models.yaml").read_bytes()).hexdigest(),
        }
        (self.snap / "manifest.json").write_text(json.dumps(manifest))
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines()[0], "v0.3.0")
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
        restore = json.loads((self.work / "restore.json").read_text())
        self.assertEqual(restore["config"], "refused")
        self.assertIn("pool mount", restore["config_reason"])

    def test_restore_refuses_a_snapshot_that_resolves_outside_the_history(self) -> None:
        # A recorded snapshot name is untrusted state (#320): neither `..` nor a
        # symlink may lead a rollback outside $HISTORY, even when the directory
        # it reaches holds a snapshot whose manifest would otherwise verify.
        live = "models:\n  now-served: {enabled: true}\n"
        self.outside_snapshot()
        (self.root / "history/evil-link").symlink_to(self.root / "outside", target_is_directory=True)
        for path in ("$HISTORY/../outside", "$HISTORY/evil-link"):
            with self.subTest(snapshot=path):
                write(self.root / "config/nuri-models.yaml", live, 0o644)
                write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
                result = self.run_bash(str(self.artifacts), 'restore_snapshot "%s" || exit $?\n' % path,
                                       config=str(self.root / "config"))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("outside the history", result.stderr)
                self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
                self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.1\n")

    def test_restore_refuses_a_pool_config_without_a_verified_manifest(self) -> None:
        write(self.snap / "nuri-models.yaml", "models:\n  old-format: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        result = self.run_bash(str(self.artifacts), 'restore_snapshot "$SNAP"\n',
                               config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertEqual(self.env_file.read_text(), "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.assertEqual(json.loads((self.work / "restore.json").read_text())["config"], "refused")

    def test_rollback_reports_a_refused_pool_config_while_recovering_the_artifact(self) -> None:
        write(self.snap / "nuri-models.yaml", "models:\n  stale: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(RELEASE_CONFIG)
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        body = (ROLLBACK
                + 'wait_for_version() { [ "$1" = v0.3.0 ]; }\n'
                + 'rollback_to "$SNAP" "post-promotion health failed"\n'
                + 'echo "rollback_line:$ROLLBACK_LINE"\n'
                + 'echo "status:$STATUS"\n')
        result = self.run_bash(str(self.artifacts), body, config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertIn("NURI_ARTIFACT_VERSION=v0.3.0", self.env_file.read_text())
        self.assertIn("reverted to v0.3.0; pool config NOT restored", result.stdout)
        self.assertIn("status:partial rollback", result.stdout)

    def test_rollback_reports_a_refused_pool_config_when_the_scorer_does_not_come_back(self) -> None:
        write(self.snap / "nuri-models.yaml", "models:\n  stale: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(RELEASE_CONFIG)
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        write(self.env_file, "NURI_ARTIFACT_VERSION=v0.3.1\n")
        body = (ROLLBACK
                + 'wait_for_version() { return 1; }\n'
                + 'rollback_to "$SNAP" "post-promotion health failed"\n'
                + 'echo "rollback_line:$ROLLBACK_LINE"\n'
                + 'echo "status:$STATUS"\n')
        result = self.run_bash(str(self.artifacts), body, config=str(self.root / "config"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertIn("NURI_ARTIFACT_VERSION=v0.3.0", self.env_file.read_text())
        self.assertIn("restored v0.3.0 but the scorer did not come back; pool config NOT restored",
                      result.stdout)
        self.assertIn("status:rollback failed", result.stdout)

    # #320: the pool mount guard refuses before the snapshot, but a refusal must
    # not strand an artifact an earlier run promoted. The post-promote health
    # check runs first, then the loop still aborts before any snapshot, probe,
    # measurement or promotion.
    def record_promotion_under_the_host_pool(self, mount: str) -> None:
        """A promoted v0.3.1 whose snapshot was taken under the given served pool."""
        write(self.snap / "nuri-models.yaml", "models:\n  snap: {enabled: true}\n", 0o644)
        write(self.snap / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        self.write_manifest(mount)
        write(self.state, json.dumps({
            "last_promote": {"version": "v0.3.1", "previous": "v0.3.0", "snapshot": self.snap.name,
                             "at": "2026-01-01T04:00:00+00:00"},
            "candidate_version": None,
        }))
        write(self.env_file, "NURI_OPERATOR_TOKEN=synthetic\nNURI_ARTIFACT_VERSION=v0.3.1\n")

    def outside_snapshot(self) -> Path:
        """A snapshot outside $HISTORY whose manifest names the pool served now."""
        outside = self.root / "outside"
        outside.mkdir(exist_ok=True)
        write(outside / "nuri-models.yaml", "models:\n  outside: {enabled: true}\n", 0o644)
        write(outside / "scorer.env", "NURI_ARTIFACT_VERSION=v0.3.0\n")
        (outside / "manifest.json").write_text(json.dumps({
            "created_at": "2026-01-01T00:00:00+00:00",
            "artifact_version": "v0.3.0",
            "config_sha256": hashlib.sha256((outside / "nuri-models.yaml").read_bytes()).hexdigest(),
            "config_mount": str((self.root / "config").resolve()),
        }))
        return outside

    def run_guard_with_health(self, daily_status: str, mount_at_promote: str,
                              collapse_warning: bool = False) -> subprocess.CompletedProcess:
        reports = self.root / "reports"
        reports.mkdir(exist_ok=True)
        (reports / "20260101.json").write_text(json.dumps({"date": "2026-01-01", "status": daily_status}))
        write(self.work / "readyz", json.dumps({"collapse_warning": collapse_warning}), 0o644)
        body = (f"HISTORY='{self.root / 'history'}' REPORTS='{reports}' DATE=2026-01-01\n"
                # The report stub records the health and rollback lines too, so a
                # refusal's recovery is observable. The defaults are the script's.
                + 'STATUS=ok HEALTH_LINE=unknown ROLLBACK_LINE=none\n'
                + 'report() { echo "report:$STATUS|$POOL_LINE|$HEALTH_LINE|$ROLLBACK_LINE"'
                + ' >> "$WORK/calls"; }\n'
                + ROLLBACK + HEALTH_CHECK
                + "wait_for_version() { [ \"$1\" = v0.3.0 ]; }\n"
                + self.GUARD + 'echo "continued"\n')
        return self.run_bash(str(self.artifacts), body, config=mount_at_promote,
                             extra_env={"STUB_READYZ": str(self.work / "readyz")})

    def test_guard_rolls_back_an_unhealthy_promoted_artifact_before_it_aborts(self) -> None:
        # At promote time the scorer served the host pool and the guard passed; a
        # release has since switched the Compose mount, so the guard refuses.
        # The daily test failed after the promote: the artifact goes back, while
        # #321 keeps the snapshot's pool bytes off the pool it did not serve.
        self.record_promotion_under_the_host_pool(str((self.root / "config").resolve()))
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        result = self.run_guard_with_health("fail", RELEASE_CONFIG)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("command not found", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertNotIn("continued", result.stdout)
        self.assertIn("set NURI_CONFIG_DIR", result.stderr)
        self.assertIn("NURI_ARTIFACT_VERSION=v0.3.0\n", self.env_file.read_text())
        # The health check really asked the stub scorer for its readyz answer.
        self.assertIn("exec", (self.work / "docker.log").read_text())
        self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
        self.assertIn("recreate:v0.3.0", self.calls())
        self.assertTrue(self.calls()[-1].startswith("report:"))
        self.assertIn("daily 2026-01-01 fail", self.calls()[-1])
        self.assertIn("reverted to v0.3.0; pool config NOT restored", self.calls()[-1])
        self.assertIn("daily health test failed after the promote", self.calls()[-1])
        self.assertIn("partial rollback", self.calls()[-1])
        self.assertEqual(json.loads(self.state.read_text())["last_promote"], None)
        self.assertEqual(json.loads(self.state.read_text())["last_rollback"]["version"], "v0.3.0")
        self.assertEqual(self.compose.read_bytes(), self.compose_before)
        self.assertNotIn("synthetic", result.stdout + result.stderr)

    def test_guard_leaves_a_healthy_promoted_artifact_alone_and_still_aborts(self) -> None:
        self.record_promotion_under_the_host_pool(str((self.root / "config").resolve()))
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        env_before = self.env_file.read_bytes()
        result = self.run_guard_with_health("pass", RELEASE_CONFIG)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("command not found", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertNotIn("continued", result.stdout)
        self.assertIn("set NURI_CONFIG_DIR", result.stderr)
        self.assertIn("exec", (self.work / "docker.log").read_text())
        self.assertEqual(self.env_file.read_bytes(), env_before)
        self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
        self.assertEqual(self.compose.read_bytes(), self.compose_before)
        self.assertEqual(len(self.calls()), 1)
        self.assertTrue(self.calls()[0].startswith("report:aborted|"))
        self.assertIn("daily 2026-01-01 pass", self.calls()[0])
        self.assertTrue(self.calls()[0].endswith("|none"))
        self.assertEqual(json.loads(self.state.read_text())["last_promote"]["version"], "v0.3.1")

    def test_guard_rolls_back_after_two_consecutive_collapse_days(self) -> None:
        # The daily test passes, but readyz keeps reporting collapse_warning and
        # yesterday is already on record: the second consecutive day rolls the
        # promoted artifact back inside the guard's recovery (#320).
        self.record_promotion_under_the_host_pool(str((self.root / "config").resolve()))
        state = json.loads(self.state.read_text())
        state["collapse_days"] = ["2025-12-31"]
        write(self.state, json.dumps(state))
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        result = self.run_guard_with_health("pass", RELEASE_CONFIG, collapse_warning=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("command not found", result.stderr)
        self.assertNotIn("continued", result.stdout)
        self.assertIn("exec", (self.work / "docker.log").read_text())
        self.assertIn("NURI_ARTIFACT_VERSION=v0.3.0\n", self.env_file.read_text())
        self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
        self.assertIn("collapse_warning true two days in a row", self.calls()[-1])
        self.assertIn("reverted to v0.3.0; pool config NOT restored", self.calls()[-1])
        self.assertIn("partial rollback", self.calls()[-1])
        self.assertEqual(json.loads(self.state.read_text())["collapse_days"], ["2025-12-31", "2026-01-01"])
        self.assertEqual(json.loads(self.state.read_text())["last_rollback"]["version"], "v0.3.0")
        self.assertEqual(json.loads(self.state.read_text())["last_promote"], None)

    def test_guard_refuses_a_recorded_snapshot_outside_the_history(self) -> None:
        # Untrusted state must not turn the guard's recovery into a read or a
        # restore outside $HISTORY: a `..` name and a symlink are both refused
        # before the scorer is asked, and the live pool is never overwritten.
        outside = self.outside_snapshot()
        outside_config = (outside / "nuri-models.yaml").read_bytes()
        live = "models:\n  now-served: {enabled: true}\n"
        (self.root / "history/evil-link").symlink_to(outside, target_is_directory=True)
        for snapshot in ("../../../etc", "../outside", "evil-link"):
            with self.subTest(snapshot=snapshot):
                self.record_promotion_under_the_host_pool(str((self.root / "config").resolve()))
                state = json.loads(self.state.read_text())
                state["last_promote"]["snapshot"] = snapshot
                write(self.state, json.dumps(state))
                write(self.root / "config/nuri-models.yaml", live, 0o644)
                env_before = self.env_file.read_bytes()
                (self.work / "docker.log").unlink(missing_ok=True)
                (self.work / "calls").unlink(missing_ok=True)
                result = self.run_guard_with_health("fail", RELEASE_CONFIG)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertNotIn("command not found", result.stderr)
                self.assertNotIn("exec", (self.work / "docker.log").read_text())
                self.assertEqual(self.env_file.read_bytes(), env_before)
                self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
                self.assertEqual((outside / "nuri-models.yaml").read_bytes(), outside_config)
                self.assertFalse((self.work / "restore.json").exists())
                self.assertEqual(len(self.calls()), 1)
                self.assertTrue(self.calls()[0].startswith("report:aborted|"))
                self.assertTrue(self.calls()[0].endswith("|unknown|none"))
                self.assertEqual(json.loads(self.state.read_text())["last_promote"]["snapshot"], snapshot)

    def test_guard_aborts_cleanly_when_last_promote_is_not_a_mapping(self) -> None:
        # Malformed state is not a promotion on record: no traceback, no scorer
        # call, nothing changed, and the refusal is the pre-#320 one.
        live = "models:\n  now-served: {enabled: true}\n"
        for malformed in ("v0.3.1", ["snap"], 7, True):
            with self.subTest(last_promote=malformed):
                write(self.state, json.dumps({"last_promote": malformed, "candidate_version": None}))
                write(self.root / "config/nuri-models.yaml", live, 0o644)
                write(self.env_file, "NURI_OPERATOR_TOKEN=synthetic\nNURI_ARTIFACT_VERSION=v0.3.1\n")
                env_before = self.env_file.read_bytes()
                (self.work / "docker.log").unlink(missing_ok=True)
                (self.work / "calls").unlink(missing_ok=True)
                result = self.run_guard_with_health("fail", RELEASE_CONFIG)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertNotIn("command not found", result.stderr)
                self.assertNotIn("exec", (self.work / "docker.log").read_text())
                self.assertEqual(self.env_file.read_bytes(), env_before)
                self.assertEqual((self.root / "config/nuri-models.yaml").read_text(), live)
                self.assertEqual(self.state.read_bytes(),
                                 json.dumps({"last_promote": malformed, "candidate_version": None}).encode())
                self.assertEqual(len(self.calls()), 1)
                self.assertTrue(self.calls()[0].startswith("report:aborted|"))
                self.assertTrue(self.calls()[0].endswith("|unknown|none"))

    def test_guard_without_a_recorded_promotion_behaves_as_before(self) -> None:
        # No promote on record: nothing to recover, so the scorer is not asked
        # and the refusal is the one from before #320.
        live = "models:\n  now-served: {enabled: true}\n"
        write(self.root / "config/nuri-models.yaml", live, 0o644)
        pool_before = (self.root / "config/nuri-models.yaml").read_bytes()
        env_before = self.env_file.read_bytes()
        state_before = self.state.read_bytes()
        (self.work / "docker.log").unlink(missing_ok=True)
        result = self.run_guard_with_health("fail", RELEASE_CONFIG)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("command not found", result.stderr)
        self.assertEqual(self.calls(), [
            "report:aborted|the scorer does not mount %s; set NURI_CONFIG_DIR=%s in %s;"
            " nothing changed|unknown|none"
            % (self.root / "config", self.root / "config", self.env_file)
        ])
        self.assertEqual((self.root / "config/nuri-models.yaml").read_bytes(), pool_before)
        self.assertEqual(self.env_file.read_bytes(), env_before)
        self.assertEqual(self.state.read_bytes(), state_before)
        self.assertNotIn("exec", (self.work / "docker.log").read_text())
        self.assertTrue(self.calls()[0].endswith("|unknown|none"))

    def test_guard_skips_recovery_when_the_promoted_snapshot_is_gone(self) -> None:
        # A promotion on record but its snapshot pruned: nothing to restore, so
        # the scorer is not asked and the refusal is unchanged.
        self.record_promotion_under_the_host_pool(str((self.root / "config").resolve()))
        state = json.loads(self.state.read_text())
        state["last_promote"]["snapshot"] = "20250101T000000Z"
        write(self.state, json.dumps(state))
        env_before = self.env_file.read_bytes()
        (self.work / "docker.log").unlink(missing_ok=True)
        result = self.run_guard_with_health("fail", RELEASE_CONFIG)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("command not found", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        self.assertEqual(self.env_file.read_bytes(), env_before)
        self.assertNotIn("exec", (self.work / "docker.log").read_text())
        self.assertTrue(self.calls()[0].endswith("|unknown|none"))
        self.assertTrue(self.calls()[-1].startswith("report:aborted|"))


if __name__ == "__main__":
    unittest.main()
