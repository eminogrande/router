package catalog

import "weave-os/router/internal/providers"

var openSourceModels = []Model{
	{ID: "google/gemma-4-26b-a4b-it", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderGoogle, UpstreamID: "gemma-4-26b-a4b-it", Price: Pricing{InputUSDPer1M: 0.15, OutputUSDPer1M: 0.60, CacheReadMultiplier: 0.10}},
	}},

	{ID: "qwen/qwen3-235b-a22b-2507", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, ToolUseQuality: ToolUseLow, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderBedrock, UpstreamID: "qwen.qwen3-235b-a22b-2507",
			Price: Pricing{InputUSDPer1M: 0.2266, OutputUSDPer1M: 0.9064}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.071, OutputUSDPer1M: 0.463}},
	}},
	{ID: "qwen/qwen4-35b-a3b", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "qwen/qwen4-35b-a3b", Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600}},
	}},
	{ID: "thinkingmachines/inkling-2-small", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "thinkingmachines/inkling-2-small", Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 0.900}},
	}},
	{ID: "amazon/ergo-1.0", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "amazon/ergo-1.0", Price: Pricing{InputUSDPer1M: 0.500, OutputUSDPer1M: 1.500}},
	}},
	{ID: "tencent/hy4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, UpstreamID: "tencent/hy4", Price: Pricing{InputUSDPer1M: 0.400, OutputUSDPer1M: 1.200}},
	}},
	{ID: "qwen/qwen3-coder-next", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderBedrock, UpstreamID: "qwen.qwen3-coder-next",
			Price: Pricing{InputUSDPer1M: 0.500, OutputUSDPer1M: 1.200}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.070, OutputUSDPer1M: 0.300}},
	}},
	{ID: "qwen/qwen3-next-80b-a3b-instruct", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, AgenticUse: AgenticLow, Providers: []ProviderBinding{
		{Provider: providers.ProviderBedrock, UpstreamID: "qwen.qwen3-next-80b-a3b-instruct",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 1.200}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.090, OutputUSDPer1M: 1.100}},
	}},
	{ID: "deepseek/deepseek-v4-flash", Source: SourceOpenSource, ContextWindow: 1_048_576, ImageInput: ImageInputUnsupported, AgenticUse: AgenticLow, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.140, OutputUSDPer1M: 0.280, CacheReadMultiplier: 0.10}},
		{Provider: providers.ProviderWafer, UpstreamID: "DeepSeek-V4-Flash-0731-Fast",
			Price: Pricing{InputUSDPer1M: 0.280, OutputUSDPer1M: 0.560, CacheReadMultiplier: 0.07 / 0.280}},
		{Provider: providers.ProviderWaferAnthropic, UpstreamID: "DeepSeek-V4-Flash-0731-Fast",
			Price: Pricing{InputUSDPer1M: 0.280, OutputUSDPer1M: 0.560, CacheReadMultiplier: 0.07 / 0.280}},
	}},
	{ID: "deepseek/deepseek-v4.1-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, MaxOutputTokens: 32_000, Providers: append(codeFastUnlimitedBindings("deepseek-v4.1-flash-1017"),
		ProviderBinding{Provider: providers.ProviderMakora, UpstreamID: "deepseek-ai/DeepSeek-V4.1-Flash",
			Price: Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 0.990, CacheReadMultiplier: 0.006 / 0.200}},
		codeFastPAYGOpenAIBinding("deepseek-v4.1-flash-1017", Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 0.990, CacheReadMultiplier: 0.006 / 0.200}),
		ProviderBinding{Provider: providers.ProviderOpenAIGateway, UpstreamID: "deepseek-v4.1-flash-1017",
			Price: Pricing{InputUSDPer1M: 0.010, OutputUSDPer1M: 0.010}},
		ProviderBinding{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/deepseek-v4p1-flash",
			Price: Pricing{InputUSDPer1M: 0.220, OutputUSDPer1M: 0.660, CacheReadMultiplier: 0.007 / 0.220}},
		ProviderBinding{Provider: providers.ProviderOpenRouter, UpstreamID: "deepseek/deepseek-v4.1-flash-1017", Price: Pricing{InputUSDPer1M: 0.100, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.10}},
	)},
	{ID: "inclusionai/ling-3.2-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 262_144, MaxOutputTokens: 32_768, Providers: []ProviderBinding{
		{Provider: providers.ProviderDeepInfra, UpstreamID: "inclusionAI/Ling-3.2-flash",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 0.900, CacheReadMultiplier: 0.20}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 0.900, CacheReadMultiplier: 0.20}},
	}},
	{ID: ModelMiMoV26Flash, Source: SourceOpenSource, Tier: TierMid, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, Providers: []ProviderBinding{
		{Provider: providers.ProviderMakora, UpstreamID: "XiaomiMiMo/MiMo-V2.6-Flash-RL",
			Price: Pricing{InputUSDPer1M: 0.130, OutputUSDPer1M: 0.280, CacheReadMultiplier: 0.002 / 0.130}},
		{Provider: providers.ProviderDeepInfra, UpstreamID: "XiaomiMiMo/MiMo-V2.6-Flash",
			Price: Pricing{InputUSDPer1M: 0.140, OutputUSDPer1M: 0.280, CacheReadMultiplier: 0.02}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.140, OutputUSDPer1M: 0.280, CacheReadMultiplier: 0.10}},
	}},
	{ID: ModelMiMoV26Pro, Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, ThinkTagReasoning: true, CustomToolInput: CustomToolInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderDeepInfra, UpstreamID: "XiaomiMiMo/MiMo-V2.6-Pro",
			MaxImagesPerRequest: 4,
			Price:               Pricing{InputUSDPer1M: 0.435, OutputUSDPer1M: 0.870, CacheReadMultiplier: 0.0036 / 0.435}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.435, OutputUSDPer1M: 0.870, CacheReadMultiplier: 0.10}},
	}},
	{ID: "deepseek/deepseek-v4-pro", Source: SourceOpenSource, ContextWindow: 1_048_576, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/deepseek-v4-pro",
			Price: Pricing{InputUSDPer1M: 1.740, OutputUSDPer1M: 3.480, CacheReadMultiplier: 0.0862}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.435, OutputUSDPer1M: 0.870, CacheReadMultiplier: 0.10}},
	}},
	{ID: "deepseek/deepseek-v4-pro-0813", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 1_048_576, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/deepseek-v4-pro",
			Price: Pricing{InputUSDPer1M: 1.740, OutputUSDPer1M: 3.480, CacheReadMultiplier: 0.0862}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.660, OutputUSDPer1M: 1.980, CacheReadMultiplier: 0.022 / 0.660}},
	}},
	{ID: "moonshotai/kimi-k2.5", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderBedrock, UpstreamID: "moonshotai.kimi-k2.5",
			Price: Pricing{InputUSDPer1M: 0.600, OutputUSDPer1M: 3.000}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.440, OutputUSDPer1M: 2.000}},
	}},
	{ID: "moonshotai/kimi-k2.6", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/kimi-k2p6",
			Price: Pricing{InputUSDPer1M: 0.950, OutputUSDPer1M: 4.000, CacheReadMultiplier: 0.1684}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.950, OutputUSDPer1M: 4.000, CacheReadMultiplier: 0.10}},
	}},
	{ID: "moonshotai/kimi-k2.7", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/kimi-k2p7-code",
			Price: Pricing{InputUSDPer1M: 0.950, OutputUSDPer1M: 4.000, CacheReadMultiplier: 0.20}},
	}},
	{ID: "moonshotai/kimi-k3", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/kimi-k3",
			Price: Pricing{InputUSDPer1M: 3.000, OutputUSDPer1M: 15.000, CacheReadMultiplier: 0.10}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 3.000, OutputUSDPer1M: 15.000, CacheReadMultiplier: 0.10}},
		{Provider: providers.ProviderWafer, UpstreamID: "Kimi-K3",
			Price: Pricing{InputUSDPer1M: 3.000, OutputUSDPer1M: 15.000, CacheReadMultiplier: 0.10}},
		{Provider: providers.ProviderWaferAnthropic, UpstreamID: "Kimi-K3",
			Price: Pricing{InputUSDPer1M: 3.000, OutputUSDPer1M: 15.000, CacheReadMultiplier: 0.10}},
	}},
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
	{ID: "xiaomi/mimo-v2.5-pro", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, ImageInput: ImageInputUnsupported, ThinkTagReasoning: true, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 3.000, CacheReadMultiplier: 0.10}},
	}},
	{ID: "qwen/qwen3.6-35b-a3b", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 1.000, CacheReadMultiplier: 0.10}},
	}},
	{ID: "minimax/minimax-m2.7", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 204_800, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderTogether, UpstreamID: "MiniMaxAI/MiniMax-M2.7",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.06 / 0.300}},
		{Provider: providers.ProviderMiniMax, UpstreamID: "MiniMax-M2.7",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200, CacheWriteMultiplier: 0.375 / 0.300, CacheReadMultiplier: 0.06 / 0.300}},
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/minimax-m2p7",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.279, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.10}},
	}},
	{ID: "minimax/minimax-m3.1-flash", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_000_000, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/minimax-m3p1-flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.015 / 0.150}},
		{Provider: providers.ProviderTogether, UpstreamID: "MiniMaxAI/MiniMax-M3.1-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.015 / 0.150}},
		{Provider: providers.ProviderMiniMax, UpstreamID: "MiniMax-M3.1-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.015 / 0.150}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.10}},
	}},
	{ID: "minimax/minimax-m4", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_000_000, MaxOutputTokens: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderMiniMax, UpstreamID: "MiniMax-M4",
			Price: Pricing{InputUSDPer1M: 0.800, OutputUSDPer1M: 3.100, CacheReadMultiplier: 0.05 / 0.800}},
		{Provider: providers.ProviderOpenRouter, UpstreamID: "minimax/minimax-m4",
			Price: Pricing{InputUSDPer1M: 0.800, OutputUSDPer1M: 3.100}},
	}},
	{ID: "minimax/minimax-m3", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 512_000, AgenticUse: AgenticLow, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/minimax-m3",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.20}},
		{Provider: providers.ProviderMiniMax, UpstreamID: "MiniMax-M3",
			Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.06 / 0.300}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.300, OutputUSDPer1M: 1.200, CacheReadMultiplier: 0.10}},
	}},
	{ID: "z-ai/glm-5", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 202_752, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/glm-5",
			Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 3.200, CacheReadMultiplier: 0.20}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.600, OutputUSDPer1M: 1.920, CacheReadMultiplier: 0.10}},
	}},
	{ID: "z-ai/glm-5.1", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 202_752, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/glm-5p1",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.40}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.980, OutputUSDPer1M: 3.080, CacheReadMultiplier: 0.18 / 0.98}},
	}},
	{ID: "z-ai/glm-5.2", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, MaxOutputTokens: 131_072, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderTogether, UpstreamID: "zai-org/GLM-5.2",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400}},
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/glm-5p2",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.20}},
	}},
	{ID: "z-ai/glm-5.3", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 1_048_576, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/glm-5p3",
			Price: Pricing{InputUSDPer1M: 1.400, OutputUSDPer1M: 4.400, CacheReadMultiplier: 0.26 / 1.400}},
	}},
	{ID: "z-ai/glm-5.3-flash", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_048_576, Providers: []ProviderBinding{
		{Provider: providers.ProviderDeepInfra, UpstreamID: "zai-org/GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.20}},
		{Provider: providers.ProviderMakora, UpstreamID: "zai-org/GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
		{Provider: providers.ProviderTogether, UpstreamID: "zai-org/GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
		{Provider: providers.ProviderWafer, UpstreamID: "GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
		{Provider: providers.ProviderWaferAnthropic, UpstreamID: "GLM-5.3-Flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/glm-5p3-flash",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.500, CacheReadMultiplier: 0.03 / 0.150}},
	}},
	{ID: "mistralai/mistral-small-2603", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.200, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.10}},
	}},
	{ID: "qwen/qwen3-30b-a3b-instruct-2507", Source: SourceOpenSource, Tier: TierMid, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/qwen3-30b-a3b-instruct-2507",
			Price: Pricing{InputUSDPer1M: 0.150, OutputUSDPer1M: 0.600, CacheReadMultiplier: 0.1684}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.100, OutputUSDPer1M: 0.300, CacheReadMultiplier: 0.10}},
	}},
	{ID: "qwen/qwen3-coder", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 262_144, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/qwen3-coder-480b-a35b-instruct",
			Price: Pricing{InputUSDPer1M: 0.900, OutputUSDPer1M: 2.700, CacheReadMultiplier: 0.1684}},
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 1.000, OutputUSDPer1M: 5.000, CacheReadMultiplier: 0.10}},
	}},
	{ID: "qwen/qwen3.5-flash-02-23", Source: SourceOpenSource, Tier: TierLow, ContextWindow: 1_000_000, MaxOutputTokens: 65_536, ImageInput: ImageInputUnsupported, Providers: []ProviderBinding{
		{Provider: providers.ProviderOpenRouter, Price: Pricing{InputUSDPer1M: 0.050, OutputUSDPer1M: 0.150, CacheReadMultiplier: 0.10}},
	}},
	{ID: "qwen/qwen3.7-plus", Source: SourceOpenSource, ContextWindow: 262_144, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/qwen3p7-plus",
			Price: Pricing{InputUSDPer1M: 0.400, OutputUSDPer1M: 1.600, CacheReadMultiplier: 0.20}},
	}},
	{ID: "qwen/qwen3.8-max", Source: SourceOpenSource, Tier: TierHigh, ContextWindow: 131_072, Providers: []ProviderBinding{
		{Provider: providers.ProviderFireworks, UpstreamID: "accounts/fireworks/models/qwen3p8-max",
			Price: Pricing{InputUSDPer1M: 2.000, OutputUSDPer1M: 6.000, CacheReadMultiplier: 0.125}},
	}},
}
