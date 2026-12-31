#!/usr/bin/env bash
# Nuri router self-improvement loop: zero human decisions, fail closed.
#
# Daily at 04:00 UTC (see /etc/cron.d/nuri-auto-improve) this script:
#   1. probes every enabled model and auto-disables one that fails 3 probes in
#      a row, never the last enabled route for a capability class it serves
#      (#410); a model this loop disabled is re-enabled after 3 passing probes;
#   2. re-measures the pool with bench/nuri/eval_model.py and writes measured
#      quality, speed and cost into config/nuri-models.yaml; the scorer must
#      mount that directory at /config (NURI_CONFIG_DIR in .env.prod) and
#      hot-reloads it, otherwise the loop refuses to change the pool (#297);
#   3. retrains the difficulty model into a NEW immutable artifact version when
#      new labelled rows appear under /opt/nuri-router/training/labelled;
#   4. promotes that version only when the holdout gate and the route-latency
#      budget pass, otherwise keeps the current version; the served version is
#      NURI_ARTIFACT_VERSION in .env.prod, and the scorer is recreated from the
#      active release's Compose file, never from a copy on this host (#281);
#   5. rolls back to the previous artifact version when the daily health test
#      fails after a promote, or collapse_warning stays true for two days in a
#      row; the snapshot's pool config is restored only when its manifest
#      proves the snapshot came from the pool the scorer serves now (#321),
#      otherwise only the artifact version is recovered;
#   6. appends a 10-line summary to reports/auto-YYYY-MM-DD.md.
#
# Every step is idempotent and fails closed: a failed step changes nothing.
# The operator token is read from .env.prod and is never printed.
# Stop the loop with: rm /etc/cron.d/nuri-auto-improve
set -uo pipefail

ROOT=${NURI_ROOT:-/opt/nuri-router}
BASE_URL=${NURI_BASE_URL:-http://127.0.0.1:8080}
SCORER_CONTAINER=${NURI_SCORER_CONTAINER:-nuri-router-nuri-scorer-1}
PG_CONTAINER=${NURI_PG_CONTAINER:-nuri-router-postgres-1}
COMPOSE_PROJECT=${NURI_COMPOSE_PROJECT:-nuri-router}
MEASURE_LIMIT=${NURI_MEASURE_LIMIT:-4}
MEASURE_CONCURRENCY=${NURI_MEASURE_CONCURRENCY:-2}
MIN_MEASURE_SAMPLES=${NURI_MIN_MEASURE_SAMPLES:-3}
MAX_P95_MS=${NURI_PROMOTE_MAX_P95_MS:-50}
MIN_HOLDOUT_ROWS=${NURI_MIN_HOLDOUT_ROWS:-300}
PROBE_TIMEOUT=${NURI_PROBE_TIMEOUT:-120}
PROMOTE_WAIT_S=${NURI_PROMOTE_WAIT_S:-150}
KEEP_HISTORY=${NURI_KEEP_HISTORY:-5}
PI_EMBED_BUDGET_S=${NURI_PI_EMBED_BUDGET_S:-900}
TRAIN_CPUS=${NURI_TRAIN_CPUS:-1}
TRAIN_MEMORY=${NURI_TRAIN_MEMORY:-3g}

CONFIG="$ROOT/config/nuri-models.yaml"
ENV_FILE="$ROOT/.env.prod"
RELEASE_STATE=${NURI_RELEASE_STATE:-/var/lib/nuri-router-release/current.json}
# The release owns the Compose file. Serve the scorer from the stack of the
# release the updater activated; before that migration, from the checkout.
if [ -f "$RELEASE_STATE" ]; then
  COMPOSE="$(python3 - "$RELEASE_STATE" <<'PY'
import json
import pathlib
import sys

try:
    sha = json.loads(pathlib.Path(sys.argv[1]).read_text(encoding="utf-8"))["sha"]
except (OSError, ValueError, KeyError):
    raise SystemExit("auto-improve: release state is unreadable")
compose = pathlib.Path(sys.argv[1]).parent / "stack" / sha / "deploy/nuri/docker-compose.prod.yml"
if not compose.is_file():
    raise SystemExit("auto-improve: the active release has no Compose file")
print(compose)
PY
)" || exit 1
else
  COMPOSE="$ROOT/deploy/nuri/docker-compose.prod.yml"
fi
STATE_DIR="$ROOT/state"
STATE="$STATE_DIR/auto-improve.json"
HISTORY="$ROOT/history"
TRAINING="$ROOT/training"
REPORTS="$ROOT/reports"
ARTIFACTS="$ROOT/sidecars/nuri-scorer/artifacts"
DATE="$(date -u +%F)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

STATUS="ok"
PROBE_LINE="skipped"
POOL_LINE="no change"
MEASURE_LINE="skipped"
LABEL_LINE="skipped"
PI_LINE="skipped"
RETRAIN_LINE="skipped"
PROMOTE_LINE="kept current version"
HEALTH_LINE="unknown"
ROLLBACK_LINE="none"
CURRENT_VERSION=""

mkdir -p /var/lock "$STATE_DIR" "$HISTORY" "$REPORTS" "$TRAINING/labelled"
chmod 700 "$TRAINING"
exec 9>/var/lock/nuri-auto-improve.lock
flock -n 9 || { echo "auto-improve already running"; exit 0; }

set -a
# shellcheck source=/dev/null
. "$ENV_FILE"
set +a
TOKEN="${NURI_OPERATOR_TOKEN:-}"

cat > "$WORK/nuri_auto.py" <<'PY'
"""Shared helpers for the Nuri auto-improve loop (stdlib + PyYAML only)."""

from __future__ import annotations

import hashlib
import json
import os
import pathlib
import re
import tempfile

import yaml

VERSION = re.compile(r"v(\d+)\.(\d+)\.(\d+)")


