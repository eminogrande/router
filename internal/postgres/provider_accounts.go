package postgres

import (
	"context"
	"time"

	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/jackc/pgx/v5/pgtype"
)

const providerAccountsQueryTimeout = 8 * time.Second

var _ turnrecord.ProviderAccountsRepository = (*TelemetryRepo)(nil)

func (r *TelemetryRepo) GetTelemetryProviderUsageAll(ctx context.Context, from, to time.Time) ([]turnrecord.ProviderUsage, error) {
	rows, err := dbbudget.QueriesWithTimeout(r.tx, providerAccountsQueryTimeout).GetTelemetryProviderUsageAll(ctx, sqlc.GetTelemetryProviderUsageAllParams{
		FromTime: pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:   pgtype.Timestamptz{Time: to, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row sqlc.GetTelemetryProviderUsageAllRow) turnrecord.ProviderUsage {
		return turnrecord.ProviderUsage{
			Provider:           row.Provider,
			SubscriptionServed: row.SubscriptionServed,
			Requests:           row.RequestCount,
			Tokens:             row.TotalTokens,
			EstimatedCostUSD:   microsToUSD(row.ActualCostUsd),
		}
	}), nil
}

func (r *TelemetryRepo) GetTelemetryProviderRecentTurnsAll(ctx context.Context, from, to time.Time, limit int32) ([]turnrecord.ProviderRecentTurn, error) {
	rows, err := dbbudget.QueriesWithTimeout(r.tx, providerAccountsQueryTimeout).GetTelemetryProviderRecentTurnsAll(ctx, sqlc.GetTelemetryProviderRecentTurnsAllParams{
		FromTime: pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:   pgtype.Timestamptz{Time: to, Valid: true},
		RowLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row sqlc.GetTelemetryProviderRecentTurnsAllRow) turnrecord.ProviderRecentTurn {
		return turnrecord.ProviderRecentTurn{
			Timestamp:      row.Timestamp.Time,
			RequestID:      row.RequestID,
			RequestedModel: row.RequestedModel,
			Model:          row.Model,
			Provider:       row.Provider,
		}
	}), nil
}
