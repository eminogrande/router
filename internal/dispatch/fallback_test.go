package dispatch_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

var errPoolExhausted = errors.New("subscription pool exhausted")

type fakeCoverage struct {
	stateModels    bool
	covered        bool
	paidForbidden  bool
	attempts       int
	apiOnlyEntered bool
	intendedModel  string
}

func (c *fakeCoverage) Begin(ctx context.Context, _ dispatch.FailoverInputs) context.Context {
	return ctx
}
func (c *fakeCoverage) StateModelsEnabled(context.Context) bool         { return c.stateModels }
func (c *fakeCoverage) CoversWhenInactive(context.Context, string) bool { return c.covered }
func (c *fakeCoverage) OverflowEnabled(context.Context) bool            { return false }
func (c *fakeCoverage) AttemptOnly(context.Context) bool                { return false }
func (c *fakeCoverage) APIOnly(context.Context) bool                    { return false }
func (c *fakeCoverage) WithAttempt(ctx context.Context) context.Context {
	c.attempts++
	return ctx
}
func (c *fakeCoverage) WithAPIOnly(ctx context.Context) context.Context {
	c.apiOnlyEntered = true
	return ctx
}
func (c *fakeCoverage) PaidFallbackForbidden(context.Context) bool { return c.paidForbidden }
func (c *fakeCoverage) RotationBudgetSpent(context.Context) bool   { return false }
func (c *fakeCoverage) NoteIntendedModel(_ context.Context, model string) {
	c.intendedModel = model
}
func (c *fakeCoverage) EligibilityRefusal(context.Context, string) error { return nil }
func (c *fakeCoverage) PoolExhausted(context.Context) error              { return errPoolExhausted }

type fakeFallbackCredentials struct {
	resolved []string
	cleared  int
}

func (f *fakeFallbackCredentials) ResolveCredentials(ctx context.Context, provider, _ string, _ http.Header) context.Context {
	f.resolved = append(f.resolved, provider)
	return ctx
}
func (f *fakeFallbackCredentials) ClearCredentials(ctx context.Context) context.Context {
	f.cleared++
	return ctx
}
func (f *fakeFallbackCredentials) InjectCredentials(ctx context.Context, _, _ string) context.Context {
	return ctx
}

type noBindings struct{}

func (noBindings) ResolveBindingsForDispatch(context.Context, router.Decision) []catalog.ProviderBinding {
	return nil
}

func fallbackWith(coverage *fakeCoverage, creds *fakeFallbackCredentials) dispatch.Fallback {
	return dispatch.Fallback{Coverage: coverage, Credentials: creds, Bindings: noBindings{}}
}

func TestFallbackRefusesDispatchWithoutPurpose(t *testing.T) {
	_, err := fallbackWith(&fakeCoverage{}, &fakeFallbackCredentials{}).Dispatch(context.Background(), dispatch.FailoverInputs{})
	require.ErrorIs(t, err, dispatch.ErrDispatchWithoutPurpose)
}

func TestFallbackRefusesModelOutsideInactiveSubscriptionCoverage(t *testing.T) {
	_, err := fallbackWith(&fakeCoverage{stateModels: true}, &fakeFallbackCredentials{}).Dispatch(context.Background(), dispatch.FailoverInputs{})
	require.ErrorIs(t, err, router.ErrAllowlistEmptiesPool)
}

func TestFallbackFlushesForcedModelWithoutBindings(t *testing.T) {
	var flushed error
	in := dispatch.FailoverInputs{
		Purpose:         inference.Purpose("messages"),
		InitialDecision: router.Decision{Model: "model-a", Provider: "provider-a", Reason: router.ReasonUserForceModel},
		Writer:          httptest.NewRecorder(),
		FlushErr:        func(_ http.ResponseWriter, err error) { flushed = err },
	}
	_, err := fallbackWith(&fakeCoverage{}, &fakeFallbackCredentials{}).Dispatch(context.Background(), in)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.Equal(t, err, flushed)
}

