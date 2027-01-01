from __future__ import annotations

import json
import shutil
from pathlib import Path

import numpy as np
import pytest
from fastapi.testclient import TestClient

from app import CAPABILITIES, create_app
from artifacts import DEFAULT_ARTIFACT_ROOT, load_artifact
from capability_table import default_capability_table, load_capability_table
from scorer import REASON_STAGE1, XGBoostScorer, score_candidates
from stage1 import GREETING_MODEL, extract_stage1
from training.build_dataset import aggregate, bootstrap_examples, read_benchmark
from training.calibrate_live_pool import calibrate
from training.judge_label import median_judge
from training.promote import promotion_gate
from training.train_xgboost import feature_matrix, train, write_artifact

ROOT = Path(__file__).resolve().parents[1]
MODELS = tuple(default_capability_table())


def candidates(*models: str) -> list[dict[str, object]]:
    return [
        {
            "roster_id": model,
            "catalog_id": model,
            "provider": "openrouter",
            "input_usd_per_1m": default_capability_table()[model].input_usd,
            "output_usd_per_1m": default_capability_table()[model].output_usd,
            "capabilities": {},
        }
        for model in models
    ]


def route_request(**overrides: object) -> dict[str, object]:
    request: dict[str, object] = {
        "schema_version": "policy_router_v1",
        "route_id": "route-test",
        "prompt_text": "Explain how this parser handles malformed input.",
        "latest_user_text": "Explain how this parser handles malformed input.",
        "estimated_input_tokens": 64,
        "turn_index": 1,
        "has_tools": False,
        "has_images": False,
        "candidates": candidates(*MODELS),
        "debug_enabled": True,
    }
    request.update(overrides)
    return request


@pytest.fixture(scope="module")
def client():
    with TestClient(create_app()) as test_client:
        yield test_client


def test_health_ready_and_exact_capabilities(client: TestClient) -> None:
    assert client.get("/livez").json() == {"status": "ok"}
    ready = client.get("/readyz")
    assert ready.status_code == 200
    assert ready.json()["artifact_id"] == "v0.3.0"
    assert len(ready.json()["policy_sha256"]) == 64
    assert client.get("/capabilities").json() == CAPABILITIES
    assert CAPABILITIES["authoritative_per_turn_selection"] is False


def test_go_route_response_contract(client: TestClient) -> None:
    response = client.post("/route", json=route_request())
    assert response.status_code == 200, response.text
    body = response.json()
    assert body["schema_version"] == "policy_router_v1"
    assert body["route_id"] == "route-test"
    assert body["model"] in MODELS
    assert body["selected_roster_id"] in MODELS
    assert body["selected_provider"] == "openrouter"
    assert 0 <= body["score"] <= 1
    assert 0 <= body["debug"]["difficulty"] <= 1
    assert set(body["candidate_scores"]) == set(MODELS)
    assert body["policy_label"] in {"low", "medium", "high"}
    assert len(body["policy_artifact_sha256"]) == 64
    assert len(body["policy_sha256"]) == 64
    timings = body["timings"]
    assert timings["route_ms"] < 50
    assert timings["route_ms"] + 0.001 >= timings["select_ms"] + timings["embed_ms"]


def test_stage1_escalates_repeated_tool_errors(client: TestClient) -> None:
    request = route_request(
        has_tools=True,
        tools=[{"name": "shell"}],
        conversation_messages=[
            {"role": "tool", "tool_results": [{"is_error": True, "text": "failed"}]},
            {"role": "assistant", "text": "retrying"},
            {"role": "tool", "tool_results": [{"is_error": True, "text": "error: failed"}]},
        ],
    )
    body = client.post("/route", json=request).json()
    assert body["reason"] == REASON_STAGE1
    assert body["model"] == "moonshotai/kimi-k3.1"
    assert body["policy_label"] == "high"
    assert body["debug"]["stage1"]["consecutive_tool_errors"] == 2
    assert body["timings"]["embed_ms"] == 0


