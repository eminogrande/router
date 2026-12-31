package providers_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/providers"
)

// TestCodeFastUnlimitedAccountNamesTheSharedDeploymentKey pins the account fact
// #568 relies on: both protocol bindings of one CodeFast Unlimited account are
// served by one deployment key and draw on one rate budget, the second account has
// its own, and no other provider claims a shared account.
func TestCodeFastUnlimitedAccountNamesTheSharedDeploymentKey(t *testing.T) {
	for provider, account := range map[string]string{
		providers.ProviderCodeFastUnlimitedOpenAI:     "CODEFAST_API_KEY",
		providers.ProviderCodeFastUnlimitedAnthropic:  "CODEFAST_API_KEY",
		providers.ProviderCodeFastUnlimitedOpenAI2:    "CODEFAST_API_KEY_2",
		providers.ProviderCodeFastUnlimitedAnthropic2: "CODEFAST_API_KEY_2",
	} {
		named, ok := providers.CodeFastUnlimitedAccount(provider)
		assert.True(t, ok, provider)
		assert.Equal(t, account, named, provider)
		assert.Equal(t, account, providers.APIKeyEnvVar(provider), provider)
	}
	for _, provider := range []string{
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderCodeFastCodex,
		providers.ProviderCodeFastNova,
		providers.ProviderOpenAIGateway,
		providers.ProviderFireworks,
	} {
		named, ok := providers.CodeFastUnlimitedAccount(provider)
		assert.False(t, ok, provider)
		assert.Empty(t, named, provider)
	}
}
