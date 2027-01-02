package proxy_test

import (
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
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Remaining Responses slice of #578. PR #591 gave /v1/messages a pre-output
// hold (dispatch.EarlyStopGate) and re-serves a tool-less reply on a higher-tier
// sibling when the client explicitly required a tool call; PR #605 pinned the
// same boundary for streaming Chat. These tests pin what the Responses adapter
// does with the same synthetic turn: the requirement is read and downgraded on
// the wire exactly as on Messages and Chat, but the streaming Responses path
// has no pre-output hold for a successful tool-less reply, so the text is
// already on the client's wire before the upstream terminal frame exists. A
// rescue there would have to replay visible output, which #578 forbids.
//
// The fixture is the shared #578 one (auto-tool-choice-only candidate first, a
// sibling that honors the requirement second, ROUTER_EARLY_STOP_REDO=on) served
// through /v1/responses. The only pre-output hold on this surface is the
// non-streaming buffer, which has no required-tool rescue hook either.

const requiredResponsesBody = `{"model":"claude-sonnet-5-6","stream":true,"max_output_tokens":4096,
"tools":[{"type":"function","name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}],
"tool_choice":"required",
"input":"list the files in the repo"}`

const optionalResponsesBody = `{"model":"claude-sonnet-5-6","stream":true,"max_output_tokens":4096,
"tools":[{"type":"function","name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}],
"tool_choice":"auto",
"input":"list the files in the repo"}`

func serveRequiredResponses(t *testing.T, f *requiredToolChatFixture, body string, w http.ResponseWriter) error {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(""))
	req.Header.Set("X-App", "pi")
	return f.svc.ProxyOpenAIResponses(requiredToolChatCtx(), []byte(body), w, req)
}

// The same fixture, the same flag and the same candidates: both surfaces hold
// the tool-less reply and re-serve it on the sibling. #578 acceptance for
// Responses.
func TestProxyRequiredToolChoice_MessagesRescuesWhereResponsesDelivers(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(""))
	req.Header.Set("X-App", "pi")
	require.NoError(t, f.svc.ProxyMessages(requiredToolChatCtx(), []byte(requiredToolBody), rec, req))
	assert.Equal(t, 1, f.siblingCalls(), "Messages holds the tool-less reply and re-serves it")
	assert.NotContains(t, rec.Body.String(), requiredToolChatText)

	respRec := httptest.NewRecorder()
	require.NoError(t, serveRequiredResponses(t, f, requiredResponsesBody, respRec))
	assert.Equal(t, 2, f.siblingCalls(), "Responses holds the tool-less reply and re-serves it on the sibling too")
	assert.NotContains(t, respRec.Body.String(), requiredToolChatText, "the client never sees the tool-less text")
	assert.Contains(t, respRec.Body.String(), `"type":"response.completed"`)
	assert.Contains(t, respRec.Body.String(), `"type":"function_call"`)

	servedBody := f.bodyTo(requiredToolServedModel)
	require.NotNil(t, servedBody)
	assert.Equal(t, "auto", gjson.GetBytes(servedBody, "tool_choice.type").String(),
		"the Responses turn downgrades the forced choice on the auto-only candidate, exactly as Messages does")
	assert.Len(t, gjson.GetBytes(servedBody, "tools").Array(), 1)

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 2, "one served turn per surface, each settled once")
	assert.Equal(t, requiredToolSiblingModel, debits[0].RouterModel)
	assert.Equal(t, requiredToolSiblingModel, debits[1].RouterModel, "the Responses turn settles on the sibling that served it")
}

// The proof: with the observer withholding a tool-less completion, the tool-less
// content never reaches the client, the handshake times out, and the reply is
// re-served on the sibling.
func TestProxyOpenAIResponses_RequiredToolChoice_ToollessTextIsWithheldBeforeTerminal(t *testing.T) {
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

	require.NoError(t, serveRequiredResponses(t, f, requiredResponsesBody, boundary))

	assert.False(t, <-released, "the Responses observer withholds the tool-less text, so the client never sees it early")
	assert.Equal(t, 1, f.siblingCalls(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), `"type":"function_call"`)
	assert.Contains(t, boundary.bodyString(), `"type":"response.completed"`)

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolSiblingModel, debits[0].RouterModel, "the settled turn is the one that served")
}

