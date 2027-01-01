-- Read-only admin call inspector. Every query projects only machine-safe
-- routing facts from the existing telemetry tables: no prompt, no API key, no
-- raw upstream body, no credential material. The window is bounded by the
-- caller (since_hours <= 168) and the call list by limit (<= 200). No new table,
-- no daemon, no live provider call.
--
-- answered = a 2xx upstream status with no turn error_class. rescued = answered
-- AND (failover_used OR a failed attempt precedes the served attempt). The
-- served model/provider prefer the served inference attempt and fall back to the
-- telemetry decision target. planned model/provider prefer plan_* and fall back
-- to the decision target. error_class/failure_reason are sanitized enums/codes.
-- The attempts array carries one entry per upstream attempt of the call: the
-- rescue walk, in order, with the model, provider, outcome, failure class,
-- status and latency of every attempt.

-- name: GetDebugCallsSummaryTotals :one
WITH calls AS (
    SELECT
        t.installation_id,
        t.request_id,
        t.inference_purpose,
        COALESCE(t.failover_used, FALSE) AS failover_used,
        (COALESCE(t.upstream_status_code, 0) >= 200
            AND COALESCE(t.upstream_status_code, 0) < 300
            AND COALESCE(t.error_class, '') = '') AS answered
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND (@provider::text = '' OR COALESCE(t.decision_provider, '') = @provider::text)
      AND (@model::text = '' OR COALESCE(t.decision_model, '') = @model::text)
),
attempt_stats AS (
    SELECT
        a.installation_id,
        a.request_id,
        MIN(a.attempt_index) FILTER (WHERE a.outcome = 'failed') AS first_failed_index,
        MIN(a.attempt_index) FILTER (WHERE a.outcome = 'served') AS first_served_index
    FROM router.model_router_inference_attempts a
    JOIN calls c
        ON c.installation_id = a.installation_id
        AND c.request_id = a.request_id
        AND (c.inference_purpose IS NULL OR a.purpose = c.inference_purpose)
    GROUP BY a.installation_id, a.request_id
),
marked AS (
    SELECT
        c.answered,
        (c.answered AND (c.failover_used
            OR (s.first_failed_index IS NOT NULL
                AND s.first_served_index IS NOT NULL
                AND s.first_failed_index < s.first_served_index))) AS rescued
    FROM calls c
    LEFT JOIN attempt_stats s
        ON s.installation_id = c.installation_id AND s.request_id = c.request_id
)
SELECT
    COUNT(*)::bigint AS total_calls,
    COUNT(*) FILTER (WHERE answered)::bigint AS answered,
    COUNT(*) FILTER (WHERE rescued)::bigint AS rescued,
    COUNT(*) FILTER (WHERE NOT answered)::bigint AS failed_unanswered
FROM marked;

-- name: GetDebugCallsModelDistribution :many
WITH calls AS (
    SELECT
        t.installation_id,
        t.request_id,
        t.inference_purpose,
        COALESCE(t.decision_model, '')::text AS decision_model,
        COALESCE(t.decision_provider, '')::text AS decision_provider
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND (@provider::text = '' OR COALESCE(t.decision_provider, '') = @provider::text)
      AND (@model::text = '' OR COALESCE(t.decision_model, '') = @model::text)
),
served AS (
    SELECT DISTINCT ON (a.installation_id, a.request_id)
        a.installation_id,
        a.request_id,
        a.model,
        a.provider
    FROM router.model_router_inference_attempts a
    JOIN calls c
        ON c.installation_id = a.installation_id
        AND c.request_id = a.request_id
        AND (c.inference_purpose IS NULL OR a.purpose = c.inference_purpose)
    WHERE a.outcome = 'served'
    ORDER BY a.installation_id, a.request_id, a.attempt_index DESC
)
SELECT
    COALESCE(s.model, c.decision_model)::text AS model,
    COALESCE(s.provider, c.decision_provider)::text AS provider,
    COUNT(*)::bigint AS calls
FROM calls c
LEFT JOIN served s
    ON s.installation_id = c.installation_id AND s.request_id = c.request_id
GROUP BY 1, 2
ORDER BY calls DESC, model ASC, provider ASC;

