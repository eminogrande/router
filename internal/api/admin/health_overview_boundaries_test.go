package admin

import (
	"testing"

	"weave-os/router/internal/providers"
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

// Every binding surfaces its endpoint plan: an included CodeFast subscription
// endpoint carries a nominal 0.010 price, so priced alone cannot distinguish it
// from a metered endpoint. An unpriced binding reads unknown, never included.
func TestHealthCatalogBindingCarriesItsEndpointPlan(t *testing.T) {
	models := []catalog.Model{
		{
			ID:     "synthetic/build-one",
			Source: catalog.SourceOpenSource,
			Providers: []catalog.ProviderBinding{
				{Provider: providers.ProviderCodeFastUnlimitedOpenAI, CodeFastIncluded: true, Price: catalog.Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
				{Provider: providers.ProviderFireworks, UpstreamID: "vendor/build-one", Price: catalog.Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200}},
				{Provider: providers.ProviderOpenAIGateway},
			},
		},
	}
	out := catalogHealthFromModels(models, nil)
	require.Len(t, out.Models, 1)
	row := out.Models[0]
	require.Len(t, row.Bindings, 3)

	included := row.Bindings[0]
	assert.Equal(t, "included_subscription", included.Plan, "an included CodeFast endpoint is an included subscription")
	assert.True(t, included.Priced, "the nominal 0.010 price still reads priced, so priced alone cannot tell included from metered")

	metered := row.Bindings[1]
	assert.Equal(t, "metered", metered.Plan)
	assert.True(t, metered.Priced)
	assert.NotEqual(t, included.Plan, metered.Plan, "included and metered bindings of one build are distinct plans")

	unpriced := row.Bindings[2]
	assert.False(t, unpriced.Priced)
	assert.Equal(t, "unknown", unpriced.Plan, "an unpriced binding is unknown, never assumed included")
}