// A Responses reply that does call the required tool passes through untouched.
func TestProxyOpenAIResponses_RequiredToolChoice_ValidToolCallPassesThrough(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	f.served = func(w http.ResponseWriter) {
		writeSSE(w, anthropicSSE(requiredToolServedModel, []string{textBlock("Listing them."), toolUseBlock("1", "toolu_resp_ok")}, "tool_use"))
	}

	rec := httptest.NewRecorder()
	require.NoError(t, serveRequiredResponses(t, f, requiredResponsesBody, rec))

	assert.Zero(t, f.siblingCalls())
	assert.Contains(t, rec.Body.String(), `"type":"function_call"`)
	assert.Contains(t, rec.Body.String(), `"name":"Bash"`)
	assert.Contains(t, rec.Body.String(), "toolu_resp_ok")
	assert.Contains(t, rec.Body.String(), `"type":"response.completed"`)
	assert.Equal(t, requiredToolServedModel, rec.Header().Get(requestcontext.HeaderRouterModel))
	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1)
	assert.Equal(t, requiredToolServedModel, debits[0].RouterModel)
}

// An optional-tool Responses turn may answer with text.
func TestProxyOpenAIResponses_RequiredToolChoice_OptionalToolTurnKeepsText(t *testing.T) {
	f := newRequiredToolChatFixture(t)

	rec := httptest.NewRecorder()
	require.NoError(t, serveRequiredResponses(t, f, optionalResponsesBody, rec))

	assert.Zero(t, f.siblingCalls())
	assert.Contains(t, rec.Body.String(), requiredToolChatText)
	assert.Contains(t, rec.Body.String(), `"type":"response.completed"`)
	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1)
	assert.Equal(t, requiredToolServedModel, debits[0].RouterModel)
}

// requiredResponsesNonStreamHold bounds how long the staged non-streaming
// upstream waits for a client write before releasing its withheld tail.
// A buffered writer never writes during the hold, so this is the test's floor.
const requiredResponsesNonStreamHold = 2 * time.Second

// responsesWriteBoundary is the client's side of the wire for the
// non-streaming proof. chatClientBoundary only signals a needle match, which a
// buffered reply can never produce before the upstream ends, so this wrapper
// signals the first client write of any kind. The staged upstream uses that
// signal to release its withheld tail early only if the router has already put
// a byte on the client wire; a buffered writer never does, so the bounded hold
// expires instead. The wrapper also keeps the first write that landed while the
// upstream was still open, so the test can pin that there was none.
type responsesWriteBoundary struct {
	*chatClientBoundary
	upstreamDone *atomic.Bool
	wrote        chan struct{}
	once         sync.Once
	earlyMu      sync.Mutex
	earlySeen    bool
	firstEarly   string
}

func newResponsesWriteBoundary(upstreamDone *atomic.Bool) *responsesWriteBoundary {
	return &responsesWriteBoundary{
		chatClientBoundary: newChatClientBoundary("", upstreamDone),
		upstreamDone:       upstreamDone,
		wrote:              make(chan struct{}),
	}
}

func (w *responsesWriteBoundary) Write(p []byte) (int, error) {
	early := !w.upstreamDone.Load()
	n, err := w.chatClientBoundary.Write(p)
	if early {
		w.earlyMu.Lock()
		if !w.earlySeen {
			w.earlySeen = true
			w.firstEarly = string(p)
		}
		w.earlyMu.Unlock()
	}
	w.once.Do(func() { close(w.wrote) })
	return n, err
}

func (w *responsesWriteBoundary) firstEarlyWrite() string {
	w.earlyMu.Lock()
	defer w.earlyMu.Unlock()
	return w.firstEarly
}

