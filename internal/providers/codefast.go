package providers

const (
	ProviderCodeFastCodex = "codefast_codex"
	ProviderCodeFastNova  = "codefast_nova"
)

func init() {
	ProviderFamilies[ProviderCodeFastCodex] = FamilyOpenAICompat
	ProviderFamilies[ProviderCodeFastNova] = FamilyAnthropic
	APIKeyEnvVars[ProviderCodeFastCodex] = "CODEFAST_CODEX_API_KEY"
	APIKeyEnvVars[ProviderCodeFastNova] = "CODEFAST_NOVA_API_KEY"
}
