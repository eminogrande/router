package proxy_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAutoBlankChatCompletion(t *testing.T) {
	decision := slowSiblingDecision()
	other := decision.Metadata.CandidateProviders[slowSiblingModel]
	const blank = `{"choices":[{"message":{"role":"assistant","content":"","reasoning_content":"thinking"},"finish_reason":"length"}],"usage":{"completion_tokens":32,"completion_tokens_details":{"reasoning_tokens":32}}}`
	const answer = `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`
	reply := func(body string) *fakeProvider {
		return &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, body[:len(body)/2])
			_, _ = io.WriteString(w, body[len(body)/2:])
		}}
	}
	for _, tc := range []struct {
		name, body      string
		retry, explicit bool
	}{
		{"reasoning consumed output budget", blank, true, false},
		{"empty choices", `{"choices":[]}`, true, false},
		{"missing choices", `{"other":[]}`, false, false},
		{"unexpected choices", `{"choices":null}`, false, false},
		{"whitespace", `{"choices":[{"message":{"content":" \t"},"finish_reason":"stop"}]}`, true, false},
		{"explicit", blank, false, true},
		{"visible length", `{"choices":[{"message":{"content":"  abc  "},"finish_reason":"length"}]}`, false, false},
		{"refusal", `{"choices":[{"message":{"content":null,"refusal":"declined"},"finish_reason":"stop"}]}`, false, false},
		{"filtered", `{"choices":[{"message":{"content":null},"finish_reason":"content_filter"}]}`, false, false},
		{"tool", `{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"lookup"}}]},"finish_reason":"stop"}]}`, false, false},
		{"function", `{"choices":[{"message":{"content":"","function_call":{"name":"lookup"}},"finish_reason":"stop"}]}`, false, false},
		{"structured", `{"choices":[{"message":{"content":{"value":0}},"finish_reason":"stop"}]}`, false, false},
		{"over cap", `{"choices":[{"message":{"content":"","reasoning":"` + strings.Repeat("x", providers.MaxBufferedErrorBytes) + `"},"finish_reason":"length"}]}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := reply(tc.body), reply(answer)
			svc := makeProxyService(decision, map[string]providers.Client{decision.Provider: first, other: second})
			repo := &capturingBillingRepo{}
			proxy.WithDeps(svc, proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
				WithDeploymentKeyedProviders(map[string]struct{}{decision.Provider: {}, other: {}})
			model := router.ModelAutomaticAlias
			if tc.explicit {
				model = decision.Model
			}
			body := []byte(fmt.Sprintf(`{"model":%q,"max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`, model))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			require.NoError(t, svc.ProxyOpenAIChatCompletion(proxyContextWithExternalID(t, "synthetic"), body, rec, req))
			require.Len(t, first.proxyBodies, 1)
			if !tc.retry {
				require.Empty(t, second.proxyBodies)
				require.JSONEq(t, tc.body, rec.Body.String())
				return
			}
			require.Len(t, second.proxyBodies, 1)
			require.Equal(t, other, rec.Result().Header.Get(requestcontext.HeaderRouterProvider))
			require.JSONEq(t, answer, rec.Body.String())
			debits := repo.recordedDebits()
			require.Len(t, debits, 1)
			require.Equal(t, decision.Model, debits[0].RouterModel)
			price, ok := catalog.PriceFor(other, decision.Model)
			require.True(t, ok)
			want := catalog.USDToMicros(catalog.EffectiveInputCost(20, 0, 0, price, other, catalog.UsageModifiers{}) +
				catalog.EffectiveOutputCost(20, 5, price, catalog.UsageModifiers{}))
			require.Equal(t, want, debits[0].NotionalCostMicros)
			for _, sent := range [][]byte{first.proxyBodies[0], second.proxyBodies[0]} {
				require.EqualValues(t, 32, gjson.GetBytes(sent, "max_tokens").Int()+gjson.GetBytes(sent, "max_completion_tokens").Int())
			}
		})
	}
	t.Run("no alternate", func(t *testing.T) {
		first := reply(blank)
		svc := makeProxyService(decision, map[string]providers.Client{decision.Provider: first}).
			WithDeploymentKeyedProviders(map[string]struct{}{decision.Provider: {}}).
			WithSiblingFailover(false)
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, router.ModelAutomaticAlias))
		require.Error(t, svc.ProxyOpenAIChatCompletion(t.Context(), body, rec, req))
		require.Len(t, first.proxyBodies, 1)
		require.NotContains(t, rec.Body.String(), "thinking")
	})
}
