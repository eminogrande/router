package postgres_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// Deployment-key turns have a NULL credential_source. SQL NULL must not leak
// into the dashboard's non-nullable subscription flag: it is not a
// subscription-served turn.
func TestTelemetryDashboardQueriesTreatNullCredentialSourceAsAPI(t *testing.T) {
	ctx := context.Background()
	repo, installation := seedGranularityTelemetry(t)

	facts, err := repo.GetTelemetryDashboardFacts(ctx, installation.String(), granularityFrom, granularityTo, "day")
	require.NoError(t, err)
	require.NotEmpty(t, facts)
	for _, fact := range facts {
		require.False(t, fact.SubscriptionServed)
	}

	individualFacts, err := repo.GetTelemetryDashboardIndividualFacts(ctx, installation.String(), granularityFrom, granularityTo, "day")
	require.NoError(t, err)
	require.NotEmpty(t, individualFacts)
	for _, fact := range individualFacts {
		require.False(t, fact.SubscriptionServed)
	}

	drillDown, err := repo.GetTelemetryDashboardDrillDown(ctx, installation.String(), granularityFrom, granularityTo)
	require.NoError(t, err)
	require.NotEmpty(t, drillDown)
	for _, row := range drillDown {
		require.False(t, row.SubscriptionServed)
	}
}
