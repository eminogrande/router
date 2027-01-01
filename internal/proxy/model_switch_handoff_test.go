package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

// A model switch is the router serving a turn on a different route than the
// one it picked: the walk moves to the next candidate after a failure. The
// switch is only safe while the turn has produced nothing the caller can
// observe, because a replayed turn repeats whatever the caller already saw.
//
// These tests pin the three output boundaries of that switch on the Messages
// and Chat surfaces:
//
//   - before the first output byte: the next route may serve the turn,
//   - after text reached the caller: the turn is never replayed,
//   - during a tool call: the turn is never replayed, so a tool the caller
//     may have started is never emitted twice.
//
// A replay is never safe once the caller can see the turn, so the boundary
// cases end with an explicit recoverable checkpoint
// (`upstream_outcome_unknown`) instead of a silent end-of-stream.

const (
	handoffPrimaryModel   = "claude-opus-4-8"
	handoffSecondaryModel = "xiaomi/mimo-v2.6-pro"

	handoffAnthropicStart = "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_handoff","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":1}}}` + "\n\n"
	handoffAnthropicText = "event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial answer"}}` + "\n\n"
	handoffAnthropicToolStart = "event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_handoff_1","name":"read_file","input":{}}}` + "\n\n"
	handoffAnthropicToolArgs = "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"src/a"}}` + "\n\n"
	handoffAnthropicToolArgsComplete = "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"src/a\"}"}}` + "\n\n"
	handoffAnthropicToolStop = "event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n"

	handoffCompatModel = "deepseek/deepseek-v4-pro"
)

func handoffMessagesBody() []byte {
	return []byte(`{"model":"auto","stream":true,"max_tokens":256,` +
		`"tools":[{"name":"read_file","description":"read a file","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],` +
		`"messages":[{"role":"user","content":"read src/a"}]}`)
}

func handoffChatBody() []byte {
	return []byte(`{"model":"auto","stream":true,"max_tokens":256,` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],` +
		`"messages":[{"role":"user","content":"read src/a"}]}`)
}

// handoffUpstream is one scripted upstream. It records how many times it was
// called and writes the scripted frames before cutting the connection.
type handoffUpstream struct {
	mu    sync.Mutex
	calls int
	serve func(w http.ResponseWriter)
}

func (u *handoffUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func (u *handoffUpstream) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		u.mu.Lock()
		u.calls++
		u.mu.Unlock()
		u.serve(w)
	}))
	t.Cleanup(server.Close)
	return server
}

// cutBeforeOutput dies before the upstream sends a single byte.
func cutBeforeOutput(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		conn, _, _ := hijacker.Hijack()
		_ = conn.Close()
	}
}

// refuseBeforeOutput answers with a definitive refusal: the upstream answered,
// so nothing was accepted and nothing was charged.
func refuseBeforeOutput(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
}

// cutAfterFrames writes the frames and then drops the connection.
func cutAfterFrames(frames string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, frames)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if hijacker, ok := w.(http.Hijacker); ok {
			conn, _, _ := hijacker.Hijack()
			_ = conn.Close()
		}
	}
}

// handoffFixture is a two-route turn: a primary route and the sibling route
// the walk may switch to, both with a client and a binding.
type handoffFixture struct {
	svc      *proxy.Service
	primary  *handoffUpstream
	second   *handoffUpstream
	billing  *capturingBillingRepo
	recorder *httptest.ResponseRecorder
}

// handoffRoute names one route of the switch.
type handoffRoute struct {
	provider string
	model    string
}

func newHandoffFixture(t *testing.T, primary handoffRoute, primaryServe func(w http.ResponseWriter)) *handoffFixture {
	t.Helper()
	primaryUpstream := &handoffUpstream{serve: primaryServe}
	secondUpstream := &handoffUpstream{serve: func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: "+`{"id":"handoff-2","object":"chat.completion.chunk","created":1,"model":"`+
			handoffSecondaryModel+`","choices":[{"index":0,"delta":{"role":"assistant","content":"served by the sibling"},"finish_reason":null}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: "+`{"id":"handoff-2","object":"chat.completion.chunk","created":1,"model":"`+
			handoffSecondaryModel+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":2}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}}
	primaryServer := primaryUpstream.server(t)
	secondServer := secondUpstream.server(t)

	decision := router.Decision{
		Provider: primary.provider,
		Model:    primary.model,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:     "handoff-group",
			CandidateModels: []string{primary.model, handoffSecondaryModel},
			CandidateProviders: map[string]string{
				primary.model:         primary.provider,
				handoffSecondaryModel: providers.ProviderOpenRouter,
			},
		},
	}
	repo := &capturingBillingRepo{}
	keyed := map[string]struct{}{primary.provider: {}, providers.ProviderOpenRouter: {}}
	clients := map[string]providers.Client{
		primary.provider:             anthropic.NewClient("test-anthropic-key", primaryServer.URL),
		providers.ProviderOpenRouter: openaicompat.NewClient("test-or-key", secondServer.URL),
	}
	if primary.provider != providers.ProviderAnthropic {
		clients[primary.provider] = openaicompat.NewClient("test-fw-key", primaryServer.URL)
	}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision}, dispatch.NewClients(clients), nil, newFakePinStore(), false,
		providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
		WithDeploymentKeyedProviders(keyed).
		WithRetrySleep(noRetrySleep)
	return &handoffFixture{svc: svc, primary: primaryUpstream, second: secondUpstream, billing: repo}
}

