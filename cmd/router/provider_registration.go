package main

import (
	"log/slog"
	"net/http"

	"weave-os/router/internal/config"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/anthropic"
	openaiCompatProvider "weave-os/router/internal/providers/openaicompat"
)

func registerDeploymentKeyedProvider(
	providerMap map[string]providers.Client,
	envKeyedProviders map[string]struct{},
	logger *slog.Logger,
	name, displayName, keyEnvVar, baseURL string,
	byokOnly bool,
	newClient func(key, baseURL string) providers.Client,
	extraLogAttrs ...any,
) {
	key := ""
	if !byokOnly {
		key = config.GetOr(keyEnvVar, "")
	}
	providerMap[name] = newClient(key, baseURL)
	switch {
	case byokOnly:
		logger.Info(displayName+" provider enabled (BYOK only)", "base_url", baseURL)
	case key != "":
		envKeyedProviders[name] = struct{}{}
		logger.Info(displayName+" provider enabled", append([]any{"base_url", baseURL}, extraLogAttrs...)...)
	default:
		logger.Info(displayName+" provider registered (BYOK only — set "+keyEnvVar+" for deployment-level use)", "base_url", baseURL)
	}
}

func registerConcentrateProviders(
	providerMap map[string]providers.Client,
	envKeyedProviders map[string]struct{},
	logger *slog.Logger,
	byokOnly bool,
	discoveryHTTPClient *http.Client,
) {
	{
		registerDeploymentKeyedProvider(providerMap, envKeyedProviders, logger,
			providers.ProviderConcentrate, "Concentrate", "CONCENTRATE_API_KEY", config.GetOr("CONCENTRATE_BASE_URL", openaiCompatProvider.ConcentrateBaseURL), byokOnly,
			func(key, baseURL string) providers.Client {
				return openaiCompatProvider.NewClientWithModelIDMap(key, baseURL, upstreamIDsForProvider(providers.ProviderConcentrate), openaiCompatProvider.WithModelListHTTPClient(discoveryHTTPClient))
			})
	}

	{
		concentrateAnthropicKey := ""
		if !byokOnly {
			concentrateAnthropicKey = config.GetOr(providers.APIKeyEnvVar(providers.ProviderConcentrateAnthropic), "")
		}
		concentrateMessagesBaseURL := config.GetOr("CONCENTRATE_MESSAGES_BASE_URL", anthropic.ConcentrateMessagesBaseURL)
		providerMap[providers.ProviderConcentrateAnthropic] = anthropic.NewClient(
			concentrateAnthropicKey, concentrateMessagesBaseURL,
			anthropic.WithAuthScheme(anthropic.AuthBearer),
			anthropic.WithModelListHTTPClient(discoveryHTTPClient)).
			WithModelIDMap(upstreamIDsForProvider(providers.ProviderConcentrateAnthropic))
		if concentrateAnthropicKey != "" {
			envKeyedProviders[providers.ProviderConcentrateAnthropic] = struct{}{}
			logger.Info("Concentrate Anthropic provider enabled", "base_url", concentrateMessagesBaseURL)
		} else {
			logger.Info("Concentrate Anthropic provider registered (BYOK only — set CONCENTRATE_API_KEY for deployment-level use)", "base_url", concentrateMessagesBaseURL)
		}
	}
}

func registerExtraProviders(
	providerMap map[string]providers.Client,
	envKeyedProviders map[string]struct{},
	logger *slog.Logger,
	byokOnly bool,
	discoveryHTTPClient *http.Client,
) {
	registerWaferAnthropicProvider(providerMap, envKeyedProviders, logger, byokOnly, discoveryHTTPClient)
	registerConcentrateProviders(providerMap, envKeyedProviders, logger, byokOnly, discoveryHTTPClient)
	registerDeploymentKeyedProvider(providerMap, envKeyedProviders, logger,
		providers.ProviderCodeFastCodex, "CodeFast Codex", providers.APIKeyEnvVar(providers.ProviderCodeFastCodex),
		"https://api.codefast.app/codex-api/v1", byokOnly,
		func(key, baseURL string) providers.Client {
			return openaiCompatProvider.NewClient(key, baseURL, openaiCompatProvider.WithModelListHTTPClient(discoveryHTTPClient))
		})
	registerDeploymentKeyedProvider(providerMap, envKeyedProviders, logger,
		providers.ProviderCodeFastNova, "CodeFast Nova", providers.APIKeyEnvVar(providers.ProviderCodeFastNova),
		"https://api.codefast.app/claude-vertex-api/mode/nova-channel", byokOnly,
		func(key, baseURL string) providers.Client {
			return anthropic.NewClient(key, baseURL, anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey), anthropic.WithModelListHTTPClient(discoveryHTTPClient))
		})
	registerCodeFastBillingProviders(providerMap, envKeyedProviders, logger, byokOnly, discoveryHTTPClient)
	registerDeploymentKeyedProvider(providerMap, envKeyedProviders, logger,
		providers.ProviderAllModels, "AllModels", "ALLMODELS_API_KEY",
		config.GetOr("ALLMODELS_BASE_URL", openaiCompatProvider.AllModelsBaseURL), byokOnly,
		func(key, baseURL string) providers.Client {
			return openaiCompatProvider.NewClientWithModelIDMap(key, baseURL, upstreamIDsForProvider(providers.ProviderAllModels), openaiCompatProvider.WithModelListHTTPClient(discoveryHTTPClient)).
				WithProtectedHeaders(http.Header{"User-Agent": []string{openaiCompatProvider.AllModelsUserAgent}})
		})
}

