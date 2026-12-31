package dispatch

import (
	"errors"
	"time"

	"weave-os/router/internal/ingress"
)

const CapacityRetryAfter = ingress.CapacityRetryAfterSeconds * time.Second

type ExhaustionOutcome int

const (
	NotExhausted ExhaustionOutcome = iota
	ExhaustionPermanent
	ExhaustionTransient
	ExhaustionCommitted
)

func ExhaustionOutcomeOf(err error) ExhaustionOutcome {
	var exhausted exhaustedError
	if err == nil || !errors.As(err, &exhausted) {
		return NotExhausted
	}
	if exhausted.committed {
		return ExhaustionCommitted
	}
	if transientAutoFailure(exhausted.cause) {
		return ExhaustionTransient
	}
	return ExhaustionPermanent
}
