#!/usr/bin/env python3
"""Unattended model lifecycle actor.

Reads the findings JSON that ``cmd/model-discovery --json`` writes, decides what
changed at a connected provider, edits the checkout (a generated catalog data
file and the pool file), measures every model the running router can already
serve and writes a Markdown report for the pull request body.

Every provider in the findings whose listing is ``listed`` is followed, except
``openrouter`` (the operator drops OpenRouter); ``--providers`` is an optional
allowlist. Every advertised id becomes a catalog candidate: a new untiered
model, or a binding on the catalog model it is the same model as. Same-model
ids fold into one candidate by these generic rules, with no model or provider
names in the code:

* a route wrapper prefix (``hf:``, ``syn:``, ``infinite:``, any leading
  ``token:``) and any vendor path prefix (``a/b/...``, ``accounts/x/models/``)
  are stripped for identity;
* variant suffixes after a colon (``:floor``, ``:nitro``, ``:batch``, any
  ``:x``) fold into the base id, unless a suffix names a capability the
  policy lists under ``capability_variants`` (``:text``, ``:vision``): a
  capability variant stays its own candidate;
* a leading provider-alias token derived from the provider name (``codefast``
  for ``codefast_*``) is stripped when at least 4 characters remain;
* a trailing version token (``-N``, ``-N.N``, ``-vN``) merges with the base
  only when the base id exists in the same run's advertised set or catalog;
* a trailing 4-digit build token (``-1017``, ``-1214``) never merges: builds
  stay different models;
* two ids are one model when their compact forms (lowercase, separators
  removed) are equal, or one is a suffix of the other and the extra leading
  part is a vendor token some catalog model id uses as a path prefix;
* publisher evidence is complete: an id's path prefix plus any declared
  ``publisher``/``vendor`` metadata (including nested metadata) must agree —
  equal, or one a full token-prefix of the other. Sibling paths that share
  only a generic first token never fold;
* contradictions bind and retire nothing: the same id advertised with
  different facts across listing pages or between findings and confirmation,
  and a binding listed as both known and dropped, stay visible in
  ``unresolved`` and ``skipped``;
* competing identities create nothing: when more than one existing catalog id
  could be the advertised id, the advertised id stays in ``unresolved`` with
  the competing ids and binds nothing, so a second identity for one build
  never grows a third one; strong unambiguous evidence (the provider's own
  exact binding) still picks the existing id;
* a new model id never reuses an id the catalog, generated file or pool
  already carries, so a rejected constraint match cannot merge through another
  path;
* the generated Go file carries no constraint metadata, so a rerun of an
  already-bound upstream keeps the binding and reports the unknown constraints
  for review instead of guessing.

Price: the provider's published price wins; an unpriced id inherits the price
of the same provider's nearest bound model for that identity and is marked
``estimated`` in the report (never in generated code). A price is never taken
from another provider. ``--catalog`` reads the catalog JSON that
``cmd/model-discovery --catalog-json`` writes (model ids, per-provider upstream
ids and prices); without it the actor falls back to the findings, the generated
catalog file and the pool.

Difficulty centre (#437, #455). ``difficulty_center`` scores a model from the
graded holdout rows of an eval report as
``sum_b w_b * mean(q_i * d_i)_b / sum_b w_b * mean(q_i)_b`` over the easy/mid/
hard bands (equal reference weights, distinct prompts, the means over a band's
graded rows). A valid graded zero is data; a refused (explicit non-2xx,
malformed or ``null`` ``status``), rerouted (``selected_model`` naming another
model), throttled, errored, incompletely terminated (a ``finish_reason``
other than ``stop``/``end_turn``, including ``length`` and explicit ``null``, or
an omitted ``answer_complete``/``finish_reason`` that claims nothing; #421) or
ungraded row is missing. A ``dry_run`` report is
a mock and is refused before the pool is read. Older hand-written replays that omit ``status`` and
``selected_model`` are read as making no claim, which cannot prove identity.
A band with fewer than
``MIN_BAND_SAMPLES`` graded prompts, or an all-zero denominator, withholds
the observed centre and keeps the previous or fallback value as provisional.
``bench/nuri/eval_model.py`` records ``answer_complete`` and ``finish_reason``
(#421), and only an explicit complete-answer claim counts: a truncated answer,
a missing termination metadata row or a legacy row that never claimed
completion is missing here instead of counting as far as the judges scored it.
``--measure`` skips models that already have a pool row, so a provisional row never graduates in a normal
run; only a row measured for the first time can be written ``verified``.

Measurement sample (#384). ``measure`` passes ``--sample coverage`` to
``bench/nuri/eval_model.py``, so the ``--limit`` budget (default 12) is planned
across the coding/reasoning/tools/general domains and the easy/mid/hard bands
instead of ``expected_tier``; the tier round-robin missed the mid band entirely
and left every new centre provisional. Band coverage outranks the per-domain
remainder target, each band x domain cell takes evenly spaced positions across
its difficulty range so an equally graded sample is not easy-biased, and an
unlabelled row is spent only after every labelled row in every domain. The
report's ``sampling`` block lists the selected ids and the planned band/domain
counts with any shortfall, and the pull request body repeats them as a plan,
never as graded support. The default ``balanced`` sample and the latency
baselines are unchanged.

Graded evidence (#392). A model needs ``MIN_SAMPLES`` valid graded answers
before its measured skills are published, not merely that many inference
successes. ``graded_answers`` reads the report's ``graded`` count; only a
legacy report with none of the graded-split counters falls back to
``succeeded``. A present but malformed or contradictory count (negative,
non-integer or above ``succeeded``), or a partial report with split counters
but no ``graded``, is inconsistent evidence and counts as zero. Ungraded rows
and judge failures are not graded answers and are never inferred as zero
grades. Below the
threshold the model stays out of the pool and the run reports insufficient
evidence; re-measure once enough graded answers exist.
``--calibrate REPORT`` is the offline, advisory alternative: it scores an
existing eval report against the pool and writes a comparison marked
``candidate``/``adopted: false`` without touching the pool or the generated
catalog. ``--calibrate-out`` must name a new file: it is created exclusively
and never overwrites the pool, the input report or a link to either. Adopting
a candidate centre stays a reviewed edit of the pool.

It never merges, tags or releases, never writes outside the checkout and never
prints a credential. Every step fails closed: an edit it cannot make exactly,
a listing it cannot trust or a measurement it cannot grade ends the run with a
non-zero status and leaves the next decision to a person.
"""

from __future__ import annotations

import argparse
import copy
import difflib
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import types
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

FINDINGS_SCHEMA = "nuri-model-discovery-findings-v1"
CATALOG_SCHEMA = "nuri-model-catalog-v1"
POLICY_PATH = Path("config/nuri-lifecycle.json")
POLICY_SCHEMA = "nuri-lifecycle-policy-v1"
EVIDENCE_SCHEMA = "nuri-model-identity-evidence-v1"
CONSTRAINT_KEYS = (
    "weights",
    "weights_sha256",
    "weights_hash",
    "revision",
    "checkpoint",
    "build",
    "modalities",
    "capabilities",
    "context_window",
    "max_output_tokens",
    "funding",
    "funding_plan",
    "billing",
    "billing_plan",
)


class ActorError(RuntimeError):
    """A step the actor refuses to guess its way through."""


def load_policy(root: Optional[Path] = None) -> Dict[str, List[str]]:
    """Which providers the actor never follows and which it only reports.

    The names live in config/nuri-lifecycle.json, never in this file.
    """
    path = (root or Path(__file__).resolve().parent.parent) / POLICY_PATH
    try:
        document = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise ActorError("cannot read %s: %s" % (POLICY_PATH, error))
    if document.get("schema_version") != POLICY_SCHEMA:
        raise ActorError("%s is not a %s document" % (POLICY_PATH, POLICY_SCHEMA))
    for field in ("skip_providers", "curated_providers"):
        if not isinstance(document.get(field), list):
            raise ActorError("%s has no %s list" % (POLICY_PATH, field))
    capabilities = document.get("capability_variants")
    if not isinstance(capabilities, list) or not all(isinstance(token, str) for token in capabilities):
        raise ActorError("%s has no capability_variants list of names" % POLICY_PATH)
    return {
        "skip_providers": list(document["skip_providers"]),
        "curated_providers": list(document["curated_providers"]),
        "capability_variants": list(capabilities),
    }


POLICY = load_policy()
SKIP_PROVIDERS = tuple(POLICY["skip_providers"])
CURATED_PROVIDERS = tuple(POLICY["curated_providers"])
GENERATED_PATH = Path("internal/router/catalog/catalog_discovered.go")
POOL_PATH = Path("config/nuri-models.yaml")
HOLDOUT_PATH = Path("bench/nuri/holdout/prompts.jsonl")
EVAL_PATH = Path("bench/nuri/eval_model.py")
PROVIDERS_DIR = Path("internal/providers")

HEADER = "// Code generated by scripts/nuri_model_lifecycle.py. DO NOT EDIT."
MIN_SAMPLES = 3
DEFAULT_SPEED_SCORE = 0.5
SPEED_FLOOR = 0.05
SKILL_ORDER = ("coding", "reasoning", "tools", "general")
# Difficulty bands (#437). The centre is reported against this fixed reference mix,
# never against whichever bands a run happened to sample.
EASY_BAND = (0.0, 0.45)
MID_BAND = (0.45, 0.70)
HARD_BAND = (0.70, 1.0)
BAND_ORDER = ("easy", "mid", "hard")
REFERENCE_MIX = {"easy": 1.0, "mid": 1.0, "hard": 1.0}
MIN_BAND_SAMPLES = 2
# A band counts as supported only with this share of the reference weight in
# graded rows; below it the centre is withheld (incomplete evidence).
PROVISIONAL_CENTER = 0.55

KEY_RE = re.compile(r"^  (?P<id>[^\s#]\S*):\s*$")
FIELD_RE = re.compile(r"^ {4,}\S")
PROVIDER_CONST_RE = re.compile(r'^\s*(?:const\s+)?(Provider\w+)\s*=\s*"([^"]+)"')
MODEL_ROW_RE = re.compile(
    r'^\t\{ID: "(?P<id>[^"]+)", Source: (?P<source>\w+), '
    r"HMMTarget: (?P<hmm>true|false), Providers: \[\]ProviderBinding\{$"
)
BINDING_RE = re.compile(
    r"^\t\t\{Provider: providers\.(?P<const>\w+), UpstreamID: \"(?P<upstream>[^\"]*)\", "
    r"Price: Pricing\{InputUSDPer1M: (?P<input>[0-9.eE+-]+), "
    r"OutputUSDPer1M: (?P<output>[0-9.eE+-]+)\}\},?$"
)
MAP_KEY_RE = re.compile(r'^\t"(?P<id>[^"]+)":[ \t]+\{$')
RETIRED_RE = re.compile(r'^\t"(?P<id>[^"]+)":[ \t]+\{(?P<providers>[^}]*)\},$')
WRAPPER_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_-]*:")
BUILD_RE = re.compile(r"-\d{4,}$")
VERSION_RE = re.compile(r"-(?:v\d+|\d+\.\d+)$")


def load_findings(path: Path) -> Dict[str, Any]:
    document = json.loads(path.read_text(encoding="utf-8"))
    if document.get("schema_version") != FINDINGS_SCHEMA:
        raise ActorError(f"{path} is not a {FINDINGS_SCHEMA} document")
    providers = document.get("providers")
    if not isinstance(providers, list):
        raise ActorError(f"{path} has no providers list")
    return document


def load_catalog(path: Path) -> Dict[str, Any]:
    document = json.loads(path.read_text(encoding="utf-8"))
    if document.get("schema_version") != CATALOG_SCHEMA:
        raise ActorError(f"{path} is not a {CATALOG_SCHEMA} document")
    if not isinstance(document.get("models"), list):
        raise ActorError(f"{path} has no models list")
    return document


def compact(text: str) -> str:
    return re.sub(r"[^a-z0-9]", "", text.lower())


def canonical_json(document: Any) -> str:
    """Stable JSON for evidence snapshots, diffs and frozen input digests."""
    return json.dumps(document, sort_keys=True, indent=2, ensure_ascii=True) + "\n"


def stable_json(value: Any) -> str:
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)


def digest(document: Any) -> str:
    return hashlib.sha256(canonical_json(document).encode("utf-8")).hexdigest()


def natural_key(text: str) -> tuple:
    """Deterministic ordering that keeps numeric suffixes in numeric order."""
    return tuple((1, int(part)) if part.isdigit() else (0, part) for part in re.split(r"(\d+)", text) if part)


def normalize_value(value: Any) -> Any:
    if isinstance(value, list):
        return sorted((normalize_value(item) for item in value), key=lambda item: stable_json(item))
    if isinstance(value, dict):
        return {str(key): normalize_value(item) for key, item in sorted(value.items()) if item is not None}
    return value


def item_metadata(item: Dict[str, Any]) -> Dict[str, Any]:
    nested = item.get("metadata") if isinstance(item.get("metadata"), dict) else {}
    found: Dict[str, Any] = {}
    for key in CONSTRAINT_KEYS:
        if item.get(key) is not None:
            found[key] = normalize_value(item[key])
        elif nested.get(key) is not None:
            found[key] = normalize_value(nested[key])
    for key, value in nested.items():
        if str(key) not in found and value is not None:
            found[str(key)] = normalize_value(value)
    for key in ("protocol", "publisher", "vendor"):
        if item.get(key) is not None:
            found[key] = normalize_value(item[key])
    return {key: found[key] for key in sorted(found)}


def entry_constraints(item: Dict[str, Any]) -> Dict[str, Any]:
    """Declared identity/serving metadata. Unknown means absent, never guessed."""
    metadata = item_metadata(item)
    metadata.pop("protocol", None)
    metadata.pop("publisher", None)
    metadata.pop("vendor", None)
    return metadata


def constraints_compatible(left: Dict[str, Any], right: Dict[str, Any]) -> bool:
    """Equivalence by metadata only when both sides declare the same constraints."""
    return left == right


def grounded_parts(raw: str, capabilities: Optional[set]) -> Tuple[str, str, str]:
    base, kept = model_parts(raw, capabilities)
    if "/" in base:
        publisher, name = base.rsplit("/", 1)
    else:
        publisher, name = "", base
    return base, publisher, name + kept


def publisher_tokens(publisher: str) -> List[str]:
    return [token for token in re.split(r"[^a-z0-9]+", publisher.lower()) if token]


def publishers_compatible(left: str, right: str) -> bool:
    """Publisher roots must agree; a shared generic suffix is not identity.

    Two explicit publishers agree only when they are equal or one is a full
    token-prefix of the other (a parent publisher and its sub-imprint). Sibling
    paths that merely share a generic first token (``open-east``/``open-west``)
    are not identity evidence.
    """
    if not left or not right:
        return True
    if left.lower() == right.lower():
        return True
    left_tokens, right_tokens = publisher_tokens(left), publisher_tokens(right)
    if not left_tokens or not right_tokens:
        return False
    shorter, longer = (left_tokens, right_tokens) if len(left_tokens) <= len(right_tokens) else (right_tokens, left_tokens)
    return longer[: len(shorter)] == shorter


def publisher_evidence(publisher: str, metadata: Dict[str, Any]) -> List[str]:
    """Every explicit publisher signal: the id's path prefix plus declared
    ``publisher``/``vendor`` metadata (already flattened from nested metadata)."""
    found: List[str] = []
    if publisher:
        found.append(publisher)
    for key in ("publisher", "vendor"):
        value = metadata.get(key)
        if isinstance(value, str) and value and value not in found:
            found.append(value)
    return found


