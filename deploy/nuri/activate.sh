#!/usr/bin/env bash
set -euo pipefail
unset FIDO2_DEVICE_INDEX FIDO2_PCSC_INDEX
export GIT_NO_LAZY_FETCH=1 GIT_NO_REPLACE_OBJECTS=1 GIT_OPTIONAL_LOCKS=0

exec python3 -I - "$@" <<'PY'
import ipaddress
import re
import subprocess
import sys

args = sys.argv[1:]
apply = args[:1] == ["--activate"]
if apply:
    args.pop(0)
if len(args) != 2:
    sys.exit("Usage: bash deploy/nuri/activate.sh [--activate] HOST 402-vX.Y.Z")
host, tag = args
label = re.compile(r"[A-Za-z0-9](?:[A-Za-z0-9_-]{0,61}[A-Za-z0-9])?")
if len(host) > 253 or not all(label.fullmatch(part) for part in host.split(".")):
    sys.exit("Invalid SSH host")
if re.fullmatch(r"[0-9.]+", host):
    try:
        ipaddress.IPv4Address(host)
    except ValueError:
        sys.exit("Invalid IPv4 address")
if not re.fullmatch(r"402-v(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}", tag):
    sys.exit("Invalid release tag")


def git(*args):
    try:
        return subprocess.check_output(["git", *args]).decode("utf-8")
    except (subprocess.CalledProcessError, UnicodeDecodeError):
        sys.exit("Cannot read the reviewed release from local Git")


if (git("rev-parse", "--show-prefix").strip() or
        git("status", "--porcelain", "-uall", "--ignore-submodules=none")):
    sys.exit("Run from the root of a clean checkout")
# Resolve the exact ref first: rev-parse alone can fall back to a branch.
object_id = git("show-ref", "--verify", "--hash", f"refs/tags/{tag}").strip()
sha = git("rev-parse", "--verify", object_id + "^{commit}").strip()
if not re.fullmatch(r"[0-9a-f]{40}", sha) or sha != git("rev-parse", "--verify", "HEAD").strip():
    sys.exit("HEAD must match the reviewed release tag")

# Finish gathering every public blob before opening the single connection.
prefix = f"{sha}:deploy/nuri/"
source = git("show", prefix + "activate.py")
files = {name: git("show", prefix + name) for name in (
    "release.py", "nuri-router-release.service", "nuri-router-release.timer",
)}
program = f"{source}\nbootstrap({tag!r}, {sha!r}, {apply!r}, {files!r})\n"
ssh = [
    "ssh", "-T", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no",
    "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes",
    "-o", "ControlMaster=no", "-o", "ControlPath=none",
    "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", host, "python3 -I -",
]
sys.exit(subprocess.run(ssh, input=program.encode("utf-8")).returncode)
PY
