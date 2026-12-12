package admin

import (
	"net/http"
	"net/url"
	"strings"

	"weave-os/router/internal/providers"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/server/middleware"

	"github.com/gin-gonic/gin"
)

type Config struct {
	CookieInsecure            bool
	StickyDecisionTTL         string
	OtelEnabled               bool
	HasDeploymentProviderKey  func(provider string) bool
	DeploymentProviderBaseURL func(provider string) string
}

func (c Config) secureCookie() bool { return !c.CookieInsecure }

func (c Config) deploymentProviderKey(provider string) bool {
	return c.HasDeploymentProviderKey != nil && c.HasDeploymentProviderKey(provider)
}

func (c Config) deploymentProviderBaseURL(provider string) string {
	if c.DeploymentProviderBaseURL == nil {
		return ""
	}
	return c.DeploymentProviderBaseURL(provider)
}

func baseURLHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		if parsed, err = url.Parse("//" + raw); err != nil {
			return ""
		}
	}
	return parsed.Hostname()
}

type deploymentProviderResponse struct {
	Provider    string   `json:"provider"`
	BaseURLHost string   `json:"base_url_host,omitempty"`
	Models      []string `json:"models"`
}

func deploymentProviders(cfg Config) []deploymentProviderResponse {
	out := make([]deploymentProviderResponse, 0)
	for _, provider := range providers.AllProviders() {
		if !providers.IsGateway(provider) || !cfg.deploymentProviderKey(provider) {
			continue
		}
		out = append(out, deploymentProviderResponse{
			Provider:    provider,
			BaseURLHost: baseURLHost(cfg.deploymentProviderBaseURL(provider)),
			Models:      catalog.ModelsForGateway(provider),
		})
	}
	return out
}

type configResponse struct {
	StickyDecisionTTL   string                       `json:"sticky_decision_ttl_ms"`
	OtelEnabled         bool                         `json:"otel_enabled"`
	EnvProviderKeys     []string                     `json:"env_provider_keys"`
	DeploymentProviders []deploymentProviderResponse `json:"deployment_providers"`
}

func ConfigHandler(cfg Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		if middleware.AdminPrincipalFrom(c) == nil && middleware.InstallationFrom(c) == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid_key"})
			return
		}
		providerOrder := providers.AllProviders()
		envKeyed := make([]string, 0, len(providerOrder))
		for _, p := range providerOrder {
			if cfg.deploymentProviderKey(p) {
				envKeyed = append(envKeyed, p)
			}
		}
		stickyTTL := cfg.StickyDecisionTTL
		if stickyTTL == "" {
			stickyTTL = "0"
		}
		c.JSON(http.StatusOK, configResponse{
			StickyDecisionTTL:   stickyTTL,
			OtelEnabled:         cfg.OtelEnabled,
			EnvProviderKeys:     envKeyed,
			DeploymentProviders: deploymentProviders(cfg),
		})
	}
}
