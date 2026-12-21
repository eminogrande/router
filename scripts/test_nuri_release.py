#!/usr/bin/env python3
"""Regression test for scripts/nuri-release.sh: tag, push, publish. Never network."""

from __future__ import annotations

import json
import os
import re
import shlex
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "scripts" / "nuri-release.sh"

CHANGELOG = """# 402 Router changelog

## 402-v0.2.0 — 2026-12-20: Second fork release

- Shipped the thing.
- Measured the thing.

## 402-v0.1.0 — 2026-12-12: First fork release

- Old note.

## Development rounds
"""

GH_STUB = r"""#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_GH_LOG"
case "$1 $2" in
    "auth status") exit 0 ;;
    "release view") exit 1 ;;
    "release create")
        [ -z "${STUB_GH_FAIL:-}" ] || exit 1
        tag=$3
        while [ $# -gt 0 ]; do
            if [ "$1" = --notes-file ]; then cp "$2" "$STUB_GH_NOTES"; shift; fi
            shift
        done
        printf 'https://example.invalid/eminogrande/router/releases/tag/%s\n' "$tag"
        ;;
esac
"""


class ComposeTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which("docker"), "requires Docker Compose")
    def test_scorer_can_start_without_a_healthy_embedder(self) -> None:
        for path in ("docker-compose.nuri.yml", "deploy/nuri/docker-compose.prod.yml"):
            with self.subTest(path=path):
                config = subprocess.check_output([
                    "docker", "compose", "--env-file", os.devnull, "-f", str(REPO / path),
                    "config", "--no-interpolate", "--format", "json",
                ])
                scorer = json.loads(config)["services"]["nuri-scorer"]
                embedder = scorer["depends_on"]["nuri-embedder"]
                self.assertEqual(embedder["condition"], "service_started")
                self.assertFalse(embedder["required"])
                self.assertTrue(scorer["environment"]["NURI_EMBEDDER_URL"])

    def test_serving_image_includes_sponsor_preflight(self) -> None:
        dockerfile = (REPO / "Dockerfile").read_text()
        builder, runtime = dockerfile.split(" AS build-release-stage", 1)
        self.assertIn("go build -o /sponsor-preflight ./cmd/sponsor-preflight", builder)
        self.assertIn("COPY --from=build-stage /sponsor-preflight /sponsor-preflight", runtime)
        self.assertIn('ENTRYPOINT ["/server"]', runtime)

    def test_release_image_carries_the_fingerprinted_stack(self) -> None:
        script = (REPO / "deploy/nuri/build-release.sh").read_text()
        paths = re.search(r"^paths=\((.*?)\)", script, re.S | re.M).group(1).split()
        self.assertLessEqual({"deploy/nuri/docker-compose.prod.yml", "config/nuri-models.yaml",
                              "db/migrations"}, set(paths))
        # The fingerprint and the copied context come from the same list, and the build
        # compares the image's copy against the commit.
        self.assertEqual(script.count('"${paths[@]}"'), 3)
        self.assertIn('diff -r "$tmp/expected" "$tmp/stack"', script)
        dockerfile = (REPO / "Dockerfile").read_text()
        runtime = dockerfile.split(" AS build-release-stage", 1)[1]
        for path in paths:
            self.assertIn(f"COPY --from=stack-stage /stack/{path} /stack/{path}\n", runtime)

    def test_release_image_stack_is_not_group_or_other_writable(self) -> None:
        # The host updater refuses a stack file that is group- or other-writable, so
        # the builder must not produce one and the build must catch it.
        dockerfile = (REPO / "Dockerfile").read_text()
        self.assertIn("AS stack-stage", dockerfile)
        self.assertIn("RUN chmod -R go-w /stack", dockerfile)
        script = (REPO / "deploy/nuri/build-release.sh").read_text()
        self.assertIn('-perm -g+w -o -perm -o+w', script)
        updater = (REPO / "deploy/nuri/release.py").read_text()
        self.assertIn("0o022", updater)

    def test_stack_migration_leaves_the_release_server_untouched(self) -> None:
        # The updater has already replaced the server with its signed release image.
        # A blanket Compose up would instead recreate it from the absent local image
        # and abort before starting the database and sidecars.
        readme = (REPO / "deploy/nuri/README.md").read_text()
        step = readme.split("4. Recreate the other services", 1)[1].split("5. Start the timer", 1)[0]
        block = re.search(r"```sh\n(.*?)```", step, re.S).group(1).replace("\\\n", " ")
        words = shlex.split(block)
        up = words.index("up")
        services = {word for word in words[up + 1:] if not word.startswith("-")}
        self.assertEqual(services, {"postgres", "pubsub", "migrate", "nuri-embedder", "nuri-scorer"})

    def test_every_setting_a_release_adds_is_allowed_to_be_new(self) -> None:
        # A setting the release declares and the running container does not have
        # yet must be allowed, or the host refuses to install a release that only
        # adds a setting. A setting that was already declared before is not new,
        # so it needs no allowance.
        updater = (REPO / "deploy/nuri/release.py").read_text()
        block = re.search(r"NEW_SETTINGS = \{(.*?)\}", updater, re.S).group(1)
        allowed = {name.strip().strip("',\"") for name in re.findall(r"'([A-Z0-9_]+)'", block)}

        def server_settings(text: str) -> set[str]:
            body = text.split("\n  server:\n", 1)[1]
            return set(re.findall(r"^\s+([A-Z][A-Z0-9_]+):", body, re.M))

        compose = "deploy/nuri/docker-compose.prod.yml"
        head = server_settings((REPO / compose).read_text())
        # The last change to the Compose file is the baseline: anything the file
        # added since then is new to a host that still runs the older one.
        last_change = subprocess.run(["git", "log", "-1", "--format=%H", "--", compose], cwd=REPO,
                                     capture_output=True, text=True).stdout.strip()
        parent = subprocess.run(["git", "rev-parse", f"{last_change}^"], cwd=REPO,
                                capture_output=True, text=True).stdout.strip()
        if not last_change or not parent:
            self.skipTest("the checkout has no history for the Compose file")
        shown = subprocess.run(["git", "show", f"{parent}:{compose}"], cwd=REPO,
                               capture_output=True, text=True)
        if shown.returncode != 0:
            self.skipTest("the checkout has no history for the Compose file")
        before = server_settings(shown.stdout)
        new_settings = head - before
        self.assertEqual(new_settings - allowed, set(),
                         "the updater must allow every setting the release adds")

    def test_local_overrides_come_from_the_environment_file(self) -> None:
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        self.assertIn("ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS: ${ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS:-}", compose)

    @unittest.skipUnless(shutil.which("docker"), "requires Docker Compose")
    def test_sponsor_settings_and_revision(self) -> None:
        compose = REPO / "deploy/nuri/docker-compose.prod.yml"
        env = {
            key: f"synthetic-{key}"
            for key in (
                "ROUTER_POSTGRES_PASSWORD",
                "ROUTER_X402_PAY_TO",
                "ROUTER_L402_MACAROON_SECRET",
                "ROUTER_INTERNAL_BEARER",
                "EXTERNAL_KEY_ENCRYPTION_KEY",
                "ROUTER_FREE_CHAT_KEY",
                "ROUTER_FREE_CHAT_MODEL",
                "ROUTER_SHA",
            )
        }
        cmd = ["docker", "compose", "--env-file", os.devnull, "-f", str(compose)]
        config = subprocess.check_output(
            [*cmd, "config", "--format", "json"], env={"PATH": os.environ["PATH"], **env}
        )
        server = json.loads(config)["services"]["server"]
        for key in ("ROUTER_FREE_CHAT_KEY", "ROUTER_FREE_CHAT_MODEL"):
            self.assertEqual(server["environment"][key], env[key])
        self.assertEqual(server["build"]["args"]["ROUTER_SHA"], env["ROUTER_SHA"])


class ReleaseScriptTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        root = Path(self._tmp.name)
        self.root = root
        self.work = root / "work"
        self.work.mkdir()
        self.git("init", "-b", "paymentrequired")
        self.git("config", "user.name", "release test")
        self.git("config", "user.email", "release-test@example.com")
        self.git("config", "commit.gpgsign", "false")
        self.git("config", "tag.gpgsign", "true")  # script must not need a key
        (self.work / "docs").mkdir()
        (self.work / "scripts").mkdir()
        shutil.copy2(REPO / "scripts" / "scan_secrets.py", self.work / "scripts")
        self.write_changelog(CHANGELOG)
        self.git("add", ".")
        self.git("commit", "-m", "docs: changelog")
        for owner in ("eminogrande", "weave-os"):
            subprocess.run(
                ["git", "init", "-q", "--bare", str(root / owner / "router.git")],
                check=True,
            )
        self.git("remote", "add", "fork", str(root / "eminogrande" / "router.git"))
        self.git("remote", "add", "origin", str(root / "weave-os" / "router.git"))
        self.git("push", "-q", "fork", "paymentrequired")

        bin_dir = root / "bin"
        bin_dir.mkdir()
        gh = bin_dir / "gh"
        gh.write_text(GH_STUB)
        gh.chmod(0o755)
        self.env = dict(
            os.environ,
            PATH=f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            STUB_GH_LOG=str(root / "gh.log"),
            STUB_GH_NOTES=str(root / "gh-notes.md"),
        )

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(
            ["git", "-C", str(self.work), *args],
            check=True,
            capture_output=True,
            text=True,
        ).stdout

    def write_changelog(self, text: str) -> None:
        (self.work / "docs" / "NURI-CHANGELOG.md").write_text(text)

    def run_release(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["bash", str(SCRIPT), *args],
            cwd=self.work,
            env=self.env,
            capture_output=True,
            text=True,
        )

    def fork_tags(self) -> str:
        return subprocess.run(
            ["git", "-C", str(self.work), "ls-remote", "--tags", "fork"],
            check=True,
            capture_output=True,
            text=True,
        ).stdout

    def gh_log(self) -> str:
        log = self.root / "gh.log"
        return log.read_text() if log.exists() else ""

    def test_dry_run_reports_without_creating_anything(self) -> None:
        (self.work / "uncommitted.txt").write_text("local work\n")

        result = self.run_release("--dry-run")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("402-v0.2.0", result.stdout)
        self.assertIn("Title: Second fork release", result.stdout)
        self.assertIn("- Shipped the thing.", result.stdout)
        self.assertNotIn("Old note.", result.stdout)
        self.assertNotIn("Development rounds", result.stdout)
        self.assertEqual(self.git("tag", "--list"), "")
        self.assertEqual(self.fork_tags(), "")
        self.assertNotIn("release create", self.gh_log())

    def test_release_tags_pushes_and_publishes_newest_section(self) -> None:
        result = self.run_release()

        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(
            "https://example.invalid/eminogrande/router/releases/tag/402-v0.2.0",
            result.stdout,
        )
        self.assertEqual(self.git("cat-file", "-t", "402-v0.2.0"), "tag\n")
        self.assertEqual(
            self.git("for-each-ref", "--format=%(contents:subject)", "refs/tags/402-v0.2.0"),
            "402-v0.2.0 — 2026-12-20: Second fork release\n",
        )
        self.assertEqual(
            self.git("rev-parse", "402-v0.2.0^{}"), self.git("rev-parse", "HEAD")
        )
        self.assertIn("refs/tags/402-v0.2.0", self.fork_tags())
        # The upstream remote must stay untouched.
        upstream_refs = subprocess.run(
            [
                "git",
                "--git-dir",
                str(self.root / "weave-os" / "router.git"),
                "for-each-ref",
            ],
            check=True,
            capture_output=True,
            text=True,
        ).stdout
        self.assertEqual(upstream_refs, "")
        self.assertIn(
            "release create 402-v0.2.0 --repo eminogrande/router "
            "--title Second fork release --notes-file",
            self.gh_log(),
        )
        notes = (self.root / "gh-notes.md").read_text()
        self.assertEqual(notes, "- Shipped the thing.\n- Measured the thing.\n")
        self.assertNotIn("Old note.", notes)

        again = self.run_release()
        self.assertNotEqual(again.returncode, 0)
        self.assertIn("already exists locally", again.stderr)
        self.assertEqual(self.gh_log().count("release create"), 1)

    def test_new_section_replaces_released_notes(self) -> None:
        first = self.run_release()
        self.assertEqual(first.returncode, 0, first.stderr)
        self.write_changelog(
            "# 402 Router changelog\n\n"
            "## 402-v0.3.0 — 2027-01-01: Third fork release\n\n"
            "- New note.\n\n"
            + CHANGELOG.split("\n\n", 1)[1]
        )
        self.git("add", ".")
        self.git("commit", "-m", "docs: next release")
        self.git("push", "-q", "fork", "paymentrequired")

        second = self.run_release()

        self.assertEqual(second.returncode, 0, second.stderr)
        notes = (self.root / "gh-notes.md").read_text()
        self.assertEqual(notes, "- New note.\n")
        self.assertIn("refs/tags/402-v0.3.0", self.fork_tags())

    def test_only_402_v_sections_are_released(self) -> None:
        self.write_changelog(
            "# 402 Router changelog\n\n"
            "## router-v0.2.44 — 2026-12-20: Upstream release\n\n"
            "- Upstream note.\n"
        )
        self.git("add", ".")
        self.git("commit", "-m", "docs: upstream heading")
        self.git("push", "-q", "fork", "paymentrequired")

        result = self.run_release()

        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no '## 402-vX.Y.Z' release section", result.stderr)
        self.assertEqual(self.git("tag", "--list"), "")
        self.assertEqual(self.fork_tags(), "")

    def test_dirty_checkout_needs_allow_dirty(self) -> None:
        with (self.work / "docs" / "NURI-CHANGELOG.md").open("a") as changelog:
            changelog.write("\n- Uncommitted note.\n")

        blocked = self.run_release()
        self.assertNotEqual(blocked.returncode, 0)
        self.assertIn("uncommitted changes", blocked.stderr)
        self.assertEqual(self.git("tag", "--list"), "")

        allowed = self.run_release("--allow-dirty")
        self.assertEqual(allowed.returncode, 0, allowed.stderr)
        self.assertIn("uncommitted edits", allowed.stderr)
        self.assertEqual(
            (self.root / "gh-notes.md").read_text(),
            "- Shipped the thing.\n- Measured the thing.\n",
        )

    def test_clean_worktree_cannot_hide_a_key_in_the_release_commit(self) -> None:
        secret = "sk-" + "aB3" * 12
        fixture = self.work / "tracked.txt"
        fixture.write_text(secret)
        self.git("add", "tracked.txt")
        self.git("commit", "-m", "synthetic test")
        self.git("push", "-q", "fork", "paymentrequired")
        fixture.write_text("clean")

        result = self.run_release("--allow-dirty")
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn(secret, result.stdout + result.stderr)
        self.assertIn("tracked.txt:1:", result.stdout + result.stderr)
        self.assertEqual(self.fork_tags(), "")
        self.assertEqual(self.gh_log(), "")

    def test_secret_scan_blocks_before_release_side_effects(self) -> None:
        secret = "sk-" + "aB3" * 12
        with (self.work / "docs" / "NURI-CHANGELOG.md").open("a") as changelog:
            changelog.write("\n" + secret + "\n")

        result = self.run_release("--allow-dirty")

        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertTrue(secret not in output, "release exposed a synthetic match")
        self.assertTrue("docs/NURI-CHANGELOG.md:" in output, "release omitted the location")
        self.assertEqual(self.git("tag", "--list"), "")
        self.assertEqual(self.fork_tags(), "")
        self.assertEqual(self.gh_log(), "")

    def test_failed_release_keeps_pushed_tag(self) -> None:
        self.env["STUB_GH_FAIL"] = "1"

        result = self.run_release()

        self.assertNotEqual(result.returncode, 0)
        self.assertIn("tag 402-v0.2.0 is pushed", result.stderr)
        self.assertIn("refs/tags/402-v0.2.0", self.fork_tags())


if __name__ == "__main__":
    unittest.main()