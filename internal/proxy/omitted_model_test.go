package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A client may omit the model entirely: the router answers with its automatic
// routing and reports the model that actually served in the response and in the
// recorded usage.
func TestOmittedModelIsServedAndReportsServedModel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		decision router.Decision
		body     string
		reply    string
		serve    func(*proxy.Service, []byte, http.ResponseWriter, *http.Request) error
	}{
		{
			name:     "chat",
			path:     "/v1/chat/completions",
			decision: router.Decision{Provider: providers.ProviderFireworks, Model: slowPrimaryModel, Reason: "scored"},
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":512,"stream":false}`,
			reply:    `{"choices":[{"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`,
			serve: func(svc *proxy.Service, body []byte, w http.ResponseWriter, r *http.Request) error {
				return svc.ProxyOpenAIChatCompletion(r.Context(), body, w, r)
			},
		},
		{
			name:     "messages",
			path:     "/v1/messages",
			decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-haiku-4-5", Reason: "scored"},
			body:     `{"messages":[{"role":"user","content":"hi"}],"max_tokens":512,"stream":false}`,
			reply:    `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"answer"}],"model":"claude-haiku-4-5","stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`,
			serve: func(svc *proxy.Service, body []byte, w http.ResponseWriter, r *http.Request) error {
				return svc.ProxyMessages(r.Context(), body, w, r)
			},
		},
		{
			name:     "responses",
			path:     "/v1/responses",
			decision: router.Decision{Provider: providers.ProviderOpenAI, Model: "gpt-6.1-sol", Reason: "scored"},
			body:     `{"input":"hi","stream":false}`,
			reply:    `{"id":"resp_1","object":"response","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":20,"output_tokens":5,"total_tokens":25}}`,
			serve: func(svc *proxy.Service, body []byte, w http.ResponseWriter, r *http.Request) error {
				return svc.ProxyOpenAIResponses(r.Context(), body, w, r)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.reply)
			}}
			svc := makeProxyService(tc.decision, map[string]providers.Client{tc.decision.Provider: upstream})
			repo := &capturingBillingRepo{}
			proxy.WithDeps(svc, proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
				WithDeploymentKeyedProviders(map[string]struct{}{tc.decision.Provider: {}})
			ctx := proxyContextWithExternalID(t, "synthetic")
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, tc.path, nil)
			recorder := httptest.NewRecorder()
			require.NoError(t, tc.serve(svc, []byte(tc.body), recorder, request))
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, tc.decision.Model, recorder.Header().Get(requestcontext.HeaderRouterModel), "the response header reports the served model")
			debits := repo.recordedDebits()
			require.Len(t, debits, 1, "the served turn is accounted exactly once")
			require.Equal(t, tc.decision.Model, debits[0].RouterModel, "the usage record reports the served model")
			if gjson.GetBytes(recorder.Body.Bytes(), "model").Exists() {
				require.Equal(t, tc.decision.Model, gjson.GetBytes(recorder.Body.Bytes(), "model").String(), "the response body reports the served model")
			}
		})
	}
}
