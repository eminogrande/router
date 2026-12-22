package proxy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/conversation"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

// handoverRoutedModel is the summarizer this deployment can still serve once
// the previously pinned handover model has no eligible binding.
const handoverRoutedModel = "claude-sonnet-5-5"

// handoverTestStrategy is the serving strategy the summarizer is routed with.
const handoverTestStrategy = router.Strategy("handover-test")

// fakeHandoverRouter is the auto router the summarizer asks for a model, the
// way an ordinary turn is selected. It serves one model per call, in order.
type fakeHandoverRouter struct {
	models []string
	calls  int
}

func (f *fakeHandoverRouter) Route(_ context.Context, _ router.Request) (router.Decision, error) {
	model := f.models[min(f.calls, len(f.models)-1)]
	f.calls++
	return router.Decision{Model: model, Provider: providers.ProviderAnthropic}, nil
}

func newHandoverTestService(models ...string) *Service {
	svc := withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, policy.HandoverSummaryDefaultModel, nil))
	return svc.WithPolicyStrategy(policy.StrategySpec{
		Strategy: handoverTestStrategy,
		Router:   &fakeHandoverRouter{models: models},
	})
}

// TestHandoverSummarizesOnAnotherEligibleModelWhenPinnedModelIsUnreachable is
// the regression for the pinned handover summarizer: a model switch must still
// shrink the session when the pinned model cannot be reached.
func TestHandoverSummarizesOnAnotherEligibleModelWhenPinnedModelIsUnreachable(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	fake := &fakeHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: http.StatusOK}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	// The previously pinned summarizer model has no binding in this deployment.
	deployed := map[string]struct{}{handoverRoutedModel: {}}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		deployed, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, err)
	summarizer := NewProviderSummarizer(plans, executor, newHandoverTestService(handoverRoutedModel), handoverTestStrategy, time.Second)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     summarizerAccess{s: &Service{}},
		Now:        time.Now,
	}).Run(t.Context(), env, router.Request{}, "claude-opus-4-7", handoverRoutedModel)

	require.False(t, out.FallbackToFullHistory, "a model switch must still summarize when the pinned summarizer is unreachable")
	require.True(t, rewritten, "the envelope must be rewritten with the summary")
	assert.Equal(t, []string{handoverRoutedModel}, fake.wireModels, "the summary must come from another eligible model")
	assert.Equal(t, handoverRoutedModel, out.SummaryUsages()[0].Model)

	after, err := env.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: handoverRoutedModel})
	require.NoError(t, err)
	assert.Contains(t, string(after.Body), "[handover summary]")
}