func registerCodeFastBillingProviders(
	providerMap map[string]providers.Client,
	envKeyedProviders map[string]struct{},
	logger *slog.Logger,
	byokOnly bool,
	discoveryHTTPClient *http.Client,
) {
	for _, route := range []struct {
		provider, displayName string
		family                providers.TranslationFamily
	}{
		{providers.ProviderCodeFastUnlimitedOpenAI, "CodeFast unlimited OpenAI", providers.FamilyOpenAICompat},
		{providers.ProviderCodeFastUnlimitedAnthropic, "CodeFast unlimited Anthropic", providers.FamilyAnthropic},
		{providers.ProviderCodeFastUnlimitedOpenAI2, "CodeFast unlimited OpenAI (second key)", providers.FamilyOpenAICompat},
		{providers.ProviderCodeFastUnlimitedAnthropic2, "CodeFast unlimited Anthropic (second key)", providers.FamilyAnthropic},
		{providers.ProviderCodeFastPAYGOpenAI, "CodeFast PAYG OpenAI (explicit model only)", providers.FamilyOpenAICompat},
		{providers.ProviderCodeFastPAYGAnthropic, "CodeFast PAYG Anthropic (quarantined)", providers.FamilyAnthropic},
	} {
		baseURL := providers.CodeFastBaseURL(route.provider)
		if err := providers.ValidateCodeFastBaseURL(route.provider, baseURL); err != nil {
			panic(err)
		}
		registerDeploymentKeyedProvider(providerMap, envKeyedProviders, logger,
			route.provider, route.displayName, providers.APIKeyEnvVar(route.provider), baseURL, byokOnly,
			func(key, baseURL string) providers.Client {
				if route.family == providers.FamilyAnthropic {
					return anthropic.NewClient(key, baseURL,
						anthropic.WithAuthScheme(anthropic.AuthResolvedAPIKey),
						anthropic.WithModelListHTTPClient(discoveryHTTPClient)).
						WithModelIDMap(upstreamIDsForProvider(route.provider))
				}
				return openaiCompatProvider.NewClientWithModelIDMap(key, baseURL,
					upstreamIDsForProvider(route.provider),
					openaiCompatProvider.WithModelListHTTPClient(discoveryHTTPClient))
			})
	}
}

func registerWaferAnthropicProvider(
	providerMap map[string]providers.Client,
	envKeyedProviders map[string]struct{},
	logger *slog.Logger,
	byokOnly bool,
	discoveryHTTPClient *http.Client,
) {
	{
		waferAnthropicKey := ""
		if !byokOnly {
			waferAnthropicKey = config.GetOr(providers.APIKeyEnvVar(providers.ProviderWaferAnthropic), "")
		}
		waferMessagesBaseURL := anthropic.WaferMessagesBaseURL
		providerMap[providers.ProviderWaferAnthropic] = anthropic.NewClient(
			waferAnthropicKey, waferMessagesBaseURL,
			anthropic.WithAuthScheme(anthropic.AuthBearer),
			anthropic.WithModelListHTTPClient(discoveryHTTPClient)).
			WithProtectedHeaders(http.Header{"Wafer-ZDR": []string{"required"}}).
			WithModelIDMap(upstreamIDsForProvider(providers.ProviderWaferAnthropic))
		if waferAnthropicKey != "" {
			envKeyedProviders[providers.ProviderWaferAnthropic] = struct{}{}
			logger.Info("Wafer Anthropic provider enabled", "base_url", waferMessagesBaseURL)
		} else {
			logger.Info("Wafer Anthropic provider registered (BYOK only — set WAFER_API_KEY for deployment-level use)", "base_url", waferMessagesBaseURL)
		}
	}
}
