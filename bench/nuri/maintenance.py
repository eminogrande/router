#!/usr/bin/env python3
"""Run the offline Nuri checks and print a Markdown checklist for this checkout."""

from __future__ import annotations

import subprocess
import sys
from collections import Counter
from datetime import datetime, timezone
from pathlib import Path

import eval_model as bench


def checklist(config: dict, prompts: list[dict], monthly: bool) -> str:
    enabled = bench.enabled_models(config)
    if not enabled:
        raise ValueError("no enabled models")
    samples = {
        limit: Counter(bench.prompt_domain(p) for p in bench.evaluation_sample(prompts, limit))
        for limit in (4, 12, 30, 60, 300)
    }
    lines = [
        "## Nuri measurement checklist",
        "Offline only. Counts describe the checkout. Live availability and answer quality remain unverified.",
        "",
        "| Domain | Enabled entries with a skill | 4 prompts | 12 | 30 | 60 | 300 |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for domain in bench.DOMAINS:
        covered = sum(
            domain in (config["models"][model].get("skills") or {}) for model in enabled
        )
        counts = " | ".join(str(sample[domain]) for sample in samples.values())
        lines.append(f"| {domain} | {covered}/{len(enabled)} | {counts} |")

    overlap = set(enabled).intersection(bench.DEFAULT_JUDGE_MODELS)
    lines.extend([
        "",
        f"Default judges in the enabled pool by exact ID: {len(overlap)}/3. Check aliases too.",
        f"A 30-prompt comparison of all {len(enabled)} entries plus Auto plans up to "
        f"{(len(enabled) + 1) * 30 * 4:,} calls before retries.",
        "",
        "- [ ] Review daily probe failures, disabled models and pending lifecycle changes.",
        "- [ ] Review missing skills and judge overlap before using any new scores.",
        "- [ ] Compare Auto and pinned models on the same prompts. Record errors, cost and answer p95.",
    ])
    if monthly:
        lines.extend([
            "- [ ] Run held-out agent tasks against the previous release and upstream.",
            "- [ ] Review difficulty errors and routing preferences before retraining or tuning.",
        ])
    lines.append("")
    lines.append("See the maintenance runbook in `docs/NURI-MAINTENANCE.md` for decision rules.")
    return "\n".join(lines)


if __name__ == "__main__":
    root = Path(__file__).resolve().parents[2]
    subprocess.run(
        [sys.executable, "-m", "unittest", "discover", "-s", "bench/nuri/tests"],
        cwd=root, stdout=sys.stderr, check=True,
    )
    print(checklist(
        bench.load_config(bench.DEFAULT_CONFIG),
        bench.load_prompts(bench.DEFAULT_PROMPTS),
        monthly=datetime.now(timezone.utc).day <= 7,
    ))