# Reviewed publisher aliases (#557): catalog model-id prefix <-> upstream prefix
# pairs verified against bindings in internal/router/catalog/catalog.go. An alias
# relaxes the publisher veto only together with exact-endpoint proof for that
# catalog model; alone it never binds, and unreviewed pairs keep the #551 veto.
PUBLISHER_ALIASES = {
    frozenset(pair)
    for pair in (
        ("minimax", "minimaxai"),  # minimax/minimax-m2.7 <-> MiniMaxAI/MiniMax-M2.7 (Together)
        ("z-ai", "zai-org"),  # z-ai/glm-5.2 <-> zai-org/GLM-5.2 (Together)
        ("xiaomi", "xiaomimimo"),  # xiaomi/mimo-v2.6-flash <-> XiaomiMiMo/MiMo-V2.6-Flash (DeepInfra)
    )
}


def publisher_evidence_compatible(left: Sequence[str], right: Sequence[str], aliases: bool = False) -> bool:
    return all(
        publishers_compatible(a, b)
        or (aliases and frozenset((a.lower(), b.lower())) in PUBLISHER_ALIASES)
        for a in left
        for b in right
    )


def publisher_gate(offer: Sequence[str], model: Sequence[str], endpoint_proof: bool) -> bool:
    """The one publisher gate every identity path shares (#551, #557, #558).

    Explicit publisher evidence must agree, or a reviewed alias relaxes the veto
    only together with exact-endpoint proof. The alias alone never folds: both the
    candidate paths in identity_target and the known-binding fold in plan() must
    ask this same question, or a fold contradicts the "kept separate for review"
    note the candidate path just recorded.
    """
    if publisher_evidence_compatible(offer, model):
        return True
    return endpoint_proof and publisher_evidence_compatible(offer, model, aliases=True)


def model_publisher_evidence(model_id: str, knowledge: Dict[str, Any], capabilities: Optional[set] = None) -> List[str]:
    """The publisher evidence a catalog model carries: its id prefix plus declared metadata."""
    return publisher_evidence(model_publisher(model_id, capabilities), knowledge.get(model_id, {}).get("metadata", {}))


def endpoint_proven(model_id: str, endpoints: set, knowledge: Dict[str, Any], capabilities: Optional[set] = None) -> bool:
    """Exact-endpoint proof: a catalog binding of this model spells one of these endpoints."""
    return any(
        endpoint_identity(str(binding.get("upstream_id") or ""), capabilities) in endpoints
        for binding in knowledge.get(model_id, {}).get("providers", {}).values()
    )


def offer_endpoints(record: Dict[str, Any], capabilities: Optional[set] = None) -> set:
    """Every endpoint an offer claims: its advertised id and the upstream the findings say it is bound to."""
    endpoints = {endpoint_identity(record["raw"], capabilities)}
    bound_up = str(record["entry"].get("bound_upstream_id") or "")
    if bound_up:
        endpoints.add(endpoint_identity(bound_up, capabilities))
    return endpoints


def offer_accepts_model(record: Dict[str, Any], model_id: str, knowledge: Dict[str, Any], capabilities: Optional[set]) -> bool:
    """Whether an offered record may take this catalog model's identity (#558).

    The same question identity_target asks of every candidate, asked again wherever a
    record is about to be carried onto a model it did not resolve to itself: joining a
    cluster's fold, or inheriting its price. A bare id declares no publisher; an offer
    spelling the model's own bound upstream on this provider makes no cross-publisher
    claim; otherwise the shared publisher gate decides, alias only with endpoint proof.
    """
    offer = record["publisher_evidence"]
    if not offer:
        return True
    model = model_publisher_evidence(model_id, knowledge, capabilities)
    if publisher_evidence_compatible(offer, model):
        return True
    endpoints = offer_endpoints(record, capabilities)
    bound_here = str(
        (knowledge.get(model_id, {}).get("providers", {}).get(record["provider"]) or {}).get("upstream_id") or ""
    )
    if bound_here and endpoint_identity(bound_here, capabilities) in endpoints:
        return True
    return publisher_gate(offer, model, endpoint_proven(model_id, endpoints, knowledge, capabilities))


def endpoint_identity(raw: str, capabilities: Optional[set] = None) -> str:
    """Publisher-preserving normalized upstream spelling for exact binding evidence."""
    base, kept = model_parts(raw, capabilities)
    return re.sub(r"[^a-z0-9/]", "", base.lower()) + kept


def model_publisher(model_id: str, capabilities: Optional[set] = None) -> str:
    return grounded_parts(model_id, capabilities)[1]


def capability_tokens(policy: Dict[str, List[str]]) -> set:
    return {compact(token) for token in policy["capability_variants"]}


CAPABILITY_TOKENS = capability_tokens(POLICY)


ACCOUNTS_RE = re.compile(r"^accounts/[^/]+/models/")


def model_parts(raw: str, capabilities: Optional[set]) -> Tuple[str, str]:
    """Strip a route wrapper and retain only capability tags, including on bare ids."""
    tokens = CAPABILITY_TOKENS if capabilities is None else capabilities
    text = ACCOUNTS_RE.sub("", raw.strip())
    # In "large:vision", "large" is the model, not a wrapper like "syn:large".
    if WRAPPER_RE.match(text) and compact(text.split(":", 2)[1]) not in tokens:
        text = text.split(":", 1)[1]
    base, *tags = text.lower().split(":")
    return base, "".join(":" + tag for tag in tags if compact(tag) in tokens)


def normalized_identity(raw: str, provider: Optional[str] = None, capabilities: Optional[set] = None) -> str:
    base, kept = model_parts(raw, capabilities)
    base = base.rsplit("/", 1)[-1]
    if provider:
        alias = provider.split("_", 1)[0].lower()
        if base.startswith(alias):
            rest = base[len(alias):].lstrip("-_.")
            if len(rest) >= 4:
                base = rest
    return base + kept


def new_model_id(upstream: str, provider: str, capabilities: Optional[set] = None) -> str:
    """The catalog id for a model no catalog row knows: no route wrapper, no foldable variant suffix,
    and the provider name when the advertised id carries no vendor path."""
    base, kept = model_parts(upstream, capabilities)
    text = base + kept
    return text if "/" in text else "%s/%s" % (provider, text)


class Identities:
    """Resolves advertised and catalog ids to one group key per model."""

    def __init__(
        self, advertised: Sequence[str], catalog_ids: Sequence[str], capabilities: Optional[set] = None
    ) -> None:
        self.capabilities = CAPABILITY_TOKENS if capabilities is None else capabilities
        self.universe = {compact(normalized_identity(raw, capabilities=self.capabilities)) for raw in advertised}
        self.universe |= {
            compact(normalized_identity(raw, capabilities=self.capabilities)) for raw in catalog_ids
        }
        self.memo: Dict[str, str] = {}

    def resolve(self, norm: str) -> str:
        if norm in self.memo:
            return self.memo[norm]
        result = norm
        if not BUILD_RE.search(norm):
            match = VERSION_RE.search(norm)
            if match:
                base = norm[: match.start()]
                if base and compact(base) in self.universe:
                    result = self.resolve(base)
        self.memo[norm] = result
        return result

    def key(self, raw: str, provider: Optional[str] = None) -> str:
        return compact(self.resolve(normalized_identity(raw, provider, self.capabilities)))


def catalog_knowledge(
    catalog: Optional[Dict[str, Any]],
    state: Dict[str, Any],
    findings: Dict[str, Any],
    pool: Pool,
    constants: Dict[str, str],
) -> Dict[str, Any]:
    """Model ids, per-provider upstream ids and prices the actor can trust."""
    knowledge: Dict[str, Any] = {}
    const_names = {const: name for name, const in constants.items()}

    def note(
        model_id: str,
        provider: Optional[str] = None,
        upstream: str = "",
        price: Optional[Tuple[float, float]] = None,
        tier: str = "",
        constraints: Optional[Dict[str, Any]] = None,
        metadata: Optional[Dict[str, Any]] = None,
    ) -> None:
        entry = knowledge.setdefault(model_id, {"tier": "unknown", "providers": {}})
        if tier:
            entry["tier"] = tier
        if constraints and not provider:
            entry.setdefault("constraints", {})
            for key in sorted(constraints or {}):
                entry["constraints"].setdefault(key, constraints[key])
        if metadata and not provider:
            entry.setdefault("metadata", {})
            for key in sorted(metadata):
                entry["metadata"].setdefault(key, metadata[key])
        if provider:
            binding = entry["providers"].setdefault(
                provider, {"upstream_id": "", "input": None, "output": None}
            )
            if upstream:
                binding["upstream_id"] = upstream
            if constraints:
                binding.setdefault("constraints", {})
                for key in sorted(constraints):
                    binding["constraints"].setdefault(key, constraints[key])
            if metadata:
                binding.setdefault("metadata", {})
                for key in sorted(metadata):
                    binding["metadata"].setdefault(key, metadata[key])
            if price is not None and binding["input"] is None:
                binding["input"], binding["output"] = price

    if catalog:
        for model in sorted(catalog["models"], key=lambda item: natural_key(str(item.get("id", "")))):
            model_constraints = entry_constraints(model)
            model_meta = item_metadata(model)
            note(model["id"], tier=model.get("tier") or "", constraints=model_constraints, metadata=model_meta)
            bindings = sorted(
                model.get("bindings") or [],
                key=lambda item: (str(item.get("provider", "")), str(item.get("upstream_id", ""))),
            )
            for binding in bindings:
                note(
                    model["id"],
                    provider=binding["provider"],
                    upstream=binding.get("upstream_id") or "",
                    price=(float(binding["input_usd_per_1m"]), float(binding["output_usd_per_1m"])),
                    constraints=entry_constraints(binding),
                    metadata=item_metadata(binding),
                )
    generated = sorted(
        [(model_id, model["bindings"]) for model_id, model in state["models"].items()],
        key=lambda item: natural_key(str(item[0])),
    )
    generated += sorted(
        [(model_id, bindings) for model_id, bindings in state["bindings"].items() if bindings],
        key=lambda item: natural_key(str(item[0])),
    )
    for model_id, bindings in generated:
        note(model_id)
        for binding in sorted(bindings, key=lambda item: (item["const"], item["upstream_id"])):
            note(
                model_id,
                provider=const_names.get(binding["const"], binding["const"]),
                upstream=binding["upstream_id"],
                price=(binding["input"], binding["output"]),
                constraints=entry_constraints(binding),
                metadata=item_metadata(binding),
            )
    for model_id in sorted(pool.model_ids(), key=natural_key):
        price = None
        inputs, outputs = pool.field(model_id, "input_usd"), pool.field(model_id, "output_usd")
        if inputs and outputs:
            try:
                price = (float(inputs), float(outputs))
            except ValueError:
                price = None
        note(model_id, provider=pool.field(model_id, "provider"), price=price)
    for provider in sorted(findings.get("providers") or [], key=lambda item: natural_key(str(item.get("provider", "")))):
        for entry in sorted(
            (provider.get("known") or []) + (provider.get("dropped") or []),
            key=lambda item: (natural_key(str(item.get("model_id", ""))), natural_key(str(item.get("upstream_id", "")))),
        ):
            note(entry["model_id"], tier=entry.get("tier") or "")
        for entry in sorted(
            provider.get("known") or [],
            key=lambda item: (natural_key(str(item.get("model_id", ""))), natural_key(str(item.get("upstream_id", "")))),
        ):
            note(
                entry["model_id"],
                provider=provider["provider"],
                upstream=entry["upstream_id"],
                constraints=entry_constraints(entry),
                metadata=item_metadata(entry),
            )
    return knowledge

def family_key(key: str) -> str:
    """The identity key without its trailing build token: the model family.

    Identity keys are compact, so the build token may arrive without its dash.
    """
    return re.sub(r"\d{4,}$", "", BUILD_RE.sub("", key))


def family_forms(key: str, vendors: Sequence[str]) -> set:
    """The family key, and the same key without a leading vendor token the catalog already uses."""
    family = family_key(key)
    forms = {family}
    for vendor in vendors:
        if family.startswith(vendor) and len(family) - len(vendor) >= 3:
            forms.add(family[len(vendor):])
    return forms


def inherited_price(
    knowledge: Dict[str, Any],
    provider: str,
    key: str,
    identities: Identities,
    allowed: Optional[set] = None,
    vendors: Sequence[str] = (),
) -> Optional[Tuple[str, Tuple[float, float]]]:
    """The same provider's price for the same model, never another model's and never another provider's.

    A donor must share the identity family (the identity without its build token, with or without
    a leading vendor token). Name similarity alone never qualifies: a prefix match priced one model
    from another.
    """
    wanted = family_forms(key, vendors)
    for model_id in sorted(knowledge):
        if allowed is not None and model_id not in allowed:
            continue
        binding = knowledge[model_id]["providers"].get(provider)
        if not binding or binding["input"] is None:
            continue
        if wanted & family_forms(identities.key(model_id), vendors):
            return model_id, (binding["input"], binding["output"])
    return None


def usable_price(entry: Dict[str, Any]) -> bool:
    """A published price both sides of which are positive. A provider that advertises zero is not a price:
    every catalog row must list a positive primary price."""
    if not entry.get("priced"):
        return False
    try:
        return float(entry.get("input_usd_per_1m") or 0) > 0 and float(entry.get("output_usd_per_1m") or 0) > 0
    except (TypeError, ValueError):
        return False


def canonical_entry(entries: Sequence[Dict[str, Any]]) -> Dict[str, Any]:
    return min(
        entries,
        key=lambda entry: (":" in entry["id"], bool(WRAPPER_RE.match(entry["id"])), len(entry["id"]), entry["id"]),
    )


def provider_constants(root: Path) -> Dict[str, str]:
    """Map a provider name to the Go constant that names it."""
    names: Dict[str, str] = {}
    for source in sorted((root / PROVIDERS_DIR).glob("*.go")):
        if source.name.endswith("_test.go"):
            continue
        for line in source.read_text(encoding="utf-8").splitlines():
            match = PROVIDER_CONST_RE.match(line)
            if match:
                names.setdefault(match.group(2), match.group(1))
    return names


def number(value: float) -> str:
    text = repr(float(value))
    if text.endswith(".0"):
        text = text[:-2]
    return text


def unit_interval(value: Any, name: str) -> float:
    """A finite number in [0, 1]; bool, NaN, inf, strings and out-of-range values are rejected."""
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not (0.0 <= value <= 1.0):
        raise ValueError("%s must be a finite number in [0, 1], got %r" % (name, value))
    return float(value)


def result_rows(report: Any) -> List[Dict[str, Any]]:
    """The ``results`` rows of an eval report (#455).

    A mock or malformed report is a ValueError, never a crash.
    ``bench/nuri/eval_model.py --dry-run`` writes a truthy ``dry_run`` and gives
    every row ``status: 200`` with a deterministic mock quality. Those rows are not
    evidence for any model, so the whole report is refused here, before the pool
    is read or anything is written. An absent or false ``dry_run`` is a real
    report or an older hand-written replay, which never carried the key.
    """
    if not isinstance(report, dict):
        raise ValueError("eval report must be a JSON object, got %s" % type(report).__name__)
    if report.get("dry_run"):
        raise ValueError("dry-run eval report: mock qualities are not evidence for any model")
    rows = report.get("results")
    if rows is None:
        return []
    if not isinstance(rows, list) or not all(isinstance(row, dict) for row in rows):
        raise ValueError("eval report results must be a list of result rows")
    return rows


def row_served(row: Dict[str, Any]) -> bool:
    """Whether a result row records a served answer (#455).

    ``bench/nuri/eval_model.py`` writes ``200`` for a served answer and an
    explicit ``null`` (with ``error`` set) when the request never completed. An
    explicit ``null`` is therefore not served, whatever quality the row still
    carries. Only an absent ``status`` is left to the row's error,
    ``finish_reason`` and quality: older hand-written replays omit the key, and
    that is the one compatibility assumption here. An explicit status must be an
    integer 2xx code: any other code (a refusal, a throttle, a redirect) or a
    malformed value (bool, float, string, list) marks the row as not served,
    whatever quality or error it also carries.
    """
    if "status" not in row:
        return True
    status = row["status"]
    return isinstance(status, int) and not isinstance(status, bool) and 200 <= status < 300


