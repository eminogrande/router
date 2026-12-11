package catalog

import (
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
)

func TestAllModelsAbliteratedModelsServeFromAllModels(t *testing.T) {
	available := map[string]struct{}{providers.ProviderAllModels: {}}
	for _, id := range []string{
		"deepseek/deepseek-v4.1-flash-abliterated",
		"z-ai/glm-5.3-flash-abliterated",
		"qwen/qwen4-35b-a3b-abliterated",
		"qwen/qwen3.8-27b-abliterated",
		"z-ai/glm-5.3-abliterated",
		"amazon/ergo-abliterated",
		"moonshotai/kimi-k3.1-pro-abliterated",
	} {
		binding, ok := ResolveBinding(id, available)
		require.True(t, ok, id)
		require.Equal(t, providers.ProviderAllModels, binding.Provider, id)
		require.Equal(t, id, binding.UpstreamID, id)
		model, _ := ByID(id)
		require.Equal(t, providers.ProviderAllModels, model.PrimaryProvider(), id)

		source, known := SourceFor(id)
		require.True(t, known, id)
		require.Equal(t, SourceOpenSource, source, id)
		require.Contains(t, RoutingTargetSet(available), id)
		require.Greater(t, ContextWindowFor(id), 0, id)
	}
}
