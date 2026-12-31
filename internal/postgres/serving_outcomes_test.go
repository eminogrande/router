package postgres

import (
	"testing"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/sqlc"
	"weave-os/router/internal/telemetry/turnrecord"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type signatureFlags struct {
	userFacing       bool
	served           bool
	rescued          bool
	cancelled        bool
	predispatch      bool
	dispatchedFailed bool
	failedIncomplete bool
	errorClass       *string
}

func signatureRow(kind string, flags signatureFlags, rowCount int64) sqlc.GetInferenceAttemptOutcomeSignaturesRow {
	rescued := flags.rescued
	return sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		Kind:             kind,
		UserFacing:       flags.userFacing,
		Served:           flags.served,
		Rescued:          &rescued,
		Cancelled:        flags.cancelled,
		Predispatch:      flags.predispatch,
		DispatchedFailed: flags.dispatchedFailed,
		FailedIncomplete: flags.failedIncomplete,
		ErrorClass:       flags.errorClass,
		RowCount:         rowCount,
	}
}

func stringPtr(s string) *string { return &s }

func TestServingOutcomesFromSignaturesCountsUserRequestOnceForMultipleOperationsAndRetries(t *testing.T) {
	userRequest := signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: true, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1)
	operation := signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: true, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 3)
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{userRequest, operation})
	assert.EqualValues(t, 3, counts.Operations)
	assert.EqualValues(t, 3, counts.Answered)
	assert.EqualValues(t, 0, counts.Unanswered)
	assert.EqualValues(t, 1, counts.UserRequests.Recorded)
	assert.EqualValues(t, 1, counts.UserRequests.Answered)
	assert.Zero(t, counts.AncillaryOperations.Recorded)
}

func TestServingOutcomesFromSignaturesCountsRetriedFailedAttemptAsOncePerOperation(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: true, rescued: true, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 2),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: true, rescued: true, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.EqualValues(t, 2, counts.Operations)
	assert.EqualValues(t, 2, counts.Answered)
	assert.EqualValues(t, 2, counts.Rescued)
	assert.EqualValues(t, 1, counts.UserRequests.Recorded)
	assert.EqualValues(t, 1, counts.UserRequests.Answered)
	assert.EqualValues(t, 1, counts.UserRequests.Rescued)
}

func TestServingOutcomesFromSignaturesReportsSuccessfulRequestWithFailingAuxiliaryOperation(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: true, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: false, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: true, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: true, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.EqualValues(t, 2, counts.Operations)
	assert.EqualValues(t, 1, counts.Answered)
	assert.EqualValues(t, 1, counts.Unanswered)
	assert.EqualValues(t, 1, counts.UserRequests.Answered)
	assert.Zero(t, counts.UserRequests.ConfirmedExhausted)
	assert.EqualValues(t, 0, counts.UserRequests.Cancelled)
	assert.EqualValues(t, 0, counts.UserRequests.PredispatchFailed)
	assert.EqualValues(t, 0, counts.UserRequests.Incomplete)
	assert.EqualValues(t, 1, counts.AncillaryOperations.Recorded)
	assert.EqualValues(t, 0, counts.AncillaryOperations.Answered)
	assert.EqualValues(t, 1, counts.AncillaryOperations.ConfirmedExhausted)
}

func TestServingOutcomesFromSignaturesKeepsAbortedOperationsOutOfConfirmedExhaustion(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.EqualValues(t, 1, counts.Operations)
	assert.EqualValues(t, 1, counts.Unanswered)
	assert.EqualValues(t, 1, counts.UserRequests.Recorded)
	assert.Zero(t, counts.UserRequests.ConfirmedExhausted)
	assert.EqualValues(t, 1, counts.UserRequests.PredispatchFailed)
}

func TestServingOutcomesFromSignaturesReadsSkippedOnlyOperationsAsPreDispatch(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.EqualValues(t, 1, counts.Operations)
	assert.EqualValues(t, 1, counts.Unanswered)
	assert.EqualValues(t, 1, counts.UserRequests.PredispatchFailed)
	assert.Zero(t, counts.UserRequests.ConfirmedExhausted)
	assert.Zero(t, counts.UserRequests.Cancelled)
	assert.Zero(t, counts.UserRequests.Incomplete)
}

func TestServingOutcomesFromSignaturesClassifiesCancelledOperations(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: true, predispatch: true, dispatchedFailed: false, failedIncomplete: false, errorClass: nil}, 2),
	})
	assert.EqualValues(t, 2, counts.UserRequests.Recorded)
	assert.EqualValues(t, 2, counts.UserRequests.Cancelled)
	assert.Zero(t, counts.UserRequests.ConfirmedExhausted)
	assert.Zero(t, counts.UserRequests.PredispatchFailed)
}

func TestServingOutcomesFromSignaturesConfirmsOnlyFullyFailedExhaustion(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: true, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: true, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.EqualValues(t, 1, counts.UserRequests.ConfirmedExhausted)
	assert.Zero(t, counts.UserRequests.Incomplete)
	assert.Zero(t, counts.UserRequests.PredispatchFailed)

	mixed := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: true, failedIncomplete: false, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: true, dispatchedFailed: true, failedIncomplete: false, errorClass: nil}, 1),
	})
	assert.Zero(t, mixed.UserRequests.ConfirmedExhausted)
	assert.Zero(t, mixed.UserRequests.PredispatchFailed)
	assert.EqualValues(t, 1, mixed.UserRequests.Incomplete)
}

