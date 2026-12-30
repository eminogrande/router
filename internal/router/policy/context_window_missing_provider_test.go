package policy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

func TestSidecarRouterReportsMissingProviderWhenEveryModelIsWindowExcluded(t *testing.T) {
	const (
		opus   = "claude-opus-4-8"
		sonnet = "claude-sonnet-4-6"
	)
	oversized := catalog.ContextWindowFor(opus) + 1
	require.GreaterOrEqual(t, oversized, catalog.ContextWindowFor(sonnet),
		"test premise: the oversized request exceeds every deployed model's window")

	resolver := policy.NewResolver(
		set(opus, sonnet),
		set(providers.ProviderAnthropic),
		catalogRosterID,
		policy.ManagedProviderPolicy(),
	)
	adapter := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: router.StrategyHMM}, &recordingPolicy{}, resolver)

	missingProvider := map[string]router.Request{
		"estimated size": {
			EnabledProviders:     set(providers.ProviderGoogle),
			EstimatedInputTokens: oversized,
		},
		"prefiltered size": {
			EnabledProviders: set(providers.ProviderGoogle),
			Candidates: router.Candidates{
				ExcludedModels:              set(opus, sonnet),
				ContextWindowExcludedModels: set(opus, sonnet),
			},
		},
		"small request": {
			EnabledProviders: set(providers.ProviderGoogle),
		},
	}
	for name, req := range missingProvider {
		t.Run(name, func(t *testing.T) {
			resolved := resolver.Resolve(req)
			require.Empty(t, resolved.Candidates)
			for _, id := range []string{opus, sonnet} {
				require.Contains(t, resolved.Diagnostics, policy.Diagnostic{
					CatalogID: id, RosterID: id, Reason: policy.ExclusionNoProvider,
				})
			}

			_, err := adapter.Route(context.Background(), req)
			require.ErrorIs(t, err, policy.ErrNoProviderCredentials,
				"no enabled provider can serve any deployed model at any request size")
			require.ErrorIs(t, err, policy.ErrNoRoutableModels)
			require.NotErrorIs(t, err, policy.ErrContextWindowExceeded,
				"compaction cannot fix a deployment with no serving provider")
		})
	}

	t.Run("oversized with an enabled serving provider", func(t *testing.T) {
		req := router.Request{
			EnabledProviders:     set(providers.ProviderAnthropic),
			EstimatedInputTokens: oversized,
		}
		resolved := resolver.Resolve(req)
		require.Empty(t, resolved.Candidates)
		for _, id := range []string{opus, sonnet} {
			require.Contains(t, resolved.Diagnostics, policy.Diagnostic{
				CatalogID: id, RosterID: id, Reason: policy.ExclusionContextWindow,
			})
			require.NotContains(t, resolved.Diagnostics, policy.Diagnostic{
				CatalogID: id, RosterID: id, Reason: policy.ExclusionNoProvider,
			})
		}

		_, err := adapter.Route(context.Background(), req)
		require.ErrorIs(t, err, policy.ErrContextWindowExceeded)
		require.NotErrorIs(t, err, policy.ErrNoProviderCredentials)
		require.NotErrorIs(t, err, policy.ErrNoRoutableModels)
	})
}
