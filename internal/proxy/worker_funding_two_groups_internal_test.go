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
	"weave-os/router/internal/router/catalog"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A two-group installation keys both CodeFast Unlimited accounts, so the
// included pool holds four endpoints: the primary pair and the second-key
// pair. The strict guard must keep every one of them callable and refuse
// every configured metered or closed endpoint on the way.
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
		providers.ProviderAnthropic,
	)...)
	ctx := workerStrictContext()

	eligibility, err := requestEligibility(ctx, svc, providers.ProviderOpenAI, http.Header{})
	require.NoError(t, err)
	assert.Equal(t, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:     {},
		providers.ProviderCodeFastUnlimitedAnthropic:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2:    {},
		providers.ProviderCodeFastUnlimitedAnthropic2: {},
	}, eligibility.EnabledProviders, "both CodeFast groups stay eligible and every configured metered or closed endpoint is dropped")

	primary := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI})
	assert.Equal(t, twoGroupProviders(), providerNames(primary), "the included pool holds both groups")

	second := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI2})
	assert.Equal(t, []string{
		providers.ProviderCodeFastUnlimitedOpenAI2,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastUnlimitedAnthropic2,
	}, providerNames(second), "the second-key sibling resolves all four included endpoints with its own endpoint first")

	for _, meteredProvider := range []string{
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
		providers.ProviderCodeFastPAYGOpenAI,
	} {
		metered := providerNames(svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: meteredProvider}))
		assert.Equal(t, twoGroupProviders(), metered,
			"a configured metered decision %s recovers inside the included pool of both groups", meteredProvider)
		assert.NotContains(t, metered, meteredProvider, "a configured metered decision never dials %s", meteredProvider)
	}

	assert.Empty(t, svc.resolveBindingsForDispatch(ctx, router.Decision{
		Model:    catalog.ModelIDClaudeOpus48.String(),
		Provider: providers.ProviderAnthropic,
	}), "a configured closed-model candidate is denied before any provider binding")
}

func TestWorkerStrictTwoGroupsSurviveEveryRescueHop(t *testing.T) {
	svc := siblingService(append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
		providers.ProviderAnthropic,
	)...)
	closedModel := catalog.ModelIDClaudeOpus48.String()
	md := &router.RoutingMetadata{
		CandidateModels: []string{"moonshotai/kimi-k3.1", "z-ai/glm-5.4", "deepseek/deepseek-v4.1-flash", closedModel},
		CandidateProviders: map[string]string{
			"moonshotai/kimi-k3.1":         providers.ProviderFireworks,
			"z-ai/glm-5.4":                 providers.ProviderCodeFastUnlimitedOpenAI,
			"deepseek/deepseek-v4.1-flash": providers.ProviderFireworks,
			closedModel:                    providers.ProviderAnthropic,
		},
	}
	ctx := workerStrictContext()
	failed := router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: "moonshotai/kimi-k3.1", Metadata: md}

	siblings := svc.siblingFailoverDecisions(ctx, failed)
	require.NotEmpty(t, siblings, "the rescue walk still enumerates candidates")
	byModel := make(map[string]router.Decision, len(siblings))
	for _, decision := range siblings {
		byModel[decision.Model] = decision
		bindings := providerNames(svc.resolveBindingsForDispatch(ctx, decision))
		if decision.Model == closedModel {
			assert.Empty(t, bindings, "the configured closed sibling %s is denied at binding resolution", closedModel)
			continue
		}
		assert.Equal(t, twoGroupProviders(), bindings,
			"open sibling %s resolves the exact nonempty four-provider included pool", decision.Model)
		for _, metered := range []string{
			providers.ProviderCodeFastPAYGOpenAI,
			providers.ProviderCodeFastPAYGAnthropic,
			providers.ProviderFireworks,
			providers.ProviderOpenRouter,
			providers.ProviderAnthropic,
		} {
			assert.NotContains(t, bindings, metered, "rescue for %s must never dial configured non-included endpoint %s", decision.Model, metered)
		}
	}
	require.Contains(t, byModel, "z-ai/glm-5.4", "the open sibling is enumerated")
	require.Contains(t, byModel, "deepseek/deepseek-v4.1-flash", "the configured metered open candidate is enumerated")
	require.Contains(t, byModel, closedModel, "the configured closed candidate is enumerated")
	assert.Equal(t, providers.ProviderFireworks, byModel["deepseek/deepseek-v4.1-flash"].Provider,
		"the metered candidate really leads through its configured metered provider before bindings are filtered")
	assert.Equal(t, twoGroupProviders(), providerNames(svc.resolveBindingsForDispatch(ctx, byModel["z-ai/glm-5.4"])),
		"the open sibling resolves all four included endpoints")
	assert.Equal(t, twoGroupProviders(), providerNames(svc.resolveBindingsForDispatch(ctx, failed)),
		"the failed endpoint's own model still offers the whole included pool of both groups")
}

func TestWorkerStrictTwoGroupsAuthorizeOnlyIncludedAttempts(t *testing.T) {
	svc := workerService(t, append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastPAYGAnthropic,
		providers.ProviderFireworks,
		providers.ProviderAnthropic,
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
		{Provider: providers.ProviderAnthropic, CatalogID: catalog.ModelIDClaudeOpus48.String()},
	} {
		require.ErrorIs(t, authorize(ctx, target), credentials.ErrWorkerIncludedSubscriptionOnly,
			"configured non-included target %s/%s", target.Provider, target.CatalogID)
	}
}

// Credits off removes the deployment's own keys from the funded set, so the
// included endpoints are not callable either. The strict guard cannot repair
// that: a subscription-only benchmark installation needs credits on, or a
// customer-funded key of its own.
func TestWorkerStrictTwoGroupsWithCreditsDisabledServeNothing(t *testing.T) {
	svc := workerService(t, append(twoGroupProviders(),
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
		providers.ProviderAnthropic,
	)...)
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
	for _, target := range []inference.Target{
		{Provider: providers.ProviderCodeFastPAYGOpenAI, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderFireworks, CatalogID: "moonshotai/kimi-k3.1"},
		{Provider: providers.ProviderAnthropic, CatalogID: catalog.ModelIDClaudeOpus48.String()},
	} {
		require.ErrorIs(t, authorize(ctx, target), credentials.ErrWorkerIncludedSubscriptionOnly,
			"configured non-included target %s/%s stays denied by the worker guard", target.Provider, target.CatalogID)
	}
}

// Without the second deployment key the second-key bindings do not exist, so
// workerIncludedProviders must narrow the enabled set to the keyed primary pair
// and never admit the unkeyed sibling endpoints.
func TestWorkerStrictTwoGroupsMissingSecondKeyKeepsOnlyKeyedPrimaryPair(t *testing.T) {
	svc := workerService(t,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
		providers.ProviderAnthropic,
	)
	_, secondKeyed := svc.credentials.KeyedProviders[providers.ProviderCodeFastUnlimitedOpenAI2]
	require.False(t, secondKeyed, "the second Unlimited key is unset in this installation")

	enabled := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:     {},
		providers.ProviderCodeFastUnlimitedAnthropic:  {},
		providers.ProviderCodeFastUnlimitedOpenAI2:    {},
		providers.ProviderCodeFastUnlimitedAnthropic2: {},
		providers.ProviderCodeFastPAYGOpenAI:          {},
		providers.ProviderFireworks:                   {},
		providers.ProviderAnthropic:                   {},
	}
	assert.Equal(t, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
	}, workerIncludedProviders(svc, enabled),
		"an unset second key keeps only the keyed primary pair in the included pool")
}
