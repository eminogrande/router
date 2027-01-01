package translate

import (
	"strings"

	"weave-os/router/internal/jsonpath"
	"weave-os/router/internal/sse"
)

func drainThink(s *thinkTagSplitter, onThinking, onProse func(string) error) error {
	return routeThinkSegments(s.Drain(), onThinking, onProse)
}

func drainThinkHoldingPartialClose(s *thinkTagSplitter, onThinking, onProse func(string) error) error {
	return routeThinkSegments(s.DrainHoldingPartialClose(), onThinking, onProse)
}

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

func (t *ResponsesWriter) drainThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	return drainThink(&t.thinkSplitter, t.appendThinkSegment, t.appendProseSegment)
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
	err := flushThink(&t.thinkSplitter,
		func(seg string) error { return t.appendThinkSegment(oi, seg) },
		func(seg string) error { return t.appendProseSegment(oi, seg) },
	)
	t.thinkSplitter = thinkTagSplitter{}
	return err
}

func (t *ResponsesToAnthropicWriter) drainThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	oi := t.thinkOI
	return drainThink(&t.thinkSplitter,
		func(seg string) error { return t.appendThinkSegment(oi, seg) },
		func(seg string) error { return t.appendProseSegment(oi, seg) },
	)
}

func (t *ResponsesToAnthropicWriter) beginThinkItem(oi int) error {
	if t.thinkFed && oi != t.thinkOI {
		if err := t.flushThinkSplitter(); err != nil {
			return err
		}
	}
	t.thinkOI = oi
	t.thinkFed = true
	return nil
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
	if err := t.beginThinkItem(oi); err != nil {
		return err
	}
	if err := t.lifecycle.Output(0); err != nil {
		return err
	}
	return feedThink(&t.thinkSplitter, text,
		func(seg string) error { return t.emitReasoningDelta(oi, seg) },
		func(seg string) error { return t.emitContentTextDelta(seg) },
	)
}

func (t *ResponsesToOpenAIChatWriter) emitContentTextDelta(text string) error {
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
	err := flushThink(&t.thinkSplitter,
		func(seg string) error { return t.emitReasoningDelta(oi, seg) },
		func(seg string) error { return t.emitContentTextDelta(seg) },
	)
	t.thinkSplitter = thinkTagSplitter{}
	return err
}

func (t *ResponsesToOpenAIChatWriter) drainThinkSplitter() error {
	if !t.thinkFed {
		return nil
	}
	oi := t.thinkOI
	return drainThink(&t.thinkSplitter,
		func(seg string) error { return t.emitReasoningDelta(oi, seg) },
		func(seg string) error { return t.emitContentTextDelta(seg) },
	)
}

func (t *ResponsesToOpenAIChatWriter) beginThinkItem(oi int) error {
	if t.thinkFed && oi != t.thinkOI {
		if err := t.flushThinkSplitter(); err != nil {
			return err
		}
	}
	t.thinkOI = oi
	t.thinkFed = true
	return nil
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

func (t *AnthropicSSETranslator) drainThinkSplitter() error {
	return drainThink(&t.splitter, t.appendThinking, t.appendContentText)
}

func writeAnthropicTextBlocks(jw *jsonWriter, item jsonpath.Result) {
	var splitter thinkTagSplitter
	var segments []thinkSegment
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if responsesContentType(part.Get("type").String()) != responsesOutputText {
			return true
		}
		if text := part.Get("text").String(); text != "" {
			segments = append(segments, splitter.Feed(text)...)
		}
		return true
	})
	segments = append(segments, splitter.Flush()...)
	for _, seg := range segments {
		blockType := "text"
		if seg.kind == segThinking {
			blockType = "thinking"
		}
		writeAnthropicBlock(jw, blockType, seg.text)
	}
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
	var splitter thinkTagSplitter
	var segments []thinkSegment
	item.Get("content").ForEach(func(_, part jsonpath.Result) bool {
		if responsesContentType(part.Get("type").String()) != responsesOutputText {
			return true
		}
		if raw := part.Get("text").String(); raw != "" {
			segments = append(segments, splitter.Feed(raw)...)
		}
		return true
	})
	segments = append(segments, splitter.Flush()...)
	for _, seg := range segments {
		if seg.kind == segThinking {
			reasoning.WriteString(seg.text)
			continue
		}
		text.WriteString(seg.text)
	}
}

