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
	inner       http.ResponseWriter
	framing     sse.Scanner
	buf         bytes.Buffer
	withheld    bytes.Buffer
	complete    int
	outputBytes int
	frameOutput bool
	frameKnown  bool
	status      int
	released    bool
	passed      bool
	ended       bool
	overflowed  bool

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
	if h.released {
		return h.passThrough(p)
	}
	if h.overflowed {
		return len(p), nil
	}
	h.buf.Write(p)
	h.withheld.Write(p)
	h.classifyFrame()
	h.scan()
	if h.passed {
		return len(p), h.release()
	}
	held := h.heldOutput()
	if held > streamOutputGateCap {
		h.overflowed = true
		h.withheld.Reset()
		h.buf.Reset()
		h.framing.Reset()
		return len(p), nil
	}
	if h.withheld.Len()-held > streamOutputGateCap {
		return len(p), h.release()
	}
	return len(p), nil
}

func (h *ResponsesRequiredToolHold) passThrough(p []byte) (int, error) {
	h.buf.Write(p)
	h.scan()
	if h.buf.Len() > streamOutputGateCap {
		h.buf.Reset()
		h.framing.Reset()
	}
	return h.inner.Write(p)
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
		h.observeEvent(h.buf.Bytes(), h.buf.Len())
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
	h.buf.Reset()
	h.framing.Reset()
	h.frameKnown = false
	h.frameOutput = false
	out := h.withheld.Bytes()
	h.withheld.Reset()
	h.complete, h.outputBytes = 0, 0
	if len(out) == 0 {
		return nil
	}
	written, err := h.inner.Write(out)
	if err == nil && written != len(out) {
		err = io.ErrShortWrite
	}
	return err
}

func (h *ResponsesRequiredToolHold) classifyFrame() {
	if h.frameKnown || h.buf.Len() == 0 {
		return
	}
	kind := frameKind(h.buf.Bytes())
	if kind == "" {
		return
	}
	h.frameKnown = true
	h.frameOutput = !responsesReasoningTypes[kind]
}

func (h *ResponsesRequiredToolHold) scan() {
	for {
		event, n := h.framing.Next(h.buf.Bytes())
		if n == 0 {
			return
		}
		h.observeEvent(event, n)
		h.buf.Next(n)
		h.frameKnown = false
		h.classifyFrame()
	}
}

func (h *ResponsesRequiredToolHold) heldOutput() int {
	if h.frameKnown && !h.frameOutput {
		return h.outputBytes
	}
	return h.outputBytes + h.withheld.Len() - h.complete
}

func (h *ResponsesRequiredToolHold) observeEvent(event []byte, consumed int) {
	h.complete += consumed
	eventType, payload := sse.ParseJSONEvent(event)
	if !ingress.CompleteTailPayload(payload) {
		return
	}
	if output, reasoning := translate.ResponsesProgress(payload); output {
		h.outputBytes += consumed
		h.markOutputProgress()
	} else if reasoning {
		h.markReasoningProgress()
	}
	kind := jsonpath.GetBytes(payload, "type").String()
	if kind == "" {
		kind = string(eventType)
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

func frameKind(head []byte) string {
	if len(head) > 256 {
		head = head[:256]
	}
	if i := bytes.Index(head, []byte(`"type":"`)); i >= 0 {
		rest := head[i+len(`"type":"`):]
		if j := bytes.IndexByte(rest, '"'); j >= 0 {
			return string(rest[:j])
		}
	}
	if rest, ok := bytes.CutPrefix(head, []byte("event: ")); ok {
		if j := bytes.IndexAny(rest, "\r\n"); j >= 0 {
			return string(rest[:j])
		}
	}
	return ""
}

var responsesReasoningTypes = map[string]bool{
	"response.reasoning_summary_text.delta": true,
	"response.reasoning_text.delta":         true,
}

var (
	_ http.ResponseWriter              = (*ResponsesRequiredToolHold)(nil)
	_ http.Flusher                     = (*ResponsesRequiredToolHold)(nil)
	_ providers.OutputProgressArmer    = (*ResponsesRequiredToolHold)(nil)
	_ providers.ReasoningProgressArmer = (*ResponsesRequiredToolHold)(nil)
)
