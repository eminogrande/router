package modeldiscovery

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/router/catalog"
)

func TestCompareSplitsKnownUnboundAndDropped(t *testing.T) {
	bindings := []Binding{
		{ModelID: "known/model", Provider: "minimax", UpstreamID: "known/model"},
		{ModelID: "dropped/model", Provider: "minimax", UpstreamID: "dropped-upstream", Tier: "mid"},
	}
	offered := []Offered{
		{ID: "known/model"},
		{ID: "new/model", InputUSDPer1M: 0.3, OutputUSDPer1M: 1.2, Priced: true},
		{ID: "another/model"},
	}

	findings := Compare("minimax", offered, bindings)

	assert.Equal(t, 3, findings.Advertised)
	require.Len(t, findings.Known, 1)
	assert.Equal(t, "known/model", findings.Known[0].ModelID)
	require.Len(t, findings.Dropped, 1)
	assert.Equal(t, "dropped-upstream", findings.Dropped[0].UpstreamID)
	require.Len(t, findings.Unbound, 2)
	assert.Equal(t, "another/model", findings.Unbound[0].Offered.ID)
	assert.Equal(t, "new/model", findings.Unbound[1].Offered.ID)
	assert.True(t, findings.Unbound[1].Offered.Priced)
	assert.InDelta(t, 0.3, findings.Unbound[1].Offered.InputUSDPer1M, 1e-9)
}

func TestCompareDeduplicatesAdvertisedIDs(t *testing.T) {
	offered := []Offered{{ID: "a"}, {ID: "a"}, {ID: ""}, {ID: "b"}}

	findings := Compare("minimax", offered, nil)

	assert.Equal(t, 2, findings.Advertised)
	assert.Len(t, findings.Unbound, 2)
}

func TestCompareRecognisesEveryAdvertisedBindingAsKnown(t *testing.T) {
	bindings := []Binding{{ModelID: "m", Provider: "minimax", UpstreamID: "upstream-m"}}
	offered := []Offered{{ID: "upstream-m"}, {ID: "other"}}

	findings := Compare("minimax", offered, bindings)

	assert.Len(t, findings.Known, 1)
	assert.Empty(t, findings.Dropped)
	assert.Len(t, findings.Unbound, 1)
}

func TestNearestCatalogBindingMatchesModelID(t *testing.T) {
	model, ok := catalog.ByID("claude-haiku-4-5")
	require.True(t, ok)

	nearest, upstream := nearestCatalogBinding("anthropic", model.ID)

	assert.Equal(t, model.ID, nearest)
	assert.Equal(t, model.ID, upstream)
}

func TestNearestCatalogBindingMatchesAnotherProvidersUpstreamID(t *testing.T) {
	nearest, upstream := nearestCatalogBinding("fireworks", "anthropic/claude-haiku-4.5")

	assert.Equal(t, "claude-haiku-4-5", nearest)
	assert.Empty(t, upstream)
}

func TestNearestCatalogBindingStripsDateSuffix(t *testing.T) {
	nearest, upstream := nearestCatalogBinding("anthropic", "claude-opus-4-0-20990101")

	assert.Equal(t, "claude-opus-4-0", nearest)
	assert.Equal(t, "claude-opus-4-0", upstream)
}

func TestNearestCatalogBindingUnknown(t *testing.T) {
	nearest, upstream := nearestCatalogBinding("fireworks", "vendor/totally-new-model")

	assert.Empty(t, nearest)
	assert.Empty(t, upstream)
}

func TestCatalogBindingsCarryUpstreamIDTierAndOtherProviders(t *testing.T) {
	var found *Binding
	for _, binding := range CatalogBindings("openrouter") {
		if binding.ModelID == "claude-haiku-4-5" {
			found = &binding
			break
		}
	}

	require.NotNil(t, found)
	assert.Equal(t, "anthropic/claude-haiku-4.5", found.UpstreamID)
	assert.Equal(t, "low", found.Tier)
	assert.Contains(t, found.OtherProviders, "anthropic")
	assert.NotContains(t, found.OtherProviders, "openrouter")
}

func TestCompareLinksRenamedUpstreamID(t *testing.T) {
	bindings := []Binding{{
		ModelID: "claude-opus-4-0", Provider: "anthropic", UpstreamID: "claude-opus-4-0", Tier: "unknown",
	}}

	findings := Compare("anthropic", []Offered{{ID: "claude-opus-4-0-20990101"}}, bindings)

	require.Len(t, findings.Dropped, 1)
	require.Len(t, findings.Unbound, 1)
	assert.Equal(t, "claude-opus-4-0", findings.Unbound[0].NearestModelID)
	assert.Equal(t, "claude-opus-4-0", findings.Unbound[0].BoundUpstreamID)
}
