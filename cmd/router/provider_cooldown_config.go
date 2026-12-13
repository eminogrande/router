package main

import "weave-os/router/internal/dispatch"

func providerCooldownsFromEnv() *dispatch.ProviderCooldowns {
	return dispatch.NewProviderCooldowns(parseEnvInt("ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS", dispatch.DefaultProviderCooldownSeconds))
}
