package proxy

import (
	"context"
	"net/http"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func workerStrictContext() context.Context {
	return flags.WithOverrides(context.Background(), flags.Overrides{
		Bools: map[flags.Key]bool{flags.KeyWorkerIncludedSubscriptionOnly: true},
	})
}

func workerService(t *testing.T, keyed ...string) *Service {
	t.Helper()
	clients := make(map[string]providers.Client, len(keyed))
	for _, provider := range keyed {
		clients[provider] = &fakeClient{}
	}
	set := make(map[string]struct{}, len(keyed))
	for _, provider := range keyed {
		set[provider] = struct{}{}
	}
	return newServiceWithProviders(t, clients).WithDeploymentKeyedProviders(set)
}

func providerNames(bindings []catalog.ProviderBinding) []string {
	out := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		out = append(out, binding.Provider)
	}
	return out
}

func TestWorkerStrictEligibilityKeepsOnlyVerifiedIncludedEndpoints(t *testing.T) {
	svc := workerService(t,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderCodeFastCodex,
		providers.ProviderFireworks,
		providers.ProviderOpenRouter,
	)
	eligibility, err := requestEligibility(workerStrictContext(), svc, providers.ProviderOpenAI, http.Header{})
	require.NoError(t, err)
	assert.Equal(t, map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
	}, eligibility.EnabledProviders)

	relaxed, relaxedErr := requestEligibility(context.Background(), svc, providers.ProviderOpenAI, http.Header{})
	require.NoError(t, relaxedErr)
	assert.Contains(t, relaxed.EnabledProviders, providers.ProviderFireworks, "the flag stays off by default")
}

func TestWorkerStrictEligibilityFailsClosedWithoutAnIncludedKey(t *testing.T) {
	svc := workerService(t, providers.ProviderFireworks, providers.ProviderCodeFastPAYGOpenAI, providers.ProviderOpenRouter)
	_, err := requestEligibility(workerStrictContext(), svc, providers.ProviderOpenAI, http.Header{})
	require.ErrorIs(t, err, policy.ErrNoRoutableModels)
}

func TestWorkerStrictAllowedModelsKeepOpenIncludedModelsOnly(t *testing.T) {
	strict := allowedModelsForRequest(workerStrictContext())
	require.NotEmpty(t, strict)
	assert.Equal(t, workerIncludedModelSet(), strict)
	assert.Contains(t, strict, "moonshotai/kimi-k3.1")
	assert.NotContains(t, strict, catalog.ModelIDClaudeOpus48.String())
	assert.NotContains(t, strict, "deepseek/deepseek-v4-pro", "an open model with no included endpoint is not eligible")
	assert.Nil(t, allowedModelsForRequest(context.Background()))

	narrowed := context.WithValue(workerStrictContext(), requestcontext.InstallationAllowedModelsContextKey{}, []string{"moonshotai/kimi-k3.1", catalog.ModelIDClaudeOpus48.String()})
	assert.Equal(t, map[string]struct{}{"moonshotai/kimi-k3.1": {}}, allowedModelsForRequest(narrowed))

	emptied := context.WithValue(workerStrictContext(), requestcontext.InstallationAllowedModelsContextKey{}, []string{catalog.ModelIDClaudeOpus48.String()})
	assert.NotNil(t, allowedModelsForRequest(emptied), "an allowlist with no authorized model must fail closed, not fall back to every model")
	assert.Empty(t, allowedModelsForRequest(emptied))
}

