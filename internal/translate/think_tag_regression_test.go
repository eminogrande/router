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

// Regressions found while reviewing the #322 think-tag change. Each test pins
// a defect the review reproduced, on the paths the change touches:
// per-message splitter state (streaming and buffered), held bytes resolved
// before a tool/finish/terminal boundary, capped streams and valid tool calls
// kept intact, and answer/tool output counted instead of badges or thinking.

// ---------- Responses upstream event helpers ----------

func responsesItemAdded(index int) string {
	payload, _ := json.Marshal(map[string]any{
		"type":         "response.output_item.added",
		"output_index": index,
		"item":         map[string]any{"type": "message", "id": "item_" + string(rune('0'+index))},
	})
	return "event: response.output_item.added\ndata: " + string(payload) + "\n\n"
}

func responsesItemDone(index int, item map[string]any) string {
	payload, _ := json.Marshal(map[string]any{
		"type":         "response.output_item.done",
		"output_index": index,
		"item":         item,
	})
	return "event: response.output_item.done\ndata: " + string(payload) + "\n\n"
}

func responsesTextDeltaAt(index int, delta string) string {
	payload, _ := json.Marshal(map[string]any{
		"type":          "response.output_text.delta",
		"item_id":       "msg_" + string(rune('0'+index)),
		"output_index":  index,
		"content_index": 0,
		"delta":         delta,
	})
	return "event: response.output_text.delta\ndata: " + string(payload) + "\n\n"
}

func responsesMessageItem(text string) map[string]any {
	return map[string]any{
		"type": "message",
		"id":   "msg",
		"role": "assistant",
		"content": []any{map[string]any{
			"type": "output_text",
			"text": text,
		}},
	}
}

func thinkRegressionTerminal(event string, resp map[string]any) string {
	payload, _ := json.Marshal(map[string]any{
		"type":     event,
		"response": resp,
	})
	return "event: " + event + "\ndata: " + string(payload) + "\n\n"
}

