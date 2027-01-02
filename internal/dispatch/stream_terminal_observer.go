package dispatch

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/translate"
)

type NativeStreamProtocol uint8

const (
	NativeStreamAnthropic NativeStreamProtocol = iota
	NativeStreamOpenAIChat
	NativeNonStreamAnthropic
	NativeNonStreamOpenAIChat
)

const (
	anthropicMessageStartEvent = "message_start"
	anthropicMessageStopEvent  = "message_stop"
	streamOutputGateCap        = 1 << 20
)

type StreamTerminalObserver struct {
	inner           http.ResponseWriter
	protocol        NativeStreamProtocol
	buf             bytes.Buffer
	withheld        bytes.Buffer
	framing         sse.Scanner
	state           ingress.StreamTerminalState
	openChoices     map[int64]struct{}
	finishedChoices map[int64]struct{}
	markReasoning   func()
	status          int
	released        bool
	hasOutput       bool
	requireToolCall bool
	holdOverflow    bool
	wellFormed      bool
	deliveryErr     error
	completeBytes   int
	outputBytes     int
	frameKind       uint8

	recoverChatError bool
	chatErr          error
}

func NewStreamTerminalObserver(inner http.ResponseWriter, protocol NativeStreamProtocol) *StreamTerminalObserver {
	return &StreamTerminalObserver{inner: inner, protocol: protocol}
}

func (o *StreamTerminalObserver) Header() http.Header { return o.inner.Header() }

func (o *StreamTerminalObserver) WriteHeader(status int) {
	if o.released {
		o.inner.WriteHeader(status)
		return
	}
	o.status = status
}

