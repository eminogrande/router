package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"weave-os/router/internal/api/anthropic"
	"weave-os/router/internal/api/openai"
	"weave-os/router/internal/billing"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router/eligibility"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The rescue walk builds its terminal error with dispatch.Exhausted (every
// route refused, nothing reached the caller) or dispatch.ExhaustedCommitted
// (an upstream failed after answer bytes were committed), wrapping the last
// refusal as the cause. These helpers build the same shapes without I/O.
func exhaustedBy(status int) error {
	return dispatch.Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: status, Body: []byte(`{"error":{"message":"private-upstream-detail"}}`)})
}

func exhaustedCommittedBy(status int) error {
	return dispatch.ExhaustedCommitted(context.Background(), &providers.UpstreamErrorResponse{Status: status, Body: []byte(`{"error":{"message":"private-upstream-detail"}}`)})
}

type failingProxy struct{ err error }

func (p failingProxy) ProxyMessages(context.Context, []byte, http.ResponseWriter, *http.Request) error {
	return p.err
}

func (p failingProxy) ProxyOpenAIChatCompletion(context.Context, []byte, http.ResponseWriter, *http.Request) error {
	return p.err
}

func (p failingProxy) ProxyOpenAIResponses(context.Context, []byte, http.ResponseWriter, *http.Request) error {
	return p.err
}

type capacitySurface struct {
	name     string
	path     string
	body     string
	register func(engine *gin.Engine, svc failingProxy, vocab ingress.ErrorVocabulary)
	codePath string
	typePath string
}

func capacitySurfaces() []capacitySurface {
	return []capacitySurface{
		{
			name: "messages", path: "/v1/messages", body: `{"model":"auto","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
			register: func(engine *gin.Engine, svc failingProxy, v ingress.ErrorVocabulary) {
				engine.POST("/v1/messages", anthropic.MessagesHandler(svc, nil, v))
			},
			codePath: "error.code", typePath: "error.type",
		},
		{
			name: "chat", path: "/v1/chat/completions", body: `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`,
			register: func(engine *gin.Engine, svc failingProxy, v ingress.ErrorVocabulary) {
				engine.POST("/v1/chat/completions", openai.ChatCompletionHandler(svc, nil, v))
			},
			codePath: "error.code", typePath: "error.type",
		},
		{
			name: "responses", path: "/v1/responses", body: `{"model":"auto","input":"hi"}`,
			register: func(engine *gin.Engine, svc failingProxy, v ingress.ErrorVocabulary) {
				engine.POST("/v1/responses", openai.ResponsesHandler(svc, nil, v))
			},
			codePath: "error.code", typePath: "error.type",
		},
	}
}

func postCapacityTurn(t *testing.T, s capacitySurface, err error) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	s.register(engine, failingProxy{err: err}, ingress.ErrorVocabulary{Classify: proxy.ClassifyDispatchError, TerminalMessage: proxy.TerminalErrorMessage})
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.path, strings.NewReader(s.body)))
	return rec
}

// Transient exhaustion on every route is the one outcome a T3/Pi caller may
// wait on: the router already spent its bounded retry window, nothing reached
// the caller, and nothing was charged. The wire says so with a stable code and
// a bounded retry hint instead of the bare 503 every refusal shared before.
func TestCapacitySignal_TransientExhaustionIsMachineReadable(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusBadGateway} {
		for _, s := range capacitySurfaces() {
			t.Run(s.name+"/"+http.StatusText(status), func(t *testing.T) {
				rec := postCapacityTurn(t, s, exhaustedBy(status))

				require.Equal(t, http.StatusServiceUnavailable, rec.Code, "status stays 503 for compatibility")
				assert.Equal(t, "10", rec.Header().Get("Retry-After"), "bounded hint: the walk's backoff ceiling")
				assert.Empty(t, rec.Header().Get("x-should-retry"), "a retry is safe")
				assert.Equal(t, "api_error", gjson.Get(rec.Body.String(), s.typePath).String())
				assert.Equal(t, "capacity_exhausted", gjson.Get(rec.Body.String(), s.codePath).String(), "body: %s", rec.Body.String())
				assert.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "All models are busy right now")
				assert.NotContains(t, rec.Body.String(), "private-upstream-detail")
			})
		}
	}
}

// An upstream that failed after answer bytes reached the caller is ambiguous:
// a blind retry may repeat work. The code names that and the header tells an
// auto-retrying client to stop, while the status and message stay as before.
func TestCapacitySignal_CommittedExhaustionIsAmbiguousNotRetryable(t *testing.T) {
	for _, s := range capacitySurfaces() {
		t.Run(s.name, func(t *testing.T) {
			rec := postCapacityTurn(t, s, exhaustedCommittedBy(http.StatusServiceUnavailable))

			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Empty(t, rec.Header().Get("Retry-After"), "an ambiguous turn must not invite a retry")
			assert.Equal(t, "false", rec.Header().Get("x-should-retry"))
			assert.Equal(t, "upstream_outcome_unknown", gjson.Get(rec.Body.String(), s.codePath).String(), "body: %s", rec.Body.String())
			assert.NotContains(t, gjson.Get(rec.Body.String(), "error.message").String(), "please retry")
			assert.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "outcome is unknown")
		})
	}
}

// Every route refusing permanently is not a capacity outage: the caller must
// not wait on capacity. The response stays byte-compatible with the previous
// contract and carries no capacity code.
func TestCapacitySignal_PermanentExhaustionCarriesNoCapacityCode(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		for _, s := range capacitySurfaces() {
			t.Run(s.name+"/"+http.StatusText(status), func(t *testing.T) {
				rec := postCapacityTurn(t, s, exhaustedBy(status))

				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				assert.Empty(t, rec.Header().Get("Retry-After"), "unchanged: the historical busy 503 carried no Retry-After on this path")
				assert.Empty(t, rec.Header().Get("x-should-retry"))
				assert.NotEqual(t, "capacity_exhausted", gjson.Get(rec.Body.String(), s.codePath).String())
				assert.NotEqual(t, "upstream_outcome_unknown", gjson.Get(rec.Body.String(), s.codePath).String())
				assert.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "All models are busy right now")
			})
		}
	}
}

// Pre-dispatch auth, policy, entitlement and request failures keep their own
// refusal codes and statuses: the capacity code never masks them.
func TestCapacitySignal_PermanentRefusalsKeepTheirOwnContract(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		kind   ingress.DispatchErrorKind
	}{
		{err: eligibility.ErrModelIneligible, status: http.StatusForbidden, kind: ingress.DispatchErrorProductIneligible},
		{err: billing.ErrUserMonthlySpendLimitReached, status: http.StatusPaymentRequired, kind: ingress.DispatchErrorUserSpendLimitReached},
		{err: credentials.ErrWeaveCreditsDisabled, status: http.StatusPaymentRequired, kind: ingress.DispatchErrorWeaveCreditsDisabled},
	} {
		cls, ok := proxy.ClassifyDispatchError(tc.err)
		require.True(t, ok, "%v", tc.err)
		assert.Equal(t, tc.status, cls.Status, "%v", tc.err)
		assert.Equal(t, tc.kind, cls.Kind, "%v", tc.err)
		assert.False(t, ingress.IsCapacitySignal(cls.Kind), "%v", tc.err)
		assert.Empty(t, ingress.OpenAIErrorCode(cls.Kind), "%v: refusal codes stay on their own contract", tc.err)
	}
}