def row_attributable(row: Dict[str, Any]) -> bool:
    """Whether a result row's grade belongs to the model it was requested for (#455).

    ``bench/nuri/eval_model.py`` records the requested model as ``model`` and the
    model the router actually served as ``selected_model``. A present
    ``selected_model`` must be a nonempty string equal to ``model``: a different
    string (a fallback, a reroute) graded another model, and an explicit ``null``
    is what eval_model.py leaves when no answer was attributed. Neither is
    verified support for this model, whatever status or quality the row carries.
    Only an absent ``selected_model`` is accepted as making no claim: older
    hand-written replays omit the key, and that is the one compatibility
    assumption here. An omission cannot prove identity; it merely withholds
    nothing.
    """
    if "selected_model" not in row:
        return True
    selected = row["selected_model"]
    return isinstance(selected, str) and bool(selected) and selected == row.get("model")


def row_claims_complete_answer(row: Dict[str, Any]) -> bool:
    """Whether a result row explicitly claims a normally terminated answer (#421).

    ``bench/nuri/eval_model.py`` records both ``answer_complete`` and
    ``finish_reason`` on every row. A row may promote, teach the pool config or
    verify a lifecycle centre only when it explicitly claims completion.
    The rule matches the evaluator: ``finish_reason`` is required and must be
    an accepted stop reason; ``answer_complete`` must be true whenever the key
    is present. A row that omits both keys (an older hand-written replay),
    that carries an explicit null, or that claims completion without naming a
    reason (partial metadata) makes no claim at all and is not evidence, just
    like a truncated answer. A contradiction fails closed.
    """
    if "answer_complete" in row:
        if row["answer_complete"] is not True:
            return False
        return row.get("finish_reason") in ("stop", "end_turn")
    if "finish_reason" in row:
        return row["finish_reason"] in ("stop", "end_turn")
    return False


def row_judge_failed(row: Dict[str, Any]) -> bool:
    """Whether any recorded judge verdict failed (#421 re-review).

    A quorum of healthy judges still grades the row in the eval report, but a
    failed judge is incomplete evidence: the row is missing support and can
    never mark a lifecycle centre verified. Rows without recorded verdicts
    (older hand-written replays) make no judge claim; a malformed verdict
    entry or a present non-list verdict record fails closed.
    """
    verdicts = row.get("judge_results")
    if not isinstance(verdicts, list):
        # Absent or explicit null makes no judge claim; a present non-list
        # record is malformed and fails closed (#421 final review).
        return "judge_results" in row and verdicts is not None
    return any(
        not isinstance(verdict, dict) or bool(verdict.get("failure"))
        for verdict in verdicts
    )


def parse_generated(text: str) -> Dict[str, Any]:
    """Read the generated catalog file back into the actor's own state."""
    state: Dict[str, Any] = {"models": {}, "bindings": {}, "retired": {}}
    section: Optional[str] = None
    current: Optional[str] = None
    for line in text.splitlines():
        if line in ("", HEADER, "package catalog"):
            continue
        if line.startswith("import "):
            continue
        if line in ("var discoveredModels = []Model{}", "var discoveredModels = []Model{"):
            section, current = "models", None
            continue
        if line in (
            "var discoveredBindings = map[string][]ProviderBinding{}",
            "var discoveredBindings = map[string][]ProviderBinding{",
        ):
            section, current = "bindings", None
            continue
        if line in ("var retiredBindings = map[string][]string{}", "var retiredBindings = map[string][]string{"):
            section, current = "retired", None
            continue
        if section is None:
            raise ActorError(f"unexpected line in {GENERATED_PATH}: {line!r}")
        if line == "}":
            section, current = None, None
            continue
        if section == "retired":
            match = RETIRED_RE.match(line)
            if not match:
                raise ActorError(f"unexpected retired row: {line!r}")
            state["retired"][match.group("id")] = sorted(
                provider.split(".", 1)[1] for provider in match.group("providers").split(",") if provider.strip()
            )
            continue
        if line in ("\t},", "\t}},"):
            current = None
            continue
        if section == "models" and current is None:
            match = MODEL_ROW_RE.match(line)
            if not match:
                raise ActorError(f"unexpected discovered model row: {line!r}")
            current = match.group("id")
            state["models"][current] = {
                "source": match.group("source"),
                "hmm_target": match.group("hmm") == "true",
                "bindings": [],
            }
            continue
        if section == "bindings" and current is None:
            match = MAP_KEY_RE.match(line)
            if not match:
                raise ActorError(f"unexpected discovered binding row: {line!r}")
            current = match.group("id")
            state["bindings"][current] = []
            continue
        match = BINDING_RE.match(line)
        if not match or current is None:
            raise ActorError(f"unexpected binding line: {line!r}")
        target = state["models"][current]["bindings"] if section == "models" else state["bindings"][current]
        target.append(
            {
                "const": match.group("const"),
                "upstream_id": match.group("upstream"),
                "input": float(match.group("input")),
                "output": float(match.group("output")),
            }
        )
    return state


def binding_line(binding: Dict[str, Any]) -> str:
    return (
        "\t\t{Provider: providers.%s, UpstreamID: %s, "
        "Price: Pricing{InputUSDPer1M: %s, OutputUSDPer1M: %s}},"
        % (
            binding["const"],
            json.dumps(binding["upstream_id"]),
            number(binding["input"]),
            number(binding["output"]),
        )
    )


def render_generated(state: Dict[str, Any]) -> str:
    lines = [HEADER, "", "package catalog", ""]
    consts = [
        binding["const"]
        for model in state["models"].values()
        for binding in model["bindings"]
    ] + [
        binding["const"]
        for bindings in state["bindings"].values()
        for binding in bindings
    ] + [
        const for providers in state["retired"].values() for const in providers
    ]
    if consts:
        lines += ['import "weave-os/router/internal/providers"', ""]
    lines.append("var discoveredModels = []Model{" if state["models"] else "var discoveredModels = []Model{}")
    for model_id in sorted(state["models"]):
        model = state["models"][model_id]
        lines.append(
            '\t{ID: %s, Source: %s, HMMTarget: %s, Providers: []ProviderBinding{'
            % (json.dumps(model_id), model["source"], "true" if model["hmm_target"] else "false")
        )
        lines += [binding_line(binding) for binding in model["bindings"]]
        lines.append("\t}},")
    if state["models"]:
        lines.append("}")
    lines.append("")
    bound = {model_id: bindings for model_id, bindings in state["bindings"].items() if bindings}
    lines.append(
        "var discoveredBindings = map[string][]ProviderBinding{"
        if bound
        else "var discoveredBindings = map[string][]ProviderBinding{}"
    )
    for model_id in sorted(bound):
        lines.append("\t%s: {" % json.dumps(model_id))
        lines += [binding_line(binding) for binding in bound[model_id]]
        lines.append("\t},")
    if bound:
        lines.append("}")
    lines.append("")
    lines.append(
        "var retiredBindings = map[string][]string{"
        if state["retired"]
        else "var retiredBindings = map[string][]string{}"
    )
    for model_id in sorted(state["retired"]):
        lines.append(
            "\t%s: {%s},"
            % (
                json.dumps(model_id),
                ", ".join("providers." + const for const in sorted(state["retired"][model_id])),
            )
        )
    if state["retired"]:
        lines.append("}")
    lines.append("")
    return "\n".join(lines)


class Pool:
    """The pool file as text, so comments and layout survive an edit."""

    def __init__(self, text: str) -> None:
        lines = text.split("\n")
        start = next((index for index, line in enumerate(lines) if line == "models:"), None)
        if start is None:
            raise ActorError(f"{POOL_PATH} has no models section")
        end = len(lines)
        for index in range(start + 1, len(lines)):
            if lines[index] and not lines[index][0].isspace():
                end = index
                break
        self.head = lines[: start + 1]
        self.tail = lines[end:]
        self.blocks: List[List[str]] = []
        pending: List[str] = []
        current: Optional[List[str]] = None
        for line in lines[start + 1 : end]:
            match = KEY_RE.match(line)
            if match:
                if current is not None:
                    self.blocks.append(current)
                current = pending + [line]
                pending = []
            elif FIELD_RE.match(line) and current is not None:
                current.append(line)
            else:
                if current is not None:
                    self.blocks.append(current)
                    current = None
                pending.append(line)
        if current is not None:
            self.blocks.append(current)
        self.preamble = pending

    @staticmethod
    def key_line(block: Sequence[str]) -> str:
        for line in block:
            if KEY_RE.match(line):
                return line
        raise ActorError("pool block without a model key")

    def model_ids(self) -> List[str]:
        return [KEY_RE.match(self.key_line(block)).group("id") for block in self.blocks]

    def block(self, model_id: str) -> Optional[List[str]]:
        for block in self.blocks:
            if KEY_RE.match(self.key_line(block)).group("id") == model_id:
                return block
        return None

    def field(self, model_id: str, name: str) -> Optional[str]:
        block = self.block(model_id)
        if block is None:
            return None
        for line in block:
            if line.startswith("    %s:" % name):
                return line.split(":", 1)[1].strip()
        return None

    def providers(self) -> List[str]:
        found = []
        for model_id in self.model_ids():
            provider = self.field(model_id, "provider")
            if provider and provider not in found:
                found.append(provider)
        return found

    def remove(self, model_id: str) -> bool:
        for index, block in enumerate(self.blocks):
            if KEY_RE.match(self.key_line(block)).group("id") == model_id:
                del self.blocks[index]
                return True
        return False

    def upsert(self, model_id: str, fields: Sequence[str]) -> None:
        self.set_block(model_id, ["  %s:" % model_id] + ["    %s" % field for field in fields])

    def set_block(self, model_id: str, block: Sequence[str]) -> None:
        for index, existing in enumerate(self.blocks):
            if KEY_RE.match(self.key_line(existing)).group("id") == model_id:
                self.blocks[index] = list(block)
                return
        self.blocks.append([""] + list(block))

    def render(self) -> str:
        lines = list(self.head)
        for block in self.blocks:
            lines += block
        lines += self.preamble
        lines += self.tail
        text = "\n".join(lines)
        return text if text.endswith("\n") else text + "\n"


def holdout_difficulties(root: Path) -> Dict[str, float]:
    difficulties: Dict[str, float] = {}
    for line in (root / HOLDOUT_PATH).read_text(encoding="utf-8").splitlines():
        if not line.strip():
            continue
        prompt = json.loads(line)
        try:
            difficulties[str(prompt["id"])] = float(prompt["target_difficulty"])
        except (KeyError, TypeError, ValueError):
            continue
    return difficulties


def discovered_bindings(state: Dict[str, Any], model_id: str) -> List[Dict[str, Any]]:
    if model_id in state["models"]:
        return state["models"][model_id]["bindings"]
    return state["bindings"].setdefault(model_id, [])


def add_discovered_binding(state: Dict[str, Any], model_id: str, binding: Dict[str, Any]) -> None:
    """A model carries one binding per provider: the newest advertised id wins."""
    bindings = discovered_bindings(state, model_id)
    kept = [entry for entry in bindings if entry["const"] != binding["const"]]
    kept.append(binding)
    if model_id in state["models"]:
        state["models"][model_id]["bindings"] = kept
    else:
        state["bindings"][model_id] = kept


def retire_binding(state: Dict[str, Any], model_id: str, const: str, upstream: str) -> str:
    """Take one advertised id off a model and report where the binding lived."""
    bindings = discovered_bindings(state, model_id)
    if any(entry["const"] == const and entry["upstream_id"] == upstream for entry in bindings):
        kept = [
            entry for entry in bindings if not (entry["const"] == const and entry["upstream_id"] == upstream)
        ]
        if model_id in state["models"]:
            state["models"][model_id]["bindings"] = kept
        else:
            state["bindings"][model_id] = kept
        return "generated"
    state["retired"].setdefault(model_id, [])
    if const not in state["retired"][model_id]:
        state["retired"][model_id].append(const)
    return "catalog"


def binding_row_key(field: str, row: Dict[str, Any]) -> Tuple[str, ...]:
    if field == "unbound":
        return (str(row.get("id", "")),)
    return (str(row.get("model_id", "")), str(row.get("upstream_id", "")))


def cross_page_conflicts(provider: Dict[str, Any]) -> List[Dict[str, Any]]:
    """Contradictions between merged pages, and between known and dropped kinds.

    Conflicting rows are dropped from the merged listing so nothing binds or
    retires from them; the conflict stays visible for a person.
    """
    conflicts: List[Dict[str, Any]] = []
    name = str(provider.get("provider", ""))
    for field in ("known", "dropped", "unbound"):
        groups: Dict[Tuple[str, ...], List[Dict[str, Any]]] = {}
        for row in provider.get(field) or []:
            groups.setdefault(binding_row_key(field, row), []).append(row)
        kept: List[Dict[str, Any]] = []
        for key, rows in groups.items():
            if len({stable_json(row) for row in rows}) > 1:
                conflicts.append(
                    {
                        "model": key[0],
                        "provider": name,
                        "reason": "Conflicting duplicate %s rows for %s on %s across pages; left for a person"
                        % (field, key[0], name),
                    }
                )
                continue
            kept.append(rows[0])
        provider[field] = kept
    known_keys = {binding_row_key("known", row) for row in provider.get("known") or []}
    dropped_keys = {binding_row_key("dropped", row) for row in provider.get("dropped") or []}
    for model_id, upstream in sorted(known_keys & dropped_keys):
        conflicts.append(
            {
                "model": model_id,
                "provider": name,
                "reason": "%s is both known and dropped on %s; left for a person" % (upstream, name),
            }
        )
    return conflicts


def cross_kind_drop_keys(document: Dict[str, Any]) -> set:
    """(provider, model, upstream) listed as both known and dropped: never retire."""
    keys = set()
    for provider in document.get("providers") or []:
        known = {binding_row_key("known", row) for row in provider.get("known") or []}
        dropped = {binding_row_key("dropped", row) for row in provider.get("dropped") or []}
        for model_id, upstream in known & dropped:
            keys.add((str(provider.get("provider", "")), model_id, upstream))
    return keys


def cross_document_conflicts(
    findings_doc: Dict[str, Any], confirmation_doc: Dict[str, Any]
) -> Tuple[List[Dict[str, Any]], set]:
    """The same binding advertised with different facts in the two listings.

    Conflicting rows are removed from the findings so nothing binds or retires
    from a contradiction; the returned drop keys are blocked as well.
    """
    conflicts: List[Dict[str, Any]] = []
    blocked: set = set()
    confirmed_by_provider = {
        str(provider.get("provider", "")): provider for provider in confirmation_doc.get("providers") or []
    }
    for provider in findings_doc.get("providers") or []:
        name = str(provider.get("provider", ""))
        other = confirmed_by_provider.get(name)
        if not other or provider.get("status") != "listed" or other.get("status") != "listed":
            continue
        for field in ("known", "dropped", "unbound"):
            other_rows = {binding_row_key(field, row): stable_json(row) for row in other.get(field) or []}
            kept: List[Dict[str, Any]] = []
            for row in provider.get(field) or []:
                key = binding_row_key(field, row)
                if key in other_rows and other_rows[key] != stable_json(row):
                    conflicts.append(
                        {
                            "model": key[0],
                            "provider": name,
                            "reason": "Conflicting %s rows for %s on %s between listings; left for a person"
                            % (field, key[0], name),
                        }
                    )
                    if field == "dropped":
                        blocked.add((name, key[0], key[1]))
                    continue
                kept.append(row)
            provider[field] = kept
    return conflicts, blocked


