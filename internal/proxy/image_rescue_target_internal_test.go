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
