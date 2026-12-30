package translate

import (
	"strings"

	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/sse"
)

func (t *ResponsesWriter) feedThinkContent(content string) error {
	t.thinkFed = true
	return feedThink(&t.thinkSplitter, content, t.appendThinkSegment, t.appendProseSegment)
}

func (t *ResponsesWriter) appendThinkSegment(seg string) error {
	if seg == "" {
		return nil
	}
	t.pendingReasoning.WriteString(seg)
	return nil
}

func (t *ResponsesWriter) appendProseSegment(seg string) error {
	if seg == "" {
		return nil
	}
	t.hasUpstreamOutput = true
	return t.appendText(seg)
}

func (t *ResponsesWriter) flushThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	t.thinkFed = false
	return flushThink(&t.thinkSplitter, t.appendThinkSegment, t.appendProseSegment)
}

func (t *ResponsesWriter) routeChatDeltaContent(delta jsonpath.Result) error {
	content := delta.Get("content")
	if content.Type == jsonpath.String && content.Str != "" {
		return t.feedThinkContent(content.Str)
	}
	if !content.IsArray() {
		return nil
	}
	for _, part := range content.Array() {
		if part.Get("text").Type != jsonpath.String || part.Get("text").Str == "" {
			continue
		}
		if err := t.feedThinkContent(part.Get("text").Str); err != nil {
			return err
		}
	}
	return nil
}

func (t *ResponsesWriter) completeStreamedTurn() error {
	if t.completedEmitted || t.finishReason == "" {
		return nil
	}
	if err := t.flushThinkSplitter(); err != nil {
		return err
	}
	if err := t.closeOpenItems(); err != nil {
		return err
	}
	if !responsesHasOutputOrCap(t.hasUpstreamOutput, t.finishReason) {
		return emptyCompletionOpenAIError()
	}
	if err := t.lifecycle.Terminal(); err != nil {
		return err
	}
	t.completedEmitted = true
	return t.emitCompleted()
}

func (t *ResponsesToAnthropicWriter) appendThinkSegment(oi int, seg string) error {
	if seg == "" {
		return nil
	}
	if idx, ok := t.itemBlocks[oi]; ok && t.itemKind[oi] != "thinking" {
		return t.emitContentBlockDeltaText(idx, seg)
	}
	idx, err := t.openBlock(oi, "thinking")
	if err != nil {
		return err
	}
	if err := t.lifecycle.Output(idx); err != nil {
		return err
	}
	return t.emitContentBlockDeltaThinking(idx, seg)
}

func (t *ResponsesToAnthropicWriter) appendProseSegment(oi int, seg string) error {
	if seg == "" {
		return nil
	}
	if idx, ok := t.itemBlocks[oi]; ok && t.itemKind[oi] == "thinking" {
		if err := t.emitContentBlockStop(idx); err != nil {
			return err
		}
		delete(t.itemBlocks, oi)
		delete(t.itemKind, oi)
	}
	idx, err := t.openBlock(oi, "text")
	if err != nil {
		return err
	}
	if err := t.lifecycle.Output(idx); err != nil {
		return err
	}
	return t.emitContentBlockDeltaText(idx, seg)
}

func (t *ResponsesToAnthropicWriter) flushThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	t.thinkFed = false
	oi := t.thinkOI
	return flushThink(&t.thinkSplitter,
		func(seg string) error { return t.appendThinkSegment(oi, seg) },
		func(seg string) error { return t.appendProseSegment(oi, seg) },
	)
}

func (t *ResponsesToAnthropicWriter) emitDoneOnlyMessage(item jsonpath.Result) error {
	var text strings.Builder
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if part.Get("type").String() == "output_text" {
			text.WriteString(part.Get("text").String())
		}
		return true
	})
	if text.Len() == 0 {
		return nil
	}
	thinking, prose := splitLeadingThink(text.String())
	if err := t.emitStandaloneBlock("thinking", thinking); err != nil {
		return err
	}
	return t.emitStandaloneBlock("text", prose)
}