def test_stage1_never_selects_model_outside_candidates(client: TestClient) -> None:
    allowed = ("minimax/minimax-m4", "z-ai/glm-5.4")
    request = route_request(
        candidates=candidates(*allowed),
        conversation_messages=[
            {"role": "tool", "text": "tool error: first"},
            {"role": "tool", "text": "tool error: second"},
        ],
    )
    body = client.post("/route", json=request).json()
    assert body["reason"] == REASON_STAGE1
    assert body["model"] in allowed
    assert set(body["candidate_scores"]) == set(allowed)


def test_ultra_short_greeting_uses_minimax(client: TestClient) -> None:
    body = client.post(
        "/route",
        json=route_request(
            prompt_text="hello", latest_user_text="hello", estimated_input_tokens=1
        ),
    ).json()
    assert body["model"] == GREETING_MODEL
    assert body["reason"] == REASON_STAGE1
    assert body["policy_label"] == "low"


POOL_FILE = ROOT.parents[1] / "config" / "nuri-models.yaml"
# Pool rows whose first-party weights are unpublished, so Go labels them
# closed-source and never offers them on the open-only product
# (internal/router/catalog/open_weights_evidence.go).
CLOSED_SOURCE_POOL_ROWS = frozenset({"minimax/minimax-m4"})


def open_only_pool_candidates() -> list[dict[str, object]]:
    """The routes Go offers the open-only product, as the pool file lists them."""
    pool = load_capability_table(POOL_FILE)
    return [
        {"roster_id": model, "catalog_id": model, "provider": entry.provider}
        for model, entry in pool.items()
        if model not in CLOSED_SOURCE_POOL_ROWS and not entry.refusal_only
    ]


def test_greeting_rule_targets_an_enabled_pool_row() -> None:
    pool = load_capability_table(POOL_FILE)
    assert GREETING_MODEL in pool
    assert GREETING_MODEL not in pool.disabled


def test_greeting_on_the_open_only_pool_lands_on_the_greeting_model(client: TestClient) -> None:
    # A rule that names a model the product cannot offer degrades to the best
       # eligible utility (#662); the greeting must instead select its target.
    offered = open_only_pool_candidates()
    assert GREETING_MODEL in {candidate["catalog_id"] for candidate in offered}
    body = client.post(
        "/route",
        json=route_request(
            prompt_text="hello",
            latest_user_text="hello",
            estimated_input_tokens=1,
            candidates=offered,
        ),
    ).json()
    assert body["reason"] == REASON_STAGE1
    assert body["model"] == GREETING_MODEL
    assert body["policy_label"] == "low"


def test_candidate_models_and_provider_map_are_honoured(client: TestClient) -> None:
    body = client.post(
        "/route",
        json=route_request(
            candidates=[],
            candidate_models=["z-ai/glm-5.4"],
            candidate_providers={"z-ai/glm-5.4": "openrouter"},
        ),
    ).json()
    assert body["model"] == "z-ai/glm-5.4"
    assert set(body["candidate_scores"]) == {"z-ai/glm-5.4"}


def test_preferred_models_restrict_selection(client: TestClient) -> None:
    body = client.post(
        "/route", json=route_request(preferred_models=["moonshotai/kimi-k3.1"])
    ).json()
    assert body["model"] == "moonshotai/kimi-k3.1"


def test_unknown_candidate_is_still_resolvable() -> None:
    features = extract_stage1({"estimated_input_tokens": 10})
    decision = score_candidates(
        0.5,
        features,
        [{"roster_id": "local/model", "provider": "openrouter", "capabilities": {"tier": "balanced"}}],
    )
    assert decision.model == "local/model"
    assert decision.selected_roster_id == "local/model"
    assert set(decision.candidate_scores) == {"local/model"}


def test_quality_price_bias_changes_utility() -> None:
    features = extract_stage1({"estimated_input_tokens": 5000})
    cheap = score_candidates(0.5, features, candidates(*MODELS), 0.0)
    quality = score_candidates(0.5, features, candidates(*MODELS), 1.0)
    assert cheap.candidate_scores != quality.candidate_scores


def test_real_xgboost_predictions_are_bounded() -> None:
    artifact = load_artifact()
    scorer = XGBoostScorer(artifact)
    features = extract_stage1({"prompt_text": "debug", "estimated_input_tokens": 10})
    without_embedding = scorer.predict_difficulty(None, features)
    with_embedding = scorer.predict_difficulty(np.zeros(512).tolist(), features)
    assert 0 <= without_embedding <= 1
    assert 0 <= with_embedding <= 1


