"""The nightly loop promotes a scorer artifact through the env file, never the released Compose file."""

from __future__ import annotations

import json
import os
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "deploy/nuri/auto-improve.sh"
COMPOSE = REPO / "deploy/nuri/docker-compose.prod.yml"

# Stands in for `docker compose config`: prints the scorer service resolved from
# the Compose file it is given, with the mount the test wants.
DOCKER_STUB = """#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$STUB_DOCKER_LOG"
while [ $# -gt 0 ]; do
    if [ "$1" = -f ]; then compose=$2; fi
    shift
done
cat "$STUB_SCORER_JSON"
"""


def chunk(start: str, end: str) -> str:
    """The script text from one marker up to the next marker after it."""
    text = SCRIPT.read_text()
    begin = text.index(start)
    return text[begin:text.index(end, begin)]


# The script's shared Python helpers, written into the work directory as it does.
HELPERS = chunk("cat > \"$WORK/nuri_auto.py\" <<'PY'\n", "\nPY\n").split("\n", 1)[1]


def write(path: Path, text: str, mode: int = 0o600) -> None:
    path.write_text(text)
    path.chmod(mode)


class ComposeFileTests(unittest.TestCase):
    def test_scorer_artifact_comes_from_the_environment(self) -> None:
        compose = COMPOSE.read_text()
        scorer = compose.split("\n  nuri-scorer:\n", 1)[1].split("\n  server:\n", 1)[0]
        self.assertIn('NURI_ARTIFACT_VERSION: "${NURI_ARTIFACT_VERSION:-v0.3.0}"', scorer)
        # The long bind form keeps the colons of the default out of the short volume parse.
        self.assertIn("- type: bind\n"
                      "        source: ${NURI_ARTIFACTS_DIR:-../../sidecars/nuri-scorer/artifacts}\n"
                      "        target: /app/artifacts\n"
                      "        read_only: true\n", scorer)
        self.assertNotIn(":/app/artifacts", scorer)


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


class PromoteTests(unittest.TestCase):
    """Runs the script's own functions and promote block with a stub `docker compose`."""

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
        self.sourced = {"NURI_ARTIFACT_VERSION": "v0.3.0", "NURI_ARTIFACTS_DIR": str(self.artifacts)}

    def scorer(self, mount: str) -> dict:
        return {"environment": {"NURI_ARTIFACT_VERSION": "v0.3.0"}, "volumes": [
            {"type": "bind", "source": mount, "target": "/app/artifacts"}]}

    def run_bash(self, mount: str, body: str = "", extra_env: dict | None = None) -> subprocess.CompletedProcess:
        bin_dir = self.root / "bin"
        bin_dir.mkdir(exist_ok=True)
        docker = bin_dir / "docker"
        write(docker, DOCKER_STUB, 0o755)
        scorer_json = self.work / "scorer.json"
        write(scorer_json, json.dumps({"services": {"nuri-scorer": self.scorer(mount)}}))
        (self.work / "gate.json").write_text(json.dumps({"allowed": True}))
        prelude = (
            "set -uo pipefail\n"
            f"ROOT='{self.root}' WORK='{self.work}' SNAP='{self.snap}' STATE='{self.state}'\n"
            f"CONFIG='{self.root}/config/nuri-models.yaml' ENV_FILE='{self.env_file}' COMPOSE='{self.compose}'\n"
            f"ARTIFACTS='{self.artifacts}' CANDIDATE_VERSION=v0.3.1 CURRENT_VERSION=v0.3.0\n"
            "PROMOTE_LINE=''; STATUS=ok\n"
            "recreate_scorer() { echo \"recreate:$NURI_ARTIFACT_VERSION\" >> \"$WORK/calls\"; }\n"
            "wait_for_version() { [ \"$1\" = v0.3.1 ]; }\n"
            "rollback_to() { echo \"rollback:$1\" >> \"$WORK/calls\"; }\n"
        )
        env = {"PATH": f"{bin_dir}:{os.environ['PATH']}", "STUB_DOCKER_LOG": str(self.work / "docker.log"),
               "STUB_SCORER_JSON": str(scorer_json), **self.sourced, **(extra_env or {})}
        # The helpers are the script's own, extracted verbatim.
        return subprocess.run(
            ["bash", "-c", prelude
             + chunk("restore_snapshot() {", "rollback_to() {")
             + chunk("field() {\n", "training_report() {").replace("field() {\n", "ready_field() {\n", 0)
             + body + '\necho "promote:$PROMOTE_LINE"\n'],
            env=env, cwd=self.root, capture_output=True, text=True, timeout=30,
        )

    # The outer `if` ran the gate's docker container; the stub already passed it.
    PROMOTE = ('if true; then\n'
               + chunk('if [ "$(field gate.json allowed)" = "True" ]; then',
                       '\nelse\n  PROMOTE_LINE="kept $CURRENT_VERSION, gate could not run')
               + '\nfi\n')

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


if __name__ == "__main__":
    unittest.main()
