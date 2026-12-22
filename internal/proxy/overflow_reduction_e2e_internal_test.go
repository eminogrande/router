package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/routingpolicy"
	"weave-os/router/internal/translate"
)

type overflowStaticRouter struct{ decision router.Decision }

func (r *overflowStaticRouter) Route(context.Context, router.Request) (router.Decision, error) {
	return r.decision, nil
}

type overflowDispatchProvider struct {
	proxyBodies [][]byte
	summaries   int
}

func (p *overflowDispatchProvider) SupportsSubscriptions() bool { return true }

func (p *overflowDispatchProvider) Proxy(_ context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	body := append([]byte(nil), prep.Body...)
	p.proxyBodies = append(p.proxyBodies, body)
	if strings.Contains(gjson.GetBytes(body, "messages").Raw, "Summarize the conversation so far") {
		p.summaries++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_summary","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"the reduced history"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"id":"msg_answer","type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"the answer"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
	return nil
}

func (p *overflowDispatchProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

// TestProxyMessagesAnswersAnOversizedSessionThroughReduction is the end-to-end
// contract of the fix: an auto-routed session whose history exceeds every
// model window is chunked, reduced, re-routed, and answered with a request
// that fits the model that serves it.
func TestProxyMessagesAnswersAnOversizedSessionThroughReduction(t *testing.T) {
	const strategy router.Strategy = "overflow-test"
	const model = policy.HandoverSummaryDefaultModel

	dispatcher := &overflowDispatchProvider{}
	svc := withHMMPorts(NewService(&overflowStaticRouter{decision: router.Decision{
		Provider: providers.ProviderAnthropic, Model: model, Reason: "auto",
	}}, dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: dispatcher}), nil, nil, false,
		providers.ProviderAnthropic, model, nil))
	svc.routing = routingpolicy.New(nil).WithAvailableModels(map[string]struct{}{model: {}})
	svc = svc.WithDeploymentKeyedProviders(map[string]struct{}{providers.ProviderAnthropic: {}})

	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	resolver := policy.NewResolver(map[string]struct{}{model: {}}, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{})
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), resolver)
	require.NoError(t, err)
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: dispatcher}))
	require.NoError(t, err)
	svc = svc.WithPolicyStrategy(policy.StrategySpec{
		Strategy: strategy,
		Router:   policy.NewSidecarRouter(policy.SidecarRouterConfig{Strategy: strategy}, &firstCandidateDecider{}, resolver),
	})
	svc = svc.WithSummarizer(NewProviderSummarizer(plans, executor, svc, strategy, 5*time.Second))

	body := oversizedPlainBody(t)
	env, err := translate.ParseAnthropic(body)
	require.NoError(t, err)
	require.Greater(t, env.ContextOverflowTokenEstimate(), catalog.ContextWindowFor(model))

	ctx := router.WithStrategy(overflowAuthedCtx(uuid.NewString()), strategy)
	ctx = context.WithValue(ctx, requestcontext.ExternalIDContextKey{}, uuid.NewString())
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)

	err = svc.ProxyMessages(ctx, body, rec, httpReq)

	require.NoError(t, err)
	require.Positive(t, dispatcher.summaries, "the oversized session must be summarized before the answer")
	require.NotEmpty(t, dispatcher.proxyBodies)
	sent := dispatcher.proxyBodies[len(dispatcher.proxyBodies)-1]
	messages := gjson.GetBytes(sent, "messages").Array()
	assert.Contains(t, gjson.GetBytes(sent, "messages").Raw, "[handover summary] the reduced history")
	assert.Less(t, len(messages), 10, "the dispatched request must carry the reduced history")
	assert.Less(t, len(sent), len(body)/10, "the dispatched request must carry the reduced history")
}

func overflowAuthedCtx(installationID string) context.Context {
	ctx := context.WithValue(context.Background(), requestcontext.APIKeyIDContextKey{}, "key-1")
	return context.WithValue(ctx, requestcontext.InstallationIDContextKey{}, installationID)
}

func oversizedPlainBody(t *testing.T) []byte {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(`{"model":"auto","max_tokens":1024,"messages":[`)
	for i := range 300 {
		if i > 0 {
			sb.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		sb.WriteString(`{"role":"` + role + `","content":"` + strings.Repeat("history ", 400) + `"}`)
	}
	sb.WriteString(`]}`)
	return []byte(sb.String())
}
