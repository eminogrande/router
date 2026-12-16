package catalog

import (
	"slices"

	"weave-os/router/internal/providers"
)

func CodeFastModels() []string {
	var ids []string
	for _, m := range Models {
		for _, binding := range m.Providers {
			if binding.CodeFastIncluded && providers.CodeFastBillingPool(binding.Provider) == providers.CodeFastPoolUnlimited {
				ids = append(ids, m.ID)
				break
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func codeFastUnlimitedBindings(upstream string) []ProviderBinding {
	price := Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}
	return []ProviderBinding{
		{Provider: providers.ProviderCodeFastUnlimitedOpenAI, UpstreamID: upstream, CodeFastIncluded: true, Price: price},
		{Provider: providers.ProviderCodeFastUnlimitedAnthropic, UpstreamID: upstream, CodeFastIncluded: true, Price: price},
	}
}

var codeFastPAYGClaudeModels = map[string]struct{}{
	"claude-fable-5": {}, "claude-fable-5-2": {},
	"claude-opus-4-6": {}, "claude-opus-4-7": {}, "claude-opus-4-8": {},
	"claude-opus-5": {}, "claude-opus-5-5": {},
	"claude-sonnet-4-6": {}, "claude-sonnet-5": {}, "claude-sonnet-5-5": {},
	"claude-haiku-4-5": {}, "claude-haiku-5-5": {},
}

func withCodeFastPAYGClaudeBindings(models []Model) []Model {
	for i := range models {
		if _, ok := codeFastPAYGClaudeModels[models[i].ID]; !ok {
			continue
		}
		for _, binding := range models[i].Providers {
			if binding.Provider != providers.ProviderAnthropic {
				continue
			}
			payg := ProviderBinding{
				Provider: providers.ProviderCodeFastPAYGAnthropic, UpstreamID: models[i].ID,
				ForceModelOnly: true, Price: binding.Price,
			}
			insertAt := len(models[i].Providers)
			for j, candidate := range models[i].Providers {
				if candidate.SubscriptionOverflowOnly {
					insertAt = j
					break
				}
			}
			models[i].Providers = slices.Insert(models[i].Providers, insertAt, payg)
			break
		}
	}
	return models
}

func codeFastPAYGOpenAIBinding(upstream string, price Pricing) ProviderBinding {
	return ProviderBinding{
		Provider: providers.ProviderCodeFastPAYGOpenAI, UpstreamID: upstream,
		ForceModelOnly: true, Price: price,
	}
}

var codefastModels = []Model{
	{ID: "z-ai/glm-5.4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("glm-5.4"),
		ProviderBinding{Provider: providers.ProviderOpenRouter, UpstreamID: "z-ai/glm-5.4", ForceModelOnly: true,
			Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 3.200}},
		ProviderBinding{Provider: providers.ProviderOpenAIGateway, UpstreamID: "glm-5.4",
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
	)},
	{ID: "qwen/qwen4-max", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_000_000, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("qwen4-max"),
		ProviderBinding{Provider: providers.ProviderDeepInfra, UpstreamID: "Qwen/Qwen4-Max",
			Price: Pricing{InputUSDPer1M: 1.413, OutputUSDPer1M: 4.240, CacheReadMultiplier: 0.071 / 1.413}},
		codeFastPAYGOpenAIBinding("qwen4-max", Pricing{InputUSDPer1M: 1.413, OutputUSDPer1M: 4.240, CacheReadMultiplier: 0.071 / 1.413}),
		ProviderBinding{Provider: providers.ProviderOpenAIGateway, UpstreamID: "qwen4-max",
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
	)},
}
