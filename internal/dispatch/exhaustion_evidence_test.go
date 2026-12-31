package dispatch_test

import (
	"context"
	"io"
	"net"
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
)

func dialRefused() error {
	return &url.Error{Op: "Post", URL: "https://upstream.test", Err: &net.OpError{
		Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED,
	}}
}

func dnsFailure() error {
	return &url.Error{Op: "Post", URL: "https://upstream.test", Err: &net.OpError{
		Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "upstream.test"},
	}}
}

func planLimit429() error {
	return &providers.UpstreamErrorResponse{
		Status: http.StatusTooManyRequests,
		Body:   []byte(`{"error":{"type":"usage_limit_reached","message":"plan limit"}}`),
	}
}

func perm400() error { return &providers.UpstreamErrorResponse{Status: http.StatusBadRequest} }

func perm401() error { return &providers.UpstreamErrorResponse{Status: http.StatusUnauthorized} }

func perm403() error { return &providers.UpstreamErrorResponse{Status: http.StatusForbidden} }

func capacity503() error {
	return &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}
}

// A refused connection or an unresolvable host proves the request was never
// transmitted: waiting on capacity is safe. A reset, an EOF or a header
// timeout can follow a request the upstream already accepted.
func TestUpstreamOutcomeUnknownProvenPreTransmission(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"dial refused", dialRefused(), false},
		{"dns failure", dnsFailure(), false},
		{"dial timeout", &net.OpError{Op: "dial", Net: "tcp", Err: &net.OpError{Op: "dial", Err: context.DeadlineExceeded}}, false},
		{"write refused cannot be proven", syscall.ECONNREFUSED, true},
		{"reset", syscall.ECONNRESET, true},
		{"broken pipe", syscall.EPIPE, true},
		{"read reset after send", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, true},
		{"unexpected eof", io.ErrUnexpectedEOF, true},
		{"header timeout", upstreamHeaderTimeout(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, dispatch.UpstreamOutcomeUnknown(tc.err))
		})
	}
}

// A proven pre-send failure keeps the capacity signal: nothing was sent, so a
// retry repeats no work.
func TestExhaustionOutcomeProvenPreSendIsSafe(t *testing.T) {
	for _, cause := range []error{dialRefused(), dnsFailure()} {
		err := dispatch.Exhausted(context.Background(), cause)
		assert.Equal(t, dispatch.ExhaustionTransient, dispatch.ExhaustionOutcomeOf(err), "%v", cause)
	}
}

// The turn is classified from every refusal, in any order. One definitive
// capacity refusal makes the turn capacity; only an all-permanent or
// all-plan-limit turn stays ineligible; any ambiguity suppresses safe retry.
func TestExhaustionOutcomeAggregatesRefusalsInAnyOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		errs []error
		want dispatch.ExhaustionOutcome
	}{
		{"503 then plan limit", []error{capacity503(), planLimit429()}, dispatch.ExhaustionTransient},
		{"plan limit then 503", []error{planLimit429(), capacity503()}, dispatch.ExhaustionTransient},
		{"plan limit only", []error{planLimit429(), planLimit429()}, dispatch.ExhaustionPermanent},
		{"capacity only", []error{capacity503(), capacity503()}, dispatch.ExhaustionTransient},
		{"permanent only 400", []error{perm400(), perm400()}, dispatch.ExhaustionPermanent},
		{"permanent only 401", []error{perm401(), perm401()}, dispatch.ExhaustionPermanent},
		{"permanent only 403", []error{perm403(), perm403()}, dispatch.ExhaustionPermanent},
		{"permanent and plan limit", []error{perm403(), planLimit429()}, dispatch.ExhaustionPermanent},
		{"ambiguity after capacity", []error{capacity503(), upstreamHeaderTimeout()}, dispatch.ExhaustionAmbiguous},
		{"ambiguity before capacity", []error{upstreamHeaderTimeout(), capacity503()}, dispatch.ExhaustionAmbiguous},
		{"ambiguity after plan limit", []error{planLimit429(), upstreamHeaderTimeout()}, dispatch.ExhaustionAmbiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runRefusalSequence(t, tc.errs)
			require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			assert.Equal(t, tc.want, dispatch.ExhaustionOutcomeOf(err))
		})
	}
}

func runRefusalSequence(t *testing.T, errs []error) error {
	t.Helper()
	upstream := &fakeUpstream{name: providers.ProviderOpenAIGateway, errs: errs}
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
	bindings := make([]catalog.ProviderBinding, len(errs))
	for i := range bindings {
		bindings[i] = catalog.ProviderBinding{Provider: decision.Provider}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
	_, err := fallback.Dispatch(t.Context(), dispatch.FailoverInputs{
		Writer:          rec,
		InitialDecision: decision,
		Purpose:         inference.PurposeAnthropicMessages,
		Bindings:        bindings,
		Attempt: func(ctx context.Context, d router.Decision, upstream dispatch.Upstream) error {
			return upstream.Proxy(ctx, d, providers.PreparedRequest{}, rec, req)
		},
	})
	return err
}
