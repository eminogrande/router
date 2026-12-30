package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/sessionpin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Synthetic 1x1 PNG. Kept small enough that image fitting leaves it byte-for-byte
// unchanged, so a provider-boundary assertion catches stripping or rewriting.
const imageRouteTestPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func imageRouteAnthropicBody(imageCount int) []byte {
	parts := make([]string, 0, imageCount+1)
	for range imageCount {
		parts = append(parts, `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`+imageRouteTestPNG+`"}}`)
	}
	parts = append(parts, `{"type":"text","text":"Describe the synthetic input"}`)
	return []byte(`{"model":"auto","stream":true,"max_tokens":4096,"messages":[{"role":"user","content":"Synthetic intro"},{"role":"assistant","content":"Ready"},{"role":"user","content":[` + strings.Join(parts, ",") + `]}]}`)
}

func imageRouteUpstreamCounts(t *testing.T, body []byte) (images int, intact bool) {
	t.Helper()
	intact = true
	if gjson.GetBytes(body, "messages").Exists() {
		gjson.GetBytes(body, "messages").ForEach(func(_, message gjson.Result) bool {
			content := message.Get("content")
			if content.IsArray() {
				content.ForEach(func(_, part gjson.Result) bool {
					if part.Get("type").Str == "image_url" {
						images++
						if part.Get("image_url.url").Str != "data:image/png;base64,"+imageRouteTestPNG {
							intact = false
						}
					}
					return true
				})
			}
			return true
		})
	}
	return images, intact
}

func imageRouteOpenAISSE(w http.ResponseWriter, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range []string{
		`data: {"id":"img-1","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":null}]}` + "\n\n",
		`data: {"id":"img-1","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":2}}` + "\n\n",
		"data: [DONE]\n\n",
	} {
		_, _ = io.WriteString(w, chunk)
	}
}

func imageRouteAnthropicUpstream(t *testing.T, status int, body string, captured *[]byte, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		*captured = append((*captured)[:0], requestBody...)
		mu.Unlock()
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, anthropicMessageSSE)
	}))
	t.Cleanup(server.Close)
	return server
}

func imageRouteMessagesService(
	decision router.Decision,
	store *fakePinStore,
	anthropicURL, openAICompatURL, fireworksURL, deepinfraURL string,
	billingRepo *capturingBillingRepo,
) *proxy.Service {
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	if anthropicURL != "" {
		clients[providers.ProviderAnthropic] = anthropic.NewClient("test-anthropic-key", anthropicURL)
		keyed[providers.ProviderAnthropic] = struct{}{}
	}
	if openAICompatURL != "" {
		clients[providers.ProviderOpenRouter] = openaicompat.NewClient("test-or-key", openAICompatURL)
		keyed[providers.ProviderOpenRouter] = struct{}{}
	}
	if fireworksURL != "" {
		clients[providers.ProviderFireworks] = openaicompat.NewClient("test-fw-key", fireworksURL)
		keyed[providers.ProviderFireworks] = struct{}{}
	}
	if deepinfraURL != "" {
		clients[providers.ProviderDeepInfra] = openaicompat.NewClient("test-di-key", deepinfraURL)
		keyed[providers.ProviderDeepInfra] = struct{}{}
	}
	if store == nil {
		store = newFakePinStore()
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(clients),
		nil, store, false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry(),
	), hmm.ServingPorts()).WithDeploymentKeyedProviders(keyed).WithRetrySleep(noRetrySleep)
	if billingRepo != nil {
		svc = proxy.WithDeps(svc, proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(billingRepo)}}).
			WithDeploymentKeyedProviders(keyed)
	}
	return svc
}