func (f *handoffFixture) serve(t *testing.T, surface string) error {
	t.Helper()
	body := handoffMessagesBody()
	path := "/v1/messages"
	if surface == "chat" {
		body = handoffChatBody()
		path = "/v1/chat/completions"
	}
	ctx := context.WithValue(authedCtx("11111111-1111-1111-1111-111111111111"), requestcontext.ExternalIDContextKey{}, "org-handoff")
	recorder := httptest.NewRecorder()
	f.recorder = recorder
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(string(body)))
	if surface == "chat" {
		return f.svc.ProxyOpenAIChatCompletion(ctx, body, recorder, req)
	}
	return f.svc.ProxyMessages(ctx, body, recorder, req)
}

func (f *handoffFixture) body() string {
	if f.recorder == nil {
		return ""
	}
	return f.recorder.Body.String()
}

func (f *handoffFixture) debits() []billing.DebitParams {
	return f.billing.recordedDebits()
}

// handoffErrorCode returns the machine-readable code of the terminal error
// frame the client received, or "" when the turn ended without one.
func handoffErrorCode(t *testing.T, body string) string {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		payload := block
		if idx := strings.Index(payload, "data: "); idx >= 0 {
			payload = payload[idx+len("data: "):]
		} else {
			continue
		}
		if !strings.Contains(payload, `"error"`) {
			continue
		}
		return handoffJSONCode(payload)
	}
	return ""
}

func handoffJSONCode(payload string) string {
	for _, field := range []string{`"code":"`, `"code": "`} {
		if idx := strings.Index(payload, field); idx >= 0 {
			rest := payload[idx+len(field):]
			end := strings.IndexAny(rest, `",}`)
			if end > 0 {
				return rest[:end]
			}
		}
	}
	return ""
}

// A failure before the first output byte leaves the caller with nothing, so
// the walk may switch to the sibling route and serve the turn there. A
// definitive refusal proves nothing was accepted; a connection cut before any
// frame is ambiguous for the failed attempt but still reaches the caller as
// one served turn. Either way the turn settles exactly once, against the
// route that served it.
func TestModelSwitchBeforeFirstOutputServesOnTheSiblingRoute(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(http.ResponseWriter)
	}{
		{name: "definitive refusal", serve: refuseBeforeOutput},
		{name: "connection cut before any frame", serve: cutBeforeOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHandoffFixture(t, handoffRoute{provider: providers.ProviderAnthropic, model: handoffPrimaryModel}, tc.serve)

			require.NoError(t, fixture.serve(t, "messages"))

			assert.Equal(t, 1, fixture.primary.count(), "the failed route is tried once")
			assert.Equal(t, 1, fixture.second.count(), "the sibling route serves the turn")
			assert.Contains(t, fixture.body(), "served by the sibling", "the sibling answer reaches the caller")
			assert.Equal(t, handoffSecondaryModel, fixture.recorder.Header().Get(requestcontext.HeaderRouterModel))
			assert.Equal(t, providers.ProviderOpenRouter, fixture.recorder.Header().Get(requestcontext.HeaderRouterProvider))

			debits := fixture.debits()
			require.Len(t, debits, 1, "a served turn settles exactly once")
			assert.Equal(t, handoffSecondaryModel, debits[0].RouterModel, "the debit names the route that served")
			assert.NotEmpty(t, debits[0].IdempotencyKey, "the settlement keeps its idempotency key")
		})
	}
}

