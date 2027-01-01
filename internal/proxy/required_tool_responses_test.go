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

	"weave-os/router/internal/requestcontext"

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

// The same fixture, the same flag, the same candidates: Messages re-serves the
// tool-less reply on the sibling, Responses delivers it. The difference is the
// surface's hold seam, not the routing inputs.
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
	assert.Equal(t, 1, f.siblingCalls(), "Responses never re-serves the tool-less reply")
	assert.Contains(t, respRec.Body.String(), requiredToolChatText, "the client gets the tool-less text")
	assert.Contains(t, respRec.Body.String(), `"type":"response.completed"`)
	assert.NotContains(t, respRec.Body.String(), `"type":"function_call"`)

	servedBody := f.bodyTo(requiredToolServedModel)
	require.NotNil(t, servedBody)
	assert.Equal(t, "auto", gjson.GetBytes(servedBody, "tool_choice.type").String(),
		"the Responses turn downgrades the forced choice on the auto-only candidate, exactly as Messages does")
	assert.Len(t, gjson.GetBytes(servedBody, "tools").Array(), 1)

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 2, "one served turn per surface, each settled once")
	assert.Equal(t, requiredToolSiblingModel, debits[0].RouterModel)
	assert.Equal(t, requiredToolServedModel, debits[1].RouterModel)
}

// The proof: the client holds the tool-less content while the upstream has not
// written its terminal frame yet. There is no pre-output hold on the streaming
// Responses path, so a terminal-time rescue could only replay visible output.
func TestProxyOpenAIResponses_RequiredToolChoice_ToollessTextReachesClientBeforeTerminal(t *testing.T) {
	f := newRequiredToolChatFixture(t)
	var terminalWritten, upstreamDone atomic.Bool
	boundary := newChatClientBoundary(requiredToolChatText, &terminalWritten, &upstreamDone)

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
		case <-time.After(5 * time.Second):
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

	assert.True(t, <-released, "the client received the tool-less content before the upstream terminal frame existed")
	snapshot, beforeTerminal := boundary.firstTextSnapshot()
	assert.True(t, beforeTerminal, "the tool-less text was on the client wire before the upstream wrote its terminal")
	assert.Contains(t, snapshot, requiredToolChatText)
	assert.NotContains(t, snapshot, `"type":"response.completed"`, "the terminal frame was not on the wire yet")
	assert.NotContains(t, snapshot, `"type":"function_call"`)
	assert.Zero(t, f.siblingCalls(), "no rescue runs on a committed Responses stream")
	assert.Contains(t, boundary.bodyString(), `"type":"response.completed"`, "the turn still completes normally")

	debits := f.repo.recordedDebits()
	require.Len(t, debits, 1, "one served turn settles exactly once")
	assert.Equal(t, requiredToolServedModel, debits[0].RouterModel)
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
		chatClientBoundary: newChatClientBoundary("", nil, upstreamDone),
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