func TestFallbackReturnsBadGatewayWithoutBindingsForRoutedModel(t *testing.T) {
	flushed := false
	in := dispatch.FailoverInputs{
		Purpose:  inference.Purpose("messages"),
		FlushErr: func(http.ResponseWriter, error) { flushed = true },
	}
	_, err := fallbackWith(&fakeCoverage{}, &fakeFallbackCredentials{}).Dispatch(context.Background(), in)

	require.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
	assert.True(t, flushed)
}

func TestFallbackAlternativesTryEachTargetThenRefuseWhenPaidFallbackForbidden(t *testing.T) {
	coverage := &fakeCoverage{paidForbidden: true}
	creds := &fakeFallbackCredentials{}
	in := dispatch.FailoverInputs{
		InitialDecision:  router.Decision{Model: "model-a", Provider: "provider-a"},
		Alternatives:     []router.Decision{{Model: "model-b", Provider: "provider-b"}},
		BuildAlternative: func(router.Decision) (dispatch.UpstreamAttempt, error) { return nil, nil },
	}
	_, err := fallbackWith(coverage, creds).Dispatch(context.Background(), in)

	require.ErrorIs(t, err, errPoolExhausted)
	assert.Equal(t, "model-a", coverage.intendedModel)
	assert.Equal(t, 2, coverage.attempts)
	assert.Equal(t, 1, creds.cleared)
	assert.Equal(t, []string{"provider-a", "provider-b"}, creds.resolved)
	assert.False(t, coverage.apiOnlyEntered)
}

func TestFallbackAlternativesFallBackToAPIOnlyWhenPaidFallbackAllowed(t *testing.T) {
	coverage := &fakeCoverage{}
	creds := &fakeFallbackCredentials{}
	in := dispatch.FailoverInputs{
		InitialDecision:  router.Decision{Model: "model-a", Provider: "provider-a"},
		Alternatives:     []router.Decision{{Model: "model-b", Provider: "provider-a"}},
		BuildAlternative: func(router.Decision) (dispatch.UpstreamAttempt, error) { return nil, nil },
	}
	_, err := fallbackWith(coverage, creds).Dispatch(context.Background(), in)

	require.ErrorIs(t, err, dispatch.ErrDispatchWithoutPurpose)
	assert.True(t, coverage.apiOnlyEntered)
	assert.Zero(t, creds.cleared)
	assert.Equal(t, []string{"provider-a", "provider-a", "provider-a"}, creds.resolved)
}

// coolingDiagnostics implements the diagnostics port plus the provider-cooling
// methods the fork used to type-assert. They are plain unused methods now, so a
// provider that failed once is a candidate again on the next request.
type coolingDiagnostics struct {
	failed map[string]bool
}

func (d *coolingDiagnostics) Trace(context.Context) *dispatch.AttemptTrace { return nil }
func (d *coolingDiagnostics) Describe(context.Context, *dispatch.AttemptTrace, dispatch.Attempt, inference.AttemptOutcome, error) inference.AttemptDiagnosis {
	return inference.AttemptDiagnosis{}
}
func (d *coolingDiagnostics) AttributeAbort(_ *dispatch.AttemptTrace, err error) error { return err }
func (d *coolingDiagnostics) AttributeTerminal(_ *dispatch.AttemptTrace, err error) error {
	return err
}
func (d *coolingDiagnostics) RecordOverloadOutcome(context.Context, string, string, bool, error) {}
func (d *coolingDiagnostics) RecordProviderFailure(_ context.Context, provider string, _ error) bool {
	d.failed[provider] = true
	return true
}
func (d *coolingDiagnostics) ProviderCooling(_ context.Context, provider string) bool {
	return d.failed[provider]
}

type singleBinding struct{}

