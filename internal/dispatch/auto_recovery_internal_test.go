package dispatch

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/inference"
	"weave-os/router/internal/observability"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
)

// A refused provider key is recognised for the log line only. The route stays
// in Auto's pool and in the sibling walk, so the upstream's own refusal moves
// the walk on instead of the recognised wording hiding the route.
func TestAutoRecoveryRecognisesRejectedKeyForLogsOnly(t *testing.T) {
	var logs bytes.Buffer
	ctx := observability.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)))
	pool := map[string]string{providers.ProviderOpenRouter: "shared-key", providers.ProviderFireworks: "shared-key"}
	recovery := &AutoRecovery{
		Providers: func() map[string]string { return pool },
		Allowed:   func(context.Context, router.Decision) bool { return false },
	}
	shared := router.Decision{Model: "deepseek/deepseek-v4-pro", Provider: providers.ProviderFireworks}
	refused := &providers.UpstreamErrorResponse{
		Status: http.StatusUnauthorized,
		Body:   []byte(`{"error":{"type":"invalid_request_error","code":"invalid_api_key"}}`),
	}

	recovery.observe(ctx, Attempt{Target: inference.Target{CatalogID: "qwen/qwen4-35b-a3b", Provider: providers.ProviderOpenRouter}}, refused)

	require.Equal(t, map[string]string{providers.ProviderOpenRouter: "shared-key", providers.ProviderFireworks: "shared-key"}, recovery.providers())
	require.False(t, recovery.skip(providers.ProviderFireworks))
	require.False(t, recovery.skipSibling(shared))
	require.Contains(t, logs.String(), "refusal_reason=provider_key")
	require.Contains(t, logs.String(), "upstream_status=401")
}