func TestServingOutcomesFromSignaturesReadsPreDispatchTelemetryWithoutAttempts(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindTelemetry, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: stringPtr(string(turnrecord.TurnErrorRoutingRefused))}, 2),
		signatureRow(outcomeKindTelemetry, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: stringPtr(string(turnrecord.TurnErrorClientCanceled))}, 1),
		signatureRow(outcomeKindTelemetry, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: stringPtr(string(turnrecord.TurnErrorUpstream5xx))}, 1),
		signatureRow(outcomeKindTelemetry, signatureFlags{userFacing: false, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: stringPtr(string(turnrecord.TurnErrorRoutingRefused))}, 1),
	})
	assert.EqualValues(t, 4, counts.UserRequests.Recorded)
	assert.EqualValues(t, 2, counts.UserRequests.PredispatchFailed)
	assert.EqualValues(t, 1, counts.UserRequests.Cancelled)
	assert.EqualValues(t, 1, counts.UserRequests.Incomplete)
	assert.Zero(t, counts.UserRequests.Answered)
	assert.Zero(t, counts.Operations)
	assert.EqualValues(t, 1, counts.AncillaryOperations.Recorded)
	assert.EqualValues(t, 1, counts.AncillaryOperations.PredispatchFailed)
}

func TestServingOutcomesFromSignaturesLeavesUnknownEvidenceIncomplete(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{
		signatureRow(outcomeKindOperation, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: true, errorClass: nil}, 1),
		signatureRow(outcomeKindUserRequest, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: true, errorClass: nil}, 1),
		signatureRow(outcomeKindTelemetry, signatureFlags{userFacing: true, served: false, rescued: false, cancelled: false, predispatch: false, dispatchedFailed: false, failedIncomplete: false, errorClass: stringPtr("")}, 1),
	})
	assert.EqualValues(t, 1, counts.Operations)
	assert.EqualValues(t, 1, counts.Unanswered)
	assert.EqualValues(t, 2, counts.UserRequests.Recorded)
	assert.EqualValues(t, 2, counts.UserRequests.Incomplete)
	assert.Zero(t, counts.UserRequests.Answered)
	assert.Zero(t, counts.UserRequests.ConfirmedExhausted)
	assert.Zero(t, counts.UserRequests.PredispatchFailed)
	assert.Zero(t, counts.UserRequests.Cancelled)
}

func TestOutcomeSignatureParamsUsesDefinitions(t *testing.T) {
	params := outcomeSignatureParams(uuid.New(), false, time.Now(), time.Now())
	mainPurposes := []string{}
	for _, spec := range policy.DefaultRegistry().Specs() {
		if spec.DispatchClass == policy.DispatchClassMainInference {
			mainPurposes = append(mainPurposes, string(spec.Purpose))
		}
	}
	assert.ElementsMatch(t, mainPurposes, params.MainPurposes)
	assert.Contains(t, params.ServedOutcomes, string(inference.AttemptOutcomeServed))
	assert.Contains(t, params.CancelledReasons, string(dispatch.FailureReasonCanceled))
	assert.Contains(t, params.PredispatchReasons, string(dispatch.FailureReasonPrepare))
	assert.Contains(t, params.DispatchedFailureReasons, string(dispatch.FailureReasonTransport))
	assert.Contains(t, params.PredispatchErrorClasses, string(turnrecord.TurnErrorRoutingRefused))
	assert.ElementsMatch(t, []string{
		string(turntype.Probe),
		string(turntype.TitleGen),
		string(turntype.SubAgentDispatch),
		string(turntype.Classifier),
		string(turntype.Recap),
		string(turntype.Compaction),
	}, params.AncillaryTurnTypes)
	assert.False(t, params.AllInstallations)
}

func TestServingOutcomesEmptyRowsReportZero(t *testing.T) {
	counts := servingOutcomesFromSignatures([]sqlc.GetInferenceAttemptOutcomeSignaturesRow{})
	assert.Zero(t, counts.Operations)
	assert.Zero(t, counts.Answered)
	assert.Zero(t, counts.Unanswered)
	assert.Zero(t, counts.UserRequests.Recorded)
	assert.Zero(t, counts.AncillaryOperations.Recorded)
}

func TestServedProvidersFromRowsOrdersMostServedFirstAndMergesDuplicates(t *testing.T) {
	served := servedProvidersFromRows([]sqlc.GetInferenceAttemptServedProvidersRow{
		{Provider: "provider-b", RequestCount: 2},
		{Provider: "provider-a", RequestCount: 3},
		{Provider: "provider-c", RequestCount: 0},
		{Provider: "provider-a", RequestCount: 1},
	})
	assert.Equal(t, []turnrecord.ServedProvider{
		{Provider: "provider-a", Requests: 4},
		{Provider: "provider-b", Requests: 2},
	}, served)
}

func TestServedProvidersFromRowsReturnsAnEmptyAttributionForNoServedRequests(t *testing.T) {
	served := servedProvidersFromRows(nil)
	assert.NotNil(t, served)
	assert.Empty(t, served)
	served = servedProvidersFromRows([]sqlc.GetInferenceAttemptServedProvidersRow{{Provider: "provider-a", RequestCount: 0}})
	assert.Empty(t, served)
}

func TestServedProviderParamsUsesTheSameDefinitionsAsTheOutcomeSignatures(t *testing.T) {
	outcomes := outcomeSignatureParams(uuid.New(), true, time.Now(), time.Now())
	served := servedProviderParams(uuid.New(), true, time.Now(), time.Now())
	assert.Equal(t, outcomes.MainPurposes, served.MainPurposes)
	assert.Equal(t, []string{string(inference.AttemptOutcomeServed)}, served.ServedOutcomes)
	assert.True(t, served.AllInstallations)
	assert.True(t, served.FromTime.Valid)
	assert.True(t, served.ToTime.Valid)
}
