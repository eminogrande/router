package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"weave-os/router/internal/inference"
	"weave-os/router/internal/postgres"
	"weave-os/router/internal/telemetry"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Database-backed proof for the Health served-by-provider read (#412, #579).
// The sqlc string tests pin the query text; this pins that the query, run
// through the same adapter the Health handler uses against a real PostgreSQL,
// attributes each answered user-facing request once to the provider that
// served it, reconciles with the user-request outcome counts, and completes
// inside the dashboard budget while the attempts table holds retained
// production-sized history outside the window.
//
// Gated on ROUTER_TEST_DATABASE_URL like the other database-backed tests here.

func insertHealthAttemptsFixture(t *testing.T, pool *pgxpool.Pool, repo *postgres.TelemetryRepo, install uuid.UUID, from time.Time) {
	t.Helper()
	attempt := func(req, idx int, op, prov string, outcome inference.AttemptOutcome, failure string) telemetry.InsertInferenceAttemptParams {
		purpose := inference.PurposeAnthropicMessages
		if op == "op-title" {
			purpose = inference.PurposeTitleGeneration
		}
		return telemetry.InsertInferenceAttemptParams{
			InstallationID: install.String(),
			Event: inference.AttemptEvent{
				RequestID:     fmt.Sprintf("health-%s-%d", install.String()[:8], req),
				OperationID:   op,
				AttemptIndex:  idx,
				Target:        inference.Target{CatalogID: "model-x", Provider: prov, BindingIndex: idx},
				Outcome:       outcome,
				FailureReason: failure,
				Latency:       100 * time.Millisecond,
				Usage:         inference.Usage{Known: true},
				Provenance:    inference.Provenance{Purpose: purpose, PolicyID: "policy-x", RegistryRevision: "reg-1", PolicyRevision: "pol-1"},
			},
		}
	}
	var params []telemetry.InsertInferenceAttemptParams
	for req := 0; req < 240; req++ {
		params = append(params, attempt(req, 0, "op-main", "provider-a", inference.AttemptOutcomeServed, ""))
		if req%12 == 0 {
			// Rescue: attempt 0 failed, attempt 1 served on another provider.
			params[len(params)-1].Event.Outcome = inference.AttemptOutcomeFailed
			params[len(params)-1].Event.FailureReason = "transport"
			params = append(params, attempt(req, 1, "op-main", "provider-b", inference.AttemptOutcomeServed, ""))
		}
		if req%10 == 0 {
			params = append(params, attempt(req, 0, "op-title", "provider-c", inference.AttemptOutcomeServed, ""))
		}
	}
	// A request whose only served operation is ancillary never attributes.
	params = append(params, attempt(999, 0, "op-title", "provider-c", inference.AttemptOutcomeServed, ""))
	params = append(params, attempt(999, 0, "op-main", "provider-a", inference.AttemptOutcomeFailed, "prepare"))

	// Rows outside the window are not counted: a served request before `from`.
	old := attempt(1000, 0, "op-main", "provider-a", inference.AttemptOutcomeServed, "")
	old.Event.RequestID = fmt.Sprintf("health-old-%s", install.String()[:8])
	params = append(params, old)

	for _, p := range params {
		require.NoError(t, repo.InsertInferenceAttempt(context.Background(), p))
	}
	// created_at defaults to now(); move the old request before the window.
	_, err := pool.Exec(context.Background(),
		"UPDATE router.model_router_inference_attempts SET created_at = $2 WHERE installation_id = $1 AND request_id = $3",
		install, from.Add(-time.Hour), old.Event.RequestID)
	require.NoError(t, err)
}

func TestServingOutcomesAttributionAgainstPostgres(t *testing.T) {
	pool := testPool(t)
	install := uuid.New()
	_, err := pool.Exec(context.Background(),
		"INSERT INTO router.model_router_installations (id, external_id, name) VALUES ($1, $2, $2) ON CONFLICT (id) DO NOTHING",
		install, install.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM router.model_router_inference_attempts WHERE installation_id = $1", install)
		_, _ = pool.Exec(context.Background(), "DELETE FROM router.model_router_installations WHERE id = $1", install)
	})

	repo := postgres.NewTelemetryRepo(pool)
	from := time.Now().Add(-24 * time.Hour)
	insertHealthAttemptsFixture(t, pool, repo, install, from)

	to := time.Now().Add(time.Hour)
	started := time.Now()
	out, err := repo.ServingOutcomes(context.Background(), install.String(), from, to)
	elapsed := time.Since(started)
	require.NoError(t, err)

	// 240 requests + the failed-only request 999: 240 answered, 1 unanswered.
	assert.EqualValues(t, 240, out.UserRequests.Answered, "answered user requests")
	assert.EqualValues(t, 1, out.Unanswered)
	assert.EqualValues(t, 20, out.UserRequests.Rescued, "one rescue per 12 requests")

	var attributed int64
	for _, p := range out.ServedProviders {
		attributed += p.Requests
	}
	assert.Equal(t, out.UserRequests.Answered, attributed, "served attribution reconciles with answered")
	byProvider := map[string]int64{}
	for _, p := range out.ServedProviders {
		byProvider[p.Provider] = p.Requests
	}
	assert.EqualValues(t, 220, byProvider["provider-a"], "rescue counts against the provider that served")
	assert.EqualValues(t, 20, byProvider["provider-b"])
	assert.Zero(t, byProvider["provider-c"], "ancillary operations never attribute a request")
	require.Len(t, out.ServedProviders, 2)
	assert.Equal(t, "provider-a", out.ServedProviders[0].Provider, "most served first")
	assert.Equal(t, "provider-b", out.ServedProviders[1].Provider)

	// The same read for all installations must fit the dashboard budget even
	// with retained history outside the window.
	started = time.Now()
	all, err := repo.ServingOutcomes(context.Background(), "", from, to)
	require.NoError(t, err)
	allElapsed := time.Since(started)
	t.Logf("serving outcomes: installation read %s, all-installations read %s", elapsed, allElapsed)
	assert.Less(t, allElapsed, 8*time.Second, "all-installations read within the 8 s dashboard budget")
	assert.GreaterOrEqual(t, all.UserRequests.Answered, out.UserRequests.Answered)
}
