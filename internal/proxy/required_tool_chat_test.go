package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"weave-os/router/internal/billing"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/flags"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Remaining Chat slice of #578. PR #591 gave /v1/messages a pre-output hold
// (dispatch.EarlyStopGate) and re-serves a tool-less reply on a higher-tier
// sibling when the client explicitly required a tool call. These tests pin
// what the Chat adapter does with the same synthetic turn: the requirement is
// read and downgraded on the wire exactly as on Messages, but the streaming
// Chat path has no pre-output hold, so the tool-less content is already on the
// client's wire before the upstream terminal frame exists. A rescue there
// would have to replay visible output, which #578 forbids.
//
// The fixture is the Messages one served through /v1/chat/completions: an
// auto-tool-choice-only candidate first, a sibling that honors the requirement
// second, and ROUTER_EARLY_STOP_REDO=on.

const requiredToolChatText = "The repo has three files."

const requiredToolChatBody = `{"model":"claude-sonnet-5-6","stream":true,"max_tokens":4096,
"tools":[{"type":"function","function":{"name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
"tool_choice":"required",
"messages":[{"role":"user","content":"list the files in the repo"}]}`

const optionalToolChatBody = `{"model":"claude-sonnet-5-6","stream":true,"max_tokens":4096,
"tools":[{"type":"function","function":{"name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
"tool_choice":"auto",
"messages":[{"role":"user","content":"list the files in the repo"}]}`

// chatClientBoundary is the client's side of the wire. It records every write
// and signals the upstream once the client has the needle text, so a test can
// order "the client has the text" against "the upstream wrote its terminal
// frame".
type chatClientBoundary struct {
	mu                 sync.Mutex
	header             http.Header
	body               strings.Builder
	writes             int
	needle             string
	signal             chan struct{}
	once               sync.Once
	upstreamDone       *atomic.Bool
	beforeUpstreamDone int32
}

func newChatClientBoundary(needle string, upstreamDone *atomic.Bool) *chatClientBoundary {
	return &chatClientBoundary{
		header:       make(http.Header),
		signal:       make(chan struct{}),
		needle:       needle,
		upstreamDone: upstreamDone,
	}
}

func (w *chatClientBoundary) Header() http.Header { return w.header }

func (w *chatClientBoundary) WriteHeader(int) {}

func (w *chatClientBoundary) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	if w.upstreamDone != nil && !w.upstreamDone.Load() {
		w.beforeUpstreamDone++
	}
	n, err := w.body.Write(p)
	if w.needle != "" && strings.Contains(w.body.String(), w.needle) {
		w.once.Do(func() { close(w.signal) })
	}
	return n, err
}

func (w *chatClientBoundary) Flush() {}

func (w *chatClientBoundary) bodyString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

func (w *chatClientBoundary) writeCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

func (w *chatClientBoundary) writesBeforeUpstreamDone() int32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.beforeUpstreamDone
}

// requiredToolChatFixture serves the #578 turn from a loopback Anthropic
// upstream: the auto-only candidate answers with text, the sibling answers
// with the required tool call.
type requiredToolChatFixture struct {
	svc      *proxy.Service
	repo     *capturingBillingRepo
	mu       sync.Mutex
	calls    map[string]int
	bodies   map[string][]byte
	served   func(w http.ResponseWriter)
	sibling  func(w http.ResponseWriter)
	upstream *httptest.Server
}

func newRequiredToolChatFixture(t *testing.T) *requiredToolChatFixture {
	t.Helper()
	f := &requiredToolChatFixture{calls: map[string]int{}, bodies: map[string][]byte{}}
	f.served = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock(requiredToolChatText)}, "end_turn"))
	}
	f.sibling = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolSiblingModel, []string{textBlock("Listing them."), toolUseBlock("1", "toolu_chat")}, "tool_use"))
	}
	f.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		f.mu.Lock()
		f.calls[model]++
		f.bodies[model] = body
		f.mu.Unlock()
		if model == requiredToolSiblingModel {
			f.sibling(w)
			return
		}
		f.served(w)
	}))
	t.Cleanup(f.upstream.Close)
	f.repo = &capturingBillingRepo{}
	f.svc = proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: requiredToolDecision()},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: anthropic.NewClient("test-anthropic-key", f.upstream.URL)}),
		nil, newFakePinStore(), false, providers.ProviderAnthropic, "claude-haiku-4-5", newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(f.repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)
	return f
}

