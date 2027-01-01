package catalog

import (
	"slices"
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodeFastRecoveryIsBindingScoped(t *testing.T) {
	t.Parallel()
	for provider, id := range map[string]string{
		providers.ProviderCodeFastCodex: "gpt-6.3-astra",
		providers.ProviderCodeFastNova:  "claude-fable-5-2",
	} {
		model, ok := ByID(id)
		require.True(t, ok)
		require.Equal(t, SourceClosedSource, model.Source)
		binding, ok := BindingFor(id, provider)
		require.True(t, ok)
		require.True(t, binding.DirectFailover)
		require.Contains(t, ServingProviders(id, model.PrimaryProvider()), provider)
		require.Contains(t, AutoRecoveryModels(map[string]struct{}{provider: {}}), id)
		require.NotContains(t, AutoRecoveryModels(map[string]struct{}{model.PrimaryProvider(): {}}), id)
	}
	require.False(t, ProviderBinding{DirectFailover: true}.AllowsAutoRecovery(SourceClosedSource))
}

func TestCodeFastPAYGBindingsRequireExplicitModelChoice(t *testing.T) {
	t.Parallel()
	for id, upstream := range map[string]string{
		"moonshotai/kimi-k3.1":         "kimi-k3.1-pro",
		"deepseek/deepseek-v4.1-flash": "deepseek-v4.1-flash-1017",
		"qwen/qwen4-max":               "qwen4-max",
	} {
		binding, ok := BindingFor(id, providers.ProviderCodeFastPAYGOpenAI)
		require.True(t, ok, id)
		require.True(t, binding.ForceModelOnly, id)
		require.False(t, binding.CodeFastIncluded, id)
		require.Equal(t, upstream, binding.UpstreamID, id)
		_, ok = BindingFor(id, providers.ProviderCodeFastPAYGAnthropic)
		require.False(t, ok, "PAYG must not invent non-Claude model entitlements: %s", id)
	}
}

// #625 removed the proprietary CodeFast PAYG route, so no catalog model carries
// it any more. The name is the retired constant, which keeps the assertion
// meaningful now that the route is gone from the registry.
func TestNoCatalogModelCarriesTheRetiredProprietaryPAYGRoute(t *testing.T) {
	const retired = providers.ProviderCodeFastPAYGAnthropic
	for _, model := range Models {
		_, found := BindingFor(model.ID, retired)
		require.False(t, found, "the retired proprietary PAYG route must not bind %s", model.ID)
		for _, binding := range model.Providers {
			require.NotEqual(t, retired, binding.Provider, model.ID)
		}
	}
	require.False(t, providers.IsCodeFastBillingProvider(retired),
		"the retired proprietary PAYG route is no longer a billing provider")
	require.True(t, providers.IsRetired(retired),
		"the retired proprietary PAYG route is retired, so stale references are filtered")
}

func TestCodeFastUnlimitedPrimaryBindingKeepsPaidListPricing(t *testing.T) {
	for id, want := range map[string]Pricing{
		"moonshotai/kimi-k3.1":              {InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10},
		"deepseek/deepseek-v4.1-flash":      {InputUSDPer1M: 0.220, OutputUSDPer1M: 0.660, CacheReadMultiplier: 0.007 / 0.220},
		"deepseek/deepseek-v4.1-flash-1214": {InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadMultiplier: 0.003 / 0.15},
		"z-ai/glm-5.4":                      {InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400},
		"qwen/qwen4-max":                    {InputUSDPer1M: 1.413, OutputUSDPer1M: 4.240, CacheReadMultiplier: 0.071 / 1.413},
	} {
		model, ok := ByID(id)
		require.True(t, ok, id)
		require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, model.Providers[0].Provider, id)
		got, ok := PrimaryPriceFor(id)
		require.True(t, ok, id)
		assert.Equal(t, want, got, id)
		assert.Equal(t, want, AllPrimaryPricing()[id], id)
	}
}

func TestCodeFastSponsorRosterIsOnlyTheApprovedDeclarations(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{
		"deepseek/deepseek-v4.1-flash",
		"moonshotai/kimi-k3.1",
		"qwen/qwen4-max",
		"z-ai/glm-5.4",
	}, CodeFastSponsorModels())
	require.NotContains(t, CodeFastSponsorModels(), "deepseek/deepseek-v4.1-flash-1214")
	require.Contains(t, CodeFastModels(), "deepseek/deepseek-v4.1-flash-1214")
}

