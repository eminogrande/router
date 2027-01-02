package dispatch

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func responsesHoldFrame(event, payload string) string {
	return "event: " + event + "\ndata: " + payload + "\n\n"
}

// A native Responses stream that completes without the required tool call is
// withheld whole and fails as a retryable omission; a tool call item releases
// the withheld prefix to the client.
func TestResponsesRequiredToolHoldWithholdsUntilToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	_, err := io.WriteString(hold, responsesHoldFrame("response.created", `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`))
	require.NoError(t, err)
	_, err = io.WriteString(hold, responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"let me look"}`))
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String(), "tool-less text stays withheld")
	_, err = io.WriteString(hold, responsesHoldFrame("response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"Bash","arguments":""}}`))
	require.NoError(t, err)
	assert.Contains(t, rec.Body.String(), "let me look", "the withheld prefix is released once the tool call appears")
	_, err = io.WriteString(hold, responsesHoldFrame("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"Bash","arguments":"{}"}]}}`))
	require.NoError(t, err)
	assert.NoError(t, hold.Finalize(nil))
	assert.Contains(t, rec.Body.String(), "response.completed")
}

func TestResponsesRequiredToolHoldToollessCompletionFailsOmission(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	for _, frame := range []string{
		responsesHoldFrame("response.created", `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`),
		responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"no tool here"}`),
		responsesHoldFrame("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"no tool here"}]}]}}`),
	} {
		_, err := io.WriteString(hold, frame)
		require.NoError(t, err)
	}
	assert.Empty(t, rec.Body.String())
	err := hold.Finalize(nil)
	require.ErrorIs(t, err, ErrRequiredToolOmitted)
	assert.Empty(t, rec.Body.String())
}

// Past the withhold cap the hold fails bounded and retryable and never flushes
// the unvalidated text, even when a tool call arrives after the overflow.
func TestResponsesRequiredToolHoldOverflowFailsBounded(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	_, err := io.WriteString(hold, responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", streamOutputGateCap+1)+`"}`))
	require.NoError(t, err)
	_, err = io.WriteString(hold, responsesHoldFrame("response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"Bash"}}`))
	require.NoError(t, err)
	assert.Empty(t, rec.Body.String())
	err = hold.Finalize(nil)
	require.ErrorIs(t, err, ErrRequiredToolOmitted)
	assert.Empty(t, rec.Body.String())
}

// An upstream failure event is not a required-tool omission: it passes through
// so the existing failure handling and the rescue walk see it unchanged.
func TestResponsesRequiredToolHoldPassesUpstreamFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	_, err := io.WriteString(hold, responsesHoldFrame("response.failed", `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_error","message":"upstream down"}}}`))
	require.NoError(t, err)
	assert.Contains(t, rec.Body.String(), "response.failed")
	assert.NoError(t, hold.Finalize(nil))
}

func writeInChunks(t *testing.T, w io.Writer, frame string) {
	t.Helper()
	for len(frame) > 0 {
		n := min(len(frame), 4096)
		_, err := w.Write([]byte(frame[:n]))
		require.NoError(t, err)
		frame = frame[n:]
	}
}

func requiredToolHoldToolCallFrame() string {
	return responsesHoldFrame("response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"Bash","arguments":""}}`)
}

// #578: once the tool call released the hold the turn is served. A later frame
// larger than the withhold cap, delivered the way httputil.StreamBody reads
// the upstream, must reach the client and must not fail the served turn as a
// hold overflow.
func TestResponsesRequiredToolHoldReleasedStreamPassesOversizedFrame(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	_, err := io.WriteString(hold, requiredToolHoldToolCallFrame())
	require.NoError(t, err)
	require.Contains(t, rec.Body.String(), "function_call")

	oversized := responsesHoldFrame("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"Bash","arguments":"`+strings.Repeat("x", 2*streamOutputGateCap)+`"}]}}`)
	require.Greater(t, len(oversized), streamOutputGateCap)
	writeInChunks(t, hold, oversized)

	require.NoError(t, hold.Finalize(nil), "a served turn is never failed as a hold overflow")
	assert.Equal(t, requiredToolHoldToolCallFrame()+oversized, rec.Body.String())
}

// #578: a 2 MiB reasoning delta followed by a tool call must reach the client.
// The hold stays bounded, releases what it held once the reasoning phase
// outgrows the cap, and passes the rest of the stream through.
func TestResponsesRequiredToolHoldReasoningPastCapReleasesLaterToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	reasoning := responsesHoldFrame("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"`+strings.Repeat("r", 2*streamOutputGateCap)+`"}`)
	require.Greater(t, len(reasoning), streamOutputGateCap)
	writeInChunks(t, hold, reasoning)
	require.LessOrEqual(t, hold.withheld.Len(), 2*streamOutputGateCap, "the hold stays bounded")

	writeInChunks(t, hold, requiredToolHoldToolCallFrame())

	assert.Contains(t, rec.Body.String(), "response.reasoning_summary_text.delta")
	assert.Contains(t, rec.Body.String(), "function_call")
	assert.NoError(t, hold.Finalize(nil))
}

// The same outcome when the reasoning phase arrives as many ordinary frames.
func TestResponsesRequiredToolHoldReasoningFramesPastCapReleaseLaterToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	for range 64 {
		_, err := io.WriteString(hold, responsesHoldFrame("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"`+strings.Repeat("r", 20*1024)+`"}`))
		require.NoError(t, err)
	}
	_, err := io.WriteString(hold, requiredToolHoldToolCallFrame())
	require.NoError(t, err)

	assert.Contains(t, rec.Body.String(), "response.reasoning_summary_text.delta")
	assert.Contains(t, rec.Body.String(), "function_call")
	assert.NoError(t, hold.Finalize(nil))
}

// A reasoning phase past the cap ends the hold, so a tool-less tail is served
// instead of turning a servable reply into an error.
func TestResponsesRequiredToolHoldReasoningPastCapServesToollessTail(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	writeInChunks(t, hold, responsesHoldFrame("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"`+strings.Repeat("r", 2*streamOutputGateCap)+`"}`))
	tail := responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"no tool here"}`) +
		responsesHoldFrame("response.completed", `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"no tool here"}]}]}}`)
	_, err := io.WriteString(hold, tail)
	require.NoError(t, err)

	assert.Contains(t, rec.Body.String(), "no tool here")
	assert.NoError(t, hold.Finalize(nil))
}

// Answer content past the cap still fails closed, chunked or not: the held
// output is genuinely held, so the turn stays a bounded, retryable omission
// and a late tool call cannot release it.
func TestResponsesRequiredToolHoldChunkedOutputPastCapFailsBounded(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	writeInChunks(t, hold, responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", 2*streamOutputGateCap)+`"}`))
	_, err := io.WriteString(hold, requiredToolHoldToolCallFrame())
	require.NoError(t, err)

	assert.Empty(t, rec.Body.String())
	require.ErrorIs(t, hold.Finalize(nil), ErrRequiredToolHoldOverflow)
	assert.Empty(t, rec.Body.String())
}

