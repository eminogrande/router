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
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

// CodeFast signals an exhausted wallet and an excluded model package with HTTP
// 403 and a JSON body, not 402. The router must treat either as a skippable
// provider block and fail over to the next eligible provider instead of
// surfacing the upstream text.
func TestAutoForbiddenBillingBlockSwitchesProvider(t *testing.T) {
	const primary = "claude-fable-5-2"
	const sibling = "deepseek/deepseek-v4-pro"

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "no_active_package", body: `{"success":false,"error":{"code":"NO_ACTIVE_PACKAGE","message":"API access denied","details":{"allowed":false,"remaining":0,"error_code":"NO_ACTIVE_PACKAGE","payg_excluded":true}}}`},
		{name: "wallet", body: `{"success":false,"error":{"code":"INSUFFICIENT_WALLET_BALANCE","message":"Wallet balance is too low to start a usage-metered request"}}`},
		{name: "model_not_included", body: `{"type":"error","error":{"type":"permission_error","code":"MODEL_NOT_INCLUDED","message":"The model is not included in this package."}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused, served atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				refused.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(first.Close)
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served.Add(1)
				writeOpenAISuccess(w, sibling)
			}))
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
			body := []byte(`{"model":"auto","max_tokens":512,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
			rec := httptest.NewRecorder()
			err := svc.ProxyMessages(ctx, body, rec, req)

			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.EqualValues(t, 1, refused.Load())
			require.EqualValues(t, 1, served.Load())
			require.Equal(t, providers.ProviderFireworks, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.NotContains(t, rec.Body.String(), "Wallet balance")
			require.NotContains(t, rec.Body.String(), "not included in this package")
			require.NotContains(t, rec.Body.String(), "API access denied")
			require.NotContains(t, rec.Body.String(), "NO_ACTIVE_PACKAGE")
		})
	}
}
