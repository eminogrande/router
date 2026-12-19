package translate

import (
	"bytes"
	"encoding/json"
	"io"
)

const (
	contentBytesPerTokenNumerator = 2
	contentBytesPerTokenDivisor   = 9

	keyBytesPerTokenNumerator = 1
	keyBytesPerTokenDivisor   = 6

	containerStructuralTokens   = 2
	objectEntryStructuralTokens = 2
	literalStructuralTokens     = 1
)

type decodedPromptStats struct {
	contentBytes     int
	keyBytes         int
	escapeBytes      int
	structuralTokens int
}

type promptContainer struct {
	isObject  bool
	expectKey bool
	entries   int
}

func decodedPrompt(body []byte) (decodedPromptStats, bool) {
	var stats decodedPromptStats
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var stack []promptContainer
	for {
		tok, err := dec.Token()
		if err != nil {
			return stats, err == io.EOF
		}
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			isKey := isPromptKey(&stack)
			addPromptToken(tok, isKey, &stats)
			advancePromptContainer(&stack, isKey)
			continue
		}
		if !closePromptContainer(delim, &stack, &stats) {
			return decodedPromptStats{}, false
		}
	}
}

func isPromptKey(stack *[]promptContainer) bool {
	if len(*stack) == 0 {
		return false
	}
	top := &(*stack)[len(*stack)-1]
	return top.isObject && top.expectKey
}

func addPromptToken(tok json.Token, isKey bool, stats *decodedPromptStats) {
	if s, isString := tok.(string); isString {
		if isKey {
			stats.keyBytes += len(s)
		} else {
			stats.contentBytes += len(s)
		}
		stats.escapeBytes += jsonEscapedBytes(s)
		return
	}
	stats.contentBytes += promptLiteralBytes(tok)
	stats.structuralTokens += literalStructuralTokens
}

func promptLiteralBytes(tok json.Token) int {
	switch v := tok.(type) {
	case json.Number:
		return len(v.String())
	case bool:
		if v {
			return len("true")
		}
		return len("false")
	case nil:
		return len("null")
	default:
		return 0
	}
}

func jsonEscapedBytes(s string) int {
	extra := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 {
			extra++
		}
	}
	return extra
}

func closePromptContainer(delim json.Delim, stack *[]promptContainer, stats *decodedPromptStats) bool {
	switch delim {
	case '{', '[':
		stats.structuralTokens += containerStructuralTokens
		advancePromptContainer(stack, false)
		*stack = append(*stack, promptContainer{isObject: delim == '{', expectKey: delim == '{'})
	case '}', ']':
		if len(*stack) == 0 {
			return false
		}
		top := (*stack)[len(*stack)-1]
		*stack = (*stack)[:len(*stack)-1]
		if top.isObject {
			stats.structuralTokens += objectEntryStructuralTokens * top.entries
		} else {
			stats.structuralTokens += top.entries
		}
	default:
		return false
	}
	return true
}

func advancePromptContainer(stack *[]promptContainer, isKey bool) {
	if len(*stack) == 0 {
		return
	}
	top := &(*stack)[len(*stack)-1]
	switch {
	case isKey:
		top.entries++
		top.expectKey = false
	case !top.isObject:
		top.entries++
	default:
		top.expectKey = true
	}
}

func promptTokens(contentBytes, keyBytes, escapeBytes, structuralTokens int) int {
	return contentBytes*contentBytesPerTokenNumerator/contentBytesPerTokenDivisor +
		keyBytes*keyBytesPerTokenNumerator/keyBytesPerTokenDivisor +
		escapeBytes + structuralTokens
}
