package errorjournal

import (
	"strings"
	"testing"
	"time"
)

func TestSignatureIsStableAcrossVolatileMessageParts(t *testing.T) {
	base := Event{
		ErrorClass:     ClassUpstream5xx,
		Provider:       "openrouter",
		UpstreamStatus: 502,
		Message:        "upstream failed for request 3f1c2b4a-9c1d-4f2e-8a7b-6d5c4b3a2f10 after 12 retries",
	}
	other := base
	other.Message = "upstream failed for request 9a8b7c6d-5e4f-3a2b-1c0d-9e8f7a6b5c4d after 44 retries"
	other.RequestID = "different-request"
	other.Timestamp = base.Timestamp.Add(time.Hour)

	first := Signature(base)
	if first != Signature(other) {
		t.Fatalf("signature must ignore volatile identifiers: %q vs %q", first, Signature(other))
	}
	if first != Signature(base) {
		t.Fatal("signature must be deterministic")
	}
	if !strings.HasPrefix(Signature(base), "err-") {
		t.Fatalf("signature must be prefixed: %q", Signature(base))
	}
}

func TestSignatureSeparatesClassProviderStatusAndMessage(t *testing.T) {
	base := Event{ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, Message: "upstream call failed"}

	variants := map[string]Event{
		"class":    {ErrorClass: ClassRateLimited, Provider: "openrouter", UpstreamStatus: 502, Message: "upstream call failed"},
		"provider": {ErrorClass: ClassUpstream5xx, Provider: "minimax", UpstreamStatus: 502, Message: "upstream call failed"},
		"status":   {ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 429, Message: "upstream call failed"},
		"message":  {ErrorClass: ClassUpstream5xx, Provider: "openrouter", UpstreamStatus: 502, Message: "no eligible provider"},
	}
	seen := map[string]string{Signature(base): "base"}
	for name, variant := range variants {
		signature := Signature(variant)
		if previous, clash := seen[signature]; clash {
			t.Fatalf("%s variant collides with %s", name, previous)
		}
		seen[signature] = name
	}
}

func TestRedactRemovesSecretsAndTruncates(t *testing.T) {
	message := Redact("auth failed for sk-live-abcdef1234567890 with Bearer abcdefghijklmnop and user@example.com")
	for _, forbidden := range []string{"sk-live-abcdef1234567890", "abcdefghijklmnop", "user@example.com"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("redacted message still contains %q: %q", forbidden, message)
		}
	}
	long := Redact(strings.Repeat("x", 500))
	if len([]rune(long)) > maxMessageRunes {
		t.Fatalf("redacted message must be truncated, got %d runes", len([]rune(long)))
	}
}

func TestRedactDropsJSONPayloads(t *testing.T) {
	message := Redact(`upstream rejected {"messages":[{"role":"user","content":"my private prompt"}]}`)
	if strings.Contains(message, "private prompt") {
		t.Fatalf("json payload must not survive redaction: %q", message)
	}
}

func TestRedactKeepsArrayIndexPathsAndDropsBareArrays(t *testing.T) {
	kept := Redact("Invalid value at 'messages[0].content': string expected")
	if !strings.Contains(kept, "messages[0].content") {
		t.Fatalf("array index path must survive redaction: %q", kept)
	}
	bare := Redact(`provider rejected [{"role":"user","content":"private prompt"}]`)
	if strings.Contains(bare, "private prompt") {
		t.Fatalf("bare json array payload must not survive redaction: %q", bare)
	}
	nested := Redact(`upstream rejected {"messages":[{"role":"user","content":"private prompt"}]}`)
	if strings.Contains(nested, "private prompt") || strings.Contains(nested, "messages") {
		t.Fatalf("nested json payload must not survive redaction: %q", nested)
	}
}

