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

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	slowPrimaryModel  = "moonshotai/kimi-k2.6"
	slowSiblingModel  = "deepseek/deepseek-v4-pro"
	slowHeaderTimeout = 150 * time.Millisecond
)

// slowSiblingDecision routes to a slow primary that shares its cluster with one
// OpenRouter-served candidate.
func slowSiblingDecision() router.Decision {
	return router.Decision{
		Provider: providers.ProviderFireworks,
		Model:    slowPrimaryModel,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:     "cluster-slow",
			CandidateModels: []string{slowPrimaryModel, slowSiblingModel},
			CandidateProviders: map[string]string{
				slowPrimaryModel: providers.ProviderFireworks,
				slowSiblingModel: providers.ProviderOpenRouter,
			},
		},
	}
}

func openAIChatSSE(model string) string {
	return `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"` + model + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}` + "\n\n" +
		"data: [DONE]\n\n"
}

// primedFormats turns on the early keepalive with a delay far below the slow
// upstream's header budget.
func primedFormats() ingress.Formats {
	formats := ingress.New(40 * time.Millisecond)
	formats.PrimeDelay = 20 * time.Millisecond
	return formats
}

// silentUpstream accepts the request and never sends response headers, which is
// what a slow provider looks like until the router's header budget expires. The
// returned stop function releases the handler and then closes the server.
func silentUpstream(t *testing.T, hits *int, mu *sync.Mutex) (*httptest.Server, func()) {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*hits++
		mu.Unlock()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	return server, func() {
		close(release)
		server.Close()
	}
}

func slowUpstreamClient(baseURL string) *openaicompat.Client {
	return openaicompat.NewClientWithHeaderTimeouts("slow-key", baseURL, slowHeaderTimeout, slowHeaderTimeout)
}

// A streaming turn must not leave the client on a silent connection while the
// router waits for the upstream's first byte: that gap is what trips a client
// idle timeout and surfaces as "Request timed out.".
func TestProxyMessages_PrimesKeepaliveBeforeFirstUpstreamByte(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, openAIChatSSE(slowSiblingModel))
	}))
	defer upstream.Close()

	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderFireworks, Model: slowSiblingModel}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks: openaicompat.NewClient("test-fw-key", upstream.URL),
		}),
		nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderFireworks: {}}).
		WithIngress(primedFormats())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	body := []byte(`{"model":"deepseek/deepseek-v4-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	require.NoError(t, svc.ProxyMessages(context.Background(), body, rec, req))

	got := rec.Body.String()
	require.Contains(t, got, "event: message_stop", "the turn still completes normally")
	assert.Contains(t, got, "event: ping")
	assert.Less(t, strings.Index(got, "event: ping"), strings.Index(got, "event: message_start"),
		"the keepalive has to reach the client before the upstream's first byte")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestProxyOpenAIChatCompletion_PrimesKeepaliveBeforeFirstUpstreamByte(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, openAIChatSSE(slowSiblingModel))
	}))
	defer upstream.Close()

	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderFireworks, Model: slowSiblingModel}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks: openaicompat.NewClient("test-fw-key", upstream.URL),
		}),
		nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderFireworks: {}}).
		WithIngress(primedFormats())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	body := []byte(`{"model":"deepseek/deepseek-v4-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	require.NoError(t, svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req))

	got := rec.Body.String()
	require.Contains(t, got, "data: [DONE]", "the turn still completes normally")
	assert.Contains(t, got, ": keepalive")
	assert.Less(t, strings.Index(got, ": keepalive"), strings.Index(got, `"content":"hi"`),
		"the keepalive has to reach the client before the upstream's first byte")
	assert.Equal(t, http.StatusOK, rec.Code)
}

// An upstream that stays silent past the slow-upstream threshold is abandoned
// for the next candidate instead of hanging, and the client keeps receiving
// keepalive frames while the router works through the rescue.
func TestProxyOpenAIChatCompletion_SlowUpstreamFailsOverToSibling(t *testing.T) {
	var (
		mu            sync.Mutex
		slowHits      int
		rescueModels  []string
		siblingServed bool
	)
	slow, stopSlow := silentUpstream(t, &slowHits, &mu)
	defer stopSlow()

	// The slow model's second binding is unhealthy too, so the rescue has to
	// walk on to the next model in the cluster.
	rescue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		mu.Lock()
		rescueModels = append(rescueModels, model)
		mu.Unlock()
		if model != slowSiblingModel {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"provider unavailable"}}`)
			return
		}
		mu.Lock()
		siblingServed = true
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, openAIChatSSE(slowSiblingModel))
	}))
	defer rescue.Close()

	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: slowSiblingDecision()},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks:  slowUpstreamClient(slow.URL),
			providers.ProviderOpenRouter: openaicompat.NewClient("test-or-key", rescue.URL),
		}),
		nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{
			providers.ProviderFireworks:  {},
			providers.ProviderOpenRouter: {},
		}).
		WithRetrySleep(noRetrySleep).
		WithIngress(primedFormats())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	require.NoError(t, svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, slowHits, "a silent upstream has spent its budget and must not be retried")
	assert.True(t, siblingServed, "the next model in the cluster serves the turn")
	assert.Equal(t, []string{slowPrimaryModel, slowSiblingModel}, rescueModels,
		"the rescue re-emits the request for each candidate it tries")

	got := rec.Body.String()
	assert.Contains(t, got, ": keepalive", "the client is never left on a silent connection")
	assert.Contains(t, got, `"content":"hi"`)
	assert.Contains(t, got, "data: [DONE]")
}

