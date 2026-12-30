package translate

import (
	"strings"

	"weave-os/router/internal/jsonpath"
)

func (e *RequestEnvelope) OverflowHistory() (*RequestEnvelope, func(string) *RequestEnvelope) {
	raw := rawMessageList(jsonpath.GetBytes(e.body, "messages").Array())
	first, start, end, ok := e.overflowRun()
	if !ok {
		return nil, nil
	}
	input := e.deriveWithMessages(append([]string{raw[first]}, raw[start:end]...))
	return input, func(summary string) *RequestEnvelope {
		if strings.TrimSpace(summary) == "" {
			return nil
		}
		block := openAIAssistantSummaryMessage(summary)
		if e.format == FormatAnthropic {
			block = anthropicAssistantSummaryBlock(summary)
		}
		return e.deriveWithMessages(append(append(raw[:start:start], block), raw[end:]...))
	}
}

func (e *RequestEnvelope) overflowRun() (first, start, end int, ok bool) {
	messages := jsonpath.GetBytes(e.body, "messages").Array()
	first, last := -1, -1
	for i, message := range messages {
		if isTextBearingUserMessage(message, e.format) {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if last <= first+1 {
		return 0, 0, 0, false
	}
	largest := 0
	for i, left, size := first+1, first+1, 0; i < last; i++ {
		if !plainHistoryMessage(messages[i]) {
			left, size = i+1, 0
			continue
		}
		size += len(messages[i].Raw)
		if size > largest {
			start, end, largest = left, i+1, size
		}
	}
	if largest == 0 {
		return 0, 0, 0, false
	}
	return first, start, end, true
}

func rawMessageList(messages []jsonpath.Result) []string {
	raw := make([]string, len(messages))
	for i, message := range messages {
		raw[i] = message.Raw
	}
	return raw
}

func (e *RequestEnvelope) deriveWithMessages(messages []string) *RequestEnvelope {
	out := &RequestEnvelope{body: e.body, format: e.format, threadDiscriminator: e.threadDiscriminator}
	if out.setMessages(messages, 1) == 0 {
		return nil
	}
	return out
}

func plainHistoryMessage(message jsonpath.Result) bool {
	role := message.Get("role").Str
	if role != "user" && role != "assistant" || message.Get("tool_calls").Exists() || message.Get("function_call").Exists() {
		return false
	}
	content := message.Get("content")
	if content.Type == jsonpath.String {
		return true
	}
	if !content.IsArray() {
		return false
	}
	for _, block := range content.Array() {
		if block.Get("type").Str != "text" {
			return false
		}
	}
	return true
}
