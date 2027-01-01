package translate

import (
	"strings"
	"unicode/utf8"
)

type thinkKind int

const (
	segThinking thinkKind = iota
	segText
)

type thinkSegment struct {
	kind thinkKind
	text string
}

type thinkState int

const (
	thScanningOpen thinkState = iota
	thInsideThink
	thPassthrough
)

const (
	thinkOpenTag  = "<think>"
	thinkCloseTag = "</think>"
)

type thinkTagSplitter struct {
	state thinkState
	accum strings.Builder
	tail  strings.Builder
	lead  strings.Builder
}

func (s *thinkTagSplitter) Feed(content string) []thinkSegment {
	if content == "" {
		return nil
	}
	if s.state == thPassthrough {
		return []thinkSegment{{kind: segText, text: content}}
	}

	var segments []thinkSegment
	for i := 0; i < len(content); i++ {
		if s.state == thScanningOpen {
			if isSpace(content[i]) && s.accum.Len() == 0 {
				s.lead.WriteByte(content[i])
				continue
			}
			s.accum.WriteByte(content[i])
			cur := s.accum.String()
			if cur == thinkOpenTag {
				s.state = thInsideThink
				s.accum.Reset()
				s.lead.Reset()
				continue
			}
			if strings.HasPrefix(thinkOpenTag, cur) {
				continue
			}
			s.state = thPassthrough
			s.accum.Reset()
			text := s.lead.String() + cur + content[i+1:]
			s.lead.Reset()
			segments = append(segments, thinkSegment{kind: segText, text: text})
			return segments
		}

		combined := s.tail.String() + content[i:]
		s.tail.Reset()
		if idx := strings.Index(combined, thinkCloseTag); idx >= 0 {
			if idx > 0 {
				segments = append(segments, thinkSegment{kind: segThinking, text: combined[:idx]})
			}
			s.state = thPassthrough
			if rem := combined[idx+len(thinkCloseTag):]; rem != "" {
				segments = append(segments, thinkSegment{kind: segText, text: rem})
			}
			return segments
		}
		return append(segments, s.holdBack(combined)...)
	}
	return segments
}

func (s *thinkTagSplitter) holdBack(combined string) []thinkSegment {
	cut := runeStartAtOrBefore(combined, len(combined)-(len(thinkCloseTag)-1))
	s.tail.WriteString(combined[cut:])
	if cut == 0 {
		return nil
	}
	return []thinkSegment{{kind: segThinking, text: combined[:cut]}}
}

func runeStartAtOrBefore(s string, cut int) int {
	if cut <= 0 {
		return 0
	}
	for i := cut; i >= 0 && i > cut-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return i
		}
	}
	return cut
}

func (s *thinkTagSplitter) Drain() []thinkSegment {
	switch s.state {
	case thScanningOpen:
		text := s.lead.String() + s.accum.String()
		s.lead.Reset()
		s.accum.Reset()
		if text == "" {
			return nil
		}
		return []thinkSegment{{kind: segText, text: text}}
	case thInsideThink:
		if s.tail.Len() == 0 {
			return nil
		}
		text := s.tail.String()
		s.tail.Reset()
		return []thinkSegment{{kind: segThinking, text: text}}
	case thPassthrough:
		return nil
	}
	return nil
}

func (s *thinkTagSplitter) DrainHoldingPartialClose() []thinkSegment {
	switch s.state {
	case thScanningOpen:
		return s.drainScanningOpenCommittingPassthrough()
	case thInsideThink:
		return s.drainInsideThinkHoldingPartialClose()
	case thPassthrough:
		return nil
	}
	return nil
}

func (s *thinkTagSplitter) drainScanningOpenCommittingPassthrough() []thinkSegment {
	text := s.lead.String() + s.accum.String()
	s.lead.Reset()
	s.accum.Reset()
	if text == "" {
		return nil
	}
	s.state = thPassthrough
	return []thinkSegment{{kind: segText, text: text}}
}

func (s *thinkTagSplitter) drainInsideThinkHoldingPartialClose() []thinkSegment {
	if s.tail.Len() == 0 {
		return nil
	}
	tail := s.tail.String()
	keep := longestPartialCloseTagSuffixLen(tail)
	emit := tail[:len(tail)-keep]
	s.tail.Reset()
	s.tail.WriteString(tail[len(tail)-keep:])
	if emit == "" {
		return nil
	}
	return []thinkSegment{{kind: segThinking, text: emit}}
}

func longestPartialCloseTagSuffixLen(text string) int {
	for k := min(len(text), len(thinkCloseTag)-1); k > 0; k-- {
		if strings.HasPrefix(thinkCloseTag, text[len(text)-k:]) {
			return k
		}
	}
	return 0
}

func (s *thinkTagSplitter) Flush() []thinkSegment {
	var segments []thinkSegment
	switch s.state {
	case thScanningOpen:
		if text := s.lead.String() + s.accum.String(); text != "" {
			segments = append(segments, thinkSegment{kind: segText, text: text})
		}
	case thInsideThink:
		if s.tail.Len() > 0 {
			segments = append(segments, thinkSegment{kind: segThinking, text: s.tail.String()})
		}
	case thPassthrough:
	}
	s.accum.Reset()
	s.tail.Reset()
	s.lead.Reset()
	s.state = thPassthrough
	if len(segments) == 0 {
		return nil
	}
	return segments
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func splitLeadingThink(text string) (thinking, prose string) {
	var s thinkTagSplitter
	segs := append(s.Feed(text), s.Flush()...)
	var think, out strings.Builder
	for _, seg := range segs {
		if seg.kind == segThinking {
			think.WriteString(seg.text)
		} else {
			out.WriteString(seg.text)
		}
	}
	return think.String(), out.String()
}

func feedThink(s *thinkTagSplitter, content string, onThinking, onProse func(string) error) error {
	return routeThinkSegments(s.Feed(content), onThinking, onProse)
}

func flushThink(s *thinkTagSplitter, onThinking, onProse func(string) error) error {
	return routeThinkSegments(s.Flush(), onThinking, onProse)
}

func routeThinkSegments(segments []thinkSegment, onThinking, onProse func(string) error) error {
	for _, seg := range segments {
		if seg.kind == segThinking {
			if err := onThinking(seg.text); err != nil {
				return err
			}
			continue
		}
		if err := onProse(seg.text); err != nil {
			return err
		}
	}
	return nil
}
