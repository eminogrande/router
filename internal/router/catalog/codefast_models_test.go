package catalog

import (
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
		require.False(t, ok, "PAYG Anthropic must not invent non-Claude model entitlements: %s", id)
	}
}

func TestCodeFastPAYGAnthropicBindsOnlyExplicitClaudeModels(t *testing.T) {
	found := 0
	for _, model := range Models {
		for _, binding := range model.Providers {
			if binding.Provider != providers.ProviderCodeFastPAYGAnthropic {
				continue
			}
			found++
			require.Contains(t, codeFastPAYGClaudeModels, model.ID)
			require.True(t, binding.ForceModelOnly, model.ID)
			require.False(t, binding.CodeFastIncluded, model.ID)
			require.Equal(t, model.ID, binding.UpstreamID)
		}
	}
	require.Equal(t, len(codeFastPAYGClaudeModels), found)
}

func TestCodeFastUnlimitedPrimaryBindingKeepsPaidListPricing(t *testing.T) {
	for id, want := range map[string]Pricing{
		"moonshotai/kimi-k3.1":         {InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10},
		"deepseek/deepseek-v4.1-flash": {InputUSDPer1M: 0.200, OutputUSDPer1M: 0.990, CacheReadMultiplier: 0.006 / 0.200},
		"z-ai/glm-5.4":                 {InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400},
		"qwen/qwen4-max":               {InputUSDPer1M: 1.413, OutputUSDPer1M: 4.240, CacheReadMultiplier: 0.071 / 1.413},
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

func TestCodeFastUnlimitedBindings(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"moonshotai/kimi-k3.1":         "kimi-k3.1-pro",
		"deepseek/deepseek-v4.1-flash": "deepseek-v4.1-flash-1017",
		"z-ai/glm-5.4":                 "glm-5.4",
		"qwen/qwen4-max":               "qwen4-max",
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
		legacy, found := BindingFor(id, providers.ProviderOpenAIGateway)
		require.True(t, found, id)
		require.False(t, legacy.CodeFastIncluded, "a generic gateway binding must not inherit unlimited sponsorship")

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
