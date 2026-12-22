package proxy

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

func TestTurnServingHandover_DecisionOnlyNeverSummarizes(t *testing.T) {
	summarizer := &authoritativeHandoverSummarizer{}
	svc := NewService(nil, dispatch.NewClients(map[string]providers.Client{}), nil, nil, false, providers.ProviderAnthropic, "claude-haiku-4-5", nil).WithSummarizer(summarizer)
	env, err := translate.ParseAnthropic([]byte(`{"model":"weave-auto","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)

	outcome, _, rewritten := turnServing{s: svc, env: env}.Handover(context.Background(), router.Request{DecisionOnly: true}, "claude-opus-5-5", "claude-sonnet-5-5")

	assert.Zero(t, summarizer.calls)
	assert.False(t, rewritten)
	assert.False(t, outcome.Invoked)
}

func TestAutoHandoverPreservesFullHistoryWhenItFits(t *testing.T) {
	summarizer := &authoritativeHandoverSummarizer{}
	svc := NewService(nil, dispatch.NewClients(nil), nil, nil, false, "", "", nil).WithSummarizer(summarizer)
	env, err := translate.ParseOpenAI([]byte(`{"model":"auto","messages":[{"role":"user","content":"original goal"},{"role":"assistant","content":"step 1"},{"role":"user","content":"continue"}]}`))
	require.NoError(t, err)

	outcome, _, rewritten := turnServing{s: svc, env: env}.Handover(context.Background(), router.Request{RequestedModel: env.Model()}, "previous", "next")

	assert.Zero(t, summarizer.calls)
	assert.False(t, rewritten)
	assert.False(t, outcome.Invoked)
	assert.Equal(t, "original goal", env.FirstUserMessageText())
}

func TestAutoHandoverRequiresTotalOverflowAndFitsBeforeDispatch(t *testing.T) {
	summarizer := &authoritativeHandoverSummarizer{}
	svc := NewService(nil, dispatch.NewClients(nil), nil, nil, false, "", "", nil).WithSummarizer(summarizer)
	env, err := translate.ParseOpenAI([]byte(`{"model":"auto","messages":[{"role":"user","content":"goal"},{"role":"assistant","content":"` + strings.Repeat("text", 512) + `"},{"role":"user","content":"latest"}]}`))
	require.NoError(t, err)
	turn := turnServing{s: svc, env: env}
	req := router.Request{RequestedModel: env.Model()}
	route := routingpolicy.TurnRoute{Decision: router.Decision{Model: uuid.NewString(), Provider: uuid.NewString()}}
	est := env.ContextOverflowTokenEstimate()
	reserve := catalog.DefaultContextWindow - est + 1
	original, _, _ := turn.overflowHistory(t.Context(), req, &route, est, reserve, false, nil)
	require.Same(t, env, original)
	req.Candidates.OverflowAdmittedModels = map[string]struct{}{route.Decision.Model: {}}
	original, _, _ = turn.overflowHistory(t.Context(), req, &route, est, reserve-1, false, nil)
	require.Same(t, env, original)
	require.Zero(t, summarizer.calls)
	compact, reduced, _ := turn.overflowHistory(t.Context(), req, &route, est, reserve, false, nil)
	require.NotSame(t, env, compact)
	require.Less(t, reduced, est)
	require.Equal(t, reduced, route.ContextEstimate)
	require.Equal(t, est, env.ContextOverflowTokenEstimate())
	require.Equal(t, 1, summarizer.calls)
	require.True(t, route.Handover.Invoked)
	require.False(t, route.Handover.FallbackToFullHistory)
	original, _, _ = turn.overflowHistory(t.Context(), req, &route, est, catalog.DefaultContextWindow, false, nil)
	require.Same(t, env, original)
	require.True(t, route.Handover.FallbackToFullHistory)
}
