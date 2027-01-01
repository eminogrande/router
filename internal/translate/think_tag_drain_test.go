package translate

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// drainAndFeed models a translator that drains the splitter before a tool
// call and then keeps feeding text parts.
func drainAndFeed(s *thinkTagSplitter, deltas ...string) []thinkSegment {
	var raw []thinkSegment
	for i, d := range deltas {
		raw = append(raw, s.Feed(d)...)
		if i < len(deltas)-1 {
			raw = append(raw, s.DrainHoldingPartialClose()...)
		}
	}
	raw = append(raw, s.Flush()...)
	return coalesce(raw)
}

func splitByKind(segs []thinkSegment) (thinking, text string) {
	for _, seg := range segs {
		if seg.kind == segThinking {
			thinking += seg.text
			continue
		}
		text += seg.text
	}
	return thinking, text
}

func TestThinkTagDrainAfterPartialOpenKeepsLaterTagAsText(t *testing.T) {
	var s thinkTagSplitter
	thinking, text := splitByKind(drainAndFeed(&s, "<thi", "<think>x</think>"))

	assert.Equal(t, "<thi<think>x</think>", text)
	assert.Empty(t, thinking)
}

func TestThinkTagDrainAfterPartialOpenMatchesNoDrain(t *testing.T) {
	var drained thinkTagSplitter
	dThinking, dText := splitByKind(drainAndFeed(&drained, "<thi", "<think>x</think>"))

	var plain thinkTagSplitter
	pThinking, pText := splitByKind(plain.collect("<thi", "<think>x</think>"))

	assert.Equal(t, pThinking, dThinking)
	assert.Equal(t, pText, dText)
}

func TestThinkTagDrainInsideThinkKeepsPartialCloseForNextPart(t *testing.T) {
	var s thinkTagSplitter
	thinking, text := splitByKind(drainAndFeed(&s, "<think>plan</thi", "nk>answer"))

	assert.Equal(t, "plan", thinking)
	assert.Equal(t, "answer", text)
}

func TestThinkTagDrainInsideThinkMatchesNoDrain(t *testing.T) {
	var drained thinkTagSplitter
	dThinking, dText := splitByKind(drainAndFeed(&drained, "<think>plan</thi", "nk>answer"))

	var plain thinkTagSplitter
	pThinking, pText := splitByKind(plain.collect("<think>plan</thi", "nk>answer"))

	assert.Equal(t, pThinking, dThinking)
	assert.Equal(t, pText, dText)
}

func TestThinkTagDrainInsideThinkStillEmitsHeldReasoningBeforeToolCall(t *testing.T) {
	var s thinkTagSplitter
	segs := append(s.Feed("<think>need a shell"), s.DrainHoldingPartialClose()...)
	splitByKind(segs)

	thinking, text := splitByKind(segs)
	assert.Equal(t, "need a shell", thinking)
	assert.Empty(t, text)
	thinking, text = splitByKind(s.Flush())
	assert.Empty(t, thinking)
	assert.Empty(t, text)
}

func TestThinkTagDrainInsideThinkFlushesHeldTailAtEnd(t *testing.T) {
	var s thinkTagSplitter
	segs := append(s.Feed("<think>plan</thi"), s.DrainHoldingPartialClose()...)
	thinking, _ := splitByKind(segs)
	assert.Equal(t, "plan", thinking)

	thinking, text := splitByKind(s.Flush())
	assert.Equal(t, "</thi", thinking)
	assert.Empty(t, text)
}

func TestThinkTagDrainScanningEmptyKeepsScanning(t *testing.T) {
	var s thinkTagSplitter
	assert.Empty(t, s.DrainHoldingPartialClose())
	thinking, text := splitByKind(s.collect("<think>x</think>answer"))
	assert.Equal(t, "x", thinking)
	assert.Equal(t, "answer", text)
}

func TestLongestPartialCloseTagSuffixLen(t *testing.T) {
	assert.Equal(t, 0, longestPartialCloseTagSuffixLen(""))
	assert.Equal(t, 0, longestPartialCloseTagSuffixLen("plan"))
	assert.Equal(t, 5, longestPartialCloseTagSuffixLen("</thi"))
	assert.Equal(t, 2, longestPartialCloseTagSuffixLen("</"))
	assert.Equal(t, 5, longestPartialCloseTagSuffixLen("plan</thi"))
	assert.Equal(t, 0, longestPartialCloseTagSuffixLen("</think>"))
	assert.Equal(t, 7, longestPartialCloseTagSuffixLen("x</think"))
}

func TestThinkTagDrainReleasesFullHeldTail(t *testing.T) {
	var s thinkTagSplitter
	segs := append(s.Feed("<think>plan</thi"), s.Drain()...)
	thinking, text := splitByKind(segs)
	assert.Equal(t, "plan</thi", thinking)
	assert.Empty(t, text)
	assert.Empty(t, s.Drain())
	assert.Empty(t, s.Flush())
}

func TestThinkTagDrainKeepsScanningAfterPartialOpen(t *testing.T) {
	var s thinkTagSplitter
	segs := s.Feed("<thi")
	segs = append(segs, s.Drain()...)
	_, text := splitByKind(segs)
	assert.Equal(t, "<thi", text)
	assert.Equal(t, thScanningOpen, s.state)

	segs = s.Feed("<think>x</think>answer")
	thinking, text := splitByKind(segs)
	assert.Equal(t, "x", thinking)
	assert.Equal(t, "answer", text)
}

func TestThinkTagDrainPassthroughIsEmpty(t *testing.T) {
	var s thinkTagSplitter
	s.Feed("plain prose")
	assert.Empty(t, s.DrainHoldingPartialClose())
	assert.Equal(t, thPassthrough, s.state)
}
