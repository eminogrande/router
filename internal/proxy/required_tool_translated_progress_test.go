package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/httputil"
	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A translated Responses required-tool turn withholds every upstream frame
// until the required tool call appears. Reasoning frames still have to reset
// the Responses output-stall watchdog, or a model that reasons past the stall
// timeout is cancelled before it can call its tool.
func TestResponsesRequiredToolHoldTranslatedReasoningProgressAvoidsOutputStall(t *testing.T) {
	rec := httptest.NewRecorder()
	translator := translate.NewResponsesToOpenAIChatWriter(rec, "gpt-5.6-luna", nil)
	require.NoError(t, translator.Prelude(true))
	writer := translate.NewOpenAIToolNameWriter(translator, nil)
	writer.WrapInner(func(inner http.ResponseWriter) http.ResponseWriter {
		return dispatch.NewResponsesRequiredToolHold(inner)
	})

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	outMark, stopWatchdog := httputil.StartIdleWatchdogCause(ctx, cancel, 200*time.Millisecond, providers.ErrUpstreamOutputStall)
	defer stopWatchdog()
	require.True(t, writer.ArmOutputProgress(outMark), "translated streaming writer must arm output progress")
	reasoningArmed := writer.ArmReasoningProgress(outMark)

	const withheldReasoning = "held-back reasoning that stays off the client wire"
	for i := range 8 {
		frame := nativeResponsesSSEFrame("response.reasoning_summary_text.delta",
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"`+withheldReasoning+`"}`)
		_, err := writer.Write([]byte(frame))
		require.NoError(t, err)
		if i < 7 {
			time.Sleep(50 * time.Millisecond)
		}
	}

	if cause := context.Cause(ctx); cause != nil {
		t.Fatalf("held reasoning cancelled the translated Responses stream: %v", cause)
	}
	assert.True(t, reasoningArmed, "the required-tool hold must arm reasoning progress")
	assert.NotContains(t, rec.Body.String(), withheldReasoning, "reasoning stays withheld before the tool call")

	for _, frame := range nativeRequiredResponsesToolFrames("gpt-5.6-luna") {
		_, err := writer.Write([]byte(frame))
		require.NoError(t, err)
	}
	assert.Contains(t, rec.Body.String(), `"tool_calls"`)
	assert.Contains(t, rec.Body.String(), `"name":"Bash"`)
}
