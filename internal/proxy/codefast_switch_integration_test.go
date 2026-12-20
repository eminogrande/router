package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

type channelPicker struct {
	first, second router.Decision
	requests      []router.Request
}

func (p *channelPicker) Route(_ context.Context, req router.Request) (router.Decision, error) {
	p.requests = append(p.requests, req)
	if _, enabled := req.EnabledProviders[p.first.Provider]; enabled {
		return p.first, nil
	}
	return p.second, nil
}

func testChannel(t *testing.T, target router.Decision, status int, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		assert.Equal(t, target.Model, gjson.GetBytes(body, "model").String())
		assert.Contains(t, string(body), "Name a tree.")
		if target.Provider == providers.ProviderCodeFastNova {
			assert.Equal(t, "/v1/messages", r.URL.Path)
			assert.Equal(t, "nova-test", r.Header.Get("X-Api-Key"))
			assert.Empty(t, r.Header.Get("Authorization"))
		} else {
			assert.Equal(t, "/v1/chat/completions", r.URL.Path)
			assert.Equal(t, "Bearer codex-test", r.Header.Get("Authorization"))
			assert.Empty(t, r.Header.Get("X-Api-Key"))
		}
		w.Header().Set("Content-Type", "application/json")
		calls.Add(1)
		if status != 0 {
			w.WriteHeader(status)
			if status == 200 {
				_, _ = io.WriteString(w, `{"id":"msg","type":"message","role":"assistant","content":[],"stop_reason":"max_tokens","usage":{"input_tokens":20,"output_tokens":1}}`)
			} else if status == http.StatusForbidden {
				_, _ = io.WriteString(w, `{"error":{"type":"permission_error","message":"Permission denied"}}`)
			} else if status == http.StatusBadRequest {
				_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"Expected a messages array"}}`)
			} else {
				_, _ = io.WriteString(w, `{"error":{"message":"synthetic upstream failure"}}`)
			}
			return
		}

		if target.Provider == providers.ProviderCodeFastNova {
			_, _ = io.WriteString(w, `{"id":"msg","type":"message","role":"assistant","content":[{"type":"text","text":"Oak."}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":2}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"answer","object":"chat.completion","model":"gpt-6.3-astra","choices":[{"index":0,"message":{"role":"assistant","content":"Oak."},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":2}}`)
	}))
}

func (p *channelPicker) service(novaURL, codexURL string) (*proxy.Service, context.Context) {
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(map[string]providers.Client{
		providers.ProviderCodeFastNova:  anthropic.NewClient("nova-test", novaURL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey)),
		providers.ProviderCodeFastCodex: openaicompat.NewClient("codex-test", codexURL+"/v1"),
	}), nil, newFakePinStore(), false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	const strategy router.Strategy = "test-auto"
	svc.WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderCodeFastNova: {}, providers.ProviderCodeFastCodex: {}}).WithRetrySleep(noRetrySleep)
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: p})
	return svc, router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
}

func TestPiModelChoice(t *testing.T) {
	nova := router.Decision{Provider: providers.ProviderCodeFastNova, Model: "claude-fable-5-2", Reason: "auto"}
	codex := router.Decision{Provider: providers.ProviderCodeFastCodex, Model: "gpt-6.3-astra", Reason: "auto"}
	for _, tc := range []struct {
		name, model         string
		status              int
		disabled            bool
		wantNova, wantCodex int32
	}{
		{"codex", codex.Model, 0, false, 0, 1},
		{"nova", nova.Model, 0, false, 1, 0},
		{"codex_missing", codex.Model, 0, true, 0, 0},
		{"codex_disabled", codex.Model, 0, false, 0, 0},
		{"nova_not_allowed", nova.Model, 0, false, 0, 0},
		{"codex_unavailable", codex.Model, http.StatusServiceUnavailable, false, 0, 1},
		{"codex_denied", codex.Model, http.StatusForbidden, false, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var novaCalls, codexCalls atomic.Int32
			a := testChannel(t, nova, 0, &novaCalls)
			b := testChannel(t, codex, tc.status, &codexCalls)
			t.Cleanup(a.Close)
			t.Cleanup(b.Close)
			picker := &channelPicker{first: nova, second: codex}
			svc, ctx := picker.service(a.URL, b.URL)
			if tc.disabled {
				svc.WithDeploymentKeyedProviders(map[string]struct{}{nova.Provider: {}})
			}
			switch tc.name {
			case "codex_disabled":
				svc.WithExcludedProvidersOverride([]string{codex.Provider})
			case "nova_not_allowed":
				ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{codex.Model}})
			}
			body := `{"model":"` + tc.model + `","max_tokens":512,"messages":[{"role":"user","content":"Name a tree."}]}`
			var err error
			engine := gin.New()
			engine.POST("/v1/messages", middleware.WithClassifierThread(svc, nil), func(c *gin.Context) {
				err = svc.ProxyMessages(c.Request.Context(), []byte(body), c.Writer, c.Request)
			})
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(body))
			r.Header.Set(middleware.ModelPassthroughHeader, "strict")
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, r)
			if tc.wantNova+tc.wantCodex == 0 || tc.status != 0 {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.model, rec.Header().Get(requestcontext.HeaderRouterModel))
			}
			require.Equal(t, tc.wantNova, novaCalls.Load())
			require.Equal(t, tc.wantCodex, codexCalls.Load())
			require.Empty(t, picker.requests)
		})
	}
}

func TestAutoStreamSwitch(t *testing.T) {
	const start = "event: message_start\ndata: " + `{"type":"message_start","message":{"type":"message","id":"msg","role":"assistant","content":[],"usage":{"input_tokens":10}}}` + "\n\n"
	const empty = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	const visible = "event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"visible"}}` + "\n\n"
	const emptyText = "event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n"
	const denied = "event: error\ndata: " + `{"type":"error","error":{"type":"authentication_error","message":"unauthorized"}}` + "\n\n"
	const outage = "event: error\ndata: " + `{"type":"error","error":{"type":"overloaded_error","message":"unavailable"}}` + "\n\n"
	codex := router.Decision{Provider: providers.ProviderCodeFastCodex, Model: "gpt-6.3-astra", Reason: "auto"}
	nova := router.Decision{Provider: providers.ProviderCodeFastNova, Model: "claude-fable-5-2", Reason: "auto"}
	for _, tc := range []struct {
		name, frames string
		late         bool
	}{
		{"disconnected", "", false},
		{"early_error", start + outage, false},
		{"empty_text_outage", start + emptyText + outage, false},
		{"empty_text_unauthorized", start + emptyText + denied, false},
		{"empty", start + empty, false},
		{"truncated", start, false},
		{"after_output", start + visible + outage, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failed, answered atomic.Int32
			a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				failed.Add(1)
				if tc.frames == "" {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.frames)
			}))
			t.Cleanup(a.Close)
			b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				answered.Add(1)
				writeOpenAISuccess(w, codex.Model)
			}))
			t.Cleanup(b.Close)
			picker := &channelPicker{first: nova, second: codex}
			svc, ctx := picker.service(a.URL, b.URL)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			err := svc.ProxyOpenAIChatCompletion(ctx, []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, req)
			require.EqualValues(t, 1, failed.Load())
			if tc.name == "empty_text_unauthorized" {
				require.Error(t, err)
				require.Zero(t, answered.Load())
				return
			}
			if tc.late {
				require.Zero(t, answered.Load())
				require.Contains(t, rec.Body.String(), "visible")
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, answered.Load())
			require.Equal(t, codex.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Contains(t, rec.Body.String(), "[DONE]")
			require.NotContains(t, rec.Body.String(), "unavailable")
		})
	}
}

