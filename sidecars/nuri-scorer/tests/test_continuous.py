from __future__ import annotations

import json
from pathlib import Path

import pytest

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


def test_promote_swaps_the_default_only_after_every_gate_passes(tmp_path, monkeypatch):
    monkeypatch.setattr(continuous, "inference_p95_ms", lambda model, matrix: 1.0)
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    continuous.main(promote_argv(root, holdout, baseline, collected, swap, ["--apply"]))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.1")' in swap.read_text(encoding="utf-8")


def test_promote_without_apply_leaves_the_default_alone(tmp_path, monkeypatch):
    monkeypatch.setattr(continuous, "inference_p95_ms", lambda model, matrix: 1.0)
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    continuous.main(promote_argv(root, holdout, baseline, collected, swap))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_measures_the_candidate_not_the_live_router(tmp_path, monkeypatch, capsys):
    measured = []

    def fake_inference_p95_ms(model, matrix):
        measured.append(matrix.shape[0])
        return 1.0

    monkeypatch.setattr(continuous, "inference_p95_ms", fake_inference_p95_ms)
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    slow_router = write_jsonl(
        tmp_path / "slow-router.jsonl",
        [continuous.sanitize_row(turn(route_latency_ms=value)) for value in (300, 450, 600, 700)],
    )
    continuous.main(promote_argv(root, holdout, baseline, slow_router, swap, ["--apply"]))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.1")' in swap.read_text(encoding="utf-8")
    assert len(measured) == 1  # only the candidate; the current artifact is not timed
    payload = json.loads(capsys.readouterr().out.strip().splitlines()[-1])
    assert payload["p95_candidate_ms"] == 1.0
    assert payload["p95_route_ms"] == 700.0


def test_promote_fails_closed_on_a_slower_candidate(tmp_path, monkeypatch):
    root, holdout, baseline, collected, swap = promote_fixture(tmp_path)
    monkeypatch.setattr(continuous, "inference_p95_ms", lambda model, matrix: 500.0)
    with pytest.raises(SystemExit):
        continuous.main(promote_argv(root, holdout, baseline, collected, swap, ["--apply"]))
    assert 'NURI_ARTIFACT_VERSION", "v0.1.0")' in swap.read_text(encoding="utf-8")


def test_promote_fails_closed_when_the_candidate_does_not_beat_current(tmp_path, monkeypatch):
    monkeypatch.setattr(continuous, "inference_p95_ms", lambda model, matrix: 1.0)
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


class ShapeRecorder:
    """Delegate inplace_predict to a real model and record every input shape."""

    def __init__(self, inner):
        self.inner = inner
        self.shapes = []

    def inplace_predict(self, matrix):
        self.shapes.append(tuple(matrix.shape))
        return self.inner.inplace_predict(matrix)


class ScriptedClock:
    """Deterministic time.perf_counter: returns the scripted values in order."""

    def __init__(self, values):
        self.values = list(values)
        self.calls = 0

    def perf_counter(self):
        value = self.values[self.calls]
        self.calls += 1
        return value


class CountingModel:
    """Deterministic model stand-in that counts predictions and ignores data."""

    def __init__(self):
        self.calls = 0

    def inplace_predict(self, matrix):
        self.calls += 1
        return [0.5] * matrix.shape[0]


def test_inference_p95_ms_passes_one_row_2d_batches_to_real_inplace_predict(tmp_path):
    from artifacts import load_artifact

    root = tmp_path / "artifacts"
    rows = bootstrap_examples(24)
    train_artifact(root, "v0.1.0", rows)
    matrix, _ = feature_matrix(rows)
    recorder = ShapeRecorder(load_artifact(root, "v0.1.0").model)

    one_row = continuous.inference_p95_ms(recorder, matrix[:1])
    assert isinstance(one_row, float)
    assert one_row >= 0.0
    assert recorder.shapes == [(1, matrix.shape[1]), (1, matrix.shape[1])]

    recorder.shapes.clear()
    multi_row = continuous.inference_p95_ms(recorder, matrix)
    assert isinstance(multi_row, float)
    assert multi_row >= 0.0
    assert recorder.shapes == [(1, matrix.shape[1])] * (matrix.shape[0] + 1)


def test_inference_p95_ms_is_nearest_rank_and_excludes_the_warm_up(monkeypatch):
    import numpy as np

    clock = ScriptedClock([0.0, 0.005, 0.006, 0.021, 0.022, 0.025])
    model = CountingModel()
    monkeypatch.setattr(continuous, "time", clock)

    matrix = np.zeros((3, 4), dtype=float)
    assert continuous.inference_p95_ms(model, matrix) == pytest.approx(15.0)
    # The untimed warm-up runs on the first row; only the timed rows read the clock.
    assert model.calls == 4
    assert clock.calls == 6

    # Each row i takes i * 0.5 s (500 * i ms); the warm-up on row 0 is untimed.
    clock = ScriptedClock(
        [t for index in range(20) for t in (float(index), float(index) + index * 0.5)]
    )
    model = CountingModel()
    monkeypatch.setattr(continuous, "time", clock)
    matrix = np.zeros((20, 4), dtype=float)
    # Nearest rank ceil(0.95 * 20) = 19 picks the 19th sample (500 * 18 = 9000 ms),
    # not an interpolated 9025 ms.
    assert continuous.inference_p95_ms(model, matrix) == pytest.approx(9000.0)
    assert model.calls == 21
    assert clock.calls == 40


def test_inference_p95_ms_fails_closed_on_an_empty_matrix():
    import numpy as np

    with pytest.raises(ValueError):
        continuous.inference_p95_ms(CountingModel(), np.zeros((0, 4), dtype=float))
