package translate

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func plainConversation(t *testing.T, messages int) *RequestEnvelope {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`{"model":"auto","max_tokens":1024,"messages":[`)
	for i := range messages {
		if i > 0 {
			sb.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		sb.WriteString(`{"role":"` + role + `","content":"message ` + string(rune('a'+i%26)) + `"}`)
	}
	sb.WriteString(`]}`)
	env, err := ParseAnthropic([]byte(sb.String()))
	require.NoError(t, err)
	return env
}

func TestSplitPlainTailPartitionsEveryPlainMessage(t *testing.T) {
	env := plainConversation(t, 9)

	chunks := env.SplitPlainTail(3)

	require.Len(t, chunks, 3)
	seen := map[string]bool{}
	for _, chunk := range chunks {
		messages := gjson.GetBytes(chunk.body, "messages").Array()
		require.NotEmpty(t, messages)
		assert.Equal(t, "user", messages[0].Get("role").String(), "every chunk keeps the leading user message")
		for _, message := range messages[1:] {
			key := message.Get("content").String()
			assert.False(t, seen[key], "a message must appear in exactly one chunk")
			seen[key] = true
		}
	}
	assert.Len(t, seen, 8, "the plain tail is partitioned without loss")
}

func TestSplitPlainTailKeepsToolHistory(t *testing.T) {
	env, err := ParseAnthropic([]byte(`{"model":"auto","messages":[{"role":"user","content":"one"},{"role":"assistant","tool_calls":[{"id":"1","function":{"name":"f","arguments":"{}"}}]},{"role":"user","content":"two"}]}`))
	require.NoError(t, err)

	assert.Nil(t, env.SplitPlainTail(2), "a history with tool calls is not plain and must not be split")
}

func TestSplitPlainTailNeedsEnoughMessages(t *testing.T) {
	env := plainConversation(t, 2)

	assert.Nil(t, env.SplitPlainTail(2))
}

func TestSummaryPayloadCarriesTextAsOneUserMessage(t *testing.T) {
	env := plainConversation(t, 3)

	payload := env.SummaryPayload("the reduced history")

	require.NotNil(t, payload)
	messages := gjson.GetBytes(payload.body, "messages").Array()
	require.Len(t, messages, 1)
	assert.Equal(t, "user", messages[0].Get("role").String())
	assert.Equal(t, "the reduced history", messages[0].Get("content").String())
}

func TestSplitSummaryPayloadDividesText(t *testing.T) {
	env := plainConversation(t, 3)
	payload := env.SummaryPayload(strings.Repeat("word ", 100))

	chunks := payload.SplitSummaryPayload(2)

	require.Len(t, chunks, 2)
	total := 0
	for _, chunk := range chunks {
		messages := gjson.GetBytes(chunk.body, "messages").Array()
		require.Len(t, messages, 1)
		total += len(messages[0].Get("content").String())
	}
	assert.Equal(t, len(strings.Repeat("word ", 100)), total, "the split keeps every character")
}

func TestSplitSummaryPayloadNeedsASingleUserMessage(t *testing.T) {
	env := plainConversation(t, 3)

	assert.Nil(t, env.SplitSummaryPayload(2))
}
