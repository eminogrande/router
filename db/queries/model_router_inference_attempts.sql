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

-- Serving-outcome evidence signatures for a time window, grouped so a request
-- with several operations and every retry still counts once. The SQL only
-- groups; the adapter classifies the returned signature rows.
-- Operation signatures are keyed by (installation_id, request_id,
-- operation_id): two installations sharing a request_id and operation_id never
-- collapse into one row. User-request signatures are keyed by
-- (installation_id, request_id) over the operations whose purpose is a main
-- inference purpose, so an ancillary operation never decides whether a
-- user-facing request was answered. Telemetry signatures cover router.upstream
-- request rows whose request has no attempt inside the window at all, so a
-- request refused before dispatch is still visible and a request that already
-- has attempt evidence is never counted twice.
-- Attempts are windowed on created_at and telemetry on timestamp, both
-- [from_time, to_time), so an operation whose earlier attempts fall outside the
-- window can read as answered without its rescue.
-- name: GetInferenceAttemptOutcomeSignatures :many
WITH attempt_rows AS (
    SELECT installation_id, request_id, operation_id, attempt_index, purpose, outcome, failure_reason, error_class
    FROM router.model_router_inference_attempts
    WHERE (@all_installations::boolean OR installation_id = @installation_id::uuid)
      AND created_at >= @from_time::timestamptz
      AND created_at < @to_time::timestamptz
),
attempt_marks AS (
    SELECT attempt_rows.*,
           (outcome = ANY(@served_outcomes::text[])) AS served,
           (NOT (outcome = ANY(@served_outcomes::text[]))
                AND (COALESCE(failure_reason, '') = ANY(@cancelled_reasons::text[])
                     OR COALESCE(error_class, '') = ANY(@cancelled_error_classes::text[]))) AS cancelled,
           (NOT (outcome = ANY(@served_outcomes::text[]))
                AND (outcome = ANY(@predispatch_outcomes::text[])
                     OR COALESCE(failure_reason, '') = ANY(@predispatch_reasons::text[])
                     OR COALESCE(error_class, '') = ANY(@predispatch_error_classes::text[]))) AS predispatch
    FROM attempt_rows
),
attempt_flags AS (
    SELECT attempt_marks.*,
           (outcome = ANY(@failed_outcomes::text[]) AND NOT cancelled AND NOT predispatch
                AND COALESCE(failure_reason, '') = ANY(@dispatched_failure_reasons::text[])) AS dispatched_failed,
           (outcome = ANY(@failed_outcomes::text[]) AND NOT cancelled AND NOT predispatch
                AND NOT (COALESCE(failure_reason, '') = ANY(@dispatched_failure_reasons::text[]))) AS failed_incomplete
    FROM attempt_marks
),
operation_indices AS (
    SELECT installation_id, request_id, operation_id,
           BOOL_OR(purpose = ANY(@main_purposes::text[])) AS user_facing,
           BOOL_OR(served) AS served,
           BOOL_OR(cancelled) AS cancelled,
           BOOL_OR(predispatch) AS predispatch,
           BOOL_OR(dispatched_failed) AS dispatched_failed,
           BOOL_OR(failed_incomplete) AS failed_incomplete,
           MIN(attempt_index) FILTER (WHERE served) AS first_served_index,
           MIN(attempt_index) FILTER (WHERE outcome = ANY(@failed_outcomes::text[])) AS first_failed_index
    FROM attempt_flags
    GROUP BY installation_id, request_id, operation_id
),
operation_signatures AS (
    SELECT installation_id, request_id, operation_id, user_facing, served,
           (served AND first_failed_index IS NOT NULL AND first_failed_index < first_served_index) AS rescued,
           cancelled, predispatch, dispatched_failed, failed_incomplete
    FROM operation_indices
),
operation_signature_counts AS (
    SELECT 'operation'::text AS kind,
           user_facing,
           served,
           rescued,
           cancelled,
           predispatch,
           dispatched_failed,
           failed_incomplete,
           NULL::text AS error_class,
           COUNT(*)::bigint AS row_count
    FROM operation_signatures
    GROUP BY user_facing, served, rescued, cancelled, predispatch, dispatched_failed, failed_incomplete
),
user_request_signatures AS (
    SELECT installation_id, request_id,
           BOOL_OR(served) AS served,
           BOOL_OR(rescued) AS rescued,
           BOOL_OR(cancelled) AS cancelled,
           BOOL_OR(predispatch) AS predispatch,
           BOOL_OR(dispatched_failed) AS dispatched_failed,
           BOOL_OR(failed_incomplete) AS failed_incomplete
    FROM operation_signatures
    WHERE user_facing
    GROUP BY installation_id, request_id
),
user_request_signature_counts AS (
    SELECT 'user_request'::text AS kind,
           TRUE AS user_facing,
           served,
           rescued,
           cancelled,
           predispatch,
           dispatched_failed,
           failed_incomplete,
           NULL::text AS error_class,
           COUNT(*)::bigint AS row_count
    FROM user_request_signatures
    GROUP BY served, rescued, cancelled, predispatch, dispatched_failed, failed_incomplete
),
telemetry_rows AS (
    SELECT t.installation_id, t.request_id,
           COALESCE(t.error_class, '') AS error_class,
           (NOT (COALESCE(t.turn_type, '') = ANY(@ancillary_turn_types::text[]))
                AND (t.inference_purpose IS NULL OR t.inference_purpose = ANY(@main_purposes::text[]))) AS user_facing
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND NOT EXISTS (
          SELECT 1
          FROM router.model_router_inference_attempts a
          WHERE a.installation_id = t.installation_id
            AND a.request_id = t.request_id
            AND a.created_at >= @from_time::timestamptz
            AND a.created_at < @to_time::timestamptz
      )
),
telemetry_signature_counts AS (
    SELECT 'telemetry'::text AS kind,
           user_facing,
           FALSE AS served,
           FALSE AS rescued,
           FALSE AS cancelled,
           FALSE AS predispatch,
           FALSE AS dispatched_failed,
           FALSE AS failed_incomplete,
           error_class,
           COUNT(*)::bigint AS row_count
    FROM telemetry_rows
    GROUP BY user_facing, error_class
)
SELECT kind, user_facing, served, rescued, cancelled, predispatch, dispatched_failed, failed_incomplete, error_class, row_count
FROM operation_signature_counts
UNION ALL
SELECT kind, user_facing, served, rescued, cancelled, predispatch, dispatched_failed, failed_incomplete, error_class, row_count
FROM user_request_signature_counts
UNION ALL
SELECT kind, user_facing, served, rescued, cancelled, predispatch, dispatched_failed, failed_incomplete, error_class, row_count
FROM telemetry_signature_counts
ORDER BY kind, user_facing DESC, row_count DESC;