func TestProxyMessages_ImageTurnEvictsTextOnlyPinAndPreservesImage(t *testing.T) {
	var (
		mu             sync.Mutex
		anthropicBody  []byte
		fireworksCalls int
	)
	anthropicUpstream := imageRouteAnthropicUpstream(t, http.StatusOK, "", &anthropicBody, &mu)
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer fireworks.Close()

	store := newFakePinStore()
	store.hasPin = true
	store.pin = sessionpin.Pin{
		Provider:      providers.ProviderFireworks,
		Model:         "z-ai/glm-5.1",
		Reason:        "cluster:synthetic",
		PinnedUntil:   time.Now().Add(30 * time.Minute),
		FirstPinnedAt: time.Now().Add(-5 * time.Minute),
	}
	fr := &fakeRouter{decision: router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-opus-4-8", Reason: "cluster:synthetic"}}
	svc := proxy.WithStrategyPorts(proxy.NewService(
		fr,
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic: anthropic.NewClient("test-anthropic-key", anthropicUpstream.URL),
			providers.ProviderFireworks: openaicompat.NewClient("test-fw-key", fireworks.URL),
		}),
		nil, store, false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry(),
	), hmm.ServingPorts()).WithDeploymentKeyedProviders(map[string]struct{}{
		providers.ProviderAnthropic: {},
		providers.ProviderFireworks: {},
	}).WithRetrySleep(noRetrySleep)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(1), rec, req))

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, fr.capturedReq, "scorer must run after dropping the text-only pin")
	assert.True(t, fr.capturedReq.HasImages)
	assert.Equal(t, 1, fr.capturedReq.ImageCount)
	assert.Zero(t, fireworksCalls, "text-only provider must never receive the image turn")
	assert.Equal(t, imageRouteTestPNG, gjson.GetBytes(anthropicBody, "messages.2.content.0.source.data").Str,
		"the image payload must reach the capable provider intact")
	assert.Equal(t, "claude-opus-4-8", rec.Header().Get(requestcontext.HeaderRouterModel))
	assert.Equal(t, providers.ProviderAnthropic, rec.Header().Get(requestcontext.HeaderRouterProvider))
}

func TestProxyMessages_ImageCountUsesSecondBindingCapability(t *testing.T) {
	var (
		mu           sync.Mutex
		deepinfra    int
		openrouter   int
		receivedBody []byte
	)
	deepinfraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		deepinfra++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer deepinfraServer.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		openrouter++
		receivedBody = append(receivedBody[:0], body...)
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	svc := imageRouteMessagesService(
		router.Decision{Provider: providers.ProviderDeepInfra, Model: "xiaomi/mimo-v2.6-pro"},
		nil, "", openrouterServer.URL, "", deepinfraServer.URL, nil,
	)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(5), rec, req))

	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, deepinfra, "DeepInfra binding is capped at 4 images")
	assert.Equal(t, 1, openrouter, "OpenRouter binding accepts uncapped images")
	images, intact := imageRouteUpstreamCounts(t, receivedBody)
	assert.Equal(t, 5, images)
	assert.True(t, intact, "all image payloads must reach the provider boundary intact")
	assert.Equal(t, "xiaomi/mimo-v2.6-pro", rec.Header().Get(requestcontext.HeaderRouterModel))
	assert.Equal(t, providers.ProviderOpenRouter, rec.Header().Get(requestcontext.HeaderRouterProvider))
}

func TestProxyMessages_TextOnlyControlStillServesTextOnlyPin(t *testing.T) {
	var (
		mu             sync.Mutex
		fireworksCalls int
		anthropicCalls int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		anthropicCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer anthropicUpstream.Close()
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		imageRouteOpenAISSE(w, "z-ai/glm-5.1")
	}))
	defer fireworks.Close()

	store := newFakePinStore()
	store.hasPin = true
	store.pin = sessionpin.Pin{
		Provider:      providers.ProviderFireworks,
		Model:         "z-ai/glm-5.1",
		Reason:        "cluster:synthetic",
		PinnedUntil:   time.Now().Add(30 * time.Minute),
		FirstPinnedAt: time.Now().Add(-5 * time.Minute),
	}
	svc := imageRouteMessagesService(
		router.Decision{Provider: providers.ProviderAnthropic, Model: "claude-opus-4-8", Reason: "cluster:synthetic"},
		store, anthropicUpstream.URL, "", fireworks.URL, "", nil,
	)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	textBody := []byte(`{"model":"auto","stream":true,"max_tokens":4096,"messages":[{"role":"user","content":"synthetic text only"}]}`)
	require.NoError(t, svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), textBody, rec, req))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, fireworksCalls, "text-only pin still serves a text-only turn")
	assert.Zero(t, anthropicCalls)
	assert.Equal(t, "z-ai/glm-5.1", rec.Header().Get(requestcontext.HeaderRouterModel))
}

