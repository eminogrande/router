package dispatch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

func TestOrderedBindingsDemotesCoolingWithoutDroppingLastResort(t *testing.T) {
	const model = "qwen/qwen4-max"
	req := dispatch.BindingRequest{
		Decision: router.Decision{Model: model, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
		DeploymentKeyedProviders: map[string]struct{}{
			providers.ProviderCodeFastUnlimitedOpenAI:     {},
			providers.ProviderCodeFastUnlimitedAnthropic:  {},
			providers.ProviderCodeFastUnlimitedOpenAI2:    {},
			providers.ProviderCodeFastUnlimitedAnthropic2: {},
		},
		Cooling: map[string]struct{}{
			providers.ProviderCodeFastUnlimitedOpenAI:    {},
			providers.ProviderCodeFastUnlimitedAnthropic: {},
		},
	}

	got := dispatch.OrderedBindings(req)
	require.GreaterOrEqual(t, len(got), 4)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, got[0].Provider)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedAnthropic2, got[1].Provider)

	// Sole remaining binding is preserved even when cooling.
	sole := dispatch.BindingRequest{
		Decision: router.Decision{Model: model, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
		DeploymentKeyedProviders: map[string]struct{}{
			providers.ProviderCodeFastUnlimitedOpenAI: {},
		},
		Cooling: map[string]struct{}{
			providers.ProviderCodeFastUnlimitedOpenAI: {},
		},
	}
	soleGot := dispatch.OrderedBindings(sole)
	require.Len(t, soleGot, 1)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, soleGot[0].Provider)
}
