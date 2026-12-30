package translate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/translate"

	"github.com/tidwall/gjson"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #322: never show the model's thinking as the answer. Any model may
// narrate its reasoning inline in the content channel with <think> tags, so the
// separation must be model-agnostic (no catalog list). These regressions pin
// that a leading <think> block never reaches the client's visible answer text
// on every translated client surface, streaming and non-streaming, while
// legitimate code/markdown that quotes the tag stays in the answer.

func chatFrame(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func chatContentFrame(content string) string {
	return chatFrame(map[string]any{
		"choices": []any{map[string]any{
			"delta":         map[string]any{"content": content},
			"finish_reason": nil,
		}},
	})
}

func chatStopFrame(reason string) string {
	return chatFrame(map[string]any{
		"choices": []any{map[string]any{
			"delta":         map[string]any{},
			"finish_reason": reason,
		}},
		"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3},
	})
}

// collectChatDeltas concatenates the reasoning_content and content deltas from
// an OpenAI Chat Completions SSE stream.
func collectChatDeltas(out string) (reasoning, content string) {
	for _, line := range strings.Split(out, "\n") {
		const p = "data: "
		if !strings.HasPrefix(line, p) {
			continue
		}
		data := line[len(p):]
		delta := gjson.Get(data, "choices.0.delta")
		reasoning += delta.Get("reasoning_content").String()
		content += delta.Get("content").String()
	}
	return reasoning, content
}

// collectResponsesDeltas concatenates the reasoning summary and visible output
// text deltas from an OpenAI Responses SSE stream.
func collectResponsesDeltas(out string) (reasoning, text string) {
	for _, line := range strings.Split(out, "\n") {
		const p = "data: "
		if !strings.HasPrefix(line, p) {
			continue
		}
		data := line[len(p):]
		switch gjson.Get(data, "type").String() {
		case "response.output_text.delta":
			text += gjson.Get(data, "delta").String()
		case "response.reasoning_summary_text.delta":
			reasoning += gjson.Get(data, "delta").String()
		}
	}
	return reasoning, text
}

// ---------- Anthropic Messages client, Chat Completions upstream ----------

func TestThinkLeak_AnthropicMessagesStreaming_AnyModel(t *testing.T) {
	rec := httptest.NewRecorder()
	// A model with no catalog entry and no opt-in flag: splitting must be
	// unconditional, not a per-model allowlist.
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	feedChat(t, w,
		chatContentFrame("<think>let me think about the list</think>"),
		chatContentFrame("The answer is 42."),
		chatStopFrame("stop"),
	)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "let me think about the list", thinking)
	assert.Equal(t, "The answer is 42.", text)
	assert.NotContains(t, out, "<think>")
	assert.NotContains(t, out, "</think>")
}

func TestThinkLeak_AnthropicMessagesStreaming_ReasoningOnly(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	feedChat(t, w,
		chatContentFrame("<think>I only deliberated and gave no answer</think>"),
		chatStopFrame("stop"),
	)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "I only deliberated and gave no answer", thinking)
	assert.Empty(t, text, "no reasoning may be re-emitted as the visible answer")
	assert.NotContains(t, out, "<think>")
	assert.NotContains(t, out, "</think>")
}

func TestThinkLeak_AnthropicMessagesNonStreaming_AnyModel(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(false))
	w.WriteHeader(http.StatusOK)

	body := chatFrame(map[string]any{
		"id":    "cmpl-1",
		"model": "qwen/qwen4-max",
		"choices": []any{map[string]any{
			"message": map[string]any{
				"role":    "assistant",
				"content": "<think>deliberation</think>final answer",
			},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 7},
	})
	_, err := w.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	var doc map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	blocks, _ := doc["content"].([]any)
	require.Len(t, blocks, 2)
	think, _ := blocks[0].(map[string]any)
	assert.Equal(t, "thinking", think["type"])
	assert.Equal(t, "deliberation", think["thinking"])
	text, _ := blocks[1].(map[string]any)
	assert.Equal(t, "text", text["type"])
	assert.Equal(t, "final answer", text["text"])
	assert.NotContains(t, rec.Body.String(), "<think>")
}

