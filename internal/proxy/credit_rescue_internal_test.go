package proxy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
)

func TestAutoCreditRescueDoesNotReadmitExcludedSibling(t *testing.T) {
	ctx := requestcontext.WithTurnFailures(t.Context())
	primary := router.Decision{Model: "qwen/qwen4-35b-a3b", Provider: providers.ProviderOpenRouter}
	alternate := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
	requestcontext.RecordTurnCreditBlock(ctx, primary.Provider)
	req := router.Request{EnabledProviders: map[string]struct{}{primary.Provider: {}, alternate.Provider: {}}}
	svc := NewService(nil, dispatch.NewClients(nil), nil, nil, false, "", "", nil)
	svc.credentials.KeyedProviders = req.EnabledProviders
	port := rescueRoutingPort{svc}
	targets := []router.Decision{alternate}
	require.Equal(t, targets, port.AutoRescue(ctx, "", req, primary, targets))
	req.Candidates.AutomaticExcludedModels = map[string]struct{}{alternate.Model: {}}
	require.Empty(t, port.AutoRescue(ctx, "", req, primary, targets))
	require.Contains(t, req.EnabledProviders, primary.Provider)
}
