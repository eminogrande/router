package providers

func AcceptsInboundCredentials(provider string) bool {
	switch provider {
	case ProviderConcentrate, ProviderConcentrateAnthropic, ProviderWafer, ProviderWaferAnthropic,
		ProviderCodeFastCodex, ProviderCodeFastNova:
		return false
	default:
		return true
	}
}
