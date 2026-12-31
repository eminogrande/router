package policy_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/observability"
	"weave-os/router/internal/policyclient"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

const (
	soleCandidateModel = "deepseek/deepseek-v4-flash"
	openRouterProvider = providers.ProviderOpenRouter
)

func newOfflineScorerRouter(t *testing.T, deployed []string, available map[string]struct{}, decideErr error) (*policy.SidecarRouter, *scriptedDecider) {
	t.Helper()
	decider := &scriptedDecider{decide: func(policy.Query) (policy.Result, error) {
		return policy.Result{}, decideErr
	}}
	adapter := policy.NewSidecarRouter(
		policy.SidecarRouterConfig{Strategy: router.StrategyHMM},
		decider,
		policy.NewResolver(set(deployed...), available, catalogRosterID, policy.ProviderPolicy{}),
	)
	return adapter, decider
}

func quietContext() context.Context {
	return observability.WithLogger(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// TestSidecarRouterServesSoleEligibleCandidateWhenScorerIsOffline is the #168
// regression: a self-hosted router with exactly one fully eligible model and
// provider must still answer when its scorer is unreachable. Before the fix
// both outage shapes below surfaced as ErrStrategyUnavailable.
func TestSidecarRouterServesSoleEligibleCandidateWhenScorerIsOffline(t *testing.T) {
	refused := fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED)
	deadline := fmt.Errorf("policy sidecar decide: %w", context.DeadlineExceeded)
	outages := map[string]error{
		"connection refused":             refused,
		"deadline exceeded":              deadline,
		"cancellation inside the client": fmt.Errorf("policy sidecar retries exhausted: %w", context.Canceled),
		"sidecar unavailable error":      router.ErrStrategyUnavailable,
	}
	for name, outage := range outages {
		t.Run(name, func(t *testing.T) {
			adapter, decider := newOfflineScorerRouter(t,
				[]string{soleCandidateModel, "claude-sonnet-5"},
				set(openRouterProvider),
				outage,
			)
			req := router.Request{
				RequestedModel:       "auto",
				OrganizationID:       "org-1",
				InstallationID:       "installation-1",
				EnabledProviders:     set(openRouterProvider),
				Candidates:           router.Candidates{ExcludedModels: set("claude-sonnet-5")},
				EstimatedInputTokens: 1200,
			}

			decision, err := adapter.Route(quietContext(), req)
			require.NoError(t, err, "a sole eligible candidate must survive a scorer outage")
			assert.Equal(t, soleCandidateModel, decision.Model)
			assert.Equal(t, providers.ProviderOpenRouter, decision.Provider)
			assert.Equal(t, policy.OfflineScorerSoleCandidateReason, decision.Reason)
			assert.Equal(t, []string{soleCandidateModel}, decision.Metadata.CandidateModels)
			assert.Equal(t, providers.ProviderOpenRouter, decision.Metadata.CandidateProviders[soleCandidateModel])
			assert.Equal(t, soleCandidateModel, decision.Metadata.SelectedRosterArmID)
			assert.Empty(t, decision.Metadata.PolicyGroup, "no sidecar classification was produced")
			assert.Empty(t, decision.Metadata.PolicyArtifactSHA256, "no policy artifact was served")
			assert.False(t, decision.Metadata.PolicyPinHonoured)
			assert.False(t, decision.Metadata.RosterFailover)
			assert.Empty(t, decision.Metadata.RescueModels)
			assert.NotNil(t, decision.Metadata)
			assert.NotEmpty(t, decider.queries, "the scorer was consulted first")
		})
	}
}

// TestSidecarRouterOfflineScorerServesGatewayAlias covers the custom-binding
// case from #168/#179: a sole eligible model reachable only through the
// caller's gateway alias is served through that gateway, never a direct vendor.
func TestSidecarRouterOfflineScorerServesGatewayAlias(t *testing.T) {
	gateway := providers.ProviderAnthropicGateway
	adapter, _ := newOfflineScorerRouter(t,
		[]string{"claude-opus-5", "claude-sonnet-5"},
		set(providers.ProviderAnthropic, gateway),
		fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED),
	)
	req := router.Request{
		RequestedModel:   "auto",
		EnabledProviders: set(gateway),
		GatewayProviders: set(gateway),
		CustomBindings:   map[string][]string{"claude-opus-5": {gateway}},
	}

	decision, err := adapter.Route(quietContext(), req)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5", decision.Model)
	assert.Equal(t, gateway, decision.Provider, "gateway exclusivity and the alias binding are kept")
	assert.Equal(t, []string{"claude-opus-5"}, decision.Metadata.CandidateModels)
	assert.Equal(t, gateway, decision.Metadata.CandidateProviders["claude-opus-5"])
}

type offlineScorerFailureCase struct {
	deployed  []string
	available map[string]struct{}
	req       router.Request
	ctx       func() context.Context
	outage    error
	assertErr func(t *testing.T, err error)
}

func assertOfflineScorerFailsClosed(t *testing.T, cases map[string]offlineScorerFailureCase) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			outage := tc.outage
			if outage == nil {
				outage = fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED)
			}
			adapter, _ := newOfflineScorerRouter(t, tc.deployed, tc.available, outage)
			ctx := quietContext()
			if tc.ctx != nil {
				ctx = tc.ctx()
			}
			_, err := adapter.Route(ctx, tc.req)
			require.Error(t, err)
			if tc.assertErr != nil {
				tc.assertErr(t, err)
				return
			}
			switch {
			case policy.IsPolicyRejection(err):
				require.NotErrorIs(t, err, router.ErrStrategyUnavailable)
			default:
				require.ErrorIs(t, err, router.ErrStrategyUnavailable)
			}
		})
	}
}