// The one Responses pre-output hold that does exist is the non-streaming
// buffer: the whole reply is translated before any client byte. It still has no
// required-tool rescue hook, so the tool-less reply is delivered as-is.
//
// The upstream honors the request it receives. The router asks for
// "stream":false, so f.served answers with Content-Type application/json and a
// single Anthropic message body, never the SSE a streaming upstream would send.
// SSE is what makes the Responses writer emit lifecycle frames, so replying SSE
// here would pin a shape no conforming upstream can produce for this request.
//
// The staging is the same as the streaming proofs': the head of the message body
// is flushed, and the tail (stop_reason/usage) is withheld until the client
// records a write or the bounded hold expires. A buffered writer writes nothing
// during the hold, so the hold expires, no byte lands early, and the client
// receives one JSON response object. A writer that leaked a byte would release
// the hold early and fail this pin.
func TestProxyOpenAIResponses_RequiredToolChoice_NonStreamingReplyIsBufferedButNotRescued(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	var upstreamDone atomic.Bool
	boundary := newResponsesWriteBoundary(&upstreamDone)
	f.served = func(w http.ResponseWriter) {
		full := `{"id":"msg_1","type":"message","role":"assistant","model":"` + requiredToolServedModel +
			`","content":[{"type":"text","text":"` + requiredToolChatText + `"}],` +
			`"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":250}}`
		cut := strings.Index(full, `"stop_reason"`)
		require.Positive(t, cut)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, full[:cut])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.wrote:
		case <-time.After(requiredResponsesNonStreamHold):
		}
		_, _ = io.WriteString(w, full[cut:])
		upstreamDone.Store(true)
	}

	body := strings.Replace(requiredResponsesBody, `"stream":true`, `"stream":false`, 1)
	require.NoError(t, serveRequiredResponses(t, f, body, boundary))

	servedBody := f.bodyTo(requiredToolServedModel)
	require.NotNil(t, servedBody)
	assert.False(t, gjson.GetBytes(servedBody, "stream").Bool(),
		"the router asks the upstream for a non-streaming reply, and the fixture answers that request")
	assert.Zero(t, f.siblingCalls(), "the buffered non-streaming reply has no required-tool rescue hook either")
	assert.Positive(t, boundary.writeCount(), "the reply does reach the client")
	assert.Equal(t, int32(0), boundary.writesBeforeUpstreamDone(),
		"the whole reply is buffered before the first client byte")
	assert.Empty(t, boundary.firstEarlyWrite(), "no lifecycle frame reaches the client while the upstream is open")
	assert.False(t, strings.HasPrefix(boundary.bodyString(), "event:"), "the buffered reply is JSON, not SSE")
	assert.Contains(t, boundary.bodyString(), `"object":"response"`)
	assert.Contains(t, boundary.bodyString(), `"status":"completed"`)
	assert.Contains(t, boundary.bodyString(), requiredToolChatText)
	assert.NotContains(t, boundary.bodyString(), `"type":"function_call"`)
	assert.Contains(t, boundary.header.Get("Content-Type"), "application/json")
	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolServedModel, debits[0].RouterModel)
}

// The native Responses surface (OpenAI passthrough) streams straight through
// ingress.ResponsesTerminalObserver, which has no required-tool hold. A
// required-tool native Responses reply must hold tool-less text the same way
// Chat does and fail over when the required tool never appears.
const requiredNativeResponsesBody = `{"model":"gpt-5.6-luna","stream":true,
"tools":[{"type":"function","name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}],
"tool_choice":"required","input":"list the files in the repo"}`

func nativeResponsesSSEFrame(eventType, payload string) string {
	return "event: " + eventType + "\ndata: " + payload + "\n\n"
}

func nativeRequiredResponsesToollessHead(model string) []string {
	return []string{
		nativeResponsesSSEFrame("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress","model":"`+model+`"}}`),
		nativeResponsesSSEFrame("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`),
		nativeResponsesSSEFrame("response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":2,"delta":"`+requiredToolChatText+`"}`),
	}
}

func nativeRequiredResponsesToollessTail(model string) string {
	return nativeResponsesSSEFrame("response.completed", `{"type":"response.completed","sequence_number":3,"response":{"id":"resp_1","status":"completed","model":"`+model+`","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"`+requiredToolChatText+`"}]}]}}`)
}

func nativeRequiredResponsesToolFrames(model string) []string {
	return []string{
		nativeResponsesSSEFrame("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_2","status":"in_progress","model":"`+model+`"}}`),
		nativeResponsesSSEFrame("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"item":{"id":"fc_1","type":"function_call","status":"in_progress","name":"Bash","call_id":"call_native","arguments":""}}`),
		nativeResponsesSSEFrame("response.output_item.done", `{"type":"response.output_item.done","sequence_number":2,"item":{"id":"fc_1","type":"function_call","status":"completed","name":"Bash","call_id":"call_native","arguments":"{\"command\":\"ls\"}"}}`),
		nativeResponsesSSEFrame("response.completed", `{"type":"response.completed","sequence_number":3,"response":{"id":"resp_2","status":"completed","model":"`+model+`","output":[{"type":"function_call","id":"fc_1","status":"completed","name":"Bash","call_id":"call_native","arguments":"{\"command\":\"ls\"}"}]}}`),
	}
}

