package translate_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/translate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Issue #322 remaining gap after #508: the Gemini upstream -> OpenAI Chat
// client path still forwarded inline <think> tags as visible answer text.
// These pin the leading-tag split on both the buffered and streaming Gemini
// translators while leaving ordinary text, tool calls and terminal frames
// intact. No untagged-prose heuristic and no passthrough change is involved.

func geminiChatEvent(payload string) string {
	return "data: " + payload + "\n\n"
}

func driveGeminiChatStream(t *testing.T, chunks ...string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	w := translate.NewGeminiToOpenAISSETranslator(rec, "synthetic-gemini", nil)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range chunks {
		_, err := w.Write([]byte(chunk))
		require.NoError(t, err)
	}
	require.NoError(t, w.Finalize())
	return rec.Body.String()
}

func TestThinkTagGeminiToChatStreamingSplitsLeadingThink(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<think>plan the answer</think>visible answer"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Equal(t, "plan the answer", reasoning)
	assert.Equal(t, "visible answer", content)
	assert.NotContains(t, out, "<think>")
	assert.NotContains(t, out, "</think>")
	assert.Contains(t, out, `"finish_reason":"stop"`)
	assert.Contains(t, out, "data: [DONE]")
}

func TestThinkTagGeminiToChatStreamingSplitsAcrossPartsAndEvents(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<thi"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"nk>private plan</think>visible answer"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Equal(t, "private plan", reasoning)
	assert.Equal(t, "visible answer", content)
	assert.NotContains(t, out, "<think>")
	assert.NotContains(t, out, "</think>")
}

func TestThinkTagGeminiToChatStreamingPreservesMidProseAndWhitespace(t *testing.T) {
	const ordinary = "  Here is literal: <think>x</think> stays"
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"  Here is literal: <think>x</think> stays"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Empty(t, reasoning)
	assert.Equal(t, ordinary, content)
}

func TestThinkTagGeminiToChatStreamingHeldPartialOpenBeforeFinish(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<thi"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`),
	)

	_, content := collectChatDeltas(out)
	assert.Equal(t, "<thi", content)
	emitted := strings.Index(out, `"content":"<thi"`)
	finish := strings.Index(out, `"finish_reason":"stop"`)
	require.GreaterOrEqual(t, emitted, 0)
	require.GreaterOrEqual(t, finish, 0)
	assert.Less(t, emitted, finish, "held bytes must resolve before the finish chunk")
}

func TestThinkTagGeminiToChatStreamingHeldThinkingBeforeToolCall(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<think>need a shell"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"Bash","args":{"command":"ls"}},"thoughtSignature":"SIG"}]},"finishReason":"STOP"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Equal(t, "need a shell", reasoning)
	assert.Empty(t, content)
	assert.Contains(t, out, `"name":"Bash"`)
	assert.Contains(t, out, `"finish_reason":"tool_calls"`)
	encoded := base64.RawURLEncoding.EncodeToString([]byte("SIG"))
	assert.Contains(t, out, encoded)
	reasoningAt := strings.Index(out, `"reasoning_content":`)
	toolAt := strings.Index(out, `"tool_calls"`)
	require.GreaterOrEqual(t, reasoningAt, 0)
	require.GreaterOrEqual(t, toolAt, 0)
	assert.Less(t, reasoningAt, toolAt, "held thinking must precede the tool call")
}

func TestThinkTagGeminiToChatStreamingCappedFlushKeepsTail(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<think>long enough reasoning tail"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"MAX_TOKENS"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Equal(t, "long enough reasoning tail", reasoning)
	assert.Empty(t, content)
	assert.Contains(t, out, `"finish_reason":"length"`)
	assert.Contains(t, out, "data: [DONE]")
}

