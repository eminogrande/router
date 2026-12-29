package proxy

import (
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"

	"github.com/stretchr/testify/assert"
)

func TestRescueTargetAllowedRequiresImageCapableModelAndBinding(t *testing.T) {
	req := router.Request{
		HasImages:  true,
		ImageCount: 5,
		EnabledProviders: map[string]struct{}{
			providers.ProviderDeepInfra:  {},
			providers.ProviderFireworks:  {},
			providers.ProviderOpenRouter: {},
		},
	}

	assert.False(t, rescueTargetAllowed(req, router.Decision{Model: "z-ai/glm-5.1", Provider: providers.ProviderFireworks}),
		"a known text-only model cannot serve an image rescue")
	assert.False(t, rescueTargetAllowed(req, router.Decision{Model: "xiaomi/mimo-v2.6-pro", Provider: providers.ProviderDeepInfra}),
		"a binding over its image cap cannot serve the rescue")
	assert.True(t, rescueTargetAllowed(req, router.Decision{Model: "xiaomi/mimo-v2.6-pro", Provider: providers.ProviderOpenRouter}),
		"the same model's capable binding remains callable")
}

// Eligibility only: an unfamiliar custom binding is attempted so its own upstream decides.
// Nothing here proves the endpoint reads images.
func TestRescueTargetAllowedAttemptsUnfamiliarCustomBindingAsLastResort(t *testing.T) {
	customModel := "unfamiliar-custom-vision-or-not"
	textOnly := "z-ai/glm-5.1"
	customProvider := providers.CustomOpenAIAdapter + "_0123456789abcdef0123"
	req := router.Request{
		HasImages:        true,
		ImageCount:       5,
		EnabledProviders: map[string]struct{}{customProvider: {}},
		CustomBindings: map[string][]string{
			customModel: {customProvider},
			textOnly:    {customProvider},
		},
	}

	assert.True(t, rescueTargetAllowed(req, router.Decision{Model: customModel, Provider: customProvider}),
		"an unfamiliar model on a bound, callable custom route stays eligible as a last resort")
	assert.False(t, rescueTargetAllowed(req, router.Decision{Model: customModel + "-unbound", Provider: customProvider}),
		"an unfamiliar model without a custom binding is never called")
	target := router.Decision{Model: textOnly, Provider: customProvider}
	textReq := req
	textReq.HasImages, textReq.ImageCount = false, 0
	assert.True(t, rescueTargetAllowed(textReq, target), "the custom binding is callable for text")
	assert.False(t, rescueTargetAllowed(req, target),
		"a known text-only model stays excluded even on a bound custom route")
}