func requiredToolChatCtx() context.Context {
	ctx := requestcontext.WithClientIdentity(authedCtx("11111111-1111-1111-1111-111111111111"), requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppPi})
	ctx = billing.WithOrganizationPrepaid(ctx)
	return context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "org-required-tool-chat")
}

func (f *requiredToolChatFixture) serveChat(t *testing.T, body string, w http.ResponseWriter) error {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	return f.svc.ProxyOpenAIChatCompletion(requiredToolChatCtx(), []byte(body), w, req)
}

func (f *requiredToolChatFixture) siblingCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[requiredToolSiblingModel]
}

func (f *requiredToolChatFixture) bodyTo(model string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[model]
}

// The same fixture, the same flag and the same candidates: both surfaces hold
// the tool-less reply and re-serve it on the sibling. #578 acceptance for Chat.
func TestProxyRequiredToolChoice_MessagesRescuesWhereChatDelivers(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, f.svc.ProxyMessages(requiredToolChatCtx(), []byte(requiredToolBody), rec, req))
	assert.Equal(t, 1, f.siblingCalls(), "Messages holds the tool-less reply and re-serves it")
	assert.NotContains(t, rec.Body.String(), requiredToolChatText)

	chatRec := httptest.NewRecorder()
	require.NoError(t, f.serveChat(t, requiredToolChatBody, chatRec))
	assert.Equal(t, 2, f.siblingCalls(), "Chat holds the tool-less reply and re-serves it on the sibling too")
	assert.NotContains(t, chatRec.Body.String(), requiredToolChatText, "the client never sees the tool-less text")
	assert.Contains(t, chatRec.Body.String(), "toolu_chat", "the client gets the sibling's tool call")
	assert.Contains(t, chatRec.Body.String(), `"finish_reason":"tool_calls"`)

	servedBody := f.bodyTo(requiredToolServedModel)
	require.NotNil(t, servedBody)
	assert.Equal(t, "auto", gjson.GetBytes(servedBody, "tool_choice.type").String(),
		"the Chat turn downgrades the forced choice on the auto-only candidate, exactly as Messages does")
	assert.Len(t, gjson.GetBytes(servedBody, "tools").Array(), 1)

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 2, "one served turn per surface, each settled once")
	assert.Equal(t, requiredToolSiblingModel, debits[0].RouterModel)
	assert.Equal(t, requiredToolSiblingModel, debits[1].RouterModel, "the Chat turn settles on the sibling that served it")
}

// The proof: with the gate wired into the Chat adapter, the tool-less content is
// withheld. The upstream's staged head (message_start + text delta) never reaches
// the client, so the handshake times out, the reply is re-served on the sibling,
// and the client only ever sees the tool call.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_ToollessTextIsWithheldBeforeTerminal(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	var terminalWritten, upstreamDone atomic.Bool
	boundary := newChatClientBoundary(requiredToolChatText, &upstreamDone)

	released := make(chan bool, 1)
	f.served = func(w http.ResponseWriter) {
		full := anthropicSSE(requiredToolServedModel, []string{textBlock(requiredToolChatText)}, "end_turn")
		cut := strings.Index(full, "event: message_delta")
		require.Positive(t, cut)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, full[:cut])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.signal:
			released <- true
		case <-time.After(500 * time.Millisecond):
			released <- false
		}
		terminalWritten.Store(true)
		_, _ = io.WriteString(w, full[cut:])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		upstreamDone.Store(true)
	}

	require.NoError(t, f.serveChat(t, requiredToolChatBody, boundary))

	assert.False(t, <-released, "the Chat gate withholds the tool-less text, so the client never sees it early")
	assert.Equal(t, 1, f.siblingCalls(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), "toolu_chat")
}

