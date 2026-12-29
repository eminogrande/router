from __future__ import annotations

import copy
import io
import json
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from datetime import date
from pathlib import Path

NURI_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(NURI_ROOT))

import judge_panel  # noqa: E402

AT = date(2026, 1, 11)
RUN = ("synthetic-nuri-v1", "nuri-rubric-v1", "nuri-reference-panel-v1")


def judge(id, family, **overrides):
    entry = {
        "id": id,
        "version": "2026-01-05",
        "family": family,
        "external": False,
        "authorized": None,
        "evidence": {"source": "https://example.invalid/board", "date": "2026-01-05", "coding_score": 0.7},
        "attribution": {"publisher": "lab", "license": "Apache-2.0", "weights_open": True, "verified": True},
        "anchors": {"set": "anchors-v1", "date": "2025-12-01", "accuracy": 0.85, "count": 100},
        "availability": {"verified_on": "2026-01-10", "ok": True},
        "reference_disagreement": 0.1,
    }
    for key, value in overrides.items():
        if isinstance(value, dict) and isinstance(entry.get(key), dict):
            entry[key] = {**entry[key], **value}
        else:
            entry[key] = value
    return entry


def registry(*judges, correlated=()):
    return {"schema_version": "nuri-judge-evidence-v1", "judges": list(judges), "correlated_families": list(correlated)}


OPEN_A = judge("open-a", "alpha")
OPEN_B = judge("open-b", "beta")
OPEN_C = judge("open-c", "gamma")
OPEN_D = judge("open-d", "delta")
EXTERNAL = judge("ext-e", "epsilon", external=True, authorized={"by": "operator", "on": "2026-01-09"})
FULL = registry(OPEN_A, OPEN_B, OPEN_C, OPEN_D, EXTERNAL)


def manifest(**overrides):
    shape = overrides.pop("shape", "open-2-external-1")
    return judge_panel.select_panel(overrides.pop("evidence", FULL), overrides.pop("at", AT), shape, *RUN)


def sample(sample_id, candidate_family, grades, **extra):
    return {
        "sample_id": sample_id,
        "domain": extra.pop("domain", "coding"),
        "candidate_family": candidate_family,
        "grades": [{"judge": who, "served": who, "scores": scores} for who, scores in grades],
        **extra,
    }


def scored(manifest, sample_id="nuri-001", family="candidate-family", score=0.7, **extra):
    order = judge_panel.blind_order(sample_id, manifest["prompt_version"])
    reverse = {name: label for label, name in order.items()}
    return sample(
        sample_id,
        family,
        grades=[(j["id"], {reverse["candidate"]: score, reverse["reference"]: 0.5}) for j in manifest["judges"]],
        **extra,
    )


class SelectionTests(unittest.TestCase):
    def test_ranks_from_evidence_and_publishes_reasons(self):
        ranked, omitted = judge_panel.rank_judges(FULL, AT)
        self.assertEqual([j["id"] for j in ranked], ["ext-e", "open-a", "open-b", "open-c", "open-d"])
        self.assertEqual(omitted, [])
        panel = manifest()
        self.assertEqual([j["id"] for j in panel["judges"]], ["open-a", "open-b", "ext-e"])
        self.assertEqual(panel["reserve"]["id"], "open-c")
        self.assertEqual(panel["complete"], True)
        self.assertEqual(panel["frozen"], True)
        self.assertEqual(len(panel["evidence_sha256"]), 64)
        self.assertEqual(
            {o["id"]: o["reasons"] for o in panel["omitted"]},
            {"open-d": ["not-selected"]},
        )

    def test_open_three_shape_uses_distinct_open_families(self):
        panel = manifest(shape="open-3")
        self.assertEqual([j["id"] for j in panel["judges"]], ["open-a", "open-b", "open-c"])
        self.assertEqual(panel["reserve"]["id"], "open-d")
        self.assertFalse(any(j["external"] for j in panel["judges"]))

    def test_tie_break_is_deterministic_and_new_release_outranks_old(self):
        old = judge("same-a", "alpha", version="2025-06-01", evidence={"date": "2026-01-02"})
        new = judge("same-b", "beta", version="2026-01-09", evidence={"date": "2026-01-09"})
        third = judge("same-c", "gamma")
        panel = manifest(evidence=registry(old, new, third), shape="open-3")
        self.assertEqual([j["id"] for j in panel["judges"]], ["same-b", "same-c", "same-a"])
        tied = manifest(evidence=registry(third, judge("same-c2", "delta")), shape="open-3")
        self.assertEqual([j["id"] for j in tied["judges"]], ["same-c", "same-c2"])

    def test_correlated_families_keep_one_judge(self):
        evidence = registry(OPEN_A, OPEN_B, OPEN_C, OPEN_D, EXTERNAL, correlated=[["alpha", "beta"]])
        panel = manifest(evidence=evidence)
        self.assertEqual([j["id"] for j in panel["judges"]], ["open-a", "open-c", "ext-e"])
        self.assertEqual(
            next(o for o in panel["omitted"] if o["id"] == "open-b")["reasons"], ["family-conflict:open-a"]
        )

    def test_stale_unverified_and_unavailable_judges_are_omitted_with_reasons(self):
        cases = {
            "evidence-stale": judge("x1", "f1", evidence={"date": "2025-06-01"}),
            "attribution-unverified": judge("x2", "f2", attribution={"verified": False}),
            "weights-not-open": judge("x3", "f3", attribution={"weights_open": False}),
            "availability-unverified": judge("x4", "f4", availability={"ok": False}),
            "availability-stale": judge("x5", "f5", availability={"verified_on": "2025-12-01"}),
            "anchor-accuracy-below-min": judge("x6", "f6", anchors={"accuracy": 0.7}),
            "external-unauthorized": judge("x7", "f7", external=True, authorized=None),
        }
        for reason, entry in cases.items():
            with self.subTest(reason=reason):
                panel = manifest(evidence=registry(OPEN_A, OPEN_B, OPEN_C, entry, EXTERNAL))
                self.assertIn(reason, next(o for o in panel["omitted"] if o["id"] == entry["id"])["reasons"])

    def test_incomplete_panel_is_flagged_and_fails_verification(self):
        panel = manifest(evidence=registry(OPEN_A, OPEN_B))
        self.assertEqual(panel["complete"], False)
        self.assertEqual([j["id"] for j in panel["judges"]], ["open-a", "open-b"])
        self.assertIsNone(panel["reserve"])
        self.assertEqual(judge_panel.verify_manifest(panel), ["quorum-incomplete", "external-judge-missing"])