def test_artifact_sha256_tamper_is_rejected(tmp_path: Path) -> None:
    shutil.copytree(DEFAULT_ARTIFACT_ROOT / "v0.1.0", tmp_path / "v0.1.0")
    model = tmp_path / "v0.1.0" / "difficulty_xgb.json"
    model.write_bytes(model.read_bytes() + b"tampered")
    with pytest.raises(ValueError, match="SHA-256 mismatch"):
        load_artifact(tmp_path, version="v0.1.0")


def test_bootstrap_artifact_is_small_and_verified() -> None:
    artifact = load_artifact(version="v0.1.0")
    assert artifact.manifest["bootstrap"] is True
    total = sum(path.stat().st_size for path in (DEFAULT_ARTIFACT_ROOT / "v0.1.0").iterdir())
    assert total < 200_000


def test_training_roundtrip_writes_loadable_immutable_artifact(tmp_path: Path) -> None:
    rows = bootstrap_examples(12)
    matrix, targets = feature_matrix(rows, embedding_dropout=0.25)
    model = train(matrix, targets)
    write_artifact(model, output_root=tmp_path, version="v9.9.9", training_rows=12, bootstrap=True)
    assert load_artifact(tmp_path, "v9.9.9").manifest["training_rows"] == 12
    with pytest.raises(FileExistsError):
        write_artifact(model, output_root=tmp_path, version="v9.9.9", training_rows=12, bootstrap=True)


def test_benchmark_indices_arenahard_and_null_scores(tmp_path: Path) -> None:
    arena = tmp_path / "arenahard"
    arena.mkdir()
    (arena / "raw.json").write_text(json.dumps([
        {"record_index": 7, "prompt": [{"role": "user", "content": "one"}], "model": "a", "score": 1},
        {"record_index": 8, "prompt": "two", "model": "a", "score": None},
    ]))
    (arena / "baseline.jsonl").write_text(
        json.dumps({"dataset_id": "arenahard", "data_idx": 20, "prompt": "one", "model": "b", "score": 0}) + "\n"
        + json.dumps({"dataset_id": "arenahard", "data_idx": 21, "prompt": "two", "model": "b", "score": 0.5}) + "\n"
    )
    examples = aggregate(read_benchmark(tmp_path))
    assert [(row["record_index"], row["difficulty"]) for row in examples] == [(0, 0.5), (1, 0.5)]
    assert examples[0]["model_scores"] == {"a": 1.0, "b": 0.0}
    assert examples[1]["model_scores"] == {"b": 0.5}


def test_median_judge_requires_three_scores() -> None:
    assert median_judge({"a": 0.1, "b": 0.9, "c": 0.4}) == 0.4
    with pytest.raises(ValueError):
        median_judge([0.1, 0.2])


def test_promotion_requires_both_baselines_and_latency() -> None:
    candidate = {"holdout_accuracy": 0.8, "p95_route_ms": 49.9}
    assert promotion_gate(candidate, {"holdout_accuracy": 0.7}, {"holdout_accuracy": 0.6})[0]
    assert not promotion_gate(candidate, {"holdout_accuracy": 0.8}, {"holdout_accuracy": 0.6})[0]
    assert not promotion_gate({"holdout_accuracy": 0.8, "p95_route_ms": 50}, {"holdout_accuracy": 0.7}, {"holdout_accuracy": 0.6})[0]


def test_live_pool_calibration_and_json_reload(tmp_path: Path) -> None:
    payload = calibrate([{"difficulty": 0.8, "model_scores": {"minimax/minimax-m4": 0.5}}])
    assert payload["models"]["minimax/minimax-m4"]["capability"] == 0.5
    path = tmp_path / "pool.json"
    path.write_text(json.dumps(payload))
    assert load_capability_table(path)["minimax/minimax-m4"].capability == 0.5


def test_outcome_and_feedback_do_not_train(client: TestClient) -> None:
    for endpoint in ("/outcome", "/feedback"):
        response = client.post(endpoint, json={"training_allowed": True, "score": 1})
        assert response.status_code == 202
        assert response.json() == {"accepted": True}
