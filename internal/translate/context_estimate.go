package translate

import (
	"encoding/json"
	"unicode/utf16"
	"unicode/utf8"
)

func decodedPrompt(body []byte) (decodedPromptStats, bool) {
	var stats decodedPromptStats
	var stack []promptContainer
	s := promptScanner{body: body}
	state := promptTopValue
	for {
		tok, status := s.nextToken(state, stack)
		switch status {
		case promptTokenEOF:
			return stats, true
		case promptTokenBad:
			return stats, false
		case promptTokenOK:
		}
		if tok.delim != 0 {
			if !closePromptContainer(tok.delim, &stack, &stats) {
				return stats, false
			}
			if tok.delim == '{' || tok.delim == '[' {
				state = tok.next
			} else {
				state = promptStateAfterValue(stack)
			}
			continue
		}
		if tok.punct {
			state = tok.next
			continue
		}
		isKey := isPromptKey(&stack)
		if isKey {
			stats.keyBytes += tok.bytes
		} else {
			stats.contentBytes += tok.bytes
		}
		stats.escapeBytes += tok.escapes
		if !tok.isString {
			stats.structuralTokens += literalStructuralTokens
		}
		advancePromptContainer(&stack, isKey)
		state = tok.next
	}
}

type promptState int

const (
	promptTopValue promptState = iota
	promptObjKeyOrEnd
	promptObjKeyOnly
	promptObjColon
	promptObjValue
	promptObjCommaOrEnd
	promptArrValueOrEnd
	promptArrValueOnly
	promptArrCommaOrEnd
)

func promptStateAfterValue(stack []promptContainer) promptState {
	if len(stack) == 0 {
		return promptTopValue
	}
	if stack[len(stack)-1].isObject {
		return promptObjCommaOrEnd
	}
	return promptArrCommaOrEnd
}

type promptTokenStatus int

const (
	promptTokenOK promptTokenStatus = iota
	promptTokenEOF
	promptTokenBad
)

type promptToken struct {
	delim    json.Delim
	bytes    int
	escapes  int
	isString bool
	punct    bool
	next     promptState
}

type promptScanner struct {
	body []byte
	pos  int
}

func (s *promptScanner) eof() bool  { return s.pos >= len(s.body) }
func (s *promptScanner) peek() byte { return s.body[s.pos] }

func (s *promptScanner) skipSpace() {
	for !s.eof() {
		switch s.peek() {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			return
		}
	}
}

func (s *promptScanner) nextToken(state promptState, stack []promptContainer) (promptToken, promptTokenStatus) {
	s.skipSpace()
	if s.eof() {
		return promptToken{}, promptTokenEOF
	}
	c := s.peek()
	switch state {
	case promptObjColon:
		if c != ':' {
			return promptToken{}, promptTokenBad
		}
		s.pos++
		return promptToken{punct: true, next: promptObjValue}, promptTokenOK
	case promptObjKeyOrEnd, promptObjKeyOnly:
		if c == '}' && state == promptObjKeyOrEnd {
			s.pos++
			return promptToken{delim: json.Delim(c)}, promptTokenOK
		}
		if c != '"' {
			return promptToken{}, promptTokenBad
		}
		return s.stringToken(promptObjColon)
	case promptObjCommaOrEnd, promptArrCommaOrEnd:
		closer, keyNext, valueNext := byte('}'), promptObjKeyOnly, promptArrValueOnly
		if state == promptArrCommaOrEnd {
			closer, keyNext, valueNext = ']', promptObjKeyOnly, promptArrValueOnly
		}
		switch c {
		case ',':
			s.pos++
			next := keyNext
			if state == promptArrCommaOrEnd {
				next = valueNext
			}
			return promptToken{punct: true, next: next}, promptTokenOK
		case closer:
			s.pos++
			return promptToken{delim: json.Delim(c)}, promptTokenOK
		default:
			return promptToken{}, promptTokenBad
		}
	case promptArrValueOrEnd, promptArrValueOnly:
		if c == ']' && state == promptArrValueOrEnd {
			s.pos++
			return promptToken{delim: json.Delim(c)}, promptTokenOK
		}
	case promptTopValue, promptObjValue:
	}
	switch c {
	case '{':
		s.pos++
		return promptToken{delim: json.Delim(c), next: promptObjKeyOrEnd}, promptTokenOK
	case '[':
		s.pos++
		return promptToken{delim: json.Delim(c), next: promptArrValueOrEnd}, promptTokenOK
	case '"':
		return s.stringToken(promptStateAfterValue(stack))
	case ',', ':', '}', ']':
		return promptToken{}, promptTokenBad
	default:
		return s.literalToken(stack)
	}
}

