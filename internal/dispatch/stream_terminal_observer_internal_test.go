package dispatch

import (
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamTerminalObserver(t *testing.T) {
	const (
		anthropicStart = "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
		anthropicDelta = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n"
		anthropicStop  = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		anthropicEmpty = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"content\":[]}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		chatDelta      = `data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}` + "\n\n"
		chatFinish     = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"

		chatSecondChoiceDelta  = `data: {"choices":[{"index":1,"delta":{"content":"b"},"finish_reason":null}]}` + "\n\n"
		chatSecondChoiceFinish = `data: {"choices":[{"index":1,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	)
	cases := []struct {
		name     string
		protocol NativeStreamProtocol
		body     string
		want     error
		withheld bool
		// acceptTail completes a final frame that lacks its blank-line delimiter.
		appendsDelimiter bool
	}{
		{name: "anthropic complete", protocol: NativeStreamAnthropic, body: anthropicStart + anthropicDelta + anthropicStop},
		{name: "anthropic complete with payload type only", protocol: NativeStreamAnthropic, body: anthropicStart + strings.TrimPrefix(anthropicStop, "event: message_stop\n")},
		{name: "anthropic final frame without trailing blank line", protocol: NativeStreamAnthropic, body: anthropicStart + strings.TrimSuffix(anthropicStop, "\n\n"), appendsDelimiter: true},
		{name: "anthropic cut", protocol: NativeStreamAnthropic, body: anthropicStart + anthropicDelta, want: translate.ErrStreamIncomplete},
		{name: "anthropic never started", protocol: NativeStreamAnthropic, body: "event: ping\ndata: {\"type\":\"ping\"}\n\n", want: translate.ErrStreamEmpty},
		{name: "anthropic empty body", protocol: NativeStreamAnthropic, want: translate.ErrStreamEmpty},
		{name: "anthropic upstream error event", protocol: NativeStreamAnthropic, body: anthropicStart + "event: error\ndata: {\"type\":\"error\"}\n\n"},
		{name: "anthropic complete empty answer", protocol: NativeStreamAnthropic, body: anthropicEmpty, want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "unframed json body", protocol: NativeStreamAnthropic, body: `{"type":"message","content":[]}`, want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "nonstream empty answer", protocol: NativeNonStreamAnthropic, body: `{"type":"message","content":[]}`, want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "nonstream answer", protocol: NativeNonStreamAnthropic, body: `{"type":"message","content":[{"type":"text","text":"ok"}]}`},
		{name: "nonstream unrecognized body", protocol: NativeNonStreamAnthropic, body: `{"id":"msg_1"}`},
		{name: "anthropic keepalives only", protocol: NativeStreamAnthropic, body: ": keepalive\n\n: keepalive\n\n", want: translate.ErrStreamEmpty},
		{name: "anthropic truncated final frame", protocol: NativeStreamAnthropic, body: anthropicStart + "event: message_stop\ndata: {\"type\":\"mess", want: translate.ErrStreamIncomplete},
		{name: "anthropic malformed stop with delimiter", protocol: NativeStreamAnthropic, body: anthropicStart + anthropicDelta + "event: message_stop\ndata: {\"type\":\"mess\n\n", want: translate.ErrStreamIncomplete},
		{name: "anthropic stop missing payload type", protocol: NativeStreamAnthropic, body: anthropicStart + "event: message_stop\ndata: {}\n\n", want: translate.ErrStreamIncomplete},
		{name: "anthropic stop with null payload", protocol: NativeStreamAnthropic, body: anthropicStart + "event: message_stop\ndata: null\n\n", want: translate.ErrStreamIncomplete},
		{name: "anthropic stop with mismatched payload type", protocol: NativeStreamAnthropic, body: anthropicStart + "event: message_stop\ndata: {\"type\":\"error\"}\n\n", want: translate.ErrStreamIncomplete},
		{name: "anthropic error with mismatched payload type", protocol: NativeStreamAnthropic, body: anthropicStart + "event: error\ndata: {\"type\":\"message_stop\"}\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat finish reason", protocol: NativeStreamOpenAIChat, body: chatDelta + chatFinish},
		{name: "chat done sentinel", protocol: NativeStreamOpenAIChat, body: chatDelta + "data: [DONE]\n\n"},
		{name: "chat done after keepalive only", protocol: NativeStreamOpenAIChat, body: ": ping\n\ndata: [DONE]\n\n", want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "chat blank text parts", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"delta":{"content":[{"type":"text","text":" \t"}]},"finish_reason":"stop"}]}` + "\n\n", want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "chat tool call", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"delta":{"content":" ","tool_calls":[{"function":{"name":"lookup"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"},
		{name: "chat refusal", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"delta":{"content":" ","refusal":"declined"},"finish_reason":"stop"}]}` + "\n\n"},
		{name: "chat error before done", protocol: NativeStreamOpenAIChat, body: `data: {"error":{"code":400}}` + "\n\ndata: [DONE]\n\n"},
		{name: "chat cut", protocol: NativeStreamOpenAIChat, body: chatDelta, want: translate.ErrStreamIncomplete},
		{name: "chat error object", protocol: NativeStreamOpenAIChat, body: chatDelta + `data: {"error":{"message":"overloaded"}}` + "\n\n"},
		{name: "chat complete empty answer", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n", want: providers.ErrUpstreamEmptyCompletion, withheld: true},
		{name: "chat error object after content", protocol: NativeStreamOpenAIChat, body: chatDelta + `data: {"error":{"message":"overloaded"}}` + "\n\n"},
		{name: "chat malformed finish reason with delimiter", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat malformed error with delimiter", protocol: NativeStreamOpenAIChat, body: `data: {"error":{"message":"overloaded"` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat non-string finish reason", protocol: NativeStreamOpenAIChat, body: `data: {"choices":[{"index":0,"delta":{},"finish_reason":true}]}` + "\n\n", want: translate.ErrStreamIncomplete, withheld: true},
		{name: "chat non-array choices object", protocol: NativeStreamOpenAIChat, body: `data: {"choices":{"0":{"index":0,"finish_reason":"stop"}}}` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat choices array with non-object element", protocol: NativeStreamOpenAIChat, body: chatDelta + `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"},null]}` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat false error field is not an end", protocol: NativeStreamOpenAIChat, body: `data: {"error":false}` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat empty string error field is not an end", protocol: NativeStreamOpenAIChat, body: `data: {"error":""}` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat string error", protocol: NativeStreamOpenAIChat, body: `data: {"error":"overloaded"}` + "\n\n"},
		{name: "chat empty body", protocol: NativeStreamOpenAIChat, want: translate.ErrStreamEmpty},
		{name: "chat null error field is not an end", protocol: NativeStreamOpenAIChat, body: `data: {"error":null,"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}` + "\n\n", want: translate.ErrStreamIncomplete},
		{name: "chat keepalives only", protocol: NativeStreamOpenAIChat, body: ": OPENROUTER PROCESSING\n\n", want: translate.ErrStreamEmpty},
		{name: "chat second choice still generating", protocol: NativeStreamOpenAIChat, body: chatDelta + chatSecondChoiceDelta + chatFinish, want: translate.ErrStreamIncomplete},
		{name: "chat every choice finished", protocol: NativeStreamOpenAIChat, body: chatDelta + chatSecondChoiceDelta + chatFinish + chatSecondChoiceFinish},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			o := NewStreamTerminalObserver(rec, tc.protocol)
			// One byte per write: frames arrive split across reads upstream.
			for i := range len(tc.body) {
				_, err := o.Write([]byte{tc.body[i]})
				require.NoError(t, err)
			}
			err := o.Finalize()
			if tc.want == nil {
				require.NoError(t, err)
				wantBody := tc.body
				if tc.appendsDelimiter {
					wantBody += "\n\n"
				}
				assert.Equal(t, wantBody, rec.Body.String(), "the observer tees bytes unchanged")
				first := rec.Body.String()
				require.NoError(t, o.Finalize())
				assert.Equal(t, first, rec.Body.String())
				return
			}
			require.ErrorIs(t, err, tc.want)
			if tc.withheld {
				assert.Empty(t, rec.Body.String(), "no usable output keeps the stream withheld so the caller can fail over")
				return
			}
			assert.Equal(t, tc.body, rec.Body.String(), "an incomplete stream must not gain a delimiter")
		})
	}
}

func TestStreamTerminalObserverChatEmptyTailDoesNotCommit(t *testing.T) {
	rec := httptest.NewRecorder()
	prelude := NewPreludeBuffer(rec)
	prelude.Seal()
	observer := NewStreamTerminalObserver(prelude, NativeStreamOpenAIChat)
	_, err := io.WriteString(observer, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	require.NoError(t, err)
	require.ErrorIs(t, observer.Finalize(), providers.ErrUpstreamEmptyCompletion)
	assert.False(t, prelude.Committed())
	assert.Empty(t, rec.Body.String())
}

func TestStreamTerminalObserverChatReasoningProgress(t *testing.T) {
	rec := httptest.NewRecorder()
	marker := translate.NewOpenAIRoutingMarkerWriter(rec, "", "")
	marker.Streaming = true
	observer := NewStreamTerminalObserver(marker, NativeStreamOpenAIChat)
	var output, reasoning int
	require.True(t, observer.ArmOutputProgress(func() { output++ }))
	require.True(t, observer.ArmReasoningProgress(func() { reasoning++ }))
	for _, field := range []string{"reasoning_content", "reasoning"} {
		_, err := io.WriteString(observer, `data: {"choices":[{"delta":{"`+field+`":"thinking"}}]}`+"\n\n: ping\n\n")
		require.NoError(t, err)
		observer.Flush()
	}
	assert.Equal(t, 2, reasoning)
	assert.Zero(t, output)
	assert.Empty(t, rec.Body.String())
	_, err := io.WriteString(observer, `data: {"choices":[{"delta":{},"finish_reason":"length"}]}`+"\n\ndata: [DONE]\n\n")
	require.NoError(t, err)
	require.ErrorIs(t, observer.Finalize(), providers.ErrUpstreamEmptyCompletion)
	assert.Empty(t, rec.Body.String())
}

func TestStreamTerminalObserverChatRequiredToolKeepsReasoningProgress(t *testing.T) {
	rec := httptest.NewRecorder()
	marker := translate.NewOpenAIRoutingMarkerWriter(rec, "", "")
	marker.Streaming = true
	observer := NewStreamTerminalObserver(marker, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	var reasoning int
	require.True(t, observer.ArmReasoningProgress(func() { reasoning++ }))
	_, err := io.WriteString(observer, `data: {"choices":[{"delta":{"reasoning_content":"thinking"}}]}`+"\n\n")
	require.NoError(t, err)
	_, err = io.WriteString(observer, `data: {"choices":[{"delta":{"content":" Listing them."}}]}`+"\n\n")
	require.NoError(t, err)
	observer.Flush()
	assert.Equal(t, 1, reasoning, "a required-tool stream still reports reasoning progress to the output watchdog")
	assert.Empty(t, rec.Body.String(), "reasoning and text never release a required-tool stream")
	_, err = io.WriteString(observer, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{"}}]}}]}`+"\n\n")
	require.NoError(t, err)
	assert.Contains(t, rec.Body.String(), `"tool_calls"`, "the tool call releases the withheld stream")
}

func TestStreamTerminalObserverChatReasoningPastCap(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	thinking := `data: {"choices":[{"delta":{"reasoning_content":"` + strings.Repeat("x", streamOutputGateCap) + `"}}]}` + "\n\n"
	_, err := io.WriteString(observer, thinking)
	require.NoError(t, err)
	require.Equal(t, thinking, rec.Body.String())
	_, err = io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)
	require.NoError(t, observer.Finalize())
	assert.Equal(t, thinking+"data: [DONE]\n\n", rec.Body.String())
}

func TestStreamTerminalObserverChatPreservesIndentation(t *testing.T) {
	const indent = `data: {"choices":[{"delta":{"content":"  \t"}}]}` + "\n\n"
	const answer = `data: {"choices":[{"delta":{"content":"return 1"},"finish_reason":"stop"}]}`
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	_, err := io.WriteString(observer, indent)
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String())
	_, err = io.WriteString(observer, answer)
	require.NoError(t, err)
	require.NoError(t, observer.Finalize())
	assert.Equal(t, indent+answer+"\n\n", rec.Body.String())
}

// An oversized frame is dropped rather than retained, and the observer
// resyncs on the next delimiter.
func TestStreamTerminalObserverBoundsPartialFrame(t *testing.T) {
	o := NewStreamTerminalObserver(httptest.NewRecorder(), NativeStreamAnthropic)
	_, err := o.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: content_block_delta\ndata: " + strings.Repeat("x", streamCutCarryCap+1)))
	require.NoError(t, err)
	assert.LessOrEqual(t, o.buf.Len(), streamCutCarryCap)

	_, err = o.Write([]byte("\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	require.NoError(t, err)
	assert.NoError(t, o.Finalize())
}

type streamTailWriteRecorder struct {
	*httptest.ResponseRecorder
	fail bool
	err  error
}

func (r *streamTailWriteRecorder) Write(p []byte) (int, error) {
	if r.fail {
		return 0, r.err
	}
	return r.ResponseRecorder.Write(p)
}

func TestStreamTerminalObserverPropagatesTailWriteFailure(t *testing.T) {
	disconnected := errors.New("simulated downstream write failure")
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"write error", disconnected, disconnected},
		{"short write", nil, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &streamTailWriteRecorder{ResponseRecorder: httptest.NewRecorder(), err: tc.err}
			observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
			const released = `data: {"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}` + "\n\n"
			_, err := observer.Write([]byte(released))
			require.NoError(t, err)
			_, err = observer.Write([]byte("data: [DONE]"))
			require.NoError(t, err)
			rec.fail = true
			require.ErrorIs(t, observer.Finalize(), tc.want)
			rec.fail = false
			streamErr, deliveryErr := observer.FinalizeWithDeliveryOutcome()
			require.NoError(t, streamErr)
			require.ErrorIs(t, deliveryErr, tc.want)
			require.ErrorIs(t, observer.Finalize(), tc.want)
			require.Equal(t, released+"data: [DONE]", rec.Body.String())
			require.False(t, rec.Flushed)
		})
	}
}

// A required-tool stream must never flush unvalidated tool-less text to the
// client, not even when the withheld reply outgrows the withhold cap. Past the
// cap the turn fails as a bounded, retryable omission so rescue replaces it.
func TestStreamTerminalObserverRequiredToolTextPastCapFailsBounded(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	oversized := `data: {"choices":[{"delta":{"content":"` + strings.Repeat("x", streamOutputGateCap+1) + `"}}]}` + "\n\n"
	_, err := io.WriteString(observer, oversized)
	require.NoError(t, err)
	observer.Flush()
	_, err = io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "the withhold cap must not flush unvalidated tool-less text")
	err = observer.Finalize()
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRequiredToolOmitted)
	require.True(t, providers.IsRetryable(err), "the bounded overflow error must stay retryable for rescue")
	assert.Empty(t, rec.Body.String())
}

// Once the withheld reply overflowed the cap, the buffered stream is
// incomplete, so a tool call that arrives afterwards must not release a
// truncated buffer to the client. The turn still fails bounded and retryable.
func TestStreamTerminalObserverRequiredToolOverflowNeverReleasesTruncatedBuffer(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	oversized := `data: {"choices":[{"delta":{"content":"` + strings.Repeat("y", streamOutputGateCap+1) + `"}}]}` + "\n\n"
	_, err := io.WriteString(observer, oversized)
	require.NoError(t, err)
	tool := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"
	_, err = io.WriteString(observer, tool)
	require.NoError(t, err)
	_, err = io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "a truncated withheld buffer is never flushed, even after a late tool call")
	err = observer.Finalize()
	require.ErrorIs(t, err, ErrRequiredToolOmitted)
	require.True(t, providers.IsRetryable(err))
	assert.Empty(t, rec.Body.String())
}