// TestCodeFastUnlimitedBindsExactDeepSeek1214Build pins the exact included build on
// the canonical dated model, not on the 1017 alias, and keeps the paid Fireworks price
// as the reported primary price. #304.
func TestCodeFastUnlimitedBindsExactDeepSeek1214Build(t *testing.T) {
	t.Parallel()
	const id = "deepseek/deepseek-v4.1-flash-1214"
	model, ok := ByID(id)
	require.True(t, ok)
	assert.True(t, model.HMMTarget, "the canonical roster model keeps its selection metadata")
	assert.Equal(t, 1_048_576, model.ContextWindow)
	assert.Equal(t, 131_072, model.MaxOutputTokens)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, model.Providers[0].Provider)
	assert.False(t, model.ForceModelOnly)
	for _, provider := range []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic} {
		binding, found := BindingFor(id, provider)
		require.True(t, found, "%s on %s", id, provider)
		assert.True(t, binding.CodeFastIncluded, id)
		assert.False(t, binding.ForceModelOnly, id)
		assert.Equal(t, "deepseek-v4.1-flash-1214", binding.UpstreamID, id)
		assert.InDelta(t, 0.01, binding.Price.InputUSDPer1M, 1e-9, id)
		assert.InDelta(t, 0.01, binding.Price.OutputUSDPer1M, 1e-9, id)
	}
	for _, provider := range []string{providers.ProviderCodeFastPAYGOpenAI, providers.ProviderCodeFastPAYGAnthropic, providers.ProviderOpenAIGateway} {
		_, found := BindingFor(id, provider)
		assert.False(t, found, "no paid fallback or invented legacy entitlement for %s on %s", id, provider)
	}
	fireworks, found := BindingFor(id, providers.ProviderFireworks)
	require.True(t, found)
	assert.Equal(t, "accounts/fireworks/models/deepseek-v4p1-flash-1214", fireworks.UpstreamID)
	assert.Equal(t, Pricing{InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadMultiplier: 0.003 / 0.15}, fireworks.Price)
	alias, ok := ByID("deepseek/deepseek-v4.1-flash")
	require.True(t, ok)
	for _, binding := range alias.Providers {
		assert.NotEqual(t, "deepseek-v4.1-flash-1214", binding.UpstreamID, "the 1017 alias must stay on the 1017 build")
	}
	synthetic, ok := ByID("synthetic/deepseek-v4.1-flash-1214")
	require.True(t, ok)
	assert.Equal(t, providers.ProviderSynthetic, synthetic.Providers[0].Provider)
	assert.False(t, synthetic.Providers[0].CodeFastIncluded)
}

func TestCodeFastUnlimitedBindings(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"moonshotai/kimi-k3.1":              "kimi-k3.1-pro",
		"deepseek/deepseek-v4.1-flash":      "deepseek-v4.1-flash-1017",
		"deepseek/deepseek-v4.1-flash-1214": "deepseek-v4.1-flash-1214",
		"z-ai/glm-5.4":                      "glm-5.4",
		"qwen/qwen4-max":                    "qwen4-max",
	}
	require.Len(t, CodeFastModels(), len(want))
	for id, upstream := range want {
		require.Contains(t, CodeFastModels(), id)
		model, ok := ByID(id)
		require.True(t, ok, id)
		require.False(t, providers.IsGateway(model.PrimaryProvider()), id)
		for _, provider := range []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic} {
			binding, found := BindingFor(id, provider)
			require.True(t, found, "%s on %s", id, provider)
			require.True(t, binding.CodeFastIncluded, id)
			require.False(t, binding.ForceModelOnly, id)
			assert.Equal(t, upstream, binding.UpstreamID, id)
			assert.InDelta(t, 0.01, binding.Price.InputUSDPer1M, 1e-9, id)
			assert.InDelta(t, 0.01, binding.Price.OutputUSDPer1M, 1e-9, id)
		}
		if legacy, found := BindingFor(id, providers.ProviderOpenAIGateway); found {
			require.False(t, legacy.CodeFastIncluded, "a generic gateway binding must not inherit unlimited sponsorship")
		} else {
			require.Equal(t, "deepseek/deepseek-v4.1-flash-1214", id, "only the exact 1214 build has no legacy gateway binding")
		}

		preferred, found := ResolveBinding(id, map[string]struct{}{
			providers.ProviderCodeFastUnlimitedOpenAI:    {},
			providers.ProviderCodeFastUnlimitedAnthropic: {},
			providers.ProviderCodeFastPAYGOpenAI:         {},
			providers.ProviderOpenAIGateway:              {},
			providers.ProviderOpenRouter:                 {},
			providers.ProviderFireworks:                  {},
			providers.ProviderDeepInfra:                  {},
			providers.ProviderMakora:                     {},
		})
		require.True(t, found, id)
		require.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, preferred.Provider, id)
	}
}

