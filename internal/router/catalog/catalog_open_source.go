package catalog

import "weave-os/router/internal/providers"

var openSourceModels = []Model{
	{ID: "google/gemma-4-26b-a4b-it", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderGoogle, UpstreamID: "gemma-4-26b-a4b-it", Price: Pricing{InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadMultiplier: 0.10}},
	}},
	{ID: "thinkingmachines/inkling-2-small", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "thinkingmachines/inkling-2-small", Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 0.900}},
	}},
	{ID: "amazon/ergo-1.0", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "amazon/ergo-1.0", Price: Pricing{InputUSDPer1M: 0.500, OutputUSDPer1M: 1.500}},
	}},
	{ID: "minimax/minimax-m4", Source: SourceClosedSource, Tier: TierHigh, ContextWindow: 1_000_000, MaxOutputTokens: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderMiniMax, UpstreamID: "MiniMax-M4",
			Price: Pricing{InputUSDPer1M: 0.800, OutputUSDPer1M: 3.100, CacheReadMultiplier: 0.05 / 0.800}},
		{Provider: providers.ProviderOpenRouter, UpstreamID: "minimax/minimax-m4",
			Price: Pricing{InputUSDPer1M: 0.800, OutputUSDPer1M: 3.100}},
	}},
	{ID: "tencent/hy4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "tencent/hy4", Price: Pricing{InputUSDPer1M: 0.400, OutputUSDPer1M: 1.200}},
	}},
}
