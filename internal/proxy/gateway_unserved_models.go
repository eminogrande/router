package proxy

import (
	"context"
	"strings"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
)

func gatewayModelKey(endpoint, provider, model string) string {
	if !providers.IsGateway(provider) || model == "" {
		return ""
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if endpoint == "" {
		endpoint = provider
	}
	return endpoint + "|" + model
}

func rememberGatewayLacksModel(ctx context.Context, engine *dispatch.Engine, provider, model string) {
	key := gatewayModelKey(requestcontext.EffectiveBaseURL(ctx, ""), provider, model)
	if key == "" {
		return
	}
	engine.RememberGatewayLacksModel(key)
}

func forgetGatewayLacksModel(ctx context.Context, engine *dispatch.Engine, provider, model string) {
	key := gatewayModelKey(requestcontext.EffectiveBaseURL(ctx, ""), provider, model)
	if key == "" {
		return
	}
	engine.ForgetGatewayLacksModel(key)
}
