package proxy_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/providers/openaicompat"
	"weave-os/router/internal/proxy"
	"weave-os/router/internal/requestcontext"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/continuity"
	"weave-os/router/internal/router/hmm"
	"weave-os/router/internal/router/policy"
)

const (
	creditPrimary   = "qwen/qwen4-35b-a3b"
	creditAlternate = "deepseek/deepseek-v4-pro"
)

type creditRerouter struct {
	requests  []router.Request
	metadata  *router.RoutingMetadata
	repickErr error
}

func (r *creditRerouter) Route(_ context.Context, req router.Request) (router.Decision, error) {
	r.requests = append(r.requests, req)
	if _, ok := req.EnabledProviders[providers.ProviderOpenRouter]; ok {
		return router.Decision{Model: creditPrimary, Provider: providers.ProviderOpenRouter, Reason: "auto", Metadata: r.metadata}, nil
	}
	return router.Decision{Model: creditAlternate, Provider: providers.ProviderFireworks, Reason: "auto"}, r.repickErr
}

func TestAutoCreditRepickUsesPolicyNotCatalogOrder(t *testing.T) {
	const other = "deepseek/deepseek-v4.1-flash"
	for _, mode := range []string{"repick", "roster", "timeout"} {
		roster := mode == "roster"
		var refused, answered atomic.Int32
		svc := (creditSwitchCase{status: 402, route: "chatJSON"}).service(t, &refused, &answered)
		scorer := &creditRerouter{metadata: &router.RoutingMetadata{
			CandidateModels:    []string{creditPrimary, other, creditAlternate},
			CandidateProviders: map[string]string{creditPrimary: providers.ProviderOpenRouter, other: providers.ProviderFireworks, creditAlternate: providers.ProviderFireworks},
			RosterFailover:     roster,
		}}
		if roster {
			scorer.metadata.RescueModels = []string{other, creditAlternate}
		} else if mode == "timeout" {
			scorer.repickErr = context.DeadlineExceeded
			scorer.metadata.CandidateScores = map[string]float32{other: 0.1, creditAlternate: 0.9}
		}
		const strategy router.Strategy = "test-auto"
		svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
		ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		rec := httptest.NewRecorder()
		body := []byte(`{"model":"auto","messages":[{"role":"user","content":"Compare these algorithms."}]}`)
		require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
		require.EqualValues(t, 1, refused.Load())
		require.EqualValues(t, 1, answered.Load())
		// The policy-ranked siblings rescue the turn for every failure alike, so
		// the strategy is asked once: no error wording asks for a second repick.
		require.Len(t, scorer.requests, 1)
		want := other
		if mode == "timeout" {
			want = creditAlternate
		}
		require.Equal(t, want, rec.Header().Get(requestcontext.HeaderRouterModel))
	}
}

func TestAutoCreditRepickKeepsEligibleBackups(t *testing.T) {
	// The ranked siblings rescue the turn without a repick, so the strategy is
	// asked once and nothing about a would-be repick (its error, a policy
	// rejection, a cancel) stops the walk: wording never decides whether to go on.
	disconnected := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	for _, tc := range []struct {
		name      string
		repickErr error
		denied    bool
	}{
		{name: "repick"},
		{name: "scorer disconnected", repickErr: errors.Join(router.ErrStrategyUnavailable, disconnected)},
		{name: "funding denied on sibling", denied: true},
		{name: "policy rejection", repickErr: errors.Join(policy.ErrNoEligibleArm, disconnected)},
		{name: "invalid result", repickErr: router.ErrStrategyUnavailable},
		{name: "cancelled", repickErr: errors.Join(context.Canceled, disconnected)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}}
			b := &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusServiceUnavailable}}
			if tc.denied {
				b.proxyErr = dispatch.ErrAuthorizationDenied
			}
			scorer := newBackupScorer(t)
			scorer.repickErr = tc.repickErr
			last := scorer.choices[2]
			c := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, last.Model) }}
			rec, _, err := scorer.turn([3]*fakeProvider{a, b, c})
			require.Equal(t, 1, scorer.calls, "the ranked siblings rescue the turn; no second strategy call")
			require.Len(t, a.proxyBodies, 1)
			require.NotEmpty(t, b.proxyBodies)
			if tc.denied {
				// A funding denial on the sibling is the router's own refusal, not
				// upstream wording, so it still ends the walk.
				require.ErrorIs(t, err, dispatch.ErrAuthorizationDenied)
				require.Empty(t, c.proxyBodies)
				return
			}
			require.NoError(t, err)
			require.Len(t, c.proxyBodies, 1)
			require.Equal(t, last.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
			require.Equal(t, last.Model, rec.Header().Get(requestcontext.HeaderRouterModel))
			require.Contains(t, rec.Body.String(), `"content":"hi"`)
			require.NotContains(t, rec.Body.String(), "error")
		})
	}
}