// The native OpenAI-compatible Chat adapter has no early-stop redo target in
// this fixture (the compatible sibling is tier-unknown), so the rescue stays
// disarmed and the tool-less reply is delivered as before. The observer is only
// armed when a rescue route exists, so a required-tool turn never turns a
// servable reply into an error.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_NativeChatContentDeltaReachesClientBeforeTerminalFrame(t *testing.T) {
	const nativeModel = slowPrimaryModel
	var terminalWritten, upstreamDone atomic.Bool
	var calls int32
	boundary := newChatClientBoundary(requiredToolChatText, &upstreamDone)
	released := make(chan bool, 1)

	delta := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"` + nativeModel +
		`","choices":[{"index":0,"delta":{"role":"assistant","content":"` + requiredToolChatText + `"},"finish_reason":null}]}` + "\n\n"
	terminal := `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"` + nativeModel +
		`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}` + "\n\n" +
		"data: [DONE]\n\n"

	decision := slowSiblingDecision()
	primary := &fakeProvider{proxyResponse: func(w http.ResponseWriter) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, delta)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.signal:
			released <- true
		case <-time.After(5 * time.Second):
			released <- false
		}
		terminalWritten.Store(true)
		_, _ = io.WriteString(w, terminal)
		upstreamDone.Store(true)
	}}
	siblingToolCall := `data: {"id":"c2","object":"chat.completion.chunk","created":1,"model":"` + slowSiblingModel +
		`","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	sibling := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeSSE(w, siblingToolCall) }}
	siblingProvider := decision.Metadata.CandidateProviders[slowSiblingModel]
	svc := proxy.WithDeps(makeProxyService(decision, map[string]providers.Client{
		decision.Provider: primary,
		siblingProvider:   sibling,
	}), proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(&capturingBillingRepo{})}}).
		WithDeploymentKeyedProviders(map[string]struct{}{decision.Provider: {}, siblingProvider: {}}).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)

	body := `{"model":"` + decision.Model + `","stream":true,"max_tokens":4096,
"tools":[{"type":"function","function":{"name":"Bash","description":"run","parameters":{"type":"object"}}}],
"tool_choice":"required","messages":[{"role":"user","content":"list the files in the repo"}]}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	require.NoError(t, svc.ProxyOpenAIChatCompletion(requiredToolChatCtx(), []byte(body), boundary, req))

	assert.True(t, <-released, "without a rescue route the tool-less content delta reaches the client")
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls), "a committed Chat stream is never re-dispatched")
	assert.Empty(t, sibling.proxyBodies, "the compatible sibling is never reached")
	assert.Contains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), `"finish_reason":"stop"`)
}

// Control for the two proofs above: the same staged upstream on /v1/messages,
// which does have the pre-output hold. The client sees nothing while the
// upstream waits, so the handshake times out and the sibling serves the tool
// call. This is what a Chat hold would look like if one existed.
func TestProxyMessages_RequiredToolChoice_PreOutputHoldWithholdsTheToollessText(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	var terminalWritten, upstreamDone atomic.Bool
	boundary := newChatClientBoundary(requiredToolChatText, &upstreamDone)

	released := make(chan bool, 1)
	f.served = func(w http.ResponseWriter) {
		full := anthropicSSE(requiredToolServedModel, []string{textBlock(requiredToolChatText)}, "end_turn")
		cut := strings.Index(full, "event: message_delta")
		require.Positive(t, cut)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, full[:cut])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.signal:
			released <- true
		case <-time.After(500 * time.Millisecond):
			released <- false
		}
		terminalWritten.Store(true)
		_, _ = io.WriteString(w, full[cut:])
		upstreamDone.Store(true)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	require.NoError(t, f.svc.ProxyMessages(requiredToolChatCtx(), []byte(requiredToolBody), boundary, req))

	assert.False(t, <-released, "the Messages gate withholds the tool-less text, so the client never sees it early")
	assert.Equal(t, 1, f.siblingCalls(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), "toolu_chat")
}

