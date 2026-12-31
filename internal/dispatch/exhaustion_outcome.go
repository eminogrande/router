package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"
)

const CapacityRetryAfter = ingress.CapacityRetryAfterSeconds * time.Second

type ExhaustionOutcome int

const (
	NotExhausted ExhaustionOutcome = iota
	ExhaustionPermanent
	ExhaustionTransient
	ExhaustionCommitted
	ExhaustionAmbiguous
)

type turnFailureEvidence struct {
	ambiguous bool
	transient bool
}

func (e *turnFailureEvidence) note(err error) {
	if UpstreamOutcomeUnknown(err) {
		e.ambiguous = true
	}
	if TransientCapacityRefusal(err) {
		e.transient = true
	}
}

type upstreamEvidenceError struct {
	err       error
	ambiguous bool
	transient bool
}

func (e upstreamEvidenceError) Error() string { return e.err.Error() }
func (e upstreamEvidenceError) Unwrap() error { return e.err }

func MarkUpstreamEvidence(err error, ambiguous, transient bool) error {
	if err == nil || !ambiguous && !transient {
		return err
	}
	return upstreamEvidenceError{err: err, ambiguous: ambiguous, transient: transient}
}

var planLimitErrorTypes = map[string]struct{}{
	"rate_limit_error":          {},
	"rate_limit_exceeded":       {},
	"usage_limit_reached":       {},
	"model_usage_limit_reached": {},
	"insufficient_quota":        {},
}

func callerGone(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, io.ErrShortWrite)
}

func provenPreTransmission(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func UpstreamOutcomeUnknown(err error) bool {
	if err == nil || callerGone(err) {
		return false
	}
	var marked upstreamEvidenceError
	if errors.As(err, &marked) && marked.ambiguous {
		return true
	}
	if upstreamStatus(err) != 0 {
		return false
	}
	if provenPreTransmission(err) {
		return false
	}
	if errors.Is(err, providers.ErrUpstreamEmptyCompletion) {
		return true
	}
	return networkAutoFailure(err) || errors.Is(err, translate.ErrStreamEmpty) ||
		errors.Is(err, translate.ErrStreamIncomplete) || IsStreamTerminalMissing(err)
}

func PlanBoundRefusal(err error) bool {
	if upstreamStatus(err) != http.StatusTooManyRequests {
		return false
	}
	var buffered *providers.UpstreamErrorResponse
	if !errors.As(err, &buffered) || len(buffered.Body) == 0 {
		return false
	}
	var envelope struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
		Type string `json:"type"`
	}
	if json.Unmarshal(buffered.Body, &envelope) != nil {
		return false
	}
	for _, candidate := range []string{envelope.Error.Type, envelope.Error.Code, envelope.Type} {
		if _, ok := planLimitErrorTypes[candidate]; ok {
			return true
		}
	}
	return false
}

func TransientCapacityRefusal(err error) bool {
	if err == nil {
		return false
	}
	var marked upstreamEvidenceError
	if errors.As(err, &marked) && marked.transient {
		return true
	}
	if PlanBoundRefusal(err) {
		return false
	}
	return transientAutoFailure(err)
}

func ExhaustedAmbiguous(ctx context.Context, cause error, attrs ...any) error {
	return exhaustedWith(ctx, cause, false, turnFailureEvidence{ambiguous: true}, attrs...)
}

func exhaustedForTurnOutcome(ctx context.Context, cause error, evidence turnFailureEvidence, attrs ...any) error {
	return exhaustedWith(ctx, cause, false, evidence, attrs...)
}

func ExhaustionOutcomeOf(err error) ExhaustionOutcome {
	var exhausted exhaustedError
	if err == nil || !errors.As(err, &exhausted) {
		return NotExhausted
	}
	if exhausted.committed {
		return ExhaustionCommitted
	}
	if exhausted.ambiguous || UpstreamOutcomeUnknown(exhausted.cause) {
		return ExhaustionAmbiguous
	}
	if exhausted.transientRefusal || TransientCapacityRefusal(exhausted.cause) {
		return ExhaustionTransient
	}
	return ExhaustionPermanent
}
