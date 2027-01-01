package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/observability/otel"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/httputil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #578: the native Responses writer chain is usage extractor ->
// ingress.ResponsesTerminalObserver -> ResponsesRequiredToolHold. The hold
// implements ArmReasoningProgress, but the observer and both usage writers
// forwarded only ArmOutputProgress, so the OpenAI client started the
// output-stall watchdog and reasoning never reset it: a model that reasoned
// past the stall timeout was cancelled before it could call its tool. Both
// usage writers must forward reasoning arming through the whole chain.
func TestResponsesRequiredToolHoldNativeReasoningProgressAvoidsOutputStall(t *testing.T) {
	for _, usage := range []struct {
		name  string
		build func(http.ResponseWriter) http.ResponseWriter
	}{
		{"otel", func(w http.ResponseWriter) http.ResponseWriter {
			return otel.NewUsageExtractor(w, providers.ProviderOpenAI)
		}},
		{"fallback", func(w http.ResponseWriter) http.ResponseWriter {
			_, rw := dispatch.NewFallbackUsageExtractor(w, providers.ProviderOpenAI)
			return rw
		}},
	} {
		t.Run(usage.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			hold := dispatch.NewResponsesRequiredToolHold(rec)
			terminal := ingress.NewResponsesTerminalObserver(hold)
			writer := usage.build(terminal)

			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			outMark, stopWatchdog := httputil.StartIdleWatchdogCause(ctx, cancel, 80*time.Millisecond, providers.ErrUpstreamOutputStall)
			defer stopWatchdog()
			outArmer, ok := writer.(interface{ ArmOutputProgress(func()) bool })
			require.True(t, ok, "the native chain must expose output arming")
			require.True(t, outArmer.ArmOutputProgress(outMark), "the native chain must arm output progress")
			reasoningArmer, ok := writer.(interface{ ArmReasoningProgress(func()) bool })
			require.True(t, ok, "the native chain must expose reasoning arming")
			reasoningArmed := reasoningArmer.ArmReasoningProgress(outMark)
			require.True(t, reasoningArmed, "the native chain must forward reasoning arming to the hold")

			const withheldReasoning = "held-back reasoning that stays off the client wire"
			for i := range 8 {
				frame := nativeResponsesSSEFrame("response.reasoning_summary_text.delta",
					`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"`+withheldReasoning+`"}`)
				_, err := writer.Write([]byte(frame))
				require.NoError(t, err)
				if i < 7 {
					time.Sleep(40 * time.Millisecond)
				}
			}

			if cause := context.Cause(ctx); cause != nil {
				t.Fatalf("held reasoning cancelled the native Responses stream: %v", cause)
			}
			assert.NotContains(t, rec.Body.String(), withheldReasoning, "reasoning stays withheld before the tool call")

			for _, frame := range nativeRequiredResponsesToolFrames("gpt-5.6-luna") {
				_, err := writer.Write([]byte(frame))
				require.NoError(t, err)
			}
			assert.Contains(t, rec.Body.String(), `"type":"function_call"`, "the tool call reaches the client")
			assert.NoError(t, hold.Finalize(nil))
		})
	}
}