class ManifestTests(unittest.TestCase):
    def test_verify_accepts_frozen_and_rejects_tampering(self):
        panel = manifest()
        self.assertEqual(judge_panel.verify_manifest(panel), [])
        for mutate in (
            lambda p: p["judges"][0].update(family="beta"),
            lambda p: p["judges"].pop(),
            lambda p: p["rubric_version"].__class__ and p.update(rubric_version="other"),
        ):
            tampered = copy.deepcopy(panel)
            mutate(tampered)
            self.assertTrue(judge_panel.verify_manifest(tampered), mutate)

    def test_panel_excludes_own_family_and_reserve_replaces_open_conflict(self):
        panel = manifest()
        judges, replaced = judge_panel.panel_for(panel, "alpha")
        self.assertEqual(replaced, ["open-a"])
        self.assertEqual([j["id"] for j in judges], ["open-b", "ext-e", "open-c"])
        judges, replaced = judge_panel.panel_for(panel, "epsilon")
        self.assertEqual(replaced, ["ext-e"])
        self.assertEqual([j["id"] for j in judges], ["open-a", "open-b"])
        self.assertEqual(judge_panel.panel_for(panel, "unknown-family")[1], [])


class BlindingTests(unittest.TestCase):
    def test_blind_order_is_per_sample_and_swap_unblinds_consistently(self):
        order_a = judge_panel.blind_order("nuri-001", "v1")
        self.assertEqual(sorted(order_a), ["A", "B"])
        self.assertEqual(sorted(order_a.values()), ["candidate", "reference"])
        self.assertEqual(order_a, judge_panel.blind_order("nuri-001", "v1"))
        forward = judge_panel.unblind(order_a, {"A": 0.9, "B": 0.1})
        # Same answers presented with A and B exchanged: the candidate's score follows it.
        swapped = {label: order_a["B" if label == "A" else "A"] for label in "AB"}
        self.assertEqual(judge_panel.unblind(swapped, {"A": 0.1, "B": 0.9}), forward)
        self.assertEqual(forward["candidate"], 0.9 if order_a["A"] == "candidate" else 0.1)
        self.assertEqual(judge_panel.unblind(order_a, {"A": "bad", "B": 1.5}), {})
        panel = manifest()
        # Swapped answer order: whichever sample id puts the candidate second scores the same.
        ids = ["nuri-001", "nuri-002", "nuri-003"]
        flipped = next(i for i in ids if judge_panel.blind_order(i, panel["prompt_version"])["B"] == "candidate")
        other = next(i for i in ids if judge_panel.blind_order(i, panel["prompt_version"])["A"] == "candidate")
        self.assertEqual(judge_panel.validate_grades(panel, scored(panel, flipped, score=0.8))["score"], 0.8)
        self.assertEqual(judge_panel.validate_grades(panel, scored(panel, other, score=0.8))["score"], 0.8)
        # A judge that swaps its own answers grades the reference, not the candidate.
        forward = scored(panel, other, score=0.8)
        backward = sample(
            other,
            "candidate-family",
            [(g["judge"], {k: g["scores"]["B" if k == "A" else "A"] for k in "AB"}) for g in forward["grades"]],
        )
        self.assertEqual(judge_panel.validate_grades(panel, backward)["score"], 0.5)


