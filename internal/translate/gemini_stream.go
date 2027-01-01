package translate

import (
	"bufio"
	"bytes"
	"net/http"
	"strings"
	"time"

	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/sse"
	"weave-os/router/internal/usage"
)

type GeminiToOpenAISSETranslator struct {
	providerUsageState
	inner   http.ResponseWriter
	flusher http.Flusher
	bw      *bufio.Writer

	streaming  bool
	statusCode int
	buf        bytes.Buffer
	scanner    sse.Scanner

	model           string
	chatID          string
	created         int64
	started         bool
	closed          bool
	toolIdx         int
	finished        bool
	lifecycle       *StreamLifecycle
	toolLedger      *ToolCallLedger
	toolSourceIndex int
	pendingSig      string
	thinkSplitter   thinkTagSplitter
	ownsThinkSplit  bool

	usageSink UsageSink

	onOutputProgress func()
}

func NewGeminiToOpenAISSETranslator(w http.ResponseWriter, model string, sink UsageSink) *GeminiToOpenAISSETranslator {
	flusher, _ := w.(http.Flusher)
	return &GeminiToOpenAISSETranslator{
		inner:          w,
		flusher:        flusher,
		bw:             bufio.NewWriterSize(w, 8192),
		model:          model,
		chatID:         generateChatCmplID(),
		created:        time.Now().Unix(),
		usageSink:      sink,
		lifecycle:      NewStreamLifecycle(),
		toolLedger:     NewToolCallLedger(),
		ownsThinkSplit: true,
	}
}

func (t *GeminiToOpenAISSETranslator) WithLeadingThinkSplit(owned bool) *GeminiToOpenAISSETranslator {
	t.ownsThinkSplit = owned
	return t
}

func (t *GeminiToOpenAISSETranslator) ArmOutputProgress(mark func()) (armed bool) {
	if !t.streaming {
		return false
	}
	t.onOutputProgress = mark
	return true
}

func (t *GeminiToOpenAISSETranslator) markOutputProgress() {
	if t.onOutputProgress != nil {
		t.onOutputProgress()
	}
}

func (t *GeminiToOpenAISSETranslator) Header() http.Header {
	return t.inner.Header()
}

func (t *GeminiToOpenAISSETranslator) WriteHeader(code int) {
	t.statusCode = code
	ct := t.inner.Header().Get("Content-Type")
	t.streaming = strings.Contains(ct, "text/event-stream") && code < 400

	t.inner.Header().Del("Content-Length")
	t.inner.Header().Del("Content-Encoding")

	if t.streaming {
		t.inner.Header().Set("Content-Type", "text/event-stream")
		t.inner.WriteHeader(code)
	}
}

func (t *GeminiToOpenAISSETranslator) Write(data []byte) (int, error) {
	n := len(data)
	t.buf.Write(data)
	if !t.streaming {
		return n, nil
	}
	return n, t.processSSEBuffer()
}

func (t *GeminiToOpenAISSETranslator) Flush() {
	if !t.streaming {
		return
	}
	if t.flusher != nil {
		t.flusher.Flush()
	}
}

func (t *GeminiToOpenAISSETranslator) Finalize() error {
	if t.streaming {
		if t.closed {
			return nil
		}
		if err := t.processFinalSSETail(); err != nil {
			return err
		}
		if err := t.flushThinkSplitter(); err != nil {
			return err
		}
		if err := t.lifecycle.EOF(); err != nil {
			if t.lifecycle.OutputStarted() {
				if emitErr := t.emitStreamFailure(); emitErr != nil {
					return emitErr
				}
			}
			return err
		}
		return nil
	}

	body := t.buf.Bytes()
	if t.statusCode >= 400 {
		t.inner.Header().Set("Content-Type", "application/json")
		t.inner.WriteHeader(t.statusCode)
		_, err := t.inner.Write(GeminiToOpenAIError(body))
		return err
	}

	t.observeUsage(jsonpath.GetBytes(body, "usageMetadata"), usage.ParseGemini, t.usageSink)

	recordOutputLimit(t.usageSink, jsonpath.GetBytes(body, "candidates.0.finishReason").Str == "MAX_TOKENS")

	translated, err := geminiToOpenAIResponse(body, t.model, t.UsageFacts(), t.ownsThinkSplit)
	if err != nil {
		t.inner.Header().Set("Content-Type", "application/json")
		t.inner.WriteHeader(http.StatusBadGateway)
		_, _ = t.inner.Write([]byte(`{"error":{"message":"translation failed","type":"api_error"}}`))
		return err
	}
	t.inner.Header().Set("Content-Type", "application/json")
	t.inner.WriteHeader(t.statusCode)
	_, err = t.inner.Write(translated)
	return err
}

