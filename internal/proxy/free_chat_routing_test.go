package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/api/openai"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/paymentedge"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

func TestExactIncludedBuildRoutesOrdinaryAutoWithoutSponsor(t *testing.T) {
	const id = "deepseek/deepseek-v4.1-flash-1214"
	enabled := map[string]struct{}{
		providers.ProviderCodeFastUnlimitedOpenAI:    {},
		providers.ProviderCodeFastUnlimitedAnthropic: {},
		providers.ProviderFireworks:                  {},
		providers.ProviderOpenRouter:                 {},
	}
	included := catalog.CodeFastModels()
	resolver := policy.NewResolver(candidates.ModelSet(included), enabled, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	resolved := resolver.Resolve(router.Request{
		RequestedModel:   "auto",
		Candidates:       router.Candidates{AllowedModels: candidates.ModelSet(included)},
		EnabledProviders: enabled,
	})
	var exact []policy.Candidate
	for _, candidate := range resolved.Candidates {
		if candidate.CatalogID == id {
			exact = append(exact, candidate)
		}
	}
	require.Len(t, exact, 1, "ordinary Auto sees the included model without sponsor context")
	require.Equal(t, "deepseek-v4.1-flash-1214", exact[0].UpstreamID)
	require.InDelta(t, 0.01, exact[0].InputUSDPer1M, 1e-9)
	require.InDelta(t, 0.01, exact[0].OutputUSDPer1M, 1e-9)
	var includedEndpoints []policy.Binding
	for _, endpoint := range resolved.BindingsForCatalog(id) {
		if providers.CodeFastBillingPool(endpoint.Provider) == providers.CodeFastPoolUnlimited {
			includedEndpoints = append(includedEndpoints, endpoint)
		}
	}
	require.Len(t, includedEndpoints, 2, "both included endpoints remain available")
	for _, endpoint := range includedEndpoints {
		require.Equal(t, "deepseek-v4.1-flash-1214", endpoint.UpstreamID)
		require.Contains(t, []string{providers.ProviderCodeFastUnlimitedOpenAI, providers.ProviderCodeFastUnlimitedAnthropic}, endpoint.Provider)
	}
	bindings := dispatch.OrderedBindings(dispatch.BindingRequest{
		Decision:                 router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: id},
		DeploymentKeyedProviders: enabled,
	})
	require.Len(t, bindings, 2, "unlimited funding cannot fall back to Fireworks or another paid provider")
	for _, binding := range bindings {
		require.True(t, binding.CodeFastIncluded)
		require.Equal(t, "deepseek-v4.1-flash-1214", binding.UpstreamID)
		require.Equal(t, providers.CodeFastPoolUnlimited, providers.CodeFastBillingPool(binding.Provider))
	}
	price, ok := catalog.PrimaryPriceFor(id)
	require.True(t, ok)
	require.Equal(t, catalog.Pricing{InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadMultiplier: 0.003 / 0.15}, price)
}

type sponsorReservation struct{ paymentedge.PostgresDB }

func (sponsorReservation) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestFreeChatNeverFallsBackToPaidBinding(t *testing.T) {
	const chosen = "deepseek/deepseek-v4.1-flash"
	const gateway = providers.ProviderCodeFastUnlimitedOpenAI
	const paid = providers.ProviderOpenRouter
	const prompt = `{"messages":[{"role":"user","content":"hello"}]}`
	for _, tc := range []struct {
		name, provider, model string
		busy                  bool
		calls                 int
	}{
		{"automatic", gateway, chosen, false, 1},
		{"busy", gateway, chosen, true, 1},
		{"another included model", gateway, "z-ai/glm-5.4", false, 1},
		{"unapproved included build", gateway, "deepseek/deepseek-v4.1-flash-1214", false, 0},
		{"paid provider", paid, chosen, false, 0},
		{"non-included model", gateway, "gpt-5.5", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := &fakeRouter{decision: router.Decision{Provider: tc.provider, Model: tc.model}}
			success := func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`))
			}
			included, other := &fakeProvider{proxyResponse: success}, &fakeProvider{proxyResponse: success}
			if tc.busy {
				included.proxyResponse = nil
				included.proxyErr = &providers.UpstreamErrorResponse{Status: 429, Headers: http.Header{"Retry-After": {"7"}}, Body: []byte("private provider response")}
			}
			svc := proxy.WithStrategyPorts(proxy.NewService(fr, dispatch.NewClients(map[string]providers.Client{gateway: included, paid: other}), nil, nil, false, paid, chosen, nil), hmm.ServingPorts()).WithDeploymentKeyedProviders(map[string]struct{}{gateway: {}, paid: {}}).WithRetrySleep(noRetrySleep)
			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				ctx := requestcontext.WithClientIdentity(c.Request.Context(), requestcontext.ClientIdentity{ClientApp: "synthetic"})
				c.Request = c.Request.WithContext(ctx)
				c.Next()
			})
			engine.POST("/v1/chat/completions", openai.ChatCompletionHandler(svc, nil, ingress.ErrorVocabulary{Classify: proxy.ClassifyDispatchError, TerminalMessage: proxy.TerminalErrorMessage}))
			free := paymentedge.WithFreeChat(engine, "rk_synthetic_sponsor", "auto", "rk_synthetic_paid", sponsorReservation{})
			out := httptest.NewRecorder()
			free.ServeHTTP(out, httptest.NewRequestWithContext(t.Context(), "POST", "/v1/free/chat/completions", strings.NewReader(prompt)))
			require.Empty(t, other.proxyBodies)
			require.Len(t, included.proxyBodies, tc.calls)
			require.NotNil(t, fr.capturedReq)
			require.Equal(t, "auto", fr.capturedReq.RequestedModel)
			require.Equal(t, map[string]struct{}{gateway: {}}, fr.capturedReq.EnabledProviders)
			require.Len(t, fr.capturedReq.Candidates.AllowedModels, 4)
			require.NotContains(t, fr.capturedReq.Candidates.AllowedModels, "deepseek/deepseek-v4.1-flash-1214")
			roster := append(catalog.CodeFastSponsorModels(), "gpt-5.5")
			resolver := policy.NewResolver(candidates.ModelSet(roster), map[string]struct{}{gateway: {}, paid: {}}, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
			resolved := resolver.Resolve(*fr.capturedReq)
			require.Len(t, resolved.Candidates, 4)
			for _, candidate := range resolved.Candidates {
				require.Equal(t, gateway, candidate.Provider)
				require.Contains(t, catalog.CodeFastModels(), candidate.CatalogID)
			}
			if tc.busy {
				require.Equal(t, 429, out.Code)
				require.Equal(t, "7", out.Header().Get("Retry-After"))
				second := httptest.NewRecorder()
				free.ServeHTTP(second, httptest.NewRequestWithContext(t.Context(), "POST", "/v1/free/chat/completions", strings.NewReader(prompt)))
				require.Equal(t, 429, second.Code)
				require.Len(t, included.proxyBodies, 1)
				require.Empty(t, other.proxyBodies)
				require.Contains(t, out.Body.String(), "wait")
				require.NotContains(t, out.Body.String(), "private")
			} else if tc.calls > 0 {
				require.Equal(t, 200, out.Code)
				require.Contains(t, out.Body.String(), "OK")
			} else {
				require.GreaterOrEqual(t, out.Code, 400)
			}
		})
	}
}
