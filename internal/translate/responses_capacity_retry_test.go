package translate_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"
)

// A primed Responses stream cannot change HTTP headers, so the bounded retry
// hint for a safe capacity refusal has to travel in the terminal error.
func TestResponsesWriter_UpstreamFailureCarriesBoundedRetryHint(t *testing.T) {
	for _, tc := range []struct {
		name         string
		code         string
		retryAfter   int
		wantInOutput string
	}{
		{name: "safe capacity carries the hint", code: "capacity_exhausted", retryAfter: 10, wantInOutput: "10"},
		{name: "ambiguous outcome carries no hint", code: "upstream_outcome_unknown", retryAfter: 0, wantInOutput: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			w := translate.NewResponsesWriter(rec, "gpt-5.6-luna")
			require.NoError(t, w.Prelude(true))
			w.SetUpstreamFailure(tc.code, "capacity message", tc.retryAfter)
			require.NoError(t, w.FinalizeError(&providers.UpstreamStatusError{Status: http.StatusServiceUnavailable}))

			out := rec.Body.String()
			require.Contains(t, out, "event: response.failed", "output: %s", out)
			failed := lastResponsesEventData(t, out, "response.failed")
			assert.Equal(t, tc.code, gjson.Get(failed, "response.error.code").String())
			assert.Equal(t, tc.wantInOutput, gjson.Get(failed, "response.error.retry_after").String(), "event: %s", failed)
		})
	}
}

// An unclassified failure keeps the historical terminal shape: no code, no
// retry hint.
func TestResponsesWriter_UpstreamFailureWithoutCapacityCodeStaysUnchanged(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "gpt-5.6-luna")
	require.NoError(t, w.Prelude(true))
	w.SetUpstreamFailureMessage("All models are busy right now — please retry in a moment.")
	require.NoError(t, w.FinalizeError(&providers.UpstreamStatusError{Status: http.StatusServiceUnavailable}))

	failed := lastResponsesEventData(t, rec.Body.String(), "response.failed")
	assert.Equal(t, "upstream_error", gjson.Get(failed, "response.error.code").String())
	assert.False(t, gjson.Get(failed, "response.error.retry_after").Exists())
}

func lastResponsesEventData(t *testing.T, body, event string) string {
	t.Helper()
	marker := "event: " + event + "\ndata: "
	i := strings.LastIndex(body, marker)
	require.GreaterOrEqual(t, i, 0, "no %s event in body: %s", event, body)
	rest := body[i+len(marker):]
	end := strings.Index(rest, "\n\n")
	if end < 0 {
		end = len(rest)
	}
	return strings.TrimSpace(rest[:end])
}
