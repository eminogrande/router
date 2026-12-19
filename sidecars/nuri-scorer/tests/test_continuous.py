from __future__ import annotations

import json
import time
from dataclasses import replace
from pathlib import Path

import pytest

import artifacts
from training import continuous
from training.build_dataset import bootstrap_examples
from training.train_xgboost import feature_matrix, train, write_artifact

HASH = "a" * 64


def turn(**overrides):
    row = {
        "prompt_hash": HASH,
        "routed_model": "minimax/minimax-m4",
        "route_latency_ms": 12,
        "total_latency_ms": 900,
        "error_class": None,
        "outcome": "served",
        "upstream_status_code": 200,
        "stop_reason": "stop",
        "turn_type": "main_loop",
        "strategy": "policy_router_v1",
        "capture_mode": "off",
        "captured_at": "2026-12-11T20:41:54Z",
    }
    row.update(overrides)
    return row


def write_jsonl(path: Path, rows) -> Path:
    with path.open("w", encoding="utf-8") as handle:
        for row in rows:
            handle.write(json.dumps(row) + "\n")
    return path


def train_artifact(root: Path, version: str, rows) -> None:
    matrix, targets = feature_matrix(rows)
    write_artifact(
        train(matrix, targets),
        output_root=root,
        version=version,
        training_rows=len(rows),
        bootstrap=True,
    )


def test_collect_sql_is_read_only_and_selects_no_content():
    sql = continuous.collect_sql(24, 10, "off")
    assert sql.startswith("BEGIN READ ONLY;")
    assert sql.endswith("COMMIT;")
    assert "sha256(" in sql
    for keyword in ("INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE", "TRUNCATE", "GRANT"):
        assert keyword not in sql.upper()
    for column in (
        "prompt_text",
        "latest_user_text",
        "messages",
        "context_snapshot",
        "request_body",
        "response_body",
    ):
        assert column not in sql


def test_collect_sql_rejects_unusable_arguments():
    for hours, limit, mode in ((0, 10, "off"), (24, 0, "off"), (24, 10, "partial")):
        with pytest.raises(ValueError):
            continuous.collect_sql(hours, limit, mode)


def test_sanitize_row_keeps_hashes_and_metadata_only():
    sanitized = continuous.sanitize_row(turn())
    assert sanitized is not None
    assert set(sanitized) == set(continuous.COLLECT_FIELDS)
    assert sanitized["prompt_hash"] == HASH
    assert sanitized["route_latency_ms"] == 12
    assert "prompt" not in sanitized


@pytest.mark.parametrize(
    "row",
    [
        turn(prompt="customer prompt text"),
        turn(messages=[{"role": "user", "content": "secret"}]),
        turn(context_snapshot={"context_window": "secret"}),
        turn(prompt_hash="not-a-digest"),
        turn(prompt_hash=None),
        turn(capture_mode="unknown"),
        turn(routed_model=""),
        turn(captured_at=None),
        "not a mapping",
        None,
    ],
)
def test_sanitize_row_drops_anything_that_could_carry_content(row):
    assert continuous.sanitize_row(row) is None


def test_append_collected_is_append_only_and_deduplicates(tmp_path):
    path = tmp_path / "turns.jsonl"
    rows = [continuous.sanitize_row(turn()), continuous.sanitize_row(turn(captured_at="2026-12-12T00:00:00Z"))]
    assert continuous.append_collected(path, rows) == 2
    before = path.read_bytes()
    assert continuous.append_collected(path, rows) == 0
    assert path.read_bytes() == before
    fresh = continuous.sanitize_row(turn(prompt_hash="b" * 64))
    assert continuous.append_collected(path, [fresh]) == 1
    after = path.read_bytes()
    assert after.startswith(before)
    assert len(continuous.read_collected(path)) == 3


def test_read_collected_skips_lines_carrying_content(tmp_path):
    path = tmp_path / "turns.jsonl"
    path.write_text(
        json.dumps(turn())
        + "\n"
        + json.dumps(turn(prompt="secret prompt text"))
        + "\nnot json\n",
        encoding="utf-8",
    )
    rows = continuous.read_collected(path)
    assert len(rows) == 1
    assert all(set(row) == set(continuous.COLLECT_FIELDS) for row in rows)
    assert "secret prompt text" not in json.dumps(rows)


