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
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
)

func TestFinalErrorIsGenericForEveryLastUpstreamStatus(t *testing.T) {
	writers := map[string]func(http.ResponseWriter, error){
		"buffered":  flushBufferedIfPresent,
		"openai":    flushUpstreamErrorAsOpenAI,
		"anthropic": flushUpstreamErrorAsAnthropic,
	}
	for name, flush := range writers {
		t.Run(name, func(t *testing.T) {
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
					rec := httptest.NewRecorder()
					_, err := dispatchFinalRefusal(t, rec, flush, status)
					require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
					assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
					assert.NotContains(t, rec.Body.String(), "private-upstream-detail")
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
