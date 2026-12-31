package translate

import (
	"net/http"

	"weave-os/router/internal/providers"
)

type terminalStreamFailure struct {
	code    string
	message string
}

func SetTerminalStreamFailure(w any, code, message string) {
	if w == nil || code == "" {
		return
	}
	if setter, ok := w.(interface {
		setTerminalStreamFailure(code, message string)
	}); ok {
		setter.setTerminalStreamFailure(code, message)
	}
}

func classifiedOpenAIStreamFailureBody(f *terminalStreamFailure) []byte {
	jw := newJSONWriter()
	jw.Obj()
	jw.Key("error")
	jw.Obj()
	jw.Key("code")
	jw.Str(f.code)
	jw.Key("message")
	jw.Str(f.message)
	jw.Key("type")
	jw.Str("api_error")
	jw.EndObj()
	jw.EndObj()
	return jw.Bytes()
}

func classifiedAnthropicStreamFailureBody(f *terminalStreamFailure) []byte {
	jw := newJSONWriter()
	jw.Obj()
	jw.Key("type")
	jw.Str("error")
	jw.Key("error")
	jw.Obj()
	jw.Key("type")
	jw.Str("api_error")
	jw.Key("code")
	jw.Str(f.code)
	jw.Key("message")
	jw.Str(f.message)
	jw.EndObj()
	jw.EndObj()
	return jw.Bytes()
}

func (t *SSETranslator) setTerminalStreamFailure(code, message string) {
	t.terminalFailure = &terminalStreamFailure{code: code, message: message}
}
func (t *SSETranslator) emitStreamFailure() error {
	if err := t.lifecycle.Fail(); err != nil {
		return err
	}
	if f := t.terminalFailure; f != nil {
		t.bw.WriteString("data: ")
		t.bw.Write(classifiedOpenAIStreamFailureBody(f))
		t.bw.WriteString("\n\n")
		return t.flushEvent()
	}
	t.bw.WriteString("data: {\"error\":{\"message\":\"upstream stream ended before a terminal event\",\"type\":\"api_error\"}}\n\n")
	return t.flushEvent()
}
func (t *AnthropicSSETranslator) setTerminalStreamFailure(code, message string) {
	t.terminalFailure = &terminalStreamFailure{code: code, message: message}
}
func (t *AnthropicSSETranslator) emitIncompleteErrorEvent() error {
	if err := t.lifecycle.Fail(); err != nil {
		return err
	}
	if f := t.terminalFailure; f != nil {
		t.bw.WriteString("event: error\ndata: ")
		t.bw.Write(classifiedAnthropicStreamFailureBody(f))
		t.bw.WriteString("\n\n")
		t.closed = true
		return t.flushEvent()
	}
	t.bw.WriteString("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream ended before a terminal event\"}}\n\n")
	t.closed = true
	return t.flushEvent()
}
func (t *ResponsesToOpenAIChatWriter) setTerminalStreamFailure(code, message string) {
	t.classifiedTerminalFailure = &terminalStreamFailure{code: code, message: message}
}
func (t *ResponsesToOpenAIChatWriter) emitIncompleteStreamError() error {
	if f := t.classifiedTerminalFailure; f != nil && t.lifecycle.OutputStarted() {
		t.terminalFailure = &providers.UpstreamErrorResponse{
			Status: http.StatusBadGateway,
			Body:   classifiedOpenAIStreamFailureBody(f),
		}
		if err := t.lifecycle.Fail(); err != nil {
			return err
		}
		t.bw.WriteString("data: ")
		t.bw.Write(classifiedOpenAIStreamFailureBody(f))
		t.bw.WriteString("\n\n")
		if err := t.flushEvent(); err != nil {
			return err
		}
		t.closed = true
		return nil
	}
	return t.emitStreamError("api_error", "upstream stream ended before a terminal event")
}
func (t *ResponsesToOpenAIChatWriter) emitStreamError(errType, msg string) error {
	t.terminalFailure = &providers.UpstreamErrorResponse{
		Status: responsesFailureStatus(errType),
		Body:   openAIErrorBody(errType, msg),
	}
	if t.lifecycle.State() == StreamStarted {
		if err := t.lifecycle.Fail(); err != nil {
			return err
		}
	}
	if !t.lifecycle.OutputStarted() {
		t.closed = true
		return &providers.UpstreamErrorResponse{
			Status: responsesFailureStatus(errType),
			Body:   openAIErrorBody(errType, msg),
		}
	}
	t.bw.WriteString("data: ")
	t.bw.Write(openAIErrorBody(errType, msg))
	t.bw.WriteString("\n\n")
	if err := t.flushEvent(); err != nil {
		return err
	}
	t.closed = true
	return nil
}
func (t *ResponsesToAnthropicWriter) setTerminalStreamFailure(code, message string) {
	t.classifiedTerminalFailure = &terminalStreamFailure{code: code, message: message}
}
func (t *ResponsesToAnthropicWriter) emitIncompleteStreamErrorEvent() error {
	f := t.classifiedTerminalFailure
	if f == nil || !t.lifecycle.OutputStarted() {
		return t.emitStreamErrorEvent("api_error", "upstream stream ended before a terminal event")
	}
	if t.lifecycle.State() == StreamStarted {
		if err := t.lifecycle.Fail(); err != nil {
			return err
		}
	}
	t.bw.WriteString("event: error\ndata: ")
	t.bw.Write(classifiedAnthropicStreamFailureBody(f))
	t.bw.WriteString("\n\n")
	if err := t.flushEvent(); err != nil {
		return err
	}
	t.closed = true
	return nil
}
func (t *ResponsesToAnthropicWriter) emitStreamErrorEvent(errType, msg string) error {
	if t.lifecycle.State() == StreamStarted {
		if err := t.lifecycle.Fail(); err != nil {
			return err
		}
	}
	if !t.lifecycle.OutputStarted() {
		t.closed = true
		return &providers.UpstreamErrorResponse{
			Status: responsesFailureStatus(errType),
			Body:   responsesErrorBody(errType, msg),
		}
	}
	t.bw.WriteString("event: error\ndata: ")
	t.bw.Write(responsesError(errType, msg))
	t.bw.WriteString("\n\n")
	if err := t.flushEvent(); err != nil {
		return err
	}
	t.closed = true
	return nil
}
