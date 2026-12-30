#!/usr/bin/env python3
"""Regression test for scripts/nuri-release.sh: tag, push, publish. Never network."""

from __future__ import annotations

import ast
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
SCRIPT = REPO / "scripts" / "nuri-release.sh"


# Frozen pre-NEW_SETTINGS baseline: the server environment keys released Compose
# files already declared before NEW_SETTINGS existed (48 - 11 = 37 keys). New
# settings MUST be listed in NEW_SETTINGS in deploy/nuri/release.py, never here.
INITIAL_SERVER_SETTINGS: frozenset[str] = frozenset({
    "ALLMODELS_API_KEY",
    "DATABASE_URL",
    "EXTERNAL_KEY_ENCRYPTION_KEY",
    "FIREWORKS_API_KEY",
    "MINIMAX_API_KEY",
    "OPENAI_GATEWAY_BASE_URL",
    "OPENAI_GATEWAY_TOKEN",
    "OPENROUTER_API_KEY",
    "PORT",
    "PUBSUB_EMULATOR_HOST",
    "PUBSUB_PROJECT_ID",
    "PUBSUB_SUBSCRIPTION_ROUTER_INVALIDATION",
    "PUBSUB_TOPIC_ROUTER_INVALIDATION",
    "ROUTER_ADMIN_PASSWORD",
    "ROUTER_DEFAULT_BASELINE_MODEL",
    "ROUTER_DEFAULT_STRATEGY",
    "ROUTER_DEPLOYMENT_MODE",
    "ROUTER_FREE_CHAT_KEY",
    "ROUTER_FREE_CHAT_MODEL",
    "ROUTER_INTERNAL_BEARER",
    "ROUTER_INTERNAL_ROUTER_KEY",
    "ROUTER_INTERNAL_SERVICE_TOKEN",
    "ROUTER_L402_ENABLED",
    "ROUTER_L402_MACAROON_SECRET",
    "ROUTER_PAYMENT_EDGE_ENABLED",
    "ROUTER_POLICY_DEADLINE_DEFAULT_MODEL",
    "ROUTER_POLICY_DEADLINE_FALLBACK",
    "ROUTER_POLICY_SIDECARS",
    "ROUTER_POLICY_SIDECAR_AUTH",
    "ROUTER_POLICY_SIDECAR_TIMEOUT_MS",
    "ROUTER_SESSION_PIN_ENABLED",
    "ROUTER_UI_ENABLED",
    "ROUTER_X402_AMOUNT",
    "ROUTER_X402_FACILITATOR_URL",
    "ROUTER_X402_PAY_TO",
    "SYNTHETIC_API_KEY",
    "TOGETHER_API_KEY",
})


def release_settings(source: str, name: str) -> set[str]:
    """One of the updater's settings sets, parsed from deploy/nuri/release.py."""
    try:
        tree = ast.parse(source)
    except SyntaxError as error:
        raise ValueError(f"cannot parse updater source: {error}") from error
    found: list[ast.expr] = []
    for node in tree.body:
        if isinstance(node, ast.Assign):
            targets = node.targets
        elif isinstance(node, ast.AnnAssign) and node.value is not None:
            targets = [node.target]
        else:
            continue
        if any(isinstance(target, ast.Name) and target.id == name for target in targets):
            found.append(node.value)
    if len(found) != 1:
        raise ValueError(f"expected one top-level {name} assignment, found {len(found)}")
    value = found[0]
    if not isinstance(value, ast.Set):
        raise ValueError(f"{name} must be a set literal")
    if not value.elts:
        raise ValueError(f"{name} must not be empty")
    settings: set[str] = set()
    for element in value.elts:
        if not (isinstance(element, ast.Constant) and isinstance(element.value, str)):
            raise ValueError(f"{name} entries must be string constants")
        if not element.value:
            raise ValueError(f"{name} entries must not be empty")
        settings.add(element.value)
    return settings