func TestProxyOpenAIResponses_RequiredToolChoice_NativeToollessTextIsWithheldAndRescued(t *testing.T) {
	const luna = "gpt-5.6-luna"
	const terra = "gpt-5.6-terra"
	var lunaHits, terraHits atomic.Int32
	var upstreamDone atomic.Bool
	boundary := newChatClientBoundary(requiredToolChatText, &upstreamDone)
	released := make(chan bool, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if model == terra {
			terraHits.Add(1)
			for _, frame := range nativeRequiredResponsesToolFrames(terra) {
				_, _ = io.WriteString(w, frame)
			}
			return
		}
		lunaHits.Add(1)
		for _, frame := range nativeRequiredResponsesToollessHead(luna) {
			_, _ = io.WriteString(w, frame)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.signal:
			released <- true
		case <-time.After(500 * time.Millisecond):
			released <- false
		}
		_, _ = io.WriteString(w, nativeRequiredResponsesToollessTail(luna))
		upstreamDone.Store(true)
	}))
	t.Cleanup(upstream.Close)

	decision := router.Decision{
		Provider: providers.ProviderOpenAI,
		Model:    luna,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:        "cluster-native",
			CandidateModels:    []string{luna, terra},
			CandidateProviders: map[string]string{luna: providers.ProviderOpenAI, terra: providers.ProviderOpenAI},
		},
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: openai.NewClient("test-openai-key", upstream.URL)}),
		nil, newFakePinStore(), false, providers.ProviderOpenAI, luna, newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenAI: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(""))
	req.Header.Set("X-App", "pi")
	require.NoError(t, svc.ProxyOpenAIResponses(requiredToolChatCtx(), []byte(requiredNativeResponsesBody), boundary, req))

	assert.False(t, <-released, "the native Responses required-tool hold withholds the tool-less text")
	assert.Equal(t, int32(1), lunaHits.Load(), "the tool-less reply is not retried on the same binding")
	assert.Equal(t, int32(1), terraHits.Load(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), `"type":"function_call"`)
	assert.Contains(t, boundary.bodyString(), `"call_id":"call_native"`)
	assert.Contains(t, boundary.bodyString(), `"type":"response.completed"`)
	debits := repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, terra, debits[0].RouterModel, "the settled turn is the sibling that served")
}

