package providers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
)

const (
	CustomOpenAIAdapter    = "custom_oai"
	CustomAnthropicAdapter = "custom_ant"
)

func NewCustomID(protocol string) (string, error) {
	var prefix string
	switch protocol {
	case "openai":
		prefix = CustomOpenAIAdapter
	case "anthropic":
		prefix = CustomAnthropicAdapter
	default:
		return "", errors.New("unsupported endpoint protocol")
	}
	var suffix [10]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(suffix[:]), nil
}

func CustomProtocol(id string) string {
	if len(id) != 31 || id[10] != '_' {
		return ""
	}
	var protocol string
	switch id[:10] {
	case CustomOpenAIAdapter:
		protocol = "openai"
	case CustomAnthropicAdapter:
		protocol = "anthropic"
	default:
		return ""
	}
	for _, c := range id[11:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return protocol
}

func ValidateCustomBaseURL(raw string) error {
	invalid := errors.New("expected an HTTPS endpoint without credentials, query or fragment")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\ \t\r\n") || strings.HasSuffix(u.Host, ":") {
		return invalid
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return invalid
		}
	}
	return nil
}
func FamilyFor(provider string) TranslationFamily {
	switch CustomProtocol(provider) {
	case "anthropic":
		return FamilyAnthropic
	case "openai":
		return FamilyOpenAICompat
	}
	return ProviderFamilies[provider]
}