func TestOriginTagsOurComponentsUpstreamAndExternal(t *testing.T) {
	cases := []struct {
		name  string
		event Event
		want  string
	}{
		{"paymentedge", Event{Provider: "paymentedge", ErrorClass: ClassPaymentRequired, Message: "x402 facilitator rejected payment"}, OriginOurs},
		{"scorer", Event{Provider: "nuri-scorer", ErrorClass: ClassTimeout, Message: "nuri-scorer timed out"}, OriginOurs},
		{"catalog", Event{ErrorClass: ClassRoutingRefused, Message: "nuri-models capability table has no eligible model"}, OriginOurs},
		{"router fault", Event{ErrorClass: ClassStreamCut, Provider: "openrouter", FailureOwner: "router", Message: "stream terminal missing"}, OriginUpstream},
		{"provider stream cut", Event{ErrorClass: ClassStreamCut, Provider: "openrouter", FailureOwner: "provider", Message: "stream error: INTERNAL_ERROR"}, OriginExternal},
		{"translation", Event{ErrorClass: ClassCapabilityMismatch, Provider: "anthropic", Message: "routed model cannot serve this request's shape"}, OriginUpstream},
		{"unknown route", Event{ErrorClass: ClassNotFound, Message: "404 page not found"}, OriginExternal},
		{"provider fault", Event{ErrorClass: ClassRateLimited, Provider: "openrouter", UpstreamStatus: 429, Message: "rate limited"}, OriginExternal},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := Origin(testCase.event); got != testCase.want {
				t.Fatalf("origin = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestClassFromStatusAndRefineClass(t *testing.T) {
	if got := ClassFromStatus(429, "slow down"); got != ClassRateLimited {
		t.Fatalf("429 class = %q", got)
	}
	if got := ClassFromStatus(502, "Upstream returned no assistant output."); got != ClassEmptyAnswer {
		t.Fatalf("empty answer class = %q", got)
	}
	if got := RefineClass(ClassUpstream5xx, "Upstream returned no assistant output."); got != ClassEmptyAnswer {
		t.Fatalf("refined class = %q", got)
	}
	if got := RefineClass(ClassInvalidRequest, "The routed model cannot serve this request's shape"); got != ClassCapabilityMismatch {
		t.Fatalf("capability class = %q", got)
	}
}

func TestClassForResponseSeparatesUnknownRoutesFromMissingModels(t *testing.T) {
	if got := ClassForResponse(404, "/v1/unknown", "404 page not found"); got != ClassNotFound {
		t.Fatalf("unknown route class = %q", got)
	}
	if got := ClassForResponse(404, "/v1/models/gpt-9", "model not found"); got != ClassModelNotFound {
		t.Fatalf("model route class = %q", got)
	}
}

func TestMessageFromBodyReadsStringAndObjectErrors(t *testing.T) {
	cases := map[string]string{
		`{"error":"payment_required"}`:               "payment_required",
		`{"error":{"message":"upstream failed"}}`:    "upstream failed",
		`{"error":{"type":"invalid_request_error"}}`: "invalid_request_error",
		`{"message":"plain message"}`:                "plain message",
		`{"detail":"detail text"}`:                   "detail text",
		`not json at all`:                            "not json at all",
	}
	for body, want := range cases {
		if got := messageFromBody([]byte(body)); got != want {
			t.Fatalf("messageFromBody(%s) = %q, want %q", body, got, want)
		}
	}
	if got := messageFromBody(nil); got != "" {
		t.Fatalf("empty body message = %q", got)
	}
}

func TestRedactRemovesJSONWithBracesInsideStrings(t *testing.T) {
	message := Redact(`{"error":{"message":"invalid } value"}}`)
	if strings.Contains(message, "invalid") || strings.Contains(message, "value") {
		t.Fatalf("json payload with a brace inside a string must not survive redaction: %q", message)
	}
}

func TestRedactRemovesJSONWithEscapedQuotes(t *testing.T) {
	message := Redact(`{"message":"a \"quoted\" } word"}`)
	if strings.Contains(message, "quoted") || strings.Contains(message, "word") {
		t.Fatalf("json payload with escaped quotes must not survive redaction: %q", message)
	}
}

func TestRedactFailsClosedOnUnterminatedJSON(t *testing.T) {
	message := Redact(`prefix {"error":{"message":"secret value`)
	if strings.Contains(message, "secret value") {
		t.Fatalf("unterminated json must not survive redaction: %q", message)
	}
	if !strings.Contains(message, "prefix") {
		t.Fatalf("the text before an unterminated json blob must survive redaction: %q", message)
	}
}

func TestRedactFailsClosedOnUnterminatedJSONArray(t *testing.T) {
	message := Redact(`prefix [{"role":"user","content":"private prompt"`)
	if strings.Contains(message, "private prompt") {
		t.Fatalf("unterminated json array must not survive redaction: %q", message)
	}
}

func TestRedactKeepsOnlyShortArrayIndexPaths(t *testing.T) {
	kept := Redact("Invalid value at 'messages[0].content': string expected")
	if !strings.Contains(kept, "messages[0].content") {
		t.Fatalf("array index path must survive redaction: %q", kept)
	}
	long := Redact("Invalid value at 'messages[12345].content'")
	if strings.Contains(long, "12345") {
		t.Fatalf("a long digit run must not survive redaction: %q", long)
	}
}