func appendAnthropicTextBlock(splitter *thinkTagSplitter, block jsonpath.Result, textParts, thinkingParts *[]string) {
	raw := block.Get("text").String()
	if raw == "" {
		return
	}
	appendThinkSegments(splitter.Feed(raw), textParts, thinkingParts)
}

func appendAnthropicTextBlockSegments(splitter *thinkTagSplitter, textParts, thinkingParts *[]string) {
	appendThinkSegments(splitter.Flush(), textParts, thinkingParts)
}

func (t *ResponsesToAnthropicWriter) finishTerminalTurn(resp jsonpath.Result, data []byte) error {
	if err := t.flushThinkSplitter(); err != nil {
		return err
	}
	if !t.lifecycle.OutputStarted() && !t.hasPendingOutput() && responsesResponseHasUsableOutput(resp) {
		if err := t.emitTerminalOutput(resp); err != nil {
			return err
		}
	}
	if err := t.settleTools(resp); err != nil {
		return err
	}
	if !t.lifecycle.OutputStarted() && !t.hasPendingOutput() {
		t.captureFinalResponse(data)
		return t.emitEmptyCompletion()
	}
	t.markOutputProgress()
	if err := t.lifecycle.Terminal(); err != nil {
		return err
	}
	t.captureFinalResponse(data)
	return nil
}

func (t *ResponsesToOpenAIChatWriter) finishTerminalTurn(resp jsonpath.Result) error {
	if err := t.flushThinkSplitter(); err != nil {
		return err
	}
	if !t.lifecycle.OutputStarted() && responsesResponseHasUsableOutput(resp) {
		if !t.hasPendingOutput() && !terminalResponseHasAnswer(resp) {
			t.captureFinalResponse(resp)
			return t.emitEmptyCompletion()
		}
		if err := t.emitTerminalOutput(resp); err != nil {
			return err
		}
	}
	if err := t.settleTools(resp); err != nil {
		return err
	}
	if !t.lifecycle.OutputStarted() && !t.hasPendingOutput() {
		t.captureFinalResponse(resp)
		return t.emitEmptyCompletion()
	}
	t.markOutputProgress()
	if err := t.lifecycle.Terminal(); err != nil {
		return err
	}
	t.captureFinalResponse(resp)
	return nil
}

func terminalResponseHasAnswer(resp jsonpath.Result) bool {
	found := false
	resp.Get("output").ForEach(func(_ jsonpath.Result, item jsonpath.Result) bool {
		typ := responsesItemType(item.Get("type").String())
		if typ == responsesFunctionCallItem {
			if item.Get("name").String() != "" {
				found = true
				return false
			}
			return true
		}
		if typ != responsesMessageItem {
			return true
		}
		var text strings.Builder
		for _, part := range item.Get("content").Array() {
			if responsesContentType(part.Get("type").String()) == responsesOutputText {
				text.WriteString(part.Get("text").String())
			}
		}
		if text.Len() == 0 {
			return true
		}
		_, prose := splitLeadingThink(text.String())
		if prose != "" {
			found = true
			return false
		}
		return true
	})
	return found
}

func appendThinkSegments(segments []thinkSegment, textParts, thinkingParts *[]string) {
	for _, seg := range segments {
		if seg.text == "" {
			continue
		}
		if seg.kind == segThinking {
			*thinkingParts = append(*thinkingParts, seg.text)
			continue
		}
		*textParts = append(*textParts, seg.text)
	}
}
