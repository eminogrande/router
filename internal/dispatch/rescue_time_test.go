package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"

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

func TestBackupProbeDoesNotExpandRanking(t *testing.T) {
	var calls int
	chain := RescueChain{
		SiblingViable: true, SiblingRescueRan: true,
		SiblingReady: func(context.Context, router.Decision, router.Decision) bool { return true },
		Auto: &AutoRecovery{
			Providers: func() map[string]string { return nil },
			More: func(context.Context, map[string]struct{}, map[string]string) ([]router.Decision, bool) {
				calls++
				return []router.Decision{{}}, false
			},
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	in := FailoverInputs{Prelude: NewPreludeBuffer(httptest.NewRecorder()), siblingReady: chain.siblingCheck(router.Decision{}, nil)}
	require.False(t, in.hasBackup(ctx, Attempt{}, nil, nil))
	require.Zero(t, calls)
	err := &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	require.True(t, preferSibling(ctx, in.siblingReady, err))
	require.Equal(t, 1, calls)
	require.True(t, in.hasBackup(ctx, Attempt{}, nil, nil))
	require.Equal(t, 1, calls)
}

func TestAutoSavedPeerPrecedesMultipleDeployments(t *testing.T) {
	first, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	second, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	chain := &RescueChain{Auto: &AutoRecovery{Deployments: func() map[string]string { return nil }}}
	pick := router.Decision{Model: "shared", Provider: first}
	peers := []router.Decision{{Model: pick.Model, Provider: second}}
	bindings := []catalog.ProviderBinding{{Provider: first}, {Provider: "server-a"}, {Provider: "server-b"}}
	require.Equal(t, bindings[:1], chain.beforeSavedPeer(pick, bindings, peers))
	require.Equal(t, bindings, chain.beforeSavedPeer(pick, bindings, nil))
}
