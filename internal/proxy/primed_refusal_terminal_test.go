package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

// primedRefusalSurface describes one streaming surface whose pre-dispatch
// attempt build refuses a router-key-authed request for a model whose provider
// has no credential, after the early keepalive already committed the stream.
type primedRefusalSurface struct {
	name        string
	model       string
	provider    string
	displayName string
	body        func(stream bool) []byte
	path        string
	call        func(ctx context.Context, svc *proxy.Service, body []byte, rec *httptest.ResponseRecorder, req *http.Request) error
	pingFrame   string
	terminal    func(got string) int
}

func primedRefusalSurfaces() []primedRefusalSurface {
	return []primedRefusalSurface{
		{
			name: "messages", model: unconfiguredAnthropicModel, provider: providers.ProviderAnthropic, displayName: "Anthropic",
			path:      "/v1/messages",
			pingFrame: "event: ping",
			body: func(stream bool) []byte {
				return []byte(`{"model":"` + unconfiguredAnthropicModel + `","max_tokens":64,"stream":` + boolWord(stream) + `,"messages":[{"role":"user","content":"hi"}]}`)
			},
			call: func(ctx context.Context, svc *proxy.Service, body []byte, rec *httptest.ResponseRecorder, req *http.Request) error {
				return svc.ProxyMessages(ctx, body, rec, req)
			},
			terminal: func(got string) int { return strings.Count(got, "event: error\ndata: ") },
		},
		{
			name: "chat", model: unconfiguredOpenAIModel, provider: providers.ProviderOpenAI, displayName: "OpenAI",
			path:      "/v1/chat/completions",
			pingFrame: ": keepalive",
			body: func(stream bool) []byte {
				return []byte(`{"model":"` + unconfiguredOpenAIModel + `","stream":` + boolWord(stream) + `,"messages":[{"role":"user","content":"hi"}]}`)
			},
			call: func(ctx context.Context, svc *proxy.Service, body []byte, rec *httptest.ResponseRecorder, req *http.Request) error {
				return svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			},
			terminal: func(got string) int { return strings.Count(got, `data: {"error":`) },
		},
	}
}

// countingUpstream fails every request like an unconfigured provider's
// transport would and counts the calls, so the regression can prove the
// refusal never reached an upstream.
type countingUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	hits   int
}

func newCountingUpstream(t *testing.T) *countingUpstream {
	t.Helper()
	up := &countingUpstream{}
	up.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		up.mu.Lock()
		up.hits++
		up.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	}))
	t.Cleanup(up.server.Close)
	return up
}

func (u *countingUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits
}

// primedRefusalService is unconfiguredProviderService with the early keepalive
// enabled and a clock that waits past the prime delay before the turn's
// pre-dispatch clock read, so the keepalive is on the wire before the attempt
// build refuses. The refusal itself is the same router-key-authed,
// unconfigured-provider shape as the #582 regressions.
func primedRefusalService(t *testing.T, surface primedRefusalSurface, upstreamURL string) *proxy.Service {
	t.Helper()
	formats := primedFormats()
	// The fake clock only advances under synctest when every goroutine in the
	// bubble is blocked, so this sleep hands the prime writer its delay.
	awaitPrime := func() time.Time {
		time.Sleep(2 * formats.PrimeDelay)
		return time.Now()
	}
	return primedRefusalServiceWithClock(t, surface, upstreamURL, formats, awaitPrime)
}

func primedRefusalServiceWithClock(t *testing.T, surface primedRefusalSurface, upstreamURL string, formats ingress.Formats, clock func() time.Time) *proxy.Service {
	t.Helper()
	clients := map[string]providers.Client{}
	switch surface.provider {
	case providers.ProviderAnthropic:
		clients[providers.ProviderAnthropic] = anthropic.NewClient("", upstreamURL)
	case providers.ProviderOpenAI:
		clients[providers.ProviderOpenAI] = openai.NewClient("", upstreamURL)
	}
	svc := proxy.WithDeps(
		proxy.WithStrategyPorts(proxy.NewService(
			&fakeRouter{decision: router.Decision{Provider: surface.provider, Model: surface.model}},
			dispatch.NewClients(clients), nil, nil, false, surface.provider, "claude-haiku-4-5", nil), hmm.ServingPorts()),
		proxy.Deps{
			DeploymentKeyedProviders: map[string]struct{}{providers.ProviderOpenRouter: {}},
			Credentials:              &credentials.Brokerage{PassthroughEligible: map[string]struct{}{surface.provider: {}}},
			Ingress:                  &formats,
			Telemetry:                proxy.TelemetryDeps{Clock: clock},
		}).WithRetrySleep(noRetrySleep)
	return svc
}