// A failure after text reached the caller leaves the caller holding part of
// the answer. The turn is never replayed on another route, and the caller
// receives an explicit recoverable checkpoint instead of a silent end.
func TestModelSwitchAfterTextNeverReplaysTheTurn(t *testing.T) {
	fixture := newHandoffFixture(t, handoffRoute{provider: providers.ProviderAnthropic, model: handoffPrimaryModel},
		cutAfterFrames(handoffAnthropicStart+handoffAnthropicText))

	err := fixture.serve(t, "messages")
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

	assert.Equal(t, 1, fixture.primary.count(), "the failed route is tried once")
	assert.Zero(t, fixture.second.count(), "a committed turn is never replayed on another route")
	assert.Contains(t, fixture.body(), "partial answer", "the committed output stays with the caller")
	assert.Equal(t, ingress.CapacityOutcomeUnknownCode, handoffErrorCode(t, fixture.body()),
		"a committed turn ends with an explicit recoverable checkpoint")
	assert.NotContains(t, fixture.body(), "retry_after", "an ambiguous outcome must not carry a retry hint")
	assert.NotContains(t, fixture.body(), "please retry", "an ambiguous outcome must not invite a retry")
	assert.NotContains(t, fixture.body(), "message_stop", "the failed turn must not look finished")
	assert.Empty(t, fixture.debits(), "a failed turn settles nothing")
	assert.Empty(t, fixture.recorder.Header().Get("Retry-After"), "committed headers are already sent and carry no retry hint")
}

// A failure during a tool call leaves a tool block the caller may have
// started. The turn is never replayed, so the tool is never emitted twice,
// and the caller is told the outcome is unknown instead of losing the turn
// silently.
func TestModelSwitchDuringToolCallNeverRepeatsTheTool(t *testing.T) {
	for _, tc := range []struct {
		name       string
		frames     string
		wantInBody string
	}{
		{
			name:       "arguments still streaming",
			frames:     handoffAnthropicStart + handoffAnthropicToolStart + handoffAnthropicToolArgs,
			wantInBody: `"partial_json":"{\"path\":\"src/a"`,
		},
		{
			name:       "arguments complete, block closed",
			frames:     handoffAnthropicStart + handoffAnthropicToolStart + handoffAnthropicToolArgsComplete + handoffAnthropicToolStop,
			wantInBody: `"partial_json":"{\"path\":\"src/a\"}"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHandoffFixture(t, handoffRoute{provider: providers.ProviderAnthropic, model: handoffPrimaryModel},
				cutAfterFrames(tc.frames))

			err := fixture.serve(t, "messages")
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

			assert.Equal(t, 1, fixture.primary.count(), "the failed route is tried once")
			assert.Zero(t, fixture.second.count(), "a tool call is never repeated on another route")
			assert.Equal(t, 1, strings.Count(fixture.body(), `"type":"tool_use"`),
				"the caller sees the tool call exactly once")
			assert.Contains(t, fixture.body(), tc.wantInBody, "the tool call the caller saw is not rewritten")
			assert.Equal(t, ingress.CapacityOutcomeUnknownCode, handoffErrorCode(t, fixture.body()),
				"a tool call in flight ends with an explicit recoverable checkpoint")
			assert.NotContains(t, fixture.body(), "retry_after", "an ambiguous outcome must not carry a retry hint")
			assert.NotContains(t, fixture.body(), "please retry", "an ambiguous outcome must not invite a retry")
			assert.NotContains(t, fixture.body(), "message_stop", "the failed turn must not look finished")
			assert.Empty(t, fixture.debits(), "a failed turn settles nothing")
		})
	}
}

// The Chat surface carries the same contract: a tool call that was cut is
// never replayed on another route, and the caller is told the outcome is
// unknown.
func TestModelSwitchDuringChatToolCallNeverRepeatsTheTool(t *testing.T) {
	frames := "data: " + `{"id":"handoff-1","object":"chat.completion.chunk","created":1,"model":"` + handoffCompatModel + `",` +
		`"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_handoff_1","type":"function",` +
		`"function":{"name":"read_file","arguments":"{\"path\":\"src/a"}}]},"finish_reason":null}]}` + "\n\n"
	fixture := newHandoffFixture(t, handoffRoute{provider: providers.ProviderFireworks, model: handoffCompatModel},
		cutAfterFrames(frames))

	err := fixture.serve(t, "chat")
	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)

	assert.Equal(t, 1, fixture.primary.count(), "the failed route is tried once")
	assert.Zero(t, fixture.second.count(), "a tool call is never repeated on another route")
	assert.Equal(t, 1, strings.Count(fixture.body(), `"id":"call_handoff_1"`),
		"the caller sees the tool call exactly once")
	assert.Equal(t, ingress.CapacityOutcomeUnknownCode, handoffErrorCode(t, fixture.body()),
		"a tool call in flight ends with an explicit recoverable checkpoint")
	assert.NotContains(t, fixture.body(), "retry_after", "an ambiguous outcome must not carry a retry hint")
	assert.Empty(t, fixture.debits(), "a failed turn settles nothing")
}