def normalize_findings_document(document: Dict[str, Any]) -> Tuple[Dict[str, Any], List[Dict[str, Any]]]:
    """Sort, dedupe repeated pages and flag conflicting duplicate facts."""
    conflicts: List[Dict[str, Any]] = []
    merged: Dict[str, Dict[str, Any]] = {}
    for provider in sorted(
        document.get("providers") or [],
        key=lambda item: (str(item.get("provider", "")), str(item.get("status", "")), stable_json(item)),
    ):
        name = str(provider.get("provider", ""))
        status = str(provider.get("status", ""))
        current = merged.get(name)
        if current is None:
            current = {
                "provider": name,
                "status": status,
                "error_class": provider.get("error_class", ""),
                "status_code": provider.get("status_code", 0),
                "upstream_code": str(provider.get("upstream_code") or ""),
                "known": [],
                "unbound": [],
                "dropped": [],
            }
            merged[name] = current
        elif current.get("status") != status:
            conflicts.append(
                {
                    "provider": name,
                    "reason": "Conflicting duplicate listing status (%s vs %s); left for a person"
                    % (current.get("status"), status),
                }
            )
            current["status"] = "conflict"
            continue
        for field in ("known", "dropped"):
            buckets_by_binding: Dict[Tuple[str, str], List[Dict[str, Any]]] = {}
            for item in provider.get(field) or []:
                cleaned = copy.deepcopy(item)
                binding_key = (str(cleaned.get("model_id", "")), str(cleaned.get("upstream_id", "")))
                buckets_by_binding.setdefault(binding_key, []).append(cleaned)
            for binding_key, variants in buckets_by_binding.items():
                unique = []
                for variant in variants:
                    if not any(stable_json(existing) == stable_json(variant) for existing in unique):
                        unique.append(variant)
                if len(unique) > 1:
                    conflicts.append(
                        {
                            "model": binding_key[0],
                            "provider": name,
                            "reason": "Conflicting duplicate %s rows for %s on %s; left for a person"
                            % (field, binding_key[0], name),
                        }
                    )
                    continue
                if unique:
                    if not any(stable_json(existing) == stable_json(unique[0]) for existing in current[field]):
                        current[field].append(unique[0])
        buckets: Dict[str, List[Dict[str, Any]]] = {}
        for item in provider.get("unbound") or []:
            cleaned = copy.deepcopy(item)
            buckets.setdefault(str(cleaned.get("id", "")), []).append(cleaned)
        for identifier, variants in buckets.items():
            unique: List[Dict[str, Any]] = []
            for variant in variants:
                if not any(stable_json(existing) == stable_json(variant) for existing in unique):
                    unique.append(variant)
            if len(unique) > 1:
                conflicts.append(
                    {
                        "model": identifier,
                        "provider": name,
                        "reason": "Conflicting duplicate listing rows for %s on %s; left for a person" % (identifier, name),
                    }
                )
                continue
            if unique:
                if not any(stable_json(existing) == stable_json(unique[0]) for existing in current["unbound"]):
                    current["unbound"].append(unique[0])
    providers = []
    for name in sorted(merged, key=natural_key):
        provider = merged[name]
        conflicts.extend(cross_page_conflicts(provider))
        provider["known"] = sorted(
            provider["known"],
            key=lambda item: (
                natural_key(str(item.get("model_id", ""))),
                natural_key(str(item.get("upstream_id", ""))),
                stable_json(item),
            ),
        )
        provider["dropped"] = sorted(
            provider["dropped"],
            key=lambda item: (
                natural_key(str(item.get("model_id", ""))),
                natural_key(str(item.get("upstream_id", ""))),
                stable_json(item),
            ),
        )
        provider["unbound"] = sorted(
            provider["unbound"],
            key=lambda item: (natural_key(str(item.get("id", ""))), stable_json(item)),
        )
        providers.append(provider)
    normalized = {
        "schema_version": document.get("schema_version", FINDINGS_SCHEMA),
        "generated_at": document.get("generated_at", ""),
        "providers": providers,
    }
    return normalized, conflicts


def catalog_conflicts(catalog: Optional[Dict[str, Any]]) -> set:
    """Catalog ids whose repeated rows disagree; they are not identity evidence."""
    if not catalog:
        return set()
    variants: Dict[str, List[str]] = {}
    for model in catalog.get("models") or []:
        variants.setdefault(str(model.get("id", "")), []).append(stable_json(model))
    return {model_id for model_id, rows in variants.items() if len(set(rows)) > 1}


def target_constraints(knowledge: Dict[str, Any], model_id: str, provider: str) -> Dict[str, Any]:
    binding = knowledge.get(model_id, {}).get("providers", {}).get(provider)
    if binding and "constraints" in binding:
        return binding["constraints"]
    return knowledge.get(model_id, {}).get("constraints", {})


def identity_target(
    record: Dict[str, Any],
    provider: str,
    provider_known: Dict[str, Tuple[str, str]],
    knowledge: Dict[str, Any],
    index: Sequence[Tuple[str, str]],
    vendors: set,
    capabilities: set,
) -> Dict[str, Any]:
    """Collect proof for one advertised id. Conflicting proof is never guessed away."""
    entry = record["entry"]
    candidates: Dict[str, List[str]] = {}
    rejected: List[Dict[str, Any]] = []

    def add(target: str, source: str) -> None:
        if target:
            candidates.setdefault(target, [])
            if source not in candidates[target]:
                candidates[target].append(source)

    def evidence(model_id: str) -> List[str]:
        return publisher_evidence(
            model_publisher(model_id, capabilities), knowledge.get(model_id, {}).get("metadata", {})
        )

    def reject_publisher(model_id: str) -> None:
        rejection = {
            "model": record["raw"],
            "provider": provider,
            "reason": "publisher %s conflicts with catalog model %s; kept separate for review"
            % (record["publisher"] or "unknown", model_id),
            "constraints": record["constraints"],
        }
        if rejection not in rejected:
            rejected.append(rejection)

    endpoints = {endpoint_identity(record["raw"], capabilities)}
    bound_up = str(entry.get("bound_upstream_id") or "")
    if bound_up:
        endpoints.add(endpoint_identity(bound_up, capabilities))

    def endpoint_proven(model_id: str) -> bool:
        """Exact-endpoint proof: a catalog binding spells this offer's upstream."""
        return any(
            endpoint_identity(str(binding.get("upstream_id") or ""), capabilities) in endpoints
            for binding in knowledge.get(model_id, {}).get("providers", {}).values()
        )

    def publisher_ok(model_id: str, endpoint_proof: bool) -> bool:
        # The shared gate (#551/#557): a reviewed alias folds only with exact-endpoint
        # proof; the alias alone never binds, and unreviewed publishers still veto.
        return publisher_gate(record["publisher_evidence"], evidence(model_id), endpoint_proof)

    nearest = str(entry.get("nearest_model_id") or "")
    if nearest:
        # A findings hint carries no proof of its own: the publisher veto applies
        # to it like any catalog candidate, so a conflicting nearest never binds.
        # A reviewed alias counts only when an exact endpoint proves it too.
        if publisher_ok(nearest, endpoint_proven(nearest)):
            add(nearest, "findings-nearest-model:%s" % nearest)
        else:
            reject_publisher(nearest)
    known = provider_known.get(record["key"])
    if known:
        # The provider's own binding is the strongest evidence, but it is evidence
        # about the binding, not a licence to override the publisher veto: an offer
        # whose publisher evidence conflicts with the bound catalog model is kept
        # separate for review like any other candidate (#558).
        if publisher_ok(known[0], endpoint_proven(known[0])):
            add(known[0], "findings-known-binding:%s:%s" % (provider, known[1]))
        else:
            reject_publisher(known[0])

    base = sorted(record.get("base_evidence") or [])
    # The strongest evidence: this provider already binds this exact upstream.
    exact = [
        model_id
        for model_id in sorted(knowledge, key=natural_key)
        if endpoint_identity(
            str((knowledge[model_id]["providers"].get(provider) or {}).get("upstream_id") or ""),
            capabilities,
        )
        in endpoints
    ]
    if exact:
        if len(exact) > 1:
            return {
                "target": "",
                "evidence": base,
                "rejected": rejected,
                "review": True,
                "conflict": [
                    {
                        "model": record["raw"],
                        "provider": provider,
                        "reason": "conflicting identity evidence: %s binds %s"
                        % (provider, ", ".join(exact)),
                        "candidates": sorted(exact),
                    }
                ],
            }
        target = exact[0]
        elsewhere = sorted(
            {
                candidate
                for candidate in (nearest, (known or ("", ""))[0])
                if candidate and candidate != target
            }
        )
        if elsewhere:
            return {
                "target": "",
                "evidence": base,
                "rejected": rejected,
                "review": True,
                "conflict": [
                    {
                        "model": record["raw"],
                        "provider": provider,
                        "reason": "conflicting identity evidence: %s binds %s but findings point to %s"
                        % (provider, target, ", ".join(elsewhere)),
                        "candidates": sorted({target} | set(elsewhere)),
                    }
                ],
            }
        upstream = str(knowledge[target]["providers"][provider]["upstream_id"])
        source = (
            "findings-bound-upstream:%s" % bound_up
            if bound_up and endpoint_identity(bound_up, capabilities) == endpoint_identity(upstream, capabilities)
            else "catalog-binding-exact:%s:%s" % (provider, upstream)
        )
        declared = target_constraints(knowledge, target, provider)
        if constraints_compatible(record["constraints"], declared):
            return {"target": target, "evidence": sorted(set(base + [source])), "rejected": [], "conflict": []}
        if not declared:
            # The generated catalog carries no constraint metadata. Keep the
            # existing binding, report the unknown for review, never guess.
            return {
                "target": target,
                "evidence": sorted(set(base + [source])),
                "rejected": [],
                "conflict": [],
                "unknown_constraints": True,
            }
        rejected.append(
            {
                "model": record["raw"],
                "provider": provider,
                "reason": "declared constraints do not match target %s; kept separate for review" % target,
                "constraints": record["constraints"],
            }
        )
        return {"target": "", "evidence": base, "rejected": rejected, "conflict": []}
    for model_id in sorted(knowledge, key=natural_key):
        for provider_name in sorted(knowledge[model_id]["providers"]):
            binding = knowledge[model_id]["providers"][provider_name]
            upstream = str(binding.get("upstream_id") or "")
            if not upstream:
                continue
            if endpoint_identity(upstream, capabilities) in endpoints:
                # An exact upstream spelling is not identity across publishers. Apply
                # the same veto, and the same review reason, as the normalized-key path;
                # only a reviewed alias with this endpoint proof may fold (#557).
                if not publisher_ok(model_id, True):
                    reject_publisher(model_id)
                    continue
                source = "catalog-binding-exact:%s:%s" % (provider_name, upstream)
                if bound_up and endpoint_identity(bound_up, capabilities) == endpoint_identity(upstream, capabilities):
                    source = "findings-bound-upstream:%s" % bound_up
                add(model_id, source)

    target_constraints_cache: Dict[str, Dict[str, Any]] = {}
    for model_id, catalog_key in index:
        reasons = []
        if catalog_key == record["key"]:
            reasons.append("normalized-key")
        elif len(catalog_key) > len(record["key"]) and catalog_key.endswith(record["key"]) and catalog_key[: -len(record["key"])] in vendors:
            reasons.append("catalog-vendor-suffix")
        elif len(record["key"]) > len(catalog_key) and record["key"].endswith(catalog_key) and record["key"][: -len(catalog_key)] in vendors:
            reasons.append("normalized-key-suffix")
        if not reasons:
            continue
        if not publisher_ok(model_id, endpoint_proven(model_id)):
            reject_publisher(model_id)
            continue
        declared = target_constraints_cache.setdefault(
            model_id, target_constraints(knowledge, model_id, provider)
        )
        if not constraints_compatible(record["constraints"], declared):
            rejected.append(
                {
                    "model": record["raw"],
                    "provider": provider,
                    "reason": "declared constraints differ from catalog model %s; kept separate for review" % model_id,
                    "constraints": record["constraints"],
                }
            )
            continue
        add(model_id, "%s:%s" % (":".join(reasons), model_id))

    result = {"target": "", "evidence": base, "rejected": rejected, "conflict": []}
    if len(candidates) > 1:
        result["review"] = True
        result["conflict"].append(
            {
                "model": record["raw"],
                "provider": provider,
                "reason": "conflicting identity evidence: %s"
                % "; ".join(
                    "%s -> %s" % (target, ", ".join(sorted(sources)))
                    for target, sources in sorted(candidates.items())
                ),
                "candidates": sorted(candidates),
            }
        )
        return result
    if candidates:
        target, sources = next(iter(candidates.items()))
        declared = target_constraints(knowledge, target, provider)
        if not constraints_compatible(record["constraints"], declared):
            rejected.append(
                {
                    "model": record["raw"],
                    "provider": provider,
                    "reason": "declared constraints do not match target %s; kept separate for review" % target,
                    "constraints": record["constraints"],
                }
            )
        else:
            result["target"] = target
            result["evidence"] = sorted(set(base + sources))
    return result


