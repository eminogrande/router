package proxy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

// firstCandidateDecider stands in for the policy sidecar: it serves the first
// candidate the Go resolver admitted, so eligibility stays Go-owned.
type firstCandidateDecider struct{ calls int }

func (d *firstCandidateDecider) Decide(_ context.Context, query policy.Query) (policy.Result, error) {
	d.calls++
	if len(query.Candidates) == 0 {
		return policy.Result{}, errors.New("no eligible candidate")
	}
	return policy.Result{Model: query.Candidates[0].CatalogID}, nil
}

// newReducingSummarizer wires a summarizer whose routing is the real candidate
// resolver, so an oversized request resolves zero candidates exactly as it does
// in production.
func newReducingSummarizer(t *testing.T, fake providers.Client, models []string, timeout time.Duration) *ProviderSummarizer {
	t.Helper()
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	deployed := make(map[string]struct{}, len(models))
	for _, model := range models {
		deployed[model] = struct{}{}
	}
	resolver := policy.NewResolver(deployed, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), resolver)
	require.NoError(t, err)
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, err)
	svc := withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, policy.HandoverSummaryDefaultModel, nil)).
		WithPolicyStrategy(policy.StrategySpec{
			Strategy: handoverTestStrategy,
			Router:   policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: handoverTestStrategy}, &firstCandidateDecider{}, resolver),
		})
	return NewProviderSummarizer(plans, executor, svc, handoverTestStrategy, timeout)
}

// oversizedPlainConversation builds an alternating user/assistant plain-text
// session whose estimate exceeds every 200k window in the catalog.
func oversizedPlainConversation(t *testing.T) *translate.RequestEnvelope {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`{"model":"auto","max_tokens":1024,"messages":[`)
	chunk := strings.Repeat("lorem ipsum dolor sit amet ", 160) // ~4.3 KB per message
	for i := range 300 {
		if i > 0 {
			sb.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		sb.WriteString(`{"role":"` + role + `","content":"` + chunk + `"}`)
	}
	sb.WriteString(`]}`)
	env, err := translate.ParseAnthropic([]byte(sb.String()))
	require.NoError(t, err)
	require.Greater(t, env.ContextOverflowTokenEstimate(), catalog.ContextWindowFor(policy.HandoverSummaryDefaultModel))
	return env
}

// TestHandoverSummarizerRejectsTotalOverflowBeforeReduction reproduces the
// incident: an oversized estimate resolves zero candidates with reason
// context_window, so the summarizer cannot even start.
func TestHandoverSummarizerRejectsTotalOverflowBeforeReduction(t *testing.T) {
	env := oversizedPlainConversation(t)
	fake := &fakeHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: 200}
	s := newReducingSummarizer(t, fake, []string{policy.HandoverSummaryDefaultModel}, time.Second)

	_, _, err := s.Summarize(context.Background(), env, router.Request{}, nil)
	require.ErrorIs(t, err, policy.ErrContextWindowExceeded)
	assert.Equal(t, 0, fake.calls, "an oversized request must not reach a provider")
}

// TestOverflowHistoryReducesAnOversizedSessionThroughTheRealHandoverPath is
// the fix for that incident: the oversized session is chunked, every chunk is
// summarized by an authorized model, the reduced history is re-routed, and the
// dispatched request fits the model that serves it.
func TestOverflowHistoryReducesAnOversizedSessionThroughTheRealHandoverPath(t *testing.T) {
	env := oversizedPlainConversation(t)
	fake := &fakeHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: 200}
	summarizer := newReducingSummarizer(t, fake, []string{policy.HandoverSummaryDefaultModel}, time.Second)
	svc := withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, policy.HandoverSummaryDefaultModel, nil)).WithSummarizer(summarizer)

	estimate := env.ContextOverflowTokenEstimate()
	reserve := 4096
	req := router.Request{
		RequestedModel: router.ModelAutomaticAlias,
		Candidates: router.Candidates{
			OverflowAdmittedModels: map[string]struct{}{policy.HandoverSummaryDefaultModel: {}},
		},
	}
	route := routingpolicy.TurnRoute{
		Decision: router.Decision{Model: policy.HandoverSummaryDefaultModel, Provider: providers.ProviderAnthropic},
		Strategy: handoverTestStrategy,
	}
	reroute := func(_ context.Context, reduced *translate.RequestEnvelope) (router.Decision, error) {
		return router.Decision{Model: policy.HandoverSummaryDefaultModel, Provider: providers.ProviderAnthropic}, nil
	}

	turn := turnServing{s: svc, env: env}
	compact, reduced, _ := turn.overflowHistory(t.Context(), req, &route, estimate, reserve, false, reroute)

	require.NotSame(t, env, compact, "the oversized session must be replaced by a reduced one")
	assert.Less(t, reduced, estimate)
	assert.Equal(t, reduced, route.ContextEstimate)
	assert.Equal(t, policy.HandoverSummaryDefaultModel, route.Decision.Model)
	assert.False(t, route.Handover.FallbackToFullHistory)
	assert.Greater(t, fake.calls, 1, "an oversized history must be summarized in chunks")
	assert.Equal(t, estimate, env.ContextOverflowTokenEstimate(), "the original session survives the reduction")
	assert.LessOrEqual(t, reduced+reserve, catalog.ContextWindowFor(policy.HandoverSummaryDefaultModel),
		"the dispatched request must fit the model that serves it")
}