// Once the required-tool hold overflowed, later writes must not grow the
// withheld buffer again: the buffer stays bounded and the overflow stays
// sticky, so a late tool call still cannot release a truncated stream.
func TestStreamTerminalObserverRequiredToolOverflowStopsRetainingBytes(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	_, err := io.WriteString(observer, `data: {"choices":[{"delta":{"content":"`+strings.Repeat("x", streamOutputGateCap+1)+`"}}]}`+"\n\n")
	require.NoError(t, err)
	require.True(t, observer.holdOverflow)
	for range 3 {
		_, err = io.WriteString(observer, `data: {"choices":[{"delta":{"content":"`+strings.Repeat("y", streamOutputGateCap)+`"}}]}`+"\n\n")
		require.NoError(t, err)
		assert.LessOrEqual(t, observer.withheld.Len(), streamOutputGateCap, "the withheld buffer stays bounded after overflow")
	}
	_, err = io.WriteString(observer, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "a late tool call cannot release a truncated stream")
	err = observer.Finalize()
	require.ErrorIs(t, err, ErrRequiredToolOmitted)
	require.True(t, providers.IsRetryable(err))
	assert.Empty(t, rec.Body.String())
}

func writeObserverChunks(t *testing.T, w io.Writer, frame string) {
	t.Helper()
	for len(frame) > 0 {
		n := min(len(frame), 4096)
		_, err := w.Write([]byte(frame[:n]))
		require.NoError(t, err)
		frame = frame[n:]
	}
}