func (t *GeminiToOpenAISSETranslator) processSSEBuffer() error {
	for {
		event, n := t.scanner.Next(t.buf.Bytes())
		if n == 0 {
			return nil
		}
		err := t.translateEvent(event)
		t.buf.Next(n)
		if err != nil {
			return err
		}
	}
}

func (t *GeminiToOpenAISSETranslator) processFinalSSETail() error {
	if t.buf.Len() == 0 {
		return nil
	}
	event := append([]byte(nil), t.buf.Bytes()...)
	t.buf.Reset()
	t.scanner.Reset()
	return t.translateEvent(event)
}

func (t *GeminiToOpenAISSETranslator) translateEvent(raw []byte) error {
	_, data := sse.ParseJSONEvent(raw)
	if len(data) == 0 {
		return nil
	}

	candidate := jsonpath.GetBytes(data, "candidates.0")
	if parts := candidate.Get("content.parts"); parts.IsArray() {
		if err := t.translateParts(parts); err != nil {
			return err
		}
	}

	facts := t.observeUsage(jsonpath.GetBytes(data, "usageMetadata"), usage.ParseGemini, t.usageSink)
	finishReason := candidate.Get("finishReason").String()
	if finishReason != "" {
		return t.finishEvent(finishReason, facts)
	}
	if facts.Present {
		return t.emitUsageOnlyChunk(facts)
	}
	return nil
}

func (t *GeminiToOpenAISSETranslator) translateParts(parts jsonpath.Result) error {
	var emitErr error
	parts.ForEach(func(_, part jsonpath.Result) bool {
		if err := t.translatePart(part); err != nil {
			emitErr = err
			return false
		}
		return true
	})
	return emitErr
}

func (t *GeminiToOpenAISSETranslator) translatePart(part jsonpath.Result) error {
	if fc := part.Get("functionCall"); fc.Exists() {
		return t.translateFunctionCallPart(fc, part)
	}
	if text := part.Get("text"); text.Exists() && text.String() != "" {
		if sig := part.Get("thoughtSignature").String(); sig != "" && t.pendingSig == "" {
			t.pendingSig = sig
		}
		return t.feedTextDelta(text.String())
	}
	return nil
}

func (t *GeminiToOpenAISSETranslator) translateFunctionCallPart(fc, part jsonpath.Result) error {
	name := fc.Get("name").String()
	argsRaw := fc.Get("args").Raw
	if argsRaw == "" || argsRaw == "null" {
		argsRaw = "{}"
	}
	sig := part.Get("thoughtSignature").String()
	if sig == "" && t.pendingSig != "" {
		sig = t.pendingSig
	} else if sig != "" {
		t.pendingSig = sig
	}
	call := t.toolLedger.Close(t.toolSourceIndex, generateToolCallID(), name, argsRaw).Accept(nil)
	t.toolSourceIndex++
	if call.Suppression != ToolCallNotSuppressed {
		return nil
	}
	if err := t.drainThinkSplitter(); err != nil {
		return err
	}
	if err := t.emitToolCallChunk(t.toolIdx, call.ID, call.Name, call.Arguments, sig); err != nil {
		return err
	}
	t.toolIdx++
	return nil
}

func (t *GeminiToOpenAISSETranslator) finishEvent(finishReason string, facts usage.Facts) error {
	if err := t.flushThinkSplitter(); err != nil {
		return err
	}
	recordOutputLimit(t.usageSink, finishReason == "MAX_TOKENS")
	mapped := mapGeminiFinishReason(finishReason, t.toolIdx > 0)
	if err := t.emitFinalChunk(mapped, facts); err != nil {
		return err
	}
	t.finished = true
	return t.emitDone()
}

func (t *GeminiToOpenAISSETranslator) feedTextDelta(text string) error {
	if !t.ownsThinkSplit {
		return t.emitTextDelta(text)
	}
	return feedThink(&t.thinkSplitter, text, t.emitReasoningDelta, t.emitTextDelta)
}

