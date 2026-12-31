package dispatch

import (
	"context"
	"encoding/json"
	"errors"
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

var planLimitErrorTypes = map[string]struct{}{
	"rate_limit_error":          {},
	"rate_limit_exceeded":       {},
	"usage_limit_reached":       {},
	"model_usage_limit_reached": {},
	"insufficient_quota":        {},
}

func UpstreamOutcomeUnknown(err error) bool {
	if err == nil {
		return false
	}
	if upstreamStatus(err) != 0 {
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

func ExhaustedAmbiguous(ctx context.Context, cause error, attrs ...any) error {
	return exhaustedWith(ctx, cause, false, true, attrs...)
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
	if PlanBoundRefusal(exhausted.cause) {
		return ExhaustionPermanent
	}
	if transientAutoFailure(exhausted.cause) {
		return ExhaustionTransient
	}
	return ExhaustionPermanent
}