def plan(
    findings: Dict[str, Any],
    confirmation: Optional[Dict[str, Any]],
    state: Dict[str, Any],
    pool: Pool,
    constants: Dict[str, str],
    providers: Sequence[str],
    catalog: Optional[Dict[str, Any]] = None,
    capabilities: Optional[set] = None,
) -> Dict[str, Any]:
    """Decide what to bind, offer and retire from one discovery run, deterministically."""
    caps = CAPABILITY_TOKENS if capabilities is None else capabilities
    result: Dict[str, Any] = {
        "bind": [],
        "retire": [],
        "offer": [],
        "remove_pool": [],
        "skipped": [],
        "folded": [],
        "evidence": [],
        "unresolved": [],
    }
    normalized, duplicate_conflicts = normalize_findings_document(findings)
    if confirmation is not None:
        confirmed_normalized, confirmation_conflicts = normalize_findings_document(confirmation)
    else:
        confirmed_normalized, confirmation_conflicts = {"providers": []}, []
    for conflict in duplicate_conflicts + confirmation_conflicts:
        if conflict not in result["unresolved"]:
            result["unresolved"].append(conflict)
            result["skipped"].append(conflict)
    listing_conflicts, blocked_drops = cross_document_conflicts(normalized, confirmed_normalized)
    blocked_drops |= cross_kind_drop_keys(normalized) | cross_kind_drop_keys(confirmed_normalized)
    for conflict in listing_conflicts:
        if conflict not in result["unresolved"]:
            result["unresolved"].append(conflict)
            result["skipped"].append(conflict)
    conflicting_catalog_ids = catalog_conflicts(catalog)
    for model_id in sorted(conflicting_catalog_ids, key=natural_key):
        conflict = {
            "model": model_id,
            "reason": "Conflicting duplicate catalog rows for %s; left for a person" % model_id,
        }
        result["unresolved"].append(conflict)
        result["skipped"].append(conflict)
    if conflicting_catalog_ids:
        catalog = {
            "schema_version": catalog.get("schema_version", CATALOG_SCHEMA),
            "models": [
                model for model in catalog.get("models") or [] if str(model.get("id", "")) not in conflicting_catalog_ids
            ],
        }

    deployed_before = set(state["models"]) | set(state["bindings"])
    wanted = list(providers) if providers else [entry["provider"] for entry in normalized["providers"]]
    for name in sorted(set(wanted), key=natural_key):
        if name in SKIP_PROVIDERS:
            result["skipped"].append(
                {
                    "provider": name,
                    "reason": "config/nuri-lifecycle.json lists it under skip_providers; its listings are never followed",
                }
            )
        elif name in CURATED_PROVIDERS:
            result["skipped"].append(
                {
                    "provider": name,
                    "reason": "config/nuri-lifecycle.json lists it under curated_providers; its catalog rows are hand-picked, so the actor only reports it",
                }
            )
        elif name not in constants:
            result["skipped"].append({"provider": name, "reason": "no Go provider constant"})
    wanted = [
        name
        for name in sorted(set(wanted), key=natural_key)
        if name not in SKIP_PROVIDERS and name not in CURATED_PROVIDERS and name in constants
    ]
    knowledge = catalog_knowledge(catalog, state, normalized, pool, constants)
    known_before = set(knowledge)
    advertised = [
        offered["id"] for provider in normalized["providers"] for offered in provider.get("unbound") or []
    ] + [
        binding["upstream_id"] for provider in normalized["providers"] for binding in provider.get("known") or []
    ]
    identities = Identities(advertised, sorted(knowledge, key=natural_key), caps)
    index = sorted(
        ((model_id, identities.key(model_id)) for model_id in knowledge),
        key=lambda item: (natural_key(item[1]), natural_key(item[0])),
    )
    vendors = {
        compact(model_id.split("/", 1)[0])
        for model_id in knowledge
        if "/" in model_id and model_id.split("/", 1)[0]
    }
    tiers = {
        entry["model_id"]: entry.get("tier") or "unknown"
        for provider in normalized["providers"]
        for entry in (provider.get("known") or []) + (provider.get("dropped") or [])
    }
    confirmed_drops = {
        (provider["provider"], dropped["model_id"], dropped["upstream_id"])
        for provider in confirmed_normalized.get("providers") or []
        if provider.get("status") == "listed"
        for dropped in provider.get("dropped") or []
    }

    provider_rows: Dict[str, Dict[str, Any]] = {}
    provider_known_by_key: Dict[str, Dict[str, Tuple[str, str]]] = {}
    for provider in normalized["providers"]:
        name = provider["provider"]
        if name not in wanted:
            continue
        if provider.get("status") != "listed":
            result["skipped"].append({"provider": name, "reason": "listing %s" % provider.get("status")})
            continue
        const = constants[name]
        known_by_key: Dict[str, Tuple[str, str]] = {}
        conflicted_known_keys: set = set()
        for entry in provider.get("known") or []:
            key = identities.key(entry["upstream_id"], name)
            existing = known_by_key.get(key)
            if existing and existing[0] != entry["model_id"]:
                conflicted_known_keys.add(key)
                conflict = {
                    "model": entry["upstream_id"],
                    "provider": name,
                    "reason": "known bindings %s and %s share one identity key; left for a person"
                    % (existing[0], entry["model_id"]),
                }
                if conflict not in result["unresolved"]:
                    result["unresolved"].append(conflict)
                    result["skipped"].append(conflict)
                continue
            if key not in conflicted_known_keys:
                known_by_key[key] = (entry["model_id"], entry["upstream_id"])
        provider_known_by_key[name] = known_by_key
        records = []
        for offered in provider.get("unbound") or []:
            raw = offered["id"]
            if identities.key(raw, name) in conflicted_known_keys:
                conflict = {
                    "model": raw,
                    "provider": name,
                    "reason": "advertised id matches conflicting known bindings; left for a person",
                }
                if conflict not in result["unresolved"]:
                    result["unresolved"].append(conflict)
                    result["skipped"].append(conflict)
                continue
            norm = normalized_identity(raw, name, caps)
            resolved = identities.resolve(norm)
            base_evidence = []
            if resolved != norm:
                base_evidence.append("version-fold:%s" % resolved)
            publisher = grounded_parts(raw, caps)[1]
            record = {
                "provider": name,
                "const": const,
                "entry": offered,
                "raw": raw,
                "key": identities.key(raw, name),
                "publisher": publisher,
                "constraints": entry_constraints(offered),
                "metadata": item_metadata(offered),
                "base_evidence": [item for item in base_evidence if item],
            }
            record["publisher_evidence"] = publisher_evidence(publisher, record["metadata"])
            decision = identity_target(
                record, name, known_by_key, knowledge, index, vendors, caps
            )
            record["target"] = decision["target"]
            record["evidence"] = sorted(set(decision["evidence"]))
            record["rejected"] = decision["rejected"]
            record["conflict"] = decision["conflict"]
            # Competing plausible existing targets: the identity is a person's
            # decision, so this record binds nothing and creates no new id.
            record["review"] = bool(decision.get("review"))
            if decision.get("unknown_constraints"):
                note = {
                    "model": raw,
                    "provider": name,
                    "reason": "binding kept; constraint metadata is unknown in the generated catalog, left for review",
                }
                if note not in result["unresolved"]:
                    result["unresolved"].append(note)
            for item in decision["rejected"] + decision["conflict"]:
                if item not in result["unresolved"]:
                    result["unresolved"].append(item)
                    result["skipped"].append(item)
            records.append(record)
        provider_rows[name] = {
            "provider": provider,
            "const": const,
            "known_by_key": known_by_key,
            "records": records,
        }

    all_records = [
        record
        for name in sorted(provider_rows, key=natural_key)
        for record in provider_rows[name]["records"]
        if not record.get("review")
    ]

    # Split same normalized key into separate clusters when publisher or constraints conflict.
    key_groups: Dict[str, List[Dict[str, Any]]] = {}
    for record in all_records:
        key_groups.setdefault(record["key"], []).append(record)
    raw_clusters: List[Dict[str, Any]] = []
    for key in sorted(key_groups, key=natural_key):
        records = sorted(
            key_groups[key],
            key=lambda item: (
                item["publisher"],
                stable_json(item["constraints"]),
                natural_key(item["provider"]),
                natural_key(item["raw"]),
            ),
        )
        subgroups: List[Dict[str, Any]] = []
        for record in records:
            placed = False
            for subgroup in subgroups:
                if not publisher_evidence_compatible(record["publisher_evidence"], subgroup["publishers"]):
                    continue
                if not constraints_compatible(record["constraints"], subgroup["constraints"]):
                    continue
                subgroup["records"].append(record)
                subgroup["publishers"].extend(record["publisher_evidence"])
                placed = True
                break
            if not placed:
                subgroups.append(
                    {
                        "key": key,
                        "records": [record],
                        "publishers": list(record["publisher_evidence"]),
                        "constraints": record["constraints"],
                        "target": "",
                    }
                )
        if len(subgroups) > 1:
            conflict = {
                "model": key,
                "reason": "conflicting identity candidates for %s (%s); kept separate for review"
                % (
                    key,
                    "; ".join(
                        "%s on %s" % (record["raw"], record["provider"])
                        for subgroup in subgroups
                        for record in sorted(subgroup["records"], key=lambda item: (natural_key(item["provider"]), natural_key(item["raw"])))
                    ),
                ),
                "candidates": [
                    {
                        "providers": sorted({record["provider"] for record in subgroup["records"]}),
                        "upstream_ids": sorted({record["raw"] for record in subgroup["records"]}),
                        "publishers": sorted(set(subgroup["publishers"])),
                        "constraints": subgroup["constraints"],
                    }
                    for subgroup in subgroups
                ],
            }
            result["unresolved"].append(conflict)
            result["skipped"].append(conflict)
        raw_clusters.extend(subgroups)

    # Resolve a target per cluster; conflicting target evidence stays unresolved.
    resolved_clusters: List[Dict[str, Any]] = []
    separated_clusters: List[Dict[str, Any]] = []
    for cluster in raw_clusters:
        targets: Dict[str, List[str]] = {}
        for record in cluster["records"]:
            if record["target"]:
                targets.setdefault(record["target"], [])
                for source in record["evidence"]:
                    if source not in targets[record["target"]]:
                        targets[record["target"]].append(source)
        if len(targets) > 1:
            conflict = {
                "model": cluster["key"],
                "reason": "conflicting target models for %s: %s; left for a person"
                % (
                    cluster["key"],
                    "; ".join(
                        "%s <- %s" % (target, ", ".join(sorted(sources)))
                        for target, sources in sorted(targets.items())
                    ),
                ),
            }
            result["unresolved"].append(conflict)
            result["skipped"].append(conflict)
            continue
        target = next(iter(targets), "")
        evidence = sorted(set(source for sources in targets.values() for source in sources))
        if target:
            deadlocked = []
            for record in cluster["records"]:
                declared = target_constraints(knowledge, target, record["provider"])
                # Unknown (empty) metadata cannot prove a conflict; the exact-binding
                # path reports it for review and keeps the existing binding.
                if declared and not constraints_compatible(record["constraints"], declared):
                    deadlocked.append(record)
            if deadlocked:
                conflict = {
                    "model": cluster["key"],
                    "reason": "declared constraints differ from target %s; left separate for review" % target,
                    "constraints": cluster["constraints"],
                }
                result["unresolved"].append(conflict)
                result["skipped"].append(conflict)
                target = ""
                evidence = []
            else:
                # A record whose publisher evidence the target refuses may not ride
                # along with the target's fold (#558): identity_target recorded it
                # "kept separate for review", and folding it, or binding it, onto the
                # target would contradict that note exactly as the single-offer fold did.
                # The subgroup split let it in because a bare sibling declares no
                # publisher to conflict with. Such a record leaves as its own unresolved
                # cluster and keeps its own identity, before the target's evidence is
                # copied onto passengers.
                kept, refused = [], []
                for record in cluster["records"]:
                    (kept if offer_accepts_model(record, target, knowledge, caps) else refused).append(record)
                if refused:
                    cluster["records"] = kept
                    cluster["publishers"] = [item for record in kept for item in record["publisher_evidence"]]
                    separated_clusters.append(
                        {
                            "key": cluster["key"],
                            "records": refused,
                            "publishers": [item for record in refused for item in record["publisher_evidence"]],
                            "constraints": refused[0]["constraints"],
                            "target": "",
                            "evidence": [],
                        }
                    )
                for record in cluster["records"]:
                    if not record["evidence"]:
                        record["evidence"] = list(evidence)
        cluster["target"] = target
        cluster["evidence"] = evidence
        resolved_clusters.append(cluster)
    resolved_clusters.extend(separated_clusters)

    # Same explicit target from different spellings is one model cluster.
    merged_by_target: Dict[str, Dict[str, Any]] = {}
    new_clusters: List[Dict[str, Any]] = []
    for cluster in resolved_clusters:
        target = cluster["target"]
        if not target:
            new_clusters.append(cluster)
            continue
        existing = merged_by_target.get(target)
        if existing is None:
            merged_by_target[target] = cluster
            continue
        if not constraints_compatible(existing["constraints"], cluster["constraints"]) or not publisher_evidence_compatible(
            existing["publishers"], cluster["publishers"]
        ):
            conflict = {
                "model": target,
                "reason": "target %s reached by clusters with different constraints or publishers; left for a person" % target,
            }
            result["unresolved"].append(conflict)
            result["skipped"].append(conflict)
            new_clusters.append(cluster)
            continue
        existing["records"].extend(cluster["records"])
        existing["evidence"] = sorted(set(existing["evidence"]) | set(cluster["evidence"]))
        existing["publishers"].extend(cluster["publishers"])
    clusters = list(merged_by_target.values()) + new_clusters

    def cluster_signature(cluster: Dict[str, Any]) -> str:
        return stable_json(
            sorted(
                [record["provider"], record["raw"], stable_json(record["constraints"]), stable_json(record["metadata"])]
                for record in cluster["records"]
            )
        )

    for cluster in clusters:
        if cluster["target"]:
            cluster["model_id"] = cluster["target"]
            continue
        candidates = []
        for record in cluster["records"]:
            candidate = new_model_id(record["raw"], record["provider"], caps)
            explicit_path = bool(record["publisher"])
            candidates.append(
                (0 if explicit_path else 1, natural_key(candidate), candidate, natural_key(record["provider"]))
            )
        base_id = min(candidates)[2]
        cluster["base_id"] = base_id
        cluster["model_id"] = base_id

    # Same new canonical id from conflicting clusters must still be distinct and reviewable.
    by_base: Dict[str, List[Dict[str, Any]]] = {}
    for cluster in clusters:
        if cluster["target"]:
            continue
        by_base.setdefault(cluster["base_id"], []).append(cluster)
    used_ids = set(knowledge) | set(cluster["model_id"] for cluster in clusters if cluster["target"])
    for base_id, group in sorted(by_base.items(), key=lambda item: natural_key(item[0])):
        if len(group) == 1 and base_id not in used_ids:
            used_ids.add(base_id)
            continue
        assigned: set = set()
        head, _, tail = base_id.partition("/")
        suffix = tail if tail and head in wanted else base_id
        for cluster in sorted(group, key=cluster_signature):
            provider = min(
                (record["provider"] for record in cluster["records"]), key=natural_key
            )
            alternative = "%s/%s" % (provider, suffix)
            if alternative in used_ids or alternative in assigned:
                alternative = "%s/%s-%s" % (
                    provider,
                    suffix,
                    hashlib.sha256(cluster_signature(cluster).encode("utf-8")).hexdigest()[:8],
                )
            cluster["model_id"] = alternative
            used_ids.add(alternative)
            assigned.add(alternative)

    def record_evidence(record: Dict[str, Any], fallback: str) -> List[str]:
        evidence = list(record.get("evidence") or [])
        if not evidence:
            evidence = [fallback]
        if record.get("base_evidence"):
            evidence = sorted(set(evidence) | set(record["base_evidence"]))
        return evidence

    retargeted: Dict[str, str] = {}
    for cluster in sorted(clusters, key=lambda item: (natural_key(item["model_id"]), cluster_signature(item))):
        model_id = cluster["model_id"]
        target = cluster["target"]
        by_provider: Dict[str, List[Dict[str, Any]]] = {}
        for record in cluster["records"]:
            by_provider.setdefault(record["provider"], []).append(record)
        for name in sorted(by_provider, key=natural_key):
            rows = sorted(
                by_provider[name],
                key=lambda item: (natural_key(item["raw"]), stable_json(item["entry"])),
            )
            provider = provider_rows[name]["provider"]
            const = constants[name]
            known_by_key = provider_known_by_key.get(name, {})
            known_upstreams = {entry["upstream_id"] for entry in provider.get("known") or []}
            entries = [row["entry"] for row in rows]
            canonical = canonical_entry(entries)
            upstream = canonical["id"]
            folded_ids = sorted({row["raw"] for row in rows})
            sources = sorted({source for row in rows for source in record_evidence(row, "new-model:" + model_id)})
            constraints = rows[0]["constraints"]
            metadata = rows[0]["metadata"]
            key = min((row["key"] for row in rows), key=natural_key)
            bound = next((row["entry"].get("bound_upstream_id") for row in rows if row["entry"].get("bound_upstream_id")), "")
            if not bound and target:
                bound = (knowledge.get(target, {}).get("providers", {}).get(name) or {}).get("upstream_id", "")
            # A known-key binding belongs to the model that owns it. A cluster that
            # resolved to a different target must create that target's own binding
            # (#558): reusing the binding folded the offer onto the target while
            # naming another model's upstream, and created nothing. An unresolved
            # cluster keeps the known owner as its fold anchor below.
            if not bound and key in known_by_key and (not target or known_by_key[key][0] == target):
                bound = known_by_key[key][1]
            # A fold through a known binding must clear the same publisher veto the
            # candidate paths apply: when the offer's publisher evidence conflicts
            # with the catalog model that owns the binding, the candidate path
            # recorded "kept separate for review" and the fold may not contradict it
            # by mapping the offer onto that mismatched model (#558). The anchor is
            # the model the fold maps onto: the resolved target, or the model whose
            # known binding spells this upstream. A bare advertised id declares no
            # publisher, and an offer whose endpoint is exactly the one the binding
            # already spells makes no cross-publisher claim, so neither is vetoed.
            # A reviewed alias counts only with exact-endpoint proof, exactly as in
            # identity_target: without a binding that spells the offered endpoint, the
            # candidate path refused the alias and the fold may not accept it (#558).
            fold_anchor = target or next(
                (entry["model_id"] for entry in provider.get("known") or [] if entry["upstream_id"] == bound),
                "",
            )
            offered = set()
            for row in rows:
                offered |= offer_endpoints(row, caps)
            anchor_proven = endpoint_proven(fold_anchor, offered, knowledge, caps)
            fold_conflict = (
                bool(fold_anchor)
                and bool(rows[0]["publisher_evidence"])
                and endpoint_identity(upstream, caps) != endpoint_identity(bound, caps)
                and not publisher_gate(
                    rows[0]["publisher_evidence"],
                    model_publisher_evidence(fold_anchor, knowledge, caps),
                    anchor_proven,
                )
            )
            if fold_conflict:
                # Keep the offer on its own identity: never retarget a binding onto
                # the catalog model the conflict note just refused.
                bound = ""
            if bound and bound in known_upstreams:
                result["folded"].append(
                    {
                        "model_id": target or model_id,
                        "provider": name,
                        "upstream_ids": folded_ids,
                        "bound_upstream_id": bound,
                        "constraints": constraints,
                        "metadata": metadata,
                    }
                )
                result["evidence"].append(
                    {
                        "model_id": target or model_id,
                        "provider": name,
                        "upstream_id": upstream,
                        "decision": "folded",
                        "source": sorted(set(sources + ["findings-known-binding:" + bound])),
                        "constraints": constraints,
                        "binding_metadata": metadata,
                        "folded_ids": folded_ids,
                    }
                )
                continue
            existing_binding = knowledge.get(target or "", {}).get("providers", {}).get(name)
            if target and existing_binding and existing_binding.get("upstream_id") == upstream:
                result["folded"].append(
                    {
                        "model_id": target,
                        "provider": name,
                        "upstream_ids": folded_ids,
                        "bound_upstream_id": upstream,
                        "constraints": constraints,
                        "metadata": metadata,
                    }
                )
                result["evidence"].append(
                    {
                        "model_id": target,
                        "provider": name,
                        "upstream_id": upstream,
                        "decision": "already-bound",
                        "source": sorted(set(sources + ["catalog-binding-exact:" + upstream])),
                        "constraints": constraints,
                        "binding_metadata": metadata,
                        "folded_ids": folded_ids,
                    }
                )
                continue
            priced = sorted(
                (row for row in rows if usable_price(row["entry"])),
                key=lambda item: (natural_key(item["raw"]), stable_json(item["entry"])),
            )
            canonical_row = next((row for row in rows if row["raw"] == canonical["id"]), rows[0])
            source_row = canonical_row if usable_price(canonical_row["entry"]) else (priced[0] if priced else None)
            estimated_from = ""
            if source_row is not None:
                price = (
                    float(source_row["entry"].get("input_usd_per_1m") or 0.0),
                    float(source_row["entry"].get("output_usd_per_1m") or 0.0),
                )
                price_source = "published"
            else:
                # A price may only come from a model the offer's own publisher evidence
                # accepts (#558): the model a conflict note just refused is not a donor,
                # even in the same identity family, so an unpriced conflicting offer is
                # left for a person instead of persisting the refused model's price.
                donors = {
                    model
                    for model in known_before
                    if all(offer_accepts_model(row, model, knowledge, caps) for row in rows)
                }
                inherited = inherited_price(knowledge, name, key, identities, donors, vendors)
                if inherited is None:
                    item = {
                        "model": target or model_id,
                        "provider": name,
                        "reason": "no published price and no same-provider bound model to inherit one from",
                    }
                    result["skipped"].append(item)
                    continue
                estimated_from, price = inherited
                price_source = "estimated"
            binding = {"const": const, "upstream_id": upstream, "input": price[0], "output": price[1]}
            if bound:
                resolved_model = target or model_id
                retire_binding(state, resolved_model, const, bound)
                retargeted[resolved_model] = upstream
                kind = "retarget"
            elif target:
                resolved_model = target
                kind = "binding"
            else:
                resolved_model = model_id
                kind = "new_model"
            if kind == "new_model" and resolved_model not in state["models"]:
                state["models"][resolved_model] = {
                    "source": "SourceOpenSource",
                    "hmm_target": False,
                    "bindings": [binding],
                }
            else:
                add_discovered_binding(state, resolved_model, binding)
            knowledge.setdefault(resolved_model, {"tier": "unknown", "providers": {}})["providers"][name] = {
                "upstream_id": upstream,
                "input": price[0],
                "output": price[1],
            }
            if constraints:
                knowledge[resolved_model]["providers"][name]["constraints"] = constraints
            index.append((resolved_model, identities.key(resolved_model)))
            result["bind"].append(
                {
                    "kind": kind,
                    "model_id": resolved_model,
                    "provider": name,
                    "upstream_id": upstream,
                    "input": binding["input"],
                    "output": binding["output"],
                    "price_source": price_source,
                    "estimated_from": estimated_from,
                    "folded_ids": folded_ids,
                    "constraints": constraints,
                    "metadata": metadata,
                }
            )
            result["evidence"].append(
                {
                    "model_id": resolved_model,
                    "provider": name,
                    "upstream_id": upstream,
                    "decision": kind,
                    "source": sources,
                    "constraints": constraints,
                    "binding_metadata": metadata,
                    "folded_ids": folded_ids,
                    "price_source": price_source,
                    "estimated_from": estimated_from,
                }
            )

    for provider in normalized["providers"]:
        name = provider["provider"]
        if name not in wanted or name not in provider_rows:
            continue
        const = constants[name]
        dropped = {(entry["model_id"], entry["upstream_id"]): entry for entry in provider.get("dropped") or []}
        for (model_id, upstream), entry in sorted(dropped.items(), key=lambda item: (natural_key(item[0][0]), natural_key(item[0][1]))):
            if (name, model_id, upstream) in blocked_drops:
                continue
            if (name, model_id, upstream) not in confirmed_drops:
                result["skipped"].append(
                    {"model": model_id, "provider": name, "reason": "drop seen once; a second listing must confirm it"}
                )
                continue
            if model_id in retargeted:
                result["retire"].append(
                    {"model_id": model_id, "provider": name, "upstream_id": upstream, "catalog": "retargeted", "pool": "none"}
                )
                continue
            pool_state = "none"
            if pool.block(model_id) is not None:
                pool_state = "kept"
                if pool.field(model_id, "provider") == name:
                    pool_state = "removed"
                    result["remove_pool"].append({"model_id": model_id, "provider": name})
            if not entry.get("other_providers"):
                result["retire"].append(
                    {"model_id": model_id, "provider": name, "upstream_id": upstream, "catalog": "kept", "pool": pool_state}
                )
                result["skipped"].append(
                    {
                        "model": model_id,
                        "provider": name,
                        "reason": "last binding: the catalog row needs a person's decision, the pool row goes",
                    }
                )
                continue
            lived = retire_binding(state, model_id, const, upstream)
            result["retire"].append(
                {
                    "model_id": model_id,
                    "provider": name,
                    "upstream_id": upstream,
                    "catalog": "removed from %s" % lived,
                    "pool": pool_state,
                }
            )
    for model_id in sorted({entry["model_id"] for entry in result["remove_pool"]}, key=natural_key):
        pool.remove(model_id)

    measured = {model_id for model_id in pool.model_ids() if pool.field(model_id, "skills")}
    for entry in result["bind"]:
        if entry["kind"] != "new_model" and entry["model_id"] not in measured:
            entry["tier"] = tiers.get(entry["model_id"], "unknown")
            result["offer"].append(entry)
    for model_id in sorted(deployed_before, key=natural_key):
        if model_id in measured:
            continue
        if any(entry["model_id"] == model_id for entry in result["offer"]):
            continue
        bindings = discovered_bindings(state, model_id)
        if not bindings:
            continue
        result["offer"].append(
            {
                "kind": "deployed",
                "model_id": model_id,
                "provider": next(
                    (name for name in sorted(constants, key=natural_key) if constants[name] == bindings[0]["const"]), ""
                ),
                "upstream_id": bindings[0]["upstream_id"],
                "input": bindings[0]["input"],
                "output": bindings[0]["output"],
                "tier": tiers.get(model_id, "unknown"),
            }
        )

    def sorted_entries(items: Sequence[Dict[str, Any]], key_fields: Sequence[str]) -> List[Dict[str, Any]]:
        return sorted(items, key=lambda item: tuple(natural_key(str(item.get(field, ""))) for field in key_fields) + (stable_json(item),))

    result["bind"] = sorted_entries(result["bind"], ("provider", "upstream_id", "model_id"))
    result["folded"] = sorted_entries(result["folded"], ("provider", "model_id", "bound_upstream_id"))
    result["retire"] = sorted_entries(result["retire"], ("provider", "model_id", "upstream_id"))
    result["remove_pool"] = sorted_entries(result["remove_pool"], ("provider", "model_id"))
    # Deployed offers keep their natural model order; newly bound offers follow binds.
    deployed = [entry for entry in result["offer"] if entry.get("kind") == "deployed"]
    bound_offers = [entry for entry in result["offer"] if entry.get("kind") != "deployed"]
    result["offer"] = sorted_entries(deployed, ("model_id",)) + sorted_entries(bound_offers, ("provider", "upstream_id", "model_id"))
    result["skipped"] = sorted_entries(result["skipped"], ("provider", "model", "reason"))
    result["unresolved"] = sorted_entries(result["unresolved"], ("provider", "model", "reason"))
    result["evidence"] = sorted(
        result["evidence"],
        key=lambda item: (
            natural_key(str(item.get("provider", ""))),
            natural_key(str(item.get("upstream_id", ""))),
            natural_key(str(item.get("model_id", ""))),
            stable_json(item),
        ),
    )
    return result