-- name: GetDebugCallsErrorClassCounts :many
WITH calls AS (
    SELECT
        t.installation_id,
        t.request_id,
        t.inference_purpose,
        COALESCE(t.error_class, '')::text AS error_class,
        (COALESCE(t.upstream_status_code, 0) >= 200
            AND COALESCE(t.upstream_status_code, 0) < 300
            AND COALESCE(t.error_class, '') = '') AS answered
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND (@provider::text = '' OR COALESCE(t.decision_provider, '') = @provider::text)
      AND (@model::text = '' OR COALESCE(t.decision_model, '') = @model::text)
),
attempt_stats AS (
    SELECT
        a.installation_id,
        a.request_id,
        (ARRAY_AGG(COALESCE(a.error_class, '') ORDER BY a.attempt_index DESC)
            FILTER (WHERE a.outcome = 'failed'))[1] AS attempt_error_class,
        (ARRAY_AGG(COALESCE(a.failure_reason, '') ORDER BY a.attempt_index DESC)
            FILTER (WHERE a.outcome = 'failed'))[1] AS attempt_failure_reason
    FROM router.model_router_inference_attempts a
    JOIN calls c
        ON c.installation_id = a.installation_id
        AND c.request_id = a.request_id
        AND (c.inference_purpose IS NULL OR a.purpose = c.inference_purpose)
    GROUP BY a.installation_id, a.request_id
),
enriched AS (
    SELECT
        c.answered,
        COALESCE(NULLIF(c.error_class, ''), NULLIF(s.attempt_error_class, ''), NULLIF(s.attempt_failure_reason, ''), '')::text AS effective_error_class
    FROM calls c
    LEFT JOIN attempt_stats s
        ON s.installation_id = c.installation_id AND s.request_id = c.request_id
)
SELECT effective_error_class AS error_class, COUNT(*)::bigint AS calls
FROM enriched
WHERE NOT answered AND effective_error_class <> ''
GROUP BY 1
ORDER BY calls DESC, error_class ASC;

-- name: GetDebugCallsFailureReasonCounts :many
WITH calls AS (
    SELECT
        t.installation_id,
        t.request_id,
        t.inference_purpose
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND (@provider::text = '' OR COALESCE(t.decision_provider, '') = @provider::text)
      AND (@model::text = '' OR COALESCE(t.decision_model, '') = @model::text)
),
failed_attempts AS (
    SELECT
        COALESCE(NULLIF(a.failure_reason, ''), NULLIF(a.error_class, ''), 'unknown')::text AS failure_reason
    FROM router.model_router_inference_attempts a
    JOIN calls c
        ON c.installation_id = a.installation_id
        AND c.request_id = a.request_id
        AND (c.inference_purpose IS NULL OR a.purpose = c.inference_purpose)
    WHERE a.outcome = 'failed'
)
SELECT failure_reason, COUNT(*)::bigint AS calls
FROM failed_attempts
GROUP BY 1
ORDER BY calls DESC, failure_reason ASC;

