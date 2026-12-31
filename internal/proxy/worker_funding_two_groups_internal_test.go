package proxy

import (
	"net/http"
	"testing"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A two-group installation keys both CodeFast Unlimited accounts, so the
// included pool holds four endpoints: the primary pair and the second-key
// pair. The strict guard must keep every one of them callable and refuse
// every metered endpoint on the way.
func twoGroupProviders() []string {
	return []string{
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}
}

func TestWorkerStrictTwoGroupsKeepEveryIncludedEndpoint(t *testing.T) {
	svc := workerService(t, append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
	)...)
	ctx := workerStrictContext()

	eligibility, err := requestEligibility(ctx, svc, providers.ProviderOpenAI, http.Header{})
	require.NoError(t, err)
	assert.Equal(t, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:     {},
		providers.ProviderCodeFastUnlimitedAnthropic:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2:    {},
		providers.ProviderCodeFastUnlimitedAnthropic2: {},
	}, eligibility.EnabledProviders, "both CodeFast groups stay eligible and every metered endpoint is dropped")

	primary := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI})
	assert.Equal(t, twoGroupProviders(), providerNames(primary), "the included pool holds both groups")

	second := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI2})
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI2, providerNames(second)[0], "a second-group decision leads with its own endpoint")

	metered := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderFireworks})
	assert.Equal(t, twoGroupProviders(), providerNames(metered), "a metered decision recovers inside the included pool of both groups")
	assert.NotContains(t, providerNames(metered), providers.ProviderCodeFastPAYGOpenAI)
}

func TestWorkerStrictTwoGroupsSurviveEveryRescueHop(t *testing.T) {
	svc := siblingService(append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
	)...)
	md := &router.RoutingMetadata{
		CandidateModels: []string{"moonshotai/kimi-k3.1", "z-ai/glm-5.4", "claude-opus-4-8"},
		CandidateProviders: map[string]string{
			"moonshotai/kimi-k3.1": providers.ProviderFireworks,
			"z-ai/glm-5.4":         providers.ProviderCodeFastUnlimitedOpenAI,
			"claude-opus-4-8":      providers.ProviderAnthropic,
		},
	}
	ctx := workerStrictContext()
	failed := router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: "moonshotai/kimi-k3.1", Metadata: md}

	siblings := svc.siblingFailoverDecisions(ctx, failed)
	require.NotEmpty(t, siblings, "the rescue walk still enumerates candidates")
	for _, decision := range siblings {
		for _, binding := range svc.resolveBindingsForDispatch(ctx, decision) {
			assert.Contains(t, twoGroupProviders(), binding.Provider,
				"rescue for %s must enumerate an included endpoint, never %s", decision.Model, binding.Provider)
		}
	}
	assert.Equal(t, twoGroupProviders(), providerNames(svc.resolveBindingsForDispatch(ctx, failed)),
		"the failed endpoint's own model still offers the whole included pool of both groups")
}

func TestWorkerStrictTwoGroupsAuthorizeOnlyIncludedAttempts(t *testing.T) {
	svc := workerService(t, append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
	)...)
	ctx := svc.withSubscriptionFundingAuthorization(workerStrictContext(), nil)
	authorize := dispatch.AuthorizationFromContext(ctx)
	require.NotNil(t, authorize)

	for _, provider := range twoGroupProviders() {
		require.NoError(t, authorize(ctx, inference.Target{Provider: provider, CatalogID: "moonshotai/kimi-k3.1"}), provider)
	}
	for _, target := range []inference.Target{
		{Provider: providers.ProviderCodeFastPAYGOpenAI, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderCodeFastPAYGAnthropic, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderAnthropic, CatalogID: "claude-opus-4-8"},
	} {
		require.ErrorIs(t, authorize(ctx, target), credentials.ErrWorkerIncludedSubscriptionOnly, target.Provider)
	}
}

// Credits off removes the deployment's own keys from the funded set, so the
// included endpoints are not callable either. The strict guard cannot repair
// that: a subscription-only benchmark installation needs credits on, or a
// customer-funded key of its own.
func TestWorkerStrictTwoGroupsWithCreditsDisabledServeNothing(t *testing.T) {
	svc := workerService(t, append(twoGroupProviders(), providers.ProviderFireworks)...)
	denied := billing.WithWeaveCreditsDenied(workerStrictContext())
	ctx := credentials.WithWeaveCreditsFunding(denied, http.Header{})

	eligibility, err := requestEligibility(ctx, svc, providers.ProviderOpenAI, http.Header{})
	require.ErrorIs(t, err, credentials.ErrWeaveCreditsDisabled)
	assert.Empty(t, eligibility.EnabledProviders)

	authorize := dispatch.AuthorizationFromContext(svc.withSubscriptionFundingAuthorization(ctx, nil))
	require.NotNil(t, authorize)
	for _, provider := range twoGroupProviders() {
		require.ErrorIs(t, authorize(ctx, inference.Target{Provider: provider, CatalogID: "moonshotai/kimi-k3.1"}),
			credentials.ErrWeaveCreditsDisabled, provider)
	}
}
