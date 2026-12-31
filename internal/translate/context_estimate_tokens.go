package translate

import "encoding/json"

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

func isPromptKey(stack *[]promptContainer) bool {
	if len(*stack) == 0 {
		return false
	}
	top := &(*stack)[len(*stack)-1]
	return top.isObject && top.expectKey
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