func (o *StreamTerminalObserver) Write(p []byte) (int, error) {
	if o.protocol == NativeNonStreamOpenAIChat {
		if !o.released && len(p) <= providers.MaxBufferedErrorBytes-o.withheld.Len() {
			return o.withheld.Write(p)
		}
		if err := o.release(); err != nil {
			return 0, err
		}
		return o.inner.Write(p)
	}
	o.state.NoteWrite(p)
	o.buf.Write(p)
	if !o.released && !o.holdOverflow {
		o.withheld.Write(p)
	}
	for {
		event, n := o.framing.Next(o.buf.Bytes())
		if n == 0 {
			break
		}
		o.observeEvent(event, n)
		o.buf.Next(n)
	}
	if o.buf.Len() > o.carryCap() {
		o.buf.Reset()
		o.framing.Reset()
	}
	if !o.released {
		if o.chatErr != nil {
			return 0, o.chatErr
		}
		if o.holdOverflow || o.holdsRequiredTool() {
			return len(p), nil
		}
		if !o.hasOutput && o.withheld.Len() <= streamOutputGateCap {
			return len(p), nil
		}
		if err := o.release(); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	return o.inner.Write(p)
}

func (o *StreamTerminalObserver) Flush() {
	if !o.released {
		return
	}
	if f, ok := o.inner.(http.Flusher); ok {
		f.Flush()
	}
}

func (o *StreamTerminalObserver) ArmOutputProgress(mark func()) bool {
	arm, ok := o.inner.(providers.OutputProgressArmer)
	if !ok {
		return false
	}
	return arm.ArmOutputProgress(mark)
}

func (o *StreamTerminalObserver) ArmReasoningProgress(mark func()) bool {
	if o.protocol == NativeStreamOpenAIChat {
		o.markReasoning = mark
		return true
	}
	arm, ok := o.inner.(providers.ReasoningProgressArmer)
	if !ok {
		return false
	}
	return arm.ArmReasoningProgress(mark)
}

func (o *StreamTerminalObserver) Finalize() error {
	streamErr, deliveryErr := o.FinalizeWithDeliveryOutcome()
	if streamErr != nil {
		return streamErr
	}
	return deliveryErr
}

func (o *StreamTerminalObserver) FinalizeWithDeliveryOutcome() (streamErr, deliveryErr error) {
	if o.deliveryErr != nil {
		return nil, o.deliveryErr
	}
	streamErr, deliveryErr = o.finalize()
	o.deliveryErr = deliveryErr
	return streamErr, deliveryErr
}

func (o *StreamTerminalObserver) finalize() (streamErr, deliveryErr error) {
	if o.protocol == NativeNonStreamOpenAIChat {
		if !o.released && (o.status == http.StatusOK || o.status == 0 && o.withheld.Len() > 0) {
			if err := chatCompletionFailure(o.withheld.Bytes(), o.Header()); err != nil {
				return err, nil
			}
		}
		return nil, o.release()
	}
	if o.protocol == NativeNonStreamAnthropic {
		return o.finalizeNonStream()
	}
	ending := o.acceptTail()
	if o.protocol == NativeStreamOpenAIChat && len(o.finishedChoices) > 0 && len(o.openChoices) == 0 {
		o.state.MarkEnded()
	}
	streamErr, deliveryErr = o.releaseAtEOF()
	if streamErr != nil || deliveryErr != nil || ending == "" {
		return streamErr, deliveryErr
	}
	written, err := o.inner.Write([]byte(ending))
	if err == nil && written != len(ending) {
		err = io.ErrShortWrite
	}
	if err == nil {
		o.Flush()
	}
	return streamErr, err
}

func (o *StreamTerminalObserver) finalizeNonStream() (streamErr, deliveryErr error) {
	if o.released {
		return nil, nil
	}
	if nativeBodyIsWellFormed(o.protocol, o.withheld.Bytes()) && !nativeBodyHasUsableOutput(o.protocol, o.withheld.Bytes()) {
		return providers.ErrUpstreamEmptyCompletion, nil
	}
	if err := o.release(); err != nil {
		return nil, err
	}
	return nil, nil
}

func (o *StreamTerminalObserver) releaseAtEOF() (streamErr, deliveryErr error) {
	if o.chatErr != nil {
		return o.chatErr, nil
	}
	if o.holdOverflow {
		return ErrRequiredToolHoldOverflow, nil
	}
	stateErr := o.state.Err()
	if o.released {
		return stateErr, nil
	}
	if !o.hasOutput {
		o.wellFormed = o.wellFormed || nativeBodyIsWellFormed(o.protocol, o.withheld.Bytes())
		if o.wellFormed && !o.bodyHasUsableOutput(o.withheld.Bytes()) {
			if stateErr == nil {
				if o.requireToolCall {
					return ErrRequiredToolOmitted, nil
				}
				return providers.ErrUpstreamEmptyCompletion, nil
			}
			return stateErr, nil
		}
	}
	if err := o.release(); err != nil {
		return nil, err
	}
	return stateErr, nil
}

func (o *StreamTerminalObserver) release() error {
	if o.released {
		return nil
	}
	o.released = true
	if o.status != 0 {
		o.inner.WriteHeader(o.status)
		o.status = 0
	}
	if o.withheld.Len() == 0 {
		return nil
	}
	written, err := o.inner.Write(o.withheld.Bytes())
	if err == nil && written != len(o.withheld.Bytes()) {
		err = io.ErrShortWrite
	}
	o.withheld.Reset()
	o.deliveryErr = err
	return err
}

func (o *StreamTerminalObserver) acceptTail() string {
	rest := o.buf.Bytes()
	if len(rest) == 0 {
		return ""
	}
	o.buf.Reset()
	o.framing.Reset()
	eventType, payload := sse.ParseJSONEvent(rest)
	if !ingress.CompleteTailPayload(payload) {
		o.state.NoteFrame(rest, eventType, payload)
		return ""
	}
	o.observeEvent(rest, len(rest))
	switch {
	case bytes.HasSuffix(rest, []byte("\r\n")):
		return "\r\n"
	case bytes.HasSuffix(rest, []byte("\n")):
		return "\n"
	case bytes.HasSuffix(rest, []byte("\r")):
		return "\n\r\n"
	default:
		return "\n\n"
	}
}

func (o *StreamTerminalObserver) observeEvent(event []byte, consumed int) {
	o.noteRequiredToolFrame(consumed)
	eventType, payload := sse.ParseJSONEvent(event)
	o.state.NoteFrame(event, eventType, payload)
	if !o.released && !o.hasOutput {
		o.wellFormed = o.wellFormed || nativeEventIsWellFormed(o.protocol, string(eventType), payload)
		o.hasOutput = o.eventHasUsableOutput(string(eventType), payload, consumed)
	}
	switch o.protocol {
	case NativeStreamAnthropic:
		kind := string(eventType)
		if kind == "" {
			kind = jsonpath.GetBytes(payload, "type").String()
		}
		switch kind {
		case anthropicMessageStartEvent:
			o.state.MarkStarted()
		case anthropicMessageStopEvent, ingress.StreamErrorEvent:
			if !jsonpath.ValidBytes(payload) {
				return
			}
			terminal := jsonpath.ParseBytes(payload)
			if terminal.IsObject() && terminal.Get("type").Str == kind {
				o.state.MarkEnded()
			}
		}
	case NativeStreamOpenAIChat:
		o.observeChatFrame(payload)
	}
}

func (o *StreamTerminalObserver) observeChatDone() {
	o.wellFormed = o.wellFormed || errors.Is(o.state.Err(), translate.ErrStreamEmpty)
	o.state.MarkEnded()
}

func (o *StreamTerminalObserver) observeChatChoices(frame jsonpath.Result) {
	choices := frame.Get("choices")
	if !choices.IsArray() {
		return
	}
	malformed := false
	choices.ForEach(func(_, choice jsonpath.Result) bool {
		if !choice.IsObject() {
			malformed = true
			return false
		}
		return true
	})
	if malformed {
		return
	}
	choices.ForEach(func(_, choice jsonpath.Result) bool {
		index := choice.Get("index").Int()
		finishReason := choice.Get("finish_reason")
		if finishReason.Type == jsonpath.String && finishReason.Str != "" {
			if o.finishedChoices == nil {
				o.finishedChoices = make(map[int64]struct{})
			}
			o.finishedChoices[index] = struct{}{}
			delete(o.openChoices, index)
			return true
		}
		if _, finished := o.finishedChoices[index]; !finished {
			if o.openChoices == nil {
				o.openChoices = make(map[int64]struct{})
			}
			o.openChoices[index] = struct{}{}
		}
		return true
	})
}

func nativeEventIsWellFormed(protocol NativeStreamProtocol, eventType string, payload []byte) bool {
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
		return kind == anthropicMessageStartEvent && root.Get("message.content").Exists()
	case NativeStreamOpenAIChat:
		return root.Get("choices").IsArray()
	default:
		return false
	}
}