-- The provider that actually served each user-facing request in a window, for
-- the Health read model. One row per served request, keyed by
-- (installation_id, request_id) so a retry, several operations of one request
-- and two installations sharing a request_id never count more than once. The
-- serving provider is the provider of the served attempt with the lowest
-- attempt_index across the request's main-inference operations (the same
-- operations the user-request outcome signatures read), so a rescue away from
-- the first route counts against the provider that served, not the one tried
-- first, not the policy-selected plan and not a configured provider. Ancillary
-- operations never attribute a request. The counts sum to the user-request
-- `served` signature count of the same [from_time, to_time) window.
-- name: GetInferenceAttemptServedProviders :many
WITH attempt_rows AS (
    SELECT installation_id, request_id, operation_id, attempt_index, purpose, outcome, provider
    FROM router.model_router_inference_attempts
    WHERE (@all_installations::boolean OR installation_id = @installation_id::uuid)
      AND created_at >= @from_time::timestamptz
      AND created_at < @to_time::timestamptz
),
user_facing_operations AS (
    SELECT installation_id, request_id, operation_id
    FROM attempt_rows
    GROUP BY installation_id, request_id, operation_id
    HAVING BOOL_OR(purpose = ANY(@main_purposes::text[]))
),
served_requests AS (
    SELECT DISTINCT ON (a.installation_id, a.request_id) a.provider
    FROM attempt_rows a
    JOIN user_facing_operations o
      ON o.installation_id = a.installation_id
     AND o.request_id = a.request_id
     AND o.operation_id = a.operation_id
    WHERE a.outcome = ANY(@served_outcomes::text[])
    ORDER BY a.installation_id, a.request_id, a.attempt_index, a.operation_id
)
SELECT provider, COUNT(*)::bigint AS request_count
FROM served_requests
GROUP BY provider
ORDER BY request_count DESC, provider;
