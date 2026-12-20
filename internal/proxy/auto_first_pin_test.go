package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/sessionpin"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Another request has already established a pin when this response arrives.
type competingFirstPinStore struct{ *providerRescuePinStore }

func (s competingFirstPinStore) Upsert(ctx context.Context, p sessionpin.Pin) error {
	if p.InsertOnly {
		return sessionpin.ErrUsageSuperseded
	}
	return s.providerRescuePinStore.Upsert(ctx, p)
}

func TestAutoFirstPinFollowsSuccessfulDispatch(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		for _, planner := range []bool{false, true} {
			for _, mode := range []string{"failed", "same-model", "alternate-model", "concurrent"} {
				t.Run(fmt.Sprintf("%s/planner=%t/%s", path[1:], planner, mode), func(t *testing.T) {
					testAutoFirstPin(t, path, planner, mode)
				})
			}
		}
	}
}

func testAutoFirstPin(t *testing.T, path string, planner bool, mode string) {
	t.Helper()
	id := uuid.NewString()
	keys, winner := testEndpointKeys(t, id, mode)
	client := &endpointTransport{winner: winner}
	if mode == "failed" {
		client.winner = ""
	}
	store := newProviderRescuePinStore()
	var pins sessionpin.Store = store
	if mode == "concurrent" {
		pins = competingFirstPinStore{store}
	}
	clients := dispatch.NewClients(map[string]providers.Client{providers.CustomOpenAIAdapter: client})
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, clients, nil, pins, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	const strategy router.Strategy = "test-auto"
	resolver := policy.NewResolver(nil, nil, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	scorer := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy}, firstAvailable{}, resolver)
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
	proxy.WithDeps(svc, proxy.Deps{BYOKOnly: true, DeploymentKeyedProviders: map[string]struct{}{}, Dispatch: &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}}})
	svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = planner })
	ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(id), strategy), keys, nil)
	ctx = context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{SessionID: uuid.NewString()})
	rec := httptest.NewRecorder()
	serve := svc.ProxyOpenAIChatCompletion
	if path == "/v1/messages" {
		serve = svc.ProxyMessages
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	err := serve(ctx, []byte(`{"model":"auto","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
	require.Contains(t, client.tried, keys[0].Provider)
	require.Contains(t, client.tried, winner)
	store.mu.Lock()
	defer store.mu.Unlock()
	if mode == "failed" {
		require.Error(t, err)
		require.False(t, store.hasPin, "retry must not reuse a never-served route")
		return
	}
	require.NoError(t, err)
	if mode == "concurrent" {
		require.Empty(t, store.upserts)
		require.Empty(t, store.usages, "a superseded response must not change the winning turn's usage")
		return
	}
	require.True(t, store.hasPin)
	require.Equal(t, winner, store.pin.Provider)
	require.Equal(t, rec.Header().Get(requestcontext.HeaderRouterModel), store.pin.Model)
}
