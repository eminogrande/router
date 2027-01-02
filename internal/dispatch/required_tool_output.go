package dispatch

import (
	"bytes"
	"fmt"

	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
)

var (
	ErrRequiredToolOmitted      = fmt.Errorf("required tool call omitted: %w", providers.ErrUpstreamEmptyCompletion)
	ErrRequiredToolHoldOverflow = fmt.Errorf("required tool hold exceeded the withhold cap: %w", ErrRequiredToolOmitted)
)

func (o *StreamTerminalObserver) RequireToolCall() {
	o.requireToolCall = true
}

func (o *StreamTerminalObserver) holdsRequiredTool() bool {
	if !o.requireToolCall || o.hasOutput {
		return false
	}
	held := o.heldRequiredToolOutput()
	if held > streamOutputGateCap {
		o.holdOverflow = true
		o.withheld.Reset()
		return true
	}
	return o.withheld.Len()-held <= streamOutputGateCap
}

func (o *StreamTerminalObserver) eventHasUsableOutput(eventType string, payload []byte, consumed int) bool {
	if !o.requireToolCall {
		return nativeEventHasUsableOutput(o.protocol, eventType, payload, o.markReasoning)
	}
	if requiredToolFrameIsAnswer(o.protocol, eventType, payload, o.markReasoning) {
		o.outputBytes += consumed
	}
	return requiredToolEventHasUsableOutput(o.protocol, eventType, payload)
}

func requiredToolFrameIsAnswer(protocol NativeStreamProtocol, eventType string, payload []byte, markReasoning func()) bool {
	if protocol == NativeStreamOpenAIChat {
		return nativeEventHasUsableOutput(protocol, eventType, payload, markReasoning)
	}
	if !jsonpath.ValidBytes(payload) {
		return false
	}
	root := jsonpath.ParseBytes(payload)
	kind := eventType
	if kind == "" {
		kind = root.Get("type").String()
	}
	switch kind {
	case "content_block_start":
		switch root.Get("content_block.type").String() {
		case "text", "tool_use", "server_tool_use":
			return true
		}
	case "content_block_delta":
		switch root.Get("delta.type").String() {
		case "text_delta", "input_json_delta":
			return true
		}
	case "message_delta":
		return root.Get("delta.stop_reason").String() == "refusal"
	}
	return false
}

const requiredToolFrameReasoning = "reasoning"

const (
	requiredToolFrameUnknown uint8 = iota
	requiredToolFrameAnswer
	requiredToolFrameReasoningKind
)

func requiredToolFrameKind(head []byte) string {
	if len(head) > 256 {
		head = head[:256]
	}
	if bytes.Contains(head, []byte(`"type":"response.reasoning`)) || bytes.Contains(head, []byte("event: response.reasoning")) {
		return requiredToolFrameReasoning
	}
	for _, field := range []string{`"reasoning_content":"`, `"reasoning":"`, `"type":"thinking_delta"`, `"type":"signature_delta"`} {
		if i := bytes.Index(head, []byte(field)); i >= 0 {
			if rest := head[i+len(field):]; len(rest) > 0 && rest[0] != '"' {
				return requiredToolFrameReasoning
			}
		}
	}
	if bytes.Contains(head, []byte(`"type":"`)) || bytes.HasPrefix(head, []byte("event: ")) {
		return "answer"
	}
	return ""
}

func (o *StreamTerminalObserver) bodyHasUsableOutput(body []byte) bool {
	if o.requireToolCall {
		return requiredToolBodyHasUsableOutput(o.protocol, body)
	}
	return nativeBodyHasUsableOutput(o.protocol, body)
}

func requiredToolEventHasUsableOutput(protocol NativeStreamProtocol, eventType string, payload []byte) bool {
	if !jsonpath.ValidBytes(payload) {
		return false
	}
	root := jsonpath.ParseBytes(payload)
	switch protocol {
	case NativeStreamAnthropic:
		kind := eventType
		if kind == "" {
			kind = root.Get("type").String()
		}
		switch kind {
		case "content_block_start":
			return requiredToolBlockHasOutput(root.Get("content_block"))
		case "message_delta":
			return root.Get("delta.stop_reason").String() == "refusal"
		default:
			return false
		}
	case NativeStreamOpenAIChat:
		found := false
		root.Get("choices").ForEach(func(_, choice jsonpath.Result) bool {
			if requiredToolChoiceHasOutput(choice, "delta") {
				found = true
				return false
			}
			return true
		})
		return found
	default:
		return false
	}
}

func requiredToolBodyHasUsableOutput(protocol NativeStreamProtocol, body []byte) bool {
	if !jsonpath.ValidBytes(body) {
		return false
	}
	root := jsonpath.ParseBytes(body)
	switch protocol {
	case NativeStreamAnthropic, NativeNonStreamAnthropic:
		if root.Get("stop_reason").String() == "refusal" {
			return true
		}
		found := false
		root.Get("content").ForEach(func(_, block jsonpath.Result) bool {
			if requiredToolBlockHasOutput(block) {
				found = true
				return false
			}
			return true
		})
		return found
	case NativeStreamOpenAIChat:
		found := false
		root.Get("choices").ForEach(func(_, choice jsonpath.Result) bool {
			if requiredToolChoiceHasOutput(choice, "message") {
				found = true
				return false
			}
			return true
		})
		return found
	default:
		return false
	}
}

func requiredToolBlockHasOutput(block jsonpath.Result) bool {
	switch block.Get("type").String() {
	case "tool_use", "server_tool_use":
		return block.Get("name").String() != ""
	default:
		return false
	}
}

func requiredToolChoiceHasOutput(choice jsonpath.Result, node string) bool {
	if choice.Get("finish_reason").Str == "content_filter" {
		return true
	}
	message := choice.Get(node)
	if message.Get("refusal").String() != "" ||
		message.Get("function_call.name").String() != "" || message.Get("function_call.arguments").String() != "" {
		return true
	}
	found := false
	message.Get("tool_calls").ForEach(func(_, call jsonpath.Result) bool {
		if call.Get("function.name").String() != "" || call.Get("function.arguments").String() != "" {
			found = true
			return false
		}
		return true
	})
	return found
}

func (o *StreamTerminalObserver) carryCap() int {
	if o.requireToolCall && !o.released {
		return streamOutputGateCap
	}
	return streamCutCarryCap
}

func (o *StreamTerminalObserver) classifyFrame() {
	if o.frameKind != requiredToolFrameUnknown || o.buf.Len() == 0 {
		return
	}
	if kind := requiredToolFrameKind(o.buf.Bytes()); kind != "" {
		o.frameKind = requiredToolFrameAnswer
		if kind == requiredToolFrameReasoning {
			o.frameKind = requiredToolFrameReasoningKind
		}
	}
}

func (o *StreamTerminalObserver) heldRequiredToolOutput() int {
	o.classifyFrame()
	if o.frameKind == requiredToolFrameReasoningKind {
		return o.outputBytes
	}
	return o.outputBytes + o.withheld.Len() - o.completeBytes
}

func (o *StreamTerminalObserver) noteRequiredToolFrame(consumed int) {
	if o.requireToolCall && !o.released && !o.hasOutput {
		o.completeBytes += consumed
		o.frameKind = requiredToolFrameUnknown
	}
}