-- name: GetDebugCalls :many
WITH calls AS (
    SELECT
        t.timestamp,
        t.installation_id,
        t.request_id,
        t.inference_purpose,
        COALESCE(t.session_id, '')::text AS session_id,
        COALESCE(t.client_app, '')::text AS surface,
        COALESCE(NULLIF(t.inference_purpose, ''), NULLIF(t.turn_type, ''), t.span_type, '')::text AS endpoint,
        COALESCE(t.requested_model, '')::text AS requested_model,
        COALESCE(t.turn_type, '')::text AS turn_type,
        COALESCE(t.strategy, '')::text AS strategy,
        COALESCE(t.decision_reason, '')::text AS decision_reason,
        COALESCE(t.classifier_predicted_label, '')::text AS predicted_label,
        COALESCE(t.pin_tier, '')::text AS pin_tier,
        COALESCE(NULLIF(t.plan_model, ''), t.decision_model, '')::text AS planned_model,
        COALESCE(NULLIF(t.plan_provider, ''), t.decision_provider, '')::text AS planned_provider,
        COALESCE(t.decision_model, '')::text AS decision_model,
        COALESCE(t.decision_provider, '')::text AS decision_provider,
        COALESCE(t.upstream_status_code, 0)::int AS upstream_status_code,
        COALESCE(t.error_class, '')::text AS error_class,
        COALESCE(t.failure_owner, '')::text AS failure_owner,
        COALESCE(t.stop_reason, '')::text AS stop_reason,
        COALESCE(t.upstream_finish_reason, '')::text AS upstream_finish_reason,
        COALESCE(t.failover_used, FALSE) AS failover_used,
        COALESCE(t.total_latency_ms, 0)::bigint AS latency_ms,
        COALESCE(t.input_tokens, 0)::bigint AS input_tokens,
        COALESCE(t.output_tokens, 0)::bigint AS output_tokens,
        (COALESCE(t.upstream_status_code, 0) >= 200
            AND COALESCE(t.upstream_status_code, 0) < 300
            AND COALESCE(t.error_class, '') = '') AS answered
    FROM router.model_router_request_telemetry t
    WHERE t.span_type = 'router.upstream'
      AND (@all_installations::boolean OR t.installation_id = @installation_id::uuid)
      AND t.timestamp >= @from_time::timestamptz
      AND t.timestamp < @to_time::timestamptz
      AND (@provider::text = '' OR COALESCE(t.decision_provider, '') = @provider::text)
      AND (@model::text = '' OR COALESCE(t.decision_model, '') = @model::text)
),
attempt_stats AS (
    SELECT
        a.installation_id,
        a.request_id,
        COUNT(*)::int AS attempt_count,
        MIN(a.attempt_index) FILTER (WHERE a.outcome = 'failed') AS first_failed_index,
        MIN(a.attempt_index) FILTER (WHERE a.outcome = 'served') AS first_served_index,
        (ARRAY_AGG(a.model ORDER BY a.attempt_index DESC) FILTER (WHERE a.outcome = 'served'))[1] AS served_model,
        (ARRAY_AGG(a.provider ORDER BY a.attempt_index DESC) FILTER (WHERE a.outcome = 'served'))[1] AS served_provider,
        (ARRAY_AGG(COALESCE(a.error_class, '') ORDER BY a.attempt_index DESC) FILTER (WHERE a.outcome = 'failed'))[1] AS attempt_error_class,
        (ARRAY_AGG(COALESCE(a.failure_reason, '') ORDER BY a.attempt_index DESC) FILTER (WHERE a.outcome = 'failed'))[1] AS attempt_failure_reason,
        (ARRAY_AGG(a.upstream_status_code ORDER BY a.attempt_index DESC) FILTER (WHERE a.outcome = 'failed'))[1] AS attempt_status_code,
        jsonb_agg(jsonb_build_object(
            'attempt_index', a.attempt_index,
            'model', a.model,
            'provider', a.provider,
            'outcome', a.outcome,
            'error_class', COALESCE(a.error_class, ''),
            'failure_reason', COALESCE(a.failure_reason, ''),
            'status_code', COALESCE(a.upstream_status_code, 0),
            'latency_ms', COALESCE(a.latency_ms, 0)
        ) ORDER BY a.attempt_index) AS attempts
    FROM router.model_router_inference_attempts a
    JOIN calls c
        ON c.installation_id = a.installation_id
        AND c.request_id = a.request_id
        AND (c.inference_purpose IS NULL OR a.purpose = c.inference_purpose)
    GROUP BY a.installation_id, a.request_id
),
enriched AS (
    SELECT
        c.*,
        COALESCE(s.attempt_count, 0)::int AS attempt_count,
        COALESCE(s.served_model, c.decision_model)::text AS served_model,
        COALESCE(s.served_provider, c.decision_provider)::text AS served_provider,
        (c.answered AND (c.failover_used
            OR (s.first_failed_index IS NOT NULL
                AND s.first_served_index IS NOT NULL
                AND s.first_failed_index < s.first_served_index))) AS rescued,
        COALESCE(NULLIF(c.error_class, ''), NULLIF(s.attempt_error_class, ''), NULLIF(s.attempt_failure_reason, ''), '')::text AS effective_error_class,
        COALESCE(NULLIF(s.attempt_failure_reason, ''), NULLIF(s.attempt_error_class, ''), '')::text AS effective_failure_reason,
        COALESCE(s.attempt_status_code, c.upstream_status_code)::int AS effective_status_code,
        COALESCE(s.attempts, '[]'::jsonb)::jsonb AS attempts
    FROM calls c
    LEFT JOIN attempt_stats s
        ON s.installation_id = c.installation_id AND s.request_id = c.request_id
)
SELECT
    e.timestamp,
    e.request_id,
    e.session_id,
    e.surface,
    e.endpoint,
    e.requested_model,
    e.turn_type,
    e.strategy,
    e.decision_reason,
    e.predicted_label,
    e.pin_tier,
    e.planned_model,
    e.planned_provider,
    e.served_model,
    e.served_provider,
    e.attempt_count,
    e.rescued,
    e.answered,
    e.effective_status_code AS status_code,
    e.effective_error_class AS error_class,
    e.effective_failure_reason AS failure_reason,
    e.failure_owner,
    e.stop_reason,
    e.upstream_finish_reason,
    e.attempts,
    e.latency_ms,
    e.input_tokens,
    e.output_tokens
FROM enriched e
WHERE (@status::text = 'all'
    OR (@status::text = 'answered' AND e.answered)
    OR (@status::text = 'rescued' AND e.rescued)
    OR (@status::text = 'failed' AND NOT e.answered))
ORDER BY e.timestamp DESC, e.request_id DESC
LIMIT @row_limit::int;