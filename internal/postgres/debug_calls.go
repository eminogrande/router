package postgres

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"
)

var _ turnrecord.DebugCallsReader = (*TelemetryRepo)(nil)

func (r *TelemetryRepo) DebugCalls(ctx context.Context, q turnrecord.DebugCallsQuery) (turnrecord.DebugCallsResult, error) {
	aggregate, list, err := debugCallsParams(q)
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	queries := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout)
	totals, err := queries.GetDebugCallsSummaryTotals(ctx, aggregate)
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	modelRows, err := queries.GetDebugCallsModelDistribution(ctx, sqlc.GetDebugCallsModelDistributionParams(aggregate))
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	errorRows, err := queries.GetDebugCallsErrorClassCounts(ctx, sqlc.GetDebugCallsErrorClassCountsParams(aggregate))
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	failureRows, err := queries.GetDebugCallsFailureReasonCounts(ctx, sqlc.GetDebugCallsFailureReasonCountsParams(aggregate))
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	callRows, err := queries.GetDebugCalls(ctx, list)
	if err != nil {
		return turnrecord.DebugCallsResult{}, err
	}
	return turnrecord.DebugCallsResult{
		Summary: turnrecord.SummarizeDebugCalls(
			turnrecord.DebugCallTotals{
				TotalCalls:       totals.TotalCalls,
				Answered:         totals.Answered,
				Rescued:          totals.Rescued,
				FailedUnanswered: totals.FailedUnanswered,
			},
			debugModelCounts(modelRows),
			debugErrorClasses(errorRows),
			debugFailureReasons(failureRows),
		),
		Calls: debugCallsFromRows(callRows),
	}, nil
}

func debugCallsParams(q turnrecord.DebugCallsQuery) (sqlc.GetDebugCallsSummaryTotalsParams, sqlc.GetDebugCallsParams, error) {
	var id uuid.UUID
	allInstallations := q.InstallationID == ""
	if !allInstallations {
		parsed, err := uuid.Parse(q.InstallationID)
		if err != nil {
			return sqlc.GetDebugCallsSummaryTotalsParams{}, sqlc.GetDebugCallsParams{}, err
		}
		id = parsed
	}
	aggregate := sqlc.GetDebugCallsSummaryTotalsParams{
		AllInstallations: allInstallations,
		InstallationID:   id,
		FromTime:         pgtype.Timestamptz{Time: q.From, Valid: true},
		ToTime:           pgtype.Timestamptz{Time: q.To, Valid: true},
		Provider:         q.Provider,
		Model:            q.Model,
	}
	return aggregate, sqlc.GetDebugCallsParams{
		Status:           q.Status,
		RowLimit:         int32(q.Limit),
		AllInstallations: aggregate.AllInstallations,
		InstallationID:   aggregate.InstallationID,
		FromTime:         aggregate.FromTime,
		ToTime:           aggregate.ToTime,
		Provider:         aggregate.Provider,
		Model:            aggregate.Model,
	}, nil
}

func debugModelCounts(rows []sqlc.GetDebugCallsModelDistributionRow) []turnrecord.DebugModelCount {
	out := make([]turnrecord.DebugModelCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, turnrecord.DebugModelCount{Model: row.Model, Provider: row.Provider, Calls: row.Calls})
	}
	return out
}

func debugErrorClasses(rows []sqlc.GetDebugCallsErrorClassCountsRow) []turnrecord.DebugClassCount {
	out := make([]turnrecord.DebugClassCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, turnrecord.DebugClassCount{Name: row.ErrorClass, Count: row.Calls})
	}
	return out
}

func debugFailureReasons(rows []sqlc.GetDebugCallsFailureReasonCountsRow) []turnrecord.DebugClassCount {
	out := make([]turnrecord.DebugClassCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, turnrecord.DebugClassCount{Name: row.FailureReason, Count: row.Calls})
	}
	return out
}

func debugCallsFromRows(rows []sqlc.GetDebugCallsRow) []turnrecord.DebugCall {
	derefBool := func(b *bool) bool { return b != nil && *b }
	out := make([]turnrecord.DebugCall, 0, len(rows))
	for _, row := range rows {
		out = append(out, turnrecord.DebugCall{
			Timestamp:            row.Timestamp.Time,
			RequestID:            row.RequestID,
			SessionID:            row.SessionID,
			Surface:              row.Surface,
			Endpoint:             row.Endpoint,
			RequestedModel:       row.RequestedModel,
			TurnType:             row.TurnType,
			Strategy:             row.Strategy,
			DecisionReason:       row.DecisionReason,
			PredictedLabel:       row.PredictedLabel,
			PinTier:              row.PinTier,
			PlannedModel:         row.PlannedModel,
			PlannedProvider:      row.PlannedProvider,
			ServedModel:          row.ServedModel,
			ServedProvider:       row.ServedProvider,
			AttemptCount:         int(row.AttemptCount),
			Rescued:              derefBool(row.Rescued),
			Answered:             derefBool(row.Answered),
			StatusCode:           int(row.StatusCode),
			ErrorClass:           row.ErrorClass,
			FailureReason:        row.FailureReason,
			FailureOwner:         row.FailureOwner,
			StopReason:           row.StopReason,
			UpstreamFinishReason: row.UpstreamFinishReason,
			Attempts:             debugCallAttempts(row.Attempts),
			LatencyMs:            row.LatencyMs,
			InputTokens:          row.InputTokens,
			OutputTokens:         row.OutputTokens,
		})
	}
	return out
}

func debugCallAttempts(raw []byte) []turnrecord.DebugCallAttempt {
	if len(raw) == 0 {
		return []turnrecord.DebugCallAttempt{}
	}
	var rows []struct {
		AttemptIndex  int    `json:"attempt_index"`
		Model         string `json:"model"`
		Provider      string `json:"provider"`
		Outcome       string `json:"outcome"`
		ErrorClass    string `json:"error_class"`
		FailureReason string `json:"failure_reason"`
		StatusCode    int    `json:"status_code"`
		LatencyMs     int64  `json:"latency_ms"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return []turnrecord.DebugCallAttempt{}
	}
	out := make([]turnrecord.DebugCallAttempt, 0, len(rows))
	for _, row := range rows {
		out = append(out, turnrecord.DebugCallAttempt{
			AttemptIndex:  row.AttemptIndex,
			Model:         row.Model,
			Provider:      row.Provider,
			Outcome:       row.Outcome,
			ErrorClass:    row.ErrorClass,
			FailureReason: row.FailureReason,
			StatusCode:    row.StatusCode,
			LatencyMs:     row.LatencyMs,
		})
	}
	return out
}
