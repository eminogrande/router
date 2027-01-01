package providers

const ProviderMakora = "makora"

const ProviderCodeFastPAYGAnthropic = "codefast_payg_anthropic"

func IsRetired(provider string) bool {
	return provider == ProviderMakora || provider == ProviderCodeFastPAYGAnthropic
}
