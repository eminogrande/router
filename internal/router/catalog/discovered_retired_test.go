package catalog

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
)

// #625: a refresh must never reintroduce a binding on a retired provider, not
// from a generated discovered-binding row and not from a discovered model. The
// lifecycle policy already refuses to follow the retired proprietary CodeFast
// PAYG route; this pins the catalog itself, so a stale generated file cannot
// bring the route back either.
func TestWithDiscoveredNeverBindsARetiredProvider(t *testing.T) {
	withDiscoveredData(t,
		[]Model{{ID: "vendor/new", Source: SourceClosedSource, Providers: []ProviderBinding{
			{Provider: providers.ProviderCodeFastPAYGAnthropic, UpstreamID: "Vendor-New"},
			{Provider: providers.ProviderMiniMax, UpstreamID: "Vendor-New"},
		}}},
		map[string][]ProviderBinding{"claude-sonnet-5": {
			{Provider: providers.ProviderCodeFastPAYGAnthropic, UpstreamID: "claude-sonnet-5"},
			{Provider: providers.ProviderMiniMax, UpstreamID: "claude-sonnet-5"},
		}},
		nil,
	)

	out := withDiscovered([]Model{{ID: "claude-sonnet-5", Source: SourceClosedSource, Providers: []ProviderBinding{
		{Provider: providers.ProviderAnthropic},
	}}})

	require.Len(t, out, 2)
	for _, model := range out {
		for _, binding := range model.Providers {
			assert.False(t, providers.IsRetired(binding.Provider),
				"a refresh must not bind a retired provider: %s on %s", model.ID, binding.Provider)
		}
	}
	byID := map[string]Model{}
	for _, model := range out {
		byID[model.ID] = model
	}
	require.Len(t, byID["claude-sonnet-5"].Providers, 2, "the anthropic binding and the retained discovered binding stay")
	require.Len(t, byID["vendor/new"].Providers, 1, "a discovered model keeps its live binding only")
}
