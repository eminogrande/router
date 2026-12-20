package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

type firstAvailable struct{ policy.Decider }

func (firstAvailable) Decide(_ context.Context, q policy.Query) (policy.Result, error) {
	c := q.Candidates[0]
	return policy.Result{SchemaVersion: policy.SchemaVersionV1, Model: c.CatalogID, Provider: c.Provider}, nil
}

type endpointTransport struct {
	fakeProvider
	tried   []string
	winner  string
	sameKey bool
}

func (f *endpointTransport) Proxy(ctx context.Context, d router.Decision, p providers.PreparedRequest, w http.ResponseWriter, r *http.Request) error {
	f.tried = append(f.tried, d.Provider)
	f.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
	if f.sameKey {
		f.proxyErr = &providers.UpstreamErrorResponse{Status: 404, Body: []byte(`{"error":{"code":"model_not_found"}}`)}
	}
	if d.Provider == f.winner && (!f.sameKey || d.Model == "b-new") {
		f.proxyErr = nil
		writeOpenAISuccess(w, d.Model)
	}
	return f.fakeProvider.Proxy(ctx, d, p, w, r)
}

func TestCustomEndpointAuto(t *testing.T) {
	for _, mode := range []string{"same-key", "single", "alternate-model", "same-model", "last-of-21", "new-models", "short-rank", "disabled", "restricted"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.NewString()
			keys, b := testEndpointKeys(t, id, mode)

			client := &endpointTransport{winner: b, sameKey: mode == "same-key"}
			c := dispatch.NewClients(map[string]providers.Client{providers.CustomOpenAIAdapter: client})
			svc := proxy.WithStrategyPorts(proxy.NewService(nil, c, nil, nil, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
			const strategy router.Strategy = "test-auto"
			resolver := policy.NewResolver(nil, nil, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
			scorer := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy}, firstAvailable{}, resolver)
			spec := policy.StrategySpec{Strategy: strategy, Router: scorer}
			if mode == "short-rank" {
				spec.Router = shortRanking{choices: []router.Decision{{Model: "a-new", Provider: keys[0].Provider}, {Model: "b-new", Provider: keys[1].Provider}, {Model: "c-new", Provider: keys[2].Provider}, {Model: "d-new", Provider: keys[3].Provider}}}
			}
			svc.WithPolicyStrategy(spec)
			proxy.WithDeps(svc, proxy.Deps{BYOKOnly: true, DeploymentKeyedProviders: map[string]struct{}{}, Dispatch: &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}}})
			svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
			if mode == "disabled" {
				svc.WithExcludedProvidersOverride([]string{b})
			}
			ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(id), strategy), keys, nil)
			if mode == "restricted" {
				ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{"a-new"}})
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			err := svc.ProxyOpenAIChatCompletion(ctx, []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
			if mode == "disabled" || mode == "restricted" {
				require.Error(t, err)
				require.NotContains(t, client.tried, b)
				return
			}
			require.NoError(t, err, "attempts %d", len(client.tried))
			require.Equal(t, b, rec.Header().Get(requestcontext.HeaderRouterProvider))
			for i, p := range client.tried {
				require.NotNil(t, client.proxyCreds[i])
				require.Equal(t, p, client.proxyCreds[i].Provider)
				require.NotEmpty(t, client.proxyCreds[i].ExternalKeyID)
			}
			if mode == "same-key" {
				require.Len(t, client.tried, 2)
			}
			require.LessOrEqual(t, len(client.tried), len(keys)+2)
			require.Len(t, slices.Compact(client.tried), len(keys))
		})
	}
}

