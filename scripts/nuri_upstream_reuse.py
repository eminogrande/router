#!/usr/bin/env python3
"""Offline, read-only upstream reuse and fork-drift report (#398).

Given two revisions that are already present locally -- an upstream revision
and a fork revision -- this reports, without merging, fetching, committing or
pushing anything:

* the merge base, the paths both sides changed since that base (overlapping
  paths) and the paths the read-only ``git merge-tree`` preview cannot merge
  (conflict paths), reported separately;
* how each fork-differing path classifies: shared serving code, generated
  file, or fork-only addition;
* what upstream already provides for discovery, provider alias maps, model
  choices, credentials, dispatch, folding, selected-versus-served, billing
  and failover, taken from a versioned seam inventory;
* findings that need a person before the change lands:
    conflict               the merge preview cannot merge the path
    duplicate_seam         a fork file re-declares a symbol upstream provides
    upstream_supersedes    upstream now declares the symbol the fork patch adds
    seam_removed           the fork deletes a path upstream still provides
    unindexed              a fork-differing path is absent from the drift index
    index_count_mismatch   the drift index no longer sums to the differing paths

No network call is made: revisions must already exist in the repository, and
the only git commands used are read-only plumbing (rev-parse, merge-base, diff,
cat-file and the ``merge-tree --write-tree`` preview that
``scripts/nuri-sync-upstream.sh --dry-run`` also uses). The preview writes only
unreferenced tree objects (and, on conflicts, the conflict-marker blob) into
``.git/objects``: it creates no ref, touches no index and no worktree, and
makes no network call.

Exit codes: 0 no findings, 3 at least one finding, 2 input error.
"""

from __future__ import annotations

import argparse
import fnmatch
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path, PurePosixPath
from typing import Any, Dict, Iterable, List, Mapping, Optional, Sequence, Set, Tuple

SCHEMA = "nuri-upstream-reuse-v1"
EXIT_CLEAN = 0
EXIT_INPUT = 2
EXIT_FINDINGS = 3

HERE = Path(__file__).resolve().parent
DEFAULT_SEAMS = HERE / "fixtures" / "nuri_upstream_reuse" / "upstream_seams.json"
DEFAULT_INDEX = Path("docs/NURI-CHANGES-vs-UPSTREAM.md")

GIT_ENV_FLAGS = ("GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")

GENERATED_PREFIXES = ("internal/sqlc/", "internal/proxy/testdata/golden/")
GENERATED_PATTERNS = (
    "*.generated.go",
    "*.generated.ts",
    "*.generated.json",
    "*.pb.go",
    "*_gen.go",
    "go.sum",
)
GENERATED_PATHS = {
    "export/model_catalog.json",
    "internal/router/catalog/catalog_discovered.go",
}

TEST_PATH_RE = re.compile(
    r"(_test\.go$|\.test\.[cm]?[jt]sx?$|(^|/)test_[^/]*\.py$|[^/]*_test\.py$|(^|/)tests?/)"
)

GO_SUFFIXES = (".go",)
PYTHON_SUFFIXES = (".py",)
JS_TS_SUFFIXES = (".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx")

# Declaration patterns are selected strictly by file extension, so a Go local,
# a workflow's embedded JavaScript or a prose snippet in Markdown never reads as
# a symbol declaration. Within a language every pattern is package-level only:
# an indented ``var`` or ``const`` is function-local, and a ``func`` with a
# receiver is type-scoped rather than a package-level redeclaration.
DECLARATION_RES_BY_SUFFIX: Tuple[Tuple[Sequence[str], Sequence["re.Pattern[str]"]], ...] = (
    (
        GO_SUFFIXES,
        (
            re.compile(r"^func\s+([A-Za-z_]\w*)"),
            re.compile(r"^type\s+([A-Za-z_]\w*)"),
            re.compile(r"^(?:const|var)\s+([A-Za-z_]\w*)"),
        ),
    ),
    (
        PYTHON_SUFFIXES,
        (
            re.compile(r"^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)"),
            re.compile(r"^\s*class\s+([A-Za-z_]\w*)"),
        ),
    ),
    (
        JS_TS_SUFFIXES,
        (
            re.compile(
                r"^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?"
                r"(?:function|class|interface)\s+([A-Za-z_$][\w$]*)"
            ),
            re.compile(
                r"^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?"
                r"(?:type|const|let|var)\s+([A-Za-z_$][\w$]*)\s*[:=]"
            ),
        ),
    ),
)
COMMENT_PREFIXES = ("//", "#", "*", "/*", "--")

