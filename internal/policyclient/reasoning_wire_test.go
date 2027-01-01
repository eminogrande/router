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

// Wiring regression for #533: the scorer needs two facts Go owns to reserve
// reasoning tokens and avoid a length-exhausted empty answer on a short cap:
// the candidate's CapReasoning flag and the caller's max_tokens ceiling.
type capturedReasoningRoute struct {
	RoutingKnobs struct {
		ExpectedOutputTokens *int `json:"expected_output_tokens"`
		MaxTokens            *int `json:"max_tokens"`
	} `json:"routing_knobs"`
	Candidates []struct {
		CatalogID    string `json:"catalog_id"`
		Capabilities struct {
			SupportsReasoning bool `json:"supports_reasoning"`
		} `json:"capabilities"`
	} `json:"candidates"`
}

func newReasoningWireRouter(t *testing.T) (*policy.SidecarRouter, *capturedReasoningRoute) {
	t.Helper()
	got := &capturedReasoningRoute{}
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
			modelSet("gpt-5.5", "claude-haiku-4-5"),
			modelSet(providers.ProviderOpenAI, providers.ProviderAnthropic),
			func(model catalog.Model) string { return model.ID },
			policy.ManagedProviderPolicy(),
		),
	)
	return adapter, got
}

func TestPolicyRouteRequestCarriesReasoningCapability(t *testing.T) {
	adapter, got := newReasoningWireRouter(t)

	_, err := adapter.Route(context.Background(), router.Request{RequestedMaxTokens: 512})
	require.NoError(t, err)

	byCatalogID := make(map[string]bool, len(got.Candidates))
	for _, candidate := range got.Candidates {
		byCatalogID[candidate.CatalogID] = candidate.Capabilities.SupportsReasoning
	}
	require.Contains(t, byCatalogID, "gpt-5.5")
	require.Contains(t, byCatalogID, "claude-haiku-4-5")
	assert.True(t, byCatalogID["gpt-5.5"],
		"a CapReasoning candidate must reach the sidecar flagged as reasoning")
	assert.False(t, byCatalogID["claude-haiku-4-5"],
		"a non-reasoning candidate must reach the sidecar unflagged")
}

func TestPolicyRouteRequestCarriesCallerMaxTokens(t *testing.T) {
	adapter, got := newReasoningWireRouter(t)

	_, err := adapter.Route(context.Background(), router.Request{RequestedMaxTokens: 512})
	require.NoError(t, err)
	require.NotNil(t, got.RoutingKnobs.MaxTokens,
		"the caller's cap must reach the sidecar for short-budget ranking")
	assert.Equal(t, 512, *got.RoutingKnobs.MaxTokens)
	require.NotNil(t, got.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 512, *got.RoutingKnobs.ExpectedOutputTokens,
		"the derived expected output length keeps precedence and is unchanged")
}

func TestPolicyRouteRequestOmitsAbsentCallerMaxTokens(t *testing.T) {
	adapter, got := newReasoningWireRouter(t)

	_, err := adapter.Route(context.Background(), router.Request{})
	require.NoError(t, err)
	assert.Nil(t, got.RoutingKnobs.MaxTokens,
		"a caller that sends no cap must not be treated as a short budget")
}
