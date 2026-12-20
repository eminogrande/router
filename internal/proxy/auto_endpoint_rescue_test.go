package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/subscriptionlane"
)

func TestAutoDeploymentFailureReachesSavedEndpoint(t *testing.T) {
	pool := newBackupScorer(t).choices
	primary, sibling := pool[0], pool[1]
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		for _, mode := range []string{"direct", "after sibling", "second endpoint", "ranked roster", "outside roster", "policy pin", "other installation", "credential error", "missing alias", "disabled", "restricted", "unpayable fee"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				checkDeploymentEndpointRescue(t, primary, sibling, path, mode)
			})
		}
	}
}

func checkDeploymentEndpointRescue(t *testing.T, primary, sibling router.Decision, path, mode string) {
	t.Helper()
	const strategy router.Strategy = "test-auto"
	id := uuid.NewString()
	keys, provider := testEndpointKeys(t, id, "single")
	backup := router.Decision{Model: "b-new", Provider: provider}
	deployment := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
	saved := &endpointTransport{winner: provider}
	other := &fakeProvider{proxyErr: deployment.proxyErr}
	clients := map[string]providers.Client{primary.Provider: deployment, providers.CustomOpenAIAdapter: saved}
	keyed := map[string]struct{}{primary.Provider: {}}
	policySpec := policy.StrategySpec{Strategy: strategy, Router: shortRanking{choices: []router.Decision{primary, backup}}}
	ctx := router.WithStrategy(authedCtx(id), strategy)
	switch mode {
	case "ranked roster", "outside roster", "policy pin":
		selected := primary
		selected.Metadata = &router.RoutingMetadata{
			PolicyGroup: "high", RosterFailover: true, PolicyPinHonoured: mode == "policy pin",
			CandidateModels:    []string{primary.Model, backup.Model},
			CandidateProviders: map[string]string{primary.Model: primary.Provider, backup.Model: provider},
			RescueModels:       []string{backup.Model},
		}
		if mode == "outside roster" {
			selected.Metadata.RescueModels = []string{primary.Model}
		}
		policySpec.Router = &fakeRouter{decision: selected}
	case "second endpoint":
		keys, provider = testEndpointKeys(t, id, "same-model")
		saved.winner = provider
		policySpec.Router = shortRanking{choices: []router.Decision{primary, {Model: "a-new", Provider: keys[0].Provider}}}
	case "after sibling":
		clients[sibling.Provider] = other
		keyed[sibling.Provider] = struct{}{}
		policySpec.Router = &backupScorer{choices: []router.Decision{primary, backup, sibling}}
	case "other installation":
		keys[0].InstallationID = uuid.NewString()
	case "credential error":
		keys[0].CredentialError = dispatch.ErrAuthorizationDenied
	case "missing alias":
		keys[0].ModelAliases = map[string]string{"unrelated": "wire-b"}
	case "restricted":
		ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{primary.Model}})
	case "unpayable fee":
		ctx, _ = billing.NewService(&capturingBillingRepo{}).WithByokFeeRate(0.05).TripSubscriptionLane(ctx, subscriptionlane.CreditsDepletedCovered)
	}
	svc := makeProxyService(router.Decision{}, clients).WithPolicyStrategy(policySpec)
	if mode == "disabled" {
		svc.WithExcludedProvidersOverride([]string{provider})
	}
	proxy.WithDeps(svc, proxy.Deps{
		DeploymentKeyedProviders: keyed,
		Dispatch:                 &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}},
	})
	serve := svc.ProxyOpenAIChatCompletion
	if path == "/v1/messages" {
		serve = svc.ProxyMessages
	}
	ctx = credentials.WithExternalKeys(ctx, keys, nil)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`)
	err := serve(ctx, body, rec, req)
	if mode == "second endpoint" {
		require.NoError(t, err)
		require.Equal(t, []string{keys[0].Provider, provider}, saved.tried)
		require.Equal(t, keys[1].ID, saved.proxyCreds[1].ExternalKeyID)
		return
	}
	if mode != "direct" && mode != "after sibling" && mode != "ranked roster" {
		require.Error(t, err)
		require.Empty(t, saved.tried)
		return
	}
	if mode == "after sibling" {
		require.Len(t, other.proxyCreds, 1)
	} else {
		require.Len(t, deployment.proxyCreds, 1)
	}
	require.NotEmpty(t, deployment.proxyCreds)
	require.Nil(t, deployment.proxyCreds[0])
	require.NoError(t, err, "deployment calls %d, saved calls %d", len(deployment.proxyCreds), len(saved.tried))
	require.Equal(t, []string{provider}, saved.tried)
	require.NotNil(t, saved.proxyCreds[0])
	require.Equal(t, keys[0].ID, saved.proxyCreds[0].ExternalKeyID)
	require.Equal(t, provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
}