INDEX_ROW_RE = re.compile(
    r"^-\s+\*\*Row\s+(\d+)\*\*\s+[-\u2014]\s+(\d+)\s+path\(s\)(?:\s*\[[^\]]*\])?\s*:\s*(.*)$"
)
INDEX_ENTRY_RE = re.compile(r"`([^`]+)`")

CHECKLIST = """## Reuse checklist (before each routing change)

1. Name the upstream seam first: run `scripts/nuri_upstream_reuse.py --upstream <ref> --fork <ref>`
   and read "What upstream already provides". Extend that seam instead of adding a parallel one.
2. discovery: extend `ModelLister` / `ParseModelIDs` in `internal/providers` instead of adding a
   second lister or a second model-list parser.
3. folding: keep folding the same model across providers in the fork-only reconciliation code;
   upstream ships no pool lifecycle to extend.
4. selected versus served: keep the picked-model funding and notice seams in `internal/proxy`
   and record the binding that actually served the turn.
5. billing: keep exactly-once accounting in `internal/billing`; a fork addition must never debit,
   refund or record usage twice.
6. failover: keep every callable route in the rescue walk; a new rescue filter needs a named
   exception.
7. Record every differing path in the drift index (`docs/NURI-CHANGES-vs-UPSTREAM.md`, path
   coverage appendix) so the next comparison stays reproducible.
8. Keep the report read-only: the checker never merges, fetches, commits or pushes.
"""


class InputError(Exception):
    """The report cannot be produced from the supplied inputs."""


# --- git plumbing (read-only) ---------------------------------------------

def git(repo: Path, *args: str) -> Tuple[int, str, str]:
    env = dict(os.environ)
    for flag in GIT_ENV_FLAGS:
        key, _, value = flag.partition("=")
        env[key] = value
    result = subprocess.run(
        ["git", "--no-pager", "-C", str(repo), "-c", "core.quotePath=false", *args],
        capture_output=True,
        text=True,
        env=env,
    )
    return result.returncode, result.stdout, result.stderr


def require_repo(repo: Path) -> Path:
    if not repo.is_dir():
        raise InputError("repository path not found: %s" % repo)
    code, out, err = git(repo, "rev-parse", "--show-toplevel")
    if code != 0:
        raise InputError("not a git repository: %s (%s)" % (repo, err.strip() or "rev-parse failed"))
    return Path(out.strip())


def resolve(repo: Path, ref: str) -> str:
    code, out, err = git(repo, "rev-parse", "--verify", "%s^{commit}" % ref)
    if code != 0:
        raise InputError("unknown revision: %s (%s)" % (ref, err.strip() or "not found"))
    return out.strip()


def merge_base(repo: Path, upstream: str, fork: str) -> str:
    code, out, err = git(repo, "merge-base", upstream, fork)
    if code != 0 or not out.strip():
        raise InputError(
            "no merge base between %s and %s; unshallow the repository first (%s)"
            % (upstream, fork, err.strip() or "merge-base failed")
        )
    return out.strip()


def name_status(repo: Path, base: str, rev: str) -> Dict[str, str]:
    code, out, err = git(repo, "diff", "--no-renames", "--name-status", "-z", base, rev)
    if code != 0:
        raise InputError("git diff failed for %s..%s: %s" % (base, rev, err.strip()))
    fields = out.split("\0")
    paths: Dict[str, str] = {}
    index = 0
    while index + 1 < len(fields):
        status = fields[index]
        path = fields[index + 1]
        index += 2
        if not status or not path:
            continue
        if status.startswith("R"):  # --no-renames keeps this unreachable
            index += 1
            continue
        paths[path] = status[0]
    return paths


def exists_at(repo: Path, rev: str, path: str) -> bool:
    code, _, _ = git(repo, "cat-file", "-e", "%s:%s" % (rev, path))
    return code == 0


