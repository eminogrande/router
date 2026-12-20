package dispatch

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/require"
)

func TestRescueReserveLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, err := NewExecutor(NewClients(nil), WithRescueReserveLimit(200*time.Millisecond))
		require.NoError(t, err)
		unavailable := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
		for _, tc := range []struct{ returned, want error }{
			{context.Canceled, providers.ErrUpstreamOutputStall},
			{unavailable, unavailable},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			tr := Transport{
				hasBackup: func(context.Context, Attempt, []indexedTarget, *Clients) bool { return true },
				Attempt: func(child context.Context, _ Attempt, _ providers.Client) error {
					<-child.Done()
					require.ErrorIs(t, context.Cause(child), providers.ErrUpstreamOutputStall)
					return tc.returned
				},
			}
			start := time.Now()
			err := e.runAttempt(ctx, Attempt{}, nil, tr, nil)
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, 800*time.Millisecond, time.Since(start))
			require.NoError(t, ctx.Err())
			cancel()
		}
	})
}
