package proxy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/server/middleware"
)

type codeFastWireRequest struct {
	provider string
	path     string
	body     []byte
	auth     string
	apiKey   string
}

type codeFastWireServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []codeFastWireRequest
	status   map[string]int
}

func newCodeFastWireServer(t *testing.T) *codeFastWireServer {
	t.Helper()
	s := &codeFastWireServer{status: map[string]int{}}
	paths := map[string]string{
		"/v1/chat/completions": providers.ProviderCodeFastPAYGOpenAI,
		"/v1/messages":         providers.ProviderCodeFastPAYGAnthropic,
		"/core/packages/unlimited/v1/chat/completions": providers.ProviderCodeFastUnlimitedOpenAI,
		"/core/packages/unlimited/v1/messages":         providers.ProviderCodeFastUnlimitedAnthropic,
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provider, ok := paths[r.URL.Path]
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read synthetic request body: %v", err)
			http.Error(w, "could not read request body", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.requests = append(s.requests, codeFastWireRequest{provider: provider, path: r.URL.Path, body: body, auth: r.Header.Get("Authorization"), apiKey: r.Header.Get("X-Api-Key")})
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		status := s.status[provider]
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"synthetic unavailable"}}`)
			return
		}
		model := gjson.GetBytes(body, "model").String()
		if providers.FamilyFor(provider) == providers.FamilyAnthropic {
			_, _ = io.WriteString(w, `{"id":"msg_synthetic","type":"message","role":"assistant","model":`+strconvQuote(model)+`,"content":[{"type":"text","text":"route-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":3}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"chat_synthetic","object":"chat.completion","model":`+strconvQuote(model)+`,"choices":[{"index":0,"message":{"role":"assistant","content":"route-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (s *codeFastWireServer) calls(provider string) []codeFastWireRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []codeFastWireRequest
	for _, request := range s.requests {
		if request.provider == provider {
			out = append(out, request)
		}
	}
	return out
}

func (s *codeFastWireServer) service(first, second router.Decision, enabled ...string) (*proxy.Service, context.Context) {
	const strategy router.Strategy = "codefast-billing-wire-test"
	picker := &channelPicker{first: first, second: second}
	clients := map[string]providers.Client{
		providers.ProviderCodeFastPAYGOpenAI: openaicompat.NewClientWithModelIDMap(
			"synthetic-codefast-key", s.URL+"/v1", map[string]string{"moonshotai/kimi-k3.1": "kimi-k3.1-pro", "qwen/qwen4-max": "qwen4-max"}),
		providers.ProviderCodeFastPAYGAnthropic: anthropic.NewClient(
			"synthetic-codefast-key", s.URL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey)),
		providers.ProviderCodeFastUnlimitedOpenAI: openaicompat.NewClientWithModelIDMap(
			"synthetic-codefast-key", s.URL+"/core/packages/unlimited/v1", map[string]string{"moonshotai/kimi-k3.1": "kimi-k3.1-pro", "qwen/qwen4-max": "qwen4-max"}),
		providers.ProviderCodeFastUnlimitedAnthropic: anthropic.NewClient(
			"synthetic-codefast-key", s.URL+"/core/packages/unlimited", anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey)).WithModelIDMap(map[string]string{"moonshotai/kimi-k3.1": "kimi-k3.1-pro"}),
	}
	if len(enabled) > 0 {
		allowed := make(map[string]struct{}, len(enabled))
		for _, provider := range enabled {
			allowed[provider] = struct{}{}
		}
		for provider := range clients {
			if _, ok := allowed[provider]; !ok {
				delete(clients, provider)
			}
		}
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, newFakePinStore(), false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	keyed := make(map[string]struct{}, len(clients))
	for provider := range clients {
		keyed[provider] = struct{}{}
	}
	svc.WithDeploymentKeyedProviders(keyed).WithRetrySleep(noRetrySleep)
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: picker})
	return svc, router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
}

func TestCodeFastBillingRoutesSyntheticRequestResponse(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model, upstream, effort string
		anthropicImage                          bool
	}{
		{name: "PAYG OpenAI", provider: providers.ProviderCodeFastPAYGOpenAI, model: "moonshotai/kimi-k3.1", upstream: "kimi-k3.1-pro", effort: "max"},
		{name: "PAYG Anthropic", provider: providers.ProviderCodeFastPAYGAnthropic, model: "claude-sonnet-5", upstream: "claude-sonnet-5", effort: "high", anthropicImage: true},
		{name: "unlimited OpenAI", provider: providers.ProviderCodeFastUnlimitedOpenAI, model: "qwen/qwen4-max", upstream: "qwen4-max", effort: "xhigh"},
		{name: "unlimited Anthropic", provider: providers.ProviderCodeFastUnlimitedAnthropic, model: "moonshotai/kimi-k3.1", upstream: "kimi-k3.1-pro", effort: "high", anthropicImage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newCodeFastWireServer(t)
			decision := router.Decision{Provider: tc.provider, Model: tc.model, Reason: router.ReasonUserForceModel}
			svc, ctx := server.service(decision, router.Decision{Provider: providers.ProviderCodeFastPAYGOpenAI, Model: tc.model}, tc.provider)
			requestedEffort := tc.effort
			if requestedEffort == "xhigh" {
				requestedEffort = "max"
			}
			payload := map[string]any{
				"model": tc.model, "max_tokens": 1024, "reasoning_effort": requestedEffort,
				"messages": []any{map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "Name a tree."},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
				}}},
			}
			if tc.provider == providers.ProviderCodeFastPAYGOpenAI {
				payload["thinking"] = map[string]any{"type": "enabled"}
			}
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set(middleware.ModelPassthroughHeader, "strict")
			var proxyErr error
			engine := gin.New()
			engine.POST("/v1/chat/completions", middleware.WithClassifierThread(svc, nil), func(c *gin.Context) {
				proxyErr = svc.ProxyOpenAIChatCompletion(c.Request.Context(), body, c.Writer, c.Request)
			})
			engine.ServeHTTP(rec, req)
			require.NoError(t, proxyErr, "synthetic upstream requests: %+v", server.requests)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "route-ok")
			require.Equal(t, tc.provider, rec.Header().Get(requestcontext.HeaderRouterProvider))

			calls := server.calls(tc.provider)
			require.Len(t, calls, 1)
			call := calls[0]
			assert.Equal(t, tc.upstream, gjson.GetBytes(call.body, "model").String())
			if providers.FamilyFor(tc.provider) == providers.FamilyAnthropic {
				assert.False(t, gjson.GetBytes(call.body, "reasoning_effort").Exists())
				assert.Equal(t, "synthetic-codefast-key", call.apiKey)
				assert.Empty(t, call.auth)
				assert.Equal(t, tc.effort, gjson.GetBytes(call.body, "output_config.effort").String())
				assert.Equal(t, "base64", gjson.GetBytes(call.body, "messages.0.content.1.source.type").String())
				assert.Equal(t, "image/png", gjson.GetBytes(call.body, "messages.0.content.1.source.media_type").String())
			} else {
				assert.Equal(t, tc.effort, gjson.GetBytes(call.body, "reasoning_effort").String())
				assert.Equal(t, "Bearer synthetic-codefast-key", call.auth)
				assert.Empty(t, call.apiKey)
				assert.False(t, gjson.GetBytes(call.body, "thinking").Exists())
				assert.Equal(t, "data:image/png;base64,iVBORw0KGgo=", gjson.GetBytes(call.body, "messages.0.content.1.image_url.url").String())
			}
			assert.Equal(t, tc.anthropicImage, providers.FamilyFor(tc.provider) == providers.FamilyAnthropic)
		})
	}
}

func TestCodeFastUnlimitedFailureNeverCallsPAYG(t *testing.T) {
	server := newCodeFastWireServer(t)
	server.status[providers.ProviderCodeFastUnlimitedOpenAI] = http.StatusServiceUnavailable
	first := router.Decision{Provider: providers.ProviderCodeFastUnlimitedOpenAI, Model: "moonshotai/kimi-k3.1", Reason: "auto"}
	second := router.Decision{Provider: providers.ProviderCodeFastUnlimitedAnthropic, Model: first.Model, Reason: "auto"}
	svc, ctx := server.service(first, second)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	err := svc.ProxyOpenAIChatCompletion(ctx, []byte(`{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "route-ok")
	require.Len(t, server.calls(providers.ProviderCodeFastUnlimitedOpenAI), 1)
	require.Len(t, server.calls(providers.ProviderCodeFastUnlimitedAnthropic), 1)
	require.Empty(t, server.calls(providers.ProviderCodeFastPAYGOpenAI))
	require.Empty(t, server.calls(providers.ProviderCodeFastPAYGAnthropic))
}