func (s *promptScanner) stringToken(next promptState) (promptToken, promptTokenStatus) {
	s.pos++
	tok := promptToken{isString: true, next: next}
	for {
		if s.eof() {
			return promptToken{}, promptTokenBad
		}
		c := s.body[s.pos]
		switch {
		case c == '"':
			s.pos++
			return tok, promptTokenOK
		case c == '\\':
			s.pos++
			n, esc, ok := s.escapeBytes()
			if !ok {
				return promptToken{}, promptTokenBad
			}
			tok.bytes += n
			tok.escapes += esc
		case c < 0x20:
			return promptToken{}, promptTokenBad
		case c < utf8.RuneSelf:
			s.pos++
			tok.bytes++
		default:
			r, size := utf8.DecodeRune(s.body[s.pos:])
			if r == utf8.RuneError && size == 1 {
				tok.bytes += utf8.RuneLen(utf8.RuneError)
			} else {
				tok.bytes += size
			}
			s.pos += size
		}
	}
}

func (s *promptScanner) escapeBytes() (int, int, bool) {
	if s.eof() {
		return 0, 0, false
	}
	e := s.body[s.pos]
	s.pos++
	switch e {
	case '"', '\\':
		return 1, 1, true
	case '/':
		return 1, 0, true
	case 'b', 'f', 'n', 'r', 't':
		return 1, 1, true
	case 'u':
		return s.unicodeEscapeBytes()
	default:
		return 0, 0, false
	}
}

func (s *promptScanner) unicodeEscapeBytes() (int, int, bool) {
	n, ok := s.hex4()
	if !ok {
		return 0, 0, false
	}
	r := rune(n)
	if utf16.IsSurrogate(r) {
		save := s.pos
		if s.pos+1 < len(s.body) && s.body[s.pos] == '\\' && s.body[s.pos+1] == 'u' {
			s.pos += 2
			if n2, ok := s.hex4(); ok {
				if dec := utf16.DecodeRune(r, rune(n2)); dec != utf8.RuneError {
					return utf8.RuneLen(dec), 0, true
				}
			}
		}
		s.pos = save
		return utf8.RuneLen(utf8.RuneError), 0, true
	}
	esc := 0
	if r == '"' || r == '\\' || r < 0x20 {
		esc = 1
	}
	return utf8.RuneLen(r), esc, true
}

func (s *promptScanner) hex4() (int, bool) {
	if s.pos+4 > len(s.body) {
		return 0, false
	}
	n := 0
	for i := 0; i < 4; i++ {
		c := s.body[s.pos+i]
		switch {
		case c >= '0' && c <= '9':
			n = n<<4 | int(c-'0')
		case c >= 'a' && c <= 'f':
			n = n<<4 | int(c-'a'+10)
		case c >= 'A' && c <= 'F':
			n = n<<4 | int(c-'A'+10)
		default:
			return 0, false
		}
	}
	s.pos += 4
	return n, true
}

func (s *promptScanner) literalToken(stack []promptContainer) (promptToken, promptTokenStatus) {
	start := s.pos
	next := promptStateAfterValue(stack)
	switch s.peek() {
	case 't':
		return s.wordToken("true", next)
	case 'f':
		return s.wordToken("false", next)
	case 'n':
		return s.wordToken("null", next)
	}
	if s.peek() == '-' {
		s.pos++
		if s.eof() {
			return promptToken{}, promptTokenBad
		}
	}
	switch c := s.peek(); {
	case c == '0':
		s.pos++
	case c >= '1' && c <= '9':
		s.digits()
	default:
		return promptToken{}, promptTokenBad
	}
	if !s.eof() && s.peek() == '.' {
		s.pos++
		if s.eof() || !isPromptDigit(s.peek()) {
			return promptToken{}, promptTokenBad
		}
		s.digits()
	}
	if !s.eof() && (s.peek() == 'e' || s.peek() == 'E') {
		s.pos++
		if !s.eof() && (s.peek() == '+' || s.peek() == '-') {
			s.pos++
		}
		if s.eof() || !isPromptDigit(s.peek()) {
			return promptToken{}, promptTokenBad
		}
		s.digits()
	}
	return promptToken{bytes: s.pos - start, next: next}, promptTokenOK
}

func (s *promptScanner) wordToken(word string, next promptState) (promptToken, promptTokenStatus) {
	if s.pos+len(word) > len(s.body) || string(s.body[s.pos:s.pos+len(word)]) != word {
		return promptToken{}, promptTokenBad
	}
	s.pos += len(word)
	return promptToken{bytes: len(word), next: next}, promptTokenOK
}

func (s *promptScanner) digits() {
	for !s.eof() && isPromptDigit(s.peek()) {
		s.pos++
	}
}

func isPromptDigit(c byte) bool { return c >= '0' && c <= '9' }