def added_declarations(repo: Path, base: str, rev: str) -> Dict[str, Set[str]]:
    """Map each changed path to the symbol names its added lines declare."""
    code, out, err = git(repo, "diff", "--no-renames", "-U0", "--no-color", base, rev)
    if code != 0:
        raise InputError("git diff failed for %s..%s: %s" % (base, rev, err.strip()))
    declared: Dict[str, Set[str]] = {}
    current: Optional[str] = None
    for line in out.splitlines():
        if line.startswith("+++ "):
            target = line[4:].strip()
            if target == "/dev/null":
                current = None
            else:
                current = target[2:] if target.startswith("b/") else target
            continue
        if not current or not line.startswith("+") or line.startswith("+++"):
            continue
        symbol = declared_symbol(line[1:], current)
        if symbol:
            declared.setdefault(current, set()).add(symbol)
    return declared


def declaration_patterns(path: str) -> Sequence["re.Pattern[str]"]:
    """Return the declaration patterns for ``path``'s language; none for non-code files."""
    for suffixes, patterns in DECLARATION_RES_BY_SUFFIX:
        if path.endswith(suffixes):
            return patterns
    return ()


def declared_symbol(line: str, path: str = "") -> Optional[str]:
    stripped = line.strip()
    if not stripped or stripped.startswith(COMMENT_PREFIXES):
        return None
    for pattern in declaration_patterns(path):
        match = pattern.match(line)
        if match:
            return match.group(1)
    return None


def merge_tree_conflicts(repo: Path, upstream: str, fork: str) -> List[str]:
    code, out, err = git(repo, "merge-tree", "-h")
    if "--write-tree" not in (out + err):
        raise InputError(
            "this git has no merge preview (needs git 2.38+); "
            "upgrade git or run scripts/nuri-sync-upstream.sh --dry-run instead"
        )
    code, out, err = git(repo, "merge-tree", "--write-tree", "--name-only", upstream, fork)
    if code not in (0, 1):
        raise InputError("git merge-tree failed: %s" % (err.strip() or out.strip()))
    if code == 0:
        return []
    lines = out.splitlines()
    conflicts: List[str] = []
    for line in lines[1:]:  # line 0 is the merged tree object name
        if not line.strip():
            break
        conflicts.append(line.strip())
    return sorted(set(conflicts))


# --- classification --------------------------------------------------------

def is_generated(path: str) -> bool:
    if path in GENERATED_PATHS:
        return True
    if any(path.startswith(prefix) for prefix in GENERATED_PREFIXES):
        return True
    return any(fnmatch.fnmatch(path, pattern) for pattern in GENERATED_PATTERNS)


def is_test_path(path: str) -> bool:
    return bool(TEST_PATH_RE.search(path))


def classify(path: str, status: str, upstream_has_path: bool) -> str:
    if is_generated(path):
        return "generated"
    if not upstream_has_path:
        return "fork_only"
    return "shared"


# --- drift index -----------------------------------------------------------

def index_entries(text: str) -> Tuple[List[str], int]:
    """Return (covered path patterns, declared path total) from the coverage appendix.

    Every backticked span on a row line is one entry. Entries may be a path, a
    directory prefix (``internal/dispatch/``), a root marker (``./``), a brace
    expansion (``internal/api/{keys.go,config*.go}``) or a glob.
    """
    entries: List[str] = []
    declared = 0
    for line in text.splitlines():
        match = INDEX_ROW_RE.match(line.strip())
        if not match:
            continue
        declared += int(match.group(2))
        for span in INDEX_ENTRY_RE.findall(match.group(3)):
            token = span.strip()
            if token:
                entries.append(token)
    return entries, declared


def expand_entry(entry: str) -> List[str]:
    """Expand ``a/{b,c}d`` into ``abd`` and ``acd``; other entries pass through."""
    if "{" not in entry or "}" not in entry:
        return [entry]
    prefix, rest = entry.split("{", 1)
    body, _, suffix = rest.partition("}")
    expanded: List[str] = []
    for alternative in body.split(","):
        expanded.extend(expand_entry(prefix + alternative.strip() + suffix))
    return expanded


def index_covers(path: str, entries: Sequence[str]) -> bool:
    for entry in entries:
        for pattern in expand_entry(entry):
            if pattern == "./":
                if "/" not in path:
                    return True
            elif pattern.endswith("/"):
                if path.startswith(pattern):
                    return True
            elif any(token in pattern for token in "*?["):
                if fnmatch.fnmatch(path, pattern):
                    return True
            elif pattern == path:
                return True
    return False