// TestCodeFastSecondUnlimitedKeyAppendsAfterEveryExistingBinding pins #527: the
// optional second Unlimited account mirrors the primary's upstream, price and
// included marker, and trails every existing binding so no existing binding index
// moves. While CODEFAST_API_KEY_2 is unset the provider is never deployment-keyed,
// so the appended bindings stay inert.
func TestCodeFastSecondUnlimitedKeyAppendsAfterEveryExistingBinding(t *testing.T) {
	t.Parallel()
	existing := map[string][]string{
		"deepseek/deepseek-v4.1-flash": {
			providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderFireworks, providers.ProviderCodeFastPAYGOpenAI,
			providers.ProviderOpenAIGateway, providers.ProviderOpenRouter, providers.ProviderConcentrate,
		},
		"deepseek/deepseek-v4.1-flash-1214": {
			providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderFireworks,
		},
		"moonshotai/kimi-k3.1": {
			providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderFireworks, providers.ProviderCodeFastPAYGOpenAI,
			providers.ProviderOpenAIGateway, providers.ProviderTogether,
			providers.ProviderOpenRouter, providers.ProviderConcentrate,
		},
		"qwen/qwen4-max": {
			providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderDeepInfra, providers.ProviderCodeFastPAYGOpenAI, providers.ProviderOpenAIGateway,
		},
		"z-ai/glm-5.4": {
			providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderOpenRouter, providers.ProviderOpenAIGateway,
		},
	}
	siblings := map[string]string{
		providers.ProviderCodeFastUnlimitedOpenAI:    providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic: providers.ProviderCodeFastUnlimitedAnthropic2,
	}
	for id, before := range existing {
		model, ok := ByID(id)
		require.True(t, ok, id)
		got := make([]string, 0, len(model.Providers))
		for _, binding := range model.Providers {
			got = append(got, binding.Provider)
		}
		want := append(slices.Clone(before),
			providers.ProviderCodeFastUnlimitedOpenAI2, providers.ProviderCodeFastUnlimitedAnthropic2)
		require.Equal(t, want, got, "%s keeps every existing binding index and trails the second account", id)
		for primary, sibling := range siblings {
			first, found := BindingFor(id, primary)
			require.True(t, found, "%s on %s", id, primary)
			second, found := BindingFor(id, sibling)
			require.True(t, found, "%s on %s", id, sibling)
			assert.Equal(t, first.UpstreamID, second.UpstreamID, id)
			assert.Equal(t, first.Price, second.Price, id)
			assert.True(t, second.CodeFastIncluded, id)
			assert.False(t, second.ForceModelOnly, id)
			assert.Equal(t, EndpointPlanIncluded, EndpointPlanForBinding(second), id)
		}
	}
	for _, model := range Models {
		for _, binding := range model.Providers {
			for _, sibling := range siblings {
				if binding.Provider == sibling {
					require.Contains(t, existing, model.ID, "the second account must not bind an extra model")
				}
			}
		}
	}
	require.Len(t, CodeFastModels(), len(existing))
	require.Equal(t, []string{
		"deepseek/deepseek-v4.1-flash",
		"moonshotai/kimi-k3.1",
		"qwen/qwen4-max",
		"z-ai/glm-5.4",
	}, CodeFastSponsorModels(), "the free-chat sponsor roster is untouched")
}
