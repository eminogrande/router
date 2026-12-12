package policyclient

import (
	"context"
	"errors"
	"time"
)

func (c *Client) doPolicyRequest(ctx context.Context, path string, body []byte) (int, []byte, error) {
	var lastErr, lastStatusErr error
	attempts := defaultRouteAttempts
	if c.timeout <= 100*time.Millisecond {
		attempts = 1
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, nil, exhaustedPolicyErr(lastStatusErr, lastErr, err)
		}
		status, payload, done, attemptErr := c.doPolicyAttempt(ctx, attempt, path, body)
		if done {
			return status, payload, attemptErr
		}
		lastErr = attemptErr
		var statusErr *PolicyStatusError
		if errors.As(attemptErr, &statusErr) {
			lastStatusErr = attemptErr
		}
		if attempt == attempts {
			break
		}
		timer := time.NewTimer(time.Duration(attempt) * routeRetryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, nil, exhaustedPolicyErr(lastStatusErr, lastErr, ctx.Err())
		case <-timer.C:
		}
	}
	return 0, nil, exhaustedPolicyErr(lastStatusErr, lastErr, nil)
}
