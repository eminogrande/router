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

// Regression for #533: an ordinary turn carries no routing override, so Go
// priced every reply at zero output tokens and the scorer fell back to a flat
// 512 for everybody. Go must derive the reply length it expects from the
// evidence it already trusts and pass it to the sidecar.
//
// The estimator is deliberately conservative:
//
//   - an explicit override wins, including zero, and is passed through
//     unchanged so the scorer's documented handling of a malformed value
//     still applies;
//   - the previous turn's served output length (a non-positive value is no
//     evidence) is the best predictor for the next turn of the same session;
//   - the caller's own cap bounds the estimate, because the reply cannot be
//     longer than the cap the caller sent;
//   - a turn with no evidence keeps the documented 512 fallback so it is
//     priced exactly as before.
//
// This is the length the scorer prices the turn with. Go's own cost and
// context-fit estimate stays untouched: eligibility stays a Go-owned
// decision and keeps its existing output reserve.
func newExpectedOutputTestRouter(decider *recordingPolicy) *policy.SidecarRouter {
	return policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, decider,
		policy.NewResolver(set("claude-haiku-4-5", "claude-sonnet-5"), set(providers.ProviderAnthropic), catalogRosterID, policy.ManagedProviderPolicy()))
}

func lowDecision() policy.Result {
	return policy.Result{
		SchemaVersion: policy.SchemaVersionV1,
		Model:         "claude-haiku-4-5",
		Provider:      providers.ProviderAnthropic,
		PolicyGroup:   "low",
	}
}

func TestSidecarRouterDerivesExpectedOutputTokensForOrdinaryTurns(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	prior := 4000
	_, err := adapter.Route(context.Background(), router.Request{
		Session: router.SessionView{
			PolicyTurnContext: &router.PolicyTurnContext{PriorOutputTokens: &prior},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs, "an ordinary turn must reach the sidecar with an expected output length")
	require.NotNil(t, decider.query.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 4000, *decider.query.RoutingKnobs.ExpectedOutputTokens,
		"the previous turn's served output length is the best predictor for this turn")
}

func TestSidecarRouterKeepsExplicitExpectedOutputTokensOverride(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	override := 0
	prior := 4000
	_, err := adapter.Route(context.Background(), router.Request{
		RoutingKnobs: &router.Overrides{ExpectedOutputTokens: &override},
		Session: router.SessionView{
			PolicyTurnContext: &router.PolicyTurnContext{PriorOutputTokens: &prior},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs)
	require.NotNil(t, decider.query.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 0, *decider.query.RoutingKnobs.ExpectedOutputTokens,
		"an explicit override wins, including zero")
}

func TestSidecarRouterBoundsExpectedOutputTokensByCallerCap(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	_, err := adapter.Route(context.Background(), router.Request{RequestedMaxTokens: 256})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs)
	require.NotNil(t, decider.query.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 256, *decider.query.RoutingKnobs.ExpectedOutputTokens,
		"the reply cannot be longer than the cap the caller sent")
}

func TestExpectedOutputTokensDerivation(t *testing.T) {
	override := 0
	negative := -5
	prior := 4000
	zeroPrior := 0
	cases := []struct {
		name               string
		knobs              *router.Overrides
		turn               *router.PolicyTurnContext
		requestedMaxTokens int
		want               int
	}{
		{
			name: "no evidence keeps the documented fallback",
			want: policy.DefaultExpectedOutputTokens,
		},
		{
			name:               "the caller's cap bounds a turn without evidence",
			requestedMaxTokens: 256,
			want:               256,
		},
		{
			name:               "a cap above the fallback does not raise it",
			requestedMaxTokens: 8192,
			want:               policy.DefaultExpectedOutputTokens,
		},
		{
			name:               "a malformed negative cap is no cap",
			requestedMaxTokens: -1,
			want:               policy.DefaultExpectedOutputTokens,
		},
		{
			name: "the observed previous reply is used",
			turn: &router.PolicyTurnContext{PriorOutputTokens: &prior},
			want: 4000,
		},
		{
			name:               "the cap bounds the observed previous reply",
			turn:               &router.PolicyTurnContext{PriorOutputTokens: &prior},
			requestedMaxTokens: 1024,
			want:               1024,
		},
		{
			name: "an empty previous reply is no evidence",
			turn: &router.PolicyTurnContext{PriorOutputTokens: &zeroPrior},
			want: policy.DefaultExpectedOutputTokens,
		},
		{
			name:  "an explicit override wins over the observed reply",
			knobs: &router.Overrides{ExpectedOutputTokens: &override},
			turn:  &router.PolicyTurnContext{PriorOutputTokens: &prior},
			want:  0,
		},
		{
			name:  "an explicit override is passed through unchanged",
			knobs: &router.Overrides{ExpectedOutputTokens: &negative},
			want:  -5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := policy.ExpectedOutputTokens(tc.knobs, tc.turn, tc.requestedMaxTokens)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSidecarRouterDerivesExpectedOutputTokensForPreview(t *testing.T) {
	decider := &recordingPolicy{preview: policy.PreviewResult{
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
	}}
	adapter := newExpectedOutputTestRouter(decider).WithCapabilities(policy.Capabilities{SupportsPreview: true})

	_, err := adapter.PreviewRoute(context.Background(), router.Request{RequestedMaxTokens: 256})
	require.NoError(t, err)
	require.NotNil(t, decider.previewQuery.RoutingKnobs)
	require.NotNil(t, decider.previewQuery.RoutingKnobs.ExpectedOutputTokens)
	assert.Equal(t, 256, *decider.previewQuery.RoutingKnobs.ExpectedOutputTokens)
}

func TestSidecarRouterKeepsOtherRoutingKnobsWhenDerivingOutputLength(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	qualityBias := 0.9
	_, err := adapter.Route(context.Background(), router.Request{
		RoutingKnobs: &router.Overrides{QualityBias: &qualityBias},
	})
	require.NoError(t, err)
	require.NotNil(t, decider.query.RoutingKnobs)
	assert.Equal(t, &qualityBias, decider.query.RoutingKnobs.QualityBias,
		"deriving the output length must not drop the other routing knobs")
}

func TestSidecarRouterLeavesGoCostEstimateUnchanged(t *testing.T) {
	decider := &recordingPolicy{result: lowDecision()}
	adapter := newExpectedOutputTestRouter(decider)

	_, err := adapter.Route(context.Background(), router.Request{
		EstimatedInputTokens: 1000,
		RequestedMaxTokens:   256,
	})
	require.NoError(t, err)
	require.NotEmpty(t, decider.query.Candidates)
	candidate := decider.query.Candidates[0]
	require.Positive(t, candidate.InputUSDPer1M)
	assert.InDelta(t, 1000*candidate.InputUSDPer1M/1_000_000, candidate.EstimatedCostUSD, 1e-12,
		"Go's own cost estimate still prices the output at zero for an ordinary turn")
}
