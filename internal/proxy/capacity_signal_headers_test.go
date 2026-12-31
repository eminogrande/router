package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

func capacitySignalService(t *testing.T, clients map[string]providers.Client, keyed map[string]struct{}) *proxy.Service {
	t.Helper()
	return proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Provider: "fireworks", Model: "deepseek/deepseek-v4-pro"}},
		dispatch.NewClients(clients), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(keyed).
		WithRetrySleep(noRetrySleep)
}

func callCapacitySurface(t *testing.T, svc *proxy.Service, surface string, stream bool, w http.ResponseWriter, req *http.Request) error {
	t.Helper()
	body := []byte(`{"model":"deepseek/deepseek-v4-pro","stream":` + boolWord(stream) + `,"messages":[{"role":"user","content":"hi"}]}`)
	if surface == "messages" {
		return svc.ProxyMessages(context.Background(), body, w, req)
	}
	return svc.ProxyOpenAIChatCompletion(context.Background(), body, w, req)
}

// The real Chat and Messages exhaustion bodies are flushed by the proxy, not
// the API handler, so the retry hint must survive that path too.
func TestProxyCapacitySignalHeadersOnRealIngress(t *testing.T) {
	for _, surface := range []string{"messages", "chat"} {
		t.Run(surface, func(t *testing.T) {
			upstream := refusingUpstream(http.StatusServiceUnavailable, "private-detail")
			defer upstream.Close()
			svc := capacitySignalService(t, map[string]providers.Client{
				"fireworks": openaicompat.NewClient("test-fw-key", upstream.URL),
			}, map[string]struct{}{"fireworks": {}})
			rec := httptest.NewRecorder()
			err := callCapacitySurface(t, svc, surface, false, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))

			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Contains(t, rec.Body.String(), "capacity_exhausted")
			assert.Equal(t, "10", rec.Header().Get("Retry-After"), "the proxy flush must carry the bounded hint")
			assert.Empty(t, rec.Header().Get("X-Should-Retry"))
		})
	}
}

// An attempt whose connection died before any refusal arrived may have been
// accepted upstream. A later definitive refusal must not make the turn safe
// to repeat.
func TestProxyCapacitySignalAmbiguityAcrossRealAttempts(t *testing.T) {
	for _, surface := range []string{"messages", "chat"} {
		t.Run(surface, func(t *testing.T) {
			cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, _ := hj.Hijack()
					_ = conn.Close()
				}
			}))
			defer cut.Close()
			refusing := refusingUpstream(http.StatusServiceUnavailable, "private-detail")
			defer refusing.Close()
			svc := capacitySignalService(t, map[string]providers.Client{
				"fireworks":  openaicompat.NewClient("test-fw-key", cut.URL),
				"openrouter": openaicompat.NewClient("test-or-key", refusing.URL),
			}, map[string]struct{}{"fireworks": {}, "openrouter": {}})
			rec := httptest.NewRecorder()
			err := callCapacitySurface(t, svc, surface, false, rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))

			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Contains(t, rec.Body.String(), "upstream_outcome_unknown")
			assert.NotContains(t, rec.Body.String(), "capacity_exhausted")
			assert.Empty(t, rec.Header().Get("Retry-After"), "an ambiguous turn must not invite a retry")
			assert.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
			assert.NotContains(t, rec.Body.String(), "please retry")
			assert.NotContains(t, rec.Body.String(), "private-detail")
		})
	}
}

// Once the stream is primed the HTTP headers are already sent; the bounded
// hint must travel in the error frame itself.
func TestProxyCapacitySignalHintInsidePrimedSSEFrame(t *testing.T) {
	upstream := refusingUpstream(http.StatusServiceUnavailable, "private-detail")
	defer upstream.Close()
	svc := capacitySignalService(t, map[string]providers.Client{
		"fireworks": openaicompat.NewClient("test-fw-key", upstream.URL),
	}, map[string]struct{}{"fireworks": {}})
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.WriteString(": keepalive\n\n")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	err := svc.ProxyMessages(context.Background(),
		[]byte(`{"model":"deepseek/deepseek-v4-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`), rec, req)
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

	body := rec.Body.String()
	assert.Equal(t, http.StatusOK, rec.Code, "the stream headers are already sent")
	assert.Equal(t, "capacity_exhausted", gjson.Get(body[strings.Index(body, "{"):], "error.code").String())
	assert.InDelta(t, 10, gjson.Get(body[strings.Index(body, "{"):], "error.retry_after").Float(), 0, "in-band hint: %s", body)
}

// The Responses surface finalizes through its own terminal event, which must
// carry the same verdict as the other surfaces: a cut after committed output
// is ambiguous and must not invite a retry.
func TestProxyCapacitySignalResponsesTerminalEvent(t *testing.T) {
	cut := httptest.NewServer(http.HandlerFunc(streamOneChunkThenCut))
	defer cut.Close()
	svc := capacitySignalService(t, map[string]providers.Client{
		"fireworks": openaicompat.NewClient("test-fw-key", cut.URL),
	}, map[string]struct{}{"fireworks": {}})
	rec := httptest.NewRecorder()
	err := svc.ProxyOpenAIResponses(context.Background(),
		[]byte(`{"model":"deepseek/deepseek-v4-pro","stream":true,"input":"hi"}`), rec,
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", nil))
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

	body := rec.Body.String()
	failed := lastEventData(t, body, "response.failed")
	assert.Equal(t, "upstream_outcome_unknown", gjson.Get(failed, "response.error.code").String(), "event: %s", failed)
	assert.NotContains(t, failed, "please retry")
}

func lastEventData(t *testing.T, body, event string) string {
	t.Helper()
	marker := "event: " + event + "\ndata: "
	i := strings.LastIndex(body, marker)
	if i < 0 {
		t.Fatalf("no %s event in body: %s", event, body)
	}
	rest := body[i+len(marker):]
	return strings.TrimSpace(rest[:strings.Index(rest, "\n\n")])
}

func streamOneChunkThenCut(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"claude-live","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}` + "\n\n"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if hijacker, ok := w.(http.Hijacker); ok {
		conn, _, _ := hijacker.Hijack()
		_ = conn.Close()
	}
}
