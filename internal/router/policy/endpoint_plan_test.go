package policy_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
)

// The scorer must not have to infer subscription inclusion from prices or
// provider names: the resolver ships the catalog's typed plan on every
// candidate so the sidecar can keep an included arm on an exact cost tie.
func TestResolverCarriesCatalogEndpointPlanOntoCandidates(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider string
		want     catalog.EndpointPlan
	}{
		{"included subscription binding", providers.ProviderCodeFastUnlimitedOpenAI, catalog.EndpointPlanIncluded},
		{"metered gateway binding at the same price", providers.ProviderOpenAIGateway, catalog.EndpointPlanMetered},
		{"metered vendor binding", providers.ProviderFireworks, catalog.EndpointPlanMetered},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolver := policy.NewResolver(
				set("deepseek/deepseek-v4.1-flash"),
				set(test.provider),
				catalogRosterID,
				policy.ManagedProviderPolicy(),
			)

			resolved := resolver.Resolve(router.Request{EnabledProviders: set(test.provider)})

			require.Len(t, resolved.Candidates, 1)
			assert.Equal(t, test.provider, resolved.Candidates[0].Provider)
			assert.Equal(t, string(test.want), resolved.Candidates[0].EndpointPlan)
		})
	}
}
