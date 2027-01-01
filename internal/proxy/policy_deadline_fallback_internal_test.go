package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/candidates"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/router/sessionpin"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

// errPolicyDeadlineTest mirrors the real chain: policyclient wraps context.DeadlineExceeded with %w;
// SidecarRouter wraps that with hmm.ErrHMMUnavailable via %w:%w. Both must survive for errors.Is.
var errPolicyDeadlineTest = fmt.Errorf(
	"hmm_embedding: sidecar decide: policy sidecar retries exhausted: %w: %w",
	context.DeadlineExceeded,
	hmm.ErrHMMUnavailable,
)

// errPolicyContractViolationTest mirrors a contract violation (sidecar_router.go:367/370): wraps
// ErrHMMUnavailable without a deadline/cancel, so isPolicyDeadlineErr must return false.
var errPolicyContractViolationTest = fmt.Errorf(
	"hmm_embedding: sidecar returned unknown arm %q or model %q: %w",
	"bogus-arm", "bogus-model",
	hmm.ErrHMMUnavailable,
)

// erroringTestRouter always returns a fixed error, simulating a policy
// sidecar deadline/transport failure or contract violation.
type erroringTestRouter struct {
	err error
}

func (r *erroringTestRouter) Route(_ context.Context, _ router.Request) (router.Decision, error) {
	return router.Decision{}, r.err
}

func TestIsPolicyDeadlineErr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "deadline exceeded wrapping ErrHMMUnavailable",
			err:  errPolicyDeadlineTest,
			want: true,
		},
		{
			name: "configured strategy deadline",
			err:  fmt.Errorf("sidecar: %w: %w", context.DeadlineExceeded, router.ErrStrategyUnavailable),
			want: true,
		},
		{
			name: "context canceled wrapping ErrHMMUnavailable",
			err: fmt.Errorf("hmm_embedding: sidecar decide: %w: %w",
				context.Canceled, hmm.ErrHMMUnavailable),
			want: true,
		},
		{
			name: "contract violation (unknown arm) must still fail closed",
			err:  errPolicyContractViolationTest,
			want: false,
		},
		{
			name: "contract violation (provider mismatch) must still fail closed",
			err: fmt.Errorf("hmm_embedding: sidecar returned provider %q for %q, expected %q: %w",
				"openai", "claude-opus-4-7", "anthropic", hmm.ErrHMMUnavailable),
			want: false,
		},
		{
			name: "ErrHMMUnavailable without a deadline/cancel is not a deadline error",
			err:  fmt.Errorf("hmm_embedding: sidecar unavailable: %w", hmm.ErrHMMUnavailable),
			want: false,
		},
		{
			name: "unrelated error",
			err:  errors.New("boom"),
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := isPolicyDeadlineErr(test.err)
			assert.Equal(t, test.want, got)
		})
	}
}

func configuredDeadlineFixture(t *testing.T, strategy router.Strategy, store sessionpin.Store, unavailable error) (*Service, router.Decision, router.Decision) {
	t.Helper()
	var deployed []string
	clients := make(map[string]providers.Client)
	for _, model := range catalog.Models {
		bindings := catalog.RoutableBindings(model)
		if model.ForceModelOnly || len(bindings) == 0 {
			continue
		}
		deployed = append(deployed, model.ID)
		clients[bindings[0].Provider] = nil
		if len(deployed) == 2 {
			break
		}
	}
	require.Len(t, deployed, 2, "one other candidate must remain when the default is excluded")
	pool := dispatch.NewClients(clients)
	available := candidates.ModelSet(pool.Names())
	binding, ok := catalog.ResolveBinding(deployed[0], available)
	require.True(t, ok)
	otherBinding, ok := catalog.ResolveBinding(deployed[1], available)
	require.True(t, ok)
	resolver := policy.NewResolver(candidates.ModelSet(deployed), available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	sidecar := policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy, Unavailable: unavailable},
		unavailableHMMDecider{err: context.DeadlineExceeded}, resolver)
	svc := withHMMPorts(NewService(nil, pool, nil, store, false, "", "", nil)).
		WithPolicyDeadlineFallback(true).WithPolicyDeadlineDefaultModel(deployed[0]).
		WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: sidecar, Unavailable: unavailable})
	return svc, router.Decision{Model: deployed[0], Provider: binding.Provider},
		router.Decision{Model: deployed[1], Provider: otherBinding.Provider}
}