func TestThinkTagGeminiToChatStreamingIncompleteEOFFlushesBeforeFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewGeminiToOpenAISSETranslator(rec, "synthetic-gemini", nil)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte(geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<thi"}]}}]}`)))
	require.NoError(t, err)
	require.ErrorIs(t, w.Finalize(), translate.ErrStreamIncomplete)

	out := rec.Body.String()
	_, content := collectChatDeltas(out)
	assert.Equal(t, "<thi", content)
	assert.Contains(t, out, `"type":"api_error"`)
	assert.NotContains(t, out, "data: [DONE]")
}

func TestThinkTagGeminiToChatBufferedSplitsLeadingThink(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"<think>plan the answer</think>visible answer"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`)
	out, err := translate.GeminiToOpenAIResponse(body, "synthetic-gemini")
	require.NoError(t, err)

	assert.Equal(t, "visible answer", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "plan the answer", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.NotContains(t, string(out), "<think>")
	assert.NotContains(t, string(out), "</think>")
	assert.Equal(t, "stop", gjson.GetBytes(out, "choices.0.finish_reason").String())
}

func TestThinkTagGeminiToChatBufferedSplitsAcrossParts(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"<thi"},{"text":"nk>private plan</think>visible answer"}]},"finishReason":"STOP"}]}`)
	out, err := translate.GeminiToOpenAIResponse(body, "synthetic-gemini")
	require.NoError(t, err)

	assert.Equal(t, "visible answer", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "private plan", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.NotContains(t, string(out), "<think>")
}

func TestThinkTagGeminiToChatBufferedPreservesMidProse(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Here is literal: "},{"text":"<think>x</think>"}]},"finishReason":"STOP"}]}`)
	out, err := translate.GeminiToOpenAIResponse(body, "synthetic-gemini")
	require.NoError(t, err)

	assert.Equal(t, "Here is literal: <think>x</think>", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Empty(t, gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
}

func TestThinkTagGeminiToChatBufferedKeepsToolCallAndSignature(t *testing.T) {
	body := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"<think>need a tool</think>calling it","thoughtSignature":"SIG"},{"functionCall":{"name":"Bash","args":{"command":"ls"}}}]},"finishReason":"STOP"}]}`)
	out, err := translate.GeminiToOpenAIResponse(body, "synthetic-gemini")
	require.NoError(t, err)

	assert.Equal(t, "calling it", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "need a tool", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.Equal(t, "Bash", gjson.GetBytes(out, "choices.0.message.tool_calls.0.function.name").String())
	assert.Equal(t, `{"command":"ls"}`, gjson.GetBytes(out, "choices.0.message.tool_calls.0.function.arguments").String())
	assert.Equal(t, "tool_calls", gjson.GetBytes(out, "choices.0.finish_reason").String())
	encoded := base64.RawURLEncoding.EncodeToString([]byte("SIG"))
	assert.Contains(t, gjson.GetBytes(out, "choices.0.message.tool_calls.0.id").String(), encoded)
}

// Drain before a tool call must not turn a committed partial opening tag
// into a tag opener, and must not drop a partial closing tag the next text
// part still completes. Both cases match the no-tool-call outcome.
func TestThinkTagGeminiToChatDrainBeforeToolCallKeepsPartialOpenAsText(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<thi"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"Bash","args":{"command":"ls"}}}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<think>x</think>"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Empty(t, reasoning)
	assert.Equal(t, "<thi<think>x</think>", content)
	assert.Contains(t, out, `"name":"Bash"`)
}

func TestThinkTagGeminiToChatDrainBeforeToolCallKeepsPartialCloseForNextPart(t *testing.T) {
	out := driveGeminiChatStream(t,
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"<think>plan</thi"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"Bash","args":{"command":"ls"}}}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[{"text":"nk>answer"}]}}]}`),
		geminiChatEvent(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}`),
	)

	reasoning, content := collectChatDeltas(out)
	assert.Equal(t, "plan", reasoning)
	assert.Equal(t, "answer", content)
	assert.NotContains(t, out, "</thi")
	assert.Contains(t, out, `"name":"Bash"`)
}
