package catalog_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

// The proprietary CodeFast PAYG route served closed-source Claude models from the
// prepaid balance. #625 removes that surface from the fork: the catalog must not
// carry a closed-source model on a CodeFast PAYG provider, so a paid Auto turn
// can never reach a proprietary model through the metered CodeFast lane.
//
// The retention side is pinned here too: both Unlimited accounts stay bound to the
// included open roster, and the verified open-model PAYG lane stays explicit-model
// only.

func TestCodeFastPAYGBindingsExistOnlyOnOpenModels(t *testing.T) {
	t.Parallel()
	require.True(t, providers.IsRetired(providers.ProviderCodeFastPAYGAnthropic),
		"the retired proprietary PAYG route is retired, so stale references are filtered")
	for _, model := range catalog.Models {
		for _, binding := range model.Providers {
			if providers.CodeFastBillingPool(binding.Provider) != providers.CodeFastPoolPAYG {
				continue
			}
			assert.Equal(t, catalog.SourceOpenSource, model.Source,
				"a proprietary model must not carry a CodeFast PAYG binding: %s on %s", model.ID, binding.Provider)
			assert.True(t, binding.ForceModelOnly,
				"a CodeFast PAYG binding stays explicit-model only: %s on %s", model.ID, binding.Provider)
			assert.False(t, binding.CodeFastIncluded,
				"a CodeFast PAYG binding is metered, never included: %s on %s", model.ID, binding.Provider)
		}
	}
}

func TestCodeFastPAYGOpenModelsStayBound(t *testing.T) {
	t.Parallel()
	for id, upstream := range map[string]string{
		"moonshotai/kimi-k3.1":         "kimi-k3.1-pro",
		"deepseek/deepseek-v4.1-flash": "deepseek-v4.1-flash-1017",
	} {
		binding, ok := catalog.BindingFor(id, providers.ProviderCodeFastPAYGOpenAI)
		require.True(t, ok, "verified open-model PAYG stays bound: %s", id)
		assert.True(t, binding.ForceModelOnly, id)
		assert.Equal(t, upstream, binding.UpstreamID, id)
	}
}

func TestCodeFastUnlimitedBindingsSurviveForBothAccounts(t *testing.T) {
	t.Parallel()
	roster := catalog.CodeFastSponsorModels()
	require.NotEmpty(t, roster)
	for _, id := range roster {
		model, ok := catalog.ByID(id)
		require.True(t, ok, id)
		// The roster is operator-approved by ID and is not the open pool: a model
		// whose weights are unpublished (qwen/qwen4-max) may stay here while the
		// open-pool gate in open_weights_evidence_test.go keeps it out of Max and
		// verified included funding.
		require.NotEqual(t, catalog.SourceUnknown, model.Source, id)
		for _, provider := range []string{
			providers.ProviderCodeFastUnlimitedOpenAI,
			providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderCodeFastUnlimitedOpenAI2,
			providers.ProviderCodeFastUnlimitedAnthropic2,
		} {
			binding, found := catalog.BindingFor(id, provider)
			require.True(t, found, "both Unlimited accounts stay bound: %s on %s", id, provider)
			assert.True(t, binding.CodeFastIncluded, "%s on %s", id, provider)
			assert.False(t, binding.ForceModelOnly, "%s on %s", id, provider)
			assert.Equal(t, providers.CodeFastPoolUnlimited, providers.CodeFastBillingPool(provider), provider)
		}
	}
}

// A refresh (a discovered binding row from the lifecycle actor) must not
// reintroduce a proprietary CodeFast PAYG binding for a closed-source model.
func TestDiscoveredRefreshCannotBindProprietaryCodeFastPAYG(t *testing.T) {
	t.Parallel()
	for _, model := range catalog.Models {
		if model.Source == catalog.SourceOpenSource {
			continue
		}
		for _, binding := range model.Providers {
			assert.NotEqual(t, providers.CodeFastPoolPAYG, providers.CodeFastBillingPool(binding.Provider),
				"a closed model must not reach the CodeFast PAYG pool: %s on %s", model.ID, binding.Provider)
		}
	}
}