func testEndpointKeys(t *testing.T, id, mode string) ([]*auth.ExternalAPIKey, string) {
	t.Helper()
	a, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	b, err := providers.NewCustomID("openai")
	require.NoError(t, err)
	if a > b {
		a, b = b, a
	}
	second := "b-new"
	if mode == "same-model" || mode == "last-of-21" {
		second = "a-new"
	}
	keys := []*auth.ExternalAPIKey{
		{ID: "one", Provider: a, InstallationID: id, Plaintext: []byte("synthetic-a"), ModelAliases: map[string]string{"a-new": "wire-a"}},
		{ID: "two", Provider: b, InstallationID: id, Plaintext: []byte("synthetic-b"), ModelAliases: map[string]string{second: "wire-b"}},
	}
	if mode == "same-key" {
		keys[1].ModelAliases["a-new"] = "wire-a"
		return keys[1:], b
	}
	if mode == "single" {
		keys = keys[1:]
	}
	if mode == "last-of-21" {
		for len(keys) < 21 {
			provider, err := providers.NewCustomID("openai")
			require.NoError(t, err)
			keys = append(keys, &auth.ExternalAPIKey{ID: uuid.NewString(), Provider: provider, InstallationID: id, Plaintext: []byte("synthetic"), ModelAliases: map[string]string{second: "wire"}})
		}
		for _, key := range keys {
			if key.Provider > b {
				b = key.Provider
			}
		}
	}
	if mode == "new-models" {
		keys = nil
		for i := range 21 {
			p, err := providers.NewCustomID("openai")
			require.NoError(t, err)
			b = p
			keys = append(keys, &auth.ExternalAPIKey{ID: uuid.NewString(), Provider: p, InstallationID: id, Plaintext: []byte("synthetic"), ModelAliases: map[string]string{fmt.Sprintf("model-%02d", i): "wire"}})
		}
	}
	if mode == "short-rank" {
		for _, model := range []string{"c-new", "d-new", "d-new"} {
			provider, err := providers.NewCustomID("openai")
			require.NoError(t, err)
			keys = append(keys, &auth.ExternalAPIKey{ID: uuid.NewString(), Provider: provider, InstallationID: id, Plaintext: []byte("synthetic"), ModelAliases: map[string]string{model: "wire"}})
		}
		b = keys[4].Provider
	}
	return keys, b
}

func TestMixedEndpointAuto(t *testing.T) {
	testMixedEndpointAuto(t, "/v1/chat/completions")
	testMixedEndpointAuto(t, "/v1/messages")
}

func testMixedEndpointAuto(t *testing.T, path string) {
	t.Helper()
	for _, mode := range []string{"saved", "deployment", "disabled"} {
		t.Run(path+"/"+mode, func(t *testing.T) {
			id := uuid.NewString()
			keys, b := testEndpointKeys(t, id, "same-model")
			client := &endpointTransport{winner: b}
			paid := backupPool(t, 3).choices[0]
			deployment := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
			c := dispatch.NewClients(map[string]providers.Client{providers.CustomOpenAIAdapter: client, paid.Provider: deployment})
			svc := proxy.WithStrategyPorts(proxy.NewService(nil, c, nil, nil, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
			const strategy router.Strategy = "test-auto"
			svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: shortRanking{choices: []router.Decision{{Model: "a-new", Provider: keys[0].Provider}, paid}}})
			proxy.WithDeps(svc, proxy.Deps{DeploymentKeyedProviders: map[string]struct{}{paid.Provider: {}}, Dispatch: &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}}})
			svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
			want := b
			if mode != "saved" {
				want = paid.Provider
				deployment.proxyErr = nil
				deployment.proxyResponse = func(w http.ResponseWriter) { writeOpenAISuccess(w, paid.Model) }
				if mode == "disabled" {
					svc.WithExcludedProvidersOverride([]string{b})
				} else {
					client.winner = ""
				}
			}
			ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(id), strategy), keys, nil)
			rec := httptest.NewRecorder()
			serve := svc.ProxyOpenAIChatCompletion
			if path == "/v1/messages" {
				serve = svc.ProxyMessages
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
			err := serve(ctx, []byte(`{"model":"auto","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
			require.NoError(t, err)
			require.Equal(t, want, rec.Header().Get(requestcontext.HeaderRouterProvider))
			if mode == "disabled" {
				require.NotContains(t, client.tried, b)
			} else {
				require.Contains(t, client.tried, b)
			}
			if mode == "saved" {
				require.Empty(t, deployment.proxyCreds)
				require.Equal(t, "two", client.proxyCreds[len(client.proxyCreds)-1].ExternalKeyID)
			} else {
				require.Len(t, deployment.proxyCreds, 1)
				require.Nil(t, deployment.proxyCreds[0])
			}
		})
	}
}
