package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/translate"
)

const capacityOutcomeUnknownMessage = "An upstream stopped responding after this turn was sent, so its outcome is unknown. Check whether the work completed before sending it again."

func setCapacityRetryHeaders(w http.ResponseWriter, cls ingress.DispatchErrorClass) {
	if !ingress.IsCapacitySignal(cls.Kind) {
		return
	}
	if cls.RetryAfter {
		w.Header().Set("Retry-After", ingress.RetryAfterHeader(cls))
	}
	if cls.NoClientRetry {
		w.Header().Set("X-Should-Retry", "false")
	}
}

func capacityFrameRetryAfter(cls ingress.DispatchErrorClass) int {
	if cls.Kind == ingress.DispatchErrorCapacityExhausted {
		return ingress.CapacityRetryAfterSeconds
	}
	return 0
}

func openAIExhaustedCode(err error) string {
	if code := ingress.OpenAIErrorCode(capacityOrBusyClass(err).Kind); code != "" {
		return code
	}
	return "service_unavailable"
}

func committedOutcomeClass() ingress.DispatchErrorClass {
	return capacityOutcomeUnknownClass()
}

func capacityOutcomeUnknownClass() ingress.DispatchErrorClass {
	return ingress.DispatchErrorClass{
		Kind:          ingress.DispatchErrorCapacityOutcomeUnknown,
		Status:        http.StatusServiceUnavailable,
		Message:       capacityOutcomeUnknownMessage,
		NoClientRetry: true,
		LogLevel:      "error",
		LogMessage:    "All inference candidates failed",
	}
}

func capacityOrBusyClass(err error) ingress.DispatchErrorClass {
	switch dispatch.ExhaustionOutcomeOf(err) {
	case dispatch.ExhaustionCommitted, dispatch.ExhaustionAmbiguous:
		return capacityOutcomeUnknownClass()
	case dispatch.ExhaustionTransient:
		return ingress.DispatchErrorClass{
			Kind:       ingress.DispatchErrorCapacityExhausted,
			Status:     http.StatusServiceUnavailable,
			Message:    allModelsBusyMessageFor(err),
			RetryAfter: true,
			LogLevel:   "error",
			LogMessage: "All inference candidates failed",
		}
	default:
		return ingress.DispatchErrorClass{
			Kind:       ingress.DispatchErrorUpstreamStatus,
			Status:     http.StatusServiceUnavailable,
			Message:    allModelsBusyMessageFor(err),
			RetryAfter: true,
			LogLevel:   "error",
			LogMessage: "All inference candidates failed",
		}
	}
}

func capacityTerminal(err error) (ingress.DispatchErrorClass, bool) {
	if !errors.Is(err, dispatch.ErrAllCandidatesFailed) {
		return ingress.DispatchErrorClass{}, false
	}
	cls := capacityOrBusyClass(err)
	if ingress.OpenAIErrorCode(cls.Kind) == "" {
		return ingress.DispatchErrorClass{}, false
	}
	return cls, true
}

func carryResponsesUpstreamFailure(wrapper *translate.ResponsesWriter, proxyErr error) {
	if cls, ok := capacityTerminal(proxyErr); ok {
		wrapper.SetUpstreamFailure(ingress.OpenAIErrorCode(cls.Kind), cls.Message, capacityFrameRetryAfter(cls))
		return
	}
	if msg := TerminalErrorMessage(proxyErr); msg != upstreamCallFailedMessage {
		wrapper.SetUpstreamFailureMessage(msg)
	}
}

func markCommittedTranslatorFailure(translator any, committed bool, err error) {
	if !committed || callerGone(err) {
		return
	}
	translate.SetTerminalStreamFailure(translator, ingress.CapacityOutcomeUnknownCode, capacityOutcomeUnknownMessage)
}

func callerGone(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, io.ErrShortWrite)
}