# --- inventory -------------------------------------------------------------

AREA_TEXT_FIELDS = ("label", "concern", "why_fork_specific")
AREA_PATH_LIST_FIELDS = ("upstream_paths", "fork_only_paths")


def validate_areas(areas: Sequence[Any], path: Path) -> None:
    """Reject a malformed area before the report reads it.

    Every area must be an object with a non-empty name, string labels and path
    lists, and symbols that each name a symbol and the path that provides it.
    """
    for number, area in enumerate(areas, start=1):
        where = "area %d" % number
        if not isinstance(area, Mapping):
            raise InputError("seam inventory %s is not an object: %s" % (where, path))
        name = area.get("area")
        if not isinstance(name, str) or not name.strip():
            raise InputError("seam inventory %s has no name: %s" % (where, path))
        for field in AREA_TEXT_FIELDS:
            value = area.get(field)
            if value is not None and not isinstance(value, str):
                raise InputError(
                    "seam inventory %s has a non-string %r: %s" % (where, field, path)
                )
        for field in AREA_PATH_LIST_FIELDS:
            value = area.get(field)
            if value is None:
                continue
            if not isinstance(value, list) or not all(isinstance(item, str) for item in value):
                raise InputError(
                    "seam inventory %s has a non-string list in %r: %s" % (where, field, path)
                )
        comparison = area.get("comparison")
        if comparison is not None and not isinstance(comparison, bool):
            raise InputError(
                "seam inventory %s has a non-boolean 'comparison': %s" % (where, path)
            )
        symbols = area.get("symbols")
        if symbols is None:
            continue
        if not isinstance(symbols, list):
            raise InputError("seam inventory %s has a non-list 'symbols': %s" % (where, path))
        for seam in symbols:
            if not isinstance(seam, Mapping):
                raise InputError(
                    "seam inventory %s has a symbol that is not an object: %s" % (where, path)
                )
            for field in ("name", "path"):
                value = seam.get(field)
                if not isinstance(value, str) or not value.strip():
                    raise InputError(
                        "seam inventory %s has a symbol without a string %r: %s"
                        % (where, field, path)
                    )


def load_inventory(path: Path) -> Dict[str, Any]:
    try:
        inventory = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        raise InputError("seam inventory not found: %s" % path)
    except ValueError as error:
        raise InputError("seam inventory is not valid JSON: %s" % error)
    if not isinstance(inventory, Mapping) or inventory.get("schema_version") != "nuri-upstream-seams-v1":
        raise InputError("expected a nuri-upstream-seams-v1 inventory in %s" % path)
    areas = inventory.get("areas")
    if not isinstance(areas, list) or not areas:
        raise InputError("seam inventory has no areas: %s" % path)
    validate_areas(areas, path)
    fork_specific = inventory.get("fork_specific")
    if fork_specific is not None:
        if not isinstance(fork_specific, list) or not all(
            isinstance(entry, Mapping) for entry in fork_specific
        ):
            raise InputError("seam inventory has a malformed 'fork_specific' list: %s" % path)
    return dict(inventory)


def seam_symbols(inventory: Mapping[str, Any]) -> Dict[str, str]:
    """Map each upstream-provided symbol name to the path that provides it."""
    symbols: Dict[str, str] = {}
    for area in inventory["areas"]:
        for seam in area.get("symbols", []) or []:
            name, path = seam.get("name"), seam.get("path")
            if isinstance(name, str) and isinstance(path, str):
                symbols.setdefault(name, path)
    return symbols


def seam_paths(inventory: Mapping[str, Any]) -> Set[str]:
    paths: Set[str] = set()
    for area in inventory["areas"]:
        for seam in area.get("symbols", []) or []:
            if isinstance(seam.get("path"), str):
                paths.add(seam["path"])
        for path in area.get("upstream_paths", []) or []:
            if isinstance(path, str):
                paths.add(path)
    return paths


# --- report ----------------------------------------------------------------