// A Chat reply that does call the required tool passes through untouched.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_ValidToolCallPassesThrough(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	f.served = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock("Listing them."), toolUseBlock("1", "toolu_chat_ok")}, "tool_use"))
	}

	rec := httptest.NewRecorder()
	require.NoError(t, f.serveChat(t, requiredToolChatBody, rec))

	assert.Zero(t, f.siblingCalls())
	assert.Contains(t, rec.Body.String(), "toolu_chat_ok")
	assert.Contains(t, rec.Body.String(), `"tool_calls"`)
	assert.Equal(t, requiredToolServedModel, rec.Header().Get(requestcontext.HeaderRouterModel))
}

// An optional-tool Chat turn may answer with text.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_OptionalToolTurnKeepsText(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	rec := httptest.NewRecorder()
	require.NoError(t, f.serveChat(t, optionalToolChatBody, rec))

	assert.Zero(t, f.siblingCalls())
	assert.Contains(t, rec.Body.String(), requiredToolChatText)
}

// A Claude Code tool-result turn may answer with text even though the
// early-stop redo mode is on for it: required-tool validation is armed only
// when the client explicitly required a tool call.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_ClaudeCodeToolResultTurnKeepsText(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	ctx := requestcontext.WithClientIdentity(authedCtx("11111111-1111-1111-1111-111111111111"), requestcontext.ClientIdentity{ClientApp: requestcontext.ClientAppClaudeCode})
	ctx = billing.WithOrganizationPrepaid(ctx)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, "org-required-tool-chat")
	body := strings.Replace(optionalToolChatBody, `"messages":[`,
		`"messages":[{"role":"user","content":"list the files in the repo"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"a.txt"}],"x":[`, 1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	rec := httptest.NewRecorder()
	require.NoError(t, f.svc.ProxyOpenAIChatCompletion(ctx, []byte(body), rec, req))

	assert.Zero(t, f.siblingCalls(), "a tool-result turn with tool_choice auto is never withheld")
	assert.Contains(t, rec.Body.String(), requiredToolChatText)
}

// The one Chat pre-output hold that does exist is the non-streaming buffer:
// the whole reply is translated before any client byte. It still has no
// required-tool rescue hook, so the tool-less reply is delivered as-is.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_NonStreamingReplyIsBufferedButNotRescued(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	var upstreamDone atomic.Bool
	boundary := newChatClientBoundary("", &upstreamDone)
	f.served = func(w http.ResponseWriter) {
		full := anthropicSSE(requiredToolServedModel, []string{textBlock(requiredToolChatText)}, "end_turn")
		cut := strings.Index(full, "event: message_delta")
		require.Positive(t, cut)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, full[:cut])
		_, _ = io.WriteString(w, full[cut:])
		upstreamDone.Store(true)
	}

	body := strings.Replace(requiredToolChatBody, `"stream":true`, `"stream":false`, 1)
	require.NoError(t, f.serveChat(t, body, boundary))

	assert.Zero(t, f.siblingCalls(), "the buffered non-streaming reply has no required-tool rescue hook either")
	assert.Positive(t, boundary.writeCount(), "the reply does reach the client")
	assert.Equal(t, int32(0), boundary.writesBeforeUpstreamDone(), "the whole reply is buffered before the first client byte")
	assert.Contains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.header.Get("Content-Type"), "application/json")
}

// Seed models stream a tool call as text markup. The required-tool hold must
// judge the converted stream, not the raw markup: the model did call the tool.
const (
	requiredToolSeedModel        = "qwen/qwen3.6-35b-a3b"
	requiredToolSeedSiblingModel = "xiaomi/mimo-v2.5-pro"
)

const requiredToolSeedBody = `{"model":"qwen/qwen3.6-35b-a3b","stream":true,"max_tokens":4096,
"tools":[{"type":"function","function":{"name":"Shell","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
"tool_choice":"required",
"messages":[{"role":"user","content":"list the files in the repo"}]}`

func requiredToolSeedMarkupFrames(model string) []string {
	parts := []string{
		"<seed:tool_call>",
		"<function_name>Shell</function_name>",
		`<argument>{"command": "ls"}</argument>`,
		"</seed:tool_call>",
	}
	frames := make([]string, 0, len(parts)+2)
	for _, part := range parts {
		frames = append(frames, `data: {"id":"gen-1","object":"chat.completion.chunk","model":"`+model+
			`","choices":[{"index":0,"delta":{"role":"assistant","content":`+quoteJSON(part)+`},"finish_reason":null}]}`+"\n\n")
	}
	return append(frames,
		`data: {"id":"gen-1","object":"chat.completion.chunk","model":"`+model+
			`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":20}}`+"\n\n",
		"data: [DONE]\n\n")
}

