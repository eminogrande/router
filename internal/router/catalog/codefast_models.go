package catalog

import (
	"slices"

	"weave-os/router/internal/providers"
)

func CodeFastModels() []string {
	return codeFastIncludedModels(Models)
}

func CodeFastSponsorModels() []string {
	return codeFastIncludedModels(codefastModels)
}

func bindingIsCodeFastIncluded(binding ProviderBinding) bool {
	return binding.CodeFastIncluded && providers.CodeFastBillingPool(binding.Provider) == providers.CodeFastPoolUnlimited
}

func codeFastIncludedModels(models []Model) []string {
	var ids []string
	for _, m := range models {
		for _, binding := range m.Providers {
			if bindingIsCodeFastIncluded(binding) {
				ids = append(ids, m.ID)
				break
			}
		}
	}
	slices.Sort(ids)
	return ids
}

var codeFastUnlimitedSiblingProviders = map[string]string{
	providers.ProviderCodeFastUnlimitedOpenAI:    providers.ProviderCodeFastUnlimitedOpenAI2,
	providers.ProviderCodeFastUnlimitedAnthropic: providers.ProviderCodeFastUnlimitedAnthropic2,
}

func withCodeFastUnlimitedSiblingBindings(models []Model) []Model {
	for i := range models {
		var siblings []ProviderBinding
		for _, binding := range models[i].Providers {
			sibling, ok := codeFastUnlimitedSiblingProviders[binding.Provider]
			if !ok {
				continue
			}
			binding.Provider = sibling
			siblings = append(siblings, binding)
		}
		models[i].Providers = append(models[i].Providers, siblings...)
	}
	return models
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
	{ID: "deepseek/deepseek-v4.1-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("deepseek-v4.1-flash-1017"),
		ProviderBinding{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/deepseek-v4p1-flash",
			Price: Pricing{InputUSDPer1M: 0.220, OutputUSDPer1M: 0.660, CacheReadMultiplier: 0.007 / 0.220}},
		codeFastPAYGOpenAIBinding("deepseek-v4.1-flash-1017", Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 0.990, CacheReadMultiplier: 0.006 / 0.200}),
		ProviderBinding{Provider: providers.ProviderOpenAIGateway, UpstreamID: "deepseek-v4.1-flash-1017",
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
		ProviderBinding{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.100, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.10}},
	)},
	{ID: "moonshotai/kimi-k3.1", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("kimi-k3.1-pro"),
		ProviderBinding{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/kimi-k3p1-pro",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10}},
		codeFastPAYGOpenAIBinding("kimi-k3.1-pro", Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10}),
		ProviderBinding{Provider: providers.ProviderOpenAIGateway, UpstreamID: "kimi-k3.1-pro",
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
		ProviderBinding{Provider: providers.ProviderTogether, UpstreamID: "moonshotai/Kimi-K3.1-Pro",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10}},
		ProviderBinding{Provider: providers.ProviderOpenRouter, UpstreamID: "moonshotai/kimi-k3.1-pro",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10}},
	)},
	{ID: "z-ai/glm-5.4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("glm-5.4"),
		ProviderBinding{Provider: providers.ProviderOpenRouter, UpstreamID: "z-ai/glm-5.4", ForceModelOnly: true,
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400}},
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