func TestConfiguredSidecarDeadlineFallback(t *testing.T) {
	for _, strategy := range []router.Strategy{"local-policy", "alternate-policy"} {
		t.Run(string(strategy), func(t *testing.T) {
			store := newStubPinStore()
			unavailable := fmt.Errorf("%s policy router unavailable: %w", strategy, router.ErrStrategyUnavailable)
			svc, target, other := configuredDeadlineFixture(t, strategy, store, unavailable)

			first, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy, target.Model)
			require.NoError(t, err, "the sole authorized route answers when the default is excluded and the scorer is offline")
			assert.Equal(t, other.Model, first.Decision.Model, "the excluded default is never served")
			assert.Equal(t, other.Provider, first.Decision.Provider)
			assert.Equal(t, policy.OfflineScorerSoleCandidateReason, first.Decision.Reason)
			assert.False(t, first.PolicyFallback, "the sole authorized route is not a proxy deadline fallback")
			require.Empty(t, store.upserts, "the sole-candidate decision writes no pin")

			result, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)
			require.NoError(t, err)
			assert.True(t, result.PolicyFallback)
			assert.Equal(t, target.Model, result.Decision.Model)
			assert.Equal(t, target.Provider, result.Decision.Provider)
			require.Len(t, store.upserts, 1)
		})
	}
}

func TestConfiguredSidecarDeadlineRespectsRequest(t *testing.T) {
	const strategy = router.Strategy("local-policy")
	store := newStubPinStore()
	unavailable := fmt.Errorf("policy router unavailable: %w", router.ErrStrategyUnavailable)
	svc, target, _ := configuredDeadlineFixture(t, strategy, store, unavailable)
	serving := turnServing{s: svc, pins: routingpolicy.NewSessionPins(store, time.Now, strategy)}
	ctx := t.Context()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	timeout := errors.Join(unavailable, context.DeadlineExceeded)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		req  router.Request
	}{
		{"canceled caller", canceled, timeout, router.Request{}},
		{"expired caller", expired, timeout, router.Request{}},
		{"canceled sidecar", ctx, errors.Join(unavailable, context.Canceled), router.Request{}},
		{"unrelated deadline", ctx, context.DeadlineExceeded, router.Request{}},
		{"other sidecar", ctx, errors.Join(fmt.Errorf("other: %w", router.ErrStrategyUnavailable), context.DeadlineExceeded), router.Request{}},
		{"other scorer", ctx, errPolicyDeadlineTest, router.Request{}},
		{"policy rejection", ctx, errors.Join(timeout, policy.ErrNoEligibleArm), router.Request{}},
		{"invalid decision", ctx, unavailable, router.Request{}},
		{"model outside allowlist", ctx, timeout, router.Request{Candidates: router.Candidates{AllowedModels: map[string]struct{}{}}}},
		{"disabled model", ctx, timeout, router.Request{Candidates: router.Candidates{AutomaticExcludedModels: candidates.ModelSet([]string{target.Model})}}},
		{"forced model", ctx, timeout, router.Request{ForceModel: target.Model}},
		{"unaliased gateway", ctx, timeout, router.Request{GatewayProviders: candidates.ModelSet([]string{target.Provider})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := routingpolicy.TurnRoute{Strategy: strategy}
			require.False(t, serving.TryServeScorerFallback(tc.ctx, &result, tc.err, tc.req))
			assert.Empty(t, result.Decision.Model)
			assert.Empty(t, store.upserts)
		})
	}
}

// buildPolicyDeadlineFallbackService constructs a *Service wired with an
// erroring policy strategy so runTurnLoop's routeFor call fails with err.
func buildPolicyDeadlineFallbackService(
	t *testing.T,
	strategy router.Strategy,
	err error,
	store sessionpin.Store,
	fallbackEnabled bool,
	defaultModel string,
) *Service {
	t.Helper()
	return withHMMPorts(NewService(
		nil,
		dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: nil}),
		nil,
		store,
		false,
		providers.ProviderAnthropic,
		"claude-haiku-4-5",
		nil)).
		WithPolicyDeadlineFallback(fallbackEnabled).
		WithPolicyDeadlineDefaultModel(defaultModel).
		WithPolicyStrategy(policy.StrategySpec{
			Strategy: strategy,
			Router:   &erroringTestRouter{err: err},
			Capabilities: policy.Capabilities{
				SchemaVersion: policy.SchemaVersionV1,
			},
		})
}