func TestProxyMessages_ImageRescueSkipsTextOnlyAndCappedBindings(t *testing.T) {
	var (
		mu             sync.Mutex
		anthropicCalls int
		fireworksCalls int
		deepinfraCalls int
		openrouterBody []byte
		openrouter     int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		anthropicCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(statusOverloaded)
		_, _ = io.WriteString(w, overloadedSSE)
	}))
	defer anthropicUpstream.Close()
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer fireworks.Close()
	deepinfraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		deepinfraCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer deepinfraServer.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		openrouter++
		openrouterBody = append(openrouterBody[:0], body...)
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "z-ai/glm-5.1", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"z-ai/glm-5.1":         providers.ProviderFireworks,
				"xiaomi/mimo-v2.6-pro": providers.ProviderDeepInfra,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, fireworks.URL, deepinfraServer.URL, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(5), rec, req))

	mu.Lock()
	defer mu.Unlock()
	assert.Positive(t, anthropicCalls, "preferred vision route is tried first")
	assert.Zero(t, fireworksCalls, "text-only candidate must be skipped")
	assert.Zero(t, deepinfraCalls, "binding over its image cap must be skipped")
	assert.Equal(t, 1, openrouter, "last capable binding serves the turn")
	images, intact := imageRouteUpstreamCounts(t, openrouterBody)
	assert.Equal(t, 5, images)
	assert.True(t, intact)
	assert.Contains(t, rec.Body.String(), "event: message_stop")
	assert.NotContains(t, rec.Body.String(), "overloaded_error")
	assert.Equal(t, "xiaomi/mimo-v2.6-pro", rec.Header().Get(requestcontext.HeaderRouterModel))
	assert.Equal(t, providers.ProviderOpenRouter, rec.Header().Get(requestcontext.HeaderRouterProvider))
}

func TestProxyMessages_ImageRescueAllDownNeverUsesTextOnly(t *testing.T) {
	var (
		mu             sync.Mutex
		anthropicCalls int
		fireworksCalls int
		deepinfraCalls int
		openrouter     int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		anthropicCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(statusOverloaded)
		_, _ = io.WriteString(w, overloadedSSE)
	}))
	defer anthropicUpstream.Close()
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer fireworks.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		openrouter++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer openrouterServer.Close()
	deepinfraServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		deepinfraCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer deepinfraServer.Close()

	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "z-ai/glm-5.1", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"z-ai/glm-5.1":         providers.ProviderFireworks,
				"xiaomi/mimo-v2.6-pro": providers.ProviderOpenRouter,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, fireworks.URL, deepinfraServer.URL, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	err := svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(1), rec, req)
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, dispatch.MaxSameBindingRetries+1, anthropicCalls, "the preferred route keeps its bounded retries")
	assert.Zero(t, fireworksCalls, "a text-only fallback is not a successful image answer")
	assert.Equal(t, 1, openrouter, "the capable OpenRouter binding is tried once")
	assert.Equal(t, 1, deepinfraCalls, "the capable DeepInfra binding is tried once")
	assert.NotContains(t, rec.Body.String(), "event: message_stop")
}

func TestProxyMessages_ImageRescueStopsAtCancellation(t *testing.T) {
	var (
		mu         sync.Mutex
		openrouter int
	)
	ctx, cancel := context.WithCancel(authedCtx("11111111-1111-1111-1111-111111111111"))
	defer cancel()
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer anthropicUpstream.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		openrouter++
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"xiaomi/mimo-v2.6-pro": providers.ProviderOpenRouter,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, "", "", nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(""))
	_ = svc.ProxyMessages(ctx, imageRouteAnthropicBody(1), rec, req)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, openrouter, "cancellation must stop the rescue walk")
}

