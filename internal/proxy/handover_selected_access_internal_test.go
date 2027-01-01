package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/conversation"
	"weave-os/router/internal/credentials"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

type keyRecordingHandoverProvider struct {
	respBody    string
	respStatus  int
	calls       int
	wireModels  []string
	credentials []*requestcontext.Credentials
}

func (p *keyRecordingHandoverProvider) Proxy(ctx context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	p.calls++
	p.wireModels = append(p.wireModels, gjson.GetBytes(prep.Body, "model").String())
	p.credentials = append(p.credentials, requestcontext.CredentialsFromContext(ctx))
	if p.respStatus == 0 {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(p.respStatus)
	}
	if p.respBody != "" {
		_, _ = io.WriteString(w, p.respBody)
	}
	return nil
}

func (p *keyRecordingHandoverProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

func newBYOKHandoverSummarizer(t *testing.T, fake providers.Client, model string) (*Service, *ProviderSummarizer) {
	t.Helper()
	svc := newHandoverTestService(model)
	svc.credentials = credentials.Brokerage{BYOKOnly: true}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	deployed := map[string]struct{}{model: {}}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		deployed, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: fake}))
	require.NoError(t, err)
	return svc, NewProviderSummarizer(plans, executor, svc, handoverTestStrategy, time.Second)
}

func byokTurnContext(key *auth.ExternalAPIKey) context.Context {
	if key == nil {
		return context.Background()
	}
	return context.WithValue(context.Background(), credentials.ExternalAPIKeysContextKey{}, []*auth.ExternalAPIKey{key})
}

func TestHandoverSummaryUsesSelectedProviderBYOKKey(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	key := &auth.ExternalAPIKey{ID: "k", Provider: providers.ProviderAnthropic, Plaintext: []byte("sk-ant-byok")}
	recording := &keyRecordingHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: http.StatusOK}
	svc, summarizer := newBYOKHandoverSummarizer(t, recording, handoverRoutedModel)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     summarizerAccess{s: svc},
		Now:        time.Now,
	}).Run(byokTurnContext(key), env, router.Request{}, "claude-opus-4-7", handoverRoutedModel)

	require.True(t, rewritten, "the summary must be used when the selected provider has an authorized key")
	require.False(t, out.FallbackToFullHistory)
	require.Equal(t, 1, recording.calls, "the selected provider must be called once")
	require.Len(t, recording.credentials, 1)
	require.NotNil(t, recording.credentials[0], "the summary call must carry the authorized BYOK credential")
	assert.Equal(t, []byte("sk-ant-byok"), recording.credentials[0].APIKey)
	assert.Equal(t, providers.ProviderAnthropic, recording.credentials[0].Provider)
	prepared, err := env.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: handoverRoutedModel})
	require.NoError(t, err)
	assert.Contains(t, string(prepared.Body), "Refactor in progress")
}

func TestHandoverSummaryWithoutAuthorizedKeyKeepsHistory(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	recording := &keyRecordingHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: http.StatusOK}
	svc, summarizer := newBYOKHandoverSummarizer(t, recording, handoverRoutedModel)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     summarizerAccess{s: svc},
		Now:        time.Now,
	}).Run(byokTurnContext(nil), env, router.Request{}, "claude-opus-4-7", handoverRoutedModel)

	require.False(t, rewritten, "history must stay intact with no authorized key")
	require.True(t, out.FallbackToFullHistory)
	assert.Zero(t, recording.calls, "no provider may be called when no key is authorized")
}

func TestHandoverSummaryFailedAttemptKeepsHistory(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	key := &auth.ExternalAPIKey{ID: "k", Provider: providers.ProviderAnthropic, Plaintext: []byte("sk-ant-byok")}
	recording := &keyRecordingHandoverProvider{respBody: `{"error":"busy"}`, respStatus: http.StatusServiceUnavailable}
	svc, summarizer := newBYOKHandoverSummarizer(t, recording, handoverRoutedModel)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     summarizerAccess{s: svc},
		Now:        time.Now,
	}).Run(byokTurnContext(key), env, router.Request{}, "claude-opus-4-7", handoverRoutedModel)

	require.False(t, rewritten, "a failed summary must not rewrite history")
	require.True(t, out.FallbackToFullHistory)
	assert.GreaterOrEqual(t, recording.calls, 1)
}

func TestHandoverSummaryForwardsImageRequirements(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	capture := &captureHandoverRequest{models: []string{handoverRoutedModel}}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	deployed := map[string]struct{}{handoverRoutedModel: {}}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		deployed, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	svc := withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, policy.HandoverSummaryDefaultModel, nil))
	svc = svc.WithPolicyStrategy(policy.StrategySpec{Strategy: handoverTestStrategy, Router: capture})
	recording := &keyRecordingHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: http.StatusOK}
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: recording}))
	require.NoError(t, err)
	summarizer := NewProviderSummarizer(plans, executor, svc, handoverTestStrategy, time.Second)

	scope := router.Request{HasImages: true, ImageCount: 2, TranslationRequirements: router.TranslationRequirements{Images: true}}
	_, _, err = summarizer.Summarize(context.Background(), env, scope, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, capture.request.ImageCount)
	assert.True(t, capture.request.HasImages)
	assert.True(t, capture.request.TranslationRequirements.Images)
}

type captureHandoverRequest struct {
	models  []string
	calls   int
	request router.Request
}

func (f *captureHandoverRequest) Route(_ context.Context, req router.Request) (router.Decision, error) {
	f.calls++
	f.request = req
	model := f.models[min(f.calls-1, len(f.models)-1)]
	return router.Decision{Model: model, Provider: providers.ProviderAnthropic}, nil
}

