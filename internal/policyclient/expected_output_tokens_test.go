package policyclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

// Wiring regression for #533: Go derived the reply length it expects for a
// turn, and the sidecar must receive it as routing_knobs.expected_output_tokens.
// Without it the scorer falls back to a flat 512 for every turn.
//
// The chain under test is the production one: a router.Request carries the
// caller's cap or the observed previous reply, the policy router derives the
// expected output length and the policy client puts it on the wire.
func newExpectedOutputWireRouter(t *testing.T) (*policy.SidecarRouter, *routeRequest) {
	t.Helper()
	got := &routeRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		assert.Equal(t, "/route", request.URL.Path)
		assert.NoError(t, json.NewDecoder(request.Body).Decode(got))
		_ = json.NewEncoder(w).Encode(routeResponse{
			SchemaVersion:        policy.SchemaVersionV1,
			RouteID:              "route-1",
			SelectedRosterID:     "claude-haiku-4-5",
			SelectedProvider:     providers.ProviderAnthropic,
			PolicyGroup:          "low",
			PolicyArtifactID:     "hmm-prod",
			PolicyArtifactSHA256: "sha256:abc",
			RosterVersion:        "roster-v2",
		})
	}))
	t.Cleanup(server.Close)

	client := New(server.URL, server.Client(), 0)
	adapter := policy.NewSidecarRouter(
		policy.SidecarRouterConfig{Strategy: router.StrategyHMM},
		client,
		policy.NewResolver(
			modelSet("claude-haiku-4-5"),
			modelSet(providers.ProviderAnthropic),
			func(model catalog.Model) string { return model.ID },
			policy.ManagedProviderPolicy(),
		),
	)
	return adapter, got
}

func TestPolicyRouteRequestCarriesDerivedExpectedOutputTokens(t *testing.T) {
	adapter, got := newExpectedOutputWireRouter(t)

	_, err := adapter.Route(context.Background(), router.Request{RequestedMaxTokens: 256})
	require.NoError(t, err)
	require.NotNil(t, got.RoutingKnobs)
	require.NotNil(t, got.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 256, *got.RoutingKnobs.ExpectedOutputTokens,
		"the caller's cap must reach the sidecar as the expected output length")
}

func TestPolicyRouteRequestKeepsExplicitExpectedOutputTokensOverride(t *testing.T) {
	adapter, got := newExpectedOutputWireRouter(t)

	override := 0
	_, err := adapter.Route(context.Background(), router.Request{
		RoutingKnobs: &router.Overrides{ExpectedOutputTokens: &override},
	})
	require.NoError(t, err)
	require.NotNil(t, got.RoutingKnobs)
	require.NotNil(t, got.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 0, *got.RoutingKnobs.ExpectedOutputTokens,
		"an explicit override reaches the sidecar unchanged, including zero")
}

func TestPolicyRouteRequestSendsExpectedOutputTokensForOrdinaryTurn(t *testing.T) {
	adapter, got := newExpectedOutputWireRouter(t)

	prior := 4000
	_, err := adapter.Route(context.Background(), router.Request{
		Session: router.SessionView{
			PolicyTurnContext: &router.PolicyTurnContext{PriorOutputTokens: &prior},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, got.RoutingKnobs)
	require.NotNil(t, got.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 4000, *got.RoutingKnobs.ExpectedOutputTokens,
		"the observed previous reply reaches the sidecar as the expected output length")
}

func modelSet(values ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}
