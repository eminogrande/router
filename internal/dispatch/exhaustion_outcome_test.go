package dispatch

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
)

// The wire hint and the walk's backoff ceiling are one number: a waiting client
// must never poll faster than the router itself retried.
func TestCapacityRetryAfterMatchesBackoffCeiling(t *testing.T) {
	if CapacityRetryAfter != autoRetryBackoffMax {
		t.Fatalf("CapacityRetryAfter = %v, want the walk's backoff ceiling %v", CapacityRetryAfter, autoRetryBackoffMax)
	}
	if ingress.CapacityRetryAfterSeconds <= 0 || time.Duration(ingress.CapacityRetryAfterSeconds)*time.Second != CapacityRetryAfter {
		t.Fatalf("ingress.CapacityRetryAfterSeconds = %d, want %v", ingress.CapacityRetryAfterSeconds, CapacityRetryAfter)
	}
}

func TestExhaustionOutcomeOf(t *testing.T) {
	outage := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	for _, tc := range []struct {
		name string
		err  error
		want ExhaustionOutcome
	}{
		{"nil", nil, NotExhausted},
		{"not exhausted", errors.New("other"), NotExhausted},
		{"upstream 503", Exhausted(context.Background(), outage), ExhaustionTransient},
		{"upstream 429", Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}), ExhaustionTransient},
		{"upstream 502", Exhausted(context.Background(), &providers.UpstreamStatusError{Status: http.StatusBadGateway}), ExhaustionTransient},
		// A pool throttle is a router-side refusal before any upstream call:
		// nothing was sent, so it is never ambiguous. Whether it reads as
		// transient follows the retry window's own definition (#564).
		{"subscription pool throttled", Exhausted(context.Background(), credentials.ErrSubscriptionPoolThrottled), NotExhausted},
		{"upstream 400", Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: http.StatusBadRequest}), ExhaustionPermanent},
		{"upstream 401", Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized}), ExhaustionPermanent},
		{"upstream 403", Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: http.StatusForbidden}), ExhaustionPermanent},
		{"committed 503", ExhaustedCommitted(context.Background(), outage), ExhaustionCommitted},
		{"committed 403", ExhaustedCommitted(context.Background(), &providers.UpstreamErrorResponse{Status: http.StatusForbidden}), ExhaustionCommitted},
		{"wrapped committed", errors.Join(ExhaustedCommitted(context.Background(), outage)), ExhaustionCommitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ExhaustionOutcomeOf(tc.err)
			if tc.want == NotExhausted {
				if got == ExhaustionAmbiguous || got == ExhaustionCommitted {
					t.Fatalf("ExhaustionOutcomeOf(%v) = %v, must never be ambiguous", tc.err, got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("ExhaustionOutcomeOf(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// The committed flag rides on the same exhaustedError the walk already
// returns, so every existing errors.Is(err, ErrAllCandidatesFailed) check and
// ExhaustedCause unwrap keeps working.
func TestCommittedExhaustionKeepsTheExhaustedContract(t *testing.T) {
	cause := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	err := ExhaustedCommitted(context.Background(), cause)
	if !errors.Is(err, ErrAllCandidatesFailed) {
		t.Fatal("committed exhaustion must still satisfy errors.Is(err, ErrAllCandidatesFailed)")
	}
	var unwrapped *providers.UpstreamErrorResponse
	if !errors.As(ExhaustedCause(err), &unwrapped) || unwrapped != cause {
		t.Fatalf("ExhaustedCause = %v, want the wrapped refusal itself", ExhaustedCause(err))
	}
	if err.Error() != ErrAllCandidatesFailed.Error() {
		t.Fatalf("Error() = %q, want %q", err.Error(), ErrAllCandidatesFailed.Error())
	}
}
