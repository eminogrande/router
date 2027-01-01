package dispatch_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/dispatch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression: httputil.StreamBody reads the upstream in 4 KiB chunks, so a
// single SSE frame larger than the carry cap arrives split across many
// writes. The hold must not drop that frame and must not fail open: a
// >64 KiB response.completed delivered in 4 KiB chunks ends the stream
// without a tool call and fails as a required-tool omission rather than
// succeeding with an empty client body.
func TestResponsesRequiredToolHoldLargeTerminalFrameInChunksFailsOmission(t *testing.T) {
	rec := httptest.NewRecorder()
	hold := dispatch.NewResponsesRequiredToolHold(rec)
	frame := "event: response.completed\ndata: " + `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("x", 96*1024) + `"}]}]}}` + "\n\n"
	require.Greater(t, len(frame), 64*1024)
	for len(frame) > 0 {
		n := min(len(frame), 4096)
		_, err := hold.Write([]byte(frame[:n]))
		require.NoError(t, err)
		frame = frame[n:]
	}
	err := hold.Finalize(nil)
	require.ErrorIs(t, err, dispatch.ErrRequiredToolOmitted)
	assert.Empty(t, rec.Body.String())
}
