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
		var binding ProviderBinding
		found := false
		for _, candidate := range model.Providers {
			if candidate.Provider == providers.ProviderOpenAIGateway {
				binding, found = candidate, true
			}
		}
		require.True(t, found, id)
		require.True(t, binding.CodeFastIncluded, id)
		assert.Equal(t, upstream, binding.UpstreamID, id)
		assert.InDelta(t, 0.01, binding.Price.InputUSDPer1M, 1e-9, id)
		assert.InDelta(t, 0.01, binding.Price.OutputUSDPer1M, 1e-9, id)
	}
}