def build_report(
    repo: Path,
    upstream_ref: str,
    fork_ref: str,
    inventory: Mapping[str, Any],
    index_path: Optional[Path],
    index_text: Optional[str],
) -> Dict[str, Any]:
    upstream_oid = resolve(repo, upstream_ref)
    fork_oid = resolve(repo, fork_ref)
    base = merge_base(repo, upstream_oid, fork_oid)

    upstream_changes = name_status(repo, base, upstream_oid)
    fork_changes = name_status(repo, base, fork_oid)
    overlapping = sorted(set(upstream_changes) & set(fork_changes))
    conflicts = merge_tree_conflicts(repo, upstream_oid, fork_oid)

    classes: Dict[str, List[str]] = {"shared": [], "generated": [], "fork_only": []}
    fork_rows: List[Dict[str, str]] = []
    for path in sorted(fork_changes):
        upstream_has_path = exists_at(repo, upstream_oid, path)
        kind = classify(path, fork_changes[path], upstream_has_path)
        classes[kind].append(path)
        fork_rows.append({"path": path, "status": fork_changes[path], "class": kind})

    fork_added = added_declarations(repo, base, fork_oid)
    upstream_added = added_declarations(repo, base, upstream_oid)
    symbols = seam_symbols(inventory)
    provided_paths = seam_paths(inventory)

    findings: List[Dict[str, Any]] = []
    for path in conflicts:
        findings.append(
            {
                "kind": "conflict",
                "path": path,
                "detail": "both sides changed this path and the read-only merge preview cannot merge it",
            }
        )

    for path in sorted(fork_added):
        if is_test_path(path):
            continue
        for symbol in sorted(fork_added[path]):
            upstream_path = symbols.get(symbol)
            if upstream_path is None or upstream_path == path:
                continue
            # Only a redeclaration inside the same directory is provable drift:
            # a name that collides across packages is legitimate.
            if PurePosixPath(path).parent != PurePosixPath(upstream_path).parent:
                continue
            findings.append(
                {
                    "kind": "duplicate_seam",
                    "path": path,
                    "symbol": symbol,
                    "upstream_path": upstream_path,
                    "detail": "declares %s next to %s, which upstream already provides; extend that seam instead"
                    % (symbol, upstream_path),
                }
            )

    # Any symbol both sides newly declare is drift a person should look at: the
    # upstream side may now provide what the fork patch adds. Test paths are
    # skipped so shared helpers in tests do not read as avoidable drift.
    fork_declared: Dict[str, List[str]] = {}
    for path, names in fork_added.items():
        if not is_test_path(path):
            fork_declared[path] = sorted(names)
    upstream_declared: Dict[str, List[str]] = {}
    for path, names in upstream_added.items():
        if not is_test_path(path):
            upstream_declared[path] = sorted(names)
    for path in sorted(fork_declared):
        for symbol in fork_declared[path]:
            upstream_paths = sorted(p for p, names in upstream_declared.items() if symbol in names)
            if not upstream_paths:
                continue
            # Only a redeclaration inside the same directory is provable drift:
            # a name that collides across packages is legitimate.
            same_package = [
                p for p in upstream_paths if PurePosixPath(path).parent == PurePosixPath(p).parent
            ]
            if not same_package:
                continue
            findings.append(
                {
                    "kind": "upstream_supersedes",
                    "path": path,
                    "symbol": symbol,
                    "upstream_path": same_package[0],
                    "detail": "upstream now declares %s in %s; the fork patch may be avoidable"
                    % (symbol, same_package[0]),
                }
            )

    for path in sorted(fork_changes):
        if fork_changes[path] == "D" and path in provided_paths and exists_at(repo, upstream_oid, path):
            findings.append(
                {
                    "kind": "seam_removed",
                    "path": path,
                    "detail": "the fork deletes a path upstream still provides",
                }
            )

    index_block: Optional[Dict[str, Any]] = None
    if index_text is not None:
        entries, declared = index_entries(index_text)
        index_block = {
            "path": str(index_path) if index_path else None,
            "declared_paths": declared,
            "actual_paths": len(fork_changes),
            "entries": len(entries),
        }
        for row in fork_rows:
            if not index_covers(row["path"], entries):
                findings.append(
                    {
                        "kind": "unindexed",
                        "path": row["path"],
                        "class": row["class"],
                        "detail": "differing path (%s) is missing from the drift index" % row["class"],
                    }
                )
        if declared != len(fork_changes):
            findings.append(
                {
                    "kind": "index_count_mismatch",
                    "declared": declared,
                    "actual": len(fork_changes),
                    "detail": "the drift index declares %d path(s) but %d path(s) differ"
                    % (declared, len(fork_changes)),
                }
            )

    findings.sort(
        key=lambda f: (
            f["kind"],
            f.get("path", ""),
            f.get("symbol", ""),
            f.get("upstream_path", ""),
        )
    )

    fork_path_set = set(fork_changes)
    areas: List[Dict[str, Any]] = []
    seams: List[Dict[str, Any]] = []
    for area in inventory["areas"]:
        upstream_paths = [p for p in area.get("upstream_paths", []) or []]
        row = {
            "area": area["area"],
            # An explicit JSON null falls back to the area name so Markdown never
            # renders the literal text "None".
            "label": area.get("label") or area["area"],
            "concern": area.get("concern") or area["area"],
            "upstream_paths": upstream_paths,
            "symbols": [dict(s) for s in area.get("symbols", []) or []],
            "fork_touched": sorted(p for p in upstream_paths if p in fork_path_set),
            "fork_only_paths": [p for p in area.get("fork_only_paths", []) or []],
            "why_fork_specific": area.get("why_fork_specific") or "",
        }
        seams.append(row)
        if area.get("comparison"):
            areas.append(row)

    return {
        "schema_version": SCHEMA,
        "upstream": {"ref": upstream_ref, "oid": upstream_oid},
        "fork": {"ref": fork_ref, "oid": fork_oid},
        "merge_base": base,
        "overlapping_paths": overlapping,
        "conflict_paths": conflicts,
        "classification": classes,
        "fork_paths": fork_rows,
        "areas": areas,
        "seams": seams,
        "fork_specific": [dict(entry) for entry in inventory.get("fork_specific", []) or []],
        "index": index_block,
        "findings": findings,
        "counts": {
            "overlapping": len(overlapping),
            "conflicts": len(conflicts),
            "shared": len(classes["shared"]),
            "generated": len(classes["generated"]),
            "fork_only": len(classes["fork_only"]),
            "findings": len(findings),
        },
    }


