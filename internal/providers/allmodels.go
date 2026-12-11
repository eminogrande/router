package providers

const ProviderAllModels = "allmodels"

func init() {
	ProviderFamilies[ProviderAllModels] = FamilyOpenAICompat
	APIKeyEnvVars[ProviderAllModels] = "ALLMODELS_API_KEY"
}
