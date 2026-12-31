package main

import (
	"os"
	"sort"
	"strings"

	"weave-os/router/internal/api/admin"
	"weave-os/router/internal/config"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/refreshchecklist"
	"weave-os/router/internal/router"
	"weave-os/router/internal/server"
	"weave-os/router/internal/server/middleware"
)

func init() {
	middleware.Configure(middlewareConfigFromEnv())
}

func withEnvServerConfig(features server.Features, defaultStrategy router.Strategy) server.Features {
	features.DefaultStrategy = defaultStrategy
	features.InternalServiceToken = internalServiceTokenFromEnv()
	features.Admin = adminConfigFromEnv()
	features.UIDisabled = !uiEnabledFromEnv()
	return features
}

func withModelDiscovery(features server.Features, envKeyedProviders map[string]struct{}) server.Features {
	configured := make([]string, 0, len(envKeyedProviders))
	for name := range envKeyedProviders {
		configured = append(configured, name)
	}
	sort.Strings(configured)
	features.ModelDiscoveryProviders = configured
	return features
}

// withRefreshChecklist wires the read-only operator checklist report when its
// path is configured. Unset keeps every refresh step unknown on /ui/health.
func withRefreshChecklist(features server.Features) server.Features {
	if path := strings.TrimSpace(config.GetOr("ROUTER_REFRESH_CHECKLIST_PATH", "")); path != "" {
		features.RefreshChecklist = refreshchecklist.NewFileReader(path)
	}
	return features
}

func defaultStrategyFromEnv() (router.Strategy, error) {
	return server.ParseDefaultStrategy(os.Getenv("ROUTER_DEFAULT_STRATEGY"))
}

func internalServiceTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv("ROUTER_INTERNAL_SERVICE_TOKEN"))
}

func adminConfigFromEnv() admin.Config {
	return admin.Config{
		CookieInsecure:           os.Getenv("ROUTER_COOKIE_INSECURE") == "true",
		StickyDecisionTTL:        config.GetOr("ROUTER_STICKY_DECISION_TTL_MS", "0"),
		OtelEnabled:              config.GetOr("OTEL_EXPORTER_OTLP_ENDPOINT", "") != "",
		HasDeploymentProviderKey: deploymentProviderKeyFromEnv,
	}
}

func deploymentProviderKeyFromEnv(provider string) bool {
	return config.GetOr(providers.APIKeyEnvVar(provider), "") != ""
}

func middlewareConfigFromEnv() middleware.Config {
	return middleware.Config{
		InferenceOrganizationAllowlist: middleware.ParseOrganizationAllowlist(config.GetOr("ROUTER_INFERENCE_ORGANIZATION_ALLOWLIST", "")),
	}
}
