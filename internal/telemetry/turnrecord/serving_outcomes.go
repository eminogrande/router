package turnrecord

import (
	"context"
	"time"
)

type ServingOutcomes struct {
	Operations int64
	Answered   int64
	Rescued    int64
	Unanswered int64
}

type ServingOutcomeReader interface {
	ServingOutcomes(ctx context.Context, installationID string, from, to time.Time) (ServingOutcomes, error)
}
