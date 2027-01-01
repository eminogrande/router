package translate_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/translate"
)

const taggedThinkingTwice = "<think>plan</think><think>literal</think>answer"

func TestGeminiToAnthropicStreamingChainSplitsLeadingThinkOnce(t *testing.T) {
	chatFrames := geminiStreamToChatFrames(t, taggedThinkingTwice, false)

	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "gemini-x", nil)
	require.NoError(t, w.Prelude(true))
	for _, frame := range chatFrames {
		_, err := w.Write([]byte("data: " + frame + "\n\n"))
		require.NoError(t, err)
	}
	_, err := w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	thinking, text := collectDeltas(rec.Body.String())
	assert.Equal(t, "plan", thinking)
	assert.Equal(t, "<think>literal</think>answer", text)
}

func TestGeminiToAnthropicBufferedChainSplitsLeadingThinkOnce(t *testing.T) {
	chatBody := geminiBufferedToChatBody(t, taggedThinkingTwice, false)
	assert.Empty(t, gjson.GetBytes(chatBody, "choices.0.message.reasoning_content").String())
	assert.Equal(t, taggedThinkingTwice, gjson.GetBytes(chatBody, "choices.0.message.content").String())

	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "gemini-x", nil)
	require.NoError(t, w.Prelude(false))
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(chatBody)
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	blocks := anthropicBlocks(rec.Body.Bytes())
	require.Len(t, blocks, 2, "one thinking block then one text block: %s", rec.Body.String())
	assert.Equal(t, "thinking", blocks[0].kind)
	assert.Equal(t, "plan", blocks[0].text)
	assert.Equal(t, "text", blocks[1].kind)
	assert.Equal(t, "<think>literal</think>answer", blocks[1].text)
}

func TestGeminiToResponsesStreamingChainSplitsLeadingThinkOnce(t *testing.T) {
	chatFrames := geminiStreamToChatFrames(t, taggedThinkingTwice, false)

	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "gemini-x")
	require.NoError(t, w.Prelude(true))
	for _, frame := range chatFrames {
		_, err := w.Write([]byte("data: " + frame + "\n\n"))
		require.NoError(t, err)
	}
	_, err := w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, text := responsesDeltas(rec.Body.String())
	assert.Equal(t, "plan", reasoning)
	assert.Equal(t, "<think>literal</think>answer", text)
}

func TestGeminiToResponsesBufferedChainSplitsLeadingThinkOnce(t *testing.T) {
	chatBody := geminiBufferedToChatBody(t, taggedThinkingTwice, false)

	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "gemini-x")
	require.NoError(t, w.Prelude(false))
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(chatBody)
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	body := rec.Body.Bytes()
	assert.Equal(t, "plan", gjson.GetBytes(body, `output.#(type=="reasoning").summary.0.text`).String())
	assert.Equal(t, "<think>literal</think>answer", gjson.GetBytes(body, `output.#(type=="message").content.0.text`).String())
}

