package postgres

import (
	"cmp"
	"context"
	"slices"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

var _ turnrecord.ServingOutcomeReader = (*TelemetryRepo)(nil)

const (
	outcomeKindOperation   = "operation"
	outcomeKindUserRequest = "user_request"
	outcomeKindTelemetry   = "telemetry"
)

func userFacingPurposes() []string {
	purposes := []string{}
	for _, spec := range policy.DefaultRegistry().Specs() {
		if spec.DispatchClass == policy.DispatchClassMainInference {
			purposes = append(purposes, string(spec.Purpose))
		}
	}
	return purposes
}

func outcomeSignatureParams(installationID uuid.UUID, allInstallations bool, from, to time.Time) sqlc.GetInferenceAttemptOutcomeSignaturesParams {
	return sqlc.GetInferenceAttemptOutcomeSignaturesParams{
		AllInstallations: allInstallations,
		InstallationID:   installationID,
		FromTime:         pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:           pgtype.Timestamptz{Time: to, Valid: true},
		ServedOutcomes:   []string{string(inference.AttemptOutcomeServed)},
		CancelledReasons: []string{string(dispatch.FailureReasonCanceled)},
		CancelledErrorClasses: []string{
			string(turnrecord.TurnErrorClientCanceled),
		},
		PredispatchOutcomes: []string{
			string(inference.AttemptOutcomeSkipped),
			string(inference.AttemptOutcomeAborted),
		},
		PredispatchReasons: []string{
			string(dispatch.FailureReasonProviderNotConfigured),
			string(dispatch.FailureReasonPrepare),
			string(dispatch.FailureReasonAuthorization),
		},
		PredispatchErrorClasses: []string{
			string(turnrecord.TurnErrorRoutingRefused),
			string(turnrecord.TurnErrorFundingRefused),
		},
		FailedOutcomes: []string{string(inference.AttemptOutcomeFailed)},
		DispatchedFailureReasons: []string{
			string(dispatch.FailureReasonUpstreamStatus),
			string(dispatch.FailureReasonUpstreamModelNotFound),
			string(dispatch.FailureReasonUpstreamBilling),
			string(dispatch.FailureReasonTransport),
		},
		MainPurposes: userFacingPurposes(),
		AncillaryTurnTypes: []string{
			string(turntype.Probe),
			string(turntype.TitleGen),
			string(turntype.SubAgentDispatch),
			string(turntype.Classifier),
			string(turntype.Recap),
			string(turntype.Compaction),
		},
	}
}

func outcomeSignatureEvidence(row sqlc.GetInferenceAttemptOutcomeSignaturesRow) outcomeEvidence {
	class := ""
	if row.ErrorClass != nil {
		class = *row.ErrorClass
	}
	return outcomeEvidence{
		kind:             row.Kind,
		userFacing:       row.UserFacing,
		served:           row.Served,
		rescued:          row.Rescued != nil && *row.Rescued,
		cancelled:        row.Cancelled,
		predispatch:      row.Predispatch,
		dispatchedFailed: row.DispatchedFailed,
		failedIncomplete: row.FailedIncomplete,
		errorClass:       class,
		rows:             row.RowCount,
	}
}

type outcomeEvidence struct {
	kind             string
	userFacing       bool
	served           bool
	rescued          bool
	cancelled        bool
	predispatch      bool
	dispatchedFailed bool
	failedIncomplete bool
	errorClass       string
	rows             int64
}

func servedProviderParams(installationID uuid.UUID, allInstallations bool, from, to time.Time) sqlc.GetInferenceAttemptServedProvidersParams {
	return sqlc.GetInferenceAttemptServedProvidersParams{
		AllInstallations: allInstallations,
		InstallationID:   installationID,
		FromTime:         pgtype.Timestamptz{Time: from, Valid: true},
		ToTime:           pgtype.Timestamptz{Time: to, Valid: true},
		ServedOutcomes:   []string{string(inference.AttemptOutcomeServed)},
		MainPurposes:     userFacingPurposes(),
	}
}

func (r *TelemetryRepo) ServingOutcomes(ctx context.Context, installationID string, from, to time.Time) (turnrecord.ServingOutcomes, error) {
	var id uuid.UUID
	allInstallations := installationID == ""
	if installationID != "" {
		parsed, err := uuid.Parse(installationID)
		if err != nil {
			return turnrecord.ServingOutcomes{}, err
		}
		id = parsed
	}
	queries := dbbudget.QueriesWithTimeout(r.tx, dashboardQueryTimeout)
	rows, err := queries.GetInferenceAttemptOutcomeSignatures(ctx, outcomeSignatureParams(id, allInstallations, from, to))
	if err != nil {
		return turnrecord.ServingOutcomes{}, err
	}
	served, err := queries.GetInferenceAttemptServedProviders(ctx, servedProviderParams(id, allInstallations, from, to))
	if err != nil {
		return turnrecord.ServingOutcomes{}, err
	}
	out := servingOutcomesFromSignatures(rows)
	out.ServedProviders = servedProvidersFromRows(served)
	return out, nil
}

func servedProvidersFromRows(rows []sqlc.GetInferenceAttemptServedProvidersRow) []turnrecord.ServedProvider {
	byProvider := map[string]int64{}
	for _, row := range rows {
		if row.RequestCount <= 0 {
			continue
		}
		byProvider[row.Provider] += row.RequestCount
	}
	out := make([]turnrecord.ServedProvider, 0, len(byProvider))
	for provider, requests := range byProvider {
		out = append(out, turnrecord.ServedProvider{Provider: provider, Requests: requests})
	}
	slices.SortFunc(out, func(a, b turnrecord.ServedProvider) int {
		if a.Requests != b.Requests {
			return cmp.Compare(b.Requests, a.Requests)
		}
		return cmp.Compare(a.Provider, b.Provider)
	})
	return out
}

func servingOutcomesFromSignatures(rows []sqlc.GetInferenceAttemptOutcomeSignaturesRow) turnrecord.ServingOutcomes {
	out := turnrecord.ServingOutcomes{}
	for _, row := range rows {
		addOutcomeSignature(&out, outcomeSignatureEvidence(row))
	}
	return out
}

func addOutcomeSignature(out *turnrecord.ServingOutcomes, evidence outcomeEvidence) {
	switch evidence.kind {
	case outcomeKindOperation:
		out.Operations += evidence.rows
		if evidence.served {
			out.Answered += evidence.rows
			if evidence.rescued {
				out.Rescued += evidence.rows
			}
		} else {
			out.Unanswered += evidence.rows
		}
		if !evidence.userFacing {
			addEvidence(&out.AncillaryOperations, evidence)
		}
	case outcomeKindUserRequest:
		addEvidence(&out.UserRequests, evidence)
	case outcomeKindTelemetry:
		if evidence.userFacing {
			addEvidence(&out.UserRequests, evidence)
		} else {
			addEvidence(&out.AncillaryOperations, evidence)
		}
	}
}

func addEvidence(breakdown *turnrecord.OutcomeBreakdown, evidence outcomeEvidence) {
	breakdown.Recorded += evidence.rows
	if evidence.kind == outcomeKindTelemetry {
		addTelemetryEvidence(breakdown, evidence)
		return
	}
	switch {
	case evidence.served:
		breakdown.Answered += evidence.rows
		if evidence.rescued {
			breakdown.Rescued += evidence.rows
		}
	case evidence.cancelled:
		breakdown.Cancelled += evidence.rows
	case evidence.predispatch && !evidence.dispatchedFailed && !evidence.failedIncomplete:
		breakdown.PredispatchFailed += evidence.rows
	case evidence.dispatchedFailed && !evidence.predispatch && !evidence.failedIncomplete:
		breakdown.ConfirmedExhausted += evidence.rows
	default:
		breakdown.Incomplete += evidence.rows
	}
}

func addTelemetryEvidence(breakdown *turnrecord.OutcomeBreakdown, evidence outcomeEvidence) {
	switch turnrecord.TurnErrorClass(evidence.errorClass) {
	case turnrecord.TurnErrorClientCanceled:
		breakdown.Cancelled += evidence.rows
	case turnrecord.TurnErrorRoutingRefused, turnrecord.TurnErrorFundingRefused:
		breakdown.PredispatchFailed += evidence.rows
	default:
		breakdown.Incomplete += evidence.rows
	}
}