def bullet_list(paths: Sequence[str]) -> List[str]:
    return ["- `%s`" % path for path in paths] or ["- none"]


def render_markdown(report: Mapping[str, Any]) -> str:
    lines: List[str] = [
        "# Upstream reuse and fork-drift report",
        "",
        "Read-only preview: nothing was merged, fetched, committed or pushed.",
        "",
        "## Revisions",
        "",
        "- upstream: `%s` %s" % (report["upstream"]["ref"], report["upstream"]["oid"]),
        "- fork: `%s` %s" % (report["fork"]["ref"], report["fork"]["oid"]),
        "- merge base: %s" % report["merge_base"],
        "",
        "## Merge preview",
        "",
        "### Overlapping paths (%d)" % len(report["overlapping_paths"]),
        "",
    ]
    lines += bullet_list(report["overlapping_paths"])
    lines += ["", "### Conflict paths (%d)" % len(report["conflict_paths"]), ""]
    lines += bullet_list(report["conflict_paths"])

    classes = report["classification"]
    lines += ["", "## Fork drift classification", ""]
    for title, key in (
        ("Shared serving code", "shared"),
        ("Generated files", "generated"),
        ("Fork-only additions", "fork_only"),
    ):
        lines += ["### %s (%d)" % (title, len(classes[key])), ""]
        lines += bullet_list(classes[key])
        lines.append("")

    lines += [
        "## What upstream already provides",
        "",
        "| Concern | Upstream provides | Fork-only carriers | Why fork-specific |",
        "| --- | --- | --- | --- |",
    ]
    for seam in report["seams"]:
        lines.append(
            "| %s | %s | %s | %s |"
            % (
                seam["concern"],
                ", ".join("`%s`" % p for p in seam["upstream_paths"]) or "none",
                ", ".join("`%s`" % p for p in seam["fork_only_paths"]) or "none",
                seam["why_fork_specific"] or "extends an upstream seam",
            )
        )
    lines += ["", "## After-sync comparison", ""]
    lines += [
        "| Area | Upstream seam paths | Fork touched | Fork-only carriers |",
        "| --- | --- | --- | --- |",
    ]
    for area in report["areas"]:
        lines.append(
            "| %s | %s | %s | %s |"
            % (
                area["label"],
                ", ".join("`%s`" % p for p in area["upstream_paths"]) or "none",
                ", ".join("`%s`" % p for p in area["fork_touched"]) or "none",
                ", ".join("`%s`" % p for p in area["fork_only_paths"]) or "none",
            )
        )

    lines += ["", "## Findings (%d)" % len(report["findings"]), ""]
    if report["findings"]:
        for finding in report["findings"]:
            label = finding["kind"]
            if finding.get("path"):
                label += " " + finding["path"]
            if finding.get("symbol"):
                label += " (%s)" % finding["symbol"]
            lines.append("- %s: %s" % (label, finding["detail"]))
    else:
        lines.append("- none")

    lines += ["", CHECKLIST.rstrip("\n"), ""]
    return "\n".join(lines)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--repo", default=".", help="repository to inspect (default: %(default)s)")
    parser.add_argument("--upstream", help="upstream revision, already present locally")
    parser.add_argument("--fork", help="fork revision, already present locally")
    parser.add_argument("--seams", default=str(DEFAULT_SEAMS), help="seam inventory JSON (default: %(default)s)")
    parser.add_argument("--index", help="drift index markdown (default: <repo>/%s)" % DEFAULT_INDEX)
    parser.add_argument("--no-index", action="store_true", help="skip the drift index checks")
    parser.add_argument("--json-out", help="write the machine-readable report here")
    parser.add_argument("--markdown-out", help="write the summary here (default: stdout)")
    parser.add_argument(
        "--print-checklist",
        action="store_true",
        help="print the worker reuse checklist and exit without reading a repository",
    )
    return parser