func TestWorkerStrictBindingsFallBackInsideTheIncludedPool(t *testing.T) {
	svc := workerService(t,
		providers.ProviderCodeFastUnlimitedOpenAI,
		providers.ProviderCodeFastUnlimitedAnthropic,
		providers.ProviderCodeFastPAYGOpenAI,
		providers.ProviderFireworks,
	)
	ctx := workerStrictContext()

	primary := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI})
	require.Len(t, primary, 2)
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, primary[0].Provider, "the decision's own included endpoint still leads")
	assert.Equal(t, providers.ProviderCodeFastUnlimitedAnthropic, primary[1].Provider)

	rescued := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderFireworks})
	assert.Equal(t, []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic}, providerNames(rescued))

	survivor := workerService(t, providers.ProviderCodeFastUnlimitedAnthropic, providers.ProviderFireworks).
		resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderFireworks})
	assert.Equal(t, []string{providers.ProviderCodeFastUnlimitedAnthropic}, providerNames(survivor), "the last authorized endpoint is still tried")

	paygDecision := svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastPAYGOpenAI})
	assert.Equal(t, []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic}, providerNames(paygDecision),
		"a PAYG decision recovers inside the included pool and never dials PAYG")
	assert.NotContains(t, providerNames(paygDecision), providers.ProviderCodeFastPAYGOpenAI)
	assert.Empty(t, svc.resolveBindingsForDispatch(ctx, router.Decision{Model: catalog.ModelIDClaudeOpus48.String(), Provider: providers.ProviderFireworks}),
		"a closed model is refused")

	relaxed := svc.resolveBindingsForDispatch(context.Background(), router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderFireworks})
	assert.Equal(t, providers.ProviderFireworks, relaxed[0].Provider, "defaults are unchanged without the flag")
}

func TestWorkerStrictBindingsRefuseEveryMeteredSurvivor(t *testing.T) {
	svc := workerService(t, providers.ProviderFireworks, providers.ProviderOpenRouter, providers.ProviderCodeFastPAYGOpenAI)
	ctx := workerStrictContext()
	for _, provider := range []string{providers.ProviderFireworks, providers.ProviderOpenRouter, providers.ProviderCodeFastPAYGOpenAI} {
		assert.Empty(t, svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: provider}), provider)
	}
	assert.Empty(t, svc.resolveBindingsForDispatch(ctx, router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI}),
		"an included endpoint without a deployment key is not authorized")
}

func workerTarget(provider, model string) inference.Target {
	return inference.Target{Provider: provider, CatalogID: model}
}

func TestWorkerStrictDisablesMeteredOverflowTargets(t *testing.T) {
	ctx := flags.WithOverrides(workerStrictContext(), flags.Overrides{Bools: map[flags.Key]bool{
		flags.KeyWorkerIncludedSubscriptionOnly:      true,
		flags.KeySubscriptionExhaustedOpenRouterOnly: true,
	}})
	target := router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderCodeFastUnlimitedOpenAI}
	assert.False(t, openRouterOverflowEnabled(ctx))
	assert.Equal(t, providers.ProviderCodeFastUnlimitedOpenAI, openRouterOverflowTarget(ctx, target).Provider)
	assert.True(t, openRouterOverflowEnabled(flags.WithOverrides(context.Background(), flags.Overrides{Bools: map[flags.Key]bool{flags.KeySubscriptionExhaustedOpenRouterOnly: true}})))
}

func TestWorkerStrictFundingAuthorizationRefusesEveryMeteredAttempt(t *testing.T) {
	svc := workerService(t, providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderFireworks)
	ctx := svc.withSubscriptionFundingAuthorization(workerStrictContext(), nil)
	authorize := dispatch.AuthorizationFromContext(ctx)
	require.NotNil(t, authorize)
	require.NoError(t, authorize(ctx, workerTarget(providers.ProviderCodeFastUnlimitedOpenAI, "moonshotai/kimi-k3.1")))
	for _, target := range []inference.Target{
		workerTarget(providers.ProviderFireworks, "moonshotai/kimi-k3.1"),
		workerTarget(providers.ProviderCodeFastPAYGOpenAI, "moonshotai/kimi-k3.1"),
		workerTarget(providers.ProviderAnthropic, catalog.ModelIDClaudeOpus48.String()),
	} {
		require.ErrorIs(t, authorize(ctx, target), credentials.ErrWorkerIncludedSubscriptionOnly, target)
	}
}
