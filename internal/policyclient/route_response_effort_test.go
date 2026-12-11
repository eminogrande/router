package policyclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/policy"
)

func decideWithRoutePayload(t *testing.T, payload string) policy.Result {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()

	result, err := New(server.URL, server.Client(), 0).Decide(context.Background(), policy.Query{
		Candidates: []policy.Candidate{{
			RosterID:  "anthropic/claude-opus-4-8",
			CatalogID: "claude-opus-4-8",
			Provider:  providers.ProviderAnthropic,
		}},
	})
	require.NoError(t, err)
	return result
}

func TestClientDecideReadsSidecarThinkingEffort(t *testing.T) {
	result := decideWithRoutePayload(t, `{
		"schema_version": "policy_router_v1",
		"route_id": "route-effort",
		"selected_roster_id": "anthropic/claude-opus-4-8",
		"selected_provider": "anthropic",
		"score": 0.42,
		"effort": "high"
	}`)

	assert.Equal(t, "high", result.Effort)
}

func TestClientDecideCanonicalizesSidecarThinkingEffort(t *testing.T) {
	result := decideWithRoutePayload(t, `{
		"schema_version": "policy_router_v1",
		"route_id": "route-effort",
		"selected_roster_id": "anthropic/claude-opus-4-8",
		"effort": "Med"
	}`)

	assert.Equal(t, "medium", result.Effort)
}

func TestClientDecideDropsUnknownSidecarThinkingEffort(t *testing.T) {
	result := decideWithRoutePayload(t, `{
		"schema_version": "policy_router_v1",
		"route_id": "route-effort",
		"selected_roster_id": "anthropic/claude-opus-4-8",
		"effort": "turbo"
	}`)

	assert.Empty(t, result.Effort, "an unsendable effort level leaves the arm's own effort in charge")
}