def load_state(path):
    try:
        data = json.loads(pathlib.Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        data = {}
    if not isinstance(data, dict):
        data = {}
    for key, default in (
        ("models", {}),
        ("consumed_labelled", {}),
        ("collapse_days", []),
        ("candidate_version", None),
        ("last_promote", None),
        ("last_rollback", None),
        ("last_run", None),
    ):
        data.setdefault(key, default)
    return data


def save_state(path, state):
    write_atomic_text(path, json.dumps(state, indent=2, sort_keys=True) + "\n", 0o600)


def write_atomic_text(path, text, mode=0o644):
    target = pathlib.Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    handle = tempfile.NamedTemporaryFile(
        "w", encoding="utf-8", dir=str(target.parent), prefix=target.name + ".", delete=False
    )
    with handle:
        handle.write(text)
    os.chmod(handle.name, mode)
    os.replace(handle.name, target)


def load_config(path):
    payload = yaml.safe_load(pathlib.Path(path).read_text(encoding="utf-8"))
    if not isinstance(payload, dict) or not isinstance(payload.get("models"), dict) or not payload["models"]:
        raise ValueError("model config must contain a non-empty models mapping")
    return payload


# Capability classes the nightly probe can hide (#410): the probe is a text
# completion, so a passing text probe elsewhere proves nothing about image
# input or tool use. Classes come from the pool entry's own metadata and never
# from a model ID. Two directions, both fail closed:
#   - target classes (capability_classes): an entry that declares nothing, or
#     a declaration the pool cannot classify, is unknown and serves every
#     class, so text-only evidence can never justify removing the last route
#     for a class the pool cannot describe.
#   - peer coverage (confirmed_classes): only a well-formed declaration
#     confirms a replacement (covering `text` by default, plus `image`/`tools`
#     for the tokens it recognizes and a positive measured tool skill); an
#     unknown or malformed peer confirms nothing at all. With every entry
#     undeclared (today's pool) no failing model can ever be auto-disabled.
#     #577: no pool field or catalog fact is an authoritative class source today
#     (`capability`/`skills` are quality; the catalog records only negative
#     ImageInput/ToolUse facts). A class is declared by an explicit list on
#     the entry, backed by evidence in the pool PR; see deploy/nuri/README.md.
#     One exception, kept from #511: a positive `skills.tools` confirms `tools`
#     only on an entry that already carries a valid list, so it extends a
#     declaration and never replaces one (an undeclared entry with the same
#     score confirms nothing). Because the score is a quality number, a pool PR
#     that adds a list to an entry with a positive `skills.tools` must record
#     tool evidence for that entry; otherwise the bench score alone stands in
#     for verification. Pin both halves before touching `confirmed_classes`.
CAPABILITY_CLASSES = ("text", "tools", "image")
_IMAGE_CAPABILITY_TOKENS = {"image", "images", "vision", "multimodal", "omni", "video"}
_TOOL_CAPABILITY_TOKENS = {"tool", "tools", "tooluse", "functioncalling", "functions"}
_TEXT_CAPABILITY_TOKENS = {"text", "general", "chat", "completion"}


def _capability_token(value):
    return re.sub(r"[^a-z0-9]", "", value.lower())


def _positive_number(value):
    return isinstance(value, (int, float)) and not isinstance(value, bool) and value > 0


def _measured_tool_skill(entry):
    skills = entry.get("skills")
    return isinstance(skills, dict) and _positive_number(skills.get("tools"))


def confirmed_classes(entry):
    """Classes an entry explicitly declares; unknown declarations confirm none."""
    if not isinstance(entry, dict):
        return set()
    declared = entry.get("capabilities", entry.get("input_capabilities"))
    if not isinstance(declared, (list, tuple, set)) or not declared:
        return set()
    classes = {"text"}
    for token in declared:
        if not isinstance(token, str) or not token.strip():
            return set()
        compact = _capability_token(token)
        if compact in _IMAGE_CAPABILITY_TOKENS:
            classes.add("image")
        elif compact in _TOOL_CAPABILITY_TOKENS:
            classes.add("tools")
        elif compact not in _TEXT_CAPABILITY_TOKENS:
            return set()
    if _measured_tool_skill(entry):
        classes.add("tools")
    return classes


def capability_classes(entry):
    """The capability classes a pool entry serves; unknown serves every class."""
    every = set(CAPABILITY_CLASSES)
    if not isinstance(entry, dict):
        return every
    declared = entry.get("capabilities", entry.get("input_capabilities"))
    if not isinstance(declared, (list, tuple, set)) or not declared:
        return every
    # A well-formed declaration always confirms at least text.
    return confirmed_classes(entry) or every


def last_route_classes(config, model):
    """Classes for which `model` is the only enabled route left in the pool.

    Only peers with confirmed coverage of a class count as its replacement;
    an unknown peer cannot stand in for a known capability.
    """
    models = config.get("models") if isinstance(config, dict) else {}
    models = models if isinstance(models, dict) else {}
    entry = models.get(model)
    classes = capability_classes(entry)
    counts = {name: 0 for name in classes}
    for name, other in models.items():
        if name == model or not isinstance(other, dict) or other.get("enabled") is not True:
            continue
        for shared in confirmed_classes(other) & classes:
            counts[shared] += 1
    return sorted(name for name, count in counts.items() if count == 0)


def write_config(path, config):
    target = pathlib.Path(path)
    mode = target.stat().st_mode & 0o777 if target.exists() else 0o644
    write_atomic_text(path, yaml.safe_dump(config, sort_keys=False, allow_unicode=True), mode)


def _nonnegative_int(value):
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        return None
    return value


def graded_answers(summary):
    """Count valid graded answers in one eval-report model summary (#392).

    ``succeeded`` counts inference answers, not grades: a row whose judges fail
    is ungraded, never a zero grade and never valid evidence. Reports after the
    graded/ungraded split carry ``graded``; only a report that predates those
    fields (legacy, none of the split counters present) falls back to
    ``succeeded``. A present but malformed or contradictory count (not a
    non-negative integer, or greater than ``succeeded``), and a partial report
    with split counters but no ``graded``, is inconsistent evidence and counts
    as zero.
    """
    if not isinstance(summary, dict):
        return 0
    if "graded" not in summary:
        if any(
            key in summary
            for key in ("ungraded", "judge_failures", "incomplete_answers", "missing_finish_metadata")
        ):
            return 0
        return _nonnegative_int(summary.get("succeeded")) or 0
    graded = _nonnegative_int(summary.get("graded"))
    if graded is None:
        return 0
    if "succeeded" in summary:
        succeeded = _nonnegative_int(summary.get("succeeded"))
        if succeeded is None or graded > succeeded:
            return 0
    return graded


def sha256_file(path):
    digest = hashlib.sha256()
    with pathlib.Path(path).open("rb") as handle:
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def artifact_version(path):
    """The NURI_ARTIFACT_VERSION an env-format file sets, or nothing."""
    return env_value(path, "NURI_ARTIFACT_VERSION")


def snapshot_path(history, snapshot):
    """The recorded snapshot's directory, or None when the name cannot be trusted.

    The name comes from the state file, so it is untrusted input: it must be one
    non-empty path component whose resolved path stays strictly inside the
    history directory. Neither `..` nor a symlink may lead a rollback to a
    snapshot outside it (#320).
    """
    if not isinstance(snapshot, str) or not snapshot:
        return None
    if snapshot in (".", "..") or "/" in snapshot or "\\" in snapshot or "\x00" in snapshot:
        return None
    try:
        root = pathlib.Path(history).resolve()
        resolved = (root / snapshot).resolve()
    except (OSError, ValueError):
        return None
    if resolved == root or not resolved.is_relative_to(root):
        return None
    return resolved


def env_value(path, key):
    pattern = re.compile(r"^\s*(?:export\s+)?%s=(.*)$" % re.escape(key))
    try:
        lines = pathlib.Path(path).read_text(encoding="utf-8").splitlines()
    except OSError:
        return ""
    for line in lines:
        match = pattern.match(line)
        if match:
            return match.group(1).strip().strip("\"'")
    return ""


def set_env_value(path, key, value):
    """Replace or append KEY=value in an env file; every other line and the mode stay."""
    target = pathlib.Path(path)
    pattern = re.compile(r"^\s*(?:export\s+)?%s=.*$" % re.escape(key))
    lines = target.read_text(encoding="utf-8").splitlines(keepends=True)
    line = "%s=%s\n" % (key, value)
    for index, existing in enumerate(lines):
        if pattern.match(existing.rstrip("\n")):
            lines[index] = line
            break
    else:
        if lines and not lines[-1].endswith("\n"):
            lines[-1] += "\n"
        lines.append(line)
    write_atomic_text(target, "".join(lines), target.stat().st_mode & 0o777)


def scorer_compose_config(compose, env_file):
    """The scorer service as Compose resolves it. Never printed: it may hold settings."""
    import subprocess

    result = subprocess.run(
        ["docker", "compose", "-p", "nuri-router", "-f", str(compose), "--env-file", str(env_file),
         "config", "--format", "json"],
        capture_output=True, text=True, check=False,
    )
    if result.returncode != 0:
        raise ValueError("compose could not resolve the scorer service")
    return json.loads(result.stdout)["services"]["nuri-scorer"]


def served_version(compose, env_file):
    """The artifact version the next scorer recreate serves, from the env file's values."""
    version = scorer_compose_config(compose, env_file)["environment"]["NURI_ARTIFACT_VERSION"]
    if not VERSION.fullmatch(version):
        raise ValueError("the scorer's NURI_ARTIFACT_VERSION is not a version")
    return version


def artifacts_mount(compose, env_file):
    """The host directory Compose mounts into the scorer as /app/artifacts."""
    for volume in scorer_compose_config(compose, env_file).get("volumes", []):
        if volume.get("target") == "/app/artifacts":
            return volume.get("source", "")
    return ""


def config_mount(compose, env_file):
    """The host directory Compose mounts into the scorer as /config, the pool it serves."""
    for volume in scorer_compose_config(compose, env_file).get("volumes", []):
        if volume.get("target") == "/config":
            return volume.get("source", "")
    return ""


def running_config_mount(container):
    """(running, /config mounts) of the scorer container as Docker actually runs it.

    Only mount type/source pairs and the running flag are read: the container's
    environment is never fetched, so credentials cannot leak through this path.
    """
    import subprocess

    result = subprocess.run(
        ["docker", "inspect", container, "--format",
         '{{if not .State.Running}}not-running{{"\\n"}}{{end}}'
         '{{range .Mounts}}{{if eq .Destination "/config/nuri-models.yaml"}}shadowed{{"\\n"}}'
         '{{else if eq .Destination "/config"}}{{.Type}} {{.Source}}{{"\\n"}}{{end}}{{end}}'],
        capture_output=True, text=True, check=False,
    )
    if result.returncode != 0:
        raise ValueError("could not inspect the scorer container %s" % container)
    lines = [line.strip() for line in result.stdout.splitlines() if line.strip()]
    if "shadowed" in lines:
        raise ValueError("the running pool is shadowed by a separate /config/nuri-models.yaml mount")
    running = "not-running" not in lines
    mounts = []
    for line in lines:
        if line == "not-running":
            continue
        kind, _, source = line.partition(" ")
        mounts.append({"type": kind, "source": source})
    return running, mounts


def json_field(path, key, default=""):
    try:
        payload = json.loads(pathlib.Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return default
    value = payload.get(key, default)
    if isinstance(value, str):
        return value
    if isinstance(value, bool):
        return str(value)
    if isinstance(value, list):
        return ", ".join(str(item) for item in value) or default
    return str(value)
PY

field() {
  python3 - "$WORK" "$1" "$2" <<'PY'
import os
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

print(na.json_field(os.path.join(sys.argv[1], sys.argv[2]), sys.argv[3]))
PY
}

training_report() {
  python3 - "$WORK" "$REPORTS/training-$DATE.md" "$DATE" "$CURRENT_VERSION" "$PROMOTE_LINE" <<'PY'
import json
import pathlib
import sys

work = pathlib.Path(sys.argv[1])
target, date, current, promote = pathlib.Path(sys.argv[2]), sys.argv[3], sys.argv[4], sys.argv[5]


def load(name):
    try:
        return json.loads((work / name).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}


trained, gate, corpus = load("retrain.json"), load("gate.json"), load("pi-corpus.json")
lines = [
    "# Nuri training %s" % date,
    "",
    "Rows used: %s (base corpus %s, Pi corpus %s, labelled %s)"
    % (
        trained.get("rows", "none"),
        trained.get("corpus_rows", 0),
        trained.get("pi_rows", 0),
        trained.get("labelled_rows", 0),
    ),
    "Pi corpus: %s" % (corpus.get("line") or "not run"),
    "Artifact created: %s" % (trained.get("version") or "none"),
    "Gate: %s" % ("passed" if gate.get("allowed") else "rejected" if gate else "not run"),
    "Holdout rows: %s" % gate.get("rows", "n/a"),
    "Candidate holdout MAE: %s" % gate.get("candidate_mae", "n/a"),
    "%s holdout MAE: %s" % (current, gate.get("current_mae", "n/a")),
    "Bootstrap baseline MAE: %s" % gate.get("baseline_mae", "n/a"),
    "Route p95: %s ms (budget 50 ms)" % gate.get("p95_route_ms", "n/a"),
    "Promoted: %s" % promote,
    "",
]
target.write_text("\n".join(lines), encoding="utf-8")
PY
}

report() {
  {
    echo "# Nuri auto-improve $DATE — $STATUS"
    echo "Probes: $PROBE_LINE"
    echo "Pool changes: $POOL_LINE"
    echo "Measure: $MEASURE_LINE"
    echo "Label: $LABEL_LINE"
    echo "Pi corpus: $PI_LINE"
    echo "Retrain: $RETRAIN_LINE"
    echo "Promote: $PROMOTE_LINE"
    echo "Health: $HEALTH_LINE"
    echo "Rollback: $ROLLBACK_LINE"
    echo "History: $(find "$HISTORY" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l | tr -d ' ') snapshots in $HISTORY"
    echo "Next run: $(date -u -d '+1 day' +%F) 04:00 UTC"
  } >> "$REPORTS/auto-$DATE.md"
  training_report
  tail -12 "$REPORTS/auto-$DATE.md"
}

scorer_ready() {
  docker exec "$SCORER_CONTAINER" python -c \
    "import urllib.request,sys;sys.stdout.write(urllib.request.urlopen('http://127.0.0.1:8090/readyz',timeout=5).read().decode())" \
    2>/dev/null || echo '{}'
}

ready_field() {
  printf '%s' "$1" | python3 -c 'import json,sys
try:
    payload = json.load(sys.stdin)
except Exception:
    payload = {}
value = payload.get(sys.argv[1])
print("" if value is None else str(value))' "$2"
}

recreate_scorer() {
  # Compose lets the shell win over --env-file, and the shell still holds the
  # values sourced at startup; the env file is the only source of the two keys.
  env -u NURI_ARTIFACT_VERSION -u NURI_ARTIFACTS_DIR \
    docker compose -p "$COMPOSE_PROJECT" -f "$COMPOSE" --env-file "$ENV_FILE" \
    up -d --no-build nuri-scorer >>"$WORK/compose.log" 2>&1
}

wait_for_version() {
  local want="$1" waited=0 ready artifact
  while [ "$waited" -lt "$PROMOTE_WAIT_S" ]; do
    ready="$(scorer_ready)"
    artifact="$(ready_field "$ready" artifact_id)"
    if [ "$artifact" = "$want" ]; then
      return 0
    fi
    sleep 5
    waited=$((waited + 5))
  done
  return 1
}

restore_snapshot() {
  python3 - "$WORK" "$1" "$CONFIG" "$ENV_FILE" "$COMPOSE" "$HISTORY" <<'PY'
import json
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

work = pathlib.Path(sys.argv[1])
snap = pathlib.Path(sys.argv[2])
config, env_file, compose = pathlib.Path(sys.argv[3]), pathlib.Path(sys.argv[4]), sys.argv[5]
# Defence in depth behind the caller's name check: the snapshot handed to a
# rollback must be a directory immediately inside $HISTORY and stay there once
# symlinks are resolved, so an escaping name restores nothing (#320).
try:
    history_root = pathlib.Path(sys.argv[6]).resolve()
    resolved_snap = snap.resolve()
except (OSError, ValueError):
    raise SystemExit("snapshot path cannot be resolved: %s" % snap)
if resolved_snap == history_root or resolved_snap.parent != history_root:
    raise SystemExit("snapshot is outside the history directory: %s" % snap)
snap = resolved_snap
if not (snap / "nuri-models.yaml").is_file() or not (snap / "scorer.env").is_file():
    raise SystemExit("snapshot is incomplete: %s" % snap)
version = na.artifact_version(snap / "scorer.env")
if not version:
    raise SystemExit("snapshot has no artifact version: %s" % snap)

# The manifest is a record, never trusted by itself: the snapshot config must
# hash to what it names and must have been taken from the pool the scorer
# serves now, so a snapshot from another pool-ownership period cannot overwrite
# the live pool (#321).
try:
    manifest = json.loads((snap / "manifest.json").read_text(encoding="utf-8"))
except (OSError, ValueError):
    manifest = {}
if not isinstance(manifest, dict):
    manifest = {}
hash_ok = manifest.get("config_sha256") == na.sha256_file(snap / "nuri-models.yaml")
try:
    current_mount = na.config_mount(compose, env_file)
except (OSError, ValueError, KeyError):
    current_mount = ""
# Manifest values are untrusted JSON: anything but a string is not a mount.
if not isinstance(current_mount, str):
    current_mount = ""
recorded = manifest.get("config_mount")
recorded_mount = recorded if isinstance(recorded, str) else ""
mount_ok = False
if current_mount and recorded_mount:
    try:
        mount_ok = pathlib.Path(recorded_mount).resolve() == pathlib.Path(current_mount).resolve()
    except (ValueError, OSError):
        mount_ok = False
reasons = []
if not hash_ok:
    reasons.append("config hash does not match its manifest")
if not mount_ok:
    reasons.append("snapshot pool mount does not match the served pool")
config_state = "refused" if reasons else "restored"
if config_state == "restored":
    na.write_atomic_text(
        config, (snap / "nuri-models.yaml").read_text(encoding="utf-8"), config.stat().st_mode & 0o777
    )
# Artifact recovery stays reachable when the pool overwrite is refused: the
# snapshot's served artifact version still returns to the env file.
na.set_env_value(env_file, "NURI_ARTIFACT_VERSION", version)
(work / "restore.json").write_text(
    json.dumps({"config": config_state, "config_reason": "; ".join(reasons)}), encoding="utf-8"
)
print(version)
PY
}

rollback_to() {
  local snap="$1" reason="$2" version config_state config_reason
  if ! version="$(restore_snapshot "$snap")"; then
    STATUS="rollback failed"
    ROLLBACK_LINE="could not restore $snap ($reason)"
    return 1
  fi
  config_state="$(field restore.json config)"
  config_reason="$(field restore.json config_reason)"
  if recreate_scorer && wait_for_version "$version"; then
    if [ "$config_state" = "restored" ]; then
      ROLLBACK_LINE="reverted to $version and its pool config ($reason)"
    else
      STATUS="partial rollback"
      ROLLBACK_LINE="reverted to $version; pool config NOT restored ($config_reason) ($reason)"
    fi
  else
    STATUS="rollback failed"
    if [ "$config_state" = "restored" ]; then
      ROLLBACK_LINE="restored $version but the scorer did not come back ($reason)"
    else
      ROLLBACK_LINE="restored $version but the scorer did not come back; pool config NOT restored ($config_reason) ($reason)"
    fi
  fi
  python3 - "$WORK" "$STATE" "$version" "$reason" <<'PY'
import sys
from datetime import datetime, timezone

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

state = na.load_state(sys.argv[2])
state["last_promote"] = None
state["candidate_version"] = None
state["last_rollback"] = {
    "version": sys.argv[3],
    "reason": sys.argv[4],
    "at": datetime.now(timezone.utc).isoformat(),
}
na.save_state(sys.argv[2], state)
PY
  return 0
}

# --- 5. health check and automatic rollback ---------------------------------
# A function, so the pool mount guard can run it before it aborts (#320): a
# refused mount must not strand an artifact an earlier run promoted.
health_check() {
  LATEST_REPORT="$(find "$REPORTS" -maxdepth 1 -name '[0-9]*.json' 2>/dev/null | sort | tail -1)"
  READY_NOW="$(scorer_ready)"
  COLLAPSE_NOW="$(ready_field "$READY_NOW" collapse_warning)"
  python3 - "$WORK" "$STATE" "$LATEST_REPORT" "$COLLAPSE_NOW" "$DATE" "$HISTORY" > "$WORK/health.json" <<'PY'
import json
import pathlib
import sys
from datetime import date

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

state_path, report_path, collapse_now, today = sys.argv[2], sys.argv[3], sys.argv[4] == "True", sys.argv[5]
state = na.load_state(state_path)
daily = {}
if report_path and pathlib.Path(report_path).is_file():
    try:
        payload = json.loads(pathlib.Path(report_path).read_text(encoding="utf-8"))
        daily = {
            "date": payload.get("date") or "",
            "status": payload.get("status") or "",
            "collapse": bool((payload.get("collapse") or {}).get("warning")),
        }
    except (OSError, ValueError):
        daily = {}

days = [day for day in state.get("collapse_days", []) if isinstance(day, str)]
if collapse_now:
    if today not in days:
        days.append(today)
else:
    days = []
days = sorted(set(days))[-14:]
state["collapse_days"] = days

reasons = []
# Untrusted state: a last_promote that is not a mapping records no promotion.
promote = state.get("last_promote")
promote = promote if isinstance(promote, dict) else {}
if promote:
    if daily.get("date") and daily["date"] >= str(promote.get("at", ""))[:10] and daily.get("status") == "fail":
        reasons.append("daily health test failed after the promote")
    if len(days) >= 2 and (date.fromisoformat(days[-1]) - date.fromisoformat(days[-2])).days == 1:
        reasons.append("collapse_warning true two days in a row")
na.save_state(state_path, state)

# Only a contained snapshot may be restored; its resolved path is what the
# rollback is handed, never the recorded name itself (#320).
snapshot = na.snapshot_path(sys.argv[6], promote.get("snapshot"))

line = "daily %s %s; collapse now %s" % (
    daily.get("date") or "none",
    daily.get("status") or "unknown",
    "true" if collapse_now else "false",
)
print(
    json.dumps(
        {
            "line": line,
            "rollback": bool(reasons),
            "reason": "; ".join(reasons),
            "snapshot": str(snapshot) if snapshot is not None else "",
        }
    )
)
PY
  HEALTH_LINE="$(field health.json line)"
  if [ "$(field health.json rollback)" = "True" ]; then
    SNAPSHOT_PATH="$(field health.json snapshot)"
    if [ -n "$SNAPSHOT_PATH" ] && [ -d "$SNAPSHOT_PATH" ]; then
      rollback_to "$SNAPSHOT_PATH" "$(field health.json reason)"
    else
      STATUS="rollback skipped"
      ROLLBACK_LINE="no snapshot left for $(field health.json reason)"
    fi
  fi
}

# --- guard: the router must be serving before anything is changed -------------
ROUTER_CODE="$(curl -s -o /dev/null -m 15 -w '%{http_code}' "$BASE_URL/readyz" || true)"
if [ "$ROUTER_CODE" != "200" ] || [ -z "$TOKEN" ]; then
  STATUS="aborted"
  PROBE_LINE="router not ready (http ${ROUTER_CODE:-000}) or token missing; nothing changed"
  HEALTH_LINE="router readyz ${ROUTER_CODE:-000}"
  report
  exit 0
fi

# --- guard: the scorer must serve the pool this loop writes -------------------
# A release mounts its own config directory. Probe disables and measured
# profiles written under $ROOT/config reach the scorer only while the env file
# points the release's /config mount at that directory; editing a copy nothing
# serves is a silent no-op (#297), so refuse before anything is changed.
# Before a release the checkout's Compose file resolves its default to the same
# directory, so that path keeps working unchanged.
# A Compose resolution failure is not a missing mount: the mount is unknown, so
# the report says so instead of sending the operator after NURI_CONFIG_DIR (#319).
if ! python3 - "$WORK" "$COMPOSE" "$ENV_FILE" "$CONFIG" "$SCORER_CONTAINER" <<'PY'
import json
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

work = pathlib.Path(sys.argv[1])
compose, env_file, config = sys.argv[2], sys.argv[3], pathlib.Path(sys.argv[4])
container = sys.argv[5]
pool = config.parent.resolve()


def reason(value):
    """Why the guard refused, as a fixed token: never Compose output or settings."""
    (work / "pool_guard.json").write_text(json.dumps({"reason": value}), encoding="utf-8")


try:
    mount = na.config_mount(compose, env_file)
except (OSError, ValueError, KeyError) as exc:
    reason("unresolved")
    raise SystemExit(
        "compose did not resolve the scorer service (%s); nothing changed" % type(exc).__name__
    )
if not mount or pathlib.Path(mount).resolve() != pool:
    reason("mismatch")
    raise SystemExit(
        "compose file mounts %s, not %s, into the scorer; set NURI_CONFIG_DIR=%s in %s"
        % (mount or "nothing", config.parent, config.parent, env_file)
    )
# The rendered Compose can disagree with the running scorer (#318): the env file
# may have changed since the container was created, so the running container's
# own /config mount decides whether a pool write reaches the scorer.
try:
    running, mounts = na.running_config_mount(container)
except ValueError as exc:
    reason("running-container")
    raise SystemExit("%s; nothing changed" % exc)
except OSError as exc:
    reason("running-container")
    raise SystemExit(
        "could not inspect the running scorer %s (%s); nothing changed"
        % (container, type(exc).__name__)
    )
if not running:
    reason("not-running")
    raise SystemExit(
        "scorer container %s is not running; recreate it from the active release; nothing changed"
        % container
    )
if len(mounts) > 1:
    reason("ambiguous")
    raise SystemExit(
        "ambiguous: scorer container %s has %d /config mounts; nothing changed"
        % (container, len(mounts))
    )
if not mounts:
    reason("no-config-mount")
    raise SystemExit(
        "the running scorer mounts nothing at /config; recreate the scorer from the active release;"
        " nothing changed"
    )
source = mounts[0]["source"]
if mounts[0]["type"] != "bind" or not source or pathlib.Path(source).resolve() != pool:
    reason("stale-mount")
    raise SystemExit(
        "the running scorer mounts %s at /config, not %s; recreate the scorer from the active release;"
        " nothing changed" % (source or mounts[0]["type"], pool)
    )
PY
then
  STATUS="aborted"
  case "$(field pool_guard.json reason)" in
    mismatch)
      POOL_LINE="the scorer does not mount $ROOT/config; set NURI_CONFIG_DIR=$ROOT/config in $ENV_FILE; nothing changed"
      ;;
    unresolved)
      POOL_LINE="compose did not resolve the scorer service; the pool mount is unknown, not missing; check $COMPOSE and $ENV_FILE; nothing changed"
      ;;
    *)
      POOL_LINE="the running scorer does not serve $ROOT/config; recreate the scorer from the active release; nothing changed"
      ;;
  esac
  # The refusal must not strand an artifact an earlier run promoted (#320): the
  # post-promote health check runs first and rolls back when it must. #321 keeps
  # a snapshot taken under another mount off the live pool while the artifact
  # version still recovers. The loop still aborts before any snapshot, probe,
  # measurement, training or promotion.
  if python3 - "$WORK" "$STATE" "$HISTORY" <<'PY'
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

