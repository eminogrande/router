package policy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

// Regression for #533: Go owns the catalog fact that a model reasons before it
// answers (router.CapReasoning). The scorer cannot hardcode model ids for
// that, so the candidate carries the fact on the wire and the request carries
// the caller's output cap for the short-budget ranking decision.
func TestResolverSendsReasoningCapabilityFromCatalog(t *testing.T) {
	const (
		reasoningModel    = "gpt-5.5"
		nonReasoningModel = "claude-haiku-4-5"
	)
	require.True(t, router.Lookup(reasoningModel).Supports(router.CapReasoning))
	require.False(t, router.Lookup(nonReasoningModel).Supports(router.CapReasoning))

	resolver := policy.NewResolver(
		set(reasoningModel, nonReasoningModel),
		set(providers.ProviderOpenAI, providers.ProviderAnthropic),
		catalogRosterID,
		policy.ManagedProviderPolicy(),
	)

	resolved := resolver.Resolve(router.Request{})
	byCatalogID := make(map[string]policy.Candidate, len(resolved.Candidates))
	for _, candidate := range resolved.Candidates {
		byCatalogID[candidate.CatalogID] = candidate
	}

	reasoning, ok := byCatalogID[reasoningModel]
	require.True(t, ok, "the reasoning catalog model must resolve")
	assert.True(t, reasoning.Capabilities.SupportsReasoning,
		"a CapReasoning catalog model must be flagged for the scorer")

	plain, ok := byCatalogID[nonReasoningModel]
	require.True(t, ok, "the non-reasoning catalog model must resolve")
	assert.False(t, plain.Capabilities.SupportsReasoning,
		"a model without CapReasoning must not be flagged as reasoning")
}

func TestSidecarRouterPassesRequestedMaxTokensToTheSidecarQuery(t *testing.T) {
	decider := &recordingPolicy{
		result: lowDecision(),
		preview: policy.PreviewResult{
			SchemaVersion:         policy.SchemaVersionV1,
			PolicyArtifactID:      "hmm-prod",
			PolicyArtifactSHA256:  "sha256:artifact",
			RosterSHA256:          "sha256:roster",
			HMMStateID:            7,
			HMMStatePath:          []int{2, 7},
			HMMStateProbabilities: []float64{0.01, 0.01, 0.05, 0.01, 0.01, 0.01, 0.1, 0.8},
			ClassOrder:            []string{"balanced"},
			ClassProbabilities:    map[string]float64{"balanced": 1.0},
			SelectedGroup:         "balanced",
			EligibleRosterIDs:     []string{"claude-haiku-4-5"},
			RankedFallback:        []policy.PreviewGroup{{Group: "balanced", Probability: 1.0, EligibleArms: []string{"claude-haiku-4-5"}}},
		},
	}
	adapter := newExpectedOutputTestRouter(decider).WithCapabilities(policy.Capabilities{SupportsPreview: true})

	_, err := adapter.Route(context.Background(), router.Request{RequestedMaxTokens: 512})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs)
	assert.Equal(t, 512, decider.query.RoutingKnobs.RequestedMaxTokens,
		"the caller's output cap must reach the sidecar as the ranking budget")

	_, err = adapter.PreviewRoute(context.Background(), router.Request{RequestedMaxTokens: 1024})
	require.NoError(t, err)
	require.NotNil(t, decider.previewQuery.RoutingKnobs)
	assert.Equal(t, 1024, decider.previewQuery.RoutingKnobs.RequestedMaxTokens,
		"the preview request must carry the same caller cap")
}

func TestSidecarRouterOmitsRequestedMaxTokensWhenCallerSendsNoCap(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	_, err := adapter.Route(context.Background(), router.Request{})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs)
	assert.Zero(t, decider.query.RoutingKnobs.RequestedMaxTokens,
		"no caller cap must stay an absent budget, not a zero cap")
}
