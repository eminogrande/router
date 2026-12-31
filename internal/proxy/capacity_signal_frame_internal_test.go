package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
)

// On a primed stream the HTTP status and headers are already sent, so the
// bounded retry hint must be in the error frame itself.
func TestCapacitySignalRetryHintInPrimedSSEErrorFrame(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		code      string
		retryHint string
	}{
		{
			name:      "transient exhaustion",
			err:       dispatch.Exhausted(t.Context(), &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}),
			code:      "capacity_exhausted",
			retryHint: "10",
		},
		{
			name:      "ambiguous outcome",
			err:       dispatch.ExhaustedAmbiguous(t.Context(), &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}),
			code:      "upstream_outcome_unknown",
			retryHint: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, frame := range []struct {
				name string
				emit func(http.ResponseWriter, error) error
			}{
				{"anthropic", emitAnthropicSSEErrorEvent},
				{"openai", emitOpenAISSEErrorEvent},
			} {
				t.Run(frame.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					err := frame.emit(rec, tc.err)
					require.Error(t, err, "the emitter propagates the terminal status")
					data := rec.Body.String()
					i := strings.Index(data, "data: ")
					assert.GreaterOrEqual(t, i, 0, "frame: %s", data)
					payload := strings.TrimSpace(data[i+len("data: "):])
					assert.Equal(t, tc.code, gjson.Get(payload, "error.code").String())
					assert.Equal(t, tc.retryHint, gjson.Get(payload, "error.retry_after").String(), "frame: %s", payload)
					if tc.code == "upstream_outcome_unknown" {
						assert.NotContains(t, payload, "please retry")
					}
				})
			}
		})
	}
}
