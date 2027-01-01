package credentials_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/providers"
)

// #625 removed the proprietary CodeFast PAYG route. A customer-supplied key that
// still names the retired route must not supply a credential or an alias, and
// the retired name must not re-enter the served provider set. The retained
// open-model PAYG route keeps its key.

func TestRetiredProprietaryCodeFastPAYGKeySuppliesNothing(t *testing.T) {
	keys := []*auth.ExternalAPIKey{
		{Provider: providers.ProviderCodeFastPAYGAnthropic, Plaintext: []byte("retired"), ModelAliases: map[string]string{"claude-sonnet-5": "claude-sonnet-5"}},
		{Provider: providers.ProviderCodeFastPAYGOpenAI, Plaintext: []byte("active"), ModelAliases: map[string]string{"moonshotai/kimi-k3.1": "kimi-k3.1-pro"}},
	}

	assert.NotContains(t, credentials.BuildCredentialsMap(keys), providers.ProviderCodeFastPAYGAnthropic)
	assert.Contains(t, credentials.BuildCredentialsMap(keys), providers.ProviderCodeFastPAYGOpenAI)
	assert.NotContains(t, credentials.AliasedBindings(keys, true)[providers.ProviderCodeFastPAYGAnthropic], "claude-sonnet-5")
}