func TestResponsesWriterFoldsNativeReasoningAndLeadingTagOnce(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "gemini-x")
	require.NoError(t, w.Prelude(true))
	for _, frame := range []string{
		`{"choices":[{"delta":{"reasoning_content":"plan"},"finish_reason":null}]}`,
		`{"choices":[{"delta":{"content":"<think>literal</think>answer"},"finish_reason":null}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
	} {
		_, err := w.Write([]byte("data: " + frame + "\n\n"))
		require.NoError(t, err)
	}
	_, err := w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, text := responsesDeltas(rec.Body.String())
	assert.Equal(t, "planliteral", reasoning)
	assert.Equal(t, "answer", text)
	assert.NotContains(t, rec.Body.String(), "<think>")
}

func responsesDeltas(body string) (reasoning, text string) {
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || !gjson.Valid(payload) {
			continue
		}
		switch gjson.Get(payload, "type").String() {
		case "response.reasoning_summary_text.delta":
			reasoning += gjson.Get(payload, "delta").String()
		case "response.output_text.delta":
			text += gjson.Get(payload, "delta").String()
		}
	}
	return reasoning, text
}

func TestGeminiToChatBufferedKeepsOwningLeadingThinkSplit(t *testing.T) {
	out, err := translate.GeminiToOpenAIResponse(geminiTaggedBody(taggedThinkingTwice), "gemini-x")
	require.NoError(t, err)
	assert.Equal(t, "plan", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.Equal(t, "<think>literal</think>answer", gjson.GetBytes(out, "choices.0.message.content").String())
}

func TestGeminiToChatStreamKeepsOwningLeadingThinkSplit(t *testing.T) {
	frames := geminiStreamToChatFrames(t, taggedThinkingTwice, true)

	var reasoning, content string
	for _, frame := range frames {
		reasoning += gjson.Get(frame, "choices.0.delta.reasoning_content").String()
		content += gjson.Get(frame, "choices.0.delta.content").String()
	}
	assert.Equal(t, "plan", reasoning)
	assert.Equal(t, "<think>literal</think>answer", content)
}

func TestGeminiStreamWithoutLeadingThinkSplitPassesTagsThrough(t *testing.T) {
	frames := geminiStreamToChatFrames(t, taggedThinkingTwice, false)

	var reasoning, content string
	for _, frame := range frames {
		reasoning += gjson.Get(frame, "choices.0.delta.reasoning_content").String()
		content += gjson.Get(frame, "choices.0.delta.content").String()
	}
	assert.Empty(t, reasoning)
	assert.Equal(t, taggedThinkingTwice, content)
}

func TestAnthropicTranslatorFoldsReasoningContentAndLeadingTagOnce(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "gemini-x", nil)
	require.NoError(t, w.Prelude(true))
	for _, frame := range []string{
		`{"choices":[{"delta":{"reasoning_content":"plan"},"finish_reason":null}]}`,
		`{"choices":[{"delta":{"content":"<think>literal</think>answer"},"finish_reason":null}]}`,
	} {
		_, err := w.Write([]byte("data: " + frame + "\n\n"))
		require.NoError(t, err)
	}
	_, err := w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	thinking, text := collectDeltas(rec.Body.String())
	assert.Equal(t, "planliteral", thinking)
	assert.Equal(t, "answer", text)
	assert.NotContains(t, rec.Body.String(), "<think>")
}

type anthropicBlock struct {
	kind string
	text string
}

func anthropicBlocks(body []byte) []anthropicBlock {
	var blocks []anthropicBlock
	gjson.GetBytes(body, "content").ForEach(func(_, block gjson.Result) bool {
		blocks = append(blocks, anthropicBlock{
			kind: block.Get("type").String(),
			text: block.Get("thinking").String() + block.Get("text").String(),
		})
		return true
	})
	return blocks
}

func geminiStreamToChatFrames(t *testing.T, text string, geminiOwnsSplit bool) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	tr := translate.NewGeminiToOpenAISSETranslator(rec, "gemini-x", nil).WithLeadingThinkSplit(geminiOwnsSplit)
	tr.Header().Set("Content-Type", "text/event-stream")
	tr.WriteHeader(http.StatusOK)
	for _, chunk := range []string{
		`data: {"candidates":[{"content":{"parts":[{"text":` + strconv.Quote(text) + `}]}}]}` + "\n\n",
		`data: {"candidates":[{"content":{"parts":[]},"finishReason":"STOP"}]}` + "\n\n",
	} {
		_, err := tr.Write([]byte(chunk))
		require.NoError(t, err)
	}
	require.NoError(t, tr.Finalize())

	var frames []string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, "data: ") && line != "data: [DONE]" {
			frames = append(frames, strings.TrimPrefix(line, "data: "))
		}
	}
	require.NotEmpty(t, frames)
	return frames
}

func geminiBufferedToChatBody(t *testing.T, text string, geminiOwnsSplit bool) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	tr := translate.NewGeminiToOpenAISSETranslator(rec, "gemini-x", nil).WithLeadingThinkSplit(geminiOwnsSplit)
	tr.Header().Set("Content-Type", "application/json")
	tr.WriteHeader(http.StatusOK)
	_, err := tr.Write(geminiTaggedBody(text))
	require.NoError(t, err)
	require.NoError(t, tr.Finalize())
	return rec.Body.Bytes()
}

func geminiTaggedBody(text string) []byte {
	return []byte(`{"candidates":[{"content":{"parts":[{"text":` + strconv.Quote(text) + `}]},"finishReason":"STOP"}]}`)
}