def pool_fields(entry: Dict[str, Any], tier: str) -> List[str]:
    return [
        "enabled: true",
        "provider: %s" % entry["provider"],
        "tier: %s" % tier,
        "capability: %s" % number(0.5),
        "difficulty_center: %s" % number(PROVISIONAL_CENTER),
        "speed_score: %s" % number(DEFAULT_SPEED_SCORE),
        "input_usd: %s" % number(entry["input"]),
        "output_usd: %s" % number(entry["output"]),
    ]


def measured_fields(
    entry: Dict[str, Any],
    tier: str,
    summary: Dict[str, Any],
    center: Dict[str, Any],
    speed: float,
    measured_on: str,
) -> List[str]:
    skills = summary.get("skill_win_rates") or {}
    fields = [
        "enabled: true",
        "provider: %s" % entry["provider"],
        "tier: %s" % tier,
        "capability: %s" % number(summary["overall_win_rate"]),
        "difficulty_center: %s" % number(center["center"]),
        "speed_score: %s" % number(speed),
        "skills:",
    ]
    for domain in SKILL_ORDER:
        if domain in skills:
            fields.append("  %s: %s" % (domain, number(skills[domain])))
    fields.append("  overall_win_rate: %s" % number(summary["overall_win_rate"]))
    # #534: state how many graded answers back these skills, the same count
    # eval_model.py --update-config writes. The actor measures without
    # --update-config, so it reads the report summary's teaching-row count.
    # An absent, malformed or zero count stays unwritten: the pool loader
    # rejects anything but a plain integer >= 1, and no count means unknown.
    samples = _nonnegative_int(summary.get("measured_samples"))
    if samples is not None and samples > 0:
        fields.append("measured_samples: %d" % samples)
    fields.append(
        "# Center %s: %s. Support easy=%d mid=%d hard=%d graded rows (%s). %s"
        % (
            center["provenance"],
            number(center["center"]),
            center["support"]["easy"],
            center["support"]["mid"],
            center["support"]["hard"],
            "complete" if center["complete"] else "incomplete",
            "Measured %s by scripts/nuri_model_lifecycle.py." % measured_on,
        )
    )
    fields.append("input_usd: %s" % number(entry["input"]))
    fields.append("output_usd: %s" % number(entry["output"]))
    return fields


def pool_center(block: Optional[List[str]]) -> Optional[float]:
    """The centre already in the pool, which may be a verified or a provisional value."""
    for line in block or []:
        match = re.match(r"\s*difficulty_center:\s*([0-9.]+)\s*$", line)
        if match:
            return float(match.group(1))
    return None


def difficulty_band(difficulty: float) -> str:
    if difficulty < EASY_BAND[1]:
        return "easy"
    if difficulty < HARD_BAND[0]:
        return "mid"
    return "hard"


def difficulty_center(
    report: Dict[str, Any], model_id: str, difficulties: Dict[str, float], previous_center: Optional[float] = None
) -> Optional[Dict[str, Any]]:
    """Quality-weighted centre over a fixed balanced reference mix (#437, #455).

    Formula, with b over the easy/mid/hard bands, w_b the reference weight and
    the means taken over a band's distinct graded prompts::

        centre = sum_b w_b * mean(q_i * d_i)_b / sum_b w_b * mean(q_i)_b

    Band means divide by the graded-row count, so a band's weight in the
    result scales with its quality: a model graded 0.01 on hard prompts pulls
    the centre toward easy, which the earlier per-band normalisation cancelled.
    A valid graded zero is data (it counts as support and weighs nothing); a
    refused (explicit non-2xx, malformed or ``null`` ``status``), rerouted
    (a present ``selected_model`` that is not a nonempty string equal to
    ``model``; ``null`` is missing), throttled, errored, incompletely
    terminated (``finish_reason`` other than ``stop``/``end_turn``, or an
    omitted ``answer_complete``/``finish_reason`` that claims nothing, #421),
    judge-failed (any recorded verdict with a failure, or a present non-list
    verdict record, #421 re-review) or
    ungraded row is missing and never proves a band complete. Only an
    absent ``status`` or ``selected_model`` is read as
    making no claim, for older hand-written replays; an omission cannot prove
    identity. Duplicate prompt ids count once. A band needs MIN_BAND_SAMPLES
    graded prompts, else the observed centre is withheld
    (``incomplete-bands``); so is an all-zero denominator (``zero-quality``).
    The previous centre is then kept as a provisional value.
    A mock (``dry_run``) report or one that is not an object with a list of row
    objects is a ValueError.
    """
    bands: Dict[str, Dict[str, float]] = {band: {"q_d": 0.0, "q": 0.0, "n": 0.0} for band in BAND_ORDER}
    support = {band: 0 for band in BAND_ORDER}
    missing = {band: 0 for band in BAND_ORDER}
    domains: Dict[str, Dict[str, float]] = {}
    # The last row for a prompt wins; a re-graded duplicate is the same prompt.
    rows = {str(row.get("id")): row for row in result_rows(report) if row.get("model") == model_id}
    for prompt_id, row in rows.items():
        if prompt_id not in difficulties:
            continue
        difficulty = unit_interval(difficulties[prompt_id], "target_difficulty of %s" % prompt_id)
        band = difficulty_band(difficulty)
        domain = str(row.get("domain") or "unlabelled")
        domain_row = domains.setdefault(domain, {"graded": 0.0, "missing": 0.0})
        quality = row.get("quality")
        ungraded = (
            not row_served(row)
            or not row_attributable(row)
            or bool(row.get("error"))
            or not row_claims_complete_answer(row)
            or row_judge_failed(row)
            or quality is None
        )
        quality = 0.0 if ungraded else unit_interval(quality, "quality of %s" % prompt_id)
        if ungraded:
            missing[band] += 1
            domain_row["missing"] += 1
            continue
        bands[band]["q_d"] += quality * difficulty
        bands[band]["q"] += quality
        bands[band]["n"] += 1.0
        support[band] += 1
        domain_row["graded"] += 1
    observed = None
    withheld: Optional[str] = None
    if any(support[band] < MIN_BAND_SAMPLES for band in BAND_ORDER):
        withheld = "incomplete-bands"
    else:
        numerator = sum(REFERENCE_MIX[b] * bands[b]["q_d"] / bands[b]["n"] for b in BAND_ORDER)
        denominator = sum(REFERENCE_MIX[b] * bands[b]["q"] / bands[b]["n"] for b in BAND_ORDER)
        if denominator <= 0.0:
            withheld = "zero-quality"
        else:
            observed = round(numerator / denominator, 4)
    complete = observed is not None
    if complete:
        center, provenance = observed, "verified"
    elif previous_center is not None:
        center, provenance = float(previous_center), "provisional-previous"
    else:
        center, provenance = PROVISIONAL_CENTER, "provisional-fallback"
    return {
        "center": center,
        "observed": observed,
        "provenance": provenance,
        "complete": complete,
        "withheld": withheld,
        "support": support,
        "missing": missing,
        "domains": {name: {"graded": int(v["graded"]), "missing": int(v["missing"])} for name, v in domains.items()},
    }


