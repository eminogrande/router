package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/server"
)

// #625: the fork deployment must not carry the proprietary CodeFast PAYG route.
// The provider name is spelled out here on purpose: the inventory is asserted
// against the deployment's own registration, not against a constant that the
// change removes.

const proprietaryCodeFastPAYGProvider = "codefast_payg_anthropic"

func TestDeploymentRegistersNoProprietaryCodeFastPAYGProvider(t *testing.T) {
	t.Setenv("CODEFAST_API_KEY", "synthetic-shared-secret")
	t.Setenv("CODEFAST_API_KEY_2", "synthetic-second-secret")
	t.Setenv("CODEFAST_CODEX_API_KEY", "")
	t.Setenv("CODEFAST_NOVA_API_KEY", "")
	t.Setenv("OPENAI_GATEWAY_TOKEN", "")

	for _, byokOnly := range []bool{false, true} {
		clients := map[string]providers.Client{}
		keyed := map[string]struct{}{}
		registerExtraProviders(clients, keyed, slog.New(slog.NewTextHandler(io.Discard, nil)), byokOnly, nil)

		assert.NotContains(t, clients, proprietaryCodeFastPAYGProvider,
			"the proprietary CodeFast PAYG route is not registered")
		assert.NotContains(t, keyed, proprietaryCodeFastPAYGProvider,
			"the proprietary CodeFast PAYG route is never deployment-keyed")

		require.Contains(t, clients, providers.ProviderCodeFastPAYGOpenAI,
			"the verified open-model PAYG route stays registered")
		for _, provider := range []string{
			providers.ProviderCodeFastUnlimitedOpenAI,
			providers.ProviderCodeFastUnlimitedAnthropic,
			providers.ProviderCodeFastUnlimitedOpenAI2,
			providers.ProviderCodeFastUnlimitedAnthropic2,
		} {
			require.Contains(t, clients, provider, "both Unlimited accounts stay registered")
		}
	}
}

// A refresh of the model-discovery provider list must not name the retired
// route: discovery enumerates the deployment-keyed providers, and the retired
// route is no longer one of them.
func TestModelDiscoveryProviderListHasNoProprietaryCodeFastPAYGProvider(t *testing.T) {
	t.Setenv("CODEFAST_API_KEY", "synthetic-shared-secret")
	t.Setenv("CODEFAST_API_KEY_2", "synthetic-second-secret")
	t.Setenv("CODEFAST_CODEX_API_KEY", "")
	t.Setenv("CODEFAST_NOVA_API_KEY", "")
	t.Setenv("OPENAI_GATEWAY_TOKEN", "")

	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	registerExtraProviders(clients, keyed, slog.New(slog.NewTextHandler(io.Discard, nil)), false, nil)

	features := withModelDiscovery(server.Features{}, keyed)
	assert.NotContains(t, features.ModelDiscoveryProviders, proprietaryCodeFastPAYGProvider)
	assert.Contains(t, features.ModelDiscoveryProviders, providers.ProviderCodeFastPAYGOpenAI)
	for _, provider := range []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	} {
		assert.Contains(t, features.ModelDiscoveryProviders, provider)
	}
}