def path_identity(path: Path) -> Tuple[str, Optional[Tuple[int, int]]]:
    """Return the resolved path and, when it exists, its device and inode."""
    try:
        stat = path.stat()
    except OSError:
        return (str(path.resolve()), None)
    return (str(path.resolve()), (stat.st_dev, stat.st_ino))


def aliases(left: Path, right: Path) -> bool:
    """True when two paths name one file: the same path, a symlink or a hardlink."""
    left_path, left_inode = path_identity(left)
    right_path, right_inode = path_identity(right)
    if left_path == right_path:
        return True
    return left_inode is not None and left_inode == right_inode


def reject_output_aliasing(
    outputs: Sequence[Tuple[str, Path]], protected: Sequence[Tuple[str, Path]]
) -> None:
    """Refuse an output path that would overwrite an input file or another output."""
    for output_name, output_path in outputs:
        for protected_name, protected_path in protected:
            if aliases(output_path, protected_path):
                raise InputError(
                    "%s aliases %s (%s): the report would overwrite an input file"
                    % (output_name, protected_name, output_path)
                )
    for position, (name, path) in enumerate(outputs):
        for other_name, other_path in outputs[position + 1 :]:
            if aliases(path, other_path):
                raise InputError(
                    "%s aliases %s (%s): the report would overwrite its own output"
                    % (name, other_name, path)
                )


OUTPUT_LABELS = {"--json-out": "JSON", "--markdown-out": "Markdown"}


def render_outputs(
    json_out: Optional[str], markdown_out: Optional[str], report: Mapping[str, Any], markdown: str
) -> List[Tuple[str, Path, str]]:
    """Pair every requested destination with the text it will receive."""
    rendered: List[Tuple[str, Path, str]] = []
    if json_out:
        rendered.append(
            ("--json-out", Path(json_out), json.dumps(report, indent=2, sort_keys=True, allow_nan=False) + "\n")
        )
    if markdown_out:
        rendered.append(("--markdown-out", Path(markdown_out), markdown))
    return rendered


def remove_quietly(paths: Iterable[Path]) -> None:
    """Best-effort removal of staged files; a failure here is not worth reporting."""
    for path in paths:
        try:
            path.unlink()
        except OSError:
            pass


def close_quietly(handles: Iterable[Any]) -> None:
    """Close staged handles, ignoring errors on the way out of an error path."""
    for handle in handles:
        try:
            handle.close()
        except OSError:
            pass


def destination_mode(path: Path) -> int:
    """Permissions a published report gets: the existing file's, else the umask default."""
    try:
        return stat.S_IMODE(path.stat().st_mode)
    except OSError:
        umask = os.umask(0)
        os.umask(umask)
        return 0o666 & ~umask