def server_settings(compose: str) -> set[str]:
    """Environment settings the Compose file declares for the server service.

    Only the direct children of top-level ``services:`` and of
    ``services.server:`` count: a ``server:`` nested in a top-level extension
    or an ``environment:`` nested in a service extension is not the server's.
    """
    lines = compose.splitlines()

    def indentation(line: str) -> int:
        return len(line) - len(line.lstrip(" "))

    def ignored(line: str) -> bool:
        return not line.strip() or line.lstrip().startswith("#")

    def block_end(start: int, indent: int) -> int:
        """Index of the first non-ignored line at or left of ``indent``."""
        for index in range(start + 1, len(lines)):
            line = lines[index]
            if ignored(line):
                continue
            if indentation(line) <= indent:
                return index
        return len(lines)

    def direct_child(start: int, end: int, indent: int, key: str) -> int | None:
        """Line index of the direct ``key:`` child at exactly ``indent``."""
        pattern = re.compile(rf"^({' ' * indent}){key}:\s*(?:#.*)?$")
        for index in range(start, end):
            if pattern.match(lines[index]):
                return index
        return None

    services_start = None
    for index, line in enumerate(lines):
        if ignored(line):
            continue
        if re.match(r"^services:\s*(?:#.*)?$", line):
            services_start = index
            break
    if services_start is None:
        raise ValueError("compose file does not declare services")

    # Direct children of `services:` sit at the indentation of its first
    # non-blank, non-comment line; anything shallower ends the mapping.
    services_end = block_end(services_start, 0)
    service_indent = None
    for index in range(services_start + 1, services_end):
        if not ignored(lines[index]):
            service_indent = indentation(lines[index])
            break
    if service_indent is None:
        raise ValueError("compose file does not declare a server service")

    server_start = direct_child(services_start + 1, services_end, service_indent, "server")
    if server_start is None:
        raise ValueError("compose file does not declare a server service")
    server_end = block_end(server_start, service_indent)

    child_indent = None
    for index in range(server_start + 1, server_end):
        if not ignored(lines[index]):
            child_indent = indentation(lines[index])
            break
    if child_indent is None:
        raise ValueError("compose server service does not declare an environment mapping")

    environment_start = direct_child(server_start + 1, server_end, child_indent, "environment")
    if environment_start is None:
        raise ValueError("compose server service does not declare an environment mapping")

    settings: set[str] = set()
    for line in lines[environment_start + 1:]:
        if ignored(line):
            continue
        if indentation(line) <= child_indent:
            break
        match = re.match(r"^\s+([A-Z][A-Z0-9_]+):(?:\s.*)?$", line)
        if not match:
            raise ValueError(f"unsupported server environment entry: {line.strip()!r}")
        settings.add(match.group(1))
    if not settings:
        raise ValueError("compose server environment declares no settings")
    return settings


def unallowed_new_settings(compose: str, updater: str) -> set[str]:
    """Server settings the Compose file declares that the updater may refuse."""
    allowed = release_settings(updater, "NEW_SETTINGS")
    return server_settings(compose) - INITIAL_SERVER_SETTINGS - allowed