# Untrusted state: a last_promote that is not a mapping records no promotion,
# and only a snapshot contained in $HISTORY may be recovered (#320).
state = na.load_state(sys.argv[2])
state = state if isinstance(state, dict) else {}
promote = state.get("last_promote")
promote = promote if isinstance(promote, dict) else {}
snapshot = na.snapshot_path(sys.argv[3], promote.get("snapshot"))
raise SystemExit(0 if snapshot is not None and snapshot.is_dir() else 1)
PY
  then
    health_check
    # The refusal is still the outcome; only a recovery that did not fully
    # succeed outranks it.
    case "$STATUS" in
      "rollback failed" | "partial rollback") ;;
      *) STATUS="aborted" ;;
    esac
  fi
  report
  exit 0
fi

SCORER_IMAGE="$(docker inspect "$SCORER_CONTAINER" --format '{{.Config.Image}}' 2>/dev/null || true)"
[ -n "$SCORER_IMAGE" ] || SCORER_IMAGE="nuri-scorer:v0.2.0"

# --- snapshot: keep the last N pool configs and the served artifact version ---
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
SNAP="$HISTORY/$STAMP"
mkdir -p "$SNAP"
cp -p "$CONFIG" "$SNAP/nuri-models.yaml"
# Only the artifact version is snapshotted, never the env file: it holds credentials.
SERVED_VERSION="$(python3 - "$WORK" "$COMPOSE" "$ENV_FILE" "$SNAP" <<'PY'
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

