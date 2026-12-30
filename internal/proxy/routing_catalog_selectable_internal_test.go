package proxy

import (
	"context"
	"net/http"
	"testing"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two builds of the same family: 1017 is tiered and served by Fireworks,
// DeepInfra and Concentrate, 1214 is an untiered HMM-only build on Fireworks.
const (
	flashBuild1017  = "deepseek/deepseek-v4.1-flash-1017"
	flashBuild1214  = "deepseek/deepseek-v4.1-flash-1214"
	unmeasuredOpus  = "claude-opus-5-5"
	forceOnlyMythos = "claude-mythos-5-2"
)

func selectionCatalog(keyedProviders ...string) *RoutingCatalog {
	return NewRoutingCatalog(withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, "claude-haiku-4-5", nil)).
		WithDeploymentKeyedProviders(keyed(keyedProviders...)))
}

func selectionContext() context.Context {
	return context.WithValue(context.Background(), requestcontext.InstallationIDContextKey{}, uuid.NewString())
}

func countID(models []string, id string) int {
	count := 0
	for _, model := range models {
		if model == id {
			count++
		}
	}
	return count
}

// The listing is the selection catalog filtered by what this key can reach, so a
// build the pool file never measured stays listed and no route is collapsed.
func TestSelectableModels_KeepsDistinctBuildsAndUnmeasuredModels(t *testing.T) {
	models := selectionCatalog(providers.ProviderFireworks, providers.ProviderAnthropic).SelectableModels(selectionContext(), http.Header{})

	assert.Equal(t, 1, countID(models, flashBuild1017), "a tiered build is listed once")
	assert.Equal(t, 1, countID(models, flashBuild1214), "an untiered build of the same family stays its own entry")
	assert.Contains(t, models, unmeasuredOpus, "a closed-source model the open-weights pool never measured is listed")
	assert.Contains(t, models, forceOnlyMythos, "a force-model-only model stays selectable")
	assert.NotContains(t, models, "gpt-5.6-sol", "a model on a provider this key cannot reach is not listed")
	assert.NotContains(t, models, string(router.ModelAutomaticAlias), "the handler owns the auto entry")
}

// A model with several provider routes stays listed while any one of them is
// reachable, and disappears only when none is.
func TestSelectableModels_FollowsEveryProviderRoute(t *testing.T) {
	secondRoute := selectionCatalog(providers.ProviderDeepInfra).SelectableModels(selectionContext(), http.Header{})
	assert.Equal(t, 1, countID(secondRoute, flashBuild1017), "the second route keeps the model listed once")
	assert.NotContains(t, secondRoute, flashBuild1214, "a build with no route on a reachable provider is not listed")

	bothExcluded := context.WithValue(selectionContext(),
		requestcontext.InstallationExcludedProvidersContextKey{}, []string{providers.ProviderFireworks, providers.ProviderDeepInfra})
	noRoute := selectionCatalog(providers.ProviderFireworks, providers.ProviderDeepInfra).SelectableModels(bothExcluded, http.Header{})
	assert.NotContains(t, noRoute, flashBuild1017, "every reachable route excluded leaves the model off the list")
}

func TestSelectableModels_IsolatesInstallations(t *testing.T) {
	svc := selectionCatalog(providers.ProviderFireworks)
	base := selectionContext()
	excluded := context.WithValue(base, requestcontext.InstallationExcludedModelsContextKey{}, []string{flashBuild1017})
	allowed := context.WithValue(base, requestcontext.InstallationAllowedModelsContextKey{}, []string{flashBuild1214})

	everything := svc.SelectableModels(base, http.Header{})
	without1017 := svc.SelectableModels(excluded, http.Header{})
	only1214 := svc.SelectableModels(allowed, http.Header{})

	assert.Contains(t, everything, flashBuild1017)
	assert.Contains(t, everything, flashBuild1214)
	assert.NotContains(t, without1017, flashBuild1017, "one installation's exclusion hides the model from it")
	assert.Contains(t, without1017, flashBuild1214)
	assert.Equal(t, []string{flashBuild1214}, only1214, "an allowlist shows only its own models")
	assert.Contains(t, svc.SelectableModels(base, http.Header{}), flashBuild1017, "another installation's settings never leak into a later request")
}

// The deployment holds a key only for one provider while the caller brings an
// authorized Claude subscription, so the Anthropic-only model is reachable
// through the subscription lane and must stay listed, like the /model picker.
func TestSelectableModels_KeepsSubscriptionModelsWithoutDeploymentKey(t *testing.T) {
	clients := dispatch.NewClients(map[string]providers.Client{
		providers.ProviderAnthropic: &fakeClient{name: providers.ProviderAnthropic},
	})
	svc := NewRoutingCatalog(withHMMPorts(NewService(nil, clients, nil, nil, false, "", "", nil)).
		WithDeploymentKeyedProviders(keyed(providers.ProviderFireworks)))
	ctx := context.WithValue(selectionContext(), credentials.AnthropicSubscriptionContextKey{}, "sk-ant-oat01-synthetic-token")

	models := svc.SelectableModels(ctx, http.Header{})

	assert.Contains(t, models, forceOnlyMythos, "a model served only by the subscription provider stays listed")
	assert.Contains(t, models, unmeasuredOpus, "a multi-route model with a reachable subscription route stays listed")
	assert.Contains(t, models, flashBuild1214, "the keyed deployment provider keeps serving its own models")
	assert.NotContains(t, models, "gpt-5.6-sol", "a provider with neither a deployment key nor the caller's subscription stays unreachable")
	assert.NotContains(t, svc.SelectableModels(selectionContext(), http.Header{}), forceOnlyMythos,
		"without the subscription the same model is unreachable again")
}

func TestSelectableModels_WithoutReachableProvidersListsNothing(t *testing.T) {
	require.Empty(t, selectionCatalog().SelectableModels(selectionContext(), http.Header{}))
}
