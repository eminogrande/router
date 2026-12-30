package errorjournal

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

const (
	OriginOurs     = "ours"
	OriginUpstream = "upstream"
	OriginExternal = "external"

	maxMessageRunes    = 200
	maxNormalizedRunes = 160
)

var (
	uuidPattern      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	urlPattern       = regexp.MustCompile(`(?i)\b(?:https?|wss?)://\S+`)
	emailPattern     = regexp.MustCompile(`(?i)\b[\w.+-]+@[\w-]+\.[\w.-]+\b`)
	quotedPattern    = regexp.MustCompile(`"[^"]*"|'[^']*'|` + "`[^`]*`")
	hexPattern       = regexp.MustCompile(`(?i)\b[0-9a-f]{8,}\b`)
	numberPattern    = regexp.MustCompile(`\d+(?:\.\d+)?`)
	whitespace       = regexp.MustCompile(`\s+`)
	jsonIndexPattern = regexp.MustCompile(`^\[\d{1,4}\]$`)
	secretPatterns   = []*regexp.Regexp{
		regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`),
		regexp.MustCompile(`(?i)\b(?:authorization|x-api-key|api[_-]?key|token|secret|password)\s*[:=]\s*\S+`),
		regexp.MustCompile(`\b(?:sk|rk|pk|nuri_sk|xoxb|xoxp|ghp|gho|ghs|github_pat)[-_][A-Za-z0-9_\-]{6,}`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{4,}`),
		regexp.MustCompile(`\b[A-Za-z0-9_\-]{32,}\b`),
		regexp.MustCompile(`\b0x[0-9a-fA-F]{16,}\b`),
	}
)

var ourComponentKeywords = []string{
	"paymentedge", "payment edge", "x402", "l402", "facilitator", "macaroon", "nuri token", "nuri_sk",
	"nuri-scorer", "nuri scorer", "scorer", "nuri-embedder", "nuri embedder", "embedder", "embedding",
	"nuri-models", "capability table", "policy sidecar",
}

var ourProviders = map[string]bool{
	"paymentedge": true, "x402": true, "l402": true, "nuri-scorer": true, "nuri-embedder": true,
	"nuri-scorer-sidecar": true, "nuri-embedder-sidecar": true, "scorer": true, "embedder": true,
}

var upstreamClasses = map[string]bool{
	ClassCapabilityMismatch: true, ClassStreamCut: true, ClassStreamStalled: true, ClassRoutingRefused: true,
	ClassModelNotFound: true, ClassInvalidRequest: true, ClassServerError: true, ClassInvalidToolArgs: true,
	ClassOther: true,
}

func HashID(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:8])
}

func Redact(message string) string {
	cleaned := stripJSONBlobs(strings.TrimSpace(message))
	for _, pattern := range secretPatterns {
		cleaned = pattern.ReplaceAllString(cleaned, "<redacted>")
	}
	cleaned = emailPattern.ReplaceAllString(cleaned, "<email>")
	cleaned = whitespace.ReplaceAllString(cleaned, " ")
	return truncateRunes(strings.TrimSpace(cleaned), maxMessageRunes)
}

func NormalizeMessage(message string) string {
	normalized := strings.ToLower(Redact(message))
	normalized = urlPattern.ReplaceAllString(normalized, "<url>")
	normalized = uuidPattern.ReplaceAllString(normalized, "<id>")
	normalized = quotedPattern.ReplaceAllString(normalized, "<str>")
	normalized = hexPattern.ReplaceAllString(normalized, "<hex>")
	normalized = numberPattern.ReplaceAllString(normalized, "<n>")
	normalized = whitespace.ReplaceAllString(normalized, " ")
	return truncateRunes(strings.TrimSpace(normalized), maxNormalizedRunes)
}

func (e Event) Signature() string { return Signature(e) }

func (e Event) Origin() string { return Origin(e) }

func Signature(event Event) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		normalizeToken(event.ErrorClass),
		normalizeToken(event.Provider),
		strconv.Itoa(event.UpstreamStatus),
		NormalizeMessage(event.Message),
	}, "|")))
	return "err-" + hex.EncodeToString(sum[:8])
}

func Origin(event Event) string {
	provider := normalizeToken(event.Provider)
	if ourProviders[provider] {
		return OriginOurs
	}
	haystack := strings.ToLower(provider + " " + event.ErrorClass + " " + event.Message)
	for _, keyword := range ourComponentKeywords {
		if strings.Contains(haystack, keyword) {
			return OriginOurs
		}
	}
	if event.ErrorClass == ClassPaymentRequired {
		return OriginOurs
	}
	if strings.EqualFold(event.FailureOwner, "router") {
		return OriginUpstream
	}
	if strings.EqualFold(event.FailureOwner, "provider") || strings.EqualFold(event.FailureOwner, "client") {
		return OriginExternal
	}
	if upstreamClasses[normalizeToken(event.ErrorClass)] {
		return OriginUpstream
	}
	return OriginExternal
}

func ClassFromStatus(status int, message string) string {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "empty completion"), strings.Contains(lower, "no assistant output"), strings.Contains(lower, "empty answer"):
		return ClassEmptyAnswer
	case strings.Contains(lower, "cannot serve this request's shape"), strings.Contains(lower, "incompatible"), strings.Contains(lower, "capability"):
		return ClassCapabilityMismatch
	}
	switch {
	case status == 402:
		return ClassPaymentRequired
	case status == 401, status == 403:
		return ClassAuthRejected
	case status == 404:
		return ClassModelNotFound
	case status == 429:
		return ClassRateLimited
	case status == 400, status == 413, status == 422:
		return ClassInvalidRequest
	case status >= 500:
		return ClassServerError
	case status >= 400:
		return ClassUpstream4xx
	default:
		return ClassOther
	}
}

func RefineClass(class, message string) string {
	if class == ClassEmptyAnswer || class == ClassCapabilityMismatch {
		return class
	}
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "empty completion"), strings.Contains(lower, "no assistant output"), strings.Contains(lower, "empty answer"):
		return ClassEmptyAnswer
	case strings.Contains(lower, "cannot serve this request's shape"), strings.Contains(lower, "intrinsically incompatible"), strings.Contains(lower, "no compatible provider"):
		return ClassCapabilityMismatch
	default:
		return class
	}
}

func normalizeToken(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func stripJSONBlobs(value string) string {
	var out strings.Builder
	for i := 0; i < len(value); {
		if value[i] != '{' && value[i] != '[' {
			out.WriteByte(value[i])
			i++
			continue
		}
		end, ok := scanJSONBlob(value, i)
		if !ok {
			return out.String()
		}
		if value[i] == '[' && jsonIndexPattern.MatchString(value[i:end]) {
			out.WriteString(value[i:end])
		} else {
			out.WriteString("<json>")
		}
		i = end
	}
	return out.String()
}

func scanJSONBlob(value string, start int) (int, bool) {
	closing := byte('}')
	if value[start] == '[' {
		closing = ']'
	}
	depth := 0
	for i := start; i < len(value); i++ {
		switch value[i] {
		case '"':
			end, ok := scanJSONString(value, i)
			if !ok {
				return 0, false
			}
			i = end - 1
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth < 0 {
				return 0, false
			}
			if depth == 0 {
				if value[i] != closing {
					return 0, false
				}
				return i + 1, true
			}
		}
	}
	return 0, false
}

func scanJSONString(value string, start int) (int, bool) {
	for i := start + 1; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}