func completedResponse(output []any) map[string]any {
	return map[string]any{
		"id":     "resp_1",
		"status": "completed",
		"model":  "qwen/qwen4-max",
		"output": output,
		"usage":  map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
}

func incompleteResponse(output []any) map[string]any {
	return map[string]any{
		"id":                 "resp_1",
		"status":             "incomplete",
		"incomplete_details": map[string]any{"reason": "max_output_tokens"},
		"model":              "qwen/qwen4-max",
		"output":             output,
		"usage":              map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
}

// ---------- per-message splitter state, streaming ----------

// A second message item must hide its own leading think block: the splitter
// state may not stay latched in passthrough after the first item's prose.
func TestThinkRegression_MessagesClientFromResponses_SecondMessageItemSplits(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToAnthropicWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesItemAdded(0)))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesTextDeltaAt(0, "First answer.")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemDone(0, responsesMessageItem("First answer."))))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemAdded(1)))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesTextDeltaAt(1, "<think>private second plan</think>Second answer.")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemDone(1, responsesMessageItem("<think>private second plan</think>Second answer."))))
	require.NoError(t, err)
	_, err = w.Write([]byte(thinkRegressionTerminal("response.completed", completedResponse([]any{
		responsesMessageItem("First answer."),
		responsesMessageItem("<think>private second plan</think>Second answer."),
	}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "private second plan", thinking)
	assert.Equal(t, "First answer.Second answer.", text)
	assert.NotContains(t, text, "private second plan")
}

func TestThinkRegression_ChatClientFromResponses_SecondMessageItemSplits(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesItemAdded(0)))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesTextDeltaAt(0, "First answer.")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemDone(0, responsesMessageItem("First answer."))))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemAdded(1)))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesTextDeltaAt(1, "<think>private second plan</think>Second answer.")))
	require.NoError(t, err)
	_, err = w.Write([]byte(responsesItemDone(1, responsesMessageItem("<think>private second plan</think>Second answer."))))
	require.NoError(t, err)
	_, err = w.Write([]byte(thinkRegressionTerminal("response.completed", completedResponse([]any{
		responsesMessageItem("First answer."),
		responsesMessageItem("<think>private second plan</think>Second answer."),
	}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, content := collectChatDeltas(rec.Body.String())
	assert.Equal(t, "private second plan", reasoning)
	assert.Equal(t, "First answer.Second answer.", content)
	assert.NotContains(t, content, "private second plan")
}

// ---------- per-message splitter state, buffered ----------

// Buffered responses split the joined text of one message, not each part on
// its own: a tag that only leads a later part is mid-content and stays answer.
func TestThinkRegression_ChatClientFromAnthropic_BufferedSplitsJoinedText(t *testing.T) {
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen/qwen4-max","content":[` +
		`{"type":"text","text":"Here is literal: "},` +
		`{"type":"text","text":"<think>x</think>"}` +
		`],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := translate.AnthropicToOpenAIResponse(body, "qwen/qwen4-max")
	require.NoError(t, err)

	assert.Equal(t, "Here is literal: <think>x</think>", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Empty(t, gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
}

// A tag split across two text blocks is still a leading tag on the joined text.
func TestThinkRegression_ChatClientFromAnthropic_BufferedTagAcrossBlocks(t *testing.T) {
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"qwen/qwen4-max","content":[` +
		`{"type":"text","text":"<thi"},` +
		`{"type":"text","text":"nk>private</think>answer"}` +
		`],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := translate.AnthropicToOpenAIResponse(body, "qwen/qwen4-max")
	require.NoError(t, err)

	assert.Equal(t, "answer", gjson.GetBytes(out, "choices.0.message.content").String())
	assert.Equal(t, "private", gjson.GetBytes(out, "choices.0.message.reasoning_content").String())
}

// ---------- held bytes resolved before terminal / finish / tool boundaries ----------

// A capped stream that omits output_item.done must still finish: the held tail
// has to be flushed before the lifecycle becomes terminal.
func TestThinkRegression_MessagesClientFromResponses_CappedStreamKeepsTail(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToAnthropicWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesTextDeltaAt(0, "<think>long enough reasoning tail")))
	require.NoError(t, err)
	_, err = w.Write([]byte(thinkRegressionTerminal("response.incomplete", incompleteResponse([]any{}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "long enough reasoning tail", thinking)
	assert.Empty(t, text)
	assert.Contains(t, out, "message_stop")
}

func TestThinkRegression_ChatClientFromResponses_CappedStreamKeepsTail(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesTextDeltaAt(0, "<think>long enough reasoning tail")))
	require.NoError(t, err)
	_, err = w.Write([]byte(thinkRegressionTerminal("response.incomplete", incompleteResponse([]any{}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, content := collectChatDeltas(rec.Body.String())
	assert.Equal(t, "long enough reasoning tail", reasoning)
	assert.Empty(t, content)
	assert.Contains(t, rec.Body.String(), "[DONE]")
}

// Held answer bytes must reach the client before the finish chunk, not after.
func TestThinkRegression_ChatClientFromAnthropic_HeldBytesBeforeFinishChunk(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewSSETranslator(rec, "qwen/qwen4-max", nil)
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)

	events := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"qwen/qwen4-max\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"<\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	for _, event := range events {
		_, err := w.Write([]byte(event))
		require.NoError(t, err)
	}
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	held := strings.Index(out, `"content":"<"`)
	finish := strings.Index(out, `"finish_reason":"stop"`)
	require.GreaterOrEqual(t, held, 0, "held bytes must be emitted")
	require.GreaterOrEqual(t, finish, 0, "finish chunk must be emitted")
	assert.Less(t, held, finish, "held bytes must precede the finish chunk")
}

// A tool call must not be preceded by an unclosed think block that only
// reaches the client after the tool block opened.
func TestThinkRegression_MessagesClientFromChat_HeldThinkingBeforeToolBlock(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	frames := []string{
		chatContentFrame("<think>need a shell"),
		chatFrame(map[string]any{
			"choices": []any{map[string]any{
				"delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0,
						"id":    "call_1",
						"type":  "function",
						"function": map[string]any{
							"name":      "Bash",
							"arguments": `{"command":"ls"}`,
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
		}),
	}
	for _, frame := range frames {
		_, err := w.Write([]byte("data: " + frame + "\n\n"))
		require.NoError(t, err)
	}
	_, err := w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinkingStart := strings.Index(out, `"content_block":{"type":"thinking"`)
	toolStart := strings.Index(out, `"content_block":{"type":"tool_use"`)
	require.GreaterOrEqual(t, thinkingStart, 0, "thinking block must open")
	require.GreaterOrEqual(t, toolStart, 0, "tool block must open")
	assert.Less(t, thinkingStart, toolStart, "thinking must open before the tool block")
	assert.NotContains(t, out, "<think>")
	// Held bytes must be resolved before the tool block opens: no block may
	// start after it, and the whole reasoning must stay in the first block.
	assert.Equal(t, 1, strings.Count(out, `"content_block":{"type":"thinking"`),
		"held thinking must not open a block inside the open tool block")
	thinking, _ := collectDeltas(out)
	assert.Equal(t, "need a shell", thinking)
}

// A valid tool call must survive a routing badge plus held answer bytes.
func TestThinkRegression_ResponsesClient_BadgeAndHeldProseKeepToolCall(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "qwen/qwen4-max")
	w.SetBadgeText("[routed]")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte("data: " + chatContentFrame("<thi") + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: " + chatFrame(map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index": 0,
					"id":    "call_1",
					"type":  "function",
					"function": map[string]any{
						"name":      "Bash",
						"arguments": `{"command":"ls"}`,
					},
				}},
			},
			"finish_reason": nil,
		}},
	}) + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: " + chatFrame(map[string]any{
		"choices": []any{map[string]any{
			"delta":         map[string]any{},
			"finish_reason": "tool_calls",
		}},
	}) + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: [DONE]\n\n"))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	assert.Contains(t, out, "response.completed")
	assert.Contains(t, out, "Bash")
}

// ---------- answer/tool output counts, badges and thinking do not ----------

// A badged stream that carries only thinking must not report success at
// [DONE]: the badge is not an answer.
func TestThinkRegression_ResponsesClient_BadgeOnlyAtDoneIsEmptyCompletion(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "qwen/qwen4-max")
	w.SetBadgeText("[routed]")
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte("data: " + chatContentFrame("<think>thoughts") + "\n\n"))
	require.NoError(t, err)
	_, err = w.Write([]byte("data: [DONE]\n\n"))
	require.ErrorIs(t, err, providers.ErrUpstreamEmptyCompletion)
	assert.NotContains(t, rec.Body.String(), "response.completed")
}

// A buffered Chat answer with only extracted thinking is an empty completion
// and stays retryable; nothing has been committed yet.
func TestThinkRegression_ChatClientFromResponses_BufferedReasoningOnlyIsEmptyCompletion(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	w.WriteHeader(http.StatusOK)

	_, err := w.Write([]byte(thinkRegressionTerminal("response.completed", completedResponse([]any{
		responsesMessageItem("<think>secret</think>"),
	}))))
	require.NoError(t, err)
	require.ErrorIs(t, w.Finalize(), providers.ErrUpstreamEmptyCompletion)
	assert.Empty(t, rec.Body.String())
}

// A buffered Chat answer with only extracted thinking stays served when the
// upstream was capped by the output limit.
func TestThinkRegression_ChatClientFromResponses_BufferedCappedReasoningOnlyIsServed(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	w.WriteHeader(http.StatusOK)

	_, err := w.Write([]byte(thinkRegressionTerminal("response.incomplete", incompleteResponse([]any{
		responsesMessageItem("<think>secret</think>"),
	}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	assert.Equal(t, "length", gjson.Get(rec.Body.String(), "choices.0.finish_reason").String())
	assert.Equal(t, "secret", gjson.Get(rec.Body.String(), "choices.0.message.reasoning_content").String())
}

// A streamed reasoning-only Chat turn has already committed its reasoning
// bytes, so it must finish the stream rather than replay.
func TestThinkRegression_ChatClientFromResponses_StreamedReasoningOnlyFinishes(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesToOpenAIChatWriter(rec, "qwen/qwen4-max", nil)
	require.NoError(t, w.Prelude(true))

	_, err := w.Write([]byte(responsesTextDeltaAt(0, "<think>secret</think>")))
	require.NoError(t, err)
	_, err = w.Write([]byte(thinkRegressionTerminal("response.completed", completedResponse([]any{
		responsesMessageItem("<think>secret</think>"),
	}))))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	reasoning, content := collectChatDeltas(rec.Body.String())
	assert.Equal(t, "secret", reasoning)
	assert.Empty(t, content)
	assert.Contains(t, rec.Body.String(), "[DONE]")
}