def test_route_p95_uses_nearest_rank_and_needs_samples():
    rows = [{"route_latency_ms": value} for value in (5, 40, 10, 20)]
    assert continuous.route_p95_ms(rows) == 40.0
    assert continuous.route_p95_ms([]) is None
    assert continuous.route_p95_ms([{"route_latency_ms": None}]) is None
    assert continuous.route_p95_ms([{"route_latency_ms": -1}]) is None


def test_measure_dry_run_never_touches_the_model_table(tmp_path):
    config = tmp_path / "models.yaml"
    config.write_text(
        "schema_version: nuri_live_pool_v1\nmodels:\n"
        "  minimax/minimax-m4:\n    enabled: true\n    capability: 0.5\n"
        "    input_usd: 0.05\n    output_usd: 0.05\n",
        encoding="utf-8",
    )
    before = config.read_bytes()
    report = tmp_path / "report.json"
    continuous.main(
        [
            "measure",
            "--dry-run",
            "--config",
            str(config),
            "--output",
            str(report),
            "--limit",
            "3",
        ]
    )
    assert config.read_bytes() == before
    assert report.is_file()
    assert not list(tmp_path.glob(".models.yaml.measure-*"))


def test_measure_fails_closed_without_a_router_key(tmp_path, monkeypatch):
    config = tmp_path / "models.yaml"
    config.write_text("schema_version: nuri_live_pool_v1\nmodels: {}\n", encoding="utf-8")
    monkeypatch.delenv("WEAVE_ROUTER_KEY", raising=False)
    with pytest.raises(SystemExit):
        continuous.main(["measure", "--config", str(config), "--output", str(tmp_path / "r.json")])


def test_retrain_writes_a_new_immutable_version(tmp_path):
    root = tmp_path / "artifacts"
    (root / "v0.1.0").mkdir(parents=True)
    corpus = write_jsonl(tmp_path / "train.jsonl", bootstrap_examples(24))
    labelled = write_jsonl(tmp_path / "labelled.jsonl", bootstrap_examples(12))

    continuous.main(
        [
            "retrain",
            "--corpus",
            str(corpus),
            "--labelled",
            str(labelled),
            "--artifact-root",
            str(root),
        ]
    )
    manifest = json.loads((root / "v0.1.1" / "manifest.json").read_text(encoding="utf-8"))
    assert manifest["artifact_id"] == "v0.1.1"
    assert manifest["training_rows"] == 36
    assert manifest["bootstrap"] is False

    for version in ("v0.1.0", "v0.1.1"):
        with pytest.raises(SystemExit):
            continuous.main(
                [
                    "retrain",
                    "--corpus",
                    str(corpus),
                    "--artifact-root",
                    str(root),
                    "--version",
                    version,
                ]
            )
    with pytest.raises(SystemExit):
        continuous.main(
            ["retrain", "--corpus", str(tmp_path / "absent.jsonl"), "--artifact-root", str(root)]
        )


def promote_fixture(tmp_path):
    root = tmp_path / "artifacts"
    rows = bootstrap_examples(24)
    noisy = [{**row, "difficulty": 1.0 - row["difficulty"]} for row in rows]
    train_artifact(root, "v0.1.0", noisy)
    train_artifact(root, "v0.1.1", rows)
    holdout = write_jsonl(tmp_path / "holdout.jsonl", bootstrap_examples(300))
    baseline = tmp_path / "baseline.json"
    baseline.write_text(json.dumps({"holdout_mae": 0.9}), encoding="utf-8")
    collected = write_jsonl(
        tmp_path / "collected.jsonl",
        [continuous.sanitize_row(turn(route_latency_ms=value)) for value in (5, 9, 12, 20)],
    )
    swap = tmp_path / "artifacts.py"
    swap.write_text('NURI_ARTIFACT_VERSION", "v0.1.0")\n', encoding="utf-8")
    return root, holdout, baseline, collected, swap


