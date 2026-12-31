package proxy

import (
	"errors"
	"net/http"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/router/policy"
)

func classifyPreUpstreamError(err error) ingress.DispatchErrorClass {
	if errors.Is(err, dispatch.ErrAllCandidatesFailed) {
		return ingress.DispatchErrorClass{
			Kind:       ingress.DispatchErrorUpstreamStatus,
			Status:     http.StatusServiceUnavailable,
			Message:    allModelsBusyMessageFor(err),
			RetryAfter: true,
			LogLevel:   "error",
			LogMessage: "All inference candidates failed",
		}
	}
	return ingress.DispatchErrorClass{Kind: ingress.DispatchErrorAnthropicFederationUnavailable, Status: http.StatusServiceUnavailable, Message: "Anthropic workload federation is unavailable.", RetryAfter: true}
}

func classifyResolutionError(err *policy.ResolutionError) ingress.DispatchErrorClass {
	switch err.Code {
	case policy.ResolutionErrorInvalidOverride, policy.ResolutionErrorOverrideNotAllowed, policy.ResolutionErrorDuplicateOverride, policy.ResolutionErrorUnknownSelection, policy.ResolutionErrorBudgetViolation:
		if err.Source == policy.OverrideSourceRequest || err.Code == policy.ResolutionErrorUnknownSelection {
			return ingress.DispatchErrorClass{
				Kind:       ingress.DispatchErrorPlanOverrideRejected,
				Status:     http.StatusBadRequest,
				Message:    "The requested model, provider, or budget is not permitted for this operation.",
				LogLevel:   "warn",
				LogMessage: "Inference plan rejected request-supplied override",
			}
		}
	case policy.ResolutionErrorUnknownPurpose, policy.ResolutionErrorUnsupportedPurpose, policy.ResolutionErrorMissingSelection, policy.ResolutionErrorNoEligibleBinding, policy.ResolutionErrorConstraintViolation:
	}
	return ingress.DispatchErrorClass{
		Kind:       ingress.DispatchErrorPlanUnresolvable,
		Status:     http.StatusServiceUnavailable,
		Message:    "Router unavailable: no inference target could be authorized for this request.",
		RetryAfter: true,
		LogLevel:   "error",
		LogMessage: "Inference plan resolution failed",
	}
}
