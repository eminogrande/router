package catalog

import (
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpointPlanSeparatesIncludedEndpointsFromMeteredOnes(t *testing.T) {
	included := ProviderBinding{Provider: providers.ProviderCodeFastUnlimitedOpenAI, CodeFastIncluded: true, Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}}
	payg := ProviderBinding{Provider: providers.ProviderCodeFastPAYGOpenAI, ForceModelOnly: true, Price: Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 0.990}}
	metered := ProviderBinding{Provider: providers.ProviderFireworks, Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200}}
	unpriced := ProviderBinding{Provider: providers.ProviderOpenAIGateway}

	assert.Equal(t, EndpointPlanIncluded, EndpointPlanForBinding(included))
	assert.Equal(t, EndpointPlanMetered, EndpointPlanForBinding(payg))
	assert.Equal(t, EndpointPlanMetered, EndpointPlanForBinding(metered))
	assert.Equal(t, EndpointPlanUnknown, EndpointPlanForBinding(unpriced))
	assert.Equal(t, EndpointPlanUnknown, EndpointPlanForBinding(ProviderBinding{Provider: providers.ProviderCodeFastUnlimitedAnthropic, Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}}),
		"an unlimited endpoint without its included marker is not a verified included subscription")
}

func TestBindingIsVerifiedIncludedRequiresOpenModelAndIncludedEndpoint(t *testing.T) {
	const open = "moonshotai/kimi-k3.1"
	require.True(t, BindingIsVerifiedIncluded(open, providers.ProviderCodeFastUnlimitedOpenAI))
	require.True(t, BindingIsVerifiedIncluded(open, providers.ProviderCodeFastUnlimitedAnthropic))
	require.True(t, BindingIsVerifiedIncluded(open, providers.ProviderCodeFastUnlimitedOpenAI2))
	require.True(t, BindingIsVerifiedIncluded(open, providers.ProviderCodeFastUnlimitedAnthropic2))
	for _, provider := range []string{
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderCodeFastCodex,
		providers.ProviderCodeFastNova,
		providers.ProviderFireworks,
		providers.ProviderOpenAIGateway,
		providers.ProviderOpenRouter,
		providers.ProviderWaferAnthropic,
	} {
		assert.False(t, BindingIsVerifiedIncluded(open, provider), "%s must not count as an included endpoint", provider)
	}
	assert.False(t, BindingIsVerifiedIncluded("claude-opus-4-8", providers.ProviderAnthropic), "a closed model is never an open-model included endpoint")
	assert.False(t, BindingIsVerifiedIncluded("not/a-catalog-model", providers.ProviderCodeFastUnlimitedOpenAI))
}

func TestVerifiedIncludedOpenModelsAndProviders(t *testing.T) {
	ids := VerifiedIncludedOpenModels()
	require.NotEmpty(t, ids)
	for _, id := range ids {
		source, known := SourceFor(id)
		require.True(t, known, id)
		assert.Equal(t, SourceOpenSource, source, id)
		assert.True(t, BindingIsVerifiedIncluded(id, providers.ProviderCodeFastUnlimitedOpenAI) ||
			BindingIsVerifiedIncluded(id, providers.ProviderCodeFastUnlimitedAnthropic), id)
	}
	assert.Equal(t, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:     {},
		providers.ProviderCodeFastUnlimitedAnthropic:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2:    {},
		providers.ProviderCodeFastUnlimitedAnthropic2: {},
	}, VerifiedIncludedProviders())
	for _, id := range IDsWithSource(SourceClosedSource) {
		assert.NotContains(t, ids, id)
	}
}
