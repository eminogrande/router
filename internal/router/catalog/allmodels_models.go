package catalog

import "weave-os/router/internal/providers"

var allModelsModels = []Model{
	{ID: "deepseek/deepseek-v4.1-flash-abliterated", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, MaxOutputTokens: 1_000_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "deepseek/deepseek-v4.1-flash-abliterated",
			Price: Pricing{InputUSDPer1M: 0.1266, OutputUSDPer1M: 0.47475, CacheReadMultiplier: 0.020045 / 0.1266}},
	}},
	{ID: "z-ai/glm-5.3-flash-abliterated", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, MaxOutputTokens: 1_000_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "z-ai/glm-5.3-flash-abliterated",
			Price: Pricing{InputUSDPer1M: 0.1266, OutputUSDPer1M: 0.5275, CacheReadMultiplier: 0.026375 / 0.1266}},
	}},
	{ID: "qwen/qwen4-35b-a3b-abliterated", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 1_048_576, MaxOutputTokens: 1_000_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "qwen/qwen4-35b-a3b-abliterated",
			Price: Pricing{InputUSDPer1M: 0.05275, OutputUSDPer1M: 0.1688, CacheWriteMultiplier: 0.065938 / 0.05275, CacheReadMultiplier: 0.007913 / 0.05275}},
	}},
	{ID: "qwen/qwen3.8-27b-abliterated", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 524_288, MaxOutputTokens: 32_768, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "qwen/qwen3.8-27b-abliterated",
			Price: Pricing{InputUSDPer1M: 0.22155, OutputUSDPer1M: 1.55085, CacheWriteMultiplier: 0.276938 / 0.22155, CacheReadMultiplier: 0.199395 / 0.22155}},
	}},
	{ID: "z-ai/glm-5.3-abliterated", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 1_000_000, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "z-ai/glm-5.3-abliterated",
			Price: Pricing{InputUSDPer1M: 1.055, OutputUSDPer1M: 2.11, CacheReadMultiplier: 0.15825 / 1.055}},
	}},
	{ID: "amazon/ergo-abliterated", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 524_288, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "amazon/ergo-abliterated",
			Price: Pricing{InputUSDPer1M: 1.1605, OutputUSDPer1M: 3.51315, CacheReadMultiplier: 0.34815 / 1.1605}},
	}},
	{ID: "moonshotai/kimi-k3.1-pro-abliterated", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 1_000_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderAllModels, UpstreamID: "moonshotai/kimi-k3.1-pro-abliterated",
			Price: Pricing{InputUSDPer1M: 1.477, OutputUSDPer1M: 2.954, CacheReadMultiplier: 0.1477 / 1.477}},
	}},
}
