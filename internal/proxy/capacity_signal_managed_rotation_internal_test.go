package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openai"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/subscriptions"
)

type rotationSeatLeaser struct{ scriptedSubscriptionLeaser }

func (l *rotationSeatLeaser) Lease(_ context.Context, owner auth.SubscriptionOwner, _ subscriptions.Provider, _ string) (subscriptions.Lease, bool, error) {
	for _, id := range owner.ExcludedAccountIDs {
		if id == "seat-2" {
			return subscriptions.Lease{}, true, subscriptions.ErrNoAvailableAccount
		}
	}
	return subscriptions.Lease{
		AccountID:       "seat-1",
		OwnerID:         "synthetic-owner",
		Tier:            auth.SubscriptionTierPersonal,
		AccessToken:     "seat-1",
		ProviderAccount: "synthetic-provider",
	}, true, nil
}

// A managed account whose attempt dies with a connection reset after the
// request was sent may already have been accepted upstream. Rotation to a
// second account that refuses with a definitive 503 must not turn the turn
// into a safe capacity signal: the final error hides the earlier attempt.
func TestManagedRotationKeepsAmbiguityFromAnEarlierAccountAttempt(t *testing.T) {
	for _, tc := range []struct {
		name         string
		firstSeat    func(w http.ResponseWriter)
		wantOutcome  dispatch.ExhaustionOutcome
		wantWireCode string
		wantHint     bool
	}{
		{
			name: "reset after send then definitive 503 stays ambiguous",
			firstSeat: func(w http.ResponseWriter) {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, _ := hj.Hijack()
					_ = conn.Close()
				}
			},
			wantOutcome:  dispatch.ExhaustionAmbiguous,
			wantWireCode: ingress.CapacityOutcomeUnknownCode,
		},
		{
			name: "definitive 503 on every seat stays capacity",
			firstSeat: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"type":"server_error","message":"overloaded"}}`)
			},
			wantOutcome:  dispatch.ExhaustionTransient,
			wantWireCode: ingress.CapacityExhaustedCode,
			wantHint:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bearers []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveSyntheticCodexQuota(w, r) {
					return
				}
				bearer := r.Header.Get("Authorization")
				bearers = append(bearers, bearer)
				if bearer == "Bearer seat-1" {
					tc.firstSeat(w)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"type":"server_error","message":"overloaded"}}`)
			}))
			defer server.Close()
			client := openai.NewClient("synthetic-api-key", server.URL)
			client.SetCodexBaseURL(server.URL)
			svc := withHMMPorts(NewService(staticRouter{decision: router.Decision{Provider: providers.ProviderOpenAI, Model: codexCoveredModel, Reason: "test"}},
				dispatch.NewClients(map[string]providers.Client{providers.ProviderOpenAI: client}), nil, nil, false, providers.ProviderOpenAI, codexCoveredModel, nil)).
				WithManagedSubscriptions(&rotationSeatLeaser{}).
				WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderOpenAI: {}})
			ctx := context.WithValue(managedSubscriptionContext(auth.SubscriptionProviderCodex), requestcontext.InstallationIDContextKey{}, "11111111-1111-1111-1111-111111111111")
			body := `{"model":"` + codexCoveredModel + `","stream":false,"messages":[{"role":"user","content":"synthetic"}]}`
			rec := httptest.NewRecorder()
			err := svc.ProxyOpenAIChatCompletion(ctx, []byte(body), rec, httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", strings.NewReader(body)))

			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			require.GreaterOrEqual(t, len(bearers), 2, "the pool must have rotated to a second seat: %v", bearers)
			t.Logf("PROBE bearers=%v outcome=%v cause=%v", bearers, dispatch.ExhaustionOutcomeOf(err), dispatch.ExhaustedCause(err))
			assert.Equal(t, tc.wantOutcome, dispatch.ExhaustionOutcomeOf(err))
			cls, ok := ClassifyDispatchError(err)
			require.True(t, ok)
			assert.Equal(t, tc.wantWireCode, ingress.OpenAIErrorCode(cls.Kind))
			assert.Equal(t, tc.wantHint, cls.RetryAfter)
			if tc.wantOutcome == dispatch.ExhaustionAmbiguous {
				assert.True(t, cls.NoClientRetry)
				assert.NotContains(t, rec.Body.String(), "please retry")
			}
			assert.NotContains(t, rec.Body.String(), "overloaded", "upstream detail must never reach the client")
		})
	}
}
