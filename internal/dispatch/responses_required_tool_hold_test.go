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
