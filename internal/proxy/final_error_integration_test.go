package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

func TestProxyFinalErrorIsGenericAfterEveryRouteRefuses(t *testing.T) {
	for _, ingress := range []string{"messages", "chat"} {
		t.Run(ingress, func(t *testing.T) {
			var genericBody string
			for _, status := range []int{
				http.StatusBadRequest,
				http.StatusUnauthorized,
				http.StatusForbidden,
				http.StatusTooManyRequests,
				http.StatusBadGateway,
				http.StatusServiceUnavailable,
			} {
				t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
					primary := refusingUpstream(http.StatusBadRequest, "private-primary-detail")
					defer primary.Close()
					fallback := refusingUpstream(status, "private-last-detail")
					defer fallback.Close()
					svc := proxy.WithStrategyPorts(proxy.NewService(
						&fakeRouter{decision: router.Decision{Provider: "fireworks", Model: "deepseek/deepseek-v4-pro"}},
						dispatch.NewClients(map[string]providers.Client{
							"fireworks":  openaicompat.NewClient("test-fw-key", primary.URL),
							"openrouter": openaicompat.NewClient("test-or-key", fallback.URL),
						}), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil), hmm.ServingPorts()).
						WithDeploymentKeyedProviders(map[string]struct{}{"fireworks": {}, "openrouter": {}}).
						WithRetrySleep(noRetrySleep)
					rec := httptest.NewRecorder()
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
					body := []byte(`{"model":"deepseek/deepseek-v4-pro","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
					var err error
					if ingress == "messages" {
						err = svc.ProxyMessages(context.Background(), body, rec, req)
					} else {
						err = svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req)
					}
					require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
					assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
					assert.NotContains(t, rec.Body.String(), "private-primary-detail")
					assert.NotContains(t, rec.Body.String(), "private-last-detail")
					assert.Empty(t, rec.Header().Get("X-Upstream-Private"))
					if genericBody == "" {
						genericBody = rec.Body.String()
					} else {
						assert.Equal(t, genericBody, rec.Body.String())
					}
				})
			}
		})
	}
}

func refusingUpstream(status int, detail string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Private", detail)
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"message":%q}}`, detail)
	}))
}