// A Responses client on an OpenAI-compatible Chat upstream takes the
// surfaceChat route with isResponses=true. The required-tool hold must sit on
// the upstream Chat stream before the Responses writer, so a tool-less reply is
// withheld and re-served on the sibling instead of reaching the client.
func requiredToolChatTextFrames(model string) []string {
	return []string{
		`data: {"id":"c1","object":"chat.completion.chunk","model":"` + model +
			`","choices":[{"index":0,"delta":{"role":"assistant","content":"` + requiredToolChatText + `"},"finish_reason":null}]}` + "\n\n",
		`data: {"id":"c1","object":"chat.completion.chunk","model":"` + model +
			`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n",
		"data: [DONE]\n\n",
	}
}

func TestProxyOpenAIResponses_RequiredToolChoice_ChatUpstreamToollessTextIsWithheldAndRescued(t *testing.T) {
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
		frames := requiredToolChatTextFrames(requiredToolSeedModel)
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

	body := strings.Replace(requiredResponsesBody, `"model":"claude-sonnet-5-6"`, `"model":"`+requiredToolSeedModel+`"`, 1)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(""))
	req.Header.Set("X-App", "pi")
	require.NoError(t, svc.ProxyOpenAIResponses(requiredToolChatCtx(), []byte(body), rec, req))

	mu.Lock()
	primaryCalls, siblingCalls := calls[requiredToolSeedModel], calls[requiredToolSeedSiblingModel]
	mu.Unlock()
	assert.Equal(t, 1, primaryCalls, "the tool-less reply is not retried on the same binding")
	assert.Equal(t, 1, siblingCalls, "the withheld reply is re-served on the sibling")
	assert.NotContains(t, rec.Body.String(), requiredToolChatText, "the tool-less text never reaches the client")
	assert.Contains(t, rec.Body.String(), `"type":"function_call"`)
	assert.Contains(t, rec.Body.String(), `"name":"Bash"`)
	assert.Contains(t, rec.Body.String(), `"type":"response.completed"`)
	debits := repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolSeedSiblingModel, debits[0].RouterModel, "the settled turn is the sibling that served")
}

const (
	requiredTranslatedResponsesPrimary = "gpt-5.6-luna"
	requiredTranslatedResponsesSibling = "gpt-5.6-terra"
)

const requiredTranslatedToolChatBody = `{"model":"auto","stream":true,"max_tokens":4096,"reasoning_effort":"medium",
"tools":[{"type":"function","function":{"name":"Bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
"tool_choice":"required",
"messages":[{"role":"user","content":"list the files in the repo"}]}`

// A Chat client promoted onto the OpenAI Responses API takes the
// surfaceResponsesTranslated route. Its required-tool hold must judge the
// upstream Responses stream before translation, so tool-less text is withheld
// and re-served on the sibling.
func TestProxyOpenAIChatCompletion_RequiredToolChoice_TranslatedResponsesToollessTextIsWithheldAndRescued(t *testing.T) {
	var primaryHits, siblingHits atomic.Int32
	var upstreamDone atomic.Bool
	boundary := newChatClientBoundary(requiredToolChatText, &upstreamDone)
	released := make(chan bool, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		model := gjson.GetBytes(body, "model").String()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if model == requiredTranslatedResponsesSibling {
			siblingHits.Add(1)
			for _, frame := range nativeRequiredResponsesToolFrames(requiredTranslatedResponsesSibling) {
				_, _ = io.WriteString(w, frame)
			}
			return
		}
		primaryHits.Add(1)
		for _, frame := range nativeRequiredResponsesToollessHead(requiredTranslatedResponsesPrimary) {
			_, _ = io.WriteString(w, frame)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-boundary.signal:
			released <- true
		case <-time.After(500 * time.Millisecond):
			released <- false
		}
		_, _ = io.WriteString(w, nativeRequiredResponsesToollessTail(requiredTranslatedResponsesPrimary))
		upstreamDone.Store(true)
	}))
	t.Cleanup(upstream.Close)

	decision := router.Decision{
		Provider: providers.ProviderOpenAI,
		Model:    requiredTranslatedResponsesPrimary,
		Metadata: &router.RoutingMetadata{
			PolicyGroup:        "cluster-native",
			CandidateModels:    []string{requiredTranslatedResponsesPrimary, requiredTranslatedResponsesSibling},
			CandidateProviders: map[string]string{requiredTranslatedResponsesPrimary: providers.ProviderOpenAI, requiredTranslatedResponsesSibling: providers.ProviderOpenAI},
		},
	}
	repo := &capturingBillingRepo{}
	svc := proxy.WithDeps(proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: decision},
		dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: openai.NewClient("test-openai-key", upstream.URL)}),
		nil, newFakePinStore(), false, providers.ProviderOpenAI, requiredTranslatedResponsesPrimary, newCaptureTelemetry()), hmm.ServingPorts()),
		proxy.Deps{Telemetry: proxy.TelemetryDeps{Billing: billing.NewService(repo)}}).
		WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenAI: {}}).
		WithRetrySleep(noRetrySleep).
		WithEarlyStopRedo(flags.EarlyStopRedoOn)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	require.NoError(t, svc.ProxyOpenAIChatCompletion(requiredToolChatCtx(), []byte(requiredTranslatedToolChatBody), boundary, req))

	assert.False(t, <-released, "the translated Responses hold withholds the tool-less text")
	assert.Equal(t, int32(1), primaryHits.Load(), "the tool-less reply is not retried on the same binding")
	assert.Equal(t, int32(1), siblingHits.Load(), "the withheld reply is re-served on the sibling")
	assert.NotContains(t, boundary.bodyString(), requiredToolChatText)
	assert.Contains(t, boundary.bodyString(), `"tool_calls"`)
	assert.Contains(t, boundary.bodyString(), `"name":"Bash"`)
	assert.Contains(t, boundary.bodyString(), `"finish_reason":"tool_calls"`)
	debits := repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredTranslatedResponsesSibling, debits[0].RouterModel, "the settled turn is the sibling that served")
}
