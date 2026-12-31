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
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/hmm"
)

// Same clean 503 on both ingress surfaces with no private detail or upstream
// header leaking; the body is generic per outcome (transient refusals carry
// the capacity code, permanent ones stay uncoded) rather than across both.
func TestProxyFinalErrorIsGenericPerOutcomeAfterEveryRouteRefuses(t *testing.T) {
	for _, surface := range []string{"messages", "chat"} {
		t.Run(surface, func(t *testing.T) {
			bodies := map[dispatch.ExhaustionOutcome]string{}
			for _, tc := range []struct {
				status int
				want   dispatch.ExhaustionOutcome
			}{
				{http.StatusBadRequest, dispatch.ExhaustionPermanent},
				{http.StatusUnauthorized, dispatch.ExhaustionPermanent},
				{http.StatusForbidden, dispatch.ExhaustionPermanent},
				{http.StatusTooManyRequests, dispatch.ExhaustionTransient},
				{http.StatusBadGateway, dispatch.ExhaustionTransient},
				{http.StatusServiceUnavailable, dispatch.ExhaustionTransient},
			} {
				status := tc.status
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
					if surface == "messages" {
						err = svc.ProxyMessages(context.Background(), body, rec, req)
					} else {
						err = svc.ProxyOpenAIChatCompletion(context.Background(), body, rec, req)
					}
					require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
					assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
					assert.NotContains(t, rec.Body.String(), "private-primary-detail")
					assert.NotContains(t, rec.Body.String(), "private-last-detail")
					assert.Empty(t, rec.Header().Get("X-Upstream-Private"))
					assert.Contains(t, rec.Body.String(), "All models are busy right now")
					outcome := dispatch.ExhaustionOutcomeOf(err)
					assert.Equal(t, tc.want, outcome, "status %d must classify as %v", status, tc.want)
					if seen, ok := bodies[outcome]; ok {
						assert.Equal(t, seen, rec.Body.String())
					} else {
						bodies[outcome] = rec.Body.String()
					}
				})
			}
			assert.Contains(t, bodies[dispatch.ExhaustionTransient], ingress.CapacityExhaustedCode)
			assert.NotContains(t, bodies[dispatch.ExhaustionPermanent], ingress.CapacityExhaustedCode)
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
