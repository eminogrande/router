package middleware

import (
	"context"
	"strings"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/router"
)

func installationDefaultRoutingModel(ctx context.Context) (router.RoutingModel, bool) {
	stored, _ := flags.StoredOverridesFromContext(ctx)
	configured := strings.TrimSpace(stored.Strings[flags.KeyInstallationDefaultModel])
	if configured == "" {
		return "", false
	}
	model, ok := router.ConfiguredRoutingModel(configured)
	if !ok {
		observability.FromContext(ctx).Debug("Installation default routing model is not a routing model; keeping automatic routing", "configured_model", configured)
		return "", false
	}
	return model, true
}
