"""Exercise the release workflow's actual guard without a checkout or GitHub."""

import subprocess
import unittest
from pathlib import Path

WORKFLOW = Path(__file__).resolve().parents[1] / ".github/workflows/nuri-release.yml"
SHA = "a" * 40
TAG = "402-v0.12.3"

# Simulate gh api --jq results. An empty PATH prevents calls to a real gh.
GH = r'''
gh() {
    case "$1 $2" in
        "api repos/eminogrande/router/releases/latest") echo "${LATEST:-42:$RELEASE_TAG}" ;;
        "api repos/eminogrande/router/git/ref/tags/$RELEASE_TAG") echo "${TARGET:-tag:annotated}" ;;
        "api repos/eminogrande/router/git/tags/annotated") echo "${PEELED:-commit:$GITHUB_SHA}" ;;
        "api repos/eminogrande/router/git/ref/heads/paymentrequired") echo "${TIP:-commit:$GITHUB_SHA}" ;;
        *) return 1 ;;
    esac
}
'''


class ReleaseWorkflowTests(unittest.TestCase):
    def setUp(self):
        self.assertTrue(WORKFLOW.is_file(), "Missing release workflow")
        self.build, self.publish = WORKFLOW.read_text().split("\n  publish:\n")

    def test_post_release_discovery_cannot_start_paid_measurement(self):
        workflow = WORKFLOW.with_name("nuri-model-lifecycle.yml").read_text()
        self.assertIn("workflows: [Nuri release]", workflow)
        discovery, actor = workflow.split("      - name: Run the actor\n")
        self.assertIn("go run ./cmd/model-discovery --router-url", discovery)
        self.assertNotIn("--measure", discovery)
        self.assertNotIn("NURI_OPERATOR_TOKEN", discovery)
        step = actor.split("\n      - ", 1)[0]
        self.assertIn("        if: github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'\n", step)
        self.assertIn("--measure", step)
        self.assertEqual(workflow.count("--measure"), 1)

    def test_release_identity(self):
        guard = self.build.split("run: |\n", 1)[1].split("\n      - ", 1)[0]
        self.assertNotIn("${{", guard)

        def verify(**changes):
            tag = changes.get("RELEASE_TAG", TAG)
            env = {
                "PATH": "",
                "GITHUB_REPOSITORY": "eminogrande/router",
                "GITHUB_SHA": SHA,
                "GITHUB_REF": f"refs/tags/{tag}",
                "RELEASE_TAG": tag,
                "RELEASE_ID": "42",
                **changes,
            }
            return subprocess.run(["/bin/bash", "-c", GH + guard], env=env, timeout=5).returncode

        self.assertEqual(verify(), 0)  # annotated tag
        self.assertEqual(verify(TARGET=f"commit:{SHA}"), 0)  # lightweight tag
        moved = "commit:" + "b" * 40
        for change in (
            {"RELEASE_TAG": "402-v1x2x3"},
            {"RELEASE_TAG": "402-v1.2.3-rc1"},
            {"RELEASE_TAG": "402-v1.2.3$(false)"},
            {"GITHUB_REF": f"refs/heads/{TAG}"},
            {"LATEST": "42:402-v0.12.4"},
            {"LATEST": f"43:{TAG}"},
            {"TARGET": moved},
            {"PEELED": moved},
            {"TIP": moved},
        ):
            with self.subTest(change=change):
                self.assertNotEqual(verify(**change), 0)

    def test_publish_isolation(self):
        self.assertNotIn(": write", self.build)
        self.assertLess(self.build.index("&verify_release"), self.build.index("actions/checkout@"))
        self.assertNotIn("actions/checkout@", self.publish)
        self.assertLess(self.publish.index("*verify_release"), self.publish.index("actions/attest@"))
        self.assertNotIn("--clobber", self.publish)
        self.assertLess(self.publish.index("gh attestation verify"), self.publish.index("gh release upload"))
        self.assertIn('--source-digest "$GITHUB_SHA"', self.publish)
        self.assertIn('--source-ref "$GITHUB_REF"', self.publish)
        self.assertIn('--deny-self-hosted-runners', self.publish)
