package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
)

func TestRegisterExtraProvidersKeysAllModelsAndRoutesAbliteratedModel(t *testing.T) {
	t.Setenv("ALLMODELS_API_KEY", "sk-test-allmodels-deployment-key")
	t.Setenv("ALLMODELS_BASE_URL", "")
	t.Setenv("CONCENTRATE_API_KEY", "")
	t.Setenv("WAFER_API_KEY", "")

	providerMap := map[string]providers.Client{}
	envKeyed := map[string]struct{}{}
	registerExtraProviders(providerMap, envKeyed, slog.New(slog.NewTextHandler(io.Discard, nil)), false, nil)

	require.Contains(t, providerMap, providers.ProviderAllModels)
	require.Contains(t, envKeyed, providers.ProviderAllModels)

	binding, ok := catalog.ResolveBinding("z-ai/glm-5.3-flash-abliterated", envKeyed)
	require.True(t, ok, "an AllModels-keyed deployment must resolve an abliterated catalog model")
	require.Equal(t, providers.ProviderAllModels, binding.Provider)
	require.Equal(t, "z-ai/glm-5.3-flash-abliterated", binding.UpstreamID)
	require.Contains(t, catalog.RoutingTargetSet(envKeyed), "z-ai/glm-5.3-flash-abliterated")
}