version = na.served_version(sys.argv[2], sys.argv[3])
(pathlib.Path(sys.argv[4]) / "scorer.env").write_text(
    "NURI_ARTIFACT_VERSION=%s\n" % version, encoding="utf-8"
)
print(version)
PY
)"
if [ -z "$SERVED_VERSION" ]; then
  STATUS="aborted"
  PROBE_LINE="skipped"
  HEALTH_LINE="scorer artifact version unknown; nothing changed"
  report
  exit 0
fi
if [ -d "$ARTIFACTS/$SERVED_VERSION" ]; then
  cp -a "$ARTIFACTS/$SERVED_VERSION" "$SNAP/artifact"
fi
python3 - "$WORK" "$SNAP" "$STATE" "$KEEP_HISTORY" "$HISTORY" "$COMPOSE" "$ENV_FILE" <<'PY'
import json
import pathlib
import shutil
import sys
from datetime import datetime, timezone

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

snap, state_path, keep, history = (
    pathlib.Path(sys.argv[2]),
    sys.argv[3],
    int(sys.argv[4]),
    pathlib.Path(sys.argv[5]),
)
compose, env_file = sys.argv[6], sys.argv[7]
try:
    mount = na.config_mount(compose, env_file)
except (OSError, ValueError, KeyError):
    mount = ""
