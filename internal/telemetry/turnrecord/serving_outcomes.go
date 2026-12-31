package turnrecord

import (
	"context"
	"time"
)

type OutcomeBreakdown struct {
	Recorded           int64
	Answered           int64
	Rescued            int64
	ConfirmedExhausted int64
	Cancelled          int64
	PredispatchFailed  int64
	Incomplete         int64
}

type ServedProvider struct {
	Provider string
	Requests int64
}

type ServingOutcomes struct {
	Operations          int64
	Answered            int64
	Rescued             int64
	Unanswered          int64
	UserRequests        OutcomeBreakdown
	AncillaryOperations OutcomeBreakdown
	ServedProviders     []ServedProvider
}

type ServingOutcomeReader interface {
	ServingOutcomes(ctx context.Context, installationID string, from, to time.Time) (ServingOutcomes, error)
}