func runPolicyDeadlineFallbackTurnLoop(
	t *testing.T,
	svc *Service,
	strategy router.Strategy,
	excludedModels ...string,
) (routingpolicy.TurnRoute, error) {
	t.Helper()
	env, err := translate.ParseAnthropic(
		[]byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"continue"}]}`, router.ModelAutomaticAlias)),
	)
	require.NoError(t, err)
	features := env.RoutingFeatures()
	ctx := router.WithStrategy(context.Background(), strategy)
	var excluded map[string]struct{}
	if len(excludedModels) > 0 {
		excluded = make(map[string]struct{}, len(excludedModels))
		for _, model := range excludedModels {
			excluded[model] = struct{}{}
		}
	}
	req := router.Request{
		RequestedModel:       features.Model,
		EstimatedInputTokens: features.Tokens,
		HasTools:             features.HasTools,
		ConversationMessages: conversationMessagesForRouting(env),
		Candidates: router.Candidates{
			ExcludedModels: excluded,
		},
	}
	return svc.runTurnLoop(ctx, env, features, testTurnRequest(ctx, "api-key", uuid.New()), "", http.Header{}, req)
}

// TestTurnLoop_DeadlineFallbackToPin covers T5: with a pin present and the
// fallback enabled, a deadline error degrades to the pin instead of a 503.
func TestTurnLoop_DeadlineFallbackToPin(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-pin-test")
	const pinnedModel = "claude-sonnet-4-6"
	const pinnedProvider = providers.ProviderAnthropic

	store := newStubPinStore()
	store.getFound = true
	store.getPin = sessionpin.Pin{
		Provider:        pinnedProvider,
		Model:           pinnedModel,
		Reason:          "hmm_policy(classifier 'mid' (p=0.55))",
		PolicyGroup:     "mid",
		PinnedUntil:     time.Now().Add(time.Hour),
		LastTurnEndedAt: time.Now().Add(-time.Minute),
		LastServedModel: pinnedModel,
	}

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyDeadlineTest, store, true, "")

	result, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)

	require.NoError(t, err, "a policy deadline miss with a pin present must serve, not error")
	assert.Equal(t, pinnedModel, result.Decision.Model)
	assert.Equal(t, pinnedProvider, result.Decision.Provider)
	assert.Equal(t, policyDeadlineFallbackReason, result.Decision.Reason)
	assert.True(t, result.StickyHit)
	assert.True(t, result.PolicyFallback)
	assert.Equal(t, policyDeadlineFallbackReason, result.PinTier)

	// The pin must be refreshed, not silently left to expire.
	store.mu.Lock()
	upserts := append([]sessionpin.Pin(nil), store.upserts...)
	store.mu.Unlock()
	require.NotEmpty(t, upserts)
	assert.Equal(t, pinnedModel, upserts[len(upserts)-1].Model)
	assert.Equal(t, store.getPin.Reason, upserts[len(upserts)-1].Reason,
		"the persisted pin must keep its hmm_policy reason so later turns still see an HMM pin")
}

// TestTurnLoop_DeadlineFallbackDefaultExcludedFailsClosed proves the tier-3
// default honours this turn's exclusions instead of serving (and pinning) a
// model the request forbids.
func TestTurnLoop_DeadlineFallbackDefaultExcludedFailsClosed(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-default-excluded-test")
	const defaultModel = "claude-haiku-4-5"

	store := newStubPinStore()
	store.getFound = false

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyDeadlineTest, store, true, defaultModel)

	_, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy, defaultModel)

	require.Error(t, err, "an excluded tier-3 default must fail closed, not be served")
	require.ErrorIs(t, err, hmm.ErrHMMUnavailable)

	store.mu.Lock()
	upserts := append([]sessionpin.Pin(nil), store.upserts...)
	store.mu.Unlock()
	assert.Empty(t, upserts, "an excluded model must never be persisted as a pin")
}

// TestTurnLoop_DeadlineFallbackToTierThreeDefault covers the pinless branch:
// no session pin yet, but a tier-3 static default model is configured.
func TestTurnLoop_DeadlineFallbackToTierThreeDefault(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-default-test")
	const defaultModel = "claude-haiku-4-5"

	store := newStubPinStore()
	store.getFound = false // no pin: session start

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyDeadlineTest, store, true, defaultModel)

	result, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)

	require.NoError(t, err, "a policy deadline miss with a configured tier-3 default must serve, not error")
	assert.Equal(t, defaultModel, result.Decision.Model)
	assert.Equal(t, providers.ProviderAnthropic, result.Decision.Provider)
	assert.Equal(t, candidates.PolicyDeadlineDefaultReason, result.Decision.Reason)
	assert.False(t, result.StickyHit, "the tier-3 default is a fresh pin, not a sticky reuse")
	assert.True(t, result.PolicyFallback)
	assert.Equal(t, policyDeadlineFallbackReason, result.PinTier)

	store.mu.Lock()
	upserts := append([]sessionpin.Pin(nil), store.upserts...)
	store.mu.Unlock()
	require.NotEmpty(t, upserts, "the tier-3 default decision must be written as a new pin")
	assert.Equal(t, defaultModel, upserts[len(upserts)-1].Model)
}

// TestTurnLoop_DeadlineFallbackNoPinNoDefault covers the last rung: no pin,
// no tier-3 default configured — must still fail closed with a 503-mapping error.
func TestTurnLoop_DeadlineFallbackNoPinNoDefault(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-no-default-test")

	store := newStubPinStore()
	store.getFound = false

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyDeadlineTest, store, true, "")

	_, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)

	require.Error(t, err, "no pin and no tier-3 default must preserve the 503 (fail closed)")
	assert.ErrorIs(t, err, hmm.ErrHMMUnavailable)
}

// TestTurnLoop_DeadlineFallbackKillSwitchOff proves ROUTER_POLICY_DEADLINE_FALLBACK=false
// preserves the 503 even with a pin present.
func TestTurnLoop_DeadlineFallbackKillSwitchOff(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-killswitch-test")
	const pinnedModel = "claude-sonnet-4-6"

	store := newStubPinStore()
	store.getFound = true
	store.getPin = sessionpin.Pin{
		Provider:        providers.ProviderAnthropic,
		Model:           pinnedModel,
		Reason:          "hmm_policy(classifier 'mid' (p=0.55))",
		PolicyGroup:     "mid",
		PinnedUntil:     time.Now().Add(time.Hour),
		LastTurnEndedAt: time.Now().Add(-time.Minute),
		LastServedModel: pinnedModel,
	}

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyDeadlineTest, store, false, "")

	_, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)

	require.Error(t, err, "kill switch off must preserve the 503 even with a pin present")
	assert.ErrorIs(t, err, hmm.ErrHMMUnavailable)
}

// TestTurnLoop_DeadlineFallbackContractViolationStillFailsClosed: contract violations must never
// degrade even with fallback enabled — serving one would write a wrong route ledger.
func TestTurnLoop_DeadlineFallbackContractViolationStillFailsClosed(t *testing.T) {
	strategy := router.Strategy("policy-deadline-fallback-contract-violation-test")
	const pinnedModel = "claude-sonnet-4-6"

	store := newStubPinStore()
	store.getFound = true
	store.getPin = sessionpin.Pin{
		Provider:        providers.ProviderAnthropic,
		Model:           pinnedModel,
		Reason:          "hmm_policy(classifier 'mid' (p=0.55))",
		PolicyGroup:     "mid",
		PinnedUntil:     time.Now().Add(time.Hour),
		LastTurnEndedAt: time.Now().Add(-time.Minute),
		LastServedModel: pinnedModel,
	}

	svc := buildPolicyDeadlineFallbackService(t, strategy, errPolicyContractViolationTest, store, true, "claude-haiku-4-5")

	_, err := runPolicyDeadlineFallbackTurnLoop(t, svc, strategy)

	require.Error(t, err, "a contract violation must fail closed even with fallback enabled, a pin, and a tier-3 default")
	assert.ErrorIs(t, err, hmm.ErrHMMUnavailable)
}

func TestWithRoutingPolicyKeepsDeadlineSettingsInEitherOrder(t *testing.T) {
	want := routingpolicy.PolicyDeadline{Fallback: true, DefaultModel: "model-a"}

	before := (&Service{}).WithExcludedModelsOverride([]string{"model-x"}).
		WithPolicyDeadlineFallback(true).WithPolicyDeadlineDefaultModel("model-a").
		WithRoutingPolicy(routingpolicy.New(nil))
	assert.Equal(t, want, before.routing.Deadline())
	assert.Equal(t, []string{"model-x"}, NewRoutingCatalog(before).ExcludedModelsOverride())

	after := (&Service{}).WithRoutingPolicy(routingpolicy.New(nil)).
		WithPolicyDeadlineFallback(true).WithPolicyDeadlineDefaultModel("model-a")
	assert.Equal(t, want, after.routing.Deadline())
}

func TestWithRoutingPolicyKeepsModelUniverseAndHardPins(t *testing.T) {
	svc := (&Service{}).WithAvailableModels(map[string]struct{}{"model-a": {}}).
		WithDefaultBaselineModel("model-b").WithSubAgentOverride("provider-c", "model-c").
		WithRoutingPolicy(routingpolicy.New(nil))

	assert.Equal(t, map[string]struct{}{"model-a": {}}, svc.routing.AvailableModels())
	assert.Equal(t, "model-b", svc.routing.DefaultBaselineModel())
	assert.Equal(t, "provider-c", svc.routing.HardPins().SubAgentProvider)
	assert.Equal(t, "model-c", svc.routing.HardPins().SubAgentModel)
}