func requiredToolSeedSiblingFrames(model string) []string {
	return []string{
		`data: {"id":"c2","object":"chat.completion.chunk","model":"` + model +
			`","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_sib","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n",
		"data: [DONE]\n\n",
	}
}

// runRequiredToolSeedMarkup serves the #578 Seed turn through /v1/chat/completions
// with the requested model alias and returns what reached the client.
func runRequiredToolSeedMarkup(t *testing.T, requestModel string) (siblingCalls int, body string, debits []billing.DebitParams) {
	t.Helper()
	var mu sync.Mutex
	calls := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		mu.Lock()
		calls[model]++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		frames := requiredToolSeedMarkupFrames(requiredToolSeedModel)
		if model == requiredToolSeedSiblingModel {
			frames = requiredToolSeedSiblingFrames(requiredToolSeedSiblingModel)
		}
		for _, frame := range frames {
			_, _ = io.WriteString(w, frame)
		}
	}))
	t.Cleanup(upstream.Close)

	decision := router.Decision{
		Provider: providers.ProviderOpenRouter,
		Model:    requiredToolSeedModel,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:     "cluster-seed",
			CandidateModels: []string{requiredToolSeedModel, requiredToolSeedSiblingModel},
			CandidateProviders: map[string]string{
				requiredToolSeedModel:        providers.ProviderOpenRouter,
				requiredToolSeedSiblingModel: providers.ProviderOpenRouter,
			},
		},
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenRouter: openai.NewClient("test-openrouter-key", upstream.URL)}),
		nil, newFakePinStore(), false, providers.ProviderOpenRouter, requiredToolSeedModel, newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenRouter: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)

	requestBody := strings.Replace(requiredToolSeedBody, `"model":"`+requiredToolSeedModel+`"`, `"model":"`+requestModel+`"`, 1)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	require.NoError(t, svc.ProxyOpenAIChatCompletion(requiredToolChatCtx(), []byte(requestBody), rec, req))

	mu.Lock()
	defer mu.Unlock()
	return calls[requiredToolSeedSiblingModel], rec.Body.String(), repo.recordedDebits()
}

func TestProxyOpenAIChatCompletion_RequiredToolChoice_SeedMarkupSatisfiesRequiredTool(t *testing.T) {
	siblingCalls, body, debits := runRequiredToolSeedMarkup(t, requiredToolSeedModel)

	assert.Zero(t, siblingCalls, "Seed markup that converts to the required tool call is not re-served")
	assert.NotContains(t, body, "<seed", "no raw markup reaches the client")
	assert.Contains(t, body, `"tool_calls"`, "the Seed markup converts into a structured tool call")
	assert.Contains(t, body, `"Shell"`)
	assert.Contains(t, body, `"finish_reason":"tool_calls"`)
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolSeedModel, debits[0].RouterModel, "the model that streamed the markup served the turn")
}

// A routing alias arms RequireChatOutput on the attempt. The Seed writer still
// has to convert the markup before the streaming observer judges it, but the
// dispatch layer must still see that observer through the Seed writer.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_SeedMarkupWithAutoModelSatisfiesRequiredTool(t *testing.T) {
	siblingCalls, body, debits := runRequiredToolSeedMarkup(t, router.ModelAutomaticAlias)

	assert.Zero(t, siblingCalls, "Seed markup that converts to the required tool call is not re-served")
	assert.NotContains(t, body, "<seed", "no raw markup reaches the client")
	assert.Contains(t, body, `"tool_calls"`, "the Seed markup converts into a structured tool call")
	assert.Contains(t, body, `"Shell"`)
	assert.Contains(t, body, `"finish_reason":"tool_calls"`)
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolSeedModel, debits[0].RouterModel, "the model that streamed the markup served the turn")
}
