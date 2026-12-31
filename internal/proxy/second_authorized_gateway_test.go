package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

type gatewayAttempt struct {
	provider string
	keyID    string
	baseURL  string
	wire     string
}

type gatewayTransport struct {
	fakeProvider
	winner   string
	attempts []gatewayAttempt
}

func (f *gatewayTransport) Proxy(ctx context.Context, d router.Decision, p providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	creds := credentials.CredentialsFromContext(ctx)
	attempt := gatewayAttempt{provider: d.Provider}
	if creds != nil {
		attempt.keyID, attempt.baseURL = creds.ExternalKeyID, creds.BaseURL
		p.Body = requestcontext.ApplyModelAlias(ctx, p.Body, d.Model)
	}
	attempt.wire = jsonpath.GetBytes(p.Body, "model").String()
	f.attempts = append(f.attempts, attempt)
	f.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	if d.Provider == f.winner {
		f.proxyErr = nil
		// Both gateways are OpenAI-compatible custom providers, so the upstream
		// wire format is OpenAI even on the /v1/messages ingress (cross-format).
		writeOpenAISuccess(w, jsonpath.GetBytes(p.Body, "model").String())
	}
	return f.fakeProvider.Proxy(ctx, d, p, w, r)
}

func TestSecondAuthorizedGatewayServesSameCatalogModel(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		for _, mode := range []string{"second gateway", "missing alias"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				checkSecondAuthorizedGateway(t, path, mode)
			})
		}
	}
}

func checkSecondAuthorizedGateway(t *testing.T, path, mode string) {
	t.Helper()
	model := secondGatewayCatalogModel(t)
	id := uuid.NewString()
	a, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	b, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	if a > b {
		a, b = b, a
	}
	keys := []*auth.ExternalAPIKey{
		{ID: "gw-a", Provider: a, InstallationID: id, Plaintext: []byte("synthetic-a"),
			BaseURL: "https://gateway-a.example.com/v1", ModelAliases: map[string]string{model: "wire-a"}},
		{ID: "gw-b", Provider: b, InstallationID: id, Plaintext: []byte("synthetic-b"),
			BaseURL: "https://gateway-b.example.com/v1", ModelAliases: map[string]string{model: "wire-b"}},
	}
	if mode == "missing alias" {
		keys[1].ModelAliases = map[string]string{"unrelated-model": "wire-b"}
	}
	unrelated := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
	gateways := &gatewayTransport{winner: b}
	clients := map[string]providers.Client{
		providers.CustomOpenAIAdapter: gateways,
		providers.ProviderOpenAI:      unrelated,
		providers.ProviderAnthropic:   unrelated,
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, nil, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	const strategy router.Strategy = "test-auto"
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: shortRanking{choices: []router.Decision{
		{Model: model, Provider: a}, {Model: model, Provider: providers.ProviderOpenAI},
	}}})
	proxy.WithDeps(svc, proxy.Deps{BYOKOnly: true, DeploymentKeyedProviders: map[string]struct{}{},
		Dispatch: &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}}})
	svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
	ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(id), strategy), keys, nil)
	serve := svc.ProxyOpenAIChatCompletion
	if path == "/v1/messages" {
		serve = svc.ProxyMessages
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	err = serve(ctx, []byte(`{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
	require.Empty(t, unrelated.proxyBodies, "an unrelated provider was called")
	require.Empty(t, unrelated.proxyCreds)
	if mode == "missing alias" {
		require.Error(t, err)
		// Gateway B has no alias for the model, so gateway A is the only target.
		// As the sole route it is retried up to MaxSameBindingRetries on the
		// retryable 503; the point of this case is that B is never called.
		require.Len(t, gateways.attempts, 1+dispatch.MaxSameBindingRetries)
		for _, attempt := range gateways.attempts {
			require.Equal(t, a, attempt.provider)
			require.Equal(t, "gw-a", attempt.keyID)
		}
		return
	}
	require.NoError(t, err, "attempts %+v", gateways.attempts)
	require.Equal(t, b, rec.Header().Get(requestcontext.HeaderRouterProvider))
	require.Len(t, gateways.attempts, 2)
	require.Equal(t, []gatewayAttempt{
		{provider: a, keyID: "gw-a", baseURL: "https://gateway-a.example.com/v1", wire: "wire-a"},
		{provider: b, keyID: "gw-b", baseURL: "https://gateway-b.example.com/v1", wire: "wire-b"},
	}, gateways.attempts)
}

func secondGatewayCatalogModel(t *testing.T) string {
	t.Helper()
	for _, m := range catalog.Models {
		if m.Tier == catalog.TierUnknown || m.ForceModelOnly || m.Source != catalog.SourceOpenSource {
			continue
		}
		for _, b := range m.Providers {
			if providers.IsOpenAICompat(b.Provider) && !providers.IsGateway(b.Provider) && !b.ForceModelOnly {
				return m.ID
			}
		}
	}
	t.Fatal("no known-tier catalog model with an OpenAI-compatible binding")
	return ""
}
