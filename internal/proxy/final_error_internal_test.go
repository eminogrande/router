package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

// Every route refusing must still answer with the same clean 503 and never
// leak the last upstream's private detail. Since the capacity signal, the body
// is generic per outcome instead of across all of them: transient refusals
// carry capacity_exhausted, permanent ones keep the uncoded body.
func TestFinalErrorIsGenericPerOutcomeForEveryLastUpstreamStatus(t *testing.T) {
	writers := map[string]func(http.ResponseWriter, error){
		"buffered":  flushBufferedIfPresent,
		"openai":    flushUpstreamErrorAsOpenAI,
		"anthropic": flushUpstreamErrorAsAnthropic,
	}
	for name, flush := range writers {
		t.Run(name, func(t *testing.T) {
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
				t.Run(fmt.Sprintf("status_%d", tc.status), func(t *testing.T) {
					rec := httptest.NewRecorder()
					_, err := dispatchFinalRefusal(t, rec, flush, tc.status)
					require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
					assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
					assert.NotContains(t, rec.Body.String(), "private-upstream-detail")
					assert.Contains(t, rec.Body.String(), "All models are busy right now")
					outcome := dispatch.ExhaustionOutcomeOf(err)
					assert.Equal(t, tc.want, outcome, "status %d must classify as %v", tc.status, tc.want)
					if seen, ok := bodies[outcome]; ok {
						assert.Equal(t, seen, rec.Body.String())
					} else {
						bodies[outcome] = rec.Body.String()
					}
				})
			}
			if name == "buffered" {
				return // the Gemini-shaped body carries no code
			}
			assert.Contains(t, bodies[dispatch.ExhaustionTransient], ingress.CapacityExhaustedCode)
			assert.NotContains(t, bodies[dispatch.ExhaustionPermanent], ingress.CapacityExhaustedCode)
			assert.NotEqual(t, bodies[dispatch.ExhaustionTransient], bodies[dispatch.ExhaustionPermanent])
		})
	}
}

func dispatchFinalRefusal(t *testing.T, rec *httptest.ResponseRecorder, flush func(http.ResponseWriter, error), lastStatus int) (int, error) {
	t.Helper()
	primary := &fakeClient{name: "primary", outcomes: []fakeOutcome{{err: &providers.UpstreamErrorResponse{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"private-upstream-detail-primary"}}`),
	}}}}
	fallback := &fakeClient{name: "fallback", outcomes: []fakeOutcome{{err: &providers.UpstreamErrorResponse{
		Status:  lastStatus,
		Headers: http.Header{"Content-Type": {"application/json"}, "X-Upstream-Private": {"detail"}},
		Body:    []byte(`{"error":{"message":"private-upstream-detail-last"}}`),
	}}}}
	svc := newServiceWithProviders(t, map[string]providers.Client{"primary": primary, "fallback": fallback})
	prelude := dispatch.NewPreludeBuffer(rec)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	return fallbackFor(svc).Dispatch(context.Background(), dispatch.FailoverInputs{
		Writer:          rec,
		Prelude:         prelude,
		InitialDecision: router.Decision{Model: "deepseek/deepseek-v4-pro"},
		Purpose:         inference.PurposeAnthropicMessages,
		Bindings:        []catalog.ProviderBinding{{Provider: "primary"}, {Provider: "fallback"}},
		Attempt: func(ctx context.Context, decision router.Decision, upstream dispatch.Upstream) error {
			prelude.Seal()
			return upstream.Proxy(ctx, decision, providers.PreparedRequest{}, prelude, req)
		},
		FlushErr: flush,
	})
}