const requiredToolObserverToolCallFrame = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"

// #578: a 2 MiB reasoning_content chunk followed by a tool call must reach the
// client. The hold stays bounded, releases what it buffered once the reasoning
// phase outgrows the cap, and passes the rest of the reply through.
func TestStreamTerminalObserverRequiredToolReasoningPastCapReleasesLaterToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	reasoning := `data: {"choices":[{"delta":{"reasoning_content":"` + strings.Repeat("r", 2*streamOutputGateCap) + `"}}]}` + "\n\n"
	writeObserverChunks(t, observer, reasoning)
	require.LessOrEqual(t, observer.withheld.Len(), 2*streamOutputGateCap, "the hold stays bounded")

	writeObserverChunks(t, observer, requiredToolObserverToolCallFrame)
	_, err := io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)

	assert.Contains(t, rec.Body.String(), "reasoning_content")
	assert.Contains(t, rec.Body.String(), "tool_calls")
	assert.NoError(t, observer.Finalize())
}

// The same outcome when the reasoning phase arrives as many ordinary frames.
func TestStreamTerminalObserverRequiredToolReasoningFramesPastCapReleaseLaterToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	for range 64 {
		_, err := io.WriteString(observer, `data: {"choices":[{"delta":{"reasoning_content":"`+strings.Repeat("r", 20*1024)+`"}}]}`+"\n\n")
		require.NoError(t, err)
	}
	_, err := io.WriteString(observer, requiredToolObserverToolCallFrame)
	require.NoError(t, err)
	_, err = io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)

	assert.Contains(t, rec.Body.String(), "reasoning_content")
	assert.Contains(t, rec.Body.String(), "tool_calls")
	assert.NoError(t, observer.Finalize())
}

// Answer content past the cap still fails closed, chunked or not, so a late
// tool call cannot release a truncated withheld buffer.
func TestStreamTerminalObserverRequiredToolChunkedTextPastCapFailsBounded(t *testing.T) {
	rec := httptest.NewRecorder()
	observer := NewStreamTerminalObserver(rec, NativeStreamOpenAIChat)
	observer.RequireToolCall()
	writeObserverChunks(t, observer, `data: {"choices":[{"delta":{"content":"`+strings.Repeat("x", 2*streamOutputGateCap)+`"}}]}`+"\n\n")
	_, err := io.WriteString(observer, requiredToolObserverToolCallFrame)
	require.NoError(t, err)
	_, err = io.WriteString(observer, "data: [DONE]\n\n")
	require.NoError(t, err)

	assert.Empty(t, rec.Body.String())
	require.ErrorIs(t, observer.Finalize(), ErrRequiredToolHoldOverflow)
	assert.Empty(t, rec.Body.String())
}
