package proxy_test

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/custom"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

type messagesEndpointRoundTrip func(*http.Request) (*http.Response, error)

func (f messagesEndpointRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCustomEndpointAutoMessages(t *testing.T) {
	for _, mode := range []string{"single", "alternate-model", "same-model"} {
		t.Run(mode, func(t *testing.T) {
			id := uuid.NewString()
			keys, _ := testEndpointKeys(t, id, mode)
			for _, key := range keys {
				var err error
				key.Provider, err = providers.NewCustomID("anthropic")
				require.NoError(t, err)
				key.BaseURL = "https://" + key.ID + ".example/v1"
			}
			if len(keys) > 1 && keys[0].Provider > keys[1].Provider {
				keys[0].Provider, keys[1].Provider = keys[1].Provider, keys[0].Provider
			}
			winner := keys[len(keys)-1]
			var tried []string
			transport := messagesEndpointRoundTrip(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.NoError(t, r.Body.Close())
				upstream := httptest.NewRecorder()
				key := keys[0]
				if r.URL.Host == winner.ID+".example" {
					key = winner
					writeAnthropicSuccess(upstream)
				} else {
					upstream.WriteHeader(http.StatusServiceUnavailable)
				}
				require.Equal(t, key.BaseURL+"/messages", r.URL.String())
				require.Equal(t, string(key.Plaintext), r.Header.Get("X-Api-Key"))
				require.Empty(t, r.Header.Get("Authorization"))
				require.Contains(t, slices.Collect(maps.Values(key.ModelAliases)), gjson.GetBytes(body, "model").String())
				tried = append(tried, key.ID)
				return upstream.Result(), nil
			})
			adapter := custom.New("anthropic", anthropic.NewCustomClient(&http.Client{Transport: transport}))
			clients := dispatch.NewClients(map[string]providers.Client{providers.CustomAnthropicAdapter: adapter})
			svc := proxy.WithStrategyPorts(proxy.NewService(nil, clients, nil, nil, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
			const strategy router.Strategy = "test-auto"
			resolver := policy.NewResolver(nil, nil, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
			scorer := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy}, firstAvailable{}, resolver)
			svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
			proxy.WithDeps(svc, proxy.Deps{BYOKOnly: true, DeploymentKeyedProviders: map[string]struct{}{}, Dispatch: &dispatch.Config{Rescue: dispatch.RescueConfig{SiblingFailover: true}}})
			svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
			ctx := credentials.WithExternalKeys(router.WithStrategy(authedCtx(id), strategy), keys, nil)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"auto","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`)
			require.NoError(t, svc.ProxyMessages(ctx, body, rec, req), "attempts %v", tried)
			require.Equal(t, winner.Provider, rec.Result().Header.Get(requestcontext.HeaderRouterProvider))
			require.Len(t, slices.Compact(tried), len(keys))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
			require.Contains(t, rec.Body.String(), "answer")
		})
	}
}