func TestSidecarRouterOfflineScorerFallbackNeedsASoleEligibleCandidate(t *testing.T) {
	openRouter := set(openRouterProvider)
	assertOfflineScorerFailsClosed(t, map[string]offlineScorerFailureCase{
		"no eligible candidate": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, Candidates: router.Candidates{ExcludedModels: set(soleCandidateModel)}},
		},
		"several eligible candidates are ambiguous": {
			deployed:  []string{soleCandidateModel, "qwen/qwen3-next-80b-a3b-instruct"},
			available: openRouter,
			req:       router.Request{EnabledProviders: openRouter},
		},
		"the sole model is safety excluded": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{
				EnabledProviders: openRouter,
				Candidates:       router.Candidates{ExcludedModels: set(soleCandidateModel), SafetyExcludedModels: set(soleCandidateModel)},
			},
		},
		"the sole model is context overflowed": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, EstimatedInputTokens: catalog.ContextWindowFor(soleCandidateModel) + 1},
		},
		"the sole model is outside the client allowlist": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, Candidates: router.Candidates{AllowedModels: set("claude-sonnet-5")}},
		},
		"media the sole model cannot accept": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, TranslationRequirements: router.TranslationRequirements{Audio: true}},
		},
	})
}

func TestSidecarRouterOfflineScorerFallbackHonoursScorerAuthority(t *testing.T) {
	openRouter := set(openRouterProvider)
	assertOfflineScorerFailsClosed(t, map[string]offlineScorerFailureCase{
		"a sidecar status answer is never overridden": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req:    router.Request{EnabledProviders: openRouter},
			outage: fmt.Errorf("policy sidecar retries exhausted: %w", &policyclient.PolicyStatusError{Status: 400, Message: "no eligible candidates"}),
			assertErr: func(t *testing.T, err error) {
				t.Helper()
				require.ErrorIs(t, err, router.ErrStrategyUnavailable)
			},
		},
		"a sidecar 503 answer is never overridden": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req:    router.Request{EnabledProviders: openRouter},
			outage: fmt.Errorf("policy sidecar retries exhausted: %w", &policyclient.PolicyStatusError{Status: 503}),
		},
		"policy rejection is never overridden": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req:    router.Request{EnabledProviders: openRouter},
			outage: policy.ErrNoRoutableModels,
			assertErr: func(t *testing.T, err error) {
				t.Helper()
				require.True(t, policy.IsPolicyRejection(err))
				require.ErrorIs(t, err, policy.ErrNoRoutableModels)
			},
		},
		"caller cancellation is never softened": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter},
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			outage: fmt.Errorf("policy sidecar decide: %w", context.Canceled),
		},
	})
}

func TestSidecarRouterOfflineScorerFallbackHonoursCallerConstraints(t *testing.T) {
	openRouter := set(openRouterProvider)
	anthropic := set(providers.ProviderAnthropic)
	assertOfflineScorerFailsClosed(t, map[string]offlineScorerFailureCase{
		"hard pin mismatch is never overridden": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, ForceModel: "claude-sonnet-5"},
		},
		"forced cluster is never overridden": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, ForceCluster: "low"},
		},
		"cluster arm overrides are never bypassed": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, ClusterArmOverrides: map[string][]string{"low": {soleCandidateModel}}},
		},
		"shadow turns are never served from the fallback": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: openRouter, ShadowMode: true},
		},
		"a gateway key with no alias yields no candidate": {
			deployed: []string{soleCandidateModel}, available: set(openRouterProvider, providers.ProviderAnthropicGateway),
			req: router.Request{
				EnabledProviders: set(providers.ProviderAnthropicGateway),
				GatewayProviders: set(providers.ProviderAnthropicGateway),
				CustomBindings:   map[string][]string{},
			},
		},
		"the provider is not enabled for this caller": {
			deployed: []string{soleCandidateModel}, available: openRouter,
			req: router.Request{EnabledProviders: anthropic},
		},
	})
}

// TestSidecarRouterOfflineScorerFallbackHonoursPolicyPin makes sure a pinned
// policy artifact is never replaced by a Go-only decision: the pin's identity
// guarantees are the sidecar's to keep.
func TestSidecarRouterOfflineScorerFallbackHonoursPolicyPin(t *testing.T) {
	adapter, _ := newOfflineScorerRouter(t, []string{soleCandidateModel}, set(openRouterProvider),
		fmt.Errorf("policy sidecar retries exhausted: %w", syscall.ECONNREFUSED))
	ctx := router.WithPolicyPinRequest(quietContext(), router.PolicyPinRequest{
		Pin:        router.PolicyPin{ArtifactSHA256: strings.Repeat("a", 64), RosterSHA256: strings.Repeat("b", 64)},
		Authorized: true,
	})
	req := router.Request{EnabledProviders: set(openRouterProvider)}

	_, err := adapter.Route(ctx, req)
	require.Error(t, err)
	assert.NotErrorIs(t, err, router.ErrStrategyUnavailable, "a pinned turn cannot be served without the sidecar's identity")
}