state = na.load_state(state_path)
manifest = {
    "created_at": datetime.now(timezone.utc).isoformat(),
    "artifact_version": na.artifact_version(snap / "scorer.env"),
    "config_sha256": na.sha256_file(snap / "nuri-models.yaml"),
    "config_mount": str(pathlib.Path(mount).resolve()) if mount else "",
}
na.write_atomic_text(snap / "manifest.json", json.dumps(manifest, indent=2, sort_keys=True) + "\n")
protected = (state.get("last_promote") or {}).get("snapshot")
snapshots = sorted((entry for entry in history.iterdir() if entry.is_dir()), reverse=True)
for entry in snapshots[keep:]:
    if entry.name != protected:
        shutil.rmtree(entry, ignore_errors=True)
state["last_run"] = manifest["created_at"]
na.save_state(state_path, state)
PY

# --- 1. probe every enabled model, plus every model this loop disabled -------
python3 - "$WORK" "$CONFIG" "$STATE" > "$WORK/probe_plan.json" <<'PY'
import json
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

config = na.load_config(sys.argv[2])
state = na.load_state(sys.argv[3])
models = [
    name
    for name, entry in config["models"].items()
    if isinstance(entry, dict)
    and (entry.get("enabled") is True or (state["models"].get(name) or {}).get("auto_disabled"))
]
print(json.dumps(models))
PY
mapfile -t PROBE_MODELS < <(python3 -c 'import json,sys;print("\n".join(json.load(open(sys.argv[1]))))' "$WORK/probe_plan.json")

index=0
for model in "${PROBE_MODELS[@]}"; do
  [ -n "$model" ] || continue
  printf '%s\n' "$model" >> "$WORK/probe_models.txt"
  python3 -c 'import json,sys;print(json.dumps({"model":sys.argv[1],"max_tokens":64,"messages":[{"role":"user","content":"Reply with the single word OK."}]}))' \
    "$model" > "$WORK/probe_$index.json"
  attempt=0
  while [ "$attempt" -lt 2 ]; do
    curl -s -m "$PROBE_TIMEOUT" -o "$WORK/probe_$index.out" -w '%{http_code} %{time_total}' \
      -X POST "$BASE_URL/v1/chat/completions" -H "Authorization: Bearer $TOKEN" \
      -H 'content-type: application/json' --data-binary "@$WORK/probe_$index.json" > "$WORK/probe_$index.meta"
    case "$(cut -d' ' -f1 "$WORK/probe_$index.meta")" in
      200) break ;;
      402)
        STATUS="aborted"
        PROBE_LINE="payment required (http 402); check funding, model scores unchanged"
        report
        exit 0
        ;;
    esac
    attempt=$((attempt + 1))
    [ "$attempt" -lt 2 ] && sleep 5
  done
  index=$((index + 1))
done

python3 - "$WORK" "$CONFIG" "$STATE" > "$WORK/probe.json" <<'PY'
import json
import pathlib
import sys
from datetime import datetime, timezone

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

work, config_path, state_path = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
config = na.load_config(config_path)
state = na.load_state(state_path)
plan = work / "probe_models.txt"
models = [line for line in plan.read_text().splitlines() if line.strip()] if plan.exists() else []

rows = []
for index, model in enumerate(models):
    try:
        http = int((work / ("probe_%d.meta" % index)).read_text().split()[0])
    except (OSError, IndexError, ValueError):
        http = 0
    try:
        payload = json.loads((work / ("probe_%d.out" % index)).read_text() or "{}")
    except (OSError, ValueError):
        payload = {}
    choices = payload.get("choices") or []
    message = (choices[0].get("message") or {}) if choices else {}
    answered = bool(
        (message.get("content") or "").strip()
        or (message.get("reasoning") or "").strip()
        or (message.get("reasoning_content") or "").strip()
    )
    rows.append({"model": model, "http": http, "ok": http == 200 and answered})

if not rows:
    print(json.dumps({"line": "no models to probe", "disabled": [], "reenabled": []}))
    raise SystemExit(0)
if all(row["http"] == 0 for row in rows):
    print(json.dumps({"line": "router unreachable during probes; nothing changed", "disabled": [], "reenabled": []}))
    raise SystemExit(0)
def classify(rows):
    # Shared by the every-probe-failed guard and the normal summary so an
    # all-refused round still reports which refusals were router-side
    # rejections and which were the plan/funding rate limit (#410).
    failed = ["%s(%d)" % (row["model"], row["http"]) for row in rows if not row["ok"]]
    rejected = [row for row in rows if row["http"] in (400, 404)]
    rate_limited = [row for row in rows if row["http"] == 429]
    detail = ""
    if failed:
        detail += " (failing: %s)" % ", ".join(failed)
    if rejected:
        detail += "; rejected (router-side, not counted): %s" % ", ".join(
            "%s(%d)" % (row["model"], row["http"]) for row in rejected
        )
    if rate_limited:
        detail += "; rate-limited (funding signal, not counted): %s" % ", ".join(
            "%s(%d)" % (row["model"], row["http"]) for row in rate_limited
        )
    return failed, rejected, rate_limited, detail


