package catalog

import "weave-os/router/internal/providers"

var syntheticModels = []Model{
	{ID: "synthetic/glm-5.3", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 524_288, MaxOutputTokens: 65_536, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:zai-org/GLM-5.3",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400}},
	}},
	{ID: "synthetic/deepseek-v4.1-flash-1214", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 524_288, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:deepseek-ai/DeepSeek-V4.1-Flash-1214",
			Price: Pricing{InputUSDPer1M: 0.600, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.03 / 0.600}},
	}},
	{ID: "synthetic/kimi-k3.1-pro", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 524_288, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:moonshotai/Kimi-K3.1-Pro",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.20 / 2.000}},
	}},
	{ID: "synthetic/glm-4.7-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 196_608, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:zai-org/GLM-4.7-Flash",
			Price: Pricing{InputUSDPer1M: 0.100, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.02 / 0.100}},
	}},
	{ID: "synthetic/qwen3.8-27b", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:Qwen/Qwen3.8-27B",
			Price: Pricing{InputUSDPer1M: 0.450, OutputUSDPer1M: 2.200, CacheReadMultiplier: 0.09 / 0.450}},
	}},
	{ID: "synthetic/inkling-2-mini", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 1_024_000, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:thinkingmachines/Inkling-2-Mini",
			Price: Pricing{InputUSDPer1M: 0.080, OutputUSDPer1M: 0.400, CacheReadMultiplier: 0.02 / 0.080}},
	}},
	{ID: "synthetic/gpt-oss-120b", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 131_072, MaxOutputTokens: 65_536, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:openai/gpt-oss-120b",
			Price: Pricing{InputUSDPer1M: 0.100, OutputUSDPer1M: 0.100, CacheReadMultiplier: 0.02 / 0.100}},
	}},
}

func withSyntheticErgoBinding(models []Model) []Model {
	for i := range models {
		if models[i].ID != "amazon/ergo-1.0" {
			continue
		}
		binding := ProviderBinding{Provider: providers.ProviderSynthetic, UpstreamID: "hf:Amazon-FMR/Ergo",
			Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 3.000, CacheReadMultiplier: 0.03 / 1.000}}
		models[i].Providers = append([]ProviderBinding{binding}, models[i].Providers...)
	}
	return models
}

func withSyntheticGLMFlashBinding(models []Model) []Model {
	for i := range models {
		if models[i].ID != "z-ai/glm-5.3-flash" {
			continue
		}
		binding := ProviderBinding{Provider: providers.ProviderSynthetic, UpstreamID: "hf:zai-org/GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.04 / 0.150}}
		models[i].Providers = append([]ProviderBinding{binding}, models[i].Providers...)
	}
	return models
}