func nativeBodyIsWellFormed(protocol NativeStreamProtocol, body []byte) bool {
	if !jsonpath.ValidBytes(body) {
		return false
	}
	root := jsonpath.ParseBytes(body)
	switch protocol {
	case NativeStreamAnthropic, NativeNonStreamAnthropic:
		return root.Get("type").String() == "message" && root.Get("content").Exists()
	case NativeStreamOpenAIChat:
		return root.Get("choices").IsArray()
	default:
		return false
	}
}

func nativeEventHasUsableOutput(protocol NativeStreamProtocol, eventType string, payload []byte, markReasoning func()) bool {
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
			return anthropicBlockHasUsableOutput(root.Get("content_block"))
		case "content_block_delta":
			return anthropicDeltaHasUsableOutput(root.Get("delta"))
		case "message_delta":
			return root.Get("delta.stop_reason").String() == "refusal"
		default:
			return false
		}
	case NativeStreamOpenAIChat:
		found := false
		root.Get("choices").ForEach(func(_, choice jsonpath.Result) bool {
			delta := choice.Get("delta")
			if markReasoning != nil && (delta.Get("reasoning_content").Str != "" || delta.Get("reasoning").Str != "") {
				markReasoning()
			}
			if choice.Get("finish_reason").Str == "content_filter" || chatMessageHasUsableOutput(delta) {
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

func nativeBodyHasUsableOutput(protocol NativeStreamProtocol, body []byte) bool {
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
			if anthropicBlockHasUsableOutput(block) {
				found = true
				return false
			}
			return true
		})
		return found
	case NativeStreamOpenAIChat:
		found := false
		root.Get("choices").ForEach(func(_, choice jsonpath.Result) bool {
			message := choice.Get("message")
			if chatMessageHasUsableOutput(message) || message.Get("reasoning_content").String() != "" {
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

func anthropicBlockHasUsableOutput(block jsonpath.Result) bool {
	switch block.Get("type").String() {
	case "text", "tool_use", "server_tool_use":
		return block.Get("text").String() != "" || block.Get("name").String() != ""
	case "thinking":
		return block.Get("thinking").String() != "" || block.Get("signature").String() != ""
	case "redacted_thinking":
		return block.Get("data").String() != ""
	default:
		return false
	}
}

func anthropicDeltaHasUsableOutput(delta jsonpath.Result) bool {
	switch delta.Get("type").String() {
	case "text_delta":
		return delta.Get("text").String() != ""
	case "input_json_delta":
		return delta.Get("partial_json").String() != ""
	case "thinking_delta":
		return delta.Get("thinking").String() != ""
	case "signature_delta":
		return delta.Get("signature").String() != ""
	default:
		return false
	}
}

func chatMessageHasUsableOutput(message jsonpath.Result) bool {
	if chatContentHasText(message.Get("content")) ||
		message.Get("refusal").String() != "" ||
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

func chatContentHasText(content jsonpath.Result) bool {
	if content.Type == jsonpath.String {
		return strings.TrimSpace(content.Str) != ""
	}
	if !content.IsArray() {
		return false
	}
	found := false
	content.ForEach(func(_, part jsonpath.Result) bool {
		if text := part.Get("text"); text.Type == jsonpath.String && strings.TrimSpace(text.Str) != "" {
			found = true
			return false
		}
		return true
	})
	return found
}

func IsStreamTerminalMissing(err error) bool {
	return errors.Is(err, translate.ErrStreamIncomplete) || errors.Is(err, translate.ErrStreamEmpty)
}

var (
	_ http.ResponseWriter              = (*StreamTerminalObserver)(nil)
	_ http.Flusher                     = (*StreamTerminalObserver)(nil)
	_ providers.OutputProgressArmer    = (*StreamTerminalObserver)(nil)
	_ providers.ReasoningProgressArmer = (*StreamTerminalObserver)(nil)
)
