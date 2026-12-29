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

func dashboardInstallationFilter(installationID string) (pgtype.UUID, error) {
	if installationID == "" {
		return pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(installationID)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: id, Valid: true}, nil
}
func (r *TelemetryRepo) GetTelemetryDashboardFacts(ctx context.Context, installationID string, from, to time.Time, granularity string) ([]turnrecord.TelemetryDashboardFact, error) {
	installation, err := dashboardInstallationFilter(installationID)
	if err != nil {
		return nil, err
	}
	rows, err := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout).GetTelemetryDashboardFacts(ctx, sqlc.GetTelemetryDashboardFactsParams{
		Granularity:    granularity,
		FromTime:       pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:         pgtype.Timestamptz{Time: to, Valid: true},
		InstallationID: installation,
	})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row sqlc.GetTelemetryDashboardFactsRow) turnrecord.TelemetryDashboardFact {
		return turnrecord.TelemetryDashboardFact{
			Bucket:                 row.Bucket.Time,
			DecisionModel:          row.DecisionModel,
			SubscriptionServed:     row.SubscriptionServed,
			DecisionType:           row.DecisionType,
			ComparisonRoutingModel: row.ComparisonRoutingModel,
			RequestCount:           row.RequestCount,
			InputTokens:            row.InputTokens,
			OutputTokens:           row.OutputTokens,
			CacheCreationTokens:    row.CacheCreationTokens,
			CacheReadTokens:        row.CacheReadTokens,
			ActualCostUSD:          microsToUSD(row.ActualCostUsd),
		}
	}), nil
}
func (r *TelemetryRepo) GetTelemetryDashboardActiveUsers(ctx context.Context, installationID string, from, to time.Time, granularity string) ([]turnrecord.TelemetryActiveUsers, error) {
	installation, err := dashboardInstallationFilter(installationID)
	if err != nil {
		return nil, err
	}
	rows, err := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout).GetTelemetryDashboardActiveUsers(ctx, sqlc.GetTelemetryDashboardActiveUsersParams{
		Granularity:    granularity,
		FromTime:       pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:         pgtype.Timestamptz{Time: to, Valid: true},
		InstallationID: installation,
	})
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row sqlc.GetTelemetryDashboardActiveUsersRow) turnrecord.TelemetryActiveUsers {
		return turnrecord.TelemetryActiveUsers{Bucket: row.Bucket.Time, Linked: row.Linked, UserCount: row.UserCount}
	}), nil
}
func (r *TelemetryRepo) GetTelemetryDashboardPeople(ctx context.Context, installationID string) ([]turnrecord.TelemetryPerson, error) {
	installation, err := dashboardInstallationFilter(installationID)
	if err != nil {
		return nil, err
	}
	rows, err := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout).GetTelemetryDashboardPeople(ctx, installation)
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(row sqlc.GetTelemetryDashboardPeopleRow) turnrecord.TelemetryPerson {
		person := turnrecord.TelemetryPerson{ID: row.PersonID, Linked: row.Linked, DisplayName: row.DisplayName, Email: row.Email}
		if row.LastRequestAt.Valid {
			last := row.LastRequestAt.Time
			person.LastRequestAt = &last
		}
		return person
	}), nil
}
