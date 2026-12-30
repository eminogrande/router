#!/usr/bin/env python3
"""Generate the scorer's capability-variant contract from the lifecycle policy.

``config/nuri-lifecycle.json`` is the single source of truth for which model
id suffixes name a *capability variant* (a distinct model after #352) rather
than a price tier of the same model. The scorer sidecar cannot read that file
in the release image — the stack ships ``config/nuri-models.yaml`` only — so
the contract is projected into a small generated resource next to the scorer:

    config/nuri-lifecycle.json  ->  sidecars/nuri-scorer/capability_variants.json

The projection is machine-derived and checked: ``--check`` fails when the
committed resource differs from what the policy file yields, and PR CI runs
that check (``scripts/test_scorer_contract.py``). There is no second
hand-maintained list of model names, tokens or prices.

Token normalisation is the lifecycle actor's own ``compact`` (lowercase, no
separators), so ``multi-modal`` and ``multimodal`` are the same variant
exactly as they are for the actor. A policy whose variant list is empty,
contains a non-string or contains a blank token is refused outright: a
malformed policy must never yield a fabricated token set.

Usage:
    python3 scripts/generate_scorer_contract.py            # write the resource
    python3 scripts/generate_scorer_contract.py --check     # fail on drift
"""

from __future__ import annotations

import argparse
import difflib
import json
import sys
from pathlib import Path
from typing import Any, Dict, List

sys.path.insert(0, str(Path(__file__).resolve().parent))

import nuri_model_lifecycle as lifecycle  # noqa: E402

SCHEMA = "nuri-scorer-capability-variants-v1"
SOURCE = "config/nuri-lifecycle.json"
OUTPUT = Path("sidecars/nuri-scorer/capability_variants.json")
REPO_ROOT = Path(__file__).resolve().parent.parent


class ContractError(RuntimeError):
    """The policy file cannot be projected into a scorer contract."""


def derive_tokens(root: Path) -> List[str]:
    """The compacted capability-variant tokens the policy file declares."""
    try:
        policy = lifecycle.load_policy(root)
    except lifecycle.ActorError as error:
        raise ContractError(str(error)) from error
    tokens = set()
    for raw in policy["capability_variants"]:
        if not isinstance(raw, str) or not raw.strip():
            raise ContractError("capability variant %r is not a usable name" % (raw,))
        compacted = lifecycle.compact(raw)
        if not compacted:
            raise ContractError("capability variant %r has no normalised form" % (raw,))
        tokens.add(compacted)
    if not tokens:
        raise ContractError("the policy file declares no capability variant")
    return sorted(tokens)


def render(tokens: List[str]) -> str:
    document: Dict[str, Any] = {
        "schema_version": SCHEMA,
        "source": SOURCE,
        "capability_variants": tokens,
    }
    return json.dumps(document, indent=2) + "\n"


def main(argv: List[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=str(REPO_ROOT), help="repository root holding the policy file")
    parser.add_argument("--output", default="", help="resource path (default: <root>/%s)" % OUTPUT)
    parser.add_argument("--check", action="store_true", help="fail when the committed resource is stale")
    args = parser.parse_args(argv)

    root = Path(args.root).resolve()
    output = Path(args.output) if args.output else root / OUTPUT
    try:
        expected = render(derive_tokens(root))
    except ContractError as error:
        print("scorer contract: %s" % error, file=sys.stderr)
        return 1

    if args.check:
        try:
            actual = output.read_text(encoding="utf-8")
        except OSError as error:
            print("scorer contract: cannot read %s: %s" % (output, error), file=sys.stderr)
            return 1
        if actual == expected:
            print("scorer contract: %s is current" % output)
            return 0
        print("scorer contract: %s is stale; run scripts/generate_scorer_contract.py" % output, file=sys.stderr)
        sys.stderr.writelines(
            difflib.unified_diff(
                actual.splitlines(keepends=True),
                expected.splitlines(keepends=True),
                fromfile=str(output),
                tofile="generated",
            )
        )
        return 1

    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(expected, encoding="utf-8")
    print("scorer contract: wrote %s" % output)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
