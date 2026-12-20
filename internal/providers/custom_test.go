package providers

import (
	"strings"
	"testing"
)

func TestCustomProvider(t *testing.T) {
	for protocol, family := range map[string]TranslationFamily{"openai": FamilyOpenAICompat, "anthropic": FamilyAnthropic} {
		id, err := NewCustomID(protocol)
		if err != nil || len(id) != 31 || CustomProtocol(id) != protocol || FamilyFor(id) != family || IsGateway(id) || SupportsAnthropicServerTools(id) {
			t.Fatalf("unexpected identity for %s", protocol)
		}
		for _, invalid := range []string{id[:30], id + "f", strings.ToUpper(id), id[:30] + "x", CustomAnthropicAdapter, CustomOpenAIAdapter} {
			if CustomProtocol(invalid) != "" {
				t.Errorf("accepted %s", invalid)
			}
		}
	}
	if _, err := NewCustomID("not-a-protocol"); err == nil {
		t.Fatal("unknown protocol")
	}
	for _, address := range []string{"", "http://example.org", "https://u@example.org", "https://example.org/?x", "https://example.org/#", "https://:22", "https://example.org:66000", "https://example.org:0"} {
		if ValidateCustomBaseURL(address) == nil {
			t.Errorf("invalid base accepted %s", address)
		}
	}
	if err := ValidateCustomBaseURL("https://example.org:8443/api/v1/"); err != nil {
		t.Fatal(err)
	}
}
