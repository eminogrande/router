package proxy

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/turntype"
	"weave-os/router/internal/telemetry/turnrecord"
)

type routeFailureRequest struct {
	RequestID      string
	RequestStart   time.Time
	RequestedModel string
	Strategy       router.Strategy
}

func (s *Service) recordRoutingFailureTelemetry(ctx context.Context, request routeFailureRequest, turnType turntype.TurnType, userPrompt bool, routeErr error, latencyMs int64) {
	installationID := requestcontext.InstallationIDFromContext(ctx)
	if installationID == uuid.Nil {
		return
	}
	client := requestcontext.ClientIdentityFrom(ctx)
	params := turnrecord.InsertTelemetryParams{
		InstallationID:     installationID.String(),
		APIKeyID:           requestcontext.APIKeyIDFromContext(ctx),
		RequestID:          request.RequestID,
		SpanType:           "router.upstream",
		TraceID:            request.RequestID,
		Timestamp:          request.RequestStart,
		RequestedModel:     request.RequestedModel,
		TurnType:           string(turnType),
		DecisionReason:     routingFailureDecisionReason(ctx, routeErr),
		ErrorClass:         routingFailureErrorClass(routeErr),
		FailureOwner:       classifyFailureOwner(failureOwnerInput{Err: routeErr}),
		UserPrompt:         &userPrompt,
		Strategy:           string(request.Strategy),
		RouterUserID:       auth.UserIDFrom(ctx),
		ClientApp:          client.TelemetryClientApp(),
		SessionID:          client.SessionID,
		UpstreamStatusCode: int32(routingFailureStatus(routeErr)),
		TotalLatencyMs:     latencyMs,
	}
	applyBlindExperimentTelemetry(ctx, &params, nil)
	applyPolicyPinTelemetry(ctx, &params, nil)
	applyServingTelemetry(ctx, &params)
	s.fireTelemetry(ctx, params)
}

func routingFailureErrorClass(routeErr error) turnrecord.TurnErrorClass {
	if class, ok := fundingRefusalTurnClass(routeErr); ok {
		return class
	}
	return turnrecord.TurnErrorRoutingRefused
}

func routingFailureDecisionReason(ctx context.Context, routeErr error) string {
	if _, honoured := router.HonouredPolicyPin(ctx); honoured && errors.Is(routeErr, router.ErrPolicyPinUnavailable) {
		return DecisionReasonPolicyPinUnservable
	}
	if errors.Is(routeErr, policy.ErrImageLimitExceeded) {
		return DecisionReasonImageLimitExceeded
	}
	return DecisionReasonRoutingFailed
}

func routingFailureStatus(routeErr error) int {
	if cls, ok := ClassifyDispatchError(routeErr); ok {
		return cls.Status
	}
	return 0
}