class ValidationTests(unittest.TestCase):
    def test_quorum_grades_median_ok(self):
        panel = manifest()
        result = judge_panel.validate_grades(panel, scored(panel, score=0.8))
        self.assertEqual((result["status"], result["score"], result["flags"]), ("ok", 0.8, []))
        self.assertEqual(result["raw_grades"], scored(panel, score=0.8)["grades"])

    def test_outage_substitution_and_divergence_abstain_or_flag(self):
        panel = manifest()
        outage = scored(panel)
        outage["grades"] = outage["grades"][1:]
        result = judge_panel.validate_grades(panel, outage)
        self.assertEqual(result["status"], "abstain")
        self.assertIsNone(result["score"])
        self.assertIn("outage:open-a", result["flags"])
        self.assertIn("quorum-incomplete", result["flags"])
        substituted = scored(panel)
        substituted["grades"][0]["served"] = "something-else"
        result = judge_panel.validate_grades(panel, substituted)
        self.assertEqual(result["status"], "abstain")
        self.assertIn("substitution:open-a", result["flags"])
        grades = scored(panel)
        for grade, value in zip(grades["grades"], (0.1, 0.9, 0.5), strict=False):
            label = next(k for k, v in result["order"].items() if v == "candidate")
            grade["scores"][label] = value
        result = judge_panel.validate_grades(panel, grades)
        self.assertEqual(result["status"], "review")
        self.assertTrue(result["flags"][0].startswith("divergent"))

    def test_conflicted_judge_is_replaced_by_reserve_or_abstains(self):
        panel = manifest()
        replaced = judge_panel.validate_grades(panel, scored(panel, family="alpha"))
        self.assertEqual(replaced["status"], "abstain")
        self.assertIn("reserve-replaced:open-a", replaced["flags"])
        with_reserve = scored(panel, family="alpha")
        with_reserve["grades"].append(
            {"judge": "open-c", "served": "open-c", "scores": dict(zip("AB", (0.7, 0.5), strict=False))}
        )
        order = judge_panel.blind_order("nuri-001", panel["prompt_version"])
        with_reserve["grades"][-1]["scores"] = {
            label: (0.7 if name == "candidate" else 0.5) for label, name in order.items()
        }
        result = judge_panel.validate_grades(panel, with_reserve)
        self.assertEqual(result["status"], "review")
        self.assertEqual(result["score"], 0.7)
        self.assertIn("reserve-replaced:open-a", result["flags"])

    def test_open_three_always_requires_independent_review(self):
        panel = manifest(shape="open-3")
        result = judge_panel.validate_grades(panel, scored(panel))
        self.assertEqual((result["status"], result["requires_review"]), ("review", True))

    def test_tampered_manifest_abstains(self):
        panel = manifest()
        panel["judges"][0]["version"] = "2020-01-01"
        result = judge_panel.validate_grades(panel, scored(panel))
        self.assertEqual(result["status"], "abstain")
        self.assertIn("hash-mismatch", result["flags"])


class SummaryAndCliTests(unittest.TestCase):
    def test_summary_records_versions_agreement_and_reference_delta(self):
        panel = manifest()
        records = [
            scored(panel, "nuri-001", score=0.7, reference_score=0.72),
            scored(panel, "nuri-002", score=0.9, reference_score=0.5, domain="reasoning"),
        ]
        summary = judge_panel.summarize(panel, records)
        self.assertEqual(summary["prompt_version"], "synthetic-nuri-v1")
        self.assertEqual(summary["rubric_version"], "nuri-rubric-v1")
        self.assertEqual(summary["panel_version"], panel["manifest_sha256"])
        self.assertEqual(summary["reference_panel"], "nuri-reference-panel-v1")
        self.assertEqual(summary["agreement_by_domain"], {"coding": 0.0, "reasoning": 0.0})
        self.assertEqual(summary["reference_delta"], {"samples": 2, "mean_abs_diff": 0.21, "changed": 1})
        self.assertEqual((summary["abstained"], summary["needs_review"]), (0, 0))

    def test_cli_select_verify_validate_offline(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory) / "panel.json"
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                code = judge_panel.main(
                    ["select", "--evidence", str(judge_panel.DEFAULT_EVIDENCE), "--at", "2026-01-11", "--out", str(out)]
                )
            self.assertEqual(code, 0)
            written = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual([j["id"] for j in written["judges"]], ["open-judge-a", "open-judge-e", "external-judge-d"])
            self.assertEqual(written["reserve"]["id"], "open-judge-c")
            with redirect_stdout(stdout):
                self.assertEqual(judge_panel.main(["verify", "--manifest", str(out)]), 0)
            grades = Path(directory) / "grades.jsonl"
            grades.write_text(json.dumps(scored(written)) + "\n", encoding="utf-8")
            with redirect_stdout(stdout):
                code = judge_panel.main(["validate", "--manifest", str(out), "--grades", str(grades)])
            self.assertEqual(code, 0)
            self.assertEqual(json.loads(stdout.getvalue()[stdout.getvalue().index("{\n") :])["samples"], 1)
            with redirect_stdout(stdout):
                self.assertEqual(
                    judge_panel.main(
                        [
                            "select",
                            "--evidence",
                            str(judge_panel.DEFAULT_EVIDENCE),
                            "--at",
                            "2030-01-01",
                            "--out",
                            str(out),
                        ]
                    ),
                    1,
                )


if __name__ == "__main__":
    unittest.main()
