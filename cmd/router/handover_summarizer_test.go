package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/conversation"
	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
	"weave-os/router/internal/translate"
)

const handoverSidecarConversation = `{
  "model": "claude-opus-4-7",
  "system": "You are a helpful assistant.",
  "messages": [
    {"role": "user", "content": "Step 1?"},
    {"role": "assistant", "content": "Done."},
    {"role": "user", "content": "Step 2?"}
  ]
}`

const handoverSidecarResponse = `{
  "id": "msg_test_001",
  "type": "message",
  "role": "assistant",
  "model": "claude-haiku-4-5",
  "stop_reason": "end_turn",
  "content": [
    {"type": "text", "text": "Refactor in progress: step 1 done, step 2 pending."}
  ],
  "usage": {"input_tokens": 42, "output_tokens": 17}
}`

type handoverSidecarProvider struct {
	wireModels []string
	maxTokens  []int64
}

func (p *handoverSidecarProvider) Proxy(_ context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	p.wireModels = append(p.wireModels, gjson.GetBytes(prep.Body, "model").String())
	p.maxTokens = append(p.maxTokens, gjson.GetBytes(prep.Body, "max_tokens").Int())
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, handoverSidecarResponse)
	return nil
}

func (p *handoverSidecarProvider) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return nil
}

type handoverSidecarAccess struct{}

func (handoverSidecarAccess) SummaryContext(ctx context.Context, _ string) (context.Context, bool) {
	return ctx, true
}

func newHandoverSidecarServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/capabilities":
			_ = json.NewEncoder(w).Encode(policy.Capabilities{
				SchemaVersion:                 policy.SchemaVersionV1,
				AuthoritativePerTurnSelection: true,
			})
		case "/route":
			var payload struct {
				ExecutionMode string             `json:"execution_mode"`
				Candidates    []policy.Candidate `json:"candidates"`
			}
			if !assert.NoError(t, json.NewDecoder(request.Body).Decode(&payload)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !assert.Equal(t, policy.ExecutionModeServing, payload.ExecutionMode) || !assert.NotEmpty(t, payload.Candidates) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema_version":     policy.SchemaVersionV1,
				"selected_roster_id": payload.Candidates[0].RosterID,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestHandoverSummarizerUsesPolicySidecarWhenHMMRouterAbsent(t *testing.T) {
	server := newHandoverSidecarServer(t)
	defer server.Close()

	deployed := map[string]struct{}{policy.HandoverSummaryDefaultModel: {}}
	available := map[string]struct{}{providers.ProviderAnthropic: {}}
	specs, err := buildConfiguredPolicySidecars(
		context.Background(),
		policySidecarSettings{endpoints: `{"deployment-policy":"` + server.URL + `"}`, timeout: time.Second},
		deployed,
		available,
		server.Client(),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	require.NoError(t, err)
	require.Len(t, specs, 1)

	strategy, wired := handoverSummarizerStrategy(nil, specs)
	require.True(t, wired, "a running policy sidecar must keep the handover summarizer wired when the HMM router is absent")
	require.Equal(t, specs[0].Strategy, strategy)

	plans, err := policy.NewPlanResolver(policy.DefaultRegistry(), policy.NewResolver(
		deployed, available, func(model catalog.Model) string { return model.ID }, policy.ProviderPolicy{}))
	require.NoError(t, err)
	upstream := &handoverSidecarProvider{}
	executor, err := dispatch.NewExecutor(dispatch.NewClients(map[string]providers.Client{providers.ProviderAnthropic: upstream}))
	require.NoError(t, err)
	svc := proxy.WithDeps(
		proxy.WithStrategyPorts(
			proxy.NewService(nil, dispatch.NewClients(nil), nil, nil, false, "", "", nil),
			hmm.ServingPorts(),
		),
		proxy.Deps{Routing: &proxy.RoutingDeps{Strategies: specs}},
	)
	summarizer := proxy.NewProviderSummarizer(plans, executor, svc, strategy, proxy.DefaultHandoverTimeout)

	env, err := translate.ParseAnthropic([]byte(handoverSidecarConversation))
	require.NoError(t, err)

	out, rewritten := (conversation.ModelSwitchSummary{
		Summarizer: summarizer,
		Access:     handoverSidecarAccess{},
		Now:        time.Now,
	}).Run(t.Context(), env, router.Request{}, "claude-opus-4-7", policy.HandoverSummaryDefaultModel)

	require.False(t, out.FallbackToFullHistory, "a model switch must summarize through the policy sidecar instead of preserving full history")
	require.True(t, rewritten, "the envelope must be rewritten with the summary")
	assert.Equal(t, []string{policy.HandoverSummaryDefaultModel}, upstream.wireModels, "the summary must be served by the model the sidecar selected")
	assert.Equal(t, []int64{int64(proxy.DefaultHandoverMaxTokens)}, upstream.maxTokens, "the 800 token output cap must be unchanged")
	assert.Equal(t, policy.HandoverSummaryDefaultModel, out.SummaryUsage.Model)

	after, err := env.PrepareAnthropic(nil, translate.EmitOptions{TargetModel: policy.HandoverSummaryDefaultModel})
	require.NoError(t, err)
	assert.Contains(t, string(after.Body), translate.HandoverSummaryTag)
}