def promote_argv(root, holdout, baseline, collected, swap, extra=()):
    return [
        "promote",
        "--candidate-version",
        "v0.1.1",
        "--current-version",
        "v0.1.0",
        "--holdout",
        str(holdout),
        "--baseline-metrics",
        str(baseline),
        "--collected",
        str(collected),
        "--artifact-root",
        str(root),
        "--swap-file",
        str(swap),
        *extra,
    ]


class DelayedModel:
    """A booster whose every prediction call costs one fixed extra delay."""

    def __init__(self, model, delay_s: float):
        self._model = model
        self._delay_s = delay_s

    def inplace_predict(self, matrix):
        time.sleep(self._delay_s)
        return self._model.inplace_predict(matrix)


def slow_candidate(monkeypatch, candidate_version: str, delay_s: float) -> None:
    """Make one artifact version predict slowly; every other version loads unchanged."""
    real = artifacts.load_artifact

    def load(root=None, version=None):
        artifact = real(root, version)
        if version != candidate_version:
            return artifact
        return replace(artifact, model=DelayedModel(artifact.model, delay_s))

    monkeypatch.setattr(artifacts, "load_artifact", load)


def test_promote_swaps_the_default_only_after_every_gate_passes(tmp_path):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    continuous.main(promote_argv(root, holdout, baseline, collected, swap, ["--apply"]))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.1")' in swap.read_text(encoding="utf-8")


def test_promote_without_apply_leaves_the_default_alone(tmp_path):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    continuous.main(promote_argv(root, holdout, baseline, collected, swap))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_fails_closed_on_latency_budget(tmp_path):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    slow = write_jsonl(
        tmp_path / "slow.jsonl", [continuous.sanitize_row(turn(route_latency_ms=500))]
    )
    with pytest.raises(SystemExit):
        continuous.main(promote_argv(root, holdout, baseline, slow, swap, ["--apply"]))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_refuses_slow_candidate_despite_fast_live_router(tmp_path, monkeypatch):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    short = write_jsonl(tmp_path / "short-holdout.jsonl", bootstrap_examples(24))
    slow_candidate(monkeypatch, "v0.1.1", 0.06)
    argv = promote_argv(
        root, short, baseline, collected, swap, ["--apply", "--min-holdout-rows", "24"]
    )
    with pytest.raises(SystemExit):
        continuous.main(argv)
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_reports_candidate_own_latency_next_to_live_latency(tmp_path, capsys):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    continuous.main(promote_argv(root, holdout, baseline, collected, swap))
    report = json.loads(capsys.readouterr().out)
    for key in ("candidate_inference_p95_ms", "current_inference_p95_ms"):
        assert isinstance(report[key], float) and report[key] >= 0.0
    assert report["p95_route_ms"] == 20.0
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_fails_closed_when_the_candidate_does_not_beat_current(tmp_path):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    train_artifact(root, "v0.1.2", bootstrap_examples(24))
    argv = promote_argv(root, holdout, baseline, collected, swap, ["--apply"])
    argv[argv.index("v0.1.1") + 1] = "v0.1.2"
    with pytest.raises(SystemExit):
        continuous.main(argv)
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_fails_closed_on_missing_inputs(tmp_path):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    missing_baseline = tmp_path / "absent.json"
    with pytest.raises(SystemExit):
        continuous.main(
            promote_argv(root, holdout, missing_baseline, collected, swap, ["--apply"])
        )
    with pytest.raises(SystemExit):
        continuous.main(
            promote_argv(root, tmp_path / "absent.jsonl", baseline, collected, swap)
        )
    with pytest.raises(SystemExit):
        continuous.main(
            promote_argv(root, holdout, baseline, tmp_path / "absent.jsonl", swap)
        )
    short_holdout = write_jsonl(tmp_path / "short.jsonl", bootstrap_examples(24))
    with pytest.raises(SystemExit):
        continuous.main(promote_argv(root, short_holdout, baseline, collected, swap))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")