func TestProxyMessages_ImageRescueNoReplayAfterOutputBytes(t *testing.T) {
	var (
		mu         sync.Mutex
		openrouter int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-4-8\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
		_, _ = io.WriteString(w, overloadedSSE)
	}))
	defer anthropicUpstream.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		openrouter++
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"xiaomi/mimo-v2.6-pro": providers.ProviderOpenRouter,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, "", "", nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	_ = svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(1), rec, req)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, openrouter, "no replay after response bytes are committed")
	assert.Contains(t, rec.Body.String(), "partial")
	assert.Equal(t, "claude-opus-4-8", rec.Header().Get(requestcontext.HeaderRouterModel))
}

func TestProxyMessages_ImageRescueReachesOutsideShortRanking(t *testing.T) {
	var (
		mu             sync.Mutex
		anthropicCalls int
		fireworksCalls int
		openrouter     int
		openrouterBody []byte
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		anthropicCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(statusOverloaded)
		_, _ = io.WriteString(w, overloadedSSE)
	}))
	defer anthropicUpstream.Close()
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer fireworks.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		openrouter++
		openrouterBody = append(openrouterBody[:0], body...)
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	scripted := &imageRouteScriptedRouter{
		first: router.Decision{
			Provider: providers.ProviderAnthropic,
			Model:    "claude-opus-4-8",
			Metadata: &router.RoutingMetadata{
				CandidateModels: []string{"claude-opus-4-8", "z-ai/glm-5.1"},
				CandidateProviders: map[string]string{
					"claude-opus-4-8": providers.ProviderAnthropic,
					"z-ai/glm-5.1":    providers.ProviderFireworks,
				},
			},
		},
		later: router.Decision{
			Provider: providers.ProviderOpenRouter,
			Model:    "xiaomi/mimo-v2.6-pro",
		},
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(
		scripted,
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic:  anthropic.NewClient("test-anthropic-key", anthropicUpstream.URL),
			providers.ProviderFireworks:  openaicompat.NewClient("test-fw-key", fireworks.URL),
			providers.ProviderOpenRouter: openaicompat.NewClient("test-or-key", openrouterServer.URL),
		}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry(),
	), hmm.ServingPorts()).WithDeploymentKeyedProviders(map[string]struct{}{
		providers.ProviderAnthropic:  {},
		providers.ProviderFireworks:  {},
		providers.ProviderOpenRouter: {},
	}).WithRetrySleep(noRetrySleep)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(1), rec, req))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, scripted.callCount(), "auto recovery re-routes beyond the short ranking")
	assert.Positive(t, anthropicCalls)
	assert.Zero(t, fireworksCalls)
	assert.Equal(t, 1, openrouter)
	images, intact := imageRouteUpstreamCounts(t, openrouterBody)
	assert.Equal(t, 1, images)
	assert.True(t, intact)
	assert.Equal(t, "xiaomi/mimo-v2.6-pro", rec.Header().Get(requestcontext.HeaderRouterModel))
	assert.Equal(t, providers.ProviderOpenRouter, rec.Header().Get(requestcontext.HeaderRouterProvider))
}