// After release only qualifying output or reasoning events feed the stall
// watchdog. A keep-alive comment must not, or a silent upstream is never cut.
func TestResponsesRequiredToolHoldReleasedPingDoesNotMarkProgress(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	var output, reasoning int
	require.True(t, hold.ArmOutputProgress(func() { output++ }))
	require.True(t, hold.ArmReasoningProgress(func() { reasoning++ }))
	_, err := io.WriteString(hold, requiredToolHoldToolCallFrame())
	require.NoError(t, err)
	require.Equal(t, 1, output, "the releasing tool call marks output progress")
	output = 0

	for range 8 {
		_, err = io.WriteString(hold, ": ping\n\n")
		require.NoError(t, err)
	}
	assert.Zero(t, output, "a keep-alive comment is not output progress")
	assert.Zero(t, reasoning, "a keep-alive comment is not reasoning progress")
	assert.Equal(t, requiredToolHoldToolCallFrame()+strings.Repeat(": ping\n\n", 8), rec.Body.String())

	_, err = io.WriteString(hold, responsesHoldFrame("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","delta":"thinking"}`))
	require.NoError(t, err)
	assert.Equal(t, 1, reasoning, "a later reasoning event still marks")
	_, err = io.WriteString(hold, responsesHoldFrame("response.output_item.done", `{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"Bash","arguments":"{}"}}`))
	require.NoError(t, err)
	assert.Equal(t, 1, output, "a later output event still marks")
	require.NoError(t, hold.Finalize(nil))
}

// The overflow is sticky and bounded: once the hold overflowed, later writes
// append nothing and a later tool call cannot release truncated output.
func TestResponsesRequiredToolHoldOverflowStaysStickyAndBounded(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	oversized := responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", 2*streamOutputGateCap)+`"}`)
	writeInChunks(t, hold, oversized)
	require.True(t, hold.overflowed)
	require.Zero(t, hold.withheld.Len())
	require.Zero(t, hold.buf.Len())

	for range 2 {
		writeInChunks(t, hold, oversized)
		assert.Zero(t, hold.withheld.Len(), "a write after overflow must not be withheld")
		assert.Zero(t, hold.buf.Len(), "a write after overflow must not be carried")
	}
	writeInChunks(t, hold, requiredToolHoldToolCallFrame())
	assert.Empty(t, rec.Body.String(), "a tool call after overflow cannot release truncated output")
	require.ErrorIs(t, hold.Finalize(nil), ErrRequiredToolHoldOverflow)
	assert.Empty(t, rec.Body.String())
}

// A tool call that itself crosses the withhold cap releases the hold when the
// answer prefix before it fit, the way the Chat observer does.
func TestResponsesRequiredToolHoldCapCrossingToolCallReleases(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := NewResponsesRequiredToolHold(rec)
	prefix := responsesHoldFrame("response.output_text.delta", `{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", streamOutputGateCap-256)+`"}`)
	writeInChunks(t, hold, prefix)
	require.False(t, hold.overflowed)
	require.LessOrEqual(t, hold.heldOutput(), streamOutputGateCap, "the prefix fits the cap")

	call := requiredToolHoldToolCallFrame()
	require.Greater(t, hold.heldOutput()+len(call), streamOutputGateCap, "the tool call crosses the cap")
	_, err := io.WriteString(hold, call)
	require.NoError(t, err)
	assert.False(t, hold.overflowed)
	assert.Equal(t, prefix+call, rec.Body.String(), "the cap-crossing tool call reaches the client")
	require.NoError(t, hold.Finalize(nil))
}
