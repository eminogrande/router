package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"weave-os/router/internal/postgres"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The dashboard aggregations scan the whole telemetry window, so they must outlive
// the proxy's default per-operation budget, which also covers the pool wait, while
// staying inside the admin request timeout that would otherwise cancel them first.
const (
	proxyDefaultOperationBudget = 1500 * time.Millisecond
	adminRequestTimeout         = 10 * time.Second
)

// deadlineRecorder stands in for the pool: it records the budget a query ran
// with and fails the query, which is all the repo needs to hand the error back.
type deadlineRecorder struct {
	budget time.Duration
	err    error
}

func (r *deadlineRecorder) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, r.err
}

func (r *deadlineRecorder) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	r.record(ctx)
	return nil, r.err
}

func (r *deadlineRecorder) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	r.record(ctx)
	return failedRow{err: r.err}
}

func (r *deadlineRecorder) record(ctx context.Context) {
	if deadline, ok := ctx.Deadline(); ok {
		r.budget = time.Until(deadline)
	}
}

type failedRow struct {
	err error
}

func (row failedRow) Scan(...any) error {
	return row.err
}

func TestTelemetryDashboardQueriesRunOnTheDashboardBudget(t *testing.T) {
	queries := map[string]func(ctx context.Context, repo *postgres.TelemetryRepo) error{
		"facts": func(ctx context.Context, repo *postgres.TelemetryRepo) error {
			_, err := repo.GetTelemetryDashboardFacts(ctx, "", granularityFrom, granularityTo, "day")
			return err
		},
		"active users": func(ctx context.Context, repo *postgres.TelemetryRepo) error {
			_, err := repo.GetTelemetryDashboardActiveUsers(ctx, "", granularityFrom, granularityTo, "day")
			return err
		},
		"people": func(ctx context.Context, repo *postgres.TelemetryRepo) error {
			_, err := repo.GetTelemetryDashboardPeople(ctx, "")
			return err
		},
		"drill-down": func(ctx context.Context, repo *postgres.TelemetryRepo) error {
			_, err := repo.GetTelemetryDashboardDrillDown(ctx, "", granularityFrom, granularityTo)
			return err
		},
		"individual facts": func(ctx context.Context, repo *postgres.TelemetryRepo) error {
			_, err := repo.GetTelemetryDashboardIndividualFacts(ctx, "", granularityFrom, granularityTo, "day")
			return err
		},
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			stop := errors.New("stop after recording the deadline")
			db := &deadlineRecorder{err: stop}
			repo := postgres.NewTelemetryRepo(db)

			err := query(context.Background(), repo)

			require.ErrorIs(t, err, stop)
			assert.Greater(t, db.budget, proxyDefaultOperationBudget, "the aggregation must outlive the proxy default budget")
			assert.LessOrEqual(t, db.budget, adminRequestTimeout, "the admin request timeout would cancel the query first")
		})
	}
}

// The budget caps the query; it never lengthens a caller's own deadline.
func TestTelemetryDashboardBudgetKeepsTheCallerDeadline(t *testing.T) {
	stop := errors.New("stop after recording the deadline")
	db := &deadlineRecorder{err: stop}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := postgres.NewTelemetryRepo(db).GetTelemetryDashboardFacts(ctx, "", granularityFrom, granularityTo, "day")

	require.ErrorIs(t, err, stop)
	assert.LessOrEqual(t, db.budget, 50*time.Millisecond)
}