// TestSummarizerWalksEveryAuthorizedRouteAfterARefusal pins the route walk:
// a refused route must move to the next authorized route instead of ending
// recovery at the two-attempt budget.
func TestSummarizerWalksEveryAuthorizedRouteAfterARefusal(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)
	const refusing, serving = "claude-haiku-4-5", "claude-sonnet-4-5"
	fake := &fakeHandoverProvider{
		respBody:   canonicalAnthropicResponse,
		respStatus: 200,
		failModels: map[string]struct{}{refusing: {}},
	}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	plans, planErr := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		map[string]struct{}{refusing: {}, serving: {}}, available,
		func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, planErr)
	executor, execErr := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, execErr)
	summarizer := NewProviderSummarizer(plans, executor, newHandoverTestService(refusing, serving), handoverTestStrategy, time.Second)

	_, usage, err := summarizer.Summarize(context.Background(), env, router.Request{}, nil)

	require.NoError(t, err)
	assert.Equal(t, []string{refusing, serving}, fake.wireModels, "a refused route must move to the next authorized route")
	assert.Equal(t, serving, usage.Model)
}

// TestSummarizerWalksPastTheTwoAttemptBudget pins that the handover budget
// does not end recovery while an untried authorized route remains.
func TestSummarizerWalksPastTheTwoAttemptBudget(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)
	const first, second, third = "claude-haiku-4-5", "claude-sonnet-4-5", "claude-sonnet-4-6"
	fake := &fakeHandoverProvider{
		respBody:   canonicalAnthropicResponse,
		respStatus: 200,
		failModels: map[string]struct{}{first: {}, second: {}},
	}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	plans, planErr := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		map[string]struct{}{first: {}, second: {}, third: {}}, available,
		func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, planErr)
	executor, execErr := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, execErr)
	summarizer := NewProviderSummarizer(plans, executor, newHandoverTestService(first, second, third), handoverTestStrategy, time.Second)

	_, usage, err := summarizer.Summarize(context.Background(), env, router.Request{}, nil)

	require.NoError(t, err)
	assert.Equal(t, []string{first, second, third}, fake.wireModels, "every refused route must move on to the next authorized route")
	assert.Equal(t, third, usage.Model)
}

// TestSummarizerTriesEveryCallableRouteBeforeItGivesUp pins the exhaustion
// rule: when every authorized route refuses, the walk ends only after every
// callable route was tried.
func TestSummarizerTriesEveryCallableRouteBeforeItGivesUp(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)
	const first, second = "claude-haiku-4-5", "claude-sonnet-4-5"
	fake := &fakeHandoverProvider{
		respBody:   `{"error":"busy"}`,
		respStatus: 503,
	}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	plans, planErr := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		map[string]struct{}{first: {}, second: {}}, available,
		func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, planErr)
	executor, execErr := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, execErr)
	summarizer := NewProviderSummarizer(plans, executor, newHandoverTestService(first, second), handoverTestStrategy, time.Second)

	_, _, err = summarizer.Summarize(context.Background(), env, router.Request{}, nil)

	require.Error(t, err)
	assert.Equal(t, []string{first, second}, fake.wireModels, "every callable route must be tried before recovery ends")
}
