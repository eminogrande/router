package paymentedge

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
)

// Use a disposable migrated database. Even the operator DDL is rolled back.
func TestFreeSponsorPostgres(t *testing.T) {
	dsn := os.Getenv("ROUTER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated test database")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close(ctx)) }()
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback(ctx)) }()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.Exec(ctx, query, args...)
		require.NoError(t, err)
	}
	sponsor, paid := auth.HashAPIKeySHA256("rk_synthetic_sponsor"), auth.HashAPIKeySHA256("rk_synthetic_paid")
	check := func() FreeChatSponsorReport {
		t.Helper()
		report, err := CheckFreeChatSponsor(ctx, tx, sponsor, paid, freeTestModel)
		require.NoError(t, err)
		return report
	}
	require.False(t, check().SchemaReady)
	ddl, err := os.ReadFile("../../deploy/nuri/sponsor.sql")
	require.NoError(t, err)
	exec(string(ddl))
	require.True(t, check().SchemaReady)
	for _, hash := range []string{sponsor, paid} {
		exec(`WITH i AS (
  INSERT INTO router.model_router_installations (external_id, name, allowed_models, flag_overrides)
  VALUES (gen_random_uuid()::text, 'test', ARRAY[$1::text], '{"allowed_models_header":true}') RETURNING id, external_id
) INSERT INTO router.model_router_api_keys (installation_id, external_id, key_hash, key_prefix, key_suffix, scope)
  SELECT id, external_id, $2, 'rk_synth', 'test', 'routing' FROM i`, freeTestModel, hash)
	}
	reserve := func() bool { return reserveFreeChat(ctx, tx, sponsor, paid, freeTestModel) }
	require.False(t, reserve())
	exec(`INSERT INTO router.free_chat_sponsors (installation_id, key_hash, model, lifetime_usd_micros, max_request_usd_micros)
SELECT installation_id, key_hash, $2, 1000000, 500000 FROM router.model_router_api_keys WHERE key_hash = $1`, sponsor, freeTestModel)
	require.False(t, reserve())
	require.False(t, check().Enabled)
	exec(`UPDATE router.free_chat_sponsors SET enabled = true`)
	require.True(t, check().Ready)
	require.False(t, reserveFreeChat(ctx, tx, paid, sponsor, freeTestModel))
	require.False(t, reserveFreeChat(ctx, tx, sponsor, sponsor, freeTestModel))
	require.False(t, reserveFreeChat(ctx, tx, sponsor, paid, "other/model"))
	denied := func(change string, args ...any) {
		t.Helper()
		exec(`SAVEPOINT invalid`)
		exec(change, args...)
		require.False(t, check().Ready, change)
		require.False(t, reserve(), change)
		exec(`ROLLBACK TO invalid`)
	}
	denied(`UPDATE router.free_chat_sponsors SET key_hash = repeat('0', 64)`)
	denied(`UPDATE router.model_router_api_keys SET scope = 'analytics_read' WHERE key_hash = $1`, sponsor)
	denied(`UPDATE router.model_router_api_keys SET deleted_at = now() WHERE key_hash = $1`, sponsor)
	denied(`UPDATE router.model_router_api_keys SET deleted_at = now() WHERE key_hash = $1`, paid)
	denied(`UPDATE router.model_router_api_keys SET installation_id = (SELECT installation_id FROM router.free_chat_sponsors) WHERE key_hash = $1`, paid)
	const sponsorOnly = ` WHERE id = (SELECT installation_id FROM router.free_chat_sponsors)`
	denied(`UPDATE router.model_router_installations SET deleted_at = now()` + sponsorOnly)
	denied(`UPDATE router.model_router_installations SET allowed_models = allowed_models || ARRAY['other/model']` + sponsorOnly)
	denied(`UPDATE router.model_router_installations SET flag_overrides = '{"allowed_models_header":"true"}'` + sponsorOnly)
	exec("SAVEPOINT auto_sponsor")
	exec("UPDATE router.free_chat_sponsors SET model='auto'")
	const setup = "UPDATE router.model_router_installations SET allowed_models=$1,subscription_routing_disabled=true,policy_header_overrides_enabled=true" + sponsorOnly
	models := freeChatModels("auto")
	exec(setup, models[:1])
	require.False(t, reserveFreeChat(ctx, tx, sponsor, paid, "auto"))
	exec(setup, append(models, "other/model"))
	require.False(t, reserveFreeChat(ctx, tx, sponsor, paid, "auto"))
	exec(setup, models)
	report, err := CheckFreeChatSponsor(ctx, tx, sponsor, paid, "auto")
	require.NoError(t, err)
	require.True(t, report.Ready)
	require.True(t, reserveFreeChat(ctx, tx, sponsor, paid, "auto"))
	exec("UPDATE router.model_router_installations SET subscription_routing_disabled=false" + sponsorOnly)
	require.False(t, reserveFreeChat(ctx, tx, sponsor, paid, "auto"))
	exec("ROLLBACK TO auto_sponsor")
	require.True(t, reserve())
	require.True(t, check().Ready)
	require.True(t, reserve())
	require.False(t, check().Ready)
	require.False(t, check().RemainingCap)
	require.False(t, reserve())
	var reserved int64
	require.NoError(t, tx.QueryRow(ctx, `SELECT reserved_usd_micros FROM router.free_chat_sponsors`).Scan(&reserved))
	require.Equal(t, int64(1000000), reserved)
}
