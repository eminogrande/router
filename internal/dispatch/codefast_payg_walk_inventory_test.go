package dispatch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

// The rescue walk must reach every callable route, so it ignores the
// explicit-model-only flag. #625 removes the proprietary CodeFast PAYG route
// instead of adding a walk filter: the walk keeps its never-stop shape, and the
// route it could have dialed no longer exists.
//
// These tests pin the retention side (both Unlimited accounts and the verified
// open-model PAYG lane stay dispatchable) and the pool isolation the walk relies
// on. The removal itself is pinned by the catalog and registration inventories.

func codeFastKeyedProviders() map[string]struct{} {
	keyed := map[string]struct{}{}
	for _, provider := range []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
		providers.ProviderCodeFastPAYGOpenAI,
	} {
		keyed[provider] = struct{}{}
	}
	return keyed
}

func TestForcedWalkKeepsBothUnlimitedAccounts(t *testing.T) {
	t.Parallel()
	decision := router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI}
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 decision,
		DeploymentKeyedProviders: codeFastKeyedProviders(),
		UserForced:               true,
	})
	seen := map[string]struct{}{}
	for _, binding := range bindings {
		seen[binding.Provider] = struct{}{}
	}
	for _, provider := range []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	} {
		assert.Contains(t, seen, provider, "both Unlimited accounts stay reachable on a forced walk")
	}
	assert.NotContains(t, seen, providers.ProviderCodeFastPAYGOpenAI,
		"an Unlimited decision never spends the metered balance")
}

func TestExplicitOpenModelPAYGDecisionStaysDispatchable(t *testing.T) {
	t.Parallel()
	decision := router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastPAYGOpenAI}
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 decision,
		DeploymentKeyedProviders: codeFastKeyedProviders(),
		UserForced:               true,
	})
	require.Len(t, bindings, 1, "the metered lane serves only its own explicit decision")
	assert.Equal(t, providers.ProviderCodeFastPAYGOpenAI, bindings[0].Provider)
	assert.Equal(t, "kimi-k3.1-pro", bindings[0].UpstreamID)
}

func TestForcedWalkNeverSpendsPAYGOnANonPAYGDecision(t *testing.T) {
	t.Parallel()
	keyed := codeFastKeyedProviders()
	for _, model := range catalog.Models {
		for _, decisionProvider := range []string{
			model.PrimaryProvider(),
			providers.ProviderCodeFastUnlimitedOpenAI,
			providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderCodeFastUnlimitedOpenAI2,
			providers.ProviderCodeFastUnlimitedAnthropic2,
		} {
			bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
				Decision:                 router.Decision{Model: model.ID, Provider: decisionProvider},
				DeploymentKeyedProviders: keyed,
				UserForced:               true,
			})
			for _, binding := range bindings {
				assert.NotEqual(t, providers.CodeFastPoolPAYG, providers.CodeFastBillingPool(binding.Provider),
					"a non-PAYG decision must not reach the metered CodeFast pool: %s via %s", model.ID, decisionProvider)
			}
		}
	}
}
