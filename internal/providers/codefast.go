package providers

import (
	"fmt"
	"net/url"
)

const (
	ProviderCodeFastCodex               = "codefast_codex"
	ProviderCodeFastNova                = "codefast_nova"
	ProviderCodeFastPAYGOpenAI          = "codefast_payg_openai"
	ProviderCodeFastPAYGAnthropic       = "codefast_payg_anthropic"
	ProviderCodeFastUnlimitedOpenAI     = "codefast_unlimited_openai"
	ProviderCodeFastUnlimitedAnthropic  = "codefast_unlimited_anthropic"
	ProviderCodeFastUnlimitedOpenAI2    = "codefast_unlimited_openai_2"
	ProviderCodeFastUnlimitedAnthropic2 = "codefast_unlimited_anthropic_2"

	CodeFastPoolPAYG      = "payg"
	CodeFastPoolUnlimited = "unlimited"
)

type codeFastRoute struct {
	baseURL   string
	pool      string
	keyEnvVar string
}

var codeFastRoutes = map[string]codeFastRoute{
	ProviderCodeFastPAYGOpenAI:          {baseURL: "https://api.codefast.app/open-source-api/v1", pool: CodeFastPoolPAYG, keyEnvVar: "CODEFAST_API_KEY"},
	ProviderCodeFastPAYGAnthropic:       {baseURL: "https://api.codefast.app/claude-vertex-api", pool: CodeFastPoolPAYG, keyEnvVar: "CODEFAST_API_KEY"},
	ProviderCodeFastUnlimitedOpenAI:     {baseURL: "https://api.codefast.app/core/packages/unlimited/v1", pool: CodeFastPoolUnlimited, keyEnvVar: "CODEFAST_API_KEY"},
	ProviderCodeFastUnlimitedAnthropic:  {baseURL: "https://api.codefast.app/core/packages/unlimited", pool: CodeFastPoolUnlimited, keyEnvVar: "CODEFAST_API_KEY"},
	ProviderCodeFastUnlimitedOpenAI2:    {baseURL: "https://api.codefast.app/core/packages/unlimited/v1", pool: CodeFastPoolUnlimited, keyEnvVar: "CODEFAST_API_KEY_2"},
	ProviderCodeFastUnlimitedAnthropic2: {baseURL: "https://api.codefast.app/core/packages/unlimited", pool: CodeFastPoolUnlimited, keyEnvVar: "CODEFAST_API_KEY_2"},
}

func CodeFastBaseURL(provider string) string {
	return codeFastRoutes[provider].baseURL
}

func CodeFastBillingPool(provider string) string {
	return codeFastRoutes[provider].pool
}

func CodeFastUnlimitedAccount(provider string) (string, bool) {
	route, ok := codeFastRoutes[provider]
	if !ok || route.pool != CodeFastPoolUnlimited {
		return "", false
	}
	return route.keyEnvVar, true
}

func IsCodeFastBillingProvider(provider string) bool {
	_, ok := codeFastRoutes[provider]
	return ok
}

func IsCodeFastProvider(provider string) bool {
	return IsCodeFastBillingProvider(provider) || provider == ProviderCodeFastCodex || provider == ProviderCodeFastNova
}

func ValidateCodeFastBaseURL(provider, raw string) error {
	expected := CodeFastBaseURL(provider)
	if expected == "" {
		return fmt.Errorf("unknown CodeFast billing provider")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "api.codefast.app" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("CodeFast base URL must use the pinned HTTPS host without userinfo, query, or fragment")
	}
	if raw != expected {
		return fmt.Errorf("CodeFast base URL must match the exact pinned path")
	}
	return nil
}

func init() {
	ProviderFamilies[ProviderCodeFastCodex] = FamilyOpenAICompat
	ProviderFamilies[ProviderCodeFastNova] = FamilyAnthropic
	ProviderFamilies[ProviderCodeFastPAYGOpenAI] = FamilyOpenAICompat
	ProviderFamilies[ProviderCodeFastPAYGAnthropic] = FamilyAnthropic
	ProviderFamilies[ProviderCodeFastUnlimitedOpenAI] = FamilyOpenAICompat
	ProviderFamilies[ProviderCodeFastUnlimitedAnthropic] = FamilyAnthropic
	ProviderFamilies[ProviderCodeFastUnlimitedOpenAI2] = FamilyOpenAICompat
	ProviderFamilies[ProviderCodeFastUnlimitedAnthropic2] = FamilyAnthropic
	APIKeyEnvVars[ProviderCodeFastCodex] = "CODEFAST_CODEX_API_KEY"
	APIKeyEnvVars[ProviderCodeFastNova] = "CODEFAST_NOVA_API_KEY"
	for provider, route := range codeFastRoutes {
		APIKeyEnvVars[provider] = route.keyEnvVar
		if err := ValidateCodeFastBaseURL(provider, CodeFastBaseURL(provider)); err != nil {
			panic(err)
		}
	}
}