func TestThinkLeak_AnthropicMessagesNonStreaming_ReasoningOnly(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(false))
	w.WriteHeader(http.StatusOK)

	body := chatFrame(map[string]any{
		"id":    "cmpl-2",
		"model": "qwen/qwen4-max",
		"choices": []any{map[string]any{
			"message":       map[string]any{"role": "assistant", "content": "<think>only thoughts</think>"},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 7},
	})
	_, err := w.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	var doc map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	blocks, _ := doc["content"].([]any)
	require.Len(t, blocks, 1, "reasoning-only must not emit an empty answer block")
	think, _ := blocks[0].(map[string]any)
	assert.Equal(t, "thinking", think["type"])
	assert.Equal(t, "only thoughts", think["thinking"])
	assert.NotContains(t, rec.Body.String(), "<think>")
}

// A fenced code block that quotes the tag literally must survive untouched.
func TestThinkLeak_AnthropicMessagesStreaming_FencedCodePreserved(t *testing.T) {
	content := "Here is how you print the tag:\n\n```html\n<think>demo</think>\n```\n\nThat is all."
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	feedChat(t, w,
		chatContentFrame(content),
		chatStopFrame("stop"),
	)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Empty(t, thinking, "quoted code is not reasoning")
	assert.Equal(t, content, text)
}

// A response that is entirely a fenced code block starting with the tag must
// not be mistaken for narration.
func TestThinkLeak_AnthropicMessagesStreaming_WholeResponseIsCodeBlock(t *testing.T) {
	content := "```\n<think>\n```\n"
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	feedChat(t, w,
		chatContentFrame(content),
		chatStopFrame("stop"),
	)
	require.NoError(t, w.Finalize())

	thinking, text := collectDeltas(rec.Body.String())
	assert.Empty(t, thinking)
	assert.Equal(t, content, text)
}

// ---------- Anthropic Messages client, Responses upstream ----------

const responsesTextDeltaPrefix = "event: response.output_text.delta\ndata: "

func responsesTextDelta(delta string) string {
	payload, _ := json.Marshal(map[string]any{
		"type":          "response.output_text.delta",
		"item_id":       "msg_1",
		"output_index":  1,
		"content_index": 0,
		"delta":         delta,
	})
	return responsesTextDeltaPrefix + string(payload) + "\n\n"
}

func responsesCompleted() string {
	return "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"model\":\"qwen/qwen4-max\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
}

func TestThinkLeak_MessagesClientFromResponsesUpstream_Streaming(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToAnthropicWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesTextDelta("<think>plan the answer</think>visible answer")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesCompleted()))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "plan the answer", thinking)
	assert.Equal(t, "visible answer", text)
	assert.NotContains(t, out, "<think>")
}

