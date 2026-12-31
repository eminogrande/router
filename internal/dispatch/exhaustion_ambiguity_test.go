package dispatch_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/translate"
)

type ambiguousHeaderTimeout struct{ msg string }

func (e ambiguousHeaderTimeout) Error() string { return e.msg }
func (e ambiguousHeaderTimeout) Timeout() bool { return true }
func (e ambiguousHeaderTimeout) Temporary() bool {
	return true
}

func upstreamHeaderTimeout() error {
	return &url.Error{Op: "Post", URL: "https://upstream.test", Err: ambiguousHeaderTimeout{msg: "http2: timeout awaiting response headers"}}
}

// A refusal the upstream answered with is definitive: it never accepted the
// work, so waiting on capacity is safe. Everything else that can follow a
// request the router already sent may have been accepted upstream.
func TestUpstreamOutcomeUnknownClassifiesDefinitiveRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"429 refusal", &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}, false},
		{"503 refusal", &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}, false},
		{"502 refusal", &providers.UpstreamStatusError{Status: http.StatusBadGateway}, false},
		{"403 refusal", &providers.UpstreamErrorResponse{Status: http.StatusForbidden}, false},
		{"header timeout", upstreamHeaderTimeout(), true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"connection reset", syscall.ECONNRESET, true},
		{"broken pipe", syscall.EPIPE, true},
		{"idle watchdog", providers.ErrUpstreamIdleTimeout, true},
		{"output stall watchdog", providers.ErrUpstreamOutputStall, true},
		{"slow throughput watchdog", providers.ErrUpstreamSlowThroughput, true},
		{"empty upstream stream", translate.ErrStreamEmpty, true},
		{"incomplete upstream stream", translate.ErrStreamIncomplete, true},
		{"empty completion", providers.ErrUpstreamEmptyCompletion, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dispatch.UpstreamOutcomeUnknown(tc.err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The ambiguity of one attempt must survive the whole turn: a later definitive
// refusal does not make an earlier header timeout safe to repeat.
func TestExhaustionOutcomeOfKeepsAmbiguityFromEarlierAttempts(t *testing.T) {
	cause := &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}

	t.Run("definitive refusal only", func(t *testing.T) {
		err := dispatch.Exhausted(context.Background(), cause)
		assert.Equal(t, dispatch.ExhaustionTransient, dispatch.ExhaustionOutcomeOf(err))
	})

	t.Run("ambiguous attempt earlier in the turn", func(t *testing.T) {
		err := dispatch.ExhaustedAmbiguous(context.Background(), cause)
		assert.Equal(t, dispatch.ExhaustionAmbiguous, dispatch.ExhaustionOutcomeOf(err))
	})

	t.Run("committed wins over ambiguity", func(t *testing.T) {
		err := dispatch.ExhaustedCommitted(context.Background(), cause)
		assert.Equal(t, dispatch.ExhaustionCommitted, dispatch.ExhaustionOutcomeOf(err))
	})
}

// A 429 the upstream typed as an account/plan rate or usage limit has its own
// reset window: it is not router capacity and must not carry a retry hint.
func TestPlanBoundRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"anthropic plan limit", `{"type":"error","error":{"type":"rate_limit_error","message":"plan limit reached"}}`, true},
		{"openai rate limit", `{"error":{"type":"rate_limit_exceeded","message":"try later"}}`, true},
		{"codex usage limit", `{"error":{"type":"usage_limit_reached","message":"limit"}}`, true},
		{"insufficient quota", `{"error":{"code":"insufficient_quota","message":"quota"}}`, true},
		{"untyped 429", `{"error":{"message":"busy"}}`, false},
		{"503 overloaded", `{"error":{"type":"overloaded_error","message":"overloaded"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := http.StatusTooManyRequests
			if tc.name == "503 overloaded" {
				status = http.StatusServiceUnavailable
			}
			err := dispatch.Exhausted(context.Background(), &providers.UpstreamErrorResponse{Status: status, Body: []byte(tc.body)})
			assert.Equal(t, tc.want, dispatch.PlanBoundRefusal(dispatch.ExhaustedCause(err)))
			outcome := dispatch.ExhaustionOutcomeOf(err)
			if tc.want {
				assert.Equal(t, dispatch.ExhaustionPermanent, outcome, "a plan limit must not be a capacity signal")
			} else {
				assert.Equal(t, dispatch.ExhaustionTransient, outcome)
			}
		})
	}
}

// Production path: the real executor walks two bindings on one provider. The
// first attempt dies on a response-header timeout (the upstream may have
// accepted it), the second is refused with 429 (definitive). The turn's
// verdict must stay ambiguous.
func TestFallbackKeepsAmbiguityFromAnEarlierAttemptAcrossBindings(t *testing.T) {
	for _, tc := range []struct {
		name string
		errs []error
		want dispatch.ExhaustionOutcome
	}{
		{
			name: "header timeout then 429",
			errs: []error{upstreamHeaderTimeout(), &providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}},
			want: dispatch.ExhaustionAmbiguous,
		},
		{
			name: "429 then header timeout",
			errs: []error{&providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}, upstreamHeaderTimeout()},
			want: dispatch.ExhaustionAmbiguous,
		},
		{
			name: "429 then 503",
			errs: []error{&providers.UpstreamErrorResponse{Status: http.StatusTooManyRequests}, &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}},
			want: dispatch.ExhaustionTransient,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &fakeUpstream{name: providers.ProviderOpenAIGateway, errs: tc.errs}
			engine := dispatch.NewEngine(dispatch.NewClients(map[string]providers.Client{
				providers.ProviderOpenAIGateway: upstream,
			}))
			fallback := dispatch.Fallback{
				Coverage:    &fakeCoverage{},
				Credentials: &fakeFallbackCredentials{},
				Accounts:    directAccounts{},
				Bindings:    singleBinding{},
				Diagnostics: &coolingDiagnostics{failed: map[string]bool{}},
				Plans:       engine.ResolvePlans,
				Executor:    func() (*dispatch.Executor, error) { return engine.ResolveExecutor(fixedClock{now: time.Now()}) },
				Now:         time.Now,
			}
			decision := router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderOpenAIGateway}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
			_, err := fallback.Dispatch(t.Context(), dispatch.FailoverInputs{
				Writer:          rec,
				InitialDecision: decision,
				Purpose:         inference.PurposeAnthropicMessages,
				Bindings:        []catalog.ProviderBinding{{Provider: decision.Provider}, {Provider: decision.Provider}},
				Attempt: func(ctx context.Context, d router.Decision, upstream dispatch.Upstream) error {
					return upstream.Proxy(ctx, d, providers.PreparedRequest{}, rec, req)
				},
			})

			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			assert.Equal(t, tc.want, dispatch.ExhaustionOutcomeOf(err))
		})
	}
}
