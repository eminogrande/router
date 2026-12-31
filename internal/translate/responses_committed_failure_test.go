package translate_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/translate"
)

func committedSSERecorder() *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	rec.WriteHeader(http.StatusOK)
	_, _ = rec.Write([]byte(": keepalive\n\n"))
	return rec
}

func assertOnlySSEFrames(t *testing.T, body string) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "event: ") || strings.HasPrefix(line, "data: ") || strings.HasPrefix(line, ": ") {
			continue
		}
		t.Fatalf("raw non-SSE line after the stream started: %q", line)
	}
}

// Once a prime has committed the Responses stream, an exhausted turn must end
// with response.created followed by response.failed, exactly once, and must not
// append a raw JSON error to the stream.
func TestResponsesWriter_FinalizeErrorOnCommittedStreamEmitsCreatedThenFailedOnce(t *testing.T) {
	for _, tc := range []struct {
		name        string
		passthrough bool
	}{
		{name: "translated"},
		{name: "native_passthrough", passthrough: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := committedSSERecorder()
			rw := translate.NewResponsesWriter(rec, "model")
			if tc.passthrough {
				rw.SetPassthrough()
			}
			rw.MarkInnerStreamCommitted()
			rw.SetUpstreamFailureMessage("All models are busy right now")

			require.NoError(t, rw.FinalizeError(errors.New("boom")))
			require.NoError(t, rw.FinalizeError(errors.New("boom")), "a second finalize must not repeat the terminal events")

			body := rec.Body.String()
			assert.Equal(t, 1, strings.Count(body, "event: response.created"))
			assert.Equal(t, 1, strings.Count(body, "event: response.failed"))
			assert.Less(t, strings.Index(body, "event: response.created"), strings.Index(body, "event: response.failed"))
			assert.Contains(t, body, "All models are busy right now")
			assertOnlySSEFrames(t, body)
		})
	}
}

// Without a committed stream the writer stays silent, so the caller keeps its
// regular JSON error path.
func TestResponsesWriter_FinalizeErrorWithoutCommittedStreamEmitsNothing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		passthrough bool
	}{
		{name: "translated"},
		{name: "native_passthrough", passthrough: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rw := translate.NewResponsesWriter(rec, "model")
			if tc.passthrough {
				rw.SetPassthrough()
			}
			rw.SetUpstreamFailureMessage("All models are busy right now")

			_ = rw.FinalizeError(errors.New("boom"))

			assert.Empty(t, rec.Body.String())
		})
	}
}