// A routing notice the router writes after the early keepalive must not end the
// loop: the notice is not answer bytes, so a downstream failure still fails over
// to the next candidate and the survivor's notice replaces the failed one.
func TestProxyOpenAIChatCompletion_FailsOverAfterKeepaliveAndNotice(t *testing.T) {
	var (
		mu            sync.Mutex
		slowHits      int
		rescueModels  []string
		siblingServed bool
	)
	slow, stopSlow := silentUpstream(t, &slowHits, &mu)
	defer stopSlow()

	rescue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		mu.Lock()
		rescueModels = append(rescueModels, model)
		mu.Unlock()
		if model != slowSiblingModel {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"provider unavailable"}}`)
			return
		}
		mu.Lock()
		siblingServed = true
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, openAIChatSSE(slowSiblingModel))
	}))
	defer rescue.Close()

	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: slowSiblingDecision()},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks:  slowUpstreamClient(slow.URL),
			providers.ProviderOpenRouter: openaicompat.NewClient("test-or-key", rescue.URL),
		}),
		nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{
			providers.ProviderFireworks:  {},
			providers.ProviderOpenRouter: {},
		}).
		WithRetrySleep(noRetrySleep).
		WithIngress(primedFormats())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	// A recognizable harness turns on the routing marker, so a notice is written
	// before the upstream's first byte.
	req.Header.Set("User-Agent", "claude-cli/2.1.302 (external, cli)")
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	require.NoError(t, svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, slowHits, "a silent upstream has spent its budget and must not be retried")
	assert.True(t, siblingServed, "the notice that followed the keepalive must not end the loop")

	got := rec.Body.String()
	assert.Contains(t, got, ": keepalive", "the client is never left on a silent connection")
	assert.Contains(t, got, `"content":"hi"`)
	assert.Contains(t, got, "data: [DONE]")
	assert.NotContains(t, got, `"error"`)
}

// With no candidate left, a timeout after the keepalive has to reach the client
// as one clean, retryable SSE error frame rather than a raw transport message
// or a second status line.
func TestProxyOpenAIChatCompletion_PrimedTimeoutReturnsCleanStreamError(t *testing.T) {
	var (
		mu       sync.Mutex
		slowHits int
	)
	slow, stopSlow := silentUpstream(t, &slowHits, &mu)
	defer stopSlow()

	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: providers.ProviderFireworks, Model: slowPrimaryModel}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderFireworks: slowUpstreamClient(slow.URL),
		}),
		nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderFireworks: {}}).
		WithRetrySleep(noRetrySleep).
		WithIngress(primedFormats())

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	require.Error(t, svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req))

	got := rec.Body.String()
	assert.Equal(t, http.StatusOK, rec.Code, "the keepalive already committed the status")
	assert.Contains(t, got, "timed out", "the client is told what happened in router wording")
	assert.NotContains(t, got, "awaiting response headers", "the raw transport error never reaches the client")
	assert.Contains(t, got, `"code":"upstream_error"`)
}
