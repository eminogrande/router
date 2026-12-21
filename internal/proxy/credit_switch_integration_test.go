package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

type creditSwitchCase struct {
	name             string
	status           int
	sse, only        bool
	route            string
	prefix           string
	late, allBlocked bool
}

func (tc creditSwitchCase) service(t *testing.T, failed, served *atomic.Int32) *proxy.Service {
	t.Helper()
	const primary = "qwen/qwen4-35b-a3b"
	const sibling = "deepseek/deepseek-v4-pro"
	const rejection = `{"error":{"message":"This request requires more credits, or fewer max_tokens. You requested up to 8192 tokens, but can only afford 49. Visit https://provider.example/settings/credits","code":402}}`

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		failed.Add(1)
		if tc.sse {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, tc.prefix+"data: "+rejection+"\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(tc.status)
		_, _ = io.WriteString(w, rejection)
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		if tc.allBlocked {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, rejection)
			return
		}
		if tc.route == "chatJSON" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"answer","object":"chat.completion","model":"deepseek/deepseek-v4-pro","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"answer","object":"chat.completion.chunk","model":"deepseek/deepseek-v4-pro","choices":[{"index":0,"delta":{"role":"assistant","content":"recovered"},"finish_reason":null}]}

data: {"id":"answer","object":"chat.completion.chunk","model":"deepseek/deepseek-v4-pro","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}

data: [DONE]

`)
	}))
	t.Cleanup(second.Close)
	md := &router.RoutingMetadata{CandidateModels: []string{primary}, CandidateProviders: map[string]string{primary: providers.ProviderOpenRouter}}
	if !tc.only {
		md.CandidateModels = append(md.CandidateModels, sibling)
		md.CandidateProviders[sibling] = providers.ProviderFireworks
	}
	return proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Model: primary, Provider: providers.ProviderOpenRouter, Metadata: md}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderOpenRouter: openaicompat.NewClient("synthetic", first.URL),
			providers.ProviderFireworks:  openaicompat.NewClient("synthetic", second.URL),
		}), nil, newFakePinStore(), false, providers.ProviderOpenRouter, primary, newCaptureTelemetry()), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenRouter: {}, providers.ProviderFireworks: {}}).WithRetrySleep(noRetrySleep)
}

func TestAutoCreditSwitch(t *testing.T) {
	for _, tc := range []creditSwitchCase{
		{name: "rejected", status: 402},
		{name: "translated", status: 400},
		{name: "stream", sse: true},
		{name: "wrapped", status: 200},
		{name: "exhausted", status: 402, only: true},
		{name: "streamExhausted", sse: true, only: true},
		{name: "keepalive", sse: true, prefix: ": OPENROUTER PROCESSING\n\n"},
		{name: "chat", status: 400, route: "chat"},
		{name: "chatJSON", status: 200, route: "chatJSON"},
		{name: "allBlocked", status: 402, route: "chatJSON", allBlocked: true},
		{name: "chatExhausted", status: 402, route: "chat", only: true},
		{name: "chatStream", sse: true, route: "chat", prefix: `data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}` + "\n\n"},
		{name: "responses", sse: true, route: "responses"},
		{name: "chatPartial", route: "chat", sse: true, prefix: `data: {"choices":[{"index":0,"delta":{"content":"visible"}}]}` + "\n\n", late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failed, served atomic.Int32
			svc := tc.service(t, &failed, &served)
			rec := httptest.NewRecorder()
			ctx := authedCtx("11111111-1111-1111-1111-111111111111")
			path, serve := "/v1/messages", svc.ProxyMessages
			body := []byte(`{"model":"auto","max_tokens":8192,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			terminal := "event: message_stop"
			switch tc.route {
			case "chat":
				path, serve, terminal = "/v1/chat/completions", svc.ProxyOpenAIChatCompletion, "data: [DONE]"
			case "chatJSON":
				path, serve, terminal = "/v1/chat/completions", svc.ProxyOpenAIChatCompletion, "chat.completion"
				body = []byte(`{"model":"auto","max_tokens":8192,"stream":false,"messages":[{"role":"user","content":"hello"}]}`)
			case "responses":
				path, serve, terminal = "/v1/responses", svc.ProxyOpenAIResponses, "response.completed"
				body = []byte(`{"model":"auto","max_output_tokens":8192,"stream":true,"input":"hello"}`)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
			err := serve(ctx, body, rec, req)
			require.NotContains(t, rec.Body.String(), "afford")
			require.NotContains(t, rec.Body.String(), "settings/credits")
			wantRefused := 1
			if tc.allBlocked {
				wantRefused = 2 // #3342: a credit-blocked provider is called again for another route
			}
			require.EqualValues(t, wantRefused, failed.Load())
			if tc.late {
				require.Error(t, err)
				require.Zero(t, served.Load())
				require.Contains(t, rec.Body.String(), "visible")
				return
			}
			if tc.only || tc.allBlocked {
				require.Error(t, err)
				if tc.only {
					require.Zero(t, served.Load())
				} else {
					require.EqualValues(t, 1, served.Load())
				}
				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				require.NotContains(t, rec.Body.String(), "credits")
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.EqualValues(t, 1, served.Load())
			require.Contains(t, rec.Body.String(), "recovered")
			require.Contains(t, rec.Body.String(), terminal)
			require.Equal(t, providers.ProviderFireworks, rec.Header().Get(requestcontext.HeaderRouterProvider))
		})
	}
}
