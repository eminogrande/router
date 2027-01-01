package providers_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
)

// #625 removed the proprietary CodeFast PAYG route (closed-source Claude models
// served from the prepaid balance on the Claude API base). The name stays
// retired, like makora, so a stored installation exclusion entry or a stale
// credential key that names it is filtered instead of acted on. Every route the
// fork still serves must not be retired.
func TestRetiredProviders(t *testing.T) {
	assert.True(t, providers.IsRetired(providers.ProviderMakora))
	assert.True(t, providers.IsRetired(providers.ProviderCodeFastPAYGAnthropic))

	for _, provider := range []string{
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
		providers.ProviderCodeFastCodex,
		providers.ProviderCodeFastNova,
		providers.ProviderAnthropic,
		providers.ProviderOpenAI,
		providers.ProviderOpenRouter,
	} {
		assert.False(t, providers.IsRetired(provider), provider)
	}
}

// The retired route is gone from the billing registry: it has no pinned base, no
// pool, no translation family and no key env var.
func TestRetiredProprietaryCodeFastPAYGIsNotABillingProvider(t *testing.T) {
	const retired = providers.ProviderCodeFastPAYGAnthropic

	assert.Empty(t, providers.CodeFastBaseURL(retired))
	assert.Empty(t, providers.CodeFastBillingPool(retired))
	assert.False(t, providers.IsCodeFastBillingProvider(retired))
	assert.False(t, providers.IsCodeFastProvider(retired))
	require.Error(t, providers.ValidateCodeFastBaseURL(retired, "https://api.codefast.app/claude-vertex-api"))
	_, ok := providers.CodeFastUnlimitedAccount(retired)
	assert.False(t, ok)
}
