package dispatch

import (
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
	if o.withheld.Len() > streamOutputGateCap {
		o.holdOverflow = true
		o.withheld.Reset()
	}
	return true
}

func (o *StreamTerminalObserver) eventHasUsableOutput(eventType string, payload []byte) bool {
	if o.requireToolCall {
		if o.protocol == NativeStreamOpenAIChat {
			nativeEventHasUsableOutput(o.protocol, eventType, payload, o.markReasoning)
		}
		return requiredToolEventHasUsableOutput(o.protocol, eventType, payload)
	}
	return nativeEventHasUsableOutput(o.protocol, eventType, payload, o.markReasoning)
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