func (t *ResponsesToAnthropicWriter) emitStandaloneBlock(kind, text string) error {
	if text == "" {
		return nil
	}
	idx := t.blockIdx
	t.blockIdx++
	if err := t.lifecycle.Output(idx); err != nil {
		return err
	}
	start, delta := t.emitContentBlockStartText, t.emitContentBlockDeltaText
	if kind == "thinking" {
		start, delta = t.emitContentBlockStartThinking, t.emitContentBlockDeltaThinking
	}
	if err := start(idx); err != nil {
		return err
	}
	if err := delta(idx, text); err != nil {
		return err
	}
	return t.emitContentBlockStop(idx)
}

func (t *ResponsesToOpenAIChatWriter) emitContentDelta(oi int, text string) error {
	if text == "" {
		return nil
	}
	t.streamedItems[oi] = struct{}{}
	t.thinkOI, t.thinkFed = oi, true
	if err := t.lifecycle.Output(0); err != nil {
		return err
	}
	return feedThink(&t.thinkSplitter, text,
		func(seg string) error { return t.emitReasoningDelta(oi, seg) },
		func(seg string) error { return t.emitContentTextDelta(oi, seg) },
	)
}

func (t *ResponsesToOpenAIChatWriter) emitContentTextDelta(oi int, text string) error {
	if text == "" {
		return nil
	}
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"content":`)
	sse.WriteJSONString(t.bw, text)
	t.bw.WriteString(`},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *ResponsesToOpenAIChatWriter) flushThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	t.thinkFed = false
	oi := t.thinkOI
	return flushThink(&t.thinkSplitter,
		func(seg string) error { return t.emitReasoningDelta(oi, seg) },
		func(seg string) error { return t.emitContentTextDelta(oi, seg) },
	)
}

func (t *SSETranslator) appendTextDelta(text string) error {
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"content":`)
	sse.WriteJSONString(t.bw, text)
	t.bw.WriteString(`},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *SSETranslator) appendThinkingDelta(text string) error {
	if text == "" {
		return nil
	}
	t.writeChunkHeader()
	t.bw.WriteString(`"choices":[{"index":0,"delta":{"reasoning_content":`)
	sse.WriteJSONString(t.bw, text)
	t.bw.WriteString(`},"finish_reason":null}]}`)
	t.bw.WriteString("\n\n")
	return t.flushEvent()
}

func (t *SSETranslator) flushThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	t.thinkFed = false
	return flushThink(&t.thinkSplitter, t.appendThinkingDelta, t.appendTextDelta)
}

func writeAnthropicTextBlocks(jw *jsonWriter, item jsonpath.Result) {
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if part.Get("type").String() != "output_text" {
			return true
		}
		thinking, prose := splitLeadingThink(part.Get("text").String())
		writeAnthropicBlock(jw, "thinking", thinking)
		writeAnthropicBlock(jw, "text", prose)
		return true
	})
}

func writeAnthropicBlock(jw *jsonWriter, blockType, text string) {
	if text == "" {
		return
	}
	jw.Obj()
	jw.Key("type")
	jw.Str(blockType)
	jw.Key(blockType)
	jw.Str(text)
	jw.EndObj()
}

func appendResponsesMessageParts(item jsonpath.Result, text, reasoning *strings.Builder) {
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if part.Get("type").String() == "output_text" {
			thinking, prose := splitLeadingThink(part.Get("text").String())
			reasoning.WriteString(thinking)
			text.WriteString(prose)
		}
		return true
	})
}

func appendAnthropicTextBlock(block jsonpath.Result, textParts, thinkingParts *[]string) {
	raw := block.Get("text").String()
	if raw == "" {
		return
	}
	thinking, prose := splitLeadingThink(raw)
	if thinking != "" {
		*thinkingParts = append(*thinkingParts, thinking)
	}
	if prose != "" {
		*textParts = append(*textParts, prose)
	}
}