func TestThinkLeak_MessagesClientFromResponsesUpstream_NonStreaming(t *testing.T) {
	body := []byte(`{"id":"resp_1","status":"completed","model":"qwen/qwen4-max","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<think>plan the answer</think>visible answer"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := translate.ResponsesToAnthropicResponse(body, "qwen/qwen4-max", "")
	require.NoError(t, err)

	blocks := gjson.GetBytes(out, "content").Array()
	require.Len(t, blocks, 2)
	assert.Equal(t, "thinking", blocks[0].Get("type").String())
	assert.Equal(t, "plan the answer", blocks[0].Get("thinking").String())
	assert.Equal(t, "text", blocks[1].Get("type").String())
	assert.Equal(t, "visible answer", blocks[1].Get("text").String())
	assert.NotContains(t, string(out), "<think>")
}

// ---------- OpenAI Responses client, Chat Completions upstream ----------

func TestThinkLeak_ResponsesClientFromChatUpstream_Streaming(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "qwen/qwen4-max")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	_, err := w.Write([]byte("data: " + chatContentFrame("<think>plan the answer</think>visible answer") + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: " + chatStopFrame("stop") + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, text := collectResponsesDeltas(rec.Body.String())
	assert.Equal(t, "plan the answer", reasoning)
	assert.Equal(t, "visible answer", text)
	assert.NotContains(t, text, "<think>")
}

// A reasoning-only turn on the Responses client must stay a retryable empty
// completion (so the rescue walk can try another route), never an answer.
func TestThinkLeak_ResponsesClientReasoningOnly_IsRetryableEmptyCompletion(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "qwen/qwen4-max")
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte("data: " + chatContentFrame("<think>only thoughts</think>") + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: " + chatStopFrame("stop") + "\n\n"))
	require.ErrorIs(t, err, providers.ErrUpstreamEmptyCompletion)
	_, text := collectResponsesDeltas(rec.Body.String())
	assert.Empty(t, text)
}

// ---------- OpenAI Chat client, Responses upstream ----------

func TestThinkLeak_ChatClientFromResponsesUpstream_Streaming(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesTextDelta("<think>plan the answer</think>visible answer")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesCompleted()))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, content := collectChatDeltas(rec.Body.String())
	assert.Equal(t, "plan the answer", reasoning)
	assert.Equal(t, "visible answer", content)
	assert.NotContains(t, content, "<think>")
}

func TestThinkLeak_ChatClientFromResponsesUpstream_NonStreaming(t *testing.T) {
	body := []byte(`{"id":"resp_1","status":"completed","model":"qwen/qwen4-max","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"<think>plan the answer</think>visible answer"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := translate.ResponsesToOpenAIChatResponse(body, "qwen/qwen4-max")
	require.NoError(t, err)

	assert.Equal(t, "visible answer", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "plan the answer", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.NotContains(t, string(out), "<think>")
}

// ---------- OpenAI Chat client, Anthropic Messages upstream ----------

func TestThinkLeak_ChatClientFromMessagesUpstream_Streaming(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewSSETranslator(rec, "qwen/qwen4-max", nil)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"qwen/qwen4-max\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"<think>plan the answer</think>visible answer\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	for _, event := range events {
		_, err := w.Write([]byte(event))
		require.NoError(t, err)
	}
	require.NoError(t, w.Finalize())

	reasoning, content := collectChatDeltas(rec.Body.String())
	assert.Equal(t, "plan the answer", reasoning)
	assert.Equal(t, "visible answer", content)
	assert.NotContains(t, content, "<think>")
}

func TestThinkLeak_ChatClientFromMessagesUpstream_NonStreaming(t *testing.T) {
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen/qwen4-max","content":[{"type":"text","text":"<think>plan the answer</think>visible answer"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := translate.AnthropicToOpenAIResponse(body, "qwen/qwen4-max")
	require.NoError(t, err)

	assert.Equal(t, "visible answer", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "plan the answer", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
	assert.NotContains(t, string(out), "<think>")
}

// ---------- Anthropic Messages client, Chat non-streaming public helper ----------

func TestThinkLeak_OpenAIToAnthropicResponse_SplitsLeadingThink(t *testing.T) {
	body := []byte(`{"id":"cmpl-9","model":"qwen/qwen4-max","choices":[{"message":{"role":"assistant","content":"<think>plan the answer</think>visible answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	out, err := translate.OpenAIToAnthropicResponse(body, "qwen/qwen4-max")
	require.NoError(t, err)

	blocks := gjson.GetBytes(out, "content").Array()
	require.Len(t, blocks, 2)
	assert.Equal(t, "thinking", blocks[0].Get("type").String())
	assert.Equal(t, "plan the answer", blocks[0].Get("thinking").String())
	assert.Equal(t, "text", blocks[1].Get("type").String())
	assert.Equal(t, "visible answer", blocks[1].Get("text").String())
	assert.NotContains(t, string(out), "<think>")
}