def calibrate(root: Path, report_path: Path, out_path: Optional[Path]) -> int:
    """Offline, advisory comparison of pool centres against an eval report (#455).

    Reads the active pool and the holdout labels, scores every model in the
    report with ``difficulty_center`` and reports the pool centre next to the
    observed one. It writes nothing to the pool or the generated catalog: a
    candidate centre is never marked adopted, and ``out_path`` is created
    exclusively so it can never be the pool, the input report or a link to
    either. Adoption stays a reviewed edit of ``config/nuri-models.yaml``.
    """
    report = json.loads(report_path.read_text(encoding="utf-8"))
    results = result_rows(report)
    pool = Pool((root / POOL_PATH).read_text(encoding="utf-8"))
    difficulties = holdout_difficulties(root)
    models = sorted({str(row.get("model")) for row in results if row.get("model")})
    rows: List[Dict[str, Any]] = []
    for model_id in models:
        previous = pool.block(model_id)
        if previous is None:
            continue
        center = difficulty_center(report, model_id, difficulties, previous_center=pool_center(previous))
        if center is None:
            continue
        rows.append(
            {
                "model_id": model_id,
                "status": "candidate",
                "adopted": False,
                "pool_center": pool_center(previous),
                "observed": center["observed"],
                "withheld": center["withheld"],
                "support": center["support"],
                "missing": center["missing"],
                "domains": center["domains"],
            }
        )
    text = json.dumps(rows, indent=2) + "\n"
    if out_path is None:
        sys.stdout.write(text)
        return 0
    # Exclusive creation: O_CREAT | O_EXCL fails for an existing file, a symlink
    # (even a dangling one) and a hard link alike, so the advisory output can
    # never replace the pool, the input report or anything linked to them.
    try:
        with open(out_path, "x", encoding="utf-8") as handle:
            handle.write(text)
    except FileExistsError:
        raise ActorError(
            "--calibrate-out refuses to overwrite %s; the advisory calibration only creates a new file" % out_path
        ) from None
    return 0


def measure(root: Path, entry: Dict[str, Any], url: str, limit: int, concurrency: int, timeout: float) -> Dict[str, Any]:
    """Run the existing calibration for one model and return its report."""
    with tempfile.TemporaryDirectory() as work:
        report_path = Path(work) / "measure.json"
        command = [
            sys.executable,
            str(root / EVAL_PATH),
            "--model",
            entry["model_id"],
            "--url",
            url,
            "--config",
            str(root / POOL_PATH),
            "--output",
            str(report_path),
            "--limit",
            str(limit),
            # #384: every domain and every #437 difficulty band in the sample,
            # so a first measurement can support all three bands (#455).
            "--sample",
            "coverage",
            "--concurrency",
            str(concurrency),
            "--timeout",
            str(timeout),
        ]
        completed = subprocess.run(
            command,
            cwd=root,
            env={**os.environ, "WEAVE_ROUTER_KEY": os.environ.get("WEAVE_ROUTER_KEY", "")},
            capture_output=True,
            text=True,
            timeout=limit * 4 * timeout / concurrency + 300,
        )
        if not report_path.is_file():
            raise ActorError(
                "measurement of %s wrote no report (exit %d)" % (entry["model_id"], completed.returncode)
            )
        return json.loads(report_path.read_text(encoding="utf-8"))


def _nonnegative_int(value: Any) -> Optional[int]:
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        return None
    return value


def graded_answers(summary: Any) -> int:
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


def summarize(report: Dict[str, Any], model_id: str) -> Optional[Dict[str, Any]]:
    summary = (report.get("models") or {}).get(model_id)
    if not isinstance(summary, dict):
        return None
    if graded_answers(summary) < MIN_SAMPLES:
        return None
    if float(summary.get("mean_quality") or 0.0) <= 0.0:
        return None
    if summary.get("overall_win_rate") is None:
        return None
    return summary


def skill_cell(skills: Dict[str, Any], domain: str) -> str:
    if domain not in skills:
        return "—"
    return number(round(float(skills[domain]), 4))


def render_report(result: Dict[str, Any], measurements: Sequence[Dict[str, Any]], notes: Sequence[str]) -> str:
    lines = [
        "## Unattended model lifecycle",
        "",
        "This pull request was opened by `.github/workflows/nuri-model-lifecycle.yml` from a scheduled run of",
        "`scripts/nuri_model_lifecycle.py`. It binds what every connected provider except OpenRouter advertises,",
        "measures what the running router already serves, and retires what a provider dropped. Nobody merged,",
        "tagged or released anything.",
        "",
    ]
    if result["bind"]:
        lines += [
            "### Bound",
            "",
            "| Kind | Catalog model | Provider | Upstream id | Input USD/1M | Output USD/1M | Price |",
            "| --- | --- | --- | --- | ---: | ---: | --- |",
        ]
        for entry in result["bind"]:
            lines.append(
                "| %s | `%s` | `%s` | `%s` | %s | %s | %s |"
                % (
                    entry["kind"],
                    entry["model_id"],
                    entry["provider"],
                    entry["upstream_id"],
                    number(entry["input"]),
                    number(entry["output"]),
                    entry.get("price_source", "published"),
                )
            )
        lines.append("")
        estimated = [entry for entry in result["bind"] if entry.get("price_source") == "estimated"]
        if estimated:
            lines.append(
                "An `estimated` price is inherited from the same provider's nearest bound model for that identity,"
                " because the provider publishes no price for the advertised id; it is never taken from another"
                " provider. Re-check it when the provider publishes a price:"
            )
            for entry in estimated:
                lines.append(
                    "- `%s` on `%s`: inherited from `%s`."
                    % (entry["upstream_id"], entry["provider"], entry["estimated_from"])
                )
            lines.append("")
        folded_binds = [entry for entry in result["bind"] if len(entry.get("folded_ids") or []) > 1]
        if folded_binds:
            lines.append("Same-model advertised ids folded into one binding:")
            for entry in folded_binds:
                lines.append(
                    "- `%s` on `%s`: %s."
                    % (
                        entry["model_id"],
                        entry["provider"],
                        ", ".join("`%s`" % upstream for upstream in entry["folded_ids"]),
                    )
                )
            lines.append("")
        lines.append(
            "A `new_model` row is untiered and not an auto-router target, so nothing routes to it before a"
            " measurement; `/force-model` reaches it. The run that measures it sets `HMMTarget` and adds its pool"
            " row, and a person sets its tier afterwards. `Source` says `open_source` because the Nuri pool is the"
            " open-model pool: check the licence when the model is not an open-weight release."
        )
        lines.append("")
        lines.append(
            "The running router cannot serve a model it does not know yet, so a `new_model` is measured by a later"
            " run, after this pull request is merged and the release ships its binding. A `binding` on a model the"
            " router already serves is measured in this run."
        )
        lines.append("")
    if measurements:
        lines += [
            "### Measured and offered",
            "",
            "| Model | Graded answers | Quality | Coding | Reasoning | General | Difficulty centre | p50 ms | Speed |",
            "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
        ]
        for entry in measurements:
            skills = entry["summary"].get("skill_win_rates") or {}
            latency = (entry["summary"].get("latency_ms") or {}).get("p50_ms")
            lines.append(
                "| `%s` | %s | %s | %s | %s | %s | %s | %s | %s |"
                % (
                    entry["model_id"],
                    graded_answers(entry["summary"]),
                    number(round(float(entry["summary"]["mean_quality"]), 4)),
                    skill_cell(skills, "coding"),
                    skill_cell(skills, "reasoning"),
                    skill_cell(skills, "general"),
                    "%s (%s; easy %d / mid %d / hard %d graded)"
                    % (
                        number(entry["center"]),
                        entry.get("center_evidence", {}).get("provenance", "untracked"),
                        entry.get("center_evidence", {}).get("support", {}).get("easy", 0),
                        entry.get("center_evidence", {}).get("support", {}).get("mid", 0),
                        entry.get("center_evidence", {}).get("support", {}).get("hard", 0),
                    ),
                    number(round(float(latency), 1)) if latency is not None else "—",
                    number(entry["speed"]),
                )
            )
        lines.append("")
        lines.append(
            "Difficulty centre is the mean over a fixed balanced easy/mid/hard reference mix of each band's"
            " quality-weighted `target_difficulty`. A band with fewer than %d graded rows withholds the observed"
            " centre; the row then keeps its previous centre or the %s provisional fallback and stays eligible."
            " Provenance follows #425/#392: verified, provisional-previous or provisional-fallback."
            % (MIN_BAND_SAMPLES, number(PROVISIONAL_CENTER))
        )
        lines.append(
            "Speed is relative to the fastest model this run measured; a single-model run keeps"
            " the 0.5 default until the daily pool measurement rewrites it."
        )
        lines.append(
            "A profile is published only with at least %d valid graded answers. The table counts"
            " graded answers, not inference successes: ungraded rows and judge failures never count"
            " and are never read as zero grades. A legacy report without a graded count falls back"
            " to its inference successes; a malformed or contradictory count is treated as zero."
            " A model below the threshold keeps its previous profile and stays out of the speed"
            " reference; re-measure it after enough graded answers are available." % MIN_SAMPLES
        )
        lines += render_sampling(measurements)
        lines.append("")
    if result.get("folded"):
        lines += [
            "### Folded into an existing binding",
            "",
            "These advertised ids are the same model as an upstream id the provider already serves, so they need",
            "no second binding: variant suffixes other than capability variants, route wrappers and version",
            "tokens fold into one candidate.",
            "",
        ]
        for entry in result["folded"]:
            lines.append(
                "- `%s` on `%s`: %s fold into bound upstream `%s`."
                % (
                    entry["model_id"],
                    entry["provider"],
                    ", ".join("`%s`" % upstream for upstream in entry["upstream_ids"]),
                    entry["bound_upstream_id"],
                )
            )
        lines.append("")
    if result["retire"] or result["remove_pool"]:
        lines += ["### Retired", "", "| Catalog model | Provider | Upstream id | Catalog binding | Pool row |", "| --- | --- | --- | --- | --- |"]
        for entry in result["retire"]:
            lines.append(
                "| `%s` | `%s` | `%s` | %s | %s |"
                % (
                    entry["model_id"],
                    entry["provider"],
                    entry["upstream_id"],
                    entry["catalog"],
                    entry["pool"],
                )
            )
        lines.append("")
    if result.get("unresolved"):
        lines += ["### Unresolved identity", ""]
        for entry in result["unresolved"]:
            subject = entry.get("model") or entry.get("provider")
            lines.append("- `%s`: %s" % (subject, entry["reason"]))
        lines.append("")
    if result.get("evidence"):
        lines += [
            "### Identity evidence",
            "",
            "| Catalog model | Provider | Upstream id | Decision | Evidence | Constraints | Binding metadata |",
            "| --- | --- | --- | --- | --- | --- | --- |",
        ]
        for entry in result["evidence"]:
            lines.append(
                "| `%s` | `%s` | `%s` | %s | %s | `%s` | `%s` |"
                % (
                    entry.get("model_id", ""),
                    entry.get("provider", ""),
                    entry.get("upstream_id", ""),
                    entry.get("decision", ""),
                    ", ".join("`%s`" % source for source in entry.get("source") or []),
                    stable_json(entry.get("constraints") or {}),
                    stable_json(entry.get("binding_metadata") or {}),
                )
            )
        lines.append("")
    if result["skipped"]:
        lines += ["### Left for a person", ""]
        for entry in result["skipped"]:
            subject = entry.get("model") or entry.get("provider")
            lines.append("- `%s`: %s" % (subject, entry["reason"]))
        lines.append("")
    lines += notes
    lines.append("")
    return "\n".join(lines)


def render_sampling(measurements: Sequence[Dict[str, Any]]) -> List[str]:
    """The sample plan of each measurement: ids, band and domain coverage.

    A plan is what the holdout labels imply before any answer. It is never
    graded support; the table above and the pool comment carry that. A fixture
    or limit that cannot meet a target is reported as a shortfall (#384).
    """
    lines = ["", "Planned sample, not graded: the holdout prompts each measurement asked.", ""]
    shown = False
    for entry in measurements:
        sampling = entry.get("sampling")
        if not isinstance(sampling, dict) or sampling.get("mode") != "coverage":
            continue
        shown = True
        planned = sampling.get("planned") or {}
        bands = planned.get("bands") or {}
        domains = planned.get("domains") or {}
        lines.append(
            "- `%s`: %s prompt(s) of limit %s; easy %s / mid %s / hard %s (minimum %s); %s%s"
            % (
                entry["model_id"],
                len(sampling.get("selected_ids") or []),
                sampling.get("limit"),
                bands.get("easy", {}).get("selected", 0),
                bands.get("mid", {}).get("selected", 0),
                bands.get("hard", {}).get("selected", 0),
                bands.get("easy", {}).get("minimum", MIN_BAND_SAMPLES),
                ", ".join("%s %s of %s" % (name, cell.get("selected", 0), cell.get("target", 0)) for name, cell in domains.items()),
                "; ids: " + ", ".join("`%s`" % prompt_id for prompt_id in sampling.get("selected_ids") or [])
                if sampling.get("selected_ids")
                else "",
            )
        )
        for shortfall in sampling.get("shortfalls") or []:
            lines.append("  - shortfall: %s" % shortfall)
    return lines if shown else []


def restore_pool_row(pool: Pool, model_id: str, previous: Optional[List[str]]) -> None:
    """Put a pool row back the way the measurement found it."""
    if previous is None:
        pool.remove(model_id)
    else:
        pool.set_block(model_id, previous)


def frozen_findings(document: Any) -> Dict[str, Any]:
    if isinstance(document, list):
        document = {"schema_version": FINDINGS_SCHEMA, "providers": document}
    normalized, _conflicts = normalize_findings_document(document or {"providers": []})
    return {"providers": normalized.get("providers") or []}