func TestAutoCreditRepickRespectsLimits(t *testing.T) {
	for _, limit := range []string{"disabled", "excluded", "subset", "roster", "partial"} {
		t.Run(limit, func(t *testing.T) {
			tc := creditSwitchCase{status: 402, route: "chat"}
			if limit == "partial" {
				tc.sse = true
				tc.prefix = `data: {"choices":[{"index":0,"delta":{"content":"visible"}}]}` + "\n\n"
			}
			var refused, answered atomic.Int32
			svc := tc.service(t, &refused, &answered)
			scorer := &creditRerouter{}
			const strategy router.Strategy = "test-auto"
			svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
			ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
			switch limit {
			case "disabled":
				svc.WithSiblingFailover(false)
			case "excluded":
				svc.WithExcludedProvidersOverride([]string{providers.ProviderFireworks})
			case "subset":
				ctx = context.WithValue(ctx, requestcontext.RequestAllowedModelsContextKey{}, proxy.RequestAllowedModels{Effective: []string{creditPrimary}})
			case "roster":
				scorer.metadata = &router.RoutingMetadata{RosterFailover: true, RescueModels: []string{creditPrimary}}
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"Tell me a story."}]}`)
			err := svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
			if limit == "subset" {
				// The caller's allowlist no longer prunes the repick pool
				// (issue 3344), so the repick serves a model outside it.
				require.NoError(t, err)
				require.EqualValues(t, 1, refused.Load())
				require.EqualValues(t, 1, answered.Load())
				require.Len(t, scorer.requests, 2)
				require.Equal(t, creditAlternate, rec.Header().Get(requestcontext.HeaderRouterModel))
				return
			}
			require.Error(t, err)
			require.EqualValues(t, 1, refused.Load())
			require.Zero(t, answered.Load())
			require.NotContains(t, rec.Body.String(), "afford")
			require.Len(t, scorer.requests, 1)
		})
	}
}

func TestAutoCreditRepickInSession(t *testing.T) {
	var primary, alternate atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if primary.Add(1) == 1 {
			writeOpenAISuccess(w, creditPrimary)
			return
		}
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"message":"insufficient credits","code":402}}`)
	}))
	t.Cleanup(first.Close)
	prompts := make(chan string, 4)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alternate.Add(1)
		body, _ := io.ReadAll(r.Body)
		prompts <- gjson.GetBytes(body, "messages").Raw
		writeOpenAISuccess(w, creditAlternate)
	}))
	t.Cleanup(second.Close)
	store := newProviderRescuePinStore()
	scorer := &creditRerouter{}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(map[string]providers.Client{
		providers.ProviderOpenRouter: openaicompat.NewClient("synthetic", first.URL),
		providers.ProviderFireworks:  openaicompat.NewClient("synthetic", second.URL),
	}), nil, store, false, "", "", newCaptureTelemetry()), hmm.ServingPorts())
	const strategy router.Strategy = "test-auto"
	svc.WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer})
	proxy.WithDeps(svc, proxy.Deps{
		DeploymentKeyedProviders: map[string]struct{}{providers.ProviderOpenRouter: {}, providers.ProviderFireworks: {}},
		Dispatch: &dispatch.Config{
			Throttling: dispatch.Throttling{},
			Rescue:     dispatch.RescueConfig{SiblingFailover: true},
		},
	})
	svc.WithRetrySleep(noRetrySleep).EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
	turn := func(messages, wantProvider string) {
		t.Helper()
		ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
		ctx = context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{SessionID: rescuedSessionID})
		body := []byte(`{"model":"auto","stream":true,"messages":[` + messages + `]}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
		rec := httptest.NewRecorder()
		require.NoError(t, svc.ProxyMessages(ctx, body, rec, req))
		require.Equal(t, wantProvider, rec.Header().Get(requestcontext.HeaderRouterProvider))
		require.NotContains(t, rec.Body.String(), "credits")
		require.Contains(t, rec.Body.String(), "event: message_stop")
	}
	const start = `{"role":"user","content":"Name a tree."}`
	const follow = start + `,{"role":"assistant","content":"Oak."},{"role":"user","content":"What about its leaves?"}`
	turn(start, providers.ProviderOpenRouter)
	require.Len(t, scorer.requests, 1)
	turn(follow, providers.ProviderFireworks)
	require.Len(t, scorer.requests, 2, "the pin has no ranking; rescore only after the refusal")
	repick := scorer.requests[1]
	require.Contains(t, repick.PromptText, "What about its leaves?")
	require.Equal(t, map[string]struct{}{providers.ProviderFireworks: {}}, repick.EnabledProviders)
	require.Contains(t, scorer.requests[0].EnabledProviders, providers.ProviderOpenRouter)
	require.Equal(t, scorer.requests[0].ClientSessionID, repick.ClientSessionID)
	require.EqualValues(t, 1, alternate.Load())
	replayed := <-prompts
	require.Contains(t, replayed, "Oak.")
	require.Contains(t, replayed, "What about its leaves?")
	turn(follow+`,{"role":"assistant","content":"Lobed."},{"role":"user","content":"And the bark?"}`, providers.ProviderFireworks)
	require.EqualValues(t, 3, primary.Load(), "the refused provider is a candidate again once the cooldown is gone; the turn is still answered by the rescued provider")
	require.EqualValues(t, 2, alternate.Load())
	require.Contains(t, <-prompts, "And the bark?")
	require.NotContains(t, scorer.requests[1].EnabledProviders, providers.ProviderOpenRouter,
		"the repick inside the refusal turn still leaves the refused provider out")
	require.Contains(t, scorer.requests[2].EnabledProviders, providers.ProviderOpenRouter,
		"a later turn offers the refused provider again: no provider is withdrawn globally")
	store.mu.Lock()
	defer store.mu.Unlock()
	require.Len(t, store.usages, 3)
	require.Equal(t, providers.ProviderFireworks, store.usages[1].ServedProvider)
}

func TestAutoPinRepickUsesFreshBackups(t *testing.T) {
	const strategy router.Strategy = "test-auto"
	pool := backupPool(t, 5).choices
	clients := map[string]providers.Client{}
	keyed := map[string]struct{}{}
	ranking := &router.RoutingMetadata{CandidateProviders: map[string]string{}}
	for _, d := range pool {
		clients[d.Provider] = &fakeProvider{proxyErr: &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}}
		keyed[d.Provider] = struct{}{}
		if d.Model != pool[0].Model {
			ranking.CandidateModels = append(ranking.CandidateModels, d.Model)
			ranking.CandidateProviders[d.Model] = d.Provider
		}
	}
	first, last := pool[0], pool[len(pool)-1]
	start := &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, first.Model) }}
	clients[first.Provider] = start
	clients[last.Provider] = &fakeProvider{proxyResponse: func(w http.ResponseWriter) { writeOpenAISuccess(w, last.Model) }}
	scorer := &fakeRouter{decision: first}
	svc := proxy.WithStrategyPorts(proxy.NewService(nil, dispatch.NewClients(clients), nil, newProviderRescuePinStore(), false, "", "", nil), hmm.ServingPorts()).
		WithDeploymentKeyedProviders(keyed).WithPolicyStrategy(policy.StrategySpec{Strategy: strategy, Router: scorer}).WithRetrySleep(noRetrySleep)
	svc.EditContinuityConfig(func(c *continuity.Config) { c.PlannerEnabled = false })
	ctx := router.WithStrategy(authedCtx("11111111-1111-1111-1111-111111111111"), strategy)
	ctx = context.WithValue(ctx, proxy.ClientIdentityContextKey{}, requestcontext.ClientIdentity{SessionID: rescuedSessionID})
	turn := func(messages string, want router.Decision) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"auto","stream":true,"messages":[` + messages + `]}`)
		require.NoError(t, svc.ProxyOpenAIChatCompletion(ctx, body, rec, req))
		require.Equal(t, want.Provider, rec.Header().Get(requestcontext.HeaderRouterProvider))
	}
	const prompt = `{"role":"user","content":"Name a tree."}`
	turn(prompt, first)
	start.proxyResponse = nil
	start.proxyErr = &providers.UpstreamErrorResponse{Status: http.StatusPaymentRequired}
	scorer.decision = pool[1]
	scorer.decision.Metadata = ranking
	turn(prompt+`,{"role":"assistant","content":"Oak."},{"role":"user","content":"Describe its leaves."}`, last)
	require.Len(t, start.proxyBodies, 2)
	require.NotContains(t, scorer.capturedReq.EnabledProviders, first.Provider)
	for _, d := range pool[1:] {
		stub, ok := clients[d.Provider].(*fakeProvider)
		require.True(t, ok)
		require.Len(t, stub.proxyBodies, 1)
	}
}
