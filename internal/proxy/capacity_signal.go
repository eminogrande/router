package proxy

import (
	"net/http"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
)

func openAIExhaustedCode(err error) string {
	if code := ingress.OpenAIErrorCode(capacityOrBusyClass(err).Kind); code != "" {
		return code
	}
	return "service_unavailable"
}

func capacityOrBusyClass(err error) ingress.DispatchErrorClass {
	cls := ingress.DispatchErrorClass{
		Kind:       ingress.DispatchErrorUpstreamStatus,
		Status:     http.StatusServiceUnavailable,
		Message:    allModelsBusyMessageFor(err),
		RetryAfter: true,
		LogLevel:   "error",
		LogMessage: "All inference candidates failed",
	}
	switch dispatch.ExhaustionOutcomeOf(err) {
	case dispatch.ExhaustionTransient:
		cls.Kind = ingress.DispatchErrorCapacityExhausted
	case dispatch.ExhaustionCommitted:
		cls.Kind = ingress.DispatchErrorCapacityOutcomeUnknown
		cls.NoClientRetry = true
	case dispatch.NotExhausted, dispatch.ExhaustionPermanent:
	}
	return cls
}