func (t *GeminiToOpenAISSETranslator) flushThinkSplitter() error {
	if !t.ownsThinkSplit {
		return nil
	}
	return flushThink(&t.thinkSplitter, t.emitReasoningDelta, t.emitTextDelta)
}

func (t *GeminiToOpenAISSETranslator) drainThinkSplitter() error {
	if !t.ownsThinkSplit {
		return nil
	}
	return drainThinkHoldingPartialClose(&t.thinkSplitter, t.emitReasoningDelta, t.emitTextDelta)
}

func (t *GeminiToOpenAISSETranslator) emitTextDelta(text string) error {
	return t.emitDelta("content", text)
}

func (t *GeminiToOpenAISSETranslator) emitReasoningDelta(text string) error {
	return t.emitDelta("reasoning_content", text)
}

func (t *GeminiToOpenAISSETranslator) emitDelta(field, text string) error {
	if text == "" {
		return nil
	}
	if err := t.ensureStarted(); err != nil {
		return err
	}
	if err := t.lifecycle.Output(0); err != nil {
		return err
	}
	t.markOutputProgress()
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"`)
	t.bw.WriteString(field)
	t.bw.WriteString(`":`)
	sse.WriteJSONString(t.bw, text)
	t.bw.WriteString(`},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) emitToolCallChunk(idx int, callID, name, argsRaw, sig string) error {
	if err := t.ensureStarted(); err != nil {
		return err
	}
	if err := t.lifecycle.Output(0); err != nil {
		return err
	}
	t.markOutputProgress()
	id := embedSignatureInID(callID, sig)
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"tool_calls":[{"index":`)
	sse.WriteJSONInt(t.bw, int64(idx))
	t.bw.WriteString(`,"id":`)
	sse.WriteJSONString(t.bw, id)
	t.bw.WriteString(`,"type":"function","function":{"name":`)
	sse.WriteJSONString(t.bw, name)
	t.bw.WriteString(`,"arguments":`)
	sse.WriteJSONString(t.bw, argsRaw)
	t.bw.WriteString(`}}]},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) emitFinalChunk(finishReason string, facts usage.Facts) error {
	if err := t.ensureStarted(); err != nil {
		return err
	}
	if err := t.lifecycle.Terminal(); err != nil {
		return err
	}
	t.markOutputProgress()
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{},"finish_reason":`)
	sse.WriteJSONString(t.bw, finishReason)
	t.bw.WriteString(`}]`)
	if facts.Present {
		t.writeUsageJSON(facts)
	}
	t.bw.WriteString("}\n\n")
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) emitUsageOnlyChunk(facts usage.Facts) error {
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[]`)
	t.writeUsageJSON(facts)
	t.bw.WriteString("}\n\n")
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) writeUsageJSON(facts usage.Facts) {
	t.bw.WriteString(`,"usage":`)
	t.bw.Write(chatUsageJSON(facts))
}

func (t *GeminiToOpenAISSETranslator) emitDone() error {
	t.bw.WriteString("data: [DONE]\n\n")
	t.closed = true
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) ensureStarted() error {
	if t.started {
		return nil
	}
	if err := t.lifecycle.Start(); err != nil {
		return err
	}
	if err := t.lifecycle.Output(0); err != nil {
		return err
	}
	t.started = true
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) emitStreamFailure() error {
	if err := t.lifecycle.Fail(); err != nil {
		return err
	}
	t.bw.WriteString("data: {\"error\":{\"message\":\"upstream stream ended before a terminal event\",\"type\":\"api_error\"}}\n\n")
	t.closed = true
	return t.flushEvent()
}

func (t *GeminiToOpenAISSETranslator) writeChunkHeader() {
	t.bw.WriteString(`data: {"id":`)
	sse.WriteJSONString(t.bw, t.chatID)
	t.bw.WriteString(`,"object":"chat.completion.chunk","created":`)
	sse.WriteJSONInt(t.bw, t.created)
	t.bw.WriteString(`,"model":`)
	sse.WriteJSONString(t.bw, t.model)
	t.bw.WriteByte(',')
}

func (t *GeminiToOpenAISSETranslator) flushEvent() error {
	return sse.FlushWriter(t.bw, t.flusher)
}

var _ http.ResponseWriter = (*GeminiToOpenAISSETranslator)(nil)
var _ http.Flusher = (*GeminiToOpenAISSETranslator)(nil)
var _ providers.OutputProgressArmer = (*GeminiToOpenAISSETranslator)(nil)