def router_env_vars_read_by_go() -> set[str]:
    """Every ``ROUTER_*`` environment variable name the Go binary reads.

    The composition root (``cmd/router``), the sibling ``cmd/`` packages it
    imports (such as ``cmd/sponsorconfig``) and everything under ``internal/``
    read a setting through a string literal, whether directly (``config.GetOr``,
    ``parseEnvInt``) or through the flag registry's ``EnvVar`` field. Generated
    SQL code and test files never read one.
    """
    names: set[str] = set()
    for source in (REPO / "cmd", REPO / "internal"):
        for path in source.rglob("*.go"):
            if "sqlc" in path.parts:
                continue
            if path.name.endswith("_test.go"):
                continue
            names.update(re.findall(r'"(ROUTER_[A-Z0-9_]+)"', path.read_text()))
    if not names:
        raise ValueError("no ROUTER_* environment variable found in the Go sources")
    return names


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

    def test_release_image_carries_separate_pool_and_core_fingerprints(self) -> None:
        script = (REPO / "deploy/nuri/build-release.sh").read_text()
        paths = re.search(r"^paths=\((.*?)\)", script, re.S | re.M).group(1).split()
        core = re.search(r"^core_paths=\((.*?)\)", script, re.S | re.M)
        self.assertIsNotNone(core)
        assert core is not None
        core_paths = core.group(1).split()
        self.assertEqual(set(core_paths), set(paths) - {"config/nuri-models.yaml"})
        for path in ("deploy/nuri/docker-compose.prod.yml", "db/migrations",
                     "sidecars/nuri-scorer", "sidecars/nuri-embedder"):
            self.assertIn(path, core_paths)
        self.assertIn("io.nuri.router.stack.core=$core", script)
        self.assertIn('index .Config.Labels "io.nuri.router.stack.core"', script)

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
        # adds a setting. The frozen baseline lives in this test, so this runs in
        # a depth-1 release checkout with no git history.
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        allowed = release_settings(updater, "NEW_SETTINGS")
        self.assertTrue(
            INITIAL_SERVER_SETTINGS.isdisjoint(allowed),
            "INITIAL_SERVER_SETTINGS must stay disjoint from NEW_SETTINGS in "
            "deploy/nuri/release.py; settings already in the frozen baseline "
            "must not be listed in NEW_SETTINGS",
        )
        self.assertEqual(
            unallowed_new_settings(compose, updater),
            set(),
            "every setting the release adds must be listed in NEW_SETTINGS in "
            "deploy/nuri/release.py",
        )

    def test_deployed_router_settings_are_env_vars_the_binary_reads(self) -> None:
        # The release Compose file and the updater's NEW_SETTINGS allow-list name
        # environment variables for the server container. A name the Go binary
        # never reads is silently ignored in production: the setting it was
        # meant to carry keeps its built-in default while the deployment believes
        # it configured something. The router must read every deployed name.
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        read = router_env_vars_read_by_go()
        self.assertIn("ROUTER_RATE_LIMIT_COOLDOWN_SECONDS", read)
        for name in sorted(server_settings(compose) | release_settings(updater, "NEW_SETTINGS")):
            if name.startswith("ROUTER_"):
                with self.subTest(setting=name):
                    self.assertIn(
                        name, read,
                        "the deploy Compose file or NEW_SETTINGS in deploy/nuri/release.py "
                        "sets a name the router binary never reads; use the name the Go "
                        "source reads or drop the setting",
                    )

    def test_local_overrides_come_from_the_environment_file(self) -> None:
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        self.assertIn("ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS: ${ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS:-}", compose)

    def test_rate_limit_cooldown_keeps_the_router_default(self) -> None:
        # Production has always run the router's built-in rate-limit cooldown: the
        # deploy Compose file used to set 120 under a name the binary never read
        # (#526). Correcting the name must not turn that never-effective value into
        # the production default, so the Compose file declares the setting with
        # no deploy-side default and the binary's value applies unless the
        # environment file overrides it under the correct name. An empty value is
        # "unset" to the router (parseEnvInt).
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        self.assertIn("ROUTER_RATE_LIMIT_COOLDOWN_SECONDS: ${ROUTER_RATE_LIMIT_COOLDOWN_SECONDS:-}", compose)
        self.assertNotIn("ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS", compose)
        default = re.search(
            r"DefaultRateLimitCooldownSeconds\s*=\s*(\d+)",
            (REPO / "internal" / "dispatch" / "throttling.go").read_text(),
        )
        self.assertIsNotNone(default, "the router no longer declares DefaultRateLimitCooldownSeconds")
        self.assertEqual(
            default.group(1), "45",
            "the router's built-in rate-limit cooldown changed; the release notes must "
            "say so, because production runs this value",
        )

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


