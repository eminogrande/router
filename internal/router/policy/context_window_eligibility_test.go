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

func windowEligibilityRouter(t *testing.T, models []string, available ...string) *policy.SidecarRouter {
	t.Helper()
	return policy.NewSidecarRouter(
		policy.SidecarRouterConfig{Strategy: router.StrategyHMM},
		&recordingPolicy{},
		policy.NewResolver(set(models...), set(available...), catalogRosterID, policy.ManagedProviderPolicy()),
	)
}

func TestSidecarRouterReportsMissingProviderWhenNoWindowExcludedModelHadABinding(t *testing.T) {
	adapter := windowEligibilityRouter(t, []string{"claude-opus-4-8", "gpt-5.5"},
		providers.ProviderAnthropic, providers.ProviderOpenAI)
	oversized := catalog.ContextWindowFor("claude-opus-4-8") + 1

	for name, req := range map[string]router.Request{
		"estimated size": {
			EnabledProviders:     set(providers.ProviderGoogle),
			EstimatedInputTokens: oversized,
		},
		"prefiltered size": {
			EnabledProviders: set(providers.ProviderGoogle),
			Candidates: router.Candidates{
				ExcludedModels:              set("claude-opus-4-8"),
				ContextWindowExcludedModels: set("claude-opus-4-8"),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := adapter.Route(context.Background(), req)

			require.ErrorIs(t, err, policy.ErrNoProviderCredentials,
				"a model dropped for size that no provider could have served is a credential problem")
			require.ErrorIs(t, err, policy.ErrNoRoutableModels)
			require.NotErrorIs(t, err, policy.ErrContextWindowExceeded,
				"compaction cannot fix a deployment whose providers are all gone")
		})
	}
}

func TestSidecarRouterReportsContextWindowWhenEveryServableModelIsTooSmall(t *testing.T) {
	adapter := windowEligibilityRouter(t, []string{"claude-opus-4-8", "claude-sonnet-4-6"}, providers.ProviderAnthropic)

	_, err := adapter.Route(context.Background(), router.Request{
		EstimatedInputTokens: catalog.ContextWindowFor("claude-opus-4-8") + 1,
	})

	require.ErrorIs(t, err, policy.ErrContextWindowExceeded,
		"both models have a binding and both windows are too small, so the client must compact")
	require.NotErrorIs(t, err, policy.ErrNoProviderCredentials)
	require.NotErrorIs(t, err, policy.ErrNoRoutableModels)
}

func TestSidecarRouterKeepsContextWindowWhenOneWindowExcludedModelWasServable(t *testing.T) {
	adapter := windowEligibilityRouter(t, []string{"claude-opus-4-8", "gpt-5.5"},
		providers.ProviderAnthropic, providers.ProviderOpenAI)

	_, err := adapter.Route(context.Background(), router.Request{
		EnabledProviders:     set(providers.ProviderAnthropic),
		EstimatedInputTokens: catalog.ContextWindowFor("claude-opus-4-8") + 1,
	})

	require.ErrorIs(t, err, policy.ErrContextWindowExceeded,
		"one servable model was dropped for size alone, which compaction can fix")
	require.NotErrorIs(t, err, policy.ErrNoProviderCredentials)
}
