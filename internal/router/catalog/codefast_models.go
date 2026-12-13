package catalog

import (
	"slices"

	"weave-os/router/internal/providers"
)

func CodeFastModels() []string {
	var ids []string
	for _, m := range Models {
		for _, binding := range m.Providers {
			if binding.CodeFastIncluded && binding.Provider == providers.ProviderOpenAIGateway {
				ids = append(ids, m.ID)
				break
			}
		}
	}
	slices.Sort(ids)
	return ids
}

var codefastModels = []Model{
	{ID: "z-ai/glm-5.4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "z-ai/glm-5.4", ForceModelOnly: true,
			Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 3.200}},
		{Provider: providers.ProviderOpenAIGateway, UpstreamID: "glm-5.4", CodeFastIncluded: true,
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
	}},
	{ID: "qwen/qwen4-max", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_000_000, MaxOutputTokens: 131_072, Providers: []ProviderBinding{
		{Provider: providers.ProviderDeepInfra, UpstreamID: "Qwen/Qwen4-Max",
			Price: Pricing{InputUSDPer1M: 1.413, OutputUSDPer1M: 4.240, CacheReadMultiplier: 0.071 / 1.413}},
		{Provider: providers.ProviderOpenAIGateway, UpstreamID: "qwen4-max", CodeFastIncluded: true,
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
	}},
}