// TestProxy_PrimedStreamEarlyRefusalEmitsTerminalError: when the early
// keepalive has already committed a streaming turn and the attempt build then
// refuses the request before any upstream call, the client must receive the
// protocol-native terminal error carrying the same named diagnostic the
// unprimed turn produces, exactly once, after the keepalive. A permanent
// denial must not spend upstream calls or a capacity retry window.
func TestProxy_PrimedStreamEarlyRefusalEmitsTerminalError(t *testing.T) {
	for _, surface := range primedRefusalSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			up := newCountingUpstream(t)
			svc := primedRefusalService(t, surface, up.server.URL)

			synctest.Test(t, func(t *testing.T) {
				rec := httptest.NewRecorder()
				ctx := routerKeyAuthedCtx(t)
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, surface.path, nil)
				start := time.Now()

				err := surface.call(ctx, svc, surface.body(true), rec, req)

				elapsed := time.Since(start)
				require.Error(t, err)
				require.ErrorContains(t, err, "not translation-eligible", "the eligibility refusal stays the cause")
				require.NotErrorIs(t, err, dispatch.ErrAllCandidatesFailed, "a pre-dispatch refusal is not an exhausted rescue walk")
				_, classified := proxy.ClassifyDispatchError(err)
				assert.False(t, classified, "the error class is unchanged: no capacity_exhausted")

				got := rec.Body.String()
				assert.Equal(t, http.StatusOK, rec.Code, "the keepalive already committed the status")
				ping := strings.Index(got, surface.pingFrame)
				require.GreaterOrEqual(t, ping, 0, "the keepalive reached the client first")
				assert.True(t, ping == 0 || strings.TrimLeft(got[:ping], "\r\n") == "", "nothing but the keepalive precedes the prime: %q", got[:ping])
				assert.Equal(t, 1, surface.terminal(got), "exactly one protocol-native terminal error follows the keepalive: %q", got)
				assert.Contains(t, got, surface.displayName, "the terminal error names the unconfigured provider")
				assert.Contains(t, got, "no credential configured")
				assert.NotContains(t, got, "upstream stream failed")
				assert.Equal(t, 0, up.callCount(), "a permanent denial never reaches an upstream")
				assert.Less(t, elapsed, dispatch.SilentAutoRetryBudget(), "a permanent denial spends no capacity retry window")
			})
		})
	}
}

// When the refusal lands before the prime delay elapsed, the turn closes the
// prime writer before deciding: nothing is written to the stream, so the
// ingress handler keeps ownership of the single terminal error.
func TestProxy_PrimedStreamEarlyRefusalBeforeKeepaliveStaysUnwritten(t *testing.T) {
	for _, surface := range primedRefusalSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			up := newCountingUpstream(t)
			formats := primedFormats()
			svc := primedRefusalServiceWithClock(t, surface, up.server.URL, formats, time.Now)

			synctest.Test(t, func(t *testing.T) {
				rec := httptest.NewRecorder()
				ctx := routerKeyAuthedCtx(t)
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, surface.path, nil)

				err := surface.call(ctx, svc, surface.body(true), rec, req)

				require.Error(t, err)
				require.ErrorContains(t, err, "not translation-eligible")
				assert.Empty(t, rec.Body.String(), "no keepalive, no stream frame: the handler writes the JSON error")
				assert.Equal(t, 0, up.callCount())
			})
		})
	}
}

// The unprimed streaming turn keeps its single JSON error: nothing reaches the
// stream before the ingress handler writes the terminal error, so the stream
// path never duplicates it.
func TestProxy_UnprimedStreamEarlyRefusalWritesNothingToTheStream(t *testing.T) {
	for _, surface := range primedRefusalSurfaces() {
		t.Run(surface.name, func(t *testing.T) {
			up := newCountingUpstream(t)
			svc := unconfiguredProviderService(t, surface.model, surface.provider, up.server.URL,
				map[string]struct{}{surface.provider: {}})

			rec := httptest.NewRecorder()
			ctx := routerKeyAuthedCtx(t)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, surface.path, nil)

			err := surface.call(ctx, svc, surface.body(true), rec, req)

			require.Error(t, err)
			assert.False(t, rec.Flushed, "an unprimed turn leaves the response to the ingress handler")
			assert.Empty(t, rec.Body.String(), "nothing is written to the stream before the handler's terminal error")
			assert.Equal(t, 0, up.callCount())
		})
	}
}

// The shared Chat turn path also backs /v1/responses. Its committed-stream
// finalize owns the terminal event there (response.failed), so the chat SSE
// frame is never written into a Responses stream: the primed refusal still
// closes with one native terminal event naming the unconfigured provider.
func TestProxy_PrimedStreamEarlyRefusalResponsesFinalizesNatively(t *testing.T) {
	up := newCountingUpstream(t)
	surface := primedRefusalSurface{
		model: unconfiguredOpenAIModel, provider: providers.ProviderOpenAI,
		body: func(bool) []byte {
			return []byte(`{"model":"` + unconfiguredOpenAIModel + `","stream":true,"input":"hi"}`)
		},
		path: "/v1/responses",
	}
	svc := primedRefusalService(t, surface, up.server.URL)

	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
		ctx := routerKeyAuthedCtx(t)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, surface.path, nil)

		err := svc.ProxyOpenAIResponses(ctx, surface.body(true), rec, req)

		require.Error(t, err)
		require.ErrorContains(t, err, "not translation-eligible")
		got := rec.Body.String()
		assert.Equal(t, http.StatusOK, rec.Code, "the keepalive already committed the status")
		assert.Equal(t, 1, strings.Count(got, "event: response.failed"), "one native terminal event: %q", got)
		assert.Contains(t, got, "event: response.created")
		assert.Less(t, strings.Index(got, ": keepalive"), strings.Index(got, "event: response.failed"))
		assert.Contains(t, got, "OpenAI")
		assert.Contains(t, got, "no credential configured")
		assert.NotContains(t, got, `data: {"error":`, "no chat SSE error frame in a Responses stream")
		assert.Equal(t, 0, up.callCount())
	})
}
