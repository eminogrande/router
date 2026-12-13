-- Provider attribution for the dashboard: every served turn is attributed to
-- the upstream attempt that actually served it, so a fallback away from the
-- decision provider is counted against the provider that ran the turn.
-- name: GetTelemetryProviderUsageAll :many
SELECT
    COALESCE(served.provider, t.decision_provider, '')::varchar AS provider,
    (t.subscription_account_id IS NOT NULL)::boolean AS subscription_served,
    COUNT(*)::bigint AS request_count,
    COALESCE(SUM(COALESCE(t.input_tokens, 0) + COALESCE(t.output_tokens, 0)), 0)::bigint AS total_tokens,
    COALESCE(SUM(COALESCE(t.actual_input_cost_usd, 0) + COALESCE(t.actual_output_cost_usd, 0)), 0)::bigint AS actual_cost_usd
FROM router.model_router_request_telemetry t
LEFT JOIN LATERAL (
    SELECT a.provider
    FROM router.model_router_inference_attempts a
    WHERE a.installation_id = t.installation_id
      AND a.request_id = t.request_id
      AND a.outcome = 'served'
    ORDER BY a.attempt_index DESC
    LIMIT 1
) served ON TRUE
WHERE t.span_type = 'router.upstream'
  AND t.timestamp >= @from_time::timestamptz
  AND t.timestamp < @to_time::timestamptz
GROUP BY 1, 2;

-- Recent served turns with the model and the provider that actually served
-- them, newest first.
-- name: GetTelemetryProviderRecentTurnsAll :many
SELECT
    t.timestamp::timestamptz AS timestamp,
    t.request_id::varchar AS request_id,
    COALESCE(t.requested_model, '')::varchar AS requested_model,
    COALESCE(served.model, t.decision_model, '')::varchar AS model,
    COALESCE(served.provider, t.decision_provider, '')::varchar AS provider
FROM router.model_router_request_telemetry t
LEFT JOIN LATERAL (
    SELECT a.provider, a.model
    FROM router.model_router_inference_attempts a
    WHERE a.installation_id = t.installation_id
      AND a.request_id = t.request_id
      AND a.outcome = 'served'
    ORDER BY a.attempt_index DESC
    LIMIT 1
) served ON TRUE
WHERE t.span_type = 'router.upstream'
  AND t.timestamp >= @from_time::timestamptz
  AND t.timestamp < @to_time::timestamptz
ORDER BY t.timestamp DESC
LIMIT @row_limit::int;
