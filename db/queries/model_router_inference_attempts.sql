-- Records one upstream attempt of an inference operation. Attempts are keyed
-- by (installation_id, request_id, operation_id, attempt_index) so they never
-- collide with the request summary's (installation_id, request_id, span_type)
-- uniqueness, and a request with several operations (main turn plus a handover
-- summary) keeps each operation's attempt order intact. Usage columns are NULL
-- when usage_known is false; a zero is never fabricated for unknown usage.
-- Re-delivery of the same attempt is a no-op.
-- name: InsertInferenceAttempt :exec
INSERT INTO router.model_router_inference_attempts (
    installation_id,
    request_id,
    operation_id,
    attempt_index,
    purpose,
    policy_id,
    registry_revision,
    policy_revision,
    model,
    provider,
    binding_index,
    outcome,
    failure_reason,
    upstream_status_code,
    latency_ms,
    usage_known,
    input_tokens,
    output_tokens,
    cache_creation_tokens,
    cache_read_tokens,
    cost_usd_micros,
    error_class,
    failure_owner,
    body_translated
) VALUES (
    @installation_id::uuid,
    @request_id::varchar,
    @operation_id::varchar,
    @attempt_index::int,
    @purpose::varchar,
    @policy_id::varchar,
    @registry_revision::varchar,
    @policy_revision::varchar,
    @model::varchar,
    @provider::varchar,
    @binding_index::int,
    @outcome::varchar,
    sqlc.narg('failure_reason')::varchar,
    sqlc.narg('upstream_status_code')::int,
    sqlc.narg('latency_ms')::bigint,
    @usage_known::boolean,
    sqlc.narg('input_tokens')::int,
    sqlc.narg('output_tokens')::int,
    sqlc.narg('cache_creation_tokens')::int,
    sqlc.narg('cache_read_tokens')::int,
    sqlc.narg('cost_usd_micros')::bigint,
    sqlc.narg('error_class')::varchar,
    sqlc.narg('failure_owner')::varchar,
    @body_translated::boolean
)
ON CONFLICT (installation_id, request_id, operation_id, attempt_index) DO NOTHING;

-- Returns every attempt of one request in attempt order, grouped by operation,
-- for diagnostics and the runtime inspection API.
-- name: GetInferenceAttempts :many
SELECT *
FROM router.model_router_inference_attempts
WHERE installation_id = @installation_id::uuid
  AND request_id = @request_id::varchar
ORDER BY operation_id, attempt_index;

-- Final serving evidence for one installation over a time window, counted per
-- recorded operation (request_id + operation_id), not per attempt or request.
-- An operation is answered when any attempt was served, rescued only when a
-- failed attempt has a lower attempt_index than the first served attempt, and
-- unanswered when no attempt was served (skipped and aborted included).
-- Window boundaries filter attempts, so an operation whose earlier attempts
-- fall outside the window can read as answered without its rescue.
-- name: GetInferenceAttemptOutcomes :one
WITH attempts AS (
    SELECT request_id, operation_id, attempt_index, outcome
    FROM router.model_router_inference_attempts
    WHERE installation_id = @installation_id::uuid
      AND created_at >= @from_time::timestamptz
      AND created_at < @to_time::timestamptz
),
operations AS (
    SELECT request_id, operation_id,
           MIN(attempt_index) FILTER (WHERE outcome = 'served') AS first_served_index,
           MIN(attempt_index) FILTER (WHERE outcome = 'failed') AS first_failed_index
    FROM attempts
    GROUP BY request_id, operation_id
)
SELECT
    COUNT(*)::bigint AS operation_count,
    COUNT(*) FILTER (WHERE first_served_index IS NOT NULL)::bigint AS answered_count,
    COUNT(*) FILTER (WHERE first_served_index IS NOT NULL
                       AND first_failed_index IS NOT NULL
                       AND first_failed_index < first_served_index)::bigint AS rescued_count,
    COUNT(*) FILTER (WHERE first_served_index IS NULL)::bigint AS unanswered_count
FROM operations;

-- Same aggregate across every installation. Operations are keyed by
-- installation_id as well so two installations sharing a request_id and
-- operation_id never collapse into one row.
-- name: GetInferenceAttemptOutcomesAll :one
WITH attempts AS (
    SELECT installation_id, request_id, operation_id, attempt_index, outcome
    FROM router.model_router_inference_attempts
    WHERE installation_id = ANY (ARRAY(SELECT id FROM router.model_router_installations))
      AND created_at >= @from_time::timestamptz
      AND created_at < @to_time::timestamptz
),
operations AS (
    SELECT installation_id, request_id, operation_id,
           MIN(attempt_index) FILTER (WHERE outcome = 'served') AS first_served_index,
           MIN(attempt_index) FILTER (WHERE outcome = 'failed') AS first_failed_index
    FROM attempts
    GROUP BY installation_id, request_id, operation_id
)
SELECT
    COUNT(*)::bigint AS operation_count,
    COUNT(*) FILTER (WHERE first_served_index IS NOT NULL)::bigint AS answered_count,
    COUNT(*) FILTER (WHERE first_served_index IS NOT NULL
                       AND first_failed_index IS NOT NULL
                       AND first_failed_index < first_served_index)::bigint AS rescued_count,
    COUNT(*) FILTER (WHERE first_served_index IS NULL)::bigint AS unanswered_count
FROM operations;
