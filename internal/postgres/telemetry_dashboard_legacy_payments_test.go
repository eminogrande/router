package postgres_test

import (
	"context"
	"testing"

	"weave-os/router/internal/postgres"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyX402PaymentsDDL is the payment journal's table before it added payer
// and paid_at. A router whose payment edge is disabled never runs that
// upgrade, so this shape outlives the journal that wrote it.
const legacyX402PaymentsDDL = `CREATE TABLE router.x402_payments (
	payment BYTEA PRIMARY KEY,
	idempotency BYTEA UNIQUE,
	binding BYTEA NOT NULL UNIQUE,
	request_id TEXT NOT NULL UNIQUE,
	started TIMESTAMPTZ NOT NULL DEFAULT now(),
	state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
	result BYTEA,
	receipt TEXT NOT NULL DEFAULT ''
)`

// Gated on ROUTER_TEST_DATABASE_URL (see flag_definitions_test.go).
func TestTelemetryDashboardPeopleListTheRosterOverALegacyX402PaymentsTable(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	createX402PaymentsTable(ctx, t, pool, legacyX402PaymentsDDL)
	fixture := seedX402Installations(ctx, t, pool)
	paidRequest := uuid.NewString()
	_, err := pool.Exec(ctx, "INSERT INTO router.x402_payments (payment, binding, request_id, state) VALUES ($1, $2, $3, 'paid')",
		[]byte("legacy-payment"), []byte("legacy-binding"), paidRequest)
	require.NoError(t, err)
	repo := postgres.NewTelemetryRepo(pool)
	require.NoError(t, repo.InsertRequestTelemetry(ctx, turnrecord.InsertTelemetryParams{
		InstallationID:   fixture.installation.String(),
		RouterUserID:     fixture.internalUser.String(),
		RequestID:        paidRequest,
		SpanType:         "router.upstream",
		TraceID:          uuid.NewString(),
		Timestamp:        fixture.paidAt,
		RequestedModel:   "model-a",
		DecisionModel:    "model-a",
		DecisionProvider: "anthropic",
	}))

	scoped, err := repo.GetTelemetryDashboardPeople(ctx, fixture.installation.String())
	require.NoError(t, err, "a legacy payment table has no payer column, and must not fail the people list")
	assert.Len(t, scoped, 1, "only the router key's user is known: %+v", scoped)
	assert.Equal(t, fixture.internalUser.String(), scoped[0].ID)

	all, err := repo.GetTelemetryDashboardPeople(ctx, "")
	require.NoError(t, err)
	assert.False(t, hasPerson(all, "0x5b411320a0a33c96aefd0bd77bff0af739269ffb"), "no wallet can be read from a table without a payer column")
	assert.True(t, hasPerson(all, fixture.internalUser.String()), "the roster stays intact")
}
