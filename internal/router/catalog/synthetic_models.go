package catalog

import "weave-os/router/internal/providers"

var syntheticModels = []Model{
	{ID: "synthetic/glm-5.3", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:zai-org/GLM-5.3",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400}},
	}},
	{ID: "synthetic/deepseek-v4.1-flash-1214", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:deepseek-ai/DeepSeek-V4.1-Flash-1214",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.003 / 0.150}},
	}},
	{ID: "synthetic/kimi-k3.1-pro", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:moonshotai/Kimi-K3.1-Pro",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 10.000, CacheReadMultiplier: 0.10}},
	}},
	{ID: "synthetic/glm-4.7-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:zai-org/GLM-4.7-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
	}},
	{ID: "synthetic/qwen3.8-27b", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, MaxOutputTokens: 65_536, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:Qwen/Qwen3.8-27B",
			Price: Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 2.500, CacheReadMultiplier: 0.25}},
	}},
	{ID: "synthetic/inkling-2-mini", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:thinkingmachines/Inkling-2-Mini",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 0.900}},
	}},
	{ID: "synthetic/ergo", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderSynthetic, UpstreamID: "hf:Amazon-FMR/Ergo",
			Price: Pricing{InputUSDPer1M: 0.500, OutputUSDPer1M: 1.500}},
	}},
}