failed, rejected, rate_limited, detail = classify(rows)
if not any(row["ok"] for row in rows):
    print(json.dumps({
        "line": "every probe failed; treated as infrastructure, nothing changed" + detail,
        "disabled": [],
        "reenabled": [],
        "rejected": [row["model"] for row in rejected],
        "rate_limited": [row["model"] for row in rate_limited],
    }))
    raise SystemExit(0)

disabled, reenabled, kept = [], [], []
for row in rows:
    entry = state["models"].setdefault(row["model"], {})
    entry["last_probe"] = datetime.now(timezone.utc).isoformat()
    http = row["http"]
    if row["ok"]:
        entry["pass_streak"] = int(entry.get("pass_streak") or 0) + 1
        entry["fail_streak"] = 0
        entry.pop("kept_last_route", None)
    elif http == 0 or 500 <= http < 600 or http == 200:
        # Genuine provider/transport failure: a connection error or timeout
        # (curl status 0), a 5xx, or a 200 whose body has no usable answer.
        # Only these count toward the model's fail_streak (#410).
        entry["fail_streak"] = int(entry.get("fail_streak") or 0) + 1
        entry["pass_streak"] = 0
    else:
        # Router-side request/model rejections (400/404, e.g. stale discovery)
        # and the plan/funding rate limit (429) are not provider or transport
        # failures. They are surfaced in the report but neither advance nor
        # cancel a health streak, and never disable or re-enable a route.
        continue
    model_entry = config["models"].get(row["model"])
    if not isinstance(model_entry, dict):
        continue
    if model_entry.get("enabled") is True and entry["fail_streak"] >= 3:
        # Never auto-disable the last enabled route for a capability class the
        # failing model serves (#410): a passing text probe elsewhere says
        # nothing about image input or tool use. The streak keeps counting, so
        # the model is disabled on a later round only once a peer covers every
        # class it serves.
        last_for = na.last_route_classes(config, row["model"])
        if last_for:
            entry["kept_last_route"] = last_for
            kept.append({"model": row["model"], "classes": last_for})
            continue
        entry.pop("kept_last_route", None)
        model_entry["enabled"] = False
        entry["auto_disabled"] = True
        entry["disabled_at"] = entry["last_probe"]
        disabled.append(row["model"])
    elif (
        model_entry.get("enabled") is not True
        and entry.get("auto_disabled")
        and entry["pass_streak"] >= 3
    ):
        model_entry["enabled"] = True
        entry["auto_disabled"] = False
        entry["reenabled_at"] = entry["last_probe"]
        reenabled.append(row["model"])

if disabled or reenabled:
    na.write_config(config_path, config)
na.save_state(state_path, state)
line = "%d/%d ok" % (len(rows) - len(failed), len(rows)) + detail
for item in kept:
    line += "; kept last route for %s: %s" % ("/".join(item["classes"]), item["model"])
print(json.dumps({
    "line": line,
    "disabled": disabled,
    "reenabled": reenabled,
    "kept": kept,
    "rejected": [row["model"] for row in rejected],
    "rate_limited": [row["model"] for row in rate_limited],
}))
PY
PROBE_LINE="$(field probe.json line)"
if [ -n "$(field probe.json disabled)$(field probe.json reenabled)" ]; then
  POOL_LINE="disabled: $(field probe.json disabled); re-enabled: $(field probe.json reenabled)"
fi

# --- 2. re-measure the pool and write quality, speed and cost ----------------
cp -p "$CONFIG" "$WORK/measure.yaml"
WEAVE_ROUTER_KEY="$TOKEN" python3 "$ROOT/bench/nuri/eval_model.py" --all-enabled \
  --url "$BASE_URL/v1/chat/completions" --config "$WORK/measure.yaml" \
  --update-config "$WORK/measure.yaml" --output "$WORK/measure.json" \
  --limit "$MEASURE_LIMIT" --concurrency "$MEASURE_CONCURRENCY" --timeout 120 \
  >"$WORK/measure.log" 2>&1
MEASURE_CODE=$?

python3 - "$WORK" "$CONFIG" "$MIN_MEASURE_SAMPLES" "$ROOT" "$MEASURE_CODE" \
  > "$WORK/measure_result.json" <<'PY'
import json
import pathlib
import sys
from datetime import datetime, timezone

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

work, config_path, min_samples, root, exit_code = (
    pathlib.Path(sys.argv[1]),
    sys.argv[2],
    int(sys.argv[3]),
    pathlib.Path(sys.argv[4]),
    int(sys.argv[5]),
)
before = na.load_config(config_path)
try:
    measured = na.load_config(work / "measure.yaml")
    report = json.loads((work / "measure.json").read_text(encoding="utf-8"))
except (OSError, ValueError) as exc:
    print(json.dumps({"line": "measurement unusable (%s); pool config unchanged" % exc, "applied": False}))
    raise SystemExit(0)

summaries = report.get("models") or {}
accepted, reverted, insufficient, measured_rows = [], [], [], []
for model, entry in measured["models"].items():
    summary = summaries.get(model) if isinstance(summaries.get(model), dict) else {}
    before_entry = before["models"].get(model)
    graded = na.graded_answers(summary)
    # A refusal-only model answers generic holdout prompts with a refusal, and a
    # model measured at zero quality is dropped from the pool by the scorer, so
    # both keep their previous entry instead of a misleading measurement. A
    # model with fewer graded answers than `min_samples` is insufficient
    # evidence (#392), regardless of how many inference calls succeeded.
    unmeasurable = (
        not isinstance(before_entry, dict)
        or before_entry.get("refusal_only") is True
        or graded < min_samples
        or float(summary.get("mean_quality") or 0.0) <= 0.0
    )
    if unmeasurable:
        if isinstance(before_entry, dict):
            measured["models"][model] = before_entry
            reverted.append(model)
            if graded < min_samples:
                insufficient.append(model)
        continue
    measured_rows.append((model, entry, summary))
    accepted.append(model)

p50 = {
    model: float(summary["latency_ms"]["p50_ms"])
    for model, _entry, summary in measured_rows
    if isinstance(summary.get("latency_ms"), dict)
    and summary["latency_ms"].get("p50_ms") is not None
}
fastest = min(p50.values()) if p50 else None
# Speed is relative, so it is only rewritten when at least half of the enabled
# pool was measured; otherwise a two-model sample would distort every score.
enabled_before = sum(
    1 for entry in before["models"].values() if isinstance(entry, dict) and entry.get("enabled") is True
)
low_coverage = len(accepted) * 2 < max(1, enabled_before)
for model, entry, summary in measured_rows:
    if fastest and p50.get(model) and not low_coverage:
        entry["speed_score"] = round(min(1.0, max(0.05, fastest / p50[model])), 4)
    entry["measured"] = {
        "quality": round(float(summary.get("mean_quality") or 0.0), 4),
        "p50_ms": round(p50.get(model) or 0.0, 1),
        "cost_usd": round(float(summary.get("total_cost_usd") or 0.0), 6),
        "samples": na.graded_answers(summary),
        "at": datetime.now(timezone.utc).isoformat(),
    }

if not accepted:
    print(json.dumps({
        "line": "insufficient evidence: no model reached %d graded answers; pool config unchanged" % min_samples,
        "applied": False,
    }))
    raise SystemExit(0)

candidate = work / "measure-validated.yaml"
na.write_config(candidate, measured)
try:
    sys.path.insert(0, str(root / "sidecars" / "nuri-scorer"))
    import capability_table  # noqa: E402

    table = capability_table.load_capability_table(candidate)
except Exception as exc:  # noqa: BLE001 - any loader failure must fail closed
    print(json.dumps({"line": "measured pool failed the scorer loader (%s); unchanged" % exc, "applied": False}))
    raise SystemExit(0)
if not table:
    print(json.dumps({"line": "measured pool has no enabled model; unchanged", "applied": False}))
    raise SystemExit(0)

