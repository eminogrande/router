package dispatch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

const workerIncludedModel = "moonshotai/kimi-k3.1"

func TestWorkerIncludedOnlyKeepsEveryIncludedEndpointAndDropsTheRest(t *testing.T) {
	available := keyed(
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderCodeFastCodex,
		providers.ProviderCodeFastNova,
		providers.ProviderFireworks,
		providers.ProviderOpenAIGateway,
		providers.ProviderOpenRouter,
		providers.ProviderTogether,
	)
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Model: workerIncludedModel, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
		DeploymentKeyedProviders: available,
		WorkerIncludedOnly:       true,
	})
	require.NotEmpty(t, bindings)
	assert.Equal(t, []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic}, providersOf(bindings))
}

func TestWorkerIncludedOnlyFallsBackInsideTheIncludedPool(t *testing.T) {
	available := keyed(
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
	)
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Model: workerIncludedModel, Provider: providers.ProviderCodeFastPAYGOpenAI},
		DeploymentKeyedProviders: available,
		UserForced:               true,
		ForceModel:               true,
		WorkerIncludedOnly:       true,
	})
	require.Len(t, bindings, 1, "a metered decision recovers on the one authorized included endpoint")
	assert.Equal(t, providers.ProviderCodeFastUnlimitedAnthropic, bindings[0].Provider)
}

func TestWorkerIncludedOnlyKeepsTheLastSurvivorAndFailsClosed(t *testing.T) {
	survivor := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Model: workerIncludedModel, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
		DeploymentKeyedProviders: keyed(providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderFireworks),
		WorkerIncludedOnly:       true,
	})
	require.Len(t, survivor, 1)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, survivor[0].Provider)

	assert.Empty(t, dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Model: workerIncludedModel, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
		DeploymentKeyedProviders: keyed(providers.ProviderFireworks, providers.ProviderOpenRouter, providers.ProviderCodeFastPAYGOpenAI),
		WorkerIncludedOnly:       true,
	}), "no authorized included endpoint must leave no route instead of a metered one")

	assert.Empty(t, dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:           router.Decision{Model: workerIncludedModel, Provider: providers.ProviderFireworks},
		WorkerIncludedOnly: true,
	}), "an unbound metered decision fails closed")
}

func TestWorkerIncludedOnlyRefusesClosedAndUnknownModels(t *testing.T) {
	for _, model := range []string{"claude-opus-4-8", "gpt-5.5", "not/a-catalog-model"} {
		assert.Empty(t, dispatch.OrderedBindings(dispatch.BindingRequest{
			Decision:                 router.Decision{Model: model, Provider: providers.ProviderCodeFastUnlimitedOpenAI},
			DeploymentKeyedProviders: keyed(providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic),
			WorkerIncludedOnly:       true,
		}), model)
	}
}

func TestOrderedBindingsWithoutTheWorkerFlagIsUnchanged(t *testing.T) {
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Model: workerIncludedModel, Provider: providers.ProviderFireworks},
		DeploymentKeyedProviders: keyed(providers.ProviderFireworks, providers.ProviderOpenRouter),
	})
	assert.Equal(t, providers.ProviderFireworks, bindings[0].Provider)
	assert.Contains(t, providersOf(bindings), providers.ProviderOpenRouter)
}
