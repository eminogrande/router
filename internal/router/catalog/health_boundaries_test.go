package catalog

import (
	"testing"

	"weave-os/router/internal/providers"

	"github.com/stretchr/testify/assert"
)

// One build can be reachable through an included subscription endpoint and a
// metered endpoint at once; the two bindings are different plans, never folded
// into one, and an unpriced binding is unknown rather than assumed included.
func TestHealthBoundaryIncludedAndMeteredBindingsOfOneBuildAreDistinctPlans(t *testing.T) {
	build := Model{
		ID:     "synthetic/build-one",
		Source: SourceOpenSource,
		Providers: []ProviderBinding{
			{Provider: providers.ProviderCodeFastUnlimitedOpenAI, CodeFastIncluded: true, Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
			{Provider: providers.ProviderFireworks, UpstreamID: "vendor/build-one", Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200}},
			{Provider: providers.ProviderOpenAIGateway},
		},
	}
	assert.Equal(t, EndpointPlanIncluded, EndpointPlanForBinding(build.Providers[0]))
	assert.Equal(t, EndpointPlanMetered, EndpointPlanForBinding(build.Providers[1]))
	assert.Equal(t, EndpointPlanUnknown, EndpointPlanForBinding(build.Providers[2]))
	assert.NotEqual(t, EndpointPlanForBinding(build.Providers[0]), EndpointPlanForBinding(build.Providers[1]),
		"included and metered bindings of one build are distinct plans")
}