na.write_config(config_path, measured)
line = "updated %d model(s)" % len(accepted)
if reverted:
    line += "; kept %d unmeasured model(s)" % len(reverted)
if insufficient:
    line += "; insufficient evidence for %d model(s)" % len(insufficient)
if low_coverage:
    line += "; speed kept, coverage too low"
if exit_code != 0:
    line += "; partial run"
print(json.dumps({
    "line": line,
    "applied": True,
    "accepted": accepted,
    "reverted": reverted,
    "insufficient": insufficient,
}))
PY
MEASURE_LINE="$(field measure_result.json line)"
[ -f "$WORK/measure.json" ] && cp -p "$WORK/measure.json" "$REPORTS/measure-$DATE.json"
[ -f "$WORK/measure.log" ] && cp -p "$WORK/measure.log" "$REPORTS/measure-$DATE.log"

# --- 2b. label: turn real work and judged production turns into labelled rows -
python3 "$ROOT/sidecars/nuri-scorer/training/collect_labels.py" --root "$ROOT" \
  >"$WORK/labels.json" 2>"$WORK/labels.err"
if [ -s "$WORK/labels.json" ]; then
  LABEL_LINE="$(field labels.json line)"
else
  LABEL_LINE="collector failed, nothing labelled ($(tail -1 "$WORK/labels.err" | cut -c1-100))"
fi

# --- 2c. prepare the uploaded Pi corpus: embed every new prompt once --------
# The corpus is uploaded once into training/pi-sessions; this host turns it into
# rows and caches the vectors inside training/pi-rows.jsonl, so a later retrain
# only runs XGBoost. The budget keeps a nightly run off a multi-hour cold start.
nice -n 15 python3 "$ROOT/sidecars/nuri-scorer/training/pi_corpus.py" --root "$ROOT" \
  --budget-seconds "$PI_EMBED_BUDGET_S" >"$WORK/pi-corpus.json" 2>"$WORK/pi-corpus.err"
if [ -s "$WORK/pi-corpus.json" ]; then
  PI_LINE="$(field pi-corpus.json line)"
else
  PI_LINE="pi corpus step failed ($(tail -1 "$WORK/pi-corpus.err" 2>/dev/null | cut -c1-120))"
fi

# --- 3. retrain into a new immutable artifact version ------------------------
# The Pi row file grows while a backfill embeds, so the trainer reads a snapshot
# that only carries whole lines.
python3 - "$TRAINING/pi-rows.jsonl" "$WORK/pi-rows.jsonl" <<'PY'
import pathlib
import sys

source, target = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
if source.is_file():
    with source.open("r", encoding="utf-8", errors="replace") as handle, target.open(
        "w", encoding="utf-8"
    ) as out:
        for line in handle:
            if line.endswith("\n"):
                out.write(line)
PY
python3 - "$WORK" "$TRAINING" "$STATE" "$ROOT/sidecars/nuri-scorer/training" > "$WORK/retrain_plan.json" <<'PY'
import json
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
sys.path.insert(0, sys.argv[4])
import nuri_auto as na  # noqa: E402
import row_filter  # noqa: E402

training, state_path = pathlib.Path(sys.argv[2]), sys.argv[3]
state = na.load_state(state_path)
fresh = []
for path in sorted((training / "labelled").glob("*.jsonl")):
    digest = na.sha256_file(path)
    if digest in state["consumed_labelled"]:
        continue
    with path.open("r", encoding="utf-8") as handle:
        rows = sum(
            1
            for row in row_filter.usable_rows(json.loads(line) for line in handle if line.strip())
        )
    if rows:
        fresh.append({"path": str(path), "sha256": digest, "rows": rows})
pi_path = training / "pi-rows.jsonl"
pi_digest = na.sha256_file(pi_path) if pi_path.is_file() else ""
pi_rows = 0
if pi_path.is_file():
    with pi_path.open("r", encoding="utf-8") as handle:
        pi_rows = sum(
            1
            for row in row_filter.usable_rows(json.loads(line) for line in handle if line.strip())
        )
print(
    json.dumps(
        {
            "corpus": (training / "corpus.jsonl").is_file(),
            "files": fresh,
            "rows": sum(item["rows"] for item in fresh),
            "pi_rows": pi_rows,
            "pi_digest": pi_digest,
            "pi_new": bool(pi_digest) and pi_digest != state.get("pi_rows_digest"),
        }
    )
)
PY
RETRAIN_ROWS="$(field retrain_plan.json rows)"
RETRAIN_CORPUS="$(field retrain_plan.json corpus)"
PI_NEW="$(field retrain_plan.json pi_new)"

if [ "$RETRAIN_ROWS" = "0" ] && [ "$PI_NEW" != "True" ]; then
  RETRAIN_LINE="skipped, no new labelled or Pi rows"
elif [ "$RETRAIN_CORPUS" != "True" ]; then
  RETRAIN_LINE="skipped, $TRAINING/corpus.jsonl is missing"
elif nice -n 15 docker run --rm -i --user root --network none \
    --cpus "$TRAIN_CPUS" --memory "$TRAIN_MEMORY" --memory-swap "$TRAIN_MEMORY" \
    -e OMP_NUM_THREADS=1 -e OPENBLAS_NUM_THREADS=1 -e MKL_NUM_THREADS=1 \
    -v "$ROOT/sidecars/nuri-scorer:/app" -v "$TRAINING:/training:ro" \
    -v "$WORK/pi-rows.jsonl:/training/pi-rows.jsonl:ro" \
    -w /app "$SCORER_IMAGE" \
    python - >"$WORK/retrain.json" 2>"$WORK/retrain.err" <<'PY'
import json
import os
import pathlib
import re
import sys

sys.path.insert(0, "/app")
sys.path.insert(0, "/app/training")
import row_filter  # noqa: E402
import train_xgboost as tx  # noqa: E402


def counted(path):
    counter = {"rows": 0}

    def source():
        for row in row_filter.usable_rows(tx.iter_jsonl(path)):
            counter["rows"] += 1
            yield row

    return source, counter


def chained(sources):
    for source in sources:
        yield from (source() if callable(source) else source)


corpus, corpus_count = counted("/training/corpus.jsonl")
pi_path = pathlib.Path("/training/pi-rows.jsonl")
pi_rows, pi_count = counted(pi_path) if pi_path.is_file() else (iter(()), {"rows": 0})
labelled, labelled_counts = [], []
for path in sorted(pathlib.Path("/training/labelled").glob("*.jsonl")):
    source, counter = counted(path)
    labelled.append(source)
    labelled_counts.append(counter)
rows = chained([corpus, pi_rows, *labelled])
root = pathlib.Path("/app/artifacts")
pattern = re.compile(r"v(\d+)\.(\d+)\.(\d+)")
versions = [
    tuple(int(part) for part in match.groups())
    for entry in root.iterdir()
    if entry.is_dir() and (match := pattern.fullmatch(entry.name))
]
if not versions:
    raise SystemExit("no existing artifact versions")
major, minor, patch = max(versions)
version = "v%d.%d.%d" % (major, minor, patch + 1)
matrix, targets = tx.feature_matrix(rows, embedding_dropout=0.10)
model = tx.train(matrix, targets)
destination = tx.write_artifact(
    model, output_root=root, version=version, training_rows=int(matrix.shape[0]), bootstrap=False
)
os.chmod(destination, 0o755)
for item in destination.iterdir():
    os.chmod(item, 0o644)
print(
    json.dumps(
        {
            "version": version,
            "rows": int(matrix.shape[0]),
            "corpus_rows": corpus_count["rows"],
            "pi_rows": pi_count["rows"],
            "labelled_rows": sum(counter["rows"] for counter in labelled_counts),
        }
    )
)
PY
then
  python3 - "$WORK" "$STATE" "$WORK/retrain_plan.json" "$WORK/retrain.json" <<'PY'
import json
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

state = na.load_state(sys.argv[2])
plan = json.loads(pathlib.Path(sys.argv[3]).read_text(encoding="utf-8"))
trained = json.loads(pathlib.Path(sys.argv[4]).read_text(encoding="utf-8"))
for item in plan["files"]:
    state["consumed_labelled"][item["sha256"]] = {
        "path": item["path"],
        "rows": item["rows"],
        "used_in": trained["version"],
    }
