package postgres

import (
	"context"
	"time"

	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

var _ turnrecord.ServingOutcomeReader = (*TelemetryRepo)(nil)

func (r *TelemetryRepo) ServingOutcomes(ctx context.Context, installationID string, from, to time.Time) (turnrecord.ServingOutcomes, error) {
	q := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout)
	if installationID == "" {
		row, err := q.GetInferenceAttemptOutcomesAll(ctx, sqlc.GetInferenceAttemptOutcomesAllParams{
			FromTime: pgtype.Timestamptz{Time: from, Valid: true},
			ToTime:   pgtype.Timestamptz{Time: to, Valid: true},
		})
		return servingOutcomes(row.OperationCount, row.AnsweredCount, row.RescuedCount, row.UnansweredCount), err
	}
	id, err := uuid.Parse(installationID)
	if err != nil {
		return turnrecord.ServingOutcomes{}, err
	}
	row, err := q.GetInferenceAttemptOutcomes(ctx, sqlc.GetInferenceAttemptOutcomesParams{
		InstallationID: id,
		FromTime:       pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:         pgtype.Timestamptz{Time: to, Valid: true},
	})
	return servingOutcomes(row.OperationCount, row.AnsweredCount, row.RescuedCount, row.UnansweredCount), err
}

func servingOutcomes(operations, answered, rescued, unanswered int64) turnrecord.ServingOutcomes {
	return turnrecord.ServingOutcomes{Operations: operations, Answered: answered, Rescued: rescued, Unanswered: unanswered}
}
