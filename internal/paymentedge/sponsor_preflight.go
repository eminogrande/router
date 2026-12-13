package paymentedge

import (
	"context"
	"errors"

	"weave-os/router/internal/router/catalog"
)

var errFreeChatSponsorPreflight = errors.New("sponsor preflight database check failed")

type FreeChatSponsorReport struct {
	Ready                bool `json:"ready"`
	SchemaReady          bool `json:"schema_ready"`
	Enabled              bool `json:"enabled"`
	UniqueEligibleKey    bool `json:"unique_eligible_key"`
	DistinctInstallation bool `json:"distinct_installation"`
	AllowedModel         bool `json:"allowed_model"`
	RemainingCap         bool `json:"remaining_cap"`
}

const freeChatSponsorSchemaQuery = `
SELECT count(*) = 17
FROM information_schema.columns
WHERE table_schema = 'router'
  AND (table_name, column_name) IN (
    ('free_chat_sponsors', 'installation_id'),
    ('free_chat_sponsors', 'key_hash'),
    ('free_chat_sponsors', 'model'),
    ('free_chat_sponsors', 'enabled'),
    ('free_chat_sponsors', 'lifetime_usd_micros'),
    ('free_chat_sponsors', 'max_request_usd_micros'),
    ('free_chat_sponsors', 'reserved_usd_micros'),
    ('model_router_api_keys', 'id'),
    ('model_router_api_keys', 'installation_id'),
    ('model_router_api_keys', 'key_hash'),
    ('model_router_api_keys', 'scope'),
    ('model_router_api_keys', 'deleted_at'),
    ('model_router_api_keys', 'credential_subject_id'),
    ('model_router_installations', 'id'),
    ('model_router_installations', 'deleted_at'),
    ('model_router_installations', 'allowed_models'),
    ('model_router_installations', 'flag_overrides')
  )`

const freeChatSponsorReadinessQuery = `
WITH eligible AS (
  SELECT b.installation_id FROM router.free_chat_sponsors AS b
  WHERE EXISTS (SELECT 1` + freeChatSponsorFromWhere + `)
), sponsor AS (
  SELECT b.enabled,
    (SELECT count(*)
     FROM router.model_router_api_keys AS k
     JOIN router.model_router_installations AS i ON i.id = k.installation_id
     WHERE b.installation_id = i.id AND k.key_hash = b.key_hash
       AND k.scope = 'routing' AND k.deleted_at IS NULL
       AND k.credential_subject_id IS NULL AND i.deleted_at IS NULL
       AND NOT EXISTS (SELECT 1 FROM router.model_router_api_keys AS other
                       WHERE other.installation_id = i.id AND other.deleted_at IS NULL AND other.id <> k.id)
    ) = 1 AS unique_eligible_key,
    EXISTS (SELECT 1
            FROM router.model_router_api_keys AS paid
            JOIN router.model_router_installations AS pi ON pi.id = paid.installation_id
            WHERE paid.installation_id <> b.installation_id
              AND paid.key_hash = $2 AND paid.scope = 'routing'
              AND paid.deleted_at IS NULL AND pi.deleted_at IS NULL
    ) AS distinct_installation,
    b.model = $3 AND EXISTS (SELECT 1
      FROM router.model_router_installations AS i
      WHERE i.id = b.installation_id AND i.deleted_at IS NULL
        AND i.allowed_models = ARRAY[$3::text]
        AND i.flag_overrides->'allowed_models_header' = 'true'::jsonb
    ) AS allowed_model,
    b.max_request_usd_micros > 0 AND b.reserved_usd_micros >= 0
      AND b.reserved_usd_micros <= b.lifetime_usd_micros - b.max_request_usd_micros AS remaining_cap
  FROM router.free_chat_sponsors AS b
  WHERE b.key_hash = $1
)
SELECT (SELECT count(*) FROM eligible) = 1,
  count(*) = 1 AND COALESCE(bool_and(enabled), false),
  count(*) = 1 AND COALESCE(bool_and(unique_eligible_key), false),
  count(*) = 1 AND COALESCE(bool_and(distinct_installation), false),
  count(*) = 1 AND COALESCE(bool_and(allowed_model), false),
  count(*) = 1 AND COALESCE(bool_and(remaining_cap), false)
FROM sponsor`

func CheckFreeChatSponsor(ctx context.Context, db PostgresDB, sponsorHash, paidHash, model string) (FreeChatSponsorReport, error) {
	var report FreeChatSponsorReport
	if db == nil {
		return report, errFreeChatSponsorPreflight
	}
	if err := db.QueryRow(ctx, freeChatSponsorSchemaQuery).Scan(&report.SchemaReady); err != nil {
		return FreeChatSponsorReport{}, errFreeChatSponsorPreflight
	}
	if !report.SchemaReady {
		return report, nil
	}
	var reservationMatch bool
	if err := db.QueryRow(ctx, freeChatSponsorReadinessQuery, sponsorHash, paidHash, model).Scan(
		&reservationMatch, &report.Enabled, &report.UniqueEligibleKey,
		&report.DistinctInstallation, &report.AllowedModel, &report.RemainingCap,
	); err != nil {
		return FreeChatSponsorReport{}, errFreeChatSponsorPreflight
	}
	entry, known := catalog.ByID(model)
	report.AllowedModel = report.AllowedModel && known && entry.ID == model && catalog.IsProviderQualifiedID(model)
	report.Ready = reservationMatch && report.SchemaReady && report.Enabled && report.UniqueEligibleKey &&
		report.DistinctInstallation && report.AllowedModel && report.RemainingCap
	return report, nil
}
