package proxy_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

func TestAutoForbiddenBillingBlockHidesBodyWhenEveryLaneIsBlocked(t *testing.T) {
	const primary = "claude-fable-5-2"
	const sibling = "gpt-6.3-astra"
	const blockedBody = `{"success":false,"error":{"code":"INSUFFICIENT_WALLET_BALANCE","message":"Wallet balance is too low to start a usage-metered request","details":{"remaining":0}}}`

	var blocked atomic.Int32
	server := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			blocked.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, blockedBody)
		}))
	}
	first, second := server(), server()
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)

	md := &router.RoutingMetadata{
		CandidateModels:    []string{primary, sibling},
		CandidateProviders: map[string]string{primary: providers.ProviderAnthropic, sibling: providers.ProviderFireworks},
	}
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: router.Decision{Model: primary, Provider: providers.ProviderAnthropic, Metadata: md}},
		dispatch.NewClients(map[string]providers.Client{
			providers.ProviderAnthropic: openaicompat.NewClient("synthetic", first.URL),
			providers.ProviderFireworks: openaicompat.NewClient("synthetic", second.URL),
		}), nil, newFakePinStore(), false, providers.ProviderAnthropic, primary, newCaptureTelemetry()), hmm.ServingPorts())
	svc.WithRetrySleep(noRetrySleep).WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}, providers.ProviderFireworks: {}})

	ctx := authedCtx("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	rec := httptest.NewRecorder()
	err := svc.ProxyMessages(ctx, []byte(`{"model":"auto","max_tokens":512,"stream":false,"messages":[{"role":"user","content":"hello"}]}`), rec, req)

	require.Error(t, err, "an exhausted set of lanes still fails the turn")
	require.GreaterOrEqual(t, blocked.Load(), int32(1))
	require.NotContains(t, rec.Body.String(), "Wallet balance", "the blocked upstream text must never reach the client")
	require.NotContains(t, rec.Body.String(), "INSUFFICIENT_WALLET_BALANCE")
	require.NotContains(t, rec.Body.String(), "usage-metered")
}