state["candidate_version"] = trained["version"]
state["pi_rows_digest"] = plan.get("pi_digest") or ""
na.save_state(sys.argv[2], state)
PY
  RETRAIN_LINE="trained $(field retrain.json version) on $(field retrain.json rows) rows"
else
  RETRAIN_LINE="retrain failed, kept current artifact ($(tail -1 "$WORK/retrain.err" | cut -c1-120))"
fi

# --- 4. promote the candidate only when the gate passes ----------------------
CURRENT_VERSION="$(python3 - "$WORK" "$COMPOSE" "$ENV_FILE" <<'PY'
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

print(na.served_version(sys.argv[2], sys.argv[3]))
PY
)"
CANDIDATE_VERSION="$(field retrain.json version)"
[ -n "$CANDIDATE_VERSION" ] || CANDIDATE_VERSION="$(python3 - "$WORK" "$STATE" <<'PY'
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

print(na.load_state(sys.argv[2]).get("candidate_version") or "")
PY
)"

P95_ROUTE_MS="$(docker exec "$PG_CONTAINER" psql -q -U router -d router -tAc \
  "BEGIN READ ONLY; SELECT coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY route_latency_ms), -1) FROM router.model_router_request_telemetry WHERE span_type='router.upstream' AND timestamp >= now() - interval '24 hours' AND route_latency_ms IS NOT NULL; COMMIT;" \
  2>/dev/null | tr -d '[:space:]')"

if [ -z "$CANDIDATE_VERSION" ] || [ "$CANDIDATE_VERSION" = "$CURRENT_VERSION" ]; then
  PROMOTE_LINE="kept $CURRENT_VERSION, no new candidate"
elif [ ! -f "$TRAINING/holdout.jsonl" ] || [ ! -f "$TRAINING/baseline-metrics.json" ]; then
  PROMOTE_LINE="kept $CURRENT_VERSION, holdout or baseline metrics missing"
elif ! printf '%s' "$P95_ROUTE_MS" | python3 -c 'import math,sys
try:
    value = float(sys.stdin.read().strip())
except ValueError:
    raise SystemExit(1)
raise SystemExit(0 if math.isfinite(value) and value > 0 else 1)'; then
  PROMOTE_LINE="kept $CURRENT_VERSION, no route-latency sample"
elif nice -n 15 docker run --rm -i --user root --network none \
    --cpus "$TRAIN_CPUS" --memory "$TRAIN_MEMORY" --memory-swap "$TRAIN_MEMORY" \
    -e OMP_NUM_THREADS=1 -e OPENBLAS_NUM_THREADS=1 -e MKL_NUM_THREADS=1 \
    -v "$ROOT/sidecars/nuri-scorer:/app" -v "$TRAINING:/training:ro" -v "$ROOT/bench/nuri:/bench:ro" \
    -w /app "$SCORER_IMAGE" python - "$CANDIDATE_VERSION" "$CURRENT_VERSION" "$P95_ROUTE_MS" \
    "$MAX_P95_MS" "$MIN_HOLDOUT_ROWS" >"$WORK/gate.json" 2>"$WORK/gate.err" <<'PY'
import json
import pathlib
import sys
import time

import numpy as np

sys.path.insert(0, "/app")
sys.path.insert(0, "/app/training")
sys.path.insert(0, "/bench")
import gates  # noqa: E402
import latency  # noqa: E402
from artifacts import load_artifact  # noqa: E402
from train_xgboost import feature_matrix, read_jsonl  # noqa: E402

candidate, current = sys.argv[1], sys.argv[2]
p95, max_p95, min_rows = float(sys.argv[3]), float(sys.argv[4]), int(sys.argv[5])
rows = read_jsonl("/training/holdout.jsonl")
matrix, targets = feature_matrix(rows)
targets = np.asarray(targets, dtype=float).reshape(-1)


def holdout_mae(version):
    artifact = load_artifact("/app/artifacts", version)
    raw = artifact.model.inplace_predict(matrix)
    predictions = np.clip(np.asarray(raw, dtype=float).reshape(-1), 0.0, 1.0)
    return float(np.mean(np.abs(predictions - targets)))


def inference_p95(version):
    """Time the candidate's own single-row prediction, not the live router hop."""
    model = load_artifact("/app/artifacts", version).model
    samples = []
    for index in range(matrix.shape[0]):
        started = time.perf_counter()
        model.inplace_predict(matrix[index : index + 1])
        samples.append((time.perf_counter() - started) * 1000.0)
    return float(latency.percentile(samples, 0.95))


def metrics(mae, latency_ms=None):
    payload = {"quality_cost_score": 1.0 - mae}
    if latency_ms is not None:
        payload["p95_ms"] = latency_ms
    return payload


baseline = json.loads(pathlib.Path("/training/baseline-metrics.json").read_text(encoding="utf-8"))
baseline_mae = float(baseline["holdout_mae"])
candidate_mae, current_mae = holdout_mae(candidate), holdout_mae(current)
candidate_p95 = inference_p95(candidate)
allowed = (
    len(rows) >= min_rows
    and p95 < max_p95
    and gates.promotion_gate(
        metrics(candidate_mae, candidate_p95),
        metrics(current_mae),
        metrics(baseline_mae),
        max_p95,
    )
)
print(
    json.dumps(
        {
            "allowed": bool(allowed),
            "rows": len(rows),
            "candidate_mae": candidate_mae,
            "current_mae": current_mae,
            "baseline_mae": baseline_mae,
            "candidate_inference_p95_ms": candidate_p95,
            "p95_route_ms": p95,
        }
    )
)
PY
then
  if [ "$(field gate.json allowed)" = "True" ]; then
    chmod -R a+rX "$ARTIFACTS" 2>/dev/null || true
    # The release owns the Compose file; only the env file selects the artifact.
    if python3 - "$WORK" "$COMPOSE" "$ENV_FILE" "$ARTIFACTS" "$CANDIDATE_VERSION" <<'PY'
import pathlib
import sys

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

compose, env_file, artifacts, new = sys.argv[2], sys.argv[3], pathlib.Path(sys.argv[4]), sys.argv[5]
mount = na.artifacts_mount(compose, env_file)
if not mount or pathlib.Path(mount).resolve() != artifacts.resolve():
    raise SystemExit(
        "compose file does not mount %s into the scorer; set NURI_ARTIFACTS_DIR in %s"
        % (artifacts, env_file)
    )
if not (artifacts / new).is_dir():
    raise SystemExit("artifact %s is missing under %s" % (new, artifacts))
na.set_env_value(env_file, "NURI_ARTIFACT_VERSION", new)
PY
    then
      if recreate_scorer && wait_for_version "$CANDIDATE_VERSION"; then
        python3 - "$WORK" "$STATE" "$CANDIDATE_VERSION" "$CURRENT_VERSION" "$SNAP" <<'PY'
import sys
from datetime import datetime, timezone

sys.path.insert(0, sys.argv[1])
import nuri_auto as na  # noqa: E402

state = na.load_state(sys.argv[2])
state["last_promote"] = {
    "version": sys.argv[3],
    "previous": sys.argv[4],
    "snapshot": sys.argv[5].rsplit("/", 1)[-1],
    "at": datetime.now(timezone.utc).isoformat(),
}
state["candidate_version"] = None
na.save_state(sys.argv[2], state)
PY
        PROMOTE_LINE="promoted $CANDIDATE_VERSION (was $CURRENT_VERSION), gate passed"
      else
        PROMOTE_LINE="promote of $CANDIDATE_VERSION failed to come up; rolled back"
        rollback_to "$SNAP" "scorer did not serve $CANDIDATE_VERSION"
      fi
    else
      PROMOTE_LINE="kept $CURRENT_VERSION, env file rewrite refused"
    fi
  else
    PROMOTE_LINE="kept $CURRENT_VERSION, gate rejected $CANDIDATE_VERSION (inference p95 $(field gate.json candidate_inference_p95_ms)ms, route p95 ${P95_ROUTE_MS}ms)"
  fi
else
  PROMOTE_LINE="kept $CURRENT_VERSION, gate could not run ($(tail -1 "$WORK/gate.err" | cut -c1-100))"
fi

# --- 5. health check and automatic rollback ---------------------------------
health_check

report
