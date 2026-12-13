"""Offline activation wire tests: synthetic Git history and no real ssh in PATH."""

import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "deploy/nuri/activate.sh"
HOST = "edge-1.example.invalid"
TAG = "402-v0.12.3"
SOURCE = "def bootstrap(tag, sha, apply, files):\n    pass\n# end of fixture"
FILES = {
    "release.py": "print(\"it's a test — \\n\")\n",
    "nuri-router-release.service": "[Service]\r\nDescription='$(false)'\r\n",
    "nuri-router-release.timer": "[Timer]\nOnBootSec=5min\n\n",
}
SSH = """#!/usr/bin/env python3
import json, os, sys
with open(os.environ['SSH_LOG'], 'a') as log:
    fido = [key for key in os.environ if key.startswith('FIDO2_')]
    print(json.dumps([sys.argv[1:], sys.stdin.buffer.read().decode(), fido]), file=log)
sys.exit(int(os.environ.get('SSH_EXIT', 0)))
"""


class ActivationClientTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.repo = root / "repo"
        self.nuri = self.repo / "deploy/nuri"
        self.nuri.mkdir(parents=True)
        self.log = root / "ssh.log"
        for tool in ("git", "bash"):
            (root / tool).symlink_to(shutil.which(tool))
        (root / "python3").symlink_to(sys.executable)
        (root / "ssh").write_text(SSH)
        (root / "ssh").chmod(0o755)
        self.env = {
            "PATH": str(root), "HOME": str(root), "GIT_CONFIG_NOSYSTEM": "1",
            "SSH_LOG": str(self.log), "FIDO2_DEVICE_INDEX": "1", "FIDO2_PCSC_INDEX": "2",
        }
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        for name, content in {"activate.py": SOURCE, **FILES, "other": "not public"}.items():
            (self.nuri / name).write_bytes(content.encode())
        self.snapshot(TAG)

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, env=self.env, text=True).strip()

    def snapshot(self, tag):
        self.git("add", "-A")
        self.git("commit", "-qm", "fixture")
        self.git("tag", "-a", tag, "-m", "reviewed")

    def client(self, *args, cwd=None):
        return subprocess.run(["bash", str(SCRIPT), *args], cwd=cwd or self.repo, env=self.env,
                              capture_output=True, text=True, timeout=10)

    def reject(self, *args, **kwargs):
        self.assertNotEqual(self.client(*args, **kwargs).returncode, 0, args)
        self.assertFalse(self.log.exists(), args)

    def test_check_and_activation_send_only_reviewed_blobs_once(self):
        sha = self.git("rev-parse", "HEAD")
        # A clean status alone cannot prove the working copies match the tag.
        for name in ("activate.py", *FILES):
            self.git("update-index", "--assume-unchanged", f"deploy/nuri/{name}")
            (self.nuri / name).write_text("working copy")
        for host, flags, apply in ((HOST, [], False), ("192.0.2.8", ["--activate"], True)):
            with self.subTest(host=host):
                result = self.client(*flags, host, TAG)
                self.assertEqual(result.returncode, 0, result.stderr)
                args, program, fido = json.loads(self.log.read_text())
                self.log.unlink()
                self.assertEqual(fido, [])
                self.assertEqual(args, [
                    "-T", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no",
                    "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes",
                    "-o", "ControlMaster=no", "-o", "ControlPath=none",
                    "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", host, "python3 -I -",
                ])
                self.assertEqual(program, f"{SOURCE}\nbootstrap({TAG!r}, {sha!r}, {apply!r}, {FILES!r})\n")

    def test_invalid_arguments_never_connect(self):
        for args in ((), (HOST,), (HOST, TAG, "--activate"), ("--apply", HOST, TAG),
                     ("--activate", "--activate", HOST, TAG)):
            self.reject(*args)
        for host in ("", "-oProxyCommand=false", "user@host", "a b", "a;false", "$(false)",
                     "a\n", "host:22", "a..b", "192.0.2.999"):
            self.reject("--activate", host, TAG)
        for tag in ("402-v01.2.3", "402-v1x2x3", TAG + "-rc1", TAG + "$(false)", "v1.2.3"):
            self.git("tag", tag)  # Even a matching Git ref is not a stable release.
            self.reject(HOST, tag)

    def test_requires_clean_root_and_exact_local_tag(self):
        self.reject(HOST, TAG, cwd=self.nuri)
        for branch in ("402-v1.0.0", "refs/tags/402-v1.0.0"):
            self.git("branch", branch)
            self.reject(HOST, "402-v1.0.0")
        (self.repo / "new").touch()
        self.reject(HOST, TAG)
        (self.repo / "new").unlink()
        (self.nuri / "other").write_text("edited")
        self.reject(HOST, TAG)
        self.git("add", ".")
        self.reject(HOST, TAG)
        self.git("commit", "-qm", "ahead")
        self.reject(HOST, TAG)

    def test_failed_gathering_never_connects(self):
        timer = self.nuri / "nuri-router-release.timer"
        timer.unlink()
        self.snapshot("402-v1.0.0")
        self.reject("--activate", HOST, "402-v1.0.0")
        timer.write_bytes(b"\xff")
        self.snapshot("402-v1.0.1")
        self.reject("--activate", HOST, "402-v1.0.1")

    def test_ssh_failure_is_returned_without_retry(self):
        self.env["SSH_EXIT"] = "23"
        self.assertEqual(self.client("--activate", "router", TAG).returncode, 23)
        self.assertEqual(len(self.log.read_text().splitlines()), 1)


if __name__ == "__main__":
    unittest.main()
