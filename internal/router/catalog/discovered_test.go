package catalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
)

func withDiscoveredData(t *testing.T, models []Model, bindings map[string][]ProviderBinding, retired map[string][]string) {
	t.Helper()
	previousModels, previousBindings, previousRetired := discoveredModels, discoveredBindings, retiredBindings
	t.Cleanup(func() {
		discoveredModels, discoveredBindings, retiredBindings = previousModels, previousBindings, previousRetired
	})
	discoveredModels, discoveredBindings, retiredBindings = models, bindings, retired
}

func TestWithDiscoveredAddsBindingsRetiresThemAndAppendsModels(t *testing.T) {
	withDiscoveredData(t,
		[]Model{{ID: "vendor/new", Source: SourceOpenSource, HMMTarget: true, Providers: []ProviderBinding{
			{Provider: providers.ProviderMiniMax, UpstreamID: "Vendor-New", Price: Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 2}},
		}}},
		map[string][]ProviderBinding{"vendor/known": {
			{Provider: providers.ProviderMiniMax, UpstreamID: "Vendor-Known-0905", Price: Pricing{InputUSDPer1M: 0.5, OutputUSDPer1M: 1}},
		}},
		map[string][]string{"vendor/known": {providers.ProviderOpenRouter}},
	)
	known := Model{ID: "vendor/known", Source: SourceOpenSource, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 1}},
		{Provider: providers.ProviderMiniMax, UpstreamID: "Vendor-Known", Price: Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 1}},
	}}

	out := withDiscovered([]Model{known})

	require.Len(t, out, 2)
	assert.Equal(t, "vendor/known", out[0].ID)
	require.Len(t, out[0].Providers, 2)
	assert.Equal(t, providers.ProviderMiniMax, out[0].Providers[0].Provider)
	assert.Equal(t, "Vendor-Known", out[0].Providers[0].UpstreamID)
	assert.Equal(t, "Vendor-Known-0905", out[0].Providers[1].UpstreamID)
	assert.Equal(t, "vendor/new", out[1].ID)
	assert.True(t, out[1].HMMTarget)
}

func TestWithDiscoveredLeavesUntouchedModelsAlone(t *testing.T) {
	withDiscoveredData(t, nil, nil, nil)
	original := Model{ID: "vendor/known", Source: SourceOpenSource, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 1}},
	}}

	out := withDiscovered([]Model{original})

	require.Len(t, out, 1)
	assert.Equal(t, original, out[0])
}

func TestWithDiscoveredDropsAModelThatLostEveryBinding(t *testing.T) {
	withDiscoveredData(t, nil, nil, map[string][]string{"vendor/gone": {providers.ProviderOpenRouter}})
	gone := Model{ID: "vendor/gone", Source: SourceOpenSource, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 1}},
	}}

	out := withDiscovered([]Model{gone})

	assert.Empty(t, out)
}
