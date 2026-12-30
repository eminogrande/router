package postgres

import (
	"context"
	"errors"
	"time"

	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	undefinedTableCode  = "42P01"
	undefinedColumnCode = "42703"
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
	people := mapRows(rows, func(row sqlc.GetTelemetryDashboardPeopleRow) turnrecord.TelemetryPerson {
		return telemetryPerson(row.PersonID, row.Linked, row.DisplayName, row.Email, row.LastRequestAt)
	})
	payers, err := r.paidWalletPeople(ctx, installation)
	if err != nil {
		return nil, err
	}
	return append(people, mapRows(payers, func(row sqlc.GetTelemetryDashboardPaidWalletPeopleRow) turnrecord.TelemetryPerson {
		return telemetryPerson(row.PersonID, row.Linked, row.DisplayName, row.Email, row.LastRequestAt)
	})...), nil
}

func telemetryPerson(id string, linked bool, displayName, email string, last pgtype.Timestamptz) turnrecord.TelemetryPerson {
	person := turnrecord.TelemetryPerson{ID: id, Linked: linked, DisplayName: displayName, Email: email}
	if last.Valid {
		at := last.Time
		person.LastRequestAt = &at
	}
	return person
}

func (r *TelemetryRepo) paidWalletPeople(ctx context.Context, installation pgtype.UUID) ([]sqlc.GetTelemetryDashboardPaidWalletPeopleRow, error) {
	usable, err := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout).HasX402PayerSchema(ctx)
	if err != nil {
		return nil, err
	}
	if !usable {
		return nil, nil
	}
	payers, err := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout).GetTelemetryDashboardPaidWalletPeople(ctx, installation)
	if payerSchemaVanished(err) {
		return nil, nil
	}
	return payers, err
}

func payerSchemaVanished(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == undefinedTableCode || pgErr.Code == undefinedColumnCode
}