func TestAutoProviderSwitch(t *testing.T) {
	codex := router.Decision{Provider: providers.ProviderCodeFastCodex, Model: "gpt-6.3-astra", Reason: "auto"}
	nova := router.Decision{Provider: providers.ProviderCodeFastNova, Model: "claude-fable-5-2", Reason: "auto"}
	for _, tc := range []struct {
		name          string
		first, second router.Decision
		status        int
	}{
		{"model_missing", codex, nova, 404},
		{"out_of_credit", codex, nova, 402},
		{"rate_limited", nova, codex, 429},
		{"timeout", codex, nova, 408},
		{"server_down", nova, codex, 503},
		{"empty_completion", nova, codex, 200},
		{"invalid_request", codex, nova, 400},
		{"permission_denied", nova, codex, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failed, answered atomic.Int32
			a := testChannel(t, tc.first, tc.status, &failed)
			b := testChannel(t, tc.second, 0, &answered)
			novaURL, codexURL := a.URL, b.URL
			if tc.first.Provider == codex.Provider {
				novaURL, codexURL = b.URL, a.URL
			}
			t.Cleanup(a.Close)
			t.Cleanup(b.Close)
			picker := &channelPicker{first: tc.first, second: tc.second}
			svc, ctx := picker.service(novaURL, codexURL)
			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
			err := svc.ProxyMessages(ctx, []byte(`{"model":"auto","max_tokens":24,"stream":false,"messages":[{"role":"user","content":"Name a tree."}]}`), rec, r)
			require.EqualValues(t, 1, failed.Load())
			if tc.status == http.StatusBadRequest || tc.status == http.StatusForbidden {
				require.Error(t, err)
				require.Len(t, picker.requests, 1)
				require.Zero(t, answered.Load())
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, answered.Load())
			require.Equal(t, tc.second.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Contains(t, rec.Body.String(), "Oak.")
			require.Len(t, picker.requests, 2)
			require.NotContains(t, picker.requests[1].EnabledProviders, tc.first.Provider)
			require.Contains(t, picker.requests[1].Candidates.AllowedModels, tc.second.Model)
		})
	}
}