def stage_outputs(rendered: Sequence[Tuple[str, Path, str]]) -> List[Tuple[str, Path, Path]]:
    """Write every report to a temporary sibling of its destination.

    Returns ``(option, destination, staged file)`` triples. Nothing at a
    destination is touched yet: an existing report survives until the staged
    files are published. A temporary file is created with the permissions the
    destination has or, for a new report, with the umask default, so that
    publishing does not change who can read the report. When any destination
    cannot be created, written, flushed or closed, the staged files are removed
    and the error is reported as an input error.
    """
    staged: List[Tuple[str, Path, Path, Any]] = []
    try:
        for name, path, text in rendered:
            try:
                handle = tempfile.NamedTemporaryFile(
                    mode="w",
                    encoding="utf-8",
                    dir=str(path.parent),
                    prefix=".%s." % path.name,
                    suffix=".tmp",
                    delete=False,
                )
            except OSError as error:
                raise InputError("could not write the %s report to %s (%s)" % (OUTPUT_LABELS[name], path, error))
            staged.append((name, path, Path(handle.name), handle))
            try:
                os.chmod(handle.name, destination_mode(path))
                handle.write(text)
                handle.flush()
            except (OSError, ValueError) as error:
                raise InputError("could not write the %s report to %s (%s)" % (OUTPUT_LABELS[name], path, error))
        for _, _, _, handle in staged:
            handle.close()
    except (InputError, OSError, ValueError) as error:
        close_quietly([item[3] for item in staged])
        remove_quietly([item[2] for item in staged])
        if isinstance(error, InputError):
            raise
        raise InputError("could not write the report: %s" % error)
    return [(name, path, temporary) for name, path, temporary, _ in staged]


def publish_outputs(staged: Sequence[Tuple[str, Path, Path]]) -> None:
    """Move each staged report onto its destination, one file at a time.

    Each move is atomic on its own; the set is not. A move that fails leaves
    the files already moved in place and the remaining destinations untouched,
    and the staged files still pending are removed.
    """
    for position, (name, path, temporary) in enumerate(staged):
        try:
            os.replace(str(temporary), str(path))
        except OSError as error:
            remove_quietly([item[2] for item in staged[position:]])
            raise InputError(
                "could not publish the %s report to %s (%s)" % (OUTPUT_LABELS[name], path, error)
            )


def run(args: argparse.Namespace) -> int:
    if args.print_checklist:
        sys.stdout.write(CHECKLIST)
        return EXIT_CLEAN

    if not args.upstream or not args.fork:
        raise InputError("--upstream and --fork are required unless --print-checklist is used")

    repo = require_repo(Path(args.repo).resolve())
    inventory = load_inventory(Path(args.seams))

    index_path: Optional[Path] = None
    index_text: Optional[str] = None
    if not args.no_index:
        index_path = Path(args.index) if args.index else repo / DEFAULT_INDEX
        try:
            index_text = index_path.read_text(encoding="utf-8")
        except FileNotFoundError:
            raise InputError("drift index file not found: %s (pass --no-index to skip)" % index_path)
        except OSError as error:
            raise InputError("drift index file could not be read: %s (%s)" % (index_path, error))

    outputs: List[Tuple[str, Path]] = []
    if args.json_out:
        outputs.append(("--json-out", Path(args.json_out)))
    if args.markdown_out:
        outputs.append(("--markdown-out", Path(args.markdown_out)))
    protected: List[Tuple[str, Path]] = [("--seams", Path(args.seams))]
    if index_path is not None:
        protected.append(("--index", index_path))
    reject_output_aliasing(outputs, protected)

    report = build_report(repo, args.upstream, args.fork, inventory, index_path, index_text)
    markdown = render_markdown(report)
    publish_outputs(stage_outputs(render_outputs(args.json_out, args.markdown_out, report, markdown)))
    if not args.markdown_out:
        sys.stdout.write(markdown)
    return EXIT_FINDINGS if report["findings"] else EXIT_CLEAN


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return run(args)
    except InputError as error:
        print("nuri-upstream-reuse:", error, file=sys.stderr)
        return EXIT_INPUT


if __name__ == "__main__":
    sys.exit(main())
