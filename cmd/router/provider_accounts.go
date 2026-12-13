package main

import (
	"time"

	"weave-os/router/internal/config"
	"weave-os/router/internal/paymentedge"
	"weave-os/router/internal/provideraccounts"
	"weave-os/router/internal/providers"
	providerhttp "weave-os/router/internal/providers/httputil"
	openaicompat "weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/server"
)

const (
	orcaRouterProvider = "orcarouter"
	orcaRouterBaseURL  = "https://api.orcarouter.ai/v1"
	zaiProvider        = "zai"
	zaiBaseURL         = "https://api.z.ai/api/paas/v4"
)

func withProviderAccounts(features server.Features, journal *paymentedge.PostgresJournal) server.Features {
	if journal != nil {
		features.PaidWallets = journal
	}
	client := providerhttp.NewClient(providerhttp.NewTransport(5*time.Second, 5*time.Second))
	features.ProviderAccounts = provideraccounts.New(features.TelemetryQueries, deploymentProviderAccountSettings(), client, time.Now)
	return features
}

func deploymentProviderAccountSettings() provideraccounts.Settings {
	return provideraccounts.Settings{
		Accounts:             deploymentProviderAccounts(),
		SubscriptionProvider: providers.ProviderOpenAI,
	}
}

func deploymentProviderAccounts() []provideraccounts.Config {
	return []provideraccounts.Config{
		{
			Provider: providers.ProviderOpenAIGateway,
			BaseURL:  config.GetOr("OPENAI_GATEWAY_BASE_URL", ""),
			APIKey:   config.GetOr("OPENAI_GATEWAY_TOKEN", ""),
		},
		{
			Provider: providers.ProviderMiniMax,
			BaseURL:  config.GetOr("MINIMAX_BASE_URL", openaicompat.MiniMaxBaseURL(config.GetOr("MINIMAX_REGION", "global"))),
			APIKey:   config.GetOr("MINIMAX_API_KEY", ""),
		},
		{
			Provider:   providers.ProviderOpenRouter,
			BaseURL:    config.GetOr("OPENROUTER_BASE_URL", openaicompat.DefaultBaseURL),
			APIKey:     config.GetOr("OPENROUTER_API_KEY", ""),
			CreditPath: "credits",
		},
		{
			Provider:   orcaRouterProvider,
			BaseURL:    config.GetOr("ORCAROUTER_BASE_URL", orcaRouterBaseURL),
			APIKey:     config.GetOr("ORCAROUTER_API_KEY", ""),
			CreditPath: "credits",
		},
		{
			Provider: providers.ProviderAllModels,
			BaseURL:  config.GetOr("ALLMODELS_BASE_URL", openaicompat.AllModelsBaseURL),
			APIKey:   config.GetOr("ALLMODELS_API_KEY", ""),
		},
		{
			Provider: zaiProvider,
			BaseURL:  config.GetOr("ZAI_BASE_URL", zaiBaseURL),
			APIKey:   config.GetOr("ZAI_API_KEY", ""),
		},
	}
}
