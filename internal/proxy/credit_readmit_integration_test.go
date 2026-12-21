package proxy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/catalog"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

// backupScorerSequence replays a fixed ranking: the primary model, the sibling
// the rescue walks to, and the model the next Auto recovery round picks.
type backupScorerSequence struct {
	decisions []router.Decision
	calls     int
}

func (s *backupScorerSequence) Route(context.Context, router.Request) (router.Decision, error) {
	if s.calls >= len(s.decisions) {
		return router.Decision{}, policy.ErrNoRoutableModels
	}
	next := s.decisions[s.calls]
	s.calls++
	return next, nil
}

// TestAutoRescueCallsTheCreditBlockedProviderAgain is the regression for
// #3342: a provider that refused one model for credit reasons must still be
// called for another model instead of being withdrawn for the whole turn.
func TestAutoRescueCallsTheCreditBlockedProviderAgain(t *testing.T) {
	blocked, other := providers.ProviderOpenRouter, providers.ProviderFireworks
	first, rescue := catalog.AutoRecoveryModels(map[string]struct{}{blocked: {}}), catalog.AutoRecoveryModels(map[string]struct{}{other: {}})
	require.GreaterOrEqual(t, len(first), 2, "the blocked provider must have two Auto recovery models")
	require.NotEmpty(t, rescue, "the sibling provider must have an Auto recovery model")
	var blockedModels, siblingModel []string
	for model := range first {
		blockedModels = append(blockedModels, model)
	}
	for model := range rescue {
		siblingModel = append(siblingModel, model)
	}
	require.NotEmpty(t, blockedModels)
	require.NotEmpty(t, siblingModel)

	var refused, siblingCalls, readmitted atomic.Int32
	blockedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(body, "model").String() == blockedModels[0] {
			refused.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"error":{"message":"insufficient credits","code":402}}`)
			return
		}
		readmitted.Add(1)
		writeOpenAISuccess(w, blockedModels[1])
	}))
	t.Cleanup(blockedUpstream.Close)
	siblingUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		siblingCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream overloaded","code":503}}`)
	}))
	t.Cleanup(siblingUpstream.Close)

	primary := router.Decision{Model: blockedModels[0], Provider: blocked, Reason: "auto", Metadata: &router.RoutingMetadata{
		CandidateModels:    []string{blockedModels[0], siblingModel[0]},
		CandidateProviders: map[string]string{blockedModels[0]: blocked, siblingModel[0]: other},
	}}
	scorer := &backupScorerSequence{decisions: []router.Decision{
		primary,
		{Model: siblingModel[0], Provider: other, Reason: "auto"},
		{Model: blockedModels[1], Provider: blocked, Reason: "auto"},
	}}
	const strategy router.Strategy = "test-auto"
	svc := proxy.WithStrategyPorts(proxy.NewService(
		&fakeRouter{decision: primary},
		dispatch.NewClients(map[string]providers.Client{
			blocked: openaicompat.NewClient("synthetic", blockedUpstream.URL),
			other:   openaicompat.NewClient("synthetic", siblingUpstream.URL),
		}), nil, newFakePinStore(), false, "", "", newCaptureTelemetry()), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(map[string]struct{}{blocked: {}, other: {}}).
		WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer}).
		WithRetrySleep(noRetrySleep)
	ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
	rec := httptest.NewRecorder()
	body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Name a tree."}]}`)
	require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
	require.EqualValues(t, 1, refused.Load())
	require.NotZero(t, siblingCalls.Load())
	require.NotZero(t, readmitted.Load(), "a provider blocked for credit is called again with another model")
	require.Equal(t, blocked, rec.Header().Get(requestcontext.HeaderRouterProvider))
	require.NotEqual(t, blockedModels[0], rec.Header().Get(requestcontext.HeaderRouterModel))
	require.Contains(t, rec.Body.String(), `"content":"hi"`)
}
