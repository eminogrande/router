package translate_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/translate"
)

const heldCloseThenToolFrames = `data: {"choices":[{"delta":{"content":"<think>need a shell</thi"},"finish_reason":null}]}` + "\n\n" +
	`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}` + "\n\n" +
	"data: [DONE]\n\n"

func TestAnthropicTranslatorHeldPartialCloseBeforeToolCallStaysInFirstThinkingBlock(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewAnthropicSSETranslator(rec, "xiaomi/mimo-v2.5-pro", nil)
	require.NoError(t, w.Prelude(true))
	_, err := w.Write([]byte(heldCloseThenToolFrames))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	thinking, text := collectDeltas(out)
	assert.Equal(t, "need a shell</thi", thinking)
	assert.Empty(t, text)

	assert.Equal(t, 1, strings.Count(out, `"content_block":{"type":"thinking"`), "exactly one thinking block: %s", out)
	assert.Equal(t, 1, strings.Count(out, `"content_block":{"type":"tool_use"`), "exactly one tool_use block: %s", out)
	thinkingStart := strings.Index(out, `"content_block":{"type":"thinking"`)
	toolStart := strings.Index(out, `"content_block":{"type":"tool_use"`)
	require.GreaterOrEqual(t, thinkingStart, 0)
	require.GreaterOrEqual(t, toolStart, 0)
	assert.Less(t, thinkingStart, toolStart)
	thinkingStop := strings.Index(out, `"content_block_stop","index":0`)
	assert.Less(t, thinkingStop, toolStart, "the thinking block closes before the tool block opens")
	assert.Equal(t, -1, strings.Index(out[toolStart:], `"content_block":{"type":"thinking"`), "no thinking block after the tool block")
}

func TestResponsesWriterHeldPartialCloseBeforeToolCallStaysInFirstReasoningItem(t *testing.T) {
	rec := httptest.NewRecorder()
	w := translate.NewResponsesWriter(rec, "gpt-5.6-luna")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("x-router-model", "claude-opus-4-7")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte(heldCloseThenToolFrames))
	require.NoError(t, err)
	require.NoError(t, w.Finalize())

	out := rec.Body.String()
	items := responsesOutputItems(out)
	require.Len(t, items, 2, "one reasoning item then one function_call item: %s", out)
	assert.Equal(t, "reasoning", items[0].kind)
	assert.Equal(t, "function_call", items[1].kind)
	assert.Equal(t, "need a shell</thi", responsesReasoningText(out))
}

type responsesItem struct {
	kind string
}

func responsesOutputItems(out string) []responsesItem {
	var items []responsesItem
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := line[len("data: "):]
		if gjson.Get(payload, "type").String() != "response.output_item.added" {
			continue
		}
		items = append(items, responsesItem{kind: gjson.Get(payload, "item.type").String()})
	}
	return items
}

func responsesReasoningText(out string) string {
	var text strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := line[len("data: "):]
		if gjson.Get(payload, "type").String() == "response.reasoning_summary_text.delta" {
			text.WriteString(gjson.Get(payload, "delta").String())
		}
	}
	return text.String()
}
