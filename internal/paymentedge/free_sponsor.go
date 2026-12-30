package paymentedge

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/catalog"
)

var freeChatDBErrors, freeChatNoMatch atomic.Uint64

func presentsSponsor(r *http.Request, key string) bool {
	for _, header := range []string{auth.RouterKeyHeader, "Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		for _, value := range r.Header.Values(header) {
			_, credential := authorizationParts(value)
			if strings.TrimSpace(value) == key || credential == key {
				return true
			}
		}
	}
	if r.URL.RawQuery != "" {
		query := r.URL.Query()
		if slices.Contains(query["key"], key) || slices.Contains(query["api_key"], key) {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/"+requestcontext.ClientAppAntigravity+"/k/"); ok {
		token, _, _ := strings.Cut(rest, "/")
		return strings.TrimSpace(token) == key
	}
	return false
}

func freeChatModels(model string) []string {
	ids := catalog.CodeFastSponsorModels()
	if model == "auto" {
		return ids
	}
	if slices.Contains(ids, model) {
		return []string{model}
	}
	return nil
}

const freeChatSponsorFromWhere = `
FROM router.model_router_api_keys AS k
JOIN router.model_router_installations AS i ON i.id = k.installation_id
JOIN router.model_router_api_keys AS paid ON paid.installation_id <> i.id
JOIN router.model_router_installations AS pi ON pi.id = paid.installation_id
WHERE b.enabled AND b.installation_id = i.id AND b.key_hash = $1 AND b.model = $3
  AND k.key_hash = b.key_hash AND k.scope = 'routing' AND k.deleted_at IS NULL
  AND k.credential_subject_id IS NULL AND i.deleted_at IS NULL
  AND paid.key_hash = $2 AND paid.scope = 'routing' AND paid.deleted_at IS NULL AND pi.deleted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM router.model_router_api_keys AS other
                  WHERE other.installation_id = i.id AND other.deleted_at IS NULL AND other.id <> k.id)
  AND cardinality($4::text[]) > 0
  AND cardinality(i.allowed_models) = cardinality($4::text[])
  AND i.allowed_models @> $4::text[] AND i.allowed_models <@ $4::text[]
  AND ($3 <> 'auto' OR (i.subscription_routing_disabled AND i.policy_header_overrides_enabled))
  AND i.flag_overrides->'allowed_models_header' = 'true'::jsonb
  AND b.max_request_usd_micros > 0 AND b.reserved_usd_micros >= 0
  AND b.reserved_usd_micros <= b.lifetime_usd_micros - b.max_request_usd_micros`

const freeChatReservationQuery = `
UPDATE router.free_chat_sponsors AS b
SET reserved_usd_micros = b.reserved_usd_micros + b.max_request_usd_micros` + freeChatSponsorFromWhere

func reserveFreeChat(ctx context.Context, db PostgresDB, sponsorHash, paidHash, model string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tag, err := db.Exec(ctx, freeChatReservationQuery, sponsorHash, paidHash, model, freeChatModels(model))
	if err == nil && tag.RowsAffected() == 1 {
		return true
	}
	reason, counter := "no_matching_reservation", &freeChatNoMatch
	if err != nil {
		reason, counter = "database_error", &freeChatDBErrors
	}
	observability.FromContext(ctx).Warn("Free chat reservation denied", "reason", reason, "count", counter.Add(1))
	return false
}
