package dispatch

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"weave-os/router/internal/ingress"
	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/translate"
)

type ResponsesRequiredToolHold struct {
	inner      http.ResponseWriter
	framing    sse.Scanner
	buf        bytes.Buffer
	withheld   bytes.Buffer
	status     int
	released   bool
	passed     bool
	ended      bool
	overflowed bool

	onOutputProgress    func()
	onReasoningProgress func()
}

func NewResponsesRequiredToolHold(inner http.ResponseWriter) *ResponsesRequiredToolHold {
	return &ResponsesRequiredToolHold{inner: inner}
}

func (h *ResponsesRequiredToolHold) Header() http.Header { return h.inner.Header() }

func (h *ResponsesRequiredToolHold) WriteHeader(status int) {
	if h.released {
		h.inner.WriteHeader(status)
		return
	}
	h.status = status
}

func (h *ResponsesRequiredToolHold) Write(p []byte) (int, error) {
	h.buf.Write(p)
	for {
		event, n := h.framing.Next(h.buf.Bytes())
		if n == 0 {
			break
		}
		h.observeEvent(event)
		h.buf.Next(n)
	}
	if h.buf.Len() > streamOutputGateCap {
		h.overflowed = true
		h.buf.Reset()
		h.framing.Reset()
	}
	if h.released {
		return h.inner.Write(p)
	}
	if h.overflowed || !h.passed && h.withheld.Len()+len(p) > streamOutputGateCap {
		h.overflowed = true
		h.withheld.Reset()
		return len(p), nil
	}
	h.withheld.Write(p)
	if h.passed {
		return len(p), h.release()
	}
	return len(p), nil
}

func (h *ResponsesRequiredToolHold) Flush() {
	if !h.released {
		return
	}
	if f, ok := h.inner.(http.Flusher); ok {
		f.Flush()
	}
}

func (h *ResponsesRequiredToolHold) ArmOutputProgress(mark func()) bool {
	h.onOutputProgress = mark
	return true
}

func (h *ResponsesRequiredToolHold) ArmReasoningProgress(mark func()) bool {
	h.onReasoningProgress = mark
	return true
}

func (h *ResponsesRequiredToolHold) markOutputProgress() {
	if h.onOutputProgress != nil {
		h.onOutputProgress()
	}
}

func (h *ResponsesRequiredToolHold) markReasoningProgress() {
	if h.onReasoningProgress != nil {
		h.onReasoningProgress()
	}
}

func (h *ResponsesRequiredToolHold) Finalize(upstreamErr error) error {
	if h.buf.Len() > 0 {
		h.observeEvent(h.buf.Bytes())
		h.buf.Reset()
		h.framing.Reset()
	}
	if h.overflowed {
		return ErrRequiredToolHoldOverflow
	}
	if upstreamErr != nil {
		return upstreamErr
	}
	if h.released {
		return nil
	}
	if h.passed {
		return h.release()
	}
	if h.ended || h.withheld.Len() > 0 {
		return ErrRequiredToolOmitted
	}
	return nil
}

func (h *ResponsesRequiredToolHold) release() error {
	h.released = true
	if h.status != 0 {
		h.inner.WriteHeader(h.status)
		h.status = 0
	}
	out := h.withheld.Bytes()
	h.withheld.Reset()
	if len(out) == 0 {
		return nil
	}
	written, err := h.inner.Write(out)
	if err == nil && written != len(out) {
		err = io.ErrShortWrite
	}
	return err
}

func (h *ResponsesRequiredToolHold) observeEvent(event []byte) {
	eventType, payload := sse.ParseJSONEvent(event)
	if !ingress.CompleteTailPayload(payload) {
		return
	}
	kind := jsonpath.GetBytes(payload, "type").String()
	if kind == "" {
		kind = string(eventType)
	}
	if output, reasoning := translate.ResponsesProgress(payload); output {
		h.markOutputProgress()
	} else if reasoning {
		h.markReasoningProgress()
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		item := jsonpath.GetBytes(payload, "item")
		h.passed = h.passed || responsesItemIsToolCall(item) || responsesItemIsRefusal(item)
	case "response.refusal.delta", "response.refusal.done":
		h.passed = true
	case "response.completed", "response.incomplete":
		h.ended = true
		h.passed = h.passed || responsesOutputEndsHold(jsonpath.GetBytes(payload, "response.output"))
	case "response.failed", ingress.StreamErrorEvent:
		h.passed = true
	}
}

func responsesOutputEndsHold(output jsonpath.Result) bool {
	found := false
	output.ForEach(func(_, item jsonpath.Result) bool {
		if responsesItemIsToolCall(item) || responsesItemIsRefusal(item) {
			found = true
			return false
		}
		return true
	})
	return found
}

func responsesItemIsToolCall(item jsonpath.Result) bool {
	return strings.HasSuffix(item.Get("type").String(), "_call") || item.Get("call_id").String() != ""
}

func responsesItemIsRefusal(item jsonpath.Result) bool {
	found := false
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if part.Get("type").String() == "refusal" {
			found = true
			return false
		}
		return true
	})
	return found
}

var (
	_ http.ResponseWriter              = (*ResponsesRequiredToolHold)(nil)
	_ http.Flusher                     = (*ResponsesRequiredToolHold)(nil)
	_ providers.OutputProgressArmer    = (*ResponsesRequiredToolHold)(nil)
	_ providers.ReasoningProgressArmer = (*ResponsesRequiredToolHold)(nil)
)