def evidence_document(
    findings: Any,
    confirmation: Any,
    state: Dict[str, Any],
    pool: Any,
    constants: Dict[str, str],
    result: Dict[str, Any],
    catalog: Optional[Dict[str, Any]] = None,
    policy: Optional[Dict[str, Any]] = None,
) -> Dict[str, Any]:
    """Freeze listings, catalog/state, policy revision and emit match evidence."""
    listings = frozen_findings(findings)
    confirmed = frozen_findings(confirmation) if confirmation is not None else {"providers": []}
    catalog_models = []
    seen_catalog_rows: set = set()
    if catalog:
        for model in sorted(
            catalog.get("models") or [],
            key=lambda item: (natural_key(str(item.get("id", ""))), stable_json(item)),
        ):
            if stable_json(model) in seen_catalog_rows:
                continue
            seen_catalog_rows.add(stable_json(model))
            catalog_models.append(
                {
                    "id": model.get("id", ""),
                    "tier": model.get("tier", ""),
                    "metadata": item_metadata(model),
                    "bindings": sorted(
                        (
                            {
                                "provider": binding.get("provider", ""),
                                "upstream_id": binding.get("upstream_id", ""),
                                "input_usd_per_1m": binding.get("input_usd_per_1m"),
                                "output_usd_per_1m": binding.get("output_usd_per_1m"),
                                "metadata": item_metadata(binding),
                            }
                            for binding in model.get("bindings") or []
                        ),
                        key=lambda item: (str(item["provider"]), str(item["upstream_id"]), stable_json(item)),
                    ),
                }
            )
    state_snapshot = {
        "models": {
            key: {
                "source": state["models"][key].get("source", ""),
                "hmm_target": bool(state["models"][key].get("hmm_target")),
                "bindings": sorted(
                    state["models"][key].get("bindings") or [],
                    key=lambda item: (str(item.get("const", "")), str(item.get("upstream_id", ""))),
                ),
            }
            for key in sorted(state.get("models") or {}, key=natural_key)
        },
        "bindings": {
            key: sorted(
                state.get("bindings", {}).get(key) or [],
                key=lambda item: (str(item.get("const", "")), str(item.get("upstream_id", ""))),
            )
            for key in sorted(state.get("bindings") or {}, key=natural_key)
        },
        "retired": {
            key: sorted(state.get("retired", {}).get(key) or [])
            for key in sorted(state.get("retired") or {}, key=natural_key)
        },
    }
    pool_obj = pool if isinstance(pool, Pool) else Pool(str(pool))
    pool_snapshot = {
        "models": {model_id: pool_obj.block(model_id) for model_id in pool_obj.model_ids()},
        "head": pool_obj.head,
        "preamble": pool_obj.preamble,
        "tail": pool_obj.tail,
    }
    policy_document = policy if policy is not None else load_policy()
    decisions = {
        "bind": result.get("bind") or [],
        "folded": result.get("folded") or [],
        "skipped": result.get("skipped") or [],
        "unresolved": result.get("unresolved") or [],
        "retire": result.get("retire") or [],
        "remove_pool": result.get("remove_pool") or [],
        "offer": result.get("offer") or [],
        "evidence": result.get("evidence") or [],
    }
    document = {
        "schema_version": EVIDENCE_SCHEMA,
        "policy_revision": digest(policy_document),
        "inputs": {
            "listings_sha256": digest({"providers": listings["providers"], "confirmation": confirmed["providers"]}),
            "catalog_sha256": digest(catalog_models),
            "state_sha256": digest(state_snapshot),
            "pool_sha256": digest(pool_snapshot),
        },
        "decisions": decisions,
    }
    document["evidence_digest"] = digest(document)
    return document


def diff_evidence(before: Dict[str, Any], after: Dict[str, Any]) -> List[str]:
    """Stable line diff of two evidence snapshots; empty when nothing changed."""
    left = canonical_json(before).splitlines()
    right = canonical_json(after).splitlines()
    return list(difflib.unified_diff(left, right, fromfile="evidence-before", tofile="evidence-after", lineterm=""))


def replay_centers(pool_text_before: str, pool_text_after: str, cases: Sequence[Dict[str, Any]]) -> List[Dict[str, Any]]:
    """Paired offline replay through the real nuri scorer (#437).

    Each synthetic case is scored twice, before and after, with the same roster.
    It reports the actual choices and never claims a quality gain: a replay has
    no answers to grade, only the scorer's ranking.
    """
    sidecar = Path(__file__).resolve().parents[1] / "sidecars" / "nuri-scorer"
    sys.path.insert(0, str(sidecar))
    # score_candidates is pure; only the NuriScorer service needs httpx, numpy,
    # xgboost and a loaded artifact. Stub them so the replay runs on stdlib + pyyaml.
    stubs = [sys.modules.get(name) or types.ModuleType(name) for name in ("httpx", "numpy", "artifacts")]
    stubs[2].LoadedArtifact = object
    stubs[1].seterr = lambda **_: None
    for name, module in zip(("httpx", "numpy", "artifacts"), stubs):
        sys.modules[name] = module
    try:
        from capability_table import load_capability_table  # type: ignore
        from scorer import RoutingPrefs, score_candidates  # type: ignore
        from stage1 import Stage1Features  # type: ignore
    finally:
        sys.path.remove(str(sidecar))

    def table_for(text: str) -> Dict[str, Any]:
        with tempfile.TemporaryDirectory() as work:
            path = Path(work) / POOL_PATH.name
            path.write_text(text, encoding="utf-8")
            return load_capability_table(path)

    before, after = table_for(pool_text_before), table_for(pool_text_after)
    routing = RoutingPrefs()
    rows: List[Dict[str, Any]] = []
    for case in cases:
        features = Stage1Features(**case["stage1"])
        candidates = case["candidates"]
        picks = {}
        for label, table in (("before", before), ("after", after)):
            decision = score_candidates(
                case["difficulty"],
                features,
                candidates,
                table=table,
                reason="nuri_stage2_xgb",
                task_domain=case.get("domain"),
                routing=routing,
            )
            picks[label] = {"model": decision.model, "quality": round(decision.quality_score, 4)}
        rows.append({"case": case["id"], "difficulty": case["difficulty"], **picks})
    return rows


def replay_cases() -> List[Dict[str, Any]]:
    """Synthetic held-out cases: hard, easy, tool and escalation (#205, #377)."""
    candidates = [
        {"roster_id": "syn/new", "catalog_id": "syn/new", "provider": "synthetic", "tier": "frontier/hard"},
        {"roster_id": "syn/peer", "catalog_id": "syn/peer", "provider": "synthetic", "tier": "balanced"},
    ]
    stage = lambda **kw: {  # noqa: E731
        "estimated_input_tokens": 4000,
        "has_tools": False,
        "consecutive_tool_errors": 0,
        "turn_index": 1,
        "has_images": False,
        "session_pinned": False,
        "prompt_chars": 2000,
        "latest_user_chars": 1500,
        "message_count": 2,
        "tool_call_count": 0,
        **kw,
    }
    return [
        {"id": "hard", "difficulty": 0.9, "domain": "reasoning", "stage1": stage(), "candidates": candidates},
        {"id": "easy", "difficulty": 0.1, "domain": "general", "stage1": stage(), "candidates": candidates},
        {"id": "tools", "difficulty": 0.5, "domain": "tools", "stage1": stage(has_tools=True, tool_call_count=2), "candidates": candidates},
        {
            "id": "escalation",
            "difficulty": 0.6,
            "domain": "coding",
            "stage1": stage(has_tools=True, tool_call_count=3, consecutive_tool_errors=2),
            "candidates": candidates,
        },
    ]


def render_replay(rows: Sequence[Dict[str, Any]]) -> str:
    lines = [
        "",
        "### Paired offline replay through the real scorer",
        "",
        "Synthetic held-out cases scored with the pool before and after this run. The replay has no answers to",
        "grade: it shows which model the scorer ranks first, not that the choice is better. No weight or policy",
        "change follows from it (#437).",
        "",
        "| Case | Difficulty | Before | After | Changed |",
        "| --- | ---: | --- | --- | --- |",
    ]
    for row in rows:
        lines.append(
            "| %s | %s | %s (%s) | %s (%s) | %s |"
            % (
                row["case"],
                number(row["difficulty"]),
                row["before"]["model"],
                number(row["before"]["quality"]),
                row["after"]["model"],
                number(row["after"]["quality"]),
                "yes" if row["before"]["model"] != row["after"]["model"] else "no",
            )
        )
    lines.append("")
    return "\n".join(lines)


def run(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    if args.calibrate:
        return calibrate(root, Path(args.calibrate), Path(args.calibrate_out) if args.calibrate_out else None)
    if not args.findings:
        raise ActorError("--findings is required unless --calibrate scores an existing eval report")
    findings = load_findings(Path(args.findings))
    confirmation = load_findings(Path(args.confirmation)) if args.confirmation else None
    constants = provider_constants(root)
    capabilities = capability_tokens(load_policy(root))
    generated_path = root / GENERATED_PATH
    state = parse_generated(generated_path.read_text(encoding="utf-8"))
    state_before = copy.deepcopy(state)
    pool_text = (root / POOL_PATH).read_text(encoding="utf-8")
    pool = Pool(pool_text)
    providers = [name.strip() for name in args.providers.split(",") if name.strip()]
    catalog = load_catalog(Path(args.catalog)) if args.catalog else None
    result = plan(findings, confirmation, state, pool, constants, providers, catalog, capabilities)

    notes: List[str] = []
    measurements: List[Dict[str, Any]] = []
    if args.measure and result["offer"]:
        if not os.environ.get("WEAVE_ROUTER_KEY"):
            raise ActorError("measurement needs WEAVE_ROUTER_KEY; the actor never measures without the router key")
        difficulties = holdout_difficulties(root)
        measured_on = str(findings.get("generated_at", ""))[:10] or "on an unrecorded date"
        graded: List[Tuple[Dict[str, Any], Dict[str, Any], Dict[str, Any], Any]] = []
        for entry in result["offer"]:
            tier = entry.get("tier", "unknown")
            previous = pool.block(entry["model_id"])
            if previous is not None:
                notes.append(
                    "- `%s` already has a calibrated pool row; the actor leaves it untouched."
                    % entry["model_id"]
                )
                continue
            pool.upsert(entry["model_id"], pool_fields(entry, tier))
            (root / POOL_PATH).write_text(pool.render(), encoding="utf-8")
            report = measure(root, entry, args.router_url, args.limit, args.concurrency, args.timeout)
            summary = summarize(report, entry["model_id"])
            if summary is None:
                restore_pool_row(pool, entry["model_id"], previous)
                report_summary = (report.get("models") or {}).get(entry["model_id"])
                notes.append(
                    "- `%s` could not be measured yet (insufficient evidence: %d graded answer(s), need %d),"
                    " so it stays out of the pool."
                    % (entry["model_id"], graded_answers(report_summary), MIN_SAMPLES)
                )
                continue
            center = difficulty_center(report, entry["model_id"], difficulties, previous_center=pool_center(previous))
            if center is None:
                restore_pool_row(pool, entry["model_id"], previous)
                notes.append("- `%s` produced no graded answer on a labelled holdout prompt." % entry["model_id"])
                continue
            if not center["complete"]:
                notes.append(
                    "- `%s` keeps a %s difficulty centre of %s: graded support easy=%d mid=%d hard=%d "
                    "(missing easy=%d mid=%d hard=%d) is incomplete, so the observed centre is withheld%s."
                    % (
                        entry["model_id"],
                        center["provenance"],
                        number(center["center"]),
                        center["support"]["easy"],
                        center["support"]["mid"],
                        center["support"]["hard"],
                        center["missing"]["easy"],
                        center["missing"]["mid"],
                        center["missing"]["hard"],
                        " (every graded row scored zero)" if center["withheld"] == "zero-quality" else "",
                    )
                )
            # Carry this model's own sample plan; the second loop below must
            # not read the last attempted model's report (#384).
            graded.append((entry, summary, center, report.get("sampling")))
        fastest = min(
            (
                float(summary["latency_ms"]["p50_ms"])
                for _entry, summary, _center, _sampling in graded
                if isinstance(summary.get("latency_ms"), dict) and summary["latency_ms"].get("p50_ms")
            ),
            default=None,
        )
        for entry, summary, center, sampling in graded:
            p50 = (summary.get("latency_ms") or {}).get("p50_ms")
            speed = DEFAULT_SPEED_SCORE
            if fastest and p50 and len(graded) > 1:
                speed = round(min(1.0, max(SPEED_FLOOR, fastest / float(p50))), 4)
            pool.upsert(
                entry["model_id"],
                measured_fields(entry, entry.get("tier", "unknown"), summary, center, speed, measured_on),
            )
            if entry["model_id"] in state["models"]:
                state["models"][entry["model_id"]]["hmm_target"] = True
            measurements.append(
                {
                    "model_id": entry["model_id"],
                    "summary": summary,
                    "center": center["center"],
                    "center_evidence": center,
                    "speed": speed,
                    "sampling": sampling,
                }
            )
    elif result["offer"]:
        notes.append(
            "- Not measured in this run: the actor ran without `--measure`, so %d bound model(s) stay out of the pool."
            % len(result["offer"])
        )

    generated_path.write_text(render_generated(state), encoding="utf-8")
    if args.gofmt:
        subprocess.run([args.gofmt, "-w", str(generated_path)], check=True, cwd=root)
    (root / POOL_PATH).write_text(pool.render(), encoding="utf-8")
    report_text = render_report(result, measurements, notes)
    if args.replay_report and measurements:
        # Four hand-written cases stand in for a held-out set; add a #451 bench
        # harness when a graded replay exists.
        cases_path = Path(args.replay_cases) if args.replay_cases else None
        cases = json.loads(cases_path.read_text(encoding="utf-8")) if cases_path else replay_cases()
        replay_rows = replay_centers(pool_text, (root / POOL_PATH).read_text(encoding="utf-8"), cases)
        Path(args.replay_report).write_text(json.dumps(replay_rows, indent=2), encoding="utf-8")
        report_text += render_replay(replay_rows)
    if args.report:
        Path(args.report).write_text(report_text, encoding="utf-8")
    if args.evidence_out or args.evidence_baseline:
        evidence = evidence_document(
            findings,
            confirmation,
            state_before,
            pool_text,
            constants,
            result,
            catalog,
            load_policy(root),
        )
        if args.evidence_out:
            Path(args.evidence_out).write_text(canonical_json(evidence), encoding="utf-8")
        if args.evidence_baseline:
            baseline = json.loads(Path(args.evidence_baseline).read_text(encoding="utf-8"))
            difference = "\n".join(diff_evidence(baseline, evidence))
            if args.evidence_diff:
                Path(args.evidence_diff).write_text(difference + ("\n" if difference else ""), encoding="utf-8")
            elif difference:
                print(difference, file=sys.stderr)
    print(
        json.dumps(
            {
                "bound": len(result["bind"]),
                "folded": len(result["folded"]),
                "offered": len(measurements),
                "retired": len(result["retire"]),
                "pool_rows_removed": len(result["remove_pool"]),
                "left_for_a_person": len(result["skipped"]),
            }
        )
    )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    parser.add_argument("--findings", help="findings JSON written by cmd/model-discovery --json")
    parser.add_argument("--confirmation", help="second findings JSON; a drop must appear in both to retire")
    parser.add_argument(
        "--providers",
        default="",
        help="optional comma-separated allowlist; empty follows every listed provider except openrouter",
    )
    parser.add_argument(
        "--catalog",
        help="catalog JSON written by cmd/model-discovery --catalog-json; without it the actor falls back to findings, the generated catalog file and the pool",
    )
    parser.add_argument("--measure", action="store_true", help="measure every offered model through the router")
    parser.add_argument("--router-url", default="http://127.0.0.1:8080/v1/chat/completions")
    parser.add_argument("--limit", type=int, default=12)
    parser.add_argument("--concurrency", type=int, default=2)
    parser.add_argument("--timeout", type=float, default=120.0)
    parser.add_argument("--gofmt", default="gofmt", help="gofmt binary used to format the generated catalog file")
    parser.add_argument("--report", help="write the pull request body here")
    parser.add_argument("--evidence-out", help="write the frozen identity evidence snapshot here")
    parser.add_argument("--evidence-baseline", help="compare the frozen identity evidence with this snapshot")
    parser.add_argument("--evidence-diff", help="write the stable identity evidence diff here")
    parser.add_argument("--replay-cases", help="JSON list of synthetic scorer cases for the paired centre replay")
    parser.add_argument("--replay-report", help="write the paired before/after scorer replay here")
    parser.add_argument(
        "--calibrate",
        help="offline, advisory: score this eval report (bench/nuri/eval_model.py output) against the pool; writes nothing to the pool",
    )
    parser.add_argument(
        "--calibrate-out",
        help="write the advisory calibration JSON to this new file (default: stdout); an existing path is refused",
    )
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return run(args)
    except (ActorError, OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        print("nuri-model-lifecycle:", error, file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