func TestProxyMessages_ImageAutoRecoveryNeverAddsTextOnlySibling(t *testing.T) {
	var (
		mu             sync.Mutex
		fireworksCalls int
		openrouter     int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(statusOverloaded)
		_, _ = io.WriteString(w, overloadedSSE)
	}))
	defer anthropicUpstream.Close()
	fireworks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		fireworksCalls++
		mu.Unlock()
		imageRouteOpenAISSE(w, "z-ai/glm-5.1")
	}))
	defer fireworks.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		openrouter++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer openrouterServer.Close()

	scripted := &imageRouteScriptedRouter{
		first: router.Decision{
			Provider: providers.ProviderAnthropic,
			Model:    "claude-opus-4-8",
			Metadata: &router.RoutingMetadata{CandidateModels: []string{"claude-opus-4-8"}},
		},
		later: router.Decision{
			Provider: providers.ProviderOpenRouter,
			Model:    "xiaomi/mimo-v2.6-pro",
			Metadata: &router.RoutingMetadata{
				CandidateModels:    []string{"z-ai/glm-5.1"},
				CandidateProviders: map[string]string{"z-ai/glm-5.1": providers.ProviderFireworks},
			},
		},
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(
		scripted,
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic:  anthropic.NewClient("test-anthropic-key", anthropicUpstream.URL),
			providers.ProviderFireworks:  openaicompat.NewClient("test-fw-key", fireworks.URL),
			providers.ProviderOpenRouter: openaicompat.NewClient("test-or-key", openrouterServer.URL),
		}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry(),
	), hmm.ServingPorts()).WithDeploymentKeyedProviders(map[string]struct{}{
		providers.ProviderAnthropic:  {},
		providers.ProviderFireworks:  {},
		providers.ProviderOpenRouter: {},
	}).WithRetrySleep(noRetrySleep)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	err := svc.ProxyMessages(authedCtx("11111111-1111-1111-1111-111111111111"), imageRouteAnthropicBody(1), rec, req)
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	mu.Lock()
	defer mu.Unlock()
	assert.Positive(t, openrouter, "the capable auto-recovery route is attempted")
	assert.Zero(t, fireworksCalls, "a text-only sibling must not turn an image outage into an answer")
	assert.NotContains(t, rec.Body.String(), "event: message_stop")
}

type imageRouteScriptedRouter struct {
	mu    sync.Mutex
	calls int
	first router.Decision
	later router.Decision
}

func (r *imageRouteScriptedRouter) Route(context.Context, router.Request) (router.Decision, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.calls == 1 {
		return r.first, nil
	}
	return r.later, nil
}

func (r *imageRouteScriptedRouter) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestProxyMessages_ImageRescueKeepsCustomerKeyOnItsProvider(t *testing.T) {
	const customerKey = "sk-ant-customer-image"
	var (
		mu             sync.Mutex
		anthropicKey   string
		openrouterAuth string
		openrouter     int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		anthropicKey = r.Header.Get("x-api-key")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer anthropicUpstream.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		openrouterAuth = r.Header.Get("Authorization")
		openrouter++
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"xiaomi/mimo-v2.6-pro": providers.ProviderOpenRouter,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, "", "", nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	ctx := authedCtxWithExternalKey("11111111-1111-1111-1111-111111111111", providers.ProviderAnthropic, []byte(customerKey))
	require.NoError(t, svc.ProxyMessages(ctx, imageRouteAnthropicBody(1), rec, req))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, customerKey, anthropicKey, "the caller's key serves its own provider")
	assert.Equal(t, 1, openrouter)
	assert.NotContains(t, openrouterAuth, customerKey, "a rescue must never widen the caller's credential")
}

func TestProxyMessages_ImageRescueDebitsExactlyOnce(t *testing.T) {
	var (
		mu         sync.Mutex
		openrouter int
	)
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer anthropicUpstream.Close()
	openrouterServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		openrouter++
		mu.Unlock()
		imageRouteOpenAISSE(w, "xiaomi/mimo-v2.6-pro")
	}))
	defer openrouterServer.Close()

	repo := &capturingBillingRepo{}
	decision := router.Decision{
		Provider: providers.ProviderAnthropic,
		Model:    "claude-opus-4-8",
		Metadata: &router.RoutingMetadata{
			CandidateModels: []string{"claude-opus-4-8", "xiaomi/mimo-v2.6-pro"},
			CandidateProviders: map[string]string{
				"claude-opus-4-8":      providers.ProviderAnthropic,
				"xiaomi/mimo-v2.6-pro": providers.ProviderOpenRouter,
			},
		},
	}
	svc := imageRouteMessagesService(decision, nil, anthropicUpstream.URL, openrouterServer.URL, "", "", repo)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	ctx := context.WithValue(authedCtx("11111111-1111-1111-1111-111111111111"), requestcontext.ExternalIDContextKey{}, "org-image-rescue")
	require.NoError(t, svc.ProxyMessages(ctx, imageRouteAnthropicBody(1), rec, req))
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, openrouter)
	recorded := repo.recordedDebits()
	require.Len(t, recorded, 1, "each served turn debits exactly once")
	assert.Equal(t, "xiaomi/mimo-v2.6-pro", recorded[0].RouterModel)
}
