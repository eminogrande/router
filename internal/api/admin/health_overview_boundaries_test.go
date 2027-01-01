package admin

import (
	"testing"

	"weave-os/router/internal/router/catalog"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two advertised aliases of one build fold into a single canonical model row
// with both bindings visible and both flagged as aliases; they are never two
// models.
func TestHealthCatalogTwoAliasesOfOneBuildFoldToOneModel(t *testing.T) {
	models := []catalog.Model{
		{
			ID: "build-one",
			Providers: []catalog.ProviderBinding{
				{Provider: "provider-a", UpstreamID: "vendor/build-one-alias-a", Price: catalog.Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 2}},
				{Provider: "provider-b", UpstreamID: "vendor/build-one-alias-b", Price: catalog.Pricing{InputUSDPer1M: 1, OutputUSDPer1M: 2}},
			},
		},
	}
	out := catalogHealthFromModels(models, []string{"provider-a"})
	assert.Equal(t, 1, out.ModelCount, "two aliases of one build are one canonical model")
	assert.Equal(t, 2, out.BindingCount)
	require.Len(t, out.Models, 1)
	row := out.Models[0]
	assert.Equal(t, "build-one", row.Model)
	require.Len(t, row.Bindings, 2)
	for _, binding := range row.Bindings {
		assert.True(t, binding.Alias, "a wire id that differs from the canonical id is an alias")
		assert.NotEqual(t, "build-one", binding.UpstreamID)
	}
	assert.True(t, row.Bindings[0].Configured)
	assert.False(t, row.Bindings[1].Configured)
}

// Distinct builds stay distinct canonical rows even when their ids look alike
// and they share a provider.
func TestHealthCatalogDistinctBuildsStayDistinctModels(t *testing.T) {
	models := []catalog.Model{
		{ID: "build-one", Providers: []catalog.ProviderBinding{{Provider: "provider-a", Price: catalog.Pricing{InputUSDPer1M: 1}}}},
		{ID: "build-one-flash", Providers: []catalog.ProviderBinding{{Provider: "provider-a", Price: catalog.Pricing{InputUSDPer1M: 1}}}},
	}
	out := catalogHealthFromModels(models, []string{"provider-a"})
	assert.Equal(t, 2, out.ModelCount, "distinct builds are never folded together")
	require.Len(t, out.Models, 2)
	ids := []string{out.Models[0].Model, out.Models[1].Model}
	assert.Contains(t, ids, "build-one")
	assert.Contains(t, ids, "build-one-flash")
}
