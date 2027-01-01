package proxy

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/router"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/sse"
)

// probeClaims models the cooldown-probe claims that route() can already have
// appended to its TurnRoute before selection refuses transiently:
// turnloop.go claims an overload-breaker probe before calling the router and
// applyDemotionCooldowns acquires a recovery-probe lease, both appending their
// release closure to res.CooldownProbeReleases. A superseded route() result
// must have every one of those claims released, not only the last result's.
type probeClaims struct {
	next     int
	released []int
}

// claim records one acquired probe and returns its release closure. The
// closure is idempotent, like routingpolicy's recovery-probe release, so a
// release can only be counted once per claim.
func (c *probeClaims) claim() func() {
	c.next++
	id := c.next
	released := false
	return func() {
		if released {
			return
		}
		released = true
		c.released = append(c.released, id)
	}
}

func transientSidecarErr() error {
	return fmt.Errorf("policy sidecar missed its deadline: %w: %w", router.ErrHMMUnavailable, context.DeadlineExceeded)
}

func probeRouteResult(claims *probeClaims, decision router.Decision) routingpolicy.TurnRoute {
	return routingpolicy.TurnRoute{
		Decision:              decision,
		CooldownProbeReleases: []func(){claims.claim()},
	}
}

func probeClaimService() *Service {
	svc := &Service{engine: dispatch.NewEngine(nil), clock: time.Now}
	svc.engine.SetRetrySleep(func(context.Context, time.Duration) error { return nil })
	return svc
}

// TestHoldPreDispatchRouteReleasesSupersededCooldownProbes is the regression: a
// multi-attempt hold that claims a cooldown probe on each route() call must
// release every claimed probe, not only the last result's. The surviving
// result keeps its probe for the entrypoint defer.
func TestHoldPreDispatchRouteReleasesSupersededCooldownProbes(t *testing.T) {
	claims := &probeClaims{}
	decision := router.Decision{Model: "probe-model", Provider: "probe-provider"}
	svc := probeClaimService()
	attempts := 0

	res, err := holdPreDispatchRoute(context.Background(), svc, nil, func() (routingpolicy.TurnRoute, error) {
		attempts++
		routeRes := probeRouteResult(claims, decision)
		if attempts < 3 {
			return routeRes, transientSidecarErr()
		}
		return routeRes, nil
	})

	require.NoError(t, err)
	require.Equal(t, 3, attempts, "the hold must re-run route selection until it succeeds")
	require.Equal(t, 3, claims.next, "every attempt claimed one cooldown probe")
	assert.Equal(t, []int{1, 2}, claims.released,
		"the hold must release every superseded attempt's cooldown probe, keeping only the last")
	require.Len(t, res.CooldownProbeReleases, 1)
	res.ReleaseCooldownProbes()
	assert.Equal(t, []int{1, 2, 3}, claims.released,
		"the surviving result's probe is released by the entrypoint defer")
}

// TestRouteTurnReleasesPreHoldCooldownProbes covers the other overwrite site:
// routeTurn replaces its own first route() result with the hold's result, so
// the pre-hold result's cooldown probes must be released before the overwrite.
func TestRouteTurnReleasesPreHoldCooldownProbes(t *testing.T) {
	claims := &probeClaims{}
	decision := router.Decision{Model: "probe-model", Provider: "probe-provider"}
	svc := probeClaimService()
	now := time.Now()
	prime := sse.NewPrimeWriter(httptest.NewRecorder(), []byte(": keepalive\n\n"), time.Hour, time.Hour)
	require.NotNil(t, prime)
	prime.Start()
	defer prime.Close()
	attempts := 0

	routeRes, _, _, err := routeTurn(context.Background(), svc, func() time.Time { return now },
		slog.New(slog.NewJSONHandler(io.Discard, nil)),
		routeTurnRequest{
			Request:        router.Request{RequestedModel: router.ModelAutomaticAlias},
			Started:        now,
			FailureMessage: "Routing failed",
			StreamPrime:    func() *sse.PrimeWriter { return prime },
		},
		func(context.Context) (routingpolicy.TurnRoute, error) {
			attempts++
			res := probeRouteResult(claims, decision)
			if attempts == 1 {
				return res, transientSidecarErr()
			}
			return res, nil
		})

	require.NoError(t, err)
	require.Equal(t, 2, attempts, "the hold must re-run route selection once")
	require.Equal(t, 2, claims.next)
	assert.Equal(t, []int{1}, claims.released,
		"the pre-hold route result is superseded by the hold and its cooldown probe must be released")
	require.Len(t, routeRes.CooldownProbeReleases, 1)
	routeRes.ReleaseCooldownProbes()
	assert.Equal(t, []int{1, 2}, claims.released)
}