class SettingsParserTests(unittest.TestCase):
    UNALLOWED = "ROUTER_SYNTHETIC_UNALLOWED"

    @staticmethod
    def compose_with_server_environment(environment_body: str) -> str:
        return (
            "services:\n"
            "  server:\n"
            "    image: synthetic\n"
            "    environment:\n"
            + environment_body
            + "    ports:\n"
            '      - "127.0.0.1:8080:8080"\n'
            "  other:\n"
            "    image: synthetic\n"
        )

    def test_removing_a_new_setting_from_the_allowlist_fails_the_guard(self) -> None:
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        key = "ROUTER_SUBSCRIPTION_POOLS_ENABLED"
        block = re.search(r"^NEW_SETTINGS = \{(.*?)\}", updater, re.S | re.M)
        self.assertIsNotNone(block)
        assert block is not None
        trimmed_body = re.sub(rf"['\"]{key}['\"],?[ \t]*", "", block.group(1))
        self.assertNotIn(key, trimmed_body)
        trimmed = updater[:block.start(1)] + trimmed_body + updater[block.end(1):]
        self.assertIn(key, release_settings(updater, "NEW_SETTINGS"))
        self.assertNotIn(key, release_settings(trimmed, "NEW_SETTINGS"))
        self.assertEqual(
            unallowed_new_settings(compose, trimmed),
            {key},
            "deleting a key from NEW_SETTINGS must fail the guard",
        )

    def test_comments_and_blank_lines_do_not_hide_server_settings(self) -> None:
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        database = (
            "      DATABASE_URL: postgres://router:${ROUTER_POSTGRES_PASSWORD}"
            "@postgres:5432/router?sslmode=disable"
        )
        port = '      PORT: "8080"'
        anchor = f"    environment:\n{database}\n{port}"
        self.assertEqual(compose.count(anchor), 1)
        for label, injected in (
            ("blank line", "\n"),
            ("column-zero comment", "# comment inside server environment\n"),
            ("indented comment", "    # comment inside server environment\n"),
        ):
            with self.subTest(label=label):
                modified = compose.replace(
                    anchor,
                    "    environment:\n"
                    + injected
                    + f"      {self.UNALLOWED}: synthetic\n"
                    + f"{database}\n{port}",
                )
                self.assertEqual(
                    unallowed_new_settings(modified, updater),
                    {self.UNALLOWED},
                )

    def test_nested_server_keys_outside_services_do_not_hide_settings(self) -> None:
        # A `server:` mapping nested in a top-level extension before `services:`
        # is not the server service; the guard must still read the real one.
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        self.assertEqual(compose.count("services:\n"), 1)
        decoy = "x-metadata:\n  server:\n    environment:\n      PORT: \"8080\"\n"
        trailing = "x-metadata:\n  server:\n    environment:\n      PORT: \"8080\"\n"
        for label, head, tail in (
            ("before services", decoy, ""),
            ("before and after services", decoy, trailing),
            ("after services only", "", trailing),
        ):
            with self.subTest(label=label):
                self.assertEqual(compose.count("services:\n"), 1)
                self.assertEqual(compose.count("\nvolumes:\n"), 1)
                modified = compose.replace("services:\n", head + "services:\n", 1)
                modified = modified.replace("\nvolumes:\n", "\n" + tail + "volumes:\n", 1)
                modified = modified.replace(
                    '      ALLMODELS_API_KEY: ${ALLMODELS_API_KEY:-}\n',
                    '      ALLMODELS_API_KEY: ${ALLMODELS_API_KEY:-}\n'
                    f"      {self.UNALLOWED}: synthetic\n",
                )
                self.assertEqual(
                    unallowed_new_settings(modified, updater),
                    {self.UNALLOWED},
                )

    def test_nested_environment_keys_inside_server_do_not_hide_settings(self) -> None:
        # An `environment:` mapping nested in a service extension is not the
        # server environment; the guard must still read the direct child.
        compose = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        updater = (REPO / "deploy/nuri/release.py").read_text()
        self.assertEqual(compose.count("  server:\n"), 1)
        decoy = (
            "  server:\n"
            "    x-metadata:\n"
            "      environment:\n"
            '        PORT: "8080"\n'
        )
        modified = compose.replace("  server:\n", decoy, 1)
        modified = modified.replace(
            '      ALLMODELS_API_KEY: ${ALLMODELS_API_KEY:-}\n',
            '      ALLMODELS_API_KEY: ${ALLMODELS_API_KEY:-}\n'
            f"      {self.UNALLOWED}: synthetic\n",
        )
        self.assertEqual(
            unallowed_new_settings(modified, updater),
            {self.UNALLOWED},
        )

    def test_service_extension_environment_is_not_read_as_the_server_environment(self) -> None:
        # The minimal shape of the fixture test above, independent of the production
        # Compose file: with the extension first, the direct child is the second
        # `environment:` under `server:` and must still be the one that is read.
        decoy = (
            "    x-metadata:\n"
            "      environment:\n"
            '        PORT: "8080"\n'
        )
        direct = f"    environment:\n      {self.UNALLOWED}: synthetic\n"
        for label, body in (
            ("extension first", decoy + direct),
            ("environment first", direct + decoy),
        ):
            with self.subTest(label=label):
                compose = (
                    "services:\n"
                    "  server:\n"
                    "    image: synthetic\n"
                    + body
                    + "    ports:\n"
                    '      - "127.0.0.1:8080:8080"\n'
                )
                self.assertEqual(server_settings(compose), {self.UNALLOWED})

    def test_malformed_environment_shapes_raise(self) -> None:
        for label, body in (
            ("list style", "      - PORT=8080\n"),
            ("unrecognized mapping", "      not-a-mapping\n"),
            ("empty", ""),
            ("comments only", "      # only a comment\n"),
        ):
            with self.subTest(label=label):
                with self.assertRaises(ValueError):
                    server_settings(self.compose_with_server_environment(body))
        with self.subTest(label="inline environment"):
            compose = (
                "services:\n"
                "  server:\n"
                "    environment: {PORT: \"8080\"}\n"
                "    ports:\n"
                '      - "8080:8080"\n'
            )
            with self.assertRaises(ValueError):
                server_settings(compose)
        with self.subTest(label="missing server"):
            with self.assertRaises(ValueError):
                server_settings("services:\n  other:\n    image: synthetic\n")

    def test_release_settings_parses_double_quoted_entries(self) -> None:
        source = 'NEW_SETTINGS = {"CODEFAST_API_KEY", "ROUTER_SUBSCRIPTION_POOLS_ENABLED"}\n'
        self.assertEqual(
            release_settings(source, "NEW_SETTINGS"),
            {"CODEFAST_API_KEY", "ROUTER_SUBSCRIPTION_POOLS_ENABLED"},
        )

    def test_release_settings_rejects_missing_or_malformed_definitions(self) -> None:
        for label, source in (
            ("missing", "OTHER = {'A'}\n"),
            ("not a set literal", "NEW_SETTINGS = frozenset({'A'})\n"),
            ("empty", "NEW_SETTINGS = set()\n"),
            ("empty string", "NEW_SETTINGS = {''}\n"),
        ):
            with self.subTest(label=label):
                with self.assertRaises(ValueError):
                    release_settings(source, "NEW_SETTINGS")