func TestHandoverSummaryChatProtocolUsesChatFormat(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	target := inference.Target{Provider: providers.ProviderOpenAI, CatalogID: "gpt-5.5", UpstreamID: "gpt-5.5"}
	prep, path, err := buildSummaryRequestBody(env, target, handoverInstruction, 800)
	require.NoError(t, err)
	assert.Equal(t, "/v1/chat/completions", path)
	assert.NotContains(t, prep.Headers.Values("anthropic-version"), "2023-06-01")
	assert.False(t, gjson.GetBytes(prep.Body, "stream").Bool())
	assert.False(t, gjson.GetBytes(prep.Body, "system").Exists(), "chat requests must not carry a top-level system prompt")
	assert.Equal(t, "system", gjson.GetBytes(prep.Body, "messages.0.role").String())
	assert.Equal(t, "gpt-5.5", gjson.GetBytes(prep.Body, "model").String())
	assert.Equal(t, int64(800), gjson.GetBytes(prep.Body, "max_completion_tokens").Int())
	assert.False(t, gjson.GetBytes(prep.Body, "max_tokens").Exists(), "max_tokens must not shadow the reasoning limit field")
	assert.NotContains(t, string(prep.Body), "thinking")
}

func TestHandoverSummaryChatReasoningTargetSpendsBudgetOnItsLimitField(t *testing.T) {
	target := inference.Target{Provider: providers.ProviderOpenAI, CatalogID: "gpt-5.5", UpstreamID: "gpt-5.5"}
	tests := []struct {
		name  string
		parse func([]byte) (*translate.RequestEnvelope, error)
		body  string
	}{
		{name: "anthropic without limit", parse: translate.ParseAnthropic, body: `{"model":"claude-opus-4-7","messages":[{"role":"user","content":"Step 1?"}]}`},
		{name: "openai max_tokens", parse: translate.ParseOpenAI, body: `{"model":"gpt-5.5","max_tokens":4096,"messages":[{"role":"user","content":"Step 1?"}]}`},
		{name: "openai max_completion_tokens", parse: translate.ParseOpenAI, body: `{"model":"gpt-5.5","max_completion_tokens":4096,"messages":[{"role":"user","content":"Step 1?"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, err := tt.parse([]byte(tt.body))
			require.NoError(t, err)

			prep, _, err := buildSummaryRequestBody(env, target, handoverInstruction, 800)
			require.NoError(t, err)

			assert.Equal(t, int64(800), gjson.GetBytes(prep.Body, "max_completion_tokens").Int(),
				"the summary budget must land on the field the reasoning target honors")
			assert.False(t, gjson.GetBytes(prep.Body, "max_tokens").Exists(),
				"the unused sibling limit must be absent")
		})
	}
}

func TestHandoverSummaryChatResponseProducesSummary(t *testing.T) {
	target := inference.Target{Provider: providers.ProviderOpenAI, CatalogID: "gpt-5.5"}
	body := `{"choices":[{"message":{"role":"assistant","content":"chat summary"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1}}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
	text, usage, err := summaryFromResponse(resp, target)
	require.NoError(t, err)
	assert.Equal(t, "chat summary", text)
	assert.Equal(t, 10, usage.InputTokens)
	assert.Equal(t, 1, usage.OutputTokens)
	assert.Equal(t, "gpt-5.5", usage.Model)
	assert.Equal(t, providers.ProviderOpenAI, usage.Provider)
}

func TestHandoverSummaryChatTruncatedResponseIsRejected(t *testing.T) {
	target := inference.Target{Provider: providers.ProviderOpenAI, CatalogID: "gpt-5.5"}
	body := `{"choices":[{"message":{"role":"assistant","content":"chat summary"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":1}}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
	_, _, err := summaryFromResponse(resp, target)
	require.Error(t, err)
}

func TestHandoverSummarySharesOneDeadlineAcrossAttempts(t *testing.T) {
	env, err := translate.ParseAnthropic([]byte(sampleConversation))
	require.NoError(t, err)

	first := handoverRoutedModel
	second := "claude-haiku-4-5"
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	deployed := map[string]struct{}{first: {}, second: {}}
	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		deployed, available, func(m catalog.Model) string { return m.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	capture := &captureHandoverRequest{models: []string{first, second}}
	svc := withHMMPorts(NewService(nil, dispatch.NewClients(nil), nil, nil, false,
		providers.ProviderAnthropic, policy.HandoverSummaryDefaultModel, nil))
	svc = svc.WithPolicyStrategy(policy.StrategySpec{Strategy: handoverTestStrategy, Router: capture})
	recorder := &deadlineRecordingHandoverProvider{respBody: canonicalAnthropicResponse, respStatus: http.StatusServiceUnavailable}
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: recorder}))
	require.NoError(t, err)
	summarizer := NewProviderSummarizer(plans, executor, svc, handoverTestStrategy, time.Minute)

	_, _, err = summarizer.Summarize(context.Background(), env, router.Request{}, nil)
	require.Error(t, err)
	require.Len(t, recorder.deadlines, 2, "both attempts must be tried")
	assert.False(t, recorder.deadlines[0].IsZero())
	assert.True(t, recorder.deadlines[0].Equal(recorder.deadlines[1]),
		"the second attempt must inherit the first attempt's deadline instead of a fresh one")
}

type deadlineRecordingHandoverProvider struct {
	respBody   string
	respStatus int
	deadlines  []time.Time
}

func (p *deadlineRecordingHandoverProvider) Proxy(ctx context.Context, _ router.Decision, _ providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	deadline, _ := ctx.Deadline()
	p.deadlines = append(p.deadlines, deadline)
	w.WriteHeader(p.respStatus)
	_, _ = io.WriteString(w, p.respBody)
	return nil
}

func (p *deadlineRecordingHandoverProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}
