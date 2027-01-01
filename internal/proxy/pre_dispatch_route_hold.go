package proxy

import (
	"context"
	"errors"
	"net/http"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/translate"
)

func transientPreDispatchRouteFailure(err error) bool {
	if err == nil || policy.IsPolicyRejection(err) {
		return false
	}
	return errors.Is(err, router.ErrHMMUnavailable) ||
		errors.Is(err, router.ErrStrategyUnavailable) ||
		errors.Is(err, router.ErrRoutingUnavailable) ||
		errors.Is(err, router.ErrDecisionModelUnavailable) ||
		errors.Is(err, router.ErrClassifierUnavailable) ||
		errors.Is(err, policy.ErrClassifierWarming)
}

func holdPreDispatchRoute(ctx context.Context, s *Service, prime *sse.PrimeWriter, route func() (routingpolicy.TurnRoute, error)) (routingpolicy.TurnRoute, error) {
	budget := dispatch.SilentAutoRetryBudget()
	if prime.Pinging() {
		budget = dispatch.AutoRetryBudget()
	}
	deadline := s.clock.Now().Add(budget)
	sleep := s.engine.RetrySleep()
	res, err := route()
	for delay := time.Second; err != nil && transientPreDispatchRouteFailure(err); delay = min(delay*2, 10*time.Second) {
		wait := min(delay, deadline.Sub(s.clock.Now()))
		if wait <= 0 || ctx.Err() != nil {
			break
		}
		if sleep != nil {
			if sleepErr := sleep(ctx, wait); sleepErr != nil {
				break
			}
		} else {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return res, err
			case <-timer.C:
			}
		}
		res.ReleaseCooldownProbes()
		res, err = route()
	}
	return res, err
}

func flushPrimedRouteRefusal(prime *sse.PrimeWriter, w http.ResponseWriter, emit func(http.ResponseWriter, error) error, err error) error {
	if rw, ok := w.(*translate.ResponsesWriter); ok {
		prime.Close()
		noteResponsesStreamCommitted(rw, prime)
		return err
	}
	flushPrimedRefusal(prime, w, emit, err)
	return err
}

func releaseTurnResources(prime *sse.PrimeWriter, routeRes routingpolicy.TurnRoute) {
	prime.Close()
	routeRes.ReleaseCooldownProbes()
}