func (singleBinding) ResolveBindingsForDispatch(_ context.Context, decision router.Decision) []catalog.ProviderBinding {
	return []catalog.ProviderBinding{{Provider: decision.Provider}}
}

type directAccounts struct{}

func (directAccounts) Begin(ctx context.Context, _ router.Decision) (context.Context, dispatch.SubscriptionAccounts) {
	return ctx, directAccounts{}
}
func (directAccounts) Serve(_ context.Context, attemptCtx context.Context, attempt dispatch.AccountAttempt) error {
	decision := attempt.Inputs.InitialDecision
	decision.Provider = attempt.Attempt.Target.Provider
	return attempt.Inputs.Attempt(attemptCtx, decision, dispatch.NewUpstream(attempt.Client))
}
func (directAccounts) Bound() bool { return false }

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

// A billing-blocked 403 on the first model must be answered by the next model
// inside the same request, the answering model must be reported, and the next
// request must try the first model again: no provider is withdrawn globally.
func TestFallback403TriesNextModelThenRetriesFirstModelNextRequest(t *testing.T) {
	billingBlocked := func() error {
		return &providers.UpstreamErrorResponse{
			Status: http.StatusForbidden,
			Body:   []byte(`{"error":{"code":"insufficient_credits","message":"insufficient credits"}}`),
		}
	}
	first := &fakeUpstream{name: providers.ProviderOpenAIGateway, errs: []error{billingBlocked(), billingBlocked()}}
	next := &fakeUpstream{name: providers.ProviderOpenRouter}
	engine := dispatch.NewEngine(dispatch.NewClients(map[string]providers.Client{
		providers.ProviderOpenAIGateway: first,
		providers.ProviderOpenRouter:    next,
	}))
	diagnostics := &coolingDiagnostics{failed: map[string]bool{}}
	fallback := dispatch.Fallback{
		Coverage:    &fakeCoverage{},
		Credentials: &fakeFallbackCredentials{},
		Accounts:    directAccounts{},
		Bindings:    singleBinding{},
		Diagnostics: diagnostics,
		Plans:       engine.ResolvePlans,
		Executor:    func() (*dispatch.Executor, error) { return engine.ResolveExecutor(fixedClock{now: time.Now()}) },
		Now:         time.Now,
	}
	initial := router.Decision{Model: "moonshotai/kimi-k3.1", Provider: providers.ProviderOpenAIGateway}
	alternative := router.Decision{Model: "qwen/qwen4-max", Provider: providers.ProviderOpenRouter}

	serve := func(step int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
		var reported router.Decision
		_, err := fallback.Dispatch(t.Context(), dispatch.FailoverInputs{
			Writer:          rec,
			InitialDecision: initial,
			Alternatives:    []router.Decision{alternative},
			Purpose:         inference.PurposeAnthropicMessages,
			Bindings:        []catalog.ProviderBinding{{Provider: initial.Provider}},
			Attempt: func(ctx context.Context, decision router.Decision, upstream dispatch.Upstream) error {
				return upstream.Proxy(ctx, decision, providers.PreparedRequest{}, rec, req)
			},
			BuildAlternative: func(decision router.Decision) (dispatch.UpstreamAttempt, error) {
				return func(ctx context.Context, _ router.Decision, upstream dispatch.Upstream) error {
					return upstream.Proxy(ctx, decision, providers.PreparedRequest{}, rec, req)
				}, nil
			},
			OnAlternative: func(decision router.Decision) { reported = decision },
		})
		require.NoError(t, err, "request %d must be answered", step)
		assert.Equal(t, alternative, reported, "request %d must report the answering model", step)
		assert.Len(t, first.models, step, "request %d must try the first model again", step)
		assert.Len(t, next.models, step, "request %d must be answered by the next model", step)
	}

	serve(1)
	assert.Equal(t, []string{"moonshotai/kimi-k3.1"}, first.models, "the first model is tried before the next one")
	serve(2)
}