class HistoryFreeSettingsGuardTests(unittest.TestCase):
    """Run the settings guard on synthetic checkouts that have no usable history."""

    GUARD = ("scripts.test_nuri_release.ComposeTests."
             "test_every_setting_a_release_adds_is_allowed_to_be_new")
    UNALLOWED = "ROUTER_SYNTHETIC_UNALLOWED"

    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)

    def git(self, repo: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
        return subprocess.run(["git", "-C", str(repo), *args], check=check,
                              capture_output=True, text=True)

    def compose_with(self, setting: str) -> str:
        text = (REPO / "deploy/nuri/docker-compose.prod.yml").read_text()
        if setting:
            anchor = '    ports:\n      - "127.0.0.1:${NURI_PORT:-8080}:8080"\n'
            self.assertEqual(text.count(anchor), 1)
            text = text.replace(anchor, f"      {setting}: synthetic\n{anchor}")
        return text

    def write_checkout(self, directory: Path, setting: str) -> None:
        (directory / "deploy/nuri").mkdir(parents=True, exist_ok=True)
        (directory / "scripts").mkdir(exist_ok=True)
        shutil.copy2(REPO / "deploy/nuri/release.py", directory / "deploy/nuri/release.py")
        shutil.copy2(REPO / "scripts/test_nuri_release.py",
                     directory / "scripts/test_nuri_release.py")
        (directory / "deploy/nuri/docker-compose.prod.yml").write_text(self.compose_with(setting))

    def plain_checkout(self, setting: str) -> Path:
        checkout = self.root / "plain"
        self.write_checkout(checkout, setting)
        self.assertFalse((checkout / ".git").exists())
        return checkout

    def shallow_checkout(self, setting: str) -> Path:
        origin = self.root / "origin"
        self.write_checkout(origin, setting)
        compose = origin / "deploy/nuri/docker-compose.prod.yml"
        compose.write_text("# previous committed stack\n" + compose.read_text())
        self.git(origin, "init", "-q", "-b", "paymentrequired")
        self.git(origin, "config", "user.name", "guard test")
        self.git(origin, "config", "user.email", "guard-test@example.com")
        self.git(origin, "config", "commit.gpgsign", "false")
        self.git(origin, "add", ".")
        self.git(origin, "commit", "-q", "-m", "first")
        self.write_checkout(origin, setting)
        self.git(origin, "add", ".")
        self.git(origin, "commit", "-q", "-m", "second")

        checkout = self.root / "shallow"
        subprocess.run(["git", "clone", "-q", "--depth", "1", origin.as_uri(), str(checkout)],
                       check=True)
        self.assertTrue((checkout / ".git" / "shallow").exists())
        self.assertEqual(self.git(checkout, "rev-list", "--count", "HEAD").stdout.strip(), "1")
        self.assertNotEqual(self.git(checkout, "rev-parse", "--verify", "HEAD^", check=False).returncode, 0)
        return checkout

    def run_guard(self, checkout: Path) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, "-m", "unittest", self.GUARD],
            cwd=checkout,
            env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"},
            capture_output=True,
            text=True,
        )

    def test_unallowed_setting_fails_in_a_depth_one_shallow_checkout(self) -> None:
        result = self.run_guard(self.shallow_checkout(self.UNALLOWED))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("skipped", result.stderr)
        self.assertIn(self.UNALLOWED, result.stderr)

    def test_committed_compose_passes_in_a_depth_one_shallow_checkout(self) -> None:
        result = self.run_guard(self.shallow_checkout(""))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("skipped", result.stderr)

    def test_unallowed_setting_fails_without_git_history(self) -> None:
        result = self.run_guard(self.plain_checkout(self.UNALLOWED))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("skipped", result.stderr)
        self.assertIn(self.UNALLOWED, result.stderr)

    def test_committed_compose_passes_without_git_history(self) -> None:
        result = self.run_guard(self.plain_checkout(""))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("skipped", result.stderr)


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