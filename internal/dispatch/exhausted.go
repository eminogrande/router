package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

var ErrAllCandidatesFailed = errors.New("all inference candidates failed")

type exhaustedError struct {
	cause            error
	committed        bool
	ambiguous        bool
	transientRefusal bool
}

type credentialFailureError struct{ err error }

func (e credentialFailureError) Error() string { return e.err.Error() }
func (e credentialFailureError) Unwrap() error { return e.err }

func (exhaustedError) Error() string { return ErrAllCandidatesFailed.Error() }

func (e exhaustedError) Is(target error) bool {
	return target == ErrAllCandidatesFailed || errors.Is(e.cause, target)
}

func ExhaustedCause(err error) error {
	var exhausted exhaustedError
	if errors.As(err, &exhausted) {
		return exhausted.cause
	}
	return err
}

func ExhaustedCommitted(ctx context.Context, cause error, attrs ...any) error {
	return exhaustedWith(ctx, cause, true, turnFailureEvidence{}, attrs...)
}

func Exhausted(ctx context.Context, cause error, attrs ...any) error {
	return exhaustedWith(ctx, cause, false, turnFailureEvidence{}, attrs...)
}

func exhaustedWith(ctx context.Context, cause error, committed bool, evidence turnFailureEvidence, attrs ...any) error {
	if cause == nil {
		return nil
	}
	if errors.Is(cause, ErrAllCandidatesFailed) {
		return cause
	}
	fields := []any{
		"failure_reason", failureReason(cause),
		"upstream_status", upstreamStatus(cause),
		"error_type", fmt.Sprintf("%T", cause),
		"err", cause,
	}
	fields = append(fields, attrs...)
	logMessage := "All inference candidates failed"
	if committed {
		logMessage = "Upstream failure hidden after response commitment"
	}
	observability.FromContext(ctx).Error(logMessage, fields...)
	return exhaustedError{
		cause:            cause,
		committed:        committed,
		ambiguous:        evidence.ambiguous,
		transientRefusal: evidence.transient,
	}
}

func clearExhaustedHeaders(w http.ResponseWriter) {
	if w == nil {
		return
	}
	header := w.Header()
	for _, name := range []string{
		requestcontext.HeaderRouterDecision,
		requestcontext.HeaderRouterProvider,
		requestcontext.HeaderRouterModel,
		requestcontext.HeaderRouterFallbackFrom,
		requestcontext.HeaderRouterFallbackAttempt,
	} {
		header.Del(name)
	}
}

func markCredentialFailure(ctx context.Context, err error) error {
	creds := requestcontext.CredentialsFromContext(ctx)
	if err != nil && creds != nil && creds.CredentialError != nil && errors.Is(err, creds.CredentialError) {
		return credentialFailureError{err: err}
	}
	return err
}

func credentialFailure(ctx context.Context, err error) bool {
	var marked credentialFailureError
	if errors.As(err, &marked) {
		return true
	}
	creds := requestcontext.CredentialsFromContext(ctx)
	return creds != nil && creds.CredentialError != nil && errors.Is(err, creds.CredentialError)
}

func IsExhaustionFailure(err error) bool {
	if err == nil || errors.Is(err, ErrAllCandidatesFailed) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var abort Abort
	if errors.As(err, &abort) {
		return false
	}
	var credentialErr credentialFailureError
	if errors.As(err, &credentialErr) {
		return false
	}
	status := upstreamStatus(err)
	switch {
	case errors.Is(err, policy.ErrContextWindowExceeded):
		return false
	case providers.IsUpstreamProviderBillingBlocked(err):
		return true
	case credentials.IsSubscriptionPoolError(err),
		credentials.SubscriptionLaneRefused(err),
		errors.Is(err, credentials.ErrSubscriptionPoolThrottled),
		errors.Is(err, credentials.ErrCallerPlanThrottled),
		errors.Is(err, credentials.ErrSubscriptionClientAppRefused),
		errors.Is(err, credentials.ErrSubscriptionUnavailableForTurn),
		credentials.CodexOAuthCredentialRejected(err),
		credentials.AnthropicOAuthCredentialRejected(err),
		credentials.AnthropicSubscriptionModelRejected(err),
		credentials.AnthropicSubscriptionThirdPartyRefused(err):
		return false
	case status == http.StatusTooManyRequests || status >= http.StatusInternalServerError && status <= 599:
		return true
	case errors.Is(err, ErrProviderCooling):
		return true
	case isRetryableDispatchFailure(err),
		providers.IsUpstreamModelNotFound(err),
		errors.Is(err, translate.ErrStreamEmpty),
		errors.Is(err, translate.ErrStreamIncomplete):
		return true
	default:
		return false
	}
}
